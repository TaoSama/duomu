package duomu

import (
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

func setupSeenUpdateCounter(t *testing.T, db *sql.DB) func() int {
	t.Helper()
	if _, err := db.Exec(`
		CREATE TABLE seen_updates(n INTEGER NOT NULL);
		INSERT INTO seen_updates(n) VALUES(0);
		CREATE TRIGGER tr_pane_seen_upd AFTER UPDATE ON pane_seen BEGIN
			UPDATE seen_updates SET n = n + 1;
		END;
	`); err != nil {
		t.Fatal(err)
	}
	return func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT n FROM seen_updates`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

func assertSeenRowState(t *testing.T, db *sql.DB, paneID, label string, wantSeq uint64, wantDone, wantSeen int) {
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

func waitForWatchCache(t *testing.T, snap *listSnap) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, wsOK := snap.get("workspace.list")
		_, paneOK := snap.get("pane.list")
		_, agentOK := snap.get("agent.list")
		if wsOK && paneOK && agentOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for watch cache")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type agentSeqLoopback struct {
	t           *testing.T
	machineID   string
	paneID      string
	db          *sql.DB
	hub         *Server
	mc          *Machine
	updateCount func() int

	mu           sync.Mutex
	paneTitle    string
	wsNumber     int
	compSeq      uint64
	holdWatch    atomic.Bool
	watchHeld    chan []byte
	watchRelease chan struct{}
	watchRelOnce sync.Once
	holdAgentA   atomic.Bool
	agentAHeld   chan struct{}
	agentARel    chan struct{}
	agentARel1   sync.Once
	holdTitles   atomic.Bool
	titlesHeld   chan struct{}
	titlesRel    chan struct{}
	titlesRel1   sync.Once
}

func newAgentSeqLoopback(t *testing.T, machineID string) *agentSeqLoopback {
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

	h := &agentSeqLoopback{
		t:            t,
		machineID:    machineID,
		paneID:       "w2:p1@" + machineID,
		db:           db,
		updateCount:  setupSeenUpdateCounter(t, db),
		paneTitle:    "before",
		wsNumber:     2,
		compSeq:      6,
		watchHeld:    make(chan []byte, 1),
		watchRelease: make(chan struct{}),
		agentAHeld:   make(chan struct{}, 1),
		agentARel:    make(chan struct{}),
		titlesHeld:   make(chan struct{}, 1),
		titlesRel:    make(chan struct{}),
	}

	dial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		h.mu.Lock()
		title, num, seq := h.paneTitle, h.wsNumber, h.compSeq
		h.mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{{ID: "w2", Label: "remote", Number: num}}}, nil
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
	node.herdr.local.conn.dial = dial
	nodeRoutes := node.NodeRoutes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/watch":
			fl, _ := w.(http.Flusher)
			nodeRoutes.ServeHTTP(&captureWatchFrameWriter{
				ResponseWriter: w, flusher: fl, ctx: r.Context(),
				hold: &h.holdWatch, held: h.watchHeld, release: h.watchRelease,
			}, r)
		case "/api/titles":
			if h.holdTitles.Swap(false) {
				select {
				case h.titlesHeld <- struct{}{}:
				default:
				}
				select {
				case <-h.titlesRel:
				case <-r.Context().Done():
					return
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"sessions": map[string]paneSession{}})
		case nodeListsPath:
			if r.URL.Query().Get("method") == "agent.list" && h.holdAgentA.Swap(false) {
				select {
				case h.agentAHeld <- struct{}{}:
				default:
				}
				select {
				case <-h.agentARel:
				case <-r.Context().Done():
					return
				}
			}
			nodeRoutes.ServeHTTP(w, r)
		default:
			nodeRoutes.ServeHTTP(w, r)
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
		h.releaseWatch()
		h.releaseAgentA()
		h.releaseTitles()
		stopWatch()
		<-watchDone
	})

	h.hub = &Server{
		herdr: hubHerdr, home: dir,
		sup:  &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen: seenPanes{now: func() time.Time { return time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC) }},
	}
	waitForWatchCache(t, h.mc.snap)
	return h
}

func (h *agentSeqLoopback) releaseWatch()  { h.watchRelOnce.Do(func() { close(h.watchRelease) }) }
func (h *agentSeqLoopback) releaseAgentA() { h.agentARel1.Do(func() { close(h.agentARel) }) }
func (h *agentSeqLoopback) releaseTitles() { h.titlesRel1.Do(func() { close(h.titlesRel) }) }

func (h *agentSeqLoopback) markSeen() {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.hub.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+h.paneID+`"}`)))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
}

type captureWatchFrameWriter struct {
	http.ResponseWriter
	flusher http.Flusher
	ctx     context.Context
	hold    *atomic.Bool
	held    chan []byte
	release <-chan struct{}
}

func (w *captureWatchFrameWriter) Write(p []byte) (int, error) {
	if w.hold.Swap(false) {
		cp := append([]byte(nil), p...)
		select {
		case w.held <- cp:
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

func (w *captureWatchFrameWriter) Flush() {
	if w.flusher != nil {
		w.flusher.Flush()
	}
}

func TestDualLiveAgentInversionNeverRewindsSeenRound(t *testing.T) {
	h := newAgentSeqLoopback(t, "node-r4-dual-live-inv")
	ctx := t.Context()

	if st := h.hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("initial state = %+v, want done", st)
	}
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 6 seen", 6, 1, 1)

	// Hold watch, change pane title, and refresh pane live to evict agent.list.
	h.holdWatch.Store(true)
	h.mu.Lock()
	h.paneTitle = "after"
	h.mu.Unlock()
	select {
	case <-h.watchHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for title-change watch frame")
	}
	if _, _, _, _, err := h.hub.herdr.PanesSnapshot(ctx); err != nil {
		t.Fatalf("live PanesSnapshot: %v", err)
	}
	if _, ok := h.mc.snap.get("agent.list"); ok {
		t.Fatal("agent.list should be evicted after pane title change")
	}

	// Request A starts first on hub, paused before reaching node's agent.list sampler.
	h.holdAgentA.Store(true)
	reqADone := make(chan PaneState, 1)
	go func() { reqADone <- h.hub.state(ctx) }()
	select {
	case <-h.agentAHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("Request A did not pause before node agent.list")
	}

	// Request B starts second, samples round 6 FIRST on node, then pauses in /api/titles.
	titles.Lock()
	delete(titles.by, h.machineID)
	titles.Unlock()
	h.holdTitles.Store(true)
	reqBDone := make(chan PaneState, 1)
	go func() { reqBDone <- h.hub.state(ctx) }()
	select {
	case <-h.titlesHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("Request B did not pause before observeAt")
	}

	// Advance herdr to round 7; release A so it samples round 7 AFTER B, commits, and is marked seen.
	h.mu.Lock()
	h.compSeq = 7
	h.mu.Unlock()
	h.releaseAgentA()
	stA := <-reqADone
	if !stA.OK || len(stA.Agents) != 1 || stA.Agents[0].Status != "done" {
		t.Fatalf("Request A state = %+v, want done", stA)
	}
	assertSeenRowState(t, h.db, h.paneID, "after Request A", 7, 1, 0)
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 7 seen", 7, 1, 1)

	// Release B (earlier round 6 sample); MUST trigger 0 SQLite UPDATEs and keep (7, 1, 1).
	updatesBeforeB := h.updateCount()
	h.releaseTitles()
	<-reqBDone
	if got := h.updateCount(); got != updatesBeforeB {
		t.Fatalf("earlier live Request B triggered %d SQLite UPDATEs, want 0", got-updatesBeforeB)
	}
	assertSeenRowState(t, h.db, h.paneID, "after earlier Request B resumes", 7, 1, 1)

	stC := h.hub.state(ctx)
	if !stC.OK || len(stC.Agents) != 1 || stC.Agents[0].Status != "idle" || stC.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("follow-up state = %+v, want idle + WorkspaceLabel=remote", stC)
	}
}

func TestDelayedSequencedWatchCannotRewindLiveAgentSeenRound(t *testing.T) {
	h := newAgentSeqLoopback(t, "node-r4-delayed-watch")
	ctx := t.Context()

	if st := h.hub.state(ctx); !st.OK || len(st.Agents) != 1 || st.Agents[0].Status != "done" {
		t.Fatalf("initial state = %+v, want done", st)
	}
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 6 seen", 6, 1, 1)

	// Evict agent.list via live pane change (retry once if watch polled in between).
	var livePaneSeq uint64
	for attempt := 0; attempt < 3; attempt++ {
		h.mu.Lock()
		h.paneTitle = "after-" + string(rune('a'+attempt))
		h.mu.Unlock()
		_, _, liveVer, _, err := h.hub.herdr.PanesSnapshot(ctx)
		if err != nil {
			t.Fatalf("live PanesSnapshot: %v", err)
		}
		livePaneSeq = liveVer[h.machineID].Seq
		if _, ok := h.mc.snap.get("agent.list"); !ok {
			break
		}
	}
	if _, ok := h.mc.snap.get("agent.list"); ok {
		t.Fatal("agent.list should be evicted after live pane change")
	}

	// Trigger a higher-pane-seq watch frame (still round 6) and hold it before HTTP write.
	h.holdWatch.Store(true)
	h.mu.Lock()
	h.wsNumber = 3
	h.mu.Unlock()
	var heldFrame []byte
	select {
	case heldFrame = <-h.watchHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for round 6 watch frame to be held")
	}
	var heldMeta struct {
		Seq      uint64 `json:"seq"`
		AgentSeq uint64 `json:"agent_seq"`
	}
	if err := json.Unmarshal(heldFrame, &heldMeta); err != nil {
		t.Fatalf("decode held watch frame: %v", err)
	}
	if heldMeta.Seq <= livePaneSeq || heldMeta.AgentSeq == 0 {
		t.Fatalf("held watch meta = %+v, want seq > %d and agent_seq > 0", heldMeta, livePaneSeq)
	}

	// Advance herdr to round 7; hub fetches live agent.list (round 7) and marks it seen.
	h.mu.Lock()
	h.compSeq = 7
	h.mu.Unlock()
	st7 := h.hub.state(ctx)
	if !st7.OK || len(st7.Agents) != 1 || st7.Agents[0].Status != "done" {
		t.Fatalf("live round 7 state = %+v, want done", st7)
	}
	assertSeenRowState(t, h.db, h.paneID, "after live round 7", 7, 1, 0)
	h.markSeen()
	assertSeenRowState(t, h.db, h.paneID, "after round 7 seen", 7, 1, 1)

	// Release delayed watch frame (higher pane seq, older round 6 agent_seq).
	woke, stopUpdates := h.hub.herdr.listsUpdates()
	defer stopUpdates()
	for len(woke) > 0 {
		<-woke
	}
	updatesBeforeWatch := h.updateCount()
	h.releaseWatch()
	select {
	case <-woke:
	case <-time.After(3 * time.Second):
		t.Fatal("delayed watch frame did not wake workspace/pane update")
	}

	// Next state must keep round 7 idle with zero SQLite UPDATEs.
	stAfter := h.hub.state(ctx)
	if !stAfter.OK || len(stAfter.Agents) != 1 || stAfter.Agents[0].Status != "idle" || stAfter.Agents[0].WorkspaceLabel != "remote" {
		t.Fatalf("state after delayed watch = %+v, want idle + WorkspaceLabel=remote", stAfter)
	}
	if got := h.updateCount(); got != updatesBeforeWatch {
		t.Fatalf("delayed watch frame triggered %d SQLite UPDATEs, want 0", got-updatesBeforeWatch)
	}
	assertSeenRowState(t, h.db, h.paneID, "after delayed watch frame", 7, 1, 1)

	// Subsequent round 8 watch frame must repopulate agent.list and report done.
	h.mu.Lock()
	h.compSeq = 8
	h.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st8 := h.hub.state(ctx)
		if st8.OK && len(st8.Agents) == 1 && st8.Agents[0].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("round 8 watch did not report done: %+v", st8)
		}
		time.Sleep(20 * time.Millisecond)
	}
	assertSeenRowState(t, h.db, h.paneID, "after round 8 watch", 8, 1, 0)
}
