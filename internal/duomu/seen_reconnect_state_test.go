package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSeenPanesReconnectEndToEndStateAndTitles(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})

	machineID := "mac-reconn-e2e-" + t.Name()
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machineID)
		titles.Unlock()
	})

	type titlesGate struct {
		started chan struct{}
		release chan struct{}
	}
	var (
		nextGate   *titlesGate
		mu         sync.Mutex
		now        = time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		remStatus  = "done"
		remSeq     = uint64(5)
		remSession = "sess-1"
		remActAt   = now.Add(-2 * time.Minute)
		remHumanAt = now.Add(-3 * time.Minute)
	)
	codex := "codex"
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
	remoteDial := pipeHerdrDial(func(method string) (any, *HerdrError) {
		mu.Lock()
		st, seq := remStatus, remSeq
		mu.Unlock()
		switch method {
		case "workspace.list":
			return map[string]any{"workspaces": []Workspace{{ID: "w1", Label: "mac", Number: 1}}}, nil
		case "pane.list":
			return map[string]any{"panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st}}}, nil
		case "agent.list":
			return map[string]any{"agents": []Agent{{PaneID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: st, CompletionSeq: seq}}}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})

	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/titles" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		sess, act, hum, gate := remSession, remActAt, remHumanAt, nextGate
		nextGate = nil
		mu.Unlock()
		if gate != nil {
			close(gate.started)
			select {
			case <-gate.release:
			case <-r.Context().Done():
				return
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sessions": map[string]paneSession{
				"w1:p1": {Title: "demo", Session: sess, HumanAt: hum, ActivityAt: act},
			},
		}); err != nil {
			t.Errorf("write node titles: %v", err)
		}
	}))
	t.Cleanup(nodeSrv.Close)
	holdNextTitles := func() (waitStarted, release func()) {
		t.Helper()
		gate := &titlesGate{started: make(chan struct{}), release: make(chan struct{})}
		mu.Lock()
		nextGate = gate
		mu.Unlock()
		release = sync.OnceFunc(func() { close(gate.release) })
		t.Cleanup(release)
		return func() {
			t.Helper()
			select {
			case <-gate.started:
			case <-time.After(2 * time.Second):
				t.Fatal("node did not receive titles request")
			}
		}, release
	}

	nodeClient := &http.Client{Transport: rewriteNodeTransport{target: nodeSrv.URL, base: nodeSrv.Client().Transport}}
	herdr := newHerdr("", "hub", dir)
	herdr.local.conn.dial = localDial
	attachNode := func() *Machine {
		m := &Machine{
			ID: machineID, Name: "macbook", Online: true, Since: time.Now(),
			conn:   &herdrConn{dial: remoteDial},
			client: nodeClient,
		}
		herdr.attach(m)
		return m
	}

	s := &Server{
		herdr: herdr,
		home:  dir,
		sup:   &Super{db: db, st: &State{Workers: map[string]*Worker{}}},
		seen:  seenPanes{now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }},
	}

	waitTitlesSince := func(since time.Time) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_, _, fetched := s.titlesForVersionAt(machineID, context.Background())
			titles.Lock()
			loading := titles.by[machineID].loading
			titles.Unlock()
			if !loading && !fetched.Before(since) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("titles for %s did not refresh after %v", machineID, since)
	}

	paneID := "w1:p1@" + machineID
	findPane := func(ps PaneState) AgentView {
		for _, a := range ps.Agents {
			if a.PaneID == paneID {
				return a
			}
		}
		t.Fatalf("pane %s missing from state: %+v", paneID, ps.Agents)
		return AgentView{}
	}

	// 1. Connect, observe unread round 5, mark seen via /api/seen.
	m1 := attachNode()
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("initial status = %q, want done", a.Status)
	}
	waitTitlesSince(m1.Since)
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	rec := httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after seen = %q, want idle", a.Status)
	}

	// 2. Reconnect with session wobble while CompletionSeq stays 5 -> stays idle.
	herdr.detach(machineID, m1)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSession = "sess-wobble"
	mu.Unlock()
	m2 := attachNode()
	_ = s.state(context.Background())
	waitTitlesSince(m2.Since)
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after reconnect with session wobble = %q, want idle", a.Status)
	}

	// Start a refresh on the old connection and hold its response across
	// reattachment. Its response must not count as the new connection's titles.
	waitOld, releaseOld := holdNextTitles()
	forgetMachineTitles(machineID)
	_, oldVersion, _ := s.titlesForVersionAt(machineID, context.Background())
	waitOld()

	// 3. Let state observe the reset CompletionSeq before any new titles.
	herdr.detach(machineID, m2)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSession = "sess-1"
	remSeq = 1
	mu.Unlock()
	m3 := attachNode()
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("first reconnect state with reset sequence and pending titles = %q, want idle", a.Status)
	}
	checkStoredSeen := func(wantSeq uint64, wantSeen bool) {
		t.Helper()
		var seq uint64
		var seen bool
		if err := db.QueryRow("SELECT completion_seq, seen FROM pane_seen WHERE pane=?", paneID).Scan(&seq, &seen); err != nil {
			t.Fatal(err)
		}
		if seq != wantSeq || seen != wantSeen {
			t.Fatalf("persisted completion = (%d, %v), want (%d, %v)", seq, seen, wantSeq, wantSeen)
		}
	}
	checkStoredSeen(5, true)

	waitFresh, releaseFresh := holdNextTitles()
	releaseOld()
	deadline := time.Now().Add(2 * time.Second)
	for {
		titles.Lock()
		cache := titles.by[machineID]
		version, loading := cache.version, cache.loading
		titles.Unlock()
		if !loading {
			if version != oldVersion {
				t.Fatalf("old connection's response published as version %d, want %d", version, oldVersion)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old connection's titles request did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("reconnect while first fresh titles are pending = %q, want idle", a.Status)
	}
	waitFresh()
	releaseFresh()
	waitTitlesSince(m3.Since)
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after fresh titles confirm unchanged ActivityAt = %q, want idle", a.Status)
	}
	checkStoredSeen(1, true)

	// 4. Genuine short turn after grace window with stale cached ActivityAt -> immediately done.
	mu.Lock()
	now = now.Add(time.Hour)
	remStatus = "working"
	mu.Unlock()
	_ = s.state(context.Background())
	mu.Lock()
	now = now.Add(3 * time.Second)
	remStatus = "done"
	remSeq = 2
	mu.Unlock()
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("genuine post-grace short turn with cached ActivityAt = %q, want done", a.Status)
	}

	// 5. Mark seen, disconnect; while offline a REAL new turn modifies transcript (ActivityAt > SeenAt).
	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	rec = httptest.NewRecorder()
	s.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", bytes.NewBufferString(`{"pane":"`+paneID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
	herdr.detach(machineID, m3)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSeq = 3
	remActAt = now.Add(-time.Minute)
	mu.Unlock()
	waitNewActivity, releaseNewActivity := holdNextTitles()
	m4 := attachNode()
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("first reconnect state before offline activity is known = %q, want idle", a.Status)
	}
	waitNewActivity()
	releaseNewActivity()
	waitTitlesSince(m4.Since)
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("real offline activity after titles refresh = %q, want done", a.Status)
	}
	checkStoredSeen(3, false)
}

type rewriteNodeTransport struct {
	target string
	base   http.RoundTripper
}

func (rt rewriteNodeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	u, err := http.NewRequestWithContext(r.Context(), r.Method, rt.target+r.URL.RequestURI(), r.Body)
	if err != nil {
		return nil, err
	}
	clone.URL = u.URL
	clone.Host = u.Host
	return rt.base.RoundTrip(clone)
}
