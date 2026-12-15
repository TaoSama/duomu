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

type holdNextWatchFrameWriter struct {
	http.ResponseWriter
	flusher http.Flusher
	ctx     context.Context
	hold    *atomic.Bool
	held    chan struct{}
	release <-chan struct{}
}

func (w *holdNextWatchFrameWriter) Write(p []byte) (int, error) {
	if w.hold.Swap(false) {
		select {
		case w.held <- struct{}{}:
		default:
		}
		select {
		case <-w.release:
		case <-w.ctx.Done():
			return 0, w.ctx.Err()
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *holdNextWatchFrameWriter) Flush() {
	if w.flusher != nil {
		w.flusher.Flush()
	}
}

func TestCompletionOnlyWatchAfterLiveUpdatesAgentWithoutWaitingForHeartbeat(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	var (
		mu         sync.Mutex
		compSeq    uint64 = 6
		failRawRPC atomic.Bool
		rawWS      atomic.Int32
		rawPane    atomic.Int32
		holdNext   atomic.Bool
		frameHeld  = make(chan struct{}, 1)
		release    = make(chan struct{})
		releaseEnd sync.Once
	)
	releaseFrame := func() { releaseEnd.Do(func() { close(release) }) }
	t.Cleanup(releaseFrame)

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

	rawTunnelDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			rawWS.Add(1)
		case "pane.list":
			rawPane.Add(1)
		}
		if failRawRPC.Load() {
			return nil, &HerdrError{Code: "tunnel_error", Message: "raw rpc blocked"}
		}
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

	node := &Server{herdr: newHerdr("", "node-a", dir), node: true}
	node.herdr.local.conn.dial = nodeDial
	nodeRoutes := node.NodeRoutes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/watch" {
			fl, _ := w.(http.Flusher)
			hw := &holdNextWatchFrameWriter{
				ResponseWriter: w,
				flusher:        fl,
				ctx:            r.Context(),
				hold:           &holdNext,
				held:           frameHeld,
				release:        release,
			}
			nodeRoutes.ServeHTTP(hw, r)
			return
		}
		nodeRoutes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	mc := &Machine{
		ID: "node-a", Name: "node-a", Online: true,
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
	t.Cleanup(func() { hubHerdr.detach("node-a", nil) })

	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		hubHerdr.watch(watchCtx, mc)
	}()
	t.Cleanup(func() {
		releaseFrame()
		stopWatch()
		<-watchDone
	})

	now := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)
	hub := &Server{
		herdr: hubHerdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { return now }},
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
	st := hub.state(ctx)
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" || st.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("initial state = %+v, want done + WorkspaceLabel=remote", st)
	}
	rec := httptest.NewRecorder()
	hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	if st = hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
		t.Fatalf("state after seen = %+v, want idle", st)
	}

	// 2. Round 7 finishes with identical pane display; hold the node's watch frame on the wire.
	holdNext.Store(true)
	mu.Lock()
	compSeq = 7
	mu.Unlock()
	select {
	case <-frameHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for round 7 watch frame to be sampled")
	}

	// 3. A later-sampled live pane.list arrives at hub first and advances maxNodeSeq ahead of the held watch frame.
	_, answered, liveVer, _, err := hubHerdr.PanesSnapshot(ctx)
	if err != nil {
		t.Fatalf("uncached PanesSnapshot: %v", err)
	}
	liveSeq := liveVer["node-a"].Seq
	if !answered["node-a"] || liveSeq < 3 {
		t.Fatalf("live PanesSnapshot answered=%v seq=%d, want true and seq>=3", answered["node-a"], liveSeq)
	}

	// 4. Block raw tunnel RPCs and release the earlier-sampled watch frame (round 7) on the same stream.
	rawWS.Store(0)
	rawPane.Store(0)
	failRawRPC.Store(true)
	woke, stopUpdates := hubHerdr.listsUpdates()
	defer stopUpdates()
	for len(woke) > 0 {
		<-woke
	}
	releaseFrame()

	// Must accept the newer agent.list immediately without waiting for the 10s watch heartbeat.
	select {
	case <-woke:
	case <-time.After(2 * time.Second):
		t.Fatal("delayed watch frame with newer completion_seq was rejected instead of updating agent.list")
	}

	st = hub.state(ctx)
	if !st.OK || len(st.Agents) != 1 {
		t.Fatalf("state after delayed round 7 watch = %+v, want 1 agent", st)
	}
	if st.Agents[0].Status != "done" {
		t.Fatalf("status after delayed round 7 watch = %q, want %q", st.Agents[0].Status, "done")
	}
	if st.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("WorkspaceLabel = %q, want %q", st.Agents[0].WorkspaceLabel, "remote")
	}
	if rawWS.Load() != 0 || rawPane.Load() != 0 {
		t.Fatalf("unexpected raw tunnel RPCs: ws=%d pane=%d", rawWS.Load(), rawPane.Load())
	}
	if _, _, paneSeq, fresh := mc.snap.getWithMeta("pane.list"); !fresh || paneSeq < liveSeq {
		t.Fatalf("pane.list regressed after delayed watch frame: fresh=%v seq=%d, want true and >=%d", fresh, paneSeq, liveSeq)
	}

	var dbCompSeq uint64
	var dbDone, dbSeen int
	if err := db.QueryRow(`SELECT completion_seq, done, seen FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&dbCompSeq, &dbDone, &dbSeen); err != nil {
		t.Fatalf("query pane_seen: %v", err)
	}
	if dbCompSeq != 7 || dbDone != 1 || dbSeen != 0 {
		t.Fatalf("pane_seen = (compSeq=%d, done=%d, seen=%d), want (7, 1, 0)", dbCompSeq, dbDone, dbSeen)
	}
}

func TestDelayedPreChangeWatchCannotReinsertEvictedAgentAfterLivePaneChange(t *testing.T) {
	s := &listSnap{}
	ws1 := []byte(`{"workspaces":[{"workspace_id":"w2@node-a","label":"remote"}]}`)
	paneWorking := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"working"}]}`)
	agentWorking := []byte(`{"agents":[{"pane_id":"w2:p1@node-a","agent_status":"working","completion_seq":6}]}`)
	s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws1,
		"pane.list":      paneWorking,
		"agent.list":     agentWorking,
	}, 1)

	// Live pane.list at seq 3 observes a real pane change -> updates pane.list and evicts agent.list with floor 3.
	paneDone := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"done"}]}`)
	s.reconcileLiveNodeSeq(3, "pane.list", paneDone, time.Now(), false)
	if _, ok := s.get("agent.list"); ok {
		t.Fatal("agent.list should be evicted after live pane change")
	}

	// Delayed pre-change watch frame at seq 2 must NOT downgrade pane.list or re-insert stale agent.list.
	changed, accepted := s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws1,
		"pane.list":      paneWorking,
		"agent.list":     agentWorking,
	}, 2)
	if !accepted || changed {
		t.Fatalf("delayed seq 2 watch: changed=%v accepted=%v, want false/true", changed, accepted)
	}
	if rawPane, _, seq, fresh := s.getWithMeta("pane.list"); !fresh || seq != 3 || !bytes.Equal(rawPane, paneDone) {
		t.Fatalf("pane.list after delayed seq 2: fresh=%v seq=%d raw=%s, want true/3/%s", fresh, seq, rawPane, paneDone)
	}
	if _, ok := s.get("agent.list"); ok {
		t.Fatal("delayed seq 2 watch wrongly re-inserted evicted stale agent.list")
	}
	if _, _, seq, fresh := s.getWithMeta("workspace.list"); !fresh || seq != 2 {
		t.Fatalf("workspace.list after delayed seq 2: fresh=%v seq=%d, want true/2", fresh, seq)
	}

	// Subsequent post-change watch frame at seq 4 updates all three lists cleanly.
	agentDone := []byte(`{"agents":[{"pane_id":"w2:p1@node-a","agent_status":"done","completion_seq":7}]}`)
	changed, accepted = s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws1,
		"pane.list":      paneDone,
		"agent.list":     agentDone,
	}, 4)
	if !accepted || !changed {
		t.Fatalf("post-change seq 4 watch: changed=%v accepted=%v, want true/true", changed, accepted)
	}
	if rawAgent, _, seq, fresh := s.getWithMeta("agent.list"); !fresh || seq != 4 || !bytes.Equal(rawAgent, agentDone) {
		t.Fatalf("agent.list after seq 4: fresh=%v seq=%d raw=%s, want true/4/%s", fresh, seq, rawAgent, agentDone)
	}
}

func TestStaleWatchClearedOnLiveReconcileRejectsPreLiveFrame(t *testing.T) {
	s := &listSnap{}
	ws := []byte(`{"workspaces":[]}`)
	pane := []byte(`{"panes":[]}`)
	agent := []byte(`{"agents":[]}`)
	s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws,
		"pane.list":      pane,
		"agent.list":     agent,
	}, 1)

	s.mu.Lock()
	s.at = time.Now().Add(-watchStale - time.Second)
	s.mu.Unlock()

	s.reconcileLiveNodeSeq(5, "pane.list", pane, time.Now(), false)

	// Pre-live watch frame seq 2 must be rejected and must not resurrect the expired watch cache.
	if changed, accepted := s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws,
		"pane.list":      pane,
		"agent.list":     agent,
	}, 2); changed || accepted {
		t.Fatalf("pre-live seq 2 after stale watch: changed=%v accepted=%v, want false/false", changed, accepted)
	}
	if _, ok := s.get("workspace.list"); ok {
		t.Fatal("stale watch cache was resurrected by pre-live watch frame")
	}

	// Post-live watch frame seq 6 re-establishes the cache.
	if changed, accepted := s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": ws,
		"pane.list":      pane,
		"agent.list":     agent,
	}, 6); !changed || !accepted {
		t.Fatalf("post-live seq 6 watch: changed=%v accepted=%v, want true/true", changed, accepted)
	}
}
