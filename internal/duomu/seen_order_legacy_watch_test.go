package duomu

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type legacyWatchLoopback struct {
	t           *testing.T
	machineID   string
	paneID      string
	db          *sql.DB
	hub         *Server
	mc          *Machine
	mu          sync.Mutex
	compSeq     uint64
	allowWatch  atomic.Bool
	watchSingle atomic.Bool
	watchMu     sync.Mutex
	watchCancel context.CancelFunc
	onRemote    func(method string) (any, *HerdrError, bool)
	onLocal     func(method string) (any, *HerdrError, bool)
}

func newLegacyWatchLoopback(t *testing.T, machineID string) *legacyWatchLoopback {
	t.Helper()
	codex := "codex"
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

	h := &legacyWatchLoopback{
		t:         t,
		machineID: machineID,
		paneID:    "w2:p1@" + machineID,
		db:        db,
		compSeq:   6,
	}
	h.allowWatch.Store(true)

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		h.mu.Lock()
		fn, seq := h.onRemote, h.compSeq
		h.mu.Unlock()
		if fn != nil {
			if res, herr, handled := fn(method); handled {
				return res, herr
			}
		}
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "legacy", Number: 2}}}, nil
		case "pane.list":
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done"}}}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: "done", CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	localDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		h.mu.Lock()
		fn := h.onLocal
		h.mu.Unlock()
		if fn != nil {
			if res, herr, handled := fn(method); handled {
				return res, herr
			}
		}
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
	node.herdr.local.conn.dial = dial

	// Legacy node: strips seq/agent_seq & X-Collie-List-Seq from watch, returns 404 on /api/lists.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/watch":
			if !h.allowWatch.Load() {
				http.Error(w, "watch down", http.StatusServiceUnavailable)
				return
			}
			fl, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			fl.Flush()
			streamCtx, cancel := context.WithCancel(r.Context())
			h.watchMu.Lock()
			h.watchCancel = cancel
			h.watchMu.Unlock()
			defer cancel()
			for {
				_, line := node.herdr.listsFrame(streamCtx)
				sc := bufio.NewScanner(bytes.NewReader(line))
				if sc.Scan() {
					var m map[string]json.RawMessage
					if json.Unmarshal(sc.Bytes(), &m) == nil {
						delete(m, "seq")
						delete(m, "agent_seq")
						stripped, _ := json.Marshal(m)
						if _, err := w.Write(append(stripped, '\n')); err != nil {
							return
						}
						fl.Flush()
					}
				}
				if h.watchSingle.Load() {
					<-streamCtx.Done()
					return
				}
				select {
				case <-streamCtx.Done():
					return
				case <-time.After(watchEvery):
				}
			}
		case "/api/titles":
			writeJSON(w, http.StatusOK, map[string]any{"sessions": map[string]paneSession{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	hubHerdr := newHerdr("", "hub", dir)
	hubHerdr.local.conn.dial = localDial
	h.mc = &Machine{
		ID: machineID, Name: machineID, Online: true,
		conn: &herdrConn{dial: dial},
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
	t.Cleanup(func() { hubHerdr.detach(machineID, nil) })

	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		hubHerdr.watch(watchCtx, h.mc)
	}()
	t.Cleanup(func() {
		stopWatch()
		h.watchMu.Lock()
		if h.watchCancel != nil {
			h.watchCancel()
		}
		h.watchMu.Unlock()
		<-watchDone
	})

	h.hub = &Server{
		herdr: hubHerdr, home: dir,
		sup:  &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen: seenPanes{now: func() time.Time { return time.Date(2026, 12, 8, 23, 50, 0, 0, time.UTC) }},
	}
	waitForWatchCache(t, h.mc.snap)
	return h
}

func (h *legacyWatchLoopback) markSeen() {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+h.paneID+`"}`)))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
}

func (h *legacyWatchLoopback) dropWatchAndWaitClear() {
	h.t.Helper()
	h.allowWatch.Store(false)
	h.watchMu.Lock()
	if h.watchCancel != nil {
		h.watchCancel()
	}
	h.watchMu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := h.mc.snap.get("pane.list"); !ok {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatal("watch cache did not clear after disconnect")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLegacySequencelessWatchDisconnectReportsNewRound(t *testing.T) {
	h := newLegacyWatchLoopback(t, "node-r4-legacy-watch")
	ctx := t.Context()

	if st := h.hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("initial legacy watch state = %+v, want done", st)
	}
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after legacy round 6 seen", 6, 1, 1)

	h.dropWatchAndWaitClear()

	h.mu.Lock()
	h.compSeq = 7
	h.mu.Unlock()
	st7 := h.hub.state(ctx)
	if !st7.OK || len(st7.Agents) != 1 || st7.Agents[0].Status != "done" {
		t.Fatalf("legacy RPC fallback round 7 state = %+v, want done", st7)
	}
	assertSeenRowState(t, h.db, h.paneID, "after legacy RPC round 7", 7, 1, 0)
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after legacy round 7 seen", 7, 1, 1)

	h.mu.Lock()
	h.compSeq = 8
	h.mu.Unlock()
	st8 := h.hub.state(ctx)
	if !st8.OK || len(st8.Agents) != 1 || st8.Agents[0].Status != "done" {
		t.Fatalf("legacy RPC fallback round 8 state = %+v, want done", st8)
	}
	assertSeenRowState(t, h.db, h.paneID, "after legacy RPC round 8", 8, 1, 0)

	h.mu.Lock()
	h.compSeq = 9
	h.mu.Unlock()
	h.allowWatch.Store(true)
	waitForWatchCache(t, h.mc.snap)
	st9 := h.hub.state(ctx)
	if !st9.OK || len(st9.Agents) != 1 || st9.Agents[0].Status != "done" {
		t.Fatalf("legacy watch reconnect round 9 state = %+v, want done", st9)
	}
	assertSeenRowState(t, h.db, h.paneID, "after legacy watch reconnect round 9", 9, 1, 0)
}

func TestLegacySequencelessWatchReconnectAfterAbortedConcurrentPane(t *testing.T) {
	h := newLegacyWatchLoopback(t, "node-r5-legacy-abort")
	ctx := t.Context()

	if st := h.hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("initial legacy state = %+v, want done", st)
	}
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 6 seen", 6, 1, 1)

	h.dropWatchAndWaitClear()

	var (
		paneStage      atomic.Int32
		paneADone      = make(chan struct{}, 1)
		remoteBHeld    = make(chan struct{}, 1)
		failRemoteB    = make(chan struct{})
		failRemoteB1   sync.Once
		holdLocalPane  atomic.Bool
		localPaneHeld  = make(chan struct{}, 1)
		releaseLocal   = make(chan struct{})
		releaseLocal1  sync.Once
		holdAgentA     atomic.Bool
		agentAHeld     = make(chan struct{}, 1)
		releaseAgentA  = make(chan struct{})
		releaseAgentA1 sync.Once
	)
	unlockLocal := func() { releaseLocal1.Do(func() { close(releaseLocal) }) }
	unlockFailB := func() { failRemoteB1.Do(func() { close(failRemoteB) }) }
	unlockAgentA := func() { releaseAgentA1.Do(func() { close(releaseAgentA) }) }
	t.Cleanup(func() {
		unlockLocal()
		unlockFailB()
		unlockAgentA()
	})

	h.mu.Lock()
	h.onRemote = func(method string) (any, *HerdrError, bool) {
		switch method {
		case "pane.list":
			n := paneStage.Add(1)
			if n == 1 {
				select {
				case paneADone <- struct{}{}:
				default:
				}
				return nil, nil, false
			}
			if n == 2 {
				select {
				case remoteBHeld <- struct{}{}:
				default:
				}
				<-failRemoteB
				return nil, &HerdrError{Code: "io", Message: "pane rpc failed"}, true
			}
		case "agent.list":
			if holdAgentA.Swap(false) {
				select {
				case agentAHeld <- struct{}{}:
				default:
				}
				<-releaseAgentA
			}
		}
		return nil, nil, false
	}
	h.onLocal = func(method string) (any, *HerdrError, bool) {
		if method == "pane.list" && holdLocalPane.Swap(false) {
			select {
			case localPaneHeld <- struct{}{}:
			default:
			}
			<-releaseLocal
		}
		return nil, nil, false
	}
	h.mu.Unlock()

	// 1. Request A completes remote pane.list (seq 2) while local pane.list pauses before A's agent.list.
	h.mu.Lock()
	h.compSeq = 7
	h.mu.Unlock()
	holdLocalPane.Store(true)
	reqADone := make(chan PaneState, 1)
	go func() { reqADone <- h.hub.state(ctx) }()
	for _, ch := range []chan struct{}{paneADone, localPaneHeld} {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("Request A did not pause between remote pane.list and agent.list")
		}
	}

	// 2. Request B reserves remote pane.list seq 3 and pauses inside the RPC before failing.
	reqBDone := make(chan PaneState, 1)
	go func() { reqBDone <- h.hub.state(ctx) }()
	select {
	case <-remoteBHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("Request B did not enter remote pane.list")
	}

	// 3. Release Request A into agent.list while B holds uncommitted seq 3 in flight.
	holdAgentA.Store(true)
	unlockLocal()
	select {
	case <-agentAHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("Request A did not enter remote agent.list")
	}

	// 4. Fail Request B so abortLivePaneList(3) rolls back seq 3, then finish Request A and mark round 7 seen.
	unlockFailB()
	<-reqBDone
	unlockAgentA()
	stA := <-reqADone
	if !stA.OK || len(stA.Agents) != 1 || stA.Agents[0].Status != "done" {
		t.Fatalf("Request A round 7 state = %+v, want done", stA)
	}
	assertSeenRowState(t, h.db, h.paneID, "after Request A round 7", 7, 1, 0)
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 7 seen", 7, 1, 1)

	// 5. Reconnect sequence-less watch with a SINGLE frame carrying round 8; first frame MUST report done immediately.
	h.mu.Lock()
	h.compSeq = 8
	h.mu.Unlock()
	h.watchSingle.Store(true)
	h.allowWatch.Store(true)
	waitForWatchCache(t, h.mc.snap)
	st8 := h.hub.state(ctx)
	if !st8.OK || len(st8.Agents) != 1 || st8.Agents[0].Status != "done" {
		t.Fatalf("first reconnect frame round 8 state = %+v, want done", st8)
	}
	assertSeenRowState(t, h.db, h.paneID, "after single reconnect frame round 8", 8, 1, 0)
}
