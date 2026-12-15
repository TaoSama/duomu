package duomu

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSeenPanesConcurrentLiveStateSamplingOrderCommitsNewerDone(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var (
		mu             sync.Mutex
		now            = time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
		wsCalls        int
		status         = "working"
		compSeq        = uint64(6)
		reqAPausedInWS = make(chan struct{})
		releaseReqA    = make(chan struct{})
	)

	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			mu.Lock()
			wsCalls++
			isFirst := wsCalls == 1
			mu.Unlock()
			if isFirst {
				close(reqAPausedInWS)
				<-releaseReqA
			}
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w1", Label: "w1", Number: 1}}}, nil
		case "pane.list":
			mu.Lock()
			st := status
			mu.Unlock()
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			mu.Lock()
			st := status
			seq := compSeq
			mu.Unlock()
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
	}

	// 1. Request A starts first, pauses before pane.list sampling.
	reqADone := make(chan PaneState, 1)
	go func() {
		reqADone <- s.state(context.Background())
	}()
	<-reqAPausedInWS

	// 2. Request B starts later, samples working (round 6) first, and commits.
	stB := s.state(context.Background())
	if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "working" {
		t.Fatalf("reqB state = %+v, want working", stB)
	}

	// 3. Pane finishes round 7; unblock Request A to sample done (round 7).
	mu.Lock()
	now = now.Add(time.Minute)
	status = "done"
	compSeq = 7
	mu.Unlock()
	close(releaseReqA)

	stA := <-reqADone
	if !stA.OK || len(stA.Agents) != 1 || stA.Agents[0].Status != "done" {
		t.Fatalf("reqA state = %+v, want done", stA)
	}

	// 4. Human opens pane -> HTTP 200 MUST persist done=1, seen=1 in SQLite (not ErrNoRows).
	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w1:p1"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	var doneFlag, seenFlag int
	if err := db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w1:p1'`).Scan(&doneFlag, &seenFlag); err != nil {
		t.Fatalf("pane_seen missing after marking A's done round seen: %v", err)
	}
	if doneFlag != 1 || seenFlag != 1 {
		t.Fatalf("pane_seen = (done=%d, seen=%d), want (1, 1)", doneFlag, seenFlag)
	}

	// 5. Next poll seeing round 7 MUST report idle.
	stC := s.state(context.Background())
	if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" {
		t.Fatalf("subsequent round 7 state = %+v, want idle", stC)
	}
}

func TestSeenPanesLivePaneListGateSerializesConcurrentSamples(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var (
		inFlight        atomic.Int32
		maxInFlight     atomic.Int32
		paneCalls       atomic.Int32
		firstInPaneList = make(chan struct{})
		releaseFirst    = make(chan struct{})
	)
	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w1", Label: "w1", Number: 1}}}, nil
		case "pane.list":
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)
			n := paneCalls.Add(1)
			if n == 1 {
				close(firstInPaneList)
				<-releaseFirst
				return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"}}}, nil
			}
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			seq := uint64(6)
			st := "working"
			if paneCalls.Load() >= 2 {
				seq = 7
				st = "done"
			}
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
	}

	req1Done := make(chan PaneState, 1)
	go func() { req1Done <- s.state(context.Background()) }()
	<-firstInPaneList

	req2Done := make(chan PaneState, 1)
	go func() { req2Done <- s.state(context.Background()) }()

	// Brief yield to prove req2 waits on paneGate rather than overlapping req1's pane.list RPC.
	time.Sleep(30 * time.Millisecond)
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("concurrent pane.list RPCs overlapped: maxInFlight = %d, want 1", got)
	}
	close(releaseFirst)
	<-req1Done
	st2 := <-req2Done
	if !st2.OK || len(st2.Agents) != 1 || st2.Agents[0].Status != "done" {
		t.Fatalf("req2 state = %+v, want done", st2)
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("pane.list RPCs overlapped: maxInFlight = %d, want 1", got)
	}
}

func TestSeenPanesReconnectEpochAdvancesAndFencesOldConnection(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var (
		mu         sync.Mutex
		now        = time.Date(2026, 12, 8, 17, 0, 0, 0, time.UTC)
		conn2Seq   = uint64(7)
		conn2Empty bool
		pauseOld   = make(chan struct{})
		releaseOld = make(chan struct{})
		oldPaused  bool
	)

	localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{}}, nil
		case "pane.list":
			return map[string]any{"panes": []Pane{}}, nil
		case "agent.list":
			return map[string]any{"agents": []Agent{}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	conn1Dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			mu.Lock()
			shouldPause := !oldPaused
			if shouldPause {
				oldPaused = true
			}
			mu.Unlock()
			if shouldPause {
				close(pauseOld)
				<-releaseOld
			}
			return map[string]any{"agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	conn2Dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		seq := conn2Seq
		empty := conn2Empty
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}}, nil
		case "pane.list":
			if empty {
				return map[string]any{"panes": []Pane{}}, nil
			}
			return map[string]any{"panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			if empty {
				return map[string]any{"agents": []Agent{}}, nil
			}
			return map[string]any{"agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = localDial
	m1 := &Machine{ID: "node-a", Name: "node-a", Online: true, conn: &herdrConn{dial: conn1Dial}}
	herdr.attach(m1)

	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
	}

	// Start a state call on conn1 and pause it in agent.list.
	oldDone := make(chan PaneState, 1)
	go func() { oldDone <- s.state(context.Background()) }()
	<-pauseOld

	// Reconnect node-a with a new Machine (strictly higher epoch).
	herdr.detach("node-a", m1)
	m2 := &Machine{ID: "node-a", Name: "node-a", Online: true, conn: &herdrConn{dial: conn2Dial}}
	herdr.attach(m2)
	herdr.RememberRun("w2:p1@node-a", "gpt-5", "medium")

	// Conn2 observes round 7 and human marks it seen.
	st := s.state(context.Background())
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("conn2 initial state = %+v, want done", st)
	}
	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}

	// Release stale conn1 request; older epoch must NOT resurrect round 7 or corrupt seen state.
	close(releaseOld)
	<-oldDone

	st = s.state(context.Background())
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
		t.Fatalf("after stale conn1 finished, conn2 round 7 = %+v, want idle", st)
	}

	// Conn2 advances to round 8 -> unread done.
	mu.Lock()
	now = now.Add(time.Minute)
	conn2Seq = 8
	mu.Unlock()
	st = s.state(context.Background())
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("conn2 round 8 = %+v, want done", st)
	}

	// Conn2 valid empty list prunes pane_seen and run metadata.
	mu.Lock()
	conn2Empty = true
	mu.Unlock()
	s.state(context.Background())
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("conn2 valid empty list did not prune pane_seen: count=%d", count)
	}
	if _, ok := herdr.Run("w2:p1@node-a"); ok {
		t.Fatalf("conn2 valid empty list did not prune run metadata")
	}
}
