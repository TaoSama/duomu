package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type nodeSeqHarness struct {
	t           *testing.T
	dir         string
	db          *sql.DB
	hub         *Server
	node        *Server
	mc          *Machine
	mu          sync.Mutex
	now         time.Time
	status      string
	compSeq     uint64
	empty       bool
	liveCalls   atomic.Int32
	watchOpened chan struct{}
	watchFrames chan []byte
	holdLive    atomic.Bool
	liveHeld    chan struct{}
	releaseLive chan struct{}
}

func newNodeSeqHarness(t *testing.T) *nodeSeqHarness {
	t.Helper()
	codex := "codex"
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	h := &nodeSeqHarness{
		t:           t,
		dir:         dir,
		db:          db,
		now:         time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC),
		status:      "working",
		compSeq:     6,
		watchOpened: make(chan struct{}, 1),
		watchFrames: make(chan []byte, 8),
		liveHeld:    make(chan struct{}, 1),
		releaseLive: make(chan struct{}),
	}

	remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		h.mu.Lock()
		st, seq, empty := h.status, h.compSeq, h.empty
		h.mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "rem", Number: 2}}}, nil
		case "pane.list":
			if empty {
				return map[string]any{"type": "pane_list", "panes": []Pane{}}, nil
			}
			return map[string]any{"type": "pane_list", "panes": []Pane{{ID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			if empty {
				return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
			}
			return map[string]any{"type": "agent_list", "agents": []Agent{{PaneID: "w2:p1", WorkspaceID: "w2", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	h.node = &Server{herdr: newHerdr("", "node-a", dir), node: true}
	h.node.herdr.local.conn.dial = remoteDial
	nodeRoutes := h.node.NodeRoutes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/watch":
			fl, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", 500)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set(nodeListSeqHeader, "1")
			w.WriteHeader(http.StatusOK)
			fl.Flush()
			select {
			case h.watchOpened <- struct{}{}:
			default:
			}
			for {
				select {
				case <-r.Context().Done():
					return
				case frame := <-h.watchFrames:
					_, _ = w.Write(frame)
					fl.Flush()
				}
			}
		case nodeListsPath:
			h.liveCalls.Add(1)
			rec := httptest.NewRecorder()
			nodeRoutes.ServeHTTP(rec, r)
			if h.holdLive.Swap(false) {
				select {
				case h.liveHeld <- struct{}{}:
				default:
				}
				<-h.releaseLive
			}
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		default:
			http.NotFound(w, r)
		}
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
		conn: &herdrConn{dial: remoteDial},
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

	select {
	case <-h.watchOpened:
	case <-time.After(2 * time.Second):
		t.Fatal("watch stream did not open")
	}

	h.hub = &Server{
		herdr: hubHerdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }},
	}
	return h
}

func (h *nodeSeqHarness) setRemote(status string, seq uint64, empty bool) {
	h.mu.Lock()
	h.now = h.now.Add(time.Minute)
	h.status, h.compSeq, h.empty = status, seq, empty
	h.mu.Unlock()
}

func (h *nodeSeqHarness) sampleWatchFrame() []byte {
	_, line := h.node.herdr.listsFrame(context.Background())
	return line
}

func (h *nodeSeqHarness) markSeen(pane string) {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+pane+`"}`)))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
}

func (h *nodeSeqHarness) assertSeenRow(pane string, wantDone, wantSeen int) {
	h.t.Helper()
	var d, s int
	if err := h.db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = ?`, pane).Scan(&d, &s); err != nil {
		h.t.Fatalf("pane_seen row missing for %s: %v", pane, err)
	}
	if d != wantDone || s != wantSeen {
		h.t.Fatalf("pane_seen %s = (%d,%d), want (%d,%d)", pane, d, s, wantDone, wantSeen)
	}
}

func TestNodeSeqCrossPathAllFourOrderings(t *testing.T) {
	staleVariants := []struct {
		name  string
		empty bool
	}{
		{name: "empty", empty: true},
		{name: "working", empty: false},
	}

	for _, sv := range staleVariants {
		t.Run("watch-first-live-arrives-first/"+sv.name, func(t *testing.T) {
			h := newNodeSeqHarness(t)
			h.setRemote("working", 6, sv.empty)
			staleWatch := h.sampleWatchFrame()

			h.setRemote("done", 7, false)
			h.hub.herdr.RememberRun("w2:p1@node-a", "gpt-5", "high")
			st := h.hub.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
				t.Fatalf("live state = %+v, want done", st)
			}
			h.markSeen("w2:p1@node-a")

			// Deliver older watch frame; hub must reject it without breaking the watch stream.
			h.watchFrames <- staleWatch
			// Follow with a newer round 7 frame on the same stream to prove stream stays healthy and ordered.
			woke, stop := h.hub.herdr.listsUpdates()
			defer stop()
			h.watchFrames <- h.sampleWatchFrame()
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("newer watch frame was not accepted on the same stream")
			}

			st = h.hub.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
				t.Fatalf("after rejected stale watch + newer round 7, state = %+v, want idle", st)
			}
			h.assertSeenRow("w2:p1@node-a", 1, 1)
			if run, ok := h.hub.herdr.Run("w2:p1@node-a"); !ok || *run != [2]string{"gpt-5", "high"} {
				t.Fatalf("run metadata lost: ok=%v run=%v", ok, run)
			}

			// Genuine close on same stream prunes both SQLite and run metadata.
			h.setRemote("working", 7, true)
			h.watchFrames <- h.sampleWatchFrame()
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("close watch frame did not wake updates")
			}
			h.hub.state(context.Background())
			var d, s int
			if err := h.db.QueryRow(`SELECT done, seen FROM pane_seen WHERE pane = 'w2:p1@node-a'`).Scan(&d, &s); err != sql.ErrNoRows {
				t.Fatalf("genuine close did not prune pane_seen: err=%v (%d,%d)", err, d, s)
			}
			if _, ok := h.hub.herdr.Run("w2:p1@node-a"); ok {
				t.Fatal("genuine close did not prune run metadata")
			}
		})

		t.Run("watch-first-watch-arrives-first-during-live/"+sv.name, func(t *testing.T) {
			h := newNodeSeqHarness(t)
			h.setRemote("working", 6, sv.empty)
			staleWatch := h.sampleWatchFrame()

			// Herdr advances to round 7 done; live /api/lists samples newer done and pauses on wire.
			h.setRemote("done", 7, false)
			h.holdLive.Store(true)
			liveDone := make(chan PaneState, 1)
			go func() { liveDone <- h.hub.state(context.Background()) }()
			<-h.liveHeld

			// Deliver the older watch frame while newer live RPC is in flight.
			woke, stop := h.hub.herdr.listsUpdates()
			defer stop()
			h.watchFrames <- staleWatch
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("older watch frame did not reach hub")
			}

			// Release newer live response; it MUST beat the older watch frame and show done.
			close(h.releaseLive)
			st := <-liveDone
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
				t.Fatalf("newer live state overridden by older watch: %+v", st)
			}
			h.markSeen("w2:p1@node-a")
			h.assertSeenRow("w2:p1@node-a", 1, 1)

			// Newer watch frame confirming round 7 keeps idle.
			h.watchFrames <- h.sampleWatchFrame()
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("follow-up round 7 watch frame not accepted")
			}
			st = h.hub.state(context.Background())
			if !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "idle" {
				t.Fatalf("follow-up state = %+v, want idle", st)
			}
		})

		t.Run("live-first-watch-arrives-first-during-live/"+sv.name, func(t *testing.T) {
			h := newNodeSeqHarness(t)
			h.setRemote("working", 6, sv.empty)
			h.holdLive.Store(true)
			reqADone := make(chan PaneState, 1)
			go func() { reqADone <- h.hub.state(context.Background()) }()
			<-h.liveHeld

			// Herdr advances to round 7 done; newer watch arrives and commits while A is paused.
			h.setRemote("done", 7, false)
			woke, stop := h.hub.herdr.listsUpdates()
			defer stop()
			h.watchFrames <- h.sampleWatchFrame()
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("newer watch frame did not reach hub")
			}
			stB := h.hub.state(context.Background())
			if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "done" {
				t.Fatalf("reqB state = %+v, want done", stB)
			}
			if got := h.liveCalls.Load(); got != 1 {
				t.Fatalf("reqB should use watch cache without extra live call: got %d", got)
			}
			h.markSeen("w2:p1@node-a")
			h.hub.herdr.RememberRun("w2:p1@node-a", "gpt-5", "high")

			// Release earlier live response; SQLite and run metadata MUST survive intact.
			close(h.releaseLive)
			<-reqADone

			h.assertSeenRow("w2:p1@node-a", 1, 1)
			if run, ok := h.hub.herdr.Run("w2:p1@node-a"); !ok || *run != [2]string{"gpt-5", "high"} {
				t.Fatalf("earlier live response pruned run metadata: ok=%v run=%v", ok, run)
			}
			stC := h.hub.state(context.Background())
			if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" {
				t.Fatalf("after earlier live response, round 7 resurrected: %+v", stC)
			}
		})

		t.Run("live-first-live-arrives-first/"+sv.name, func(t *testing.T) {
			h := newNodeSeqHarness(t)
			h.setRemote("working", 6, sv.empty)
			stA := h.hub.state(context.Background())
			if !stA.OK {
				t.Fatalf("initial live state failed: %+v", stA)
			}

			h.setRemote("done", 7, false)
			woke, stop := h.hub.herdr.listsUpdates()
			defer stop()
			h.watchFrames <- h.sampleWatchFrame()
			select {
			case <-woke:
			case <-time.After(2 * time.Second):
				t.Fatal("newer watch frame did not reach hub")
			}
			stB := h.hub.state(context.Background())
			if !stB.OK || len(stB.Agents) != 1 || stB.Agents[0].Status != "done" {
				t.Fatalf("newer watch state = %+v, want done", stB)
			}
		})
	}
}
