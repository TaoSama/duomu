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

type watchCacheHarness struct {
	hub        *Server
	node       *Server
	mc         *Machine
	mu         sync.Mutex
	status     string
	compSeq    uint64
	revision   uint64
	focused    bool
	failRawRPC atomic.Bool
	rawWS      atomic.Int32
	rawPane    atomic.Int32
	rawAgent   atomic.Int32
	nodeLists  atomic.Int32
}

func newWatchCacheHarness(t *testing.T) *watchCacheHarness {
	t.Helper()
	codex := "codex"
	dir := t.TempDir()
	h := &watchCacheHarness{status: "done", compSeq: 7}

	nodeDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		h.mu.Lock()
		st, seq, rev, foc := h.status, h.compSeq, h.revision, h.focused
		h.mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, Revision: rev, Focused: foc}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	rawTunnelDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			h.rawWS.Add(1)
		case "pane.list":
			h.rawPane.Add(1)
		case "agent.list":
			h.rawAgent.Add(1)
		}
		if h.failRawRPC.Load() {
			return nil, &HerdrError{Code: "tunnel_error", Message: "raw rpc blocked"}
		}
		h.mu.Lock()
		st, seq := h.status, h.compSeq
		h.mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	h.node = &Server{herdr: newHerdr("", "node-a", dir), node: true}
	h.node.herdr.local.conn.dial = nodeDial
	nodeRoutes := h.node.NodeRoutes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeListsPath {
			h.nodeLists.Add(1)
		}
		nodeRoutes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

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

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	h.mc = &Machine{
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
	hubHerdr.attach(h.mc)
	t.Cleanup(func() { hubHerdr.detach("node-a", nil) })

	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		hubHerdr.watch(watchCtx, h.mc)
	}()
	t.Cleanup(func() {
		stopWatch()
		<-watchDone
	})

	h.hub = &Server{herdr: hubHerdr, home: dir}

	deadline := time.Now().Add(5 * time.Second)
	for {
		_, wsOK := h.mc.snap.get("workspace.list")
		_, paneOK := h.mc.snap.get("pane.list")
		_, agentOK := h.mc.snap.get("agent.list")
		if wsOK && paneOK && agentOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial watch frame")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return h
}

func TestHealthyWatchPreservesListsAfterUncachedLivePaneQuery(t *testing.T) {
	h := newWatchCacheHarness(t)
	ctx := t.Context()

	h.rawWS.Store(0)
	h.rawPane.Store(0)
	h.rawAgent.Store(0)
	h.nodeLists.Store(0)

	// Bump volatile terminal fields (Revision/Focused) that watchLists ignores;
	// uncached live pane.list advances node seq while sidebar-visible state is unchanged.
	h.mu.Lock()
	h.revision = 42
	h.focused = true
	h.mu.Unlock()

	panes, answered, liveVer, _, err := h.hub.herdr.PanesSnapshot(ctx)
	if err != nil {
		t.Fatalf("uncached PanesSnapshot: %v", err)
	}
	if !answered["node-a"] || len(panes) != 1 || panes[0].ID != "w2:p1@node-a" {
		t.Fatalf("unexpected uncached PanesSnapshot: panes=%+v answered=%+v", panes, answered)
	}
	if got := h.nodeLists.Load(); got != 1 {
		t.Fatalf("node /api/lists calls = %d, want 1", got)
	}
	liveSeq := liveVer["node-a"].Seq
	if liveSeq < 2 {
		t.Fatalf("live node seq = %d, want >= 2", liveSeq)
	}

	// Three consecutive cached display reads must serve all three lists from cache.
	viewCtx := withCachedLists(ctx)
	for i := 0; i < 3; i++ {
		ws, err := h.hub.herdr.Workspaces(viewCtx)
		if err != nil {
			t.Fatalf("read %d Workspaces: %v", i, err)
		}
		if len(ws) != 1 || ws[0].Label != "remote" {
			t.Fatalf("read %d workspaces = %+v, want label remote", i, ws)
		}
		vp, _, ver, _, err := h.hub.herdr.PanesSnapshot(viewCtx)
		if err != nil {
			t.Fatalf("read %d PanesSnapshot: %v", i, err)
		}
		if len(vp) != 1 || vp[0].ID != "w2:p1@node-a" || ver["node-a"].Seq < liveSeq {
			t.Fatalf("read %d panes=%+v ver=%+v, want seq>=%d", i, vp, ver["node-a"], liveSeq)
		}
		agents, err := h.hub.herdr.Agents(viewCtx)
		if err != nil {
			t.Fatalf("read %d Agents: %v", i, err)
		}
		if len(agents) != 1 || agents[0].PaneID != "w2:p1@node-a" {
			t.Fatalf("read %d agents = %+v", i, agents)
		}
	}

	if h.rawWS.Load() != 0 || h.rawPane.Load() != 0 || h.rawAgent.Load() != 0 {
		t.Fatalf("unexpected raw tunnel RPCs after uncached pane query: ws=%d pane=%d agent=%d",
			h.rawWS.Load(), h.rawPane.Load(), h.rawAgent.Load())
	}
	if got := h.nodeLists.Load(); got != 1 {
		t.Fatalf("extra /api/lists calls during cached display reads: got %d total, want 1", got)
	}
}

func TestHealthyWatchPreservesSidebarLabelWhenRawRPCFailsAfterLiveQuery(t *testing.T) {
	h := newWatchCacheHarness(t)
	ctx := t.Context()

	initial := h.hub.state(ctx)
	if !initial.OK || len(initial.Agents) != 1 || initial.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("initial state = %+v, want WorkspaceLabel=remote", initial)
	}

	h.rawWS.Store(0)
	h.rawPane.Store(0)
	h.rawAgent.Store(0)

	if _, _, _, _, err := h.hub.herdr.PanesSnapshot(ctx); err != nil {
		t.Fatalf("uncached PanesSnapshot: %v", err)
	}

	// Block raw tunnel RPCs while watch remains healthy; sidebar state must still use cached lists.
	h.failRawRPC.Store(true)
	after := h.hub.state(ctx)
	if !after.OK {
		t.Fatalf("state after live pane query = %+v, want OK=true", after)
	}
	if len(after.Agents) != 1 || after.Agents[0].PaneID != "w2:p1@node-a" {
		t.Fatalf("state agents = %+v, want w2:p1@node-a", after.Agents)
	}
	if after.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("WorkspaceLabel = %q, want %q", after.Agents[0].WorkspaceLabel, "remote")
	}
	if h.rawWS.Load() != 0 || h.rawPane.Load() != 0 {
		t.Fatalf("unexpected raw tunnel RPCs while watch healthy: ws=%d pane=%d",
			h.rawWS.Load(), h.rawPane.Load())
	}
}

func TestLivePaneChangeUpdatesPaneDropsStaleAgentKeepsWorkspace(t *testing.T) {
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	var rawWS, rawAgent atomic.Int32
	rawTunnelDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			rawWS.Add(1)
			return nil, &HerdrError{Code: "tunnel_error", Message: "workspace rpc should not run"}
		case "agent.list":
			rawAgent.Add(1)
			return map[string]any{"type": "agent_list", "agents": []Agent{{
				PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7,
			}}}, nil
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

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	mc := &Machine{
		ID: "node-a", Name: "node-a", Online: true,
		conn: &herdrConn{dial: rawTunnelDial},
		snap: &listSnap{},
	}
	hubHerdr.attach(mc)
	t.Cleanup(func() { hubHerdr.detach("node-a", nil) })

	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	hub := &Server{
		herdr: hubHerdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { return now }},
	}

	wsRaw := suffixIDs(mustMarshalJSON(t, map[string]any{
		"workspaces": []Workspace{{ID: "w2", Label: "remote", Number: 2}},
	}), "node-a")
	paneWorking := suffixIDs(mustMarshalJSON(t, map[string]any{
		"panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working"}},
	}), "node-a")
	agentWorking := suffixIDs(mustMarshalJSON(t, map[string]any{
		"agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "working", CompletionSeq: 6}},
	}), "node-a")
	mc.snap.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      paneWorking,
		"agent.list":     agentWorking,
	}, 1)

	// Live pane.list observes status change working -> done at seq 2 before watch catches up.
	paneDone := suffixIDs(mustMarshalJSON(t, map[string]any{
		"panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", Revision: 9}},
		"seq":   2,
	}), "node-a")
	mc.snap.reconcileLiveNodeSeq(2, "pane.list", paneDone, time.Now(), false)

	if _, ok := mc.snap.get("workspace.list"); !ok {
		t.Fatal("workspace.list was evicted on pane status change")
	}
	if _, _, seq, fresh := mc.snap.getWithMeta("pane.list"); !fresh || seq != 2 {
		t.Fatalf("pane.list after live change: fresh=%v seq=%d, want true/2", fresh, seq)
	}
	if _, ok := mc.snap.get("agent.list"); ok {
		t.Fatal("stale agent.list should be evicted when pane.list changes")
	}

	// Server.state keeps workspace label from cache and fetches fresh agent.list (CompletionSeq=7).
	st := hub.state(t.Context())
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" || st.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("state after live change = %+v, want done + WorkspaceLabel=remote", st)
	}
	if rawWS.Load() != 0 {
		t.Fatalf("raw workspace.list RPCs = %d, want 0", rawWS.Load())
	}
	if rawAgent.Load() < 1 {
		t.Fatalf("raw agent.list RPCs = %d, want >= 1", rawAgent.Load())
	}

	// Mark seen, then deliver matching watch frame at seq 3; round 7 must remain idle.
	rec := httptest.NewRecorder()
	hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"w2:p1@node-a"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	agentDone := suffixIDs(mustMarshalJSON(t, map[string]any{
		"agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: 7}},
	}), "node-a")
	paneDoneNorm := suffixIDs(mustMarshalJSON(t, map[string]any{
		"panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}},
	}), "node-a")
	changed, accepted := mc.snap.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      paneDoneNorm,
		"agent.list":     agentDone,
	}, 3)
	if !accepted || !changed {
		t.Fatalf("watch frame seq 3: changed=%v accepted=%v, want true/true", changed, accepted)
	}
	st = hub.state(t.Context())
	if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
		t.Fatalf("state after watch catch-up = %+v, want idle", st)
	}
}

func TestStaleWatchExpiresPerMethodPaneOverride(t *testing.T) {
	s := &listSnap{}
	paneRaw := []byte(`{"panes":[]}`)
	wsRaw := []byte(`{"workspaces":[]}`)
	s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      paneRaw,
	}, 1)
	s.reconcileLiveNodeSeq(2, "pane.list", paneRaw, time.Now(), false)

	if _, _, seq, fresh := s.getWithMeta("pane.list"); !fresh || seq != 2 {
		t.Fatalf("pane.list before stale: fresh=%v seq=%d, want true/2", fresh, seq)
	}
	if _, _, seq, fresh := s.getWithMeta("workspace.list"); !fresh || seq != 1 {
		t.Fatalf("workspace.list before stale: fresh=%v seq=%d, want true/1", fresh, seq)
	}

	// Simulate watch stream stalling past watchStale even though live updated pane.list recently.
	s.mu.Lock()
	s.at = time.Now().Add(-watchStale - time.Second)
	s.mu.Unlock()

	if _, _, _, fresh := s.getWithMeta("pane.list"); fresh {
		t.Fatal("pane.list stayed fresh after watch stream went stale")
	}
	if _, _, _, fresh := s.getWithMeta("workspace.list"); fresh {
		t.Fatal("workspace.list stayed fresh after watch stream went stale")
	}
}

func TestReconcileLiveNodeSeqAdoptsNewerPerMethodOverride(t *testing.T) {
	s := &listSnap{}
	wsRaw := []byte(`{"workspaces":[]}`)
	pane1 := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"working"}]}`)
	pane3 := []byte(`{"panes":[{"pane_id":"w2:p1@node-a","agent_status":"done"}]}`)
	s.setForSeq(0, map[string]json.RawMessage{
		"workspace.list": wsRaw,
		"pane.list":      pane1,
	}, 1)
	s.reconcileLiveNodeSeq(3, "pane.list", pane3, time.Now(), false)

	newer, _, newerSeq, superseded := s.reconcileLiveNodeSeq(2, "pane.list", pane1, time.Now(), true)
	if !superseded || newerSeq != 3 || !bytes.Equal(newer, pane3) {
		t.Fatalf("stale live seq 2 got superseded=%v seq=%d raw=%s, want true/3/%s", superseded, newerSeq, newer, pane3)
	}

	// If a raw-RPC live response deleted pane.list at seq 4, an older live response must not adopt an older entry.
	s.reconcileLiveNodeSeq(4, "pane.list", nil, time.Now(), false)
	if _, _, _, superseded := s.reconcileLiveNodeSeq(2, "pane.list", pane1, time.Now(), true); superseded {
		t.Fatal("stale live seq 2 unexpectedly adopted deleted pane.list entry")
	}
	if _, _, seq, fresh := s.getWithMeta("workspace.list"); !fresh || seq != 1 {
		t.Fatalf("workspace.list should remain cached after nil-raw pane reconcile: fresh=%v seq=%d", fresh, seq)
	}
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
