package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

func TestSessionLaunchLocksSerializeSameSession(t *testing.T) {
	var locks sessionLaunchLocks
	var winners atomic.Int32
	var relMu sync.Mutex
	var releases []func()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if rel, ok := locks.tryAcquire("node-a", "agy", "11111111-1111-1111-1111-111111111111"); ok {
				winners.Add(1)
				relMu.Lock()
				releases = append(releases, rel)
				relMu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("concurrent winners = %d, want 1", got)
	}
	for _, rel := range releases {
		rel()
	}

	// After release, acquiring again succeeds.
	rel, ok := locks.tryAcquire("node-a", "agy", "11111111-1111-1111-1111-111111111111")
	if !ok {
		t.Fatal("failed to re-acquire after release")
	}
	// Different machine or different session is independent.
	relOther, okOther := locks.tryAcquire("node-b", "agy", "11111111-1111-1111-1111-111111111111")
	if !okOther {
		t.Fatal("different machine should not conflict")
	}
	relOther()
	rel()
}

func holdFlockForTest(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		t.Fatalf("flock %s: %v", path, err)
	}
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})
}

func TestSessionDedupBlocksSpawnWhenAgyLockOrHerdrPaneOrRemoteIsLive(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	sessID := "22222222-2222-2222-2222-222222222222"

	// 1. Local agy presence flock held -> checkSessionLive & Spawn --resume reject.
	holdFlockForTest(t, filepath.Join(sp.s.agyCLIHome(), "presence", sessID+".lock"))

	live, reason, err := sp.s.checkSessionLive(context.Background(), "", "agy", sessID)
	if err != nil || !live || reason == "" {
		t.Fatalf("expected live=true for locked agy presence, got (%v, %q, %v)", live, reason, err)
	}

	// Seed an ended worker with sessID so superSpawn --resume resolves and checks live presence.
	sp.mu.Lock()
	sp.st.Workers["prev-agy"] = &Worker{
		Name: "prev-agy", Kind: "agy", Thread: mainThread, Cwd: sp.s.home,
		Status: "done", Ended: true, Session: sessID,
	}
	sp.mu.Unlock()

	spawnReq := httptest.NewRequest(http.MethodPost, "/api/super/spawn", strings.NewReader(
		`{"name":"dup-agy","resume":"prev-agy","task":"continue","by":"collie"}`,
	))
	spawnRec := httptest.NewRecorder()
	sp.s.superSpawn(spawnRec, spawnReq)
	if spawnRec.Code == http.StatusOK || !strings.Contains(spawnRec.Body.String(), "运行") {
		t.Fatalf("expected duplicate-session rejection via superSpawn, got %d: %s", spawnRec.Code, spawnRec.Body.String())
	}

	// 2. Live herdr pane holding same Claude session -> rejected.
	claudeSess := "33333333-3333-3333-3333-333333333333"
	pane := fh.add("ws-live", "existing", "existing", "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].sessionPath = true
	fh.panes[pane].log = "/test/" + claudeSess + ".jsonl"
	fh.mu.Unlock()
	live, reason, err = sp.s.checkSessionLive(context.Background(), "", "claude", claudeSess)
	if err != nil || !live || !strings.Contains(reason, pane) {
		t.Fatalf("expected herdr pane dedup hit, got (%v, %q, %v)", live, reason, err)
	}

	// 3. Remote node GET /api/node/session-live reports live=true -> rejected.
	remote := newFakeHerdr(t)
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != nodeSessionLivePath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"live":   r.URL.Query().Get("session") == "remote-sess-1",
			"reason": "Antigravity 会话已在另一个进程中运行",
		})
	}))
	defer remoteAPI.Close()
	node := &Machine{
		ID:     "remote-box",
		Name:   "remote-box",
		Online: true,
		conn:   &herdrConn{dial: remote.dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	live, reason, err = sp.s.checkSessionLive(context.Background(), "remote-box", "agy", "remote-sess-1")
	if err != nil || !live || reason == "" {
		t.Fatalf("expected remote session dedup hit, got (%v, %q, %v)", live, reason, err)
	}
	live, _, err = sp.s.checkSessionLive(context.Background(), "remote-box", "agy", "remote-sess-free")
	if err != nil || live {
		t.Fatalf("expected free remote session to return (false, nil), got (%v, %v)", live, err)
	}
}

func TestNodeSessionLiveEndpoint(t *testing.T) {
	sessID := "44444444-4444-4444-4444-444444444444"
	s := &Server{home: t.TempDir()}
	holdFlockForTest(t, filepath.Join(s.agyCLIHome(), "presence", sessID+".lock"))
	req := httptest.NewRequest(http.MethodGet, nodeSessionLivePath+"?kind=agy&session="+sessID, nil)
	rec := httptest.NewRecorder()
	s.nodeSessionLive(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Live   bool   `json:"live"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Live || out.Reason == "" {
		t.Fatalf("unexpected response: %+v", out)
	}
}

func TestSessionDedupFailsClosedOnUnknownState(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)

	// 1. Invalid agy session ID returns presence error -> unknown (must not report free).
	if _, _, err := sp.s.localSessionLive("agy", "not-a-uuid"); err == nil {
		t.Fatal("expected presence probe error for invalid agy session ID")
	}

	// 2. Old remote node returning 404 on /api/node/session-live -> unknown / retryable error.
	oldNodeAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer oldNodeAPI.Close()
	oldNode := &Machine{
		ID: "old-node", Name: "old-node", Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(oldNodeAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(oldNode)

	if _, _, err := sp.s.checkSessionLive(context.Background(), "old-node", "agy", "55555555-5555-5555-5555-555555555555"); err == nil {
		t.Fatal("P1 regression: 404 from old node was treated as free instead of unknown")
	}

	// Spawn --resume against unknown remote node returns retryable error (not silently proceeding).
	_, _, spawnErr := sp.Spawn(SpawnSpec{
		Name: "resume-old", Kind: "agy", Machine: "old-node", Cwd: sp.s.home,
		Resume: "55555555-5555-5555-5555-555555555555", Task: "resume", By: "collie",
	})
	if spawnErr == nil || !strings.Contains(spawnErr.Error(), "cannot verify") {
		t.Fatalf("expected fail-closed retryable error on unknown session state, got: %v", spawnErr)
	}

	// 3. Target machine offline / does not answer herdr agent.list -> unknown (even though hub is online).
	offlineNode := &Machine{
		ID: "dark-node", Name: "dark-node", Online: false,
		conn: &herdrConn{dial: newFakeHerdr(t).dial},
	}
	sp.s.herdr.attach(offlineNode)
	if _, _, err := sp.s.checkSessionLive(context.Background(), "dark-node", "claude", "sess-dark"); err == nil {
		t.Fatal("P1 regression: unanswered target machine was treated as free")
	}
}

func TestSessionDedupRejectsMissingLiveFieldAndUnreadableClaudeRegistry(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)

	// 1. Remote HTTP 200 without "live" boolean field -> unknown (must not default to free).
	incompleteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reason":"incomplete"}`))
	}))
	defer incompleteAPI.Close()
	node := &Machine{
		ID: "weird-node", Name: "weird-node", Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(incompleteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	if live, _, err := sp.s.checkSessionLive(context.Background(), "weird-node", "agy", "66666666-6666-6666-6666-666666666666"); err == nil || live {
		t.Fatalf("P1 regression: HTTP 200 missing live field returned (live=%v, err=%v), want err!=nil", live, err)
	}

	// 2. Local Claude sessions path unreadable (regular file where dir expected) -> unknown error.
	claudeDir := claudeRoot(sp.s.home)
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "sessions"), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if live, _, err := sp.s.localSessionLive("claude", "sess-claude-err"); err == nil || live {
		t.Fatalf("P1 regression: unreadable Claude sessions dir returned (live=%v, err=%v), want err!=nil", live, err)
	}
}
