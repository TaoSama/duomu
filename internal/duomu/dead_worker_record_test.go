package duomu

import (
	"fmt"
	"testing"
	"time"
)

func endedRecords(session string) (found []*Ended) {
	history.Lock()
	defer history.Unlock()
	for _, e := range history.list {
		if e.Session == session {
			found = append(found, e)
		}
	}
	return found
}

// A worker that died at work while the hub was not watching still leaves a
// record: the only thing its failure can be read in.
func TestWorkerLostAcrossRestartLeavesRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		machine string
		away    int // samples its computer misses first
	}{
		"session gone while the hub restarted": {},
		"its computer restarted":               {machine: "node-a", away: workerMissThreshold + 1},
	} {
		t.Run(name, func(t *testing.T) {
			s := lifecycleFixture(t)
			resetGlobalHistory(t)
			sp := s.currentSuper()
			w := &Worker{Name: "task", Kind: "antigravity", Machine: tc.machine, Thread: mainThread, Cwd: "/w", PaneID: "w1:p1", Session: "sess-lost",
				Status: "working", CompletionSeq: 1, CreatedAt: time.Now().Add(-time.Hour)}
			sp.mu.Lock()
			sp.st = &State{Workers: map[string]*Worker{w.Name: w}, Threads: map[string]*Thread{}}
			ensureMap(&sp.workerMissed)
			ensureMap(&sp.workerMissingSince)
			ensureMap(&sp.workerMissSample)
			ensureMap(&sp.workerSeenLive)
			sp.mu.Unlock()
			watch := newEndingsWatch() // a hub that has just started has seen no pane
			sample := func(away bool) {
				sp.mu.Lock()
				sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{w.Name: w}, nil, nil, nil, map[string]bool{tc.machine: away})
				sp.mu.Unlock()
				st := endingPaneState(tc.machine)
				if away {
					st.Machines = nil
				}
				s.processEndingsTick(watch, st, time.Now())
			}
			for range tc.away {
				sample(true)
			}
			if got := endedRecords(w.Session); w.Ended || len(got) != 0 {
				t.Fatalf("ended=%v records=%d while its computer is away", w.Ended, len(got))
			}
			for range workerMissThreshold {
				sample(false)
			}
			got := endedRecords(w.Session)
			if !w.DiedMidTurn || len(got) != 1 {
				t.Fatalf("died=%v records=%d, want one record", w.DiedMidTurn, len(got))
			}
			if e := got[0]; e.Kind != "agy" || e.Name != w.Name || e.Machine != tc.machine || e.Cwd != w.Cwd || !e.Ended.Equal(w.EndedAt) || !e.WorkerOwned {
				t.Fatalf("record = %+v", e)
			}
			sample(false)
			if again := endedRecords(w.Session); len(again) != 1 || again[0].ID != got[0].ID {
				t.Fatal("the record was written again: a page open on it would lose it")
			}
			history.Lock()
			history.list = nil
			history.Unlock()
			sample(false)
			if len(endedRecords(w.Session)) != 0 {
				t.Fatal("a removed record came back")
			}
		})
	}
}

// A page may be open on the record, which its ID leads to.
func TestDeadWorkerKeepsRecordOnFile(t *testing.T) {
	s := lifecycleFixture(t)
	resetGlobalHistory(t)
	w := &Worker{Name: "task", Kind: "agy", Cwd: "/w", Session: "sess-kept", Ended: true, DiedMidTurn: true, CreatedAt: time.Now().Add(-time.Hour), EndedAt: time.Now()}
	s.currentSuper().st = &State{Workers: map[string]*Worker{w.Name: w}}
	s.remember(&Ended{Kind: "agy", Cwd: w.Cwd, Name: w.Name, Title: "its own title", Session: w.Session, Ended: w.EndedAt})
	before := *endedRecords(w.Session)[0]
	s.processEndingsTick(newEndingsWatch(), endingPaneState(""), time.Now()) // the hub has restarted since
	if got := endedRecords(w.Session); len(got) != 1 || got[0].ID != before.ID || got[0].Title != before.Title {
		t.Fatalf("records = %+v, want the one on file kept: %+v", got, before)
	}
}

func TestRecordReadBeforeExitIsConfirmed(t *testing.T) {
	sp, _, srv := newConvRetryTestEnv(t)
	srv.setSuper(sp)
	w := &Worker{Name: "task", Kind: "agy", Thread: mainThread, PaneID: "w1:p1", Status: "working", CompletionSeq: 1, CreatedAt: time.Now().Add(-time.Hour)}
	tick := func(n int, live map[string]liveAgent) {
		for range n {
			sp.mu.Lock()
			sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{w.Name: w}, live, nil, nil, nil)
			sp.mu.Unlock()
		}
	}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	read := func() {
		seen(t, srv, `{"worker":"task","created_at":"`+w.CreatedAt.Format(time.RFC3339Nano)+`"}`)
	}

	tick(1, nil)
	read()
	alive := map[string]liveAgent{w.Name: {Pane: "w1:p1", Kind: "agy", Status: "working"}}
	tick(1, alive)
	tick(workerMissThreshold, nil)
	if !w.DiedMidTurn {
		t.Fatal("it came back in between, so this exit is news")
	}
	tick(1, alive)
	tick(1, nil)
	read()
	tick(workerMissThreshold, nil)
	if !w.Ended || w.DiedMidTurn {
		t.Fatalf("ended=%v died=%v, want an exit nobody is told of again", w.Ended, w.DiedMidTurn)
	}
}

func TestUnreadDeadWorkerStaysInSnapshot(t *testing.T) {
	sp, _, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for i := range endedWorkerSnapshotCap + 3 {
		name := fmt.Sprintf("later-%d", i)
		sp.st.Workers[name] = &Worker{Name: name, Ended: true, Status: "gone", CreatedAt: now, EndedAt: now}
	}
	dead := &Worker{Name: "dead", Ended: true, Status: "gone", DiedMidTurn: true, CreatedAt: now.Add(-14 * time.Hour), EndedAt: now.Add(-13 * time.Hour)}
	sp.st.Workers[dead.Name] = dead
	shown := func() bool {
		kept, index, total, omitted := splitSnapshotWorkers(sp.snapshotWorkersLocked(now, false), false)
		if len(index) != omitted || len(kept)+omitted != total {
			t.Fatalf("kept=%d index=%d total=%d omitted=%d", len(kept), len(index), total, omitted)
		}
		for _, w := range kept {
			if w.Name == dead.Name {
				return true
			}
		}
		return false
	}
	if !shown() {
		t.Fatal("dropped before anyone read its record")
	}
	dead.DiedMidTurn = false
	if shown() {
		t.Fatal("kept after its record was read")
	}
}
