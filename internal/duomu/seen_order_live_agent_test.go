package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentStateAfterAgentEvictionNeverRewindsSeenRound(t *testing.T) {
	codex := "codex"
	machineID := "node-r3-live-agent"
	paneID := "w2:p1@" + machineID
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machineID)
		titles.Unlock()
	})

	// Track every UPDATE on pane_seen via a SQLite trigger.
	if _, err := db.Exec(`
		CREATE TABLE seen_updates(n INTEGER NOT NULL);
		INSERT INTO seen_updates(n) VALUES(0);
		CREATE TRIGGER tr_pane_seen_upd AFTER UPDATE ON pane_seen BEGIN
			UPDATE seen_updates SET n = n + 1;
		END;
	`); err != nil {
		t.Fatal(err)
	}
	updateCount := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT n FROM seen_updates`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var (
		mu             sync.Mutex
		paneTitle             = "before"
		compSeq        uint64 = 6
		holdWatch      atomic.Bool
		watchHeld      = make(chan struct{}, 1)
		watchRelease   = make(chan struct{})
		watchRelOnce   sync.Once
		holdNextTitles atomic.Bool
		titlesHeld     = make(chan struct{}, 1)
		titlesRelease  = make(chan struct{})
		titlesRelOnce  sync.Once
		liveAgentCalls atomic.Int32
	)
	releaseWatch := func() { watchRelOnce.Do(func() { close(watchRelease) }) }
	releaseTitles := func() { titlesRelOnce.Do(func() { close(titlesRelease) }) }
	t.Cleanup(func() {
		releaseWatch()
		releaseTitles()
	})

	nodeDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		title, seq := paneTitle, compSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", Title: &title}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	rawTunnelDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		title, seq := paneTitle, compSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", Title: &title}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	node := &Server{herdr: newHerdr("", machineID, dir), node: true}
	node.herdr.local.conn.dial = nodeDial
	nodeRoutes := node.NodeRoutes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/watch":
			fl, _ := w.(http.Flusher)
			hw := &holdNextWatchFrameWriter{
				ResponseWriter: w,
				flusher:        fl,
				ctx:            r.Context(),
				hold:           &holdWatch,
				held:           watchHeld,
				release:        watchRelease,
			}
			nodeRoutes.ServeHTTP(hw, r)
		case "/api/titles":
			if holdNextTitles.Swap(false) {
				select {
				case titlesHeld <- struct{}{}:
				default:
				}
				select {
				case <-titlesRelease:
				case <-r.Context().Done():
					return
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"sessions": map[string]paneSession{}})
		default:
			if r.URL.Path == nodeListsPath && r.URL.Query().Get("method") == "agent.list" {
				liveAgentCalls.Add(1)
			}
			nodeRoutes.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	mc := &Machine{
		ID: machineID, Name: machineID, Online: true,
		conn: &herdrConn{dial: rawTunnelDial},
		snap: &listSnap{},
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.URL.Scheme = "http"
			r.URL.Host = srv.Listener.Addr().String()
			r.RequestURI = ""
			return http.DefaultTransport.RoundTrip(r)
		})},
	}
	hubHerdr.attach(mc)
	t.Cleanup(func() { hubHerdr.detach(machineID, nil) })

	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		hubHerdr.watch(watchCtx, mc)
	}()
	t.Cleanup(func() {
		releaseWatch()
		releaseTitles()
		stopWatch()
		<-watchDone
	})

	now := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)
	hub := &Server{
		herdr: hubHerdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { return now }},
	}

	assertRow := func(label string, wantSeq uint64, wantDone, wantSeen int) {
		t.Helper()
		var gotSeq uint64
		var gotDone, gotSeen int
		if err := db.QueryRow(`SELECT completion_seq, done, seen FROM pane_seen WHERE pane = ?`, paneID).Scan(&gotSeq, &gotDone, &gotSeen); err != nil {
			t.Fatalf("%s: query pane_seen: %v", label, err)
		}
		if gotSeq != wantSeq || gotDone != wantDone || gotSeen != wantSeen {
			t.Fatalf("%s: pane_seen = (%d, %d, %d), want (%d, %d, %d)", label, gotSeq, gotDone, gotSeen, wantSeq, wantDone, wantSeen)
		}
	}

	// 1. Wait for initial watch frame (round 6 done) and mark seen.
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, wsOK := mc.snap.get("workspace.list")
		_, paneOK := mc.snap.get("pane.list")
		_, agentOK := mc.snap.get("agent.list")
		if wsOK && paneOK && agentOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial watch frame")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx := t.Context()
	if st := hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("initial state = %+v, want done", st)
	}
	rec := httptest.NewRecorder()
	hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen round 6 = %d: %s", rec.Code, rec.Body)
	}
	assertRow("after round 6 seen", 6, 1, 1)

	// 2. Change pane title while holding subsequent watch frames, then refresh pane live -> evicts agent.list.
	holdWatch.Store(true)
	mu.Lock()
	paneTitle = "after"
	mu.Unlock()
	select {
	case <-watchHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for title-change watch frame to be held")
	}
	if _, _, _, _, err := hubHerdr.PanesSnapshot(ctx); err != nil {
		t.Fatalf("uncached live PanesSnapshot: %v", err)
	}
	if _, ok := mc.snap.get("pane.list"); !ok {
		t.Fatal("pane.list should remain cached after live refresh")
	}
	if _, ok := mc.snap.get("agent.list"); ok {
		t.Fatal("agent.list should be evicted after pane title change")
	}
	if _, ok := mc.snap.get("workspace.list"); !ok {
		t.Fatal("workspace.list should remain cached after pane title change")
	}

	// 3. Request A reads cached pane.list + live agent.list (round 6), then pauses in /api/titles before observeAt.
	titles.Lock()
	delete(titles.by, machineID)
	titles.Unlock()
	holdNextTitles.Store(true)
	reqADone := make(chan PaneState, 1)
	go func() { reqADone <- hub.state(ctx) }()
	select {
	case <-titlesHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("Request A did not pause before observeAt")
	}

	// 4. Round 7 finishes; Request B reuses the same cached pane.list + fetches live agent.list (round 7) and marks seen.
	mu.Lock()
	compSeq = 7
	mu.Unlock()
	stB := hub.state(ctx)
	if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "done" || stB.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("Request B state = %+v, want done + WorkspaceLabel=remote", stB)
	}
	assertRow("after Request B", 7, 1, 0)

	rec = httptest.NewRecorder()
	hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen round 7 = %d: %s", rec.Code, rec.Body)
	}
	assertRow("after round 7 seen", 7, 1, 1)

	// 5. Resume Request A; SQLite MUST see zero UPDATEs and keep (7, 1, 1).
	updatesBeforeA := updateCount()
	releaseTitles()
	<-reqADone
	if got := updateCount(); got != updatesBeforeA {
		t.Fatalf("stale Request A triggered %d SQLite UPDATEs, want 0", got-updatesBeforeA)
	}
	assertRow("after stale Request A resumes", 7, 1, 1)

	// 6. Request C reads round 7 and stays idle with (7, 1, 1).
	stC := hub.state(ctx)
	if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" || stC.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("Request C state = %+v, want idle + WorkspaceLabel=remote", stC)
	}
	assertRow("after Request C", 7, 1, 1)
	if liveAgentCalls.Load() < 3 {
		t.Fatalf("live node agent.list calls = %d, want >= 3", liveAgentCalls.Load())
	}

	// 7. Releasing watch and advancing to round 8 proves subsequent watch frames strictly outrank live tiebreakers.
	woke, stopUpdates := hubHerdr.listsUpdates()
	defer stopUpdates()
	for len(woke) > 0 {
		<-woke
	}
	releaseWatch()
	mu.Lock()
	compSeq = 8
	mu.Unlock()
	select {
	case <-woke:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-live round 8 watch frame")
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		stD := hub.state(ctx)
		if stD.OK && len(stD.Agents) == 1 && stD.Agents[0].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("round 8 watch frame did not advance past live agent tiebreakers: state=%+v", stD)
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertRow("after round 8 watch", 8, 1, 0)
}

func TestNodeAgentFixStatusReadDoesNotBlockLivePaneList(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	var (
		holdRead    atomic.Bool
		readHeld    = make(chan struct{}, 1)
		releaseRead = make(chan struct{})
		releaseOnce sync.Once
	)
	holdRead.Store(true)
	unlockRead := func() { releaseOnce.Do(func() { close(releaseRead) }) }
	t.Cleanup(unlockRead)

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "idle", CompletionSeq: 6}}}, nil
		case "pane.read":
			if holdRead.Swap(false) {
				select {
				case readHeld <- struct{}{}:
				default:
				}
				<-releaseRead
			}
			return map[string]any{"type": "pane_read", "text": "ready"}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	node := &Server{herdr: newHerdr("", "node-a", dir), node: true}
	node.herdr.local.conn.dial = dial
	srv := httptest.NewServer(node.NodeRoutes())
	t.Cleanup(srv.Close)

	frameDone := make(chan []byte, 1)
	go func() {
		_, line := node.herdr.listsFrame(context.Background())
		frameDone <- line
	}()

	select {
	case <-readHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("listsFrame did not reach agent fixStatus pane.read")
	}

	reqCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+nodeListsPath+"?method=pane.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("live pane.list blocked by watch agent pane.read: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/lists?method=pane.list status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Panes []Pane `json:"panes"`
		Seq   uint64 `json:"seq"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode live pane.list response: %v", err)
	}
	if len(body.Panes) != 1 || body.Seq == 0 {
		t.Fatalf("live pane.list body = %+v, want 1 pane and seq > 0", body)
	}

	unlockRead()
	select {
	case line := <-frameDone:
		var frame map[string]json.RawMessage
		if err := json.Unmarshal(line, &frame); err != nil || frame["seq"] == nil || frame["agent_seq"] == nil {
			t.Fatalf("listsFrame output = %s (err=%v), want seq and agent_seq", line, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listsFrame did not complete after releasing pane.read")
	}
}
