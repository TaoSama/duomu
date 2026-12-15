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

func TestConcurrentStateSamePaneVerOlderAgentNeverRewindsSeenRound(t *testing.T) {
	codex := "codex"
	machineID := "node-r2-concurrent"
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

	var (
		mu             sync.Mutex
		compSeq        uint64 = 6
		holdNextWatch  atomic.Bool
		watchHeld      = make(chan struct{}, 1)
		watchRelease   = make(chan struct{})
		watchRelOnce   sync.Once
		holdNextTitles atomic.Bool
		titlesHeld     = make(chan struct{}, 1)
		titlesRelease  = make(chan struct{})
		titlesRelOnce  sync.Once
	)
	releaseWatch := func() { watchRelOnce.Do(func() { close(watchRelease) }) }
	releaseTitles := func() { titlesRelOnce.Do(func() { close(titlesRelease) }) }
	t.Cleanup(func() {
		releaseWatch()
		releaseTitles()
	})

	nodeDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		seq := compSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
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
				hold:           &holdNextWatch,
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
			nodeRoutes.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	mc := &Machine{
		ID: machineID, Name: machineID, Online: true,
		conn: &herdrConn{dial: nodeDial},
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

	now := time.Date(2026, 12, 8, 22, 0, 0, 0, time.UTC)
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

	// 1. Wait for initial watch frame (round 6 done) and mark round 6 seen.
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

	// 2. Round 7 finishes; hold the round 7 watch frame on the wire, then let live pane.list advance seq.
	holdNextWatch.Store(true)
	mu.Lock()
	compSeq = 7
	mu.Unlock()
	select {
	case <-watchHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for round 7 watch frame")
	}
	if _, _, liveVer, _, err := hubHerdr.PanesSnapshot(ctx); err != nil || liveVer[machineID].Seq < 3 {
		t.Fatalf("uncached live PanesSnapshot: err=%v ver=%+v", err, liveVer[machineID])
	}

	// 3. Request A reads live paneVer + cached round 6 agentVer, then pauses inside /api/titles before observeAt.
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

	// 4. Release round 7 watch frame so agent.list advances while pane.list keeps the same live seq.
	woke, stopUpdates := hubHerdr.listsUpdates()
	defer stopUpdates()
	for len(woke) > 0 {
		<-woke
	}
	releaseWatch()
	select {
	case <-woke:
	case <-time.After(2 * time.Second):
		t.Fatal("round 7 watch frame did not wake updates")
	}

	// 5. Request B observes round 7 with the same paneVer + newer agentVer, then human marks round 7 seen.
	stB := hub.state(ctx)
	if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "done" {
		t.Fatalf("Request B state = %+v, want done", stB)
	}
	assertRow("after Request B", 7, 1, 0)

	rec = httptest.NewRecorder()
	hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen round 7 = %d: %s", rec.Code, rec.Body)
	}
	assertRow("after round 7 seen", 7, 1, 1)

	// 6. Resume Request A; its older cached agent sample MUST NOT rewind SQLite to (6, 1, 0).
	releaseTitles()
	<-reqADone
	assertRow("after stale Request A resumes", 7, 1, 1)

	// 7. Subsequent state read MUST keep round 7 idle and SQLite (7, 1, 1).
	stC := hub.state(ctx)
	if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" {
		t.Fatalf("Request C state = %+v, want idle", stC)
	}
	assertRow("after Request C", 7, 1, 1)
}

func TestSeenPanesAgentVersionRejectsStaleRoundEvenWithHigherPaneVersion(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 22, 30, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	pane := "w2:p1@node-a"
	// Commit round 7 with paneVer=(1,3), agentVer=(1,2) and mark seen.
	st, _ := sp.observeAt(pane, "done", seenRound{CompletionSeq: 7, HasAgent: true, AgentVer: listVersion{Epoch: 1, Seq: 2}}, listVersion{Epoch: 1, Seq: 3})
	if st != "done" {
		t.Fatalf("round 7 status = %q, want done", st)
	}
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Older agentVer=(1,1) with same paneVer=(1,3) OR higher paneVer=(1,4) must stay read-only.
	for _, pv := range []listVersion{{Epoch: 1, Seq: 3}, {Epoch: 1, Seq: 4}} {
		got, _ := sp.observeAt(pane, "done", seenRound{CompletionSeq: 6, HasAgent: true, AgentVer: listVersion{Epoch: 1, Seq: 1}}, pv)
		if got != "idle" {
			t.Fatalf("stale agentVer with paneVer %+v returned %q, want idle", pv, got)
		}
	}

	var gotSeq uint64
	var gotDone, gotSeen int
	if err := db.QueryRow(`SELECT completion_seq, done, seen FROM pane_seen WHERE pane = ?`, pane).Scan(&gotSeq, &gotDone, &gotSeen); err != nil {
		t.Fatal(err)
	}
	if gotSeq != 7 || gotDone != 1 || gotSeen != 1 {
		t.Fatalf("pane_seen = (%d, %d, %d), want (7, 1, 1)", gotSeq, gotDone, gotSeen)
	}

	// Live unversioned agent.list (zero AgentVer) with newer paneVer=(1,5) still advances cleanly.
	now = now.Add(time.Minute)
	if got, _ := sp.observeAt(pane, "done", seenRound{CompletionSeq: 8, HasAgent: true}, listVersion{Epoch: 1, Seq: 5}); got != "done" {
		t.Fatalf("live unversioned round 8 status = %q, want done", got)
	}

	// New attachment epoch (Epoch 2 > Epoch 1) resets sequence space cleanly.
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if got, _ := sp.observeAt(pane, "done", seenRound{CompletionSeq: 9, HasAgent: true, AgentVer: listVersion{Epoch: 2, Seq: 1}}, listVersion{Epoch: 2, Seq: 1}); got != "done" {
		t.Fatalf("new epoch round 9 status = %q, want done", got)
	}
}
