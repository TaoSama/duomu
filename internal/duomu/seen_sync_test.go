package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func pipeHerdrDial(handler func(method string) (any, *HerdrError)) func(context.Context) (net.Conn, error) {
	return func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				return
			}
			resp := map[string]any{"id": req.ID}
			res, herr := handler(req.Method)
			if herr != nil {
				resp["error"] = *herr
			} else {
				resp["result"] = res
			}
			_ = json.NewEncoder(server).Encode(resp)
		}()
		return client, nil
	}
}

func TestSeenPanesPartialListFailurePreservesRemoteRound(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var (
		mu             sync.Mutex
		now            = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		remoteFailList bool
		remoteDropP2   bool
		remoteStatus   = "working"
		remoteSeq      = uint64(0)
	)
	codex := "codex"
	localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string][]Workspace{"workspaces": {{ID: "w1", Label: "local", Number: 1}}}, nil
		case "pane.list":
			return map[string][]Pane{"panes": {{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"}}}, nil
		case "agent.list":
			return map[string][]Agent{"agents": {{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		fail := remoteFailList
		dropP2 := remoteDropP2
		st := remoteStatus
		seq := remoteSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string][]Workspace{"workspaces": {{ID: "w2", Label: "rem", Number: 2}}}, nil
		case "pane.list":
			if fail {
				return nil, &HerdrError{Code: "rpc_failed", Message: "temporary list error"}
			}
			panes := []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st}}
			if !dropP2 {
				panes = append(panes, Pane{ID: "w2:p2", WorkspaceID: "w2", Agent: &codex, AgentStatus: st})
			}
			return map[string][]Pane{"panes": panes}, nil
		case "agent.list":
			if fail {
				return nil, &HerdrError{Code: "rpc_failed", Message: "temporary list error"}
			}
			agents := []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}
			if !dropP2 {
				agents = append(agents, Agent{PaneID: "w2:p2", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq})
			}
			return map[string][]Agent{"agents": agents}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = localDial
	herdr.attach(&Machine{
		ID: "node-a", Name: "node-a", Online: true,
		conn: &herdrConn{dial: remoteDial},
	})
	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
	}

	// 1. Initial sync while working.
	st := s.state(context.Background())
	if !st.OK {
		t.Fatalf("initial state failed: %+v", st)
	}

	// 2. Both remote panes finish round 1 at T1.
	mu.Lock()
	now = now.Add(2 * time.Minute)
	tDone := now
	remoteStatus = "done"
	remoteSeq = 1
	mu.Unlock()
	st = s.state(context.Background())
	findAgent := func(ps PaneState, pane string) AgentView {
		for _, a := range ps.Agents {
			if a.PaneID == pane {
				return a
			}
		}
		t.Fatalf("pane %s missing from state %+v", pane, ps.Agents)
		return AgentView{}
	}
	if a := findAgent(st, "w2:p1@node-a"); a.Status != "done" || !a.DoneSince.Equal(tDone) {
		t.Fatalf("p1 round 1 = (%q, %v), want (done, %v)", a.Status, a.DoneSince, tDone)
	}
	if a := findAgent(st, "w2:p2@node-a"); a.Status != "done" || !a.DoneSince.Equal(tDone) {
		t.Fatalf("p2 round 1 = (%q, %v), want (done, %v)", a.Status, a.DoneSince, tDone)
	}

	// 3. Mark w2:p1@node-a seen via /api/seen; leave w2:p2@node-a unseen.
	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}

	// 4. Remote node stays online, but pane.list fails for one pass while local succeeds.
	mu.Lock()
	now = now.Add(3 * time.Minute)
	remoteFailList = true
	mu.Unlock()
	st = s.state(context.Background())
	if !st.OK {
		t.Fatalf("partial list state failed: %+v", st)
	}

	// Verify pane_seen rows on node-a were NOT pruned.
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM pane_seen WHERE pane LIKE '%@node-a'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("partial list failure pruned remote pane_seen rows: count = %d, want 2", count)
	}

	// 5. Remote recovers 10m later: seen pane MUST stay idle, unseen pane MUST keep original tDone.
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remoteFailList = false
	mu.Unlock()
	st = s.state(context.Background())
	if a := findAgent(st, "w2:p1@node-a"); a.Status != "idle" || !a.DoneSince.IsZero() {
		t.Fatalf("after partial failure recovery, seen pane resurrected: (%q, %v)", a.Status, a.DoneSince)
	}
	if a := findAgent(st, "w2:p2@node-a"); a.Status != "done" || !a.DoneSince.Equal(tDone) {
		t.Fatalf("after partial failure recovery, unseen pane lost done_since: (%q, %v), want (done, %v)", a.Status, a.DoneSince, tDone)
	}

	// 6. Once remote answers a valid pane.list without w2:p2, only w2:p2 is pruned.
	mu.Lock()
	remoteDropP2 = true
	mu.Unlock()
	s.state(context.Background())
	if err := db.QueryRow(`SELECT count(*) FROM pane_seen WHERE pane = 'w2:p2@node-a'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("closed remote pane was not pruned after valid list: count = %d", count)
	}
}

func TestSeenPaneAPIWriteFailureReturns500AndAllowsRetry(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	s := &Server{
		home: dir,
		sup:  &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen: seenPanes{now: func() time.Time { return now }},
	}
	s.seen.attachDB(db)
	s.seen.finishSync(map[string]bool{"w1:p1": true}, map[string]bool{"": true}, map[string]bool{"": true})

	round := seenRound{Session: "sess-1", CompletionSeq: 7, HasAgent: true}
	now = now.Add(time.Minute)
	tDone := now
	if st, ds := s.seen.observe("w1:p1", "done", round); st != "done" || !ds.Equal(tDone) {
		t.Fatalf("observe done = (%q, %v), want (done, %v)", st, ds, tDone)
	}

	// Simulate transient SQLite write error on UPDATE pane_seen.
	if _, err := db.Exec(`CREATE TRIGGER fail_pane_seen_update BEFORE UPDATE ON pane_seen BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w1:p1"}`)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /api/seen on DB error = %d, want 500: %s", rec.Code, rec.Body)
	}
	// Memory MUST NOT have committed seen=true on write failure.
	if st, ds := s.seen.observe("w1:p1", "done", round); st != "done" || !ds.Equal(tDone) {
		t.Fatalf("after failed write, in-memory state drifted: (%q, %v), want (done, %v)", st, ds, tDone)
	}

	// Clear write error and retry: must succeed and persist across restart.
	if _, err := db.Exec(`DROP TRIGGER fail_pane_seen_update`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w1:p1"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("retry POST /api/seen = %d, want 200: %s", rec.Code, rec.Body)
	}

	restarted := &seenPanes{now: func() time.Time { return now.Add(10 * time.Minute) }}
	restarted.attachDB(db)
	if st, ds := restarted.observe("w1:p1", "done", round); st != "idle" || !ds.IsZero() {
		t.Fatalf("after successful retry and restart, got (%q, %v), want (idle, zero)", st, ds)
	}
}

func TestDesktopSessionsUnindexedClaudeStartedStable(t *testing.T) {
	forgetDesktopRows()
	defer forgetDesktopRows()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	s := &Server{home: home}
	t1 := time.Date(2026, 12, 8, 10, 6, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 8, 10, 12, 0, 0, time.UTC)

	// Case 1: unindexed busy claude-desktop registration without startedAt file -> Started stays zero across scans.
	regsNoFile := map[int]*claudeReg{
		4242: {PID: 4242, SessionID: "cd-unindexed-1", Cwd: "/work/demo", Entrypoint: "claude-desktop", Status: "busy"},
	}
	got1 := s.desktopSessions(regsNoFile, nil, t1)
	got2 := s.desktopSessions(regsNoFile, nil, t2)
	if len(got1) != 1 || len(got2) != 1 {
		t.Fatalf("expected 1 unindexed session, got %d and %d", len(got1), len(got2))
	}
	if !got1[0].Started.IsZero() || !got2[0].Started.IsZero() {
		t.Fatalf("unindexed claude-desktop without startedAt stamped scan time: %v vs %v", got1[0].Started, got2[0].Started)
	}

	// Case 2: registration JSON on disk provides startedAt -> Started stays stable at that exact timestamp.
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantStarted := time.Date(2026, 12, 8, 10, 1, 0, 0, time.UTC)
	regJSON, err := json.Marshal(map[string]any{"pid": 4343, "startedAt": wantStarted.UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "4343.json"), regJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	regsWithFile := map[int]*claudeReg{
		4343: {PID: 4343, SessionID: "cd-unindexed-2", Cwd: "/work/demo", Entrypoint: "claude-desktop", Status: "busy", dir: sessDir},
	}
	got3 := s.desktopSessions(regsWithFile, nil, t1)
	got4 := s.desktopSessions(regsWithFile, nil, t2)
	if len(got3) != 1 || len(got4) != 1 {
		t.Fatalf("expected 1 unindexed session with file, got %d and %d", len(got3), len(got4))
	}
	if !got3[0].Started.Equal(wantStarted) || !got4[0].Started.Equal(wantStarted) {
		t.Fatalf("unindexed claude-desktop with startedAt = %v / %v, want %v", got3[0].Started, got4[0].Started, wantStarted)
	}
}

func TestStatePopulatesWorkerMetadataFromMap(t *testing.T) {
	dir := t.TempDir()
	codex := "codex"
	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string][]Workspace{"workspaces": {{ID: "w1", Label: "w1", Number: 1}}}, nil
		case "pane.list":
			return map[string][]Pane{"panes": {
				{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"},
				{ID: "w1:p2", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"},
			}}, nil
		case "agent.list":
			return map[string][]Agent{"agents": {
				{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"},
				{PaneID: "w1:p2", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"},
			}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	created := time.Date(2026, 12, 8, 8, 30, 0, 0, time.UTC)
	s := &Server{
		herdr: herdr,
		home:  dir,
		sup: &Super{
			st: &State{
				Workers: map[string]*Worker{
					"active-w": {Name: "active-w", PaneID: "w1:p1", CreatedAt: created, Ended: false},
					"ended-w":  {Name: "ended-w", PaneID: "w1:p2", CreatedAt: created, Ended: true},
				},
			},
		},
	}
	st := s.state(context.Background())
	if !st.OK || len(st.Agents) != 2 {
		t.Fatalf("state = %+v", st)
	}
	byPane := map[string]AgentView{}
	for _, a := range st.Agents {
		byPane[a.PaneID] = a
	}
	if !byPane["w1:p1"].StartedAt.Equal(created) {
		t.Fatalf("active worker StartedAt = %v, want %v", byPane["w1:p1"].StartedAt, created)
	}
	if !byPane["w1:p2"].StartedAt.IsZero() {
		t.Fatalf("ended worker should not populate StartedAt: %v", byPane["w1:p2"].StartedAt)
	}
}

func TestSeenPanesOutOfOrderConcurrentStatePreservesSeenRound(t *testing.T) {
	runCase := func(t *testing.T, stalePanes []Pane, staleAgents []Agent) {
		t.Helper()
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		var (
			mu           sync.Mutex
			now          = time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
			phase        = 1
			pausedFirst  bool
			firstPaused  = make(chan struct{})
			releaseFirst = make(chan struct{})
		)
		codex := "codex"
		donePanes := []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "done"}}
		doneAgents := []Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}}

		herdr := newHerdr("", "hub", dir)
		herdr.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
			switch method {
			case "workspace.list":
				return map[string][]Workspace{"workspaces": {{ID: "w1", Label: "w1", Number: 1}}}, nil
			case "pane.list":
				mu.Lock()
				p := phase
				mu.Unlock()
				if p == 1 {
					return map[string][]Pane{"panes": stalePanes}, nil
				}
				return map[string][]Pane{"panes": donePanes}, nil
			case "agent.list":
				mu.Lock()
				shouldPause := phase == 1 && !pausedFirst
				if shouldPause {
					pausedFirst = true
				}
				p := phase
				mu.Unlock()
				if shouldPause {
					close(firstPaused)
					<-releaseFirst
					return map[string][]Agent{"agents": staleAgents}, nil
				}
				if p == 1 {
					return map[string][]Agent{"agents": staleAgents}, nil
				}
				return map[string][]Agent{"agents": doneAgents}, nil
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

		// 1. Start Request 1: takes valid stale snapshot, then pauses in agent.list.
		req1Done := make(chan PaneState, 1)
		go func() {
			req1Done <- s.state(context.Background())
		}()
		<-firstPaused

		// 2. Request 2 observes new completion round 7 on w1:p1 and user marks it seen.
		mu.Lock()
		phase = 2
		now = now.Add(time.Minute)
		mu.Unlock()
		st2 := s.state(context.Background())
		if !st2.OK || len(st2.Agents) != 1 || st2.Agents[0].Status != "done" {
			t.Fatalf("req2 state = %+v, want single done agent", st2)
		}
		rec := httptest.NewRecorder()
		s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w1:p1"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
		}

		// 3. Unblock stale Request 1; it must NOT prune or overwrite SQLite seen=1.
		close(releaseFirst)
		<-req1Done

		var doneFlag, seenFlag int
		if err := db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w1:p1'`).Scan(&doneFlag, &seenFlag); err != nil {
			t.Fatalf("stale snapshot corrupted/deleted pane_seen row: %v", err)
		}
		if doneFlag != 1 || seenFlag != 1 {
			t.Fatalf("pane_seen after stale snapshot = (done=%d, seen=%d), want (1, 1)", doneFlag, seenFlag)
		}

		// 4. Subsequent frame reporting the same round 7 must remain idle (no resurrection).
		st3 := s.state(context.Background())
		if !st3.OK || len(st3.Agents) != 1 || st3.Agents[0].Status != "idle" {
			t.Fatalf("after stale snapshot, round 7 resurrected: %+v", st3)
		}
	}

	codex := "codex"
	t.Run("stale-empty-list-cannot-prune-seen-round", func(t *testing.T) {
		runCase(t, []Pane{}, []Agent{})
	})
	t.Run("stale-working-list-cannot-overwrite-seen-round", func(t *testing.T) {
		runCase(
			t,
			[]Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working"}},
			[]Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "working", CompletionSeq: 6}},
		)
	})
}
