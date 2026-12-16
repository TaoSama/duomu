package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSessionActivityAt(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}

	if got := sessionActivityAt("", mt); !got.IsZero() {
		t.Fatalf("empty path = %v, want zero", got)
	}
	if got := sessionActivityAt(filepath.Join(dir, "missing.jsonl"), mt); !got.IsZero() {
		t.Fatalf("missing file = %v, want zero", got)
	}
	older := mt.Add(-5 * time.Minute)
	if got := sessionActivityAt(p, older); !got.Equal(mt) {
		t.Fatalf("mtime > human = %v, want %v", got, mt)
	}
	newer := mt.Add(5 * time.Minute)
	if got := sessionActivityAt(p, newer); !got.Equal(newer) {
		t.Fatalf("human > mtime = %v, want %v", got, newer)
	}
}

func TestSeenPanesReconnectSuppressesReplayWithOldActivity(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	sp.attachDB(db)

	const pane = "w1:p1@mac"
	actT := now.Add(-1 * time.Minute)

	// Epoch 1 baseline and round 5 completion, then marked seen.
	sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 4, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})

	now = now.Add(time.Minute)
	st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 1, Seq: 2})
	if st != "done" {
		t.Fatalf("round 5 before seen = %q, want done", st)
	}
	now = now.Add(time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Machine disconnects and reconnects 20m later on Epoch 2 with herdr resetting CompletionSeq to 1.
	now = now.Add(20 * time.Minute)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 1})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("reconnect reset seq with old ActivityAt = (%q, %v), want (idle, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	// Even outside the grace window, a spurious CompletionSeq bump with unchanged ActivityAt stays idle.
	now = now.Add(reconnectSeenGrace + 2*time.Minute)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 2})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("post-grace replay with old ActivityAt = (%q, %v), want (idle, zero)", st, ds)
	}

	// Reload from SQLite: adopted CompletionSeq=2 and seen=1 persist cleanly.
	reloaded := &seenPanes{now: func() time.Time { return now.Add(time.Minute) }}
	reloaded.attachDB(db)
	st, ds = reloaded.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 3})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("after reload = (%q, %v), want (idle, zero)", st, ds)
	}
}

func TestSeenPanesReconnectSuppressesStatusFlicker(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	const pane = "w1:p1@mac"
	actT := now.Add(-2 * time.Minute)

	sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Reconnect on Epoch 2: brief idle/working flicker then done again with old ActivityAt.
	now = now.Add(10 * time.Minute)
	sp.observeAt(pane, "working", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	now = now.Add(2 * time.Second)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true, ActivityAt: actT}, listVersion{Epoch: 2, Seq: 2})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("reconnect working->done flicker with old ActivityAt = (%q, %v), want (idle, zero)", st, ds)
	}

	// Reconnect on Epoch 3: flicker with missing ActivityAt and non-advancing seq inside grace stays idle.
	now = now.Add(10 * time.Minute)
	sp.observeAt(pane, "idle", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true}, listVersion{Epoch: 3, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 3, Seq: 1}}, 3, map[string]bool{"mac": true})

	now = now.Add(5 * time.Second)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 6, HasAgent: true}, listVersion{Epoch: 3, Seq: 2})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("reconnect idle->done flicker without ActivityAt inside grace = (%q, %v), want (idle, zero)", st, ds)
	}
}

func TestSeenPanesReconnectMissingActivityRespectsGrace(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	const pane = "w1:p1@mac"

	sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 5, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Reconnect on Epoch 2 without ActivityAt: within grace window, herdr seq reset is suppressed.
	now = now.Add(5 * time.Minute)
	st, _ := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 2, Seq: 1})
	if st != "idle" {
		t.Fatalf("inside grace without ActivityAt (reset seq) = %q, want idle", st)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})

	// After grace window expires, a new CompletionSeq without ActivityAt is treated as unread.
	now = now.Add(reconnectSeenGrace + time.Second)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true}, listVersion{Epoch: 2, Seq: 2})
	if st != "done" || !ds.Equal(now) {
		t.Fatalf("after grace without ActivityAt = (%q, %v), want (done, %v)", st, ds, now)
	}
}

func TestSeenPanesReconnectNewActivityBecomesUnread(t *testing.T) {
	now := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}
	const pane = "w1:p1@mac"
	act1 := now.Add(-time.Minute)

	sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 1, Seq: 1}}, 1, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	seenAt := now
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 1: Fresh ActivityAt > seenAt arrives immediately on reconnect -> unread.
	now = now.Add(10 * time.Minute)
	act2 := seenAt.Add(5 * time.Minute)
	st, ds := sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: act2}, listVersion{Epoch: 2, Seq: 1})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("offline new activity on baseline = (%q, %v), want (done, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 2, Seq: 1}}, 2, map[string]bool{"mac": true})
	now = now.Add(time.Minute)
	seenAt = now
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 2: On Epoch 3 pass 1, herdr seq resets (2 -> 1) while ActivityAt is missing
	// (titles refresh still in flight), then pass 2 delivers fresh ActivityAt > seenAt -> flips to unread.
	now = now.Add(10 * time.Minute)
	st, _ = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 3, Seq: 1})
	if st != "idle" {
		t.Fatalf("pass 1 awaiting titles = %q, want idle", st)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 3, Seq: 1}}, 3, map[string]bool{"mac": true})

	now = now.Add(time.Second)
	act3 := seenAt.Add(3 * time.Minute)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 1, HasAgent: true, ActivityAt: act3}, listVersion{Epoch: 3, Seq: 2})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("pass 2 fresh ActivityAt > seenAt = (%q, %v), want (done, zero)", st, ds)
	}
	now = now.Add(time.Minute)
	seenAt = now
	if err := sp.mark(pane); err != nil {
		t.Fatal(err)
	}

	// Case 3: On Epoch 4 pass 1, spurious wake bump (1 -> 2) arrives before titles refresh
	// (ActivityAt zero), then pass 2 delivers old ActivityAt <= seenAt -> reconciles back to idle.
	now = now.Add(10 * time.Minute)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true}, listVersion{Epoch: 4, Seq: 1})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("pass 1 higher seq awaiting titles = (%q, %v), want (done, zero)", st, ds)
	}
	sp.finishSyncAt(map[string]bool{pane: true}, map[string]bool{"mac": true}, map[string]listVersion{"mac": {Epoch: 4, Seq: 1}}, 4, map[string]bool{"mac": true})

	now = now.Add(time.Second)
	st, ds = sp.observeAt(pane, "done", seenRound{Session: "s1", CompletionSeq: 2, HasAgent: true, ActivityAt: act3}, listVersion{Epoch: 4, Seq: 2})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("pass 2 old ActivityAt <= seenAt = (%q, %v), want (idle, zero)", st, ds)
	}
}

func TestSeenPanesReconnectPreservesUnreadAndPreDisconnectWork(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	sp := &seenPanes{now: func() time.Time { return now }}

	// Pane A: round 1 read, round 2 UNREAD -> must stay unread on reconnect even if CompletionSeq resets.
	const paneA = "w1:p1@mac"
	// Pane B: clicked while working (never done) -> must become unread when finished after reconnect.
	const paneB = "w1:p2@mac"
	// Pane C: round 1 read, started working BEFORE disconnect, finishes right after reconnect without ActivityAt.
	const paneC = "w1:p3@mac"

	act1 := now.Add(-time.Minute)
	sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 1, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.observeAt(paneB, "working", seenRound{Session: "sb", CompletionSeq: 0, HasAgent: true}, listVersion{Epoch: 1, Seq: 1})
	sp.observeAt(paneC, "done", seenRound{Session: "sc", CompletionSeq: 1, HasAgent: true, ActivityAt: act1}, listVersion{Epoch: 1, Seq: 1})
	sp.finishSyncAt(
		map[string]bool{paneA: true, paneB: true, paneC: true},
		map[string]bool{"mac": true},
		map[string]listVersion{"mac": {Epoch: 1, Seq: 1}},
		1,
		map[string]bool{"mac": true},
	)

	now = now.Add(time.Minute)
	_ = sp.mark(paneA)
	_ = sp.mark(paneB) // clicked while working
	_ = sp.mark(paneC)

	// Pane A finishes unread round 2; Pane C starts working before disconnect.
	now = now.Add(time.Minute)
	if st, _ := sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 2, HasAgent: true, ActivityAt: now}, listVersion{Epoch: 1, Seq: 2}); st != "done" {
		t.Fatalf("paneA round 2 = %q, want done", st)
	}
	sp.observeAt(paneC, "working", seenRound{Session: "sc", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 1, Seq: 2})

	// Reconnect on Epoch 2 without ActivityAt (worst case).
	now = now.Add(2 * time.Minute)
	if st, _ := sp.observeAt(paneA, "done", seenRound{Session: "sa", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("unread paneA suppressed on reconnect: got %q, want done", st)
	}
	if st, _ := sp.observeAt(paneB, "done", seenRound{Session: "sb", CompletionSeq: 1, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("working-clicked paneB suppressed on reconnect: got %q, want done", st)
	}
	if st, _ := sp.observeAt(paneC, "done", seenRound{Session: "sc", CompletionSeq: 2, HasAgent: true}, listVersion{Epoch: 2, Seq: 1}); st != "done" {
		t.Fatalf("pre-disconnect working paneC suppressed on reconnect: got %q, want done", st)
	}
}

func TestSeenPanesReconnectEndToEndStateAndTitles(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	machineID := "mac-reconn-e2e-" + t.Name()
	t.Cleanup(func() {
		titles.Lock()
		delete(titles.by, machineID)
		titles.Unlock()
	})

	var (
		mu         sync.Mutex
		now        = time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		remStatus  = "done"
		remSeq     = uint64(5)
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
		act, hum := remActAt, remHumanAt
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessions": map[string]paneSession{
				"w1:p1": {Title: "demo", Session: "sess-1", HumanAt: hum, ActivityAt: act},
			},
		})
	}))
	defer nodeSrv.Close()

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
	st := s.state(context.Background())
	if a := findPane(st); a.Status != "done" {
		t.Fatalf("initial status = %q, want done", a.Status)
	}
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

	// 2. Disconnect node, then reconnect with herdr CompletionSeq reset to 1 and unchanged transcript ActivityAt.
	herdr.detach(machineID, m1)
	s.state(context.Background())

	mu.Lock()
	now = now.Add(15 * time.Minute)
	remSeq = 1
	mu.Unlock()
	m2 := attachNode()
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("after reconnect with reset CompletionSeq = %q, want idle", a.Status)
	}

	// Wait for background /api/titles refresh to complete and re-check outside grace window.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !titlesFetchedAt(machineID).Before(m2.Since) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	now = now.Add(reconnectSeenGrace + time.Minute)
	remSeq = 2
	mu.Unlock()
	if a := findPane(s.state(context.Background())); a.Status != "idle" {
		t.Fatalf("post-grace replay with unchanged ActivityAt = %q, want idle", a.Status)
	}

	// 3. Disconnect again; while offline a REAL new turn modifies the transcript (ActivityAt > SeenAt).
	herdr.detach(machineID, m2)
	s.state(context.Background())
	mu.Lock()
	now = now.Add(10 * time.Minute)
	remSeq = 3
	remActAt = now.Add(-time.Minute)
	mu.Unlock()
	m3 := attachNode()
	_ = s.state(context.Background()) // pass 1 triggers background titles refresh

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !titlesFetchedAt(machineID).Before(m3.Since) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a := findPane(s.state(context.Background())); a.Status != "done" {
		t.Fatalf("real offline activity after titles refresh = %q, want done", a.Status)
	}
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
