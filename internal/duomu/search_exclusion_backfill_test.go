package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestSearchExclusionBackfillHistoricalDelivery(t *testing.T) {
	for _, tt := range []struct {
		name            string
		receiptOnly     bool
		ordinaryHistory bool
		unknownStart    bool
		machineMismatch bool
	}{
		{name: "receipt_only", receiptOnly: true},
		{name: "late_confirmation"},
		{name: "only_later_ordinary_history", ordinaryHistory: true},
		{name: "stop_time_only", unknownStart: true},
		{name: "different_machine", machineMismatch: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			stopped := started.Add(10 * time.Minute)
			confirmed := stopped.Add(3 * time.Minute)
			const target = "reused-worker"
			const machine = "node-a"
			w := &Worker{Name: target, Kind: "claude", Thread: mainThread, Machine: machine,
				PaneID: "new@node-a", Session: "ordinary-current", CreatedAt: stopped.Add(time.Hour)}
			sp.st.Workers[target] = w
			trigger := &Trigger{ID: "t1", Source: extThreadPrefix + "chat", Thread: extThreadPrefix + "chat:fixture",
				Status: "delivered", At: started.Add(-time.Minute), Receipt: &deliveryReceipt{
					Target: target, PaneID: "old@node-a", Machine: machine, Started: &started, Confirmed: &confirmed,
					Finished: &confirmed, State: "in_session",
				}}
			if !tt.receiptOnly {
				trigger.Targets = []string{target}
			}
			sp.st.Triggers = []*Trigger{trigger}
			historical := &Ended{Name: target, Kind: w.Kind, Machine: machine, Session: "historical-session",
				WorkerOwned: true, WorkerCreatedAt: started.Add(-time.Minute), Ended: stopped}
			if tt.ordinaryHistory {
				historical.WorkerCreatedAt = confirmed.Add(time.Minute)
				historical.Ended = confirmed.Add(2 * time.Minute)
			}
			if tt.machineMismatch {
				historical.Machine = "node-b"
			}
			if err := writeStopped(context.Background(), sp.db, historical); err != nil {
				t.Fatal(err)
			}
			var history []*Ended
			if !tt.unknownStart {
				history = append(history, historical)
			}
			raw, err := json.Marshal(history)
			if err != nil {
				t.Fatal(err)
			}
			if err := saveStateWithKV(sp.db, sp.st, nil, map[string]string{"ended_sessions": string(raw)}); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`DELETE FROM kv WHERE k = ?`, searchExcludedBackfillKVKey); err != nil {
				t.Fatal(err)
			}
			key := sessionKey(historical.Machine, historical.Kind, historical.Session)
			want := !tt.ordinaryHistory && !tt.unknownStart && !tt.machineMismatch
			for _, phase := range []string{"upgrade", "reload"} {
				st, err := loadState(sp.db)
				if err != nil {
					t.Fatal(err)
				}
				count := reorgScalar[int](t, sp.db, `SELECT count(*) FROM search_session_excluded WHERE session_key = ?`, key)
				if got := st.ExcludedSessions[key]; got != want || count > 1 || (count == 1) != want {
					t.Errorf("%s: historical memory=%v SQLite=%d, want excluded=%v", phase, got, count, want)
				}
				if st.Workers[target].SearchExcluded || st.ExcludedSessions[sessionKey(machine, w.Kind, w.Session)] {
					t.Errorf("%s: current ordinary generation was excluded", phase)
				}
			}
		})
	}
}

func TestTopicOrganizePublishesOnlyPersistedSearchExclusions(t *testing.T) {
	sp, _ := reorgFixture(t)
	sp.mu.Lock()
	w := sp.st.Workers["w1"]
	w.Kind = "claude"
	w.SearchExcluded = true
	sp.setWorkerSessionLocked(w, "old-session")
	sp.dirty = true
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.setWorkerSessionLocked(w, "pending-session")
	newWorker := &Worker{Name: "new-worker", Kind: "claude", Topic: "oldzone", SearchExcluded: true}
	sp.st.Workers[newWorker.Name] = newWorker
	sp.setWorkerSessionLocked(newWorker, "new-session")
	sp.dirty = true
	sp.mu.Unlock()
	key := sessionKey("", w.Kind, w.Session)

	if _, err := sp.organizeTopics(context.Background(), topicOrganizeRequest{From: "oldzone", To: "newzone"}); err != nil {
		t.Fatal(err)
	}
	if w.Topic != "newzone" {
		t.Fatal("worker topic was not moved")
	}
	check := func(phase string, committed, pending bool, count int) {
		t.Helper()
		gotCount := reorgScalar[int](t, sp.db, `SELECT count(*) FROM search_session_excluded WHERE session_key = ?`, key)
		if gotCommitted, gotPending := sp.st.ExcludedSessions[key], sp.st.pendingExcludedSessions[key]; gotCommitted != committed || gotPending != pending || gotCount != count {
			t.Errorf("%s: committed=%v pending=%v SQLite=%d, want %v/%v/%d", phase, gotCommitted, gotPending, gotCount, committed, pending, count)
		}
	}
	check("after topic move", false, true, 0)
	newKey := sessionKey("", newWorker.Kind, newWorker.Session)
	if count := reorgScalar[int](t, sp.db, `SELECT count(*) FROM search_session_excluded WHERE session_key = ?`, newKey); !sp.st.ExcludedSessions[newKey] || count != 1 {
		t.Fatalf("new worker exclusion after topic move: committed=%v SQLite=%d", sp.st.ExcludedSessions[newKey], count)
	}
	sp.flush()
	check("after worker flush", true, false, 1)
}

func TestSearchExclusionConcurrentWorkerTickRotations(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	w := &Worker{Name: "rotating-worker", Kind: "claude", PaneID: "pane", Thread: mainThread,
		Status: "working", CreatedAt: now, SearchExcluded: true}
	sp.st.Workers[w.Name] = w
	const rotations = 12
	const failedRotation = 8
	keys := make([]string, rotations)
	for i := range keys {
		keys[i] = sessionKey("", w.Kind, fmt.Sprintf("session-%02d", i+1))
	}
	if _, err := sp.db.Exec(fmt.Sprintf(`CREATE TRIGGER fail_exclusion BEFORE INSERT ON search_session_excluded
		WHEN NEW.session_key = '%s' BEGIN SELECT RAISE(ABORT, 'test rollback'); END`, keys[failedRotation-1])); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var readers sync.WaitGroup
	started := make(chan struct{}, 4)
	for range cap(started) {
		readers.Go(func() {
			started <- struct{}{}
			for ctx.Err() == nil {
				sp.s.collectSearchBlockedKeys()
			}
		})
	}
	defer func() { cancel(); readers.Wait() }()
	for range cap(started) {
		<-started
	}
	check := func(key string, committed, pending bool, count int) {
		t.Helper()
		sp.mu.Lock()
		gotCommitted, gotPending := sp.st.ExcludedSessions[key], sp.st.pendingExcludedSessions[key]
		sp.mu.Unlock()
		gotCount := reorgScalar[int](t, sp.db, `SELECT count(*) FROM search_session_excluded WHERE session_key=?`, key)
		if gotCommitted != committed || gotPending != pending || gotCount != count || !sp.s.collectSearchBlockedKeys()[key] {
			t.Fatalf("%q: committed=%v pending=%v SQLite=%d, want %v/%v/%d and live exclusion", key, gotCommitted, gotPending, gotCount, committed, pending, count)
		}
	}
	for i, key := range keys {
		_, _, session, _ := splitSessionKey(key)
		sp.mu.Lock()
		sp.tickWorkersLocked(now.Add(time.Duration(i)*time.Second), false, nil, map[string]liveAgent{
			w.Name: {Pane: w.PaneID, Kind: w.Kind, Status: "working", Session: session},
		}, nil, nil, nil)
		err := sp.flushLocked()
		sp.mu.Unlock()
		if i+1 == failedRotation {
			if err == nil {
				t.Fatal("expected exclusion insert to roll back")
			}
			check(key, false, true, 0)
			if _, err := sp.db.Exec(`DROP TRIGGER fail_exclusion`); err != nil {
				t.Fatal(err)
			}
			sp.flush()
		} else if err != nil {
			t.Fatal(err)
		}
		for _, committed := range keys[:i+1] {
			check(committed, true, false, 1)
		}
	}
}
