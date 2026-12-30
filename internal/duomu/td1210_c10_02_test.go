package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// C10-02: marketplace update safety. These tests use in-process fakes
// (net.Pipe peers, httptest markets, stub processes) only.

func TestC1002ValidExtVersionIsSingleSegment(t *testing.T) {
	for _, v := range []string{"1.0.0", "v2026.1210.3", "0.1.13", "a_b-c", "1"} {
		if !validExtVersion(v) {
			t.Errorf("valid version %q rejected", v)
		}
	}
	for _, v := range []string{"", ".", "..", "../x", "x/..", "a/b", "a\\b", "../../etc", "a/../../b"} {
		if validExtVersion(v) {
			t.Errorf("malicious version %q accepted", v)
		}
	}
	// The index boundary uses the same rule.
	if validEntry(MarketEntry{ID: "tool", Version: "1.0.0", Path: "exts/tool"}) == false {
		t.Error("a normal entry was rejected")
	}
	for _, version := range []string{"..", "../1.0.0", "1.0.0/../../x"} {
		e := MarketEntry{ID: "tool", Version: version, Path: "exts/tool"}
		if validEntry(e) {
			t.Errorf("entry with version %q accepted", version)
		}
	}
}

func TestC1002CleanRelRejectsLiteralDotDot(t *testing.T) {
	for _, p := range []string{"", ".", "..", "../", "../x", "a/../b", "/abs", "a/../../b"} {
		if cleanRel(p) {
			t.Errorf("cleanRel(%q) = true, want false", p)
		}
	}
	for _, p := range []string{"a", "a/b", "a/b/c.txt", "exts/tool", "bin/run"} {
		if !cleanRel(p) {
			t.Errorf("cleanRel(%q) = false, want true", p)
		}
	}
}

// A malicious version in a downloaded manifest must fail before the version
// directory is removed, so a sentinel outside the package root survives.
func TestC1002StageMaliciousVersionDoesNotTraverse(t *testing.T) {
	_, h, dir := newExtTestHub(t)
	const evilVersion = "../../../c1002-evil"
	evilDir := filepath.Join(dir, "c1002-evil")
	if err := os.MkdirAll(evilDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(evilDir, "important.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"tool","name":"工具","version":%q}`, evilVersion)
	tgz := buildUpdateTarball(t, map[string]string{
		"exts/tool/collie-extension.json": manifest,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/tarball/abc") {
			w.Write(tgz)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	old := marketAPI
	marketAPI = srv.URL
	t.Cleanup(func() { marketAPI = old })

	entry := MarketEntry{ID: "tool", Path: "exts/tool", Version: evilVersion}
	_, _, _, err := h.stageMarketPackage(context.Background(), ExtMarket{Repo: "owner/repo", Commit: "abc"}, entry, nil)
	if err == nil {
		t.Fatal("malicious version staged")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("file outside package root was removed: %v", err)
	}
	if _, err := os.Stat(evilDir); err != nil {
		t.Fatalf("traversal target directory gone: %v", err)
	}
}

// cleanPackageVersions validates every keep version before touching the disk.
func TestC1002CleanPackageVersionsRejectsDotDot(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "1.0.0", "keep")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cleanPackageVersions(root, []string{".."}); err == nil {
		t.Fatal("cleanPackageVersions accepted literal ..")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("cleanup deleted a sibling before validation: %v", err)
	}
	if err := cleanPackageVersions(root, []string{"1.0.0"}); err != nil {
		t.Fatalf("valid version rejected: %v", err)
	}
}

// startHealthPeer wires an in-process fake extension peer to an extRun.
func c1002HealthRun(t *testing.T, h *extHost, m *ExtManifest, handler func(context.Context, string, json.RawMessage) (any, error)) (*extRun, *atomic.Int32) {
	t.Helper()
	client, adapter := net.Pipe()
	t.Cleanup(func() { client.Close(); adapter.Close() })
	var calls atomic.Int32
	r := &extRun{h: h, man: m, proc: extProcState{State: extRunning}, cancel: func() {}}
	r.peer = extproto.NewPeer(client, client, "hub", nil, nil)
	h.mu.Lock()
	h.cat[m.ID] = m
	h.runs[m.ID] = r
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		if h.runs[m.ID] == r {
			delete(h.runs, m.ID)
		}
		h.mu.Unlock()
	})
	remote := extproto.NewPeer(adapter, adapter, "ext", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		calls.Add(1)
		return handler(ctx, method, raw)
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())
	return r, &calls
}

func c1002FastHealthTimings(h *extHost) {
	h.updateStartWait = 2 * time.Second
	h.updateStableWait = 20 * time.Millisecond
	h.updatePollWait = 5 * time.Millisecond
}

func TestC1002WaitHealthRetriesNotReadyStateThenReady(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	c1002FastHealthTimings(h)
	m := fakeManifest("tool", "actions")
	var n atomic.Int32
	_, calls := c1002HealthRun(t, h, m, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MStatus {
			t.Errorf("unexpected method %s", method)
		}
		if n.Add(1) <= 2 {
			return extproto.Status{State: extStatusNotReady, Error: "starting"}, nil
		}
		return extproto.Status{State: extproto.StateOK}, nil
	})
	if err := h.waitExtensionHealth(context.Background(), m.ID, m); err != nil {
		t.Fatalf("not_ready should retry until ready: %v", err)
	}
	if got := calls.Load(); got < 3 {
		t.Fatalf("status calls = %d, want retries after not_ready", got)
	}
}

func TestC1002WaitHealthRetriesNotReadyErrorCode(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	c1002FastHealthTimings(h)
	m := fakeManifest("tool", "actions")
	var n atomic.Int32
	_, _ = c1002HealthRun(t, h, m, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if n.Add(1) <= 1 {
			return nil, extproto.Errorf(extproto.ErrNotReady, "connector starting")
		}
		return extproto.Status{State: extproto.StateNotSignedIn}, nil
	})
	if err := h.waitExtensionHealth(context.Background(), m.ID, m); err != nil {
		t.Fatalf("not_ready error code should retry: %v", err)
	}
}

func TestC1002WaitHealthNotReadyIsBoundedByStartWindow(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	h.updateStartWait = 400 * time.Millisecond
	h.updateStableWait = 20 * time.Millisecond
	// Not a divisor of the start window, so the window ends between two polls.
	h.updatePollWait = 7 * time.Millisecond
	m := fakeManifest("tool", "actions")
	synctest.Test(t, func(t *testing.T) {
		_, calls := c1002HealthRun(t, h, m, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return extproto.Status{State: extStatusNotReady}, nil
		})
		started := time.Now()
		err := h.waitExtensionHealth(t.Context(), m.ID, m)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want bounded start-window deadline, got %v", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatal("deadline timeout must not look like cancellation")
		}
		if waited := time.Since(started); waited != h.updateStartWait {
			t.Fatalf("gave up after %s, want the start window %s", waited, h.updateStartWait)
		}
		if want := int32(h.updateStartWait/h.updatePollWait) + 1; calls.Load() != want {
			t.Fatalf("status calls = %d, want one every poll wait, %d", calls.Load(), want)
		}
	})
}

func TestC1002WaitHealthCanceledContextReturnsCanceled(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	c1002FastHealthTimings(h)
	m := fakeManifest("tool", "actions")
	_, _ = c1002HealthRun(t, h, m, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return extproto.Status{State: extStatusNotReady}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := h.waitExtensionHealth(ctx, m.ID, m)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestC1002WaitHealthCancelDuringStatusRPC(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	c1002FastHealthTimings(h)
	m := fakeManifest("tool", "actions")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	_, _ = c1002HealthRun(t, h, m, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return extproto.Status{State: extproto.StateOK}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.waitExtensionHealth(ctx, m.ID, m) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("status RPC did not start")
	}
	cancel()
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation during RPC was lost: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("health check did not stop after cancellation")
	}
}

// A canceled index read must not increment the market failure count/backoff.
func TestC1002ReadIndexCanceledDoesNotRecordFailure(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("canceled context must not reach the network")
	}))
	defer srv.Close()
	old := marketAPI
	marketAPI = srv.URL
	t.Cleanup(func() { marketAPI = old })

	mk := &ExtMarket{Repo: "owner/repo"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.readIndex(ctx, mk)
	if mk.FailCount != 0 {
		t.Fatalf("FailCount = %d after cancellation, want 0", mk.FailCount)
	}
}

// A cancellation during health must not blacklist the candidate version and
// must not append a failure/rollback record.
func TestC1002CanceledRollbackDoesNotBlockVersion(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	prev := fakeManifest("tool", "actions")
	prev.Version = "1.0.0"
	prev.Runtime.Feature = "workbench" // declarative: its health check is immediate
	next := fakeManifest("tool", "actions")
	next.Version = "1.1.0"
	job := ExtUpdateJob{ID: "tool", To: "1.1.0"}
	dir := filepath.Join(t.TempDir(), "1.1.0")

	rec, _, err := h.rollbackExtension(context.Background(), job, prev, next, dir, "", context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if h.updateBlocked("tool", "1.1.0") {
		t.Fatal("canceled update blacklisted the version")
	}
	if len(h.recentUpdateRecords()) != 0 {
		t.Fatalf("cancellation recorded: %+v", h.recentUpdateRecords())
	}
	if rec.Status != "" {
		t.Fatalf("cancellation produced a status record %+v", rec)
	}
}

func TestC1002CanceledVersionFaultRollbackDoesNotBlock(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	prev := fakeManifest("tool", "actions")
	prev.Version = "1.0.0"
	prev.Runtime.Feature = "workbench"
	next := fakeManifest("tool", "actions")
	next.Version = "1.1.0"
	job := ExtUpdateJob{ID: "tool", To: "1.1.0"}
	dir := filepath.Join(t.TempDir(), "1.1.0")
	// Cancellation stays authoritative if a future producer combines error classes.
	healthErr := errors.Join(context.Canceled, errExtVersionFault)

	rec, _, err := h.rollbackExtension(context.Background(), job, prev, next, dir, "", healthErr)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if h.updateBlocked("tool", "1.1.0") {
		t.Fatal("cancellation must win even when the error also marks a version fault")
	}
	if len(h.recentUpdateRecords()) != 0 {
		t.Fatalf("cancellation recorded: %+v", h.recentUpdateRecords())
	}
	if rec.Status != "" {
		t.Fatalf("cancellation produced a status record %+v", rec)
	}
}

// uninstall shares updateLock(id) with updateExtension.
func TestC1002UninstallMutuallyExclusiveWithUpdate(t *testing.T) {
	_, h, dir := newExtTestHub(t)
	m := fakeManifest("tool", "archive")
	m.Version = "1.0.0"
	m.Market = &ExtMarketRef{Repo: "owner/repo"}
	h.mu.Lock()
	h.cat["tool"] = m
	h.mu.Unlock()
	pkgDir := filepath.Join(marketPackagesDir(dir), "tool")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(pkgDir, "marker.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	lock := h.updateLock("tool")
	lock.Lock()
	err := h.uninstall(context.Background(), "tool", false)
	lock.Unlock()
	if err == nil || !strings.Contains(err.Error(), "更新正在进行") {
		t.Fatalf("uninstall during update: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("package removed while update lock held: %v", err)
	}
	if h.manifest("tool") == nil {
		t.Fatal("catalog entry removed despite busy uninstall")
	}

	if err := h.uninstall(context.Background(), "tool", false); err != nil {
		t.Fatalf("uninstall after update: %v", err)
	}
	if _, err := os.Stat(pkgDir); !os.IsNotExist(err) {
		t.Fatalf("package dir survived uninstall: %v", err)
	}
	if h.manifest("tool") != nil {
		t.Fatal("catalog entry survived uninstall")
	}
}

// extConfigure takes the same per-id update lock, so a config change is
// rejected while an update owns the transaction.
func TestC1002ConfigureBusyWhileUpdateLockHeld(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	lock := h.updateLock("tool")
	lock.Lock()
	req := httptest.NewRequest(http.MethodPost, "/api/ext/tool", strings.NewReader(`{"enabled":true}`))
	req.SetPathValue("id", "tool")
	rec := httptest.NewRecorder()
	sp.s.extConfigure(rec, req)
	lock.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("configure during update status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}

	// Once the lock is free the request reaches configure again (tool is not
	// catalogued here, so it answers 404 rather than 409).
	req2 := httptest.NewRequest(http.MethodPost, "/api/ext/tool", strings.NewReader(`{"enabled":true}`))
	req2.SetPathValue("id", "tool")
	rec2 := httptest.NewRecorder()
	sp.s.extConfigure(rec2, req2)
	if rec2.Code == http.StatusConflict {
		t.Fatalf("configure still busy after lock release: %s", rec2.Body.String())
	}
}

// The manual install handler must keep working when the HTTP request context
// is already canceled: the operation runs on h.ctx, so a page/proxy cancel
// neither fails the install nor counts a market failure.
func TestC1002ExtInstallUsesHostContextNotRequest(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := `{"manifest_version":1,"id":"tool","name":"工具","version":"1.0.0",
	  "contributes":{"workbench":[{"id":"panel"}]}}`
	tgz := buildUpdateTarball(t, map[string]string{
		"exts/tool/collie-extension.json": manifest,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/HEAD"):
			fmt.Fprint(w, "commit-c1002")
		case strings.HasSuffix(r.URL.Path, "/contents/collie-marketplace.json"):
			fmt.Fprint(w, `{"name":"m","extensions":[{"id":"tool","path":"exts/tool","version":"1.0.0"}]}`)
		case strings.HasSuffix(r.URL.Path, "/tarball/commit-c1002"):
			w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := marketAPI
	marketAPI = srv.URL
	t.Cleanup(func() { marketAPI = old })
	if _, err := h.addMarket(context.Background(), "owner/repo", "", "tok", ""); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/ext/install", strings.NewReader(`{"repo":"owner/repo","id":"tool"}`))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	sp.s.extInstall(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("canceled request install status %d body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Result ExtUpdateRecord `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error != "" || resp.Result.Status != extUpdateStatusOK {
		t.Fatalf("install result: %+v err=%s", resp.Result, resp.Error)
	}
	if got := h.manifest("tool"); got == nil || got.Version != "1.0.0" {
		t.Fatalf("installed manifest: %+v", got)
	}
	for _, mk := range h.markets() {
		if mk.Repo == "owner/repo" && mk.FailCount != 0 {
			t.Fatalf("request cancellation wrote FailCount=%d", mk.FailCount)
		}
	}
	if h.updateBlocked("tool", "1.0.0") {
		t.Fatal("request cancellation blacklisted the version")
	}
}

// attach must re-check the map after shutting a stale process down: a
// replacement installed concurrently must be adopted instead of orphaned by
// a newly created process.
func TestC1002AttachRechecksMapAfterShutdown(t *testing.T) {
	ps := &extProcs{byID: map[string]*extProc{}}
	hdr := extStartHeader{ID: "tool", Manifest: fakeManifest("tool", "actions")}
	key := extKey(hdr)

	p1 := &extProc{id: "tool", key: "stale-key",
		inflight: map[string]struct{}{}, own: map[string]chan extproto.Frame{},
		quit: make(chan struct{}), done: make(chan struct{})}
	p2 := &extProc{id: "tool", key: key,
		inflight: map[string]struct{}{}, own: map[string]chan extproto.Frame{},
		quit: make(chan struct{}), done: make(chan struct{})}
	ps.mu.Lock()
	ps.byID["tool"] = p1
	ps.mu.Unlock()
	// Simulate a concurrent attachment that installs p2 while p1 shuts down.
	go func() {
		<-p1.quit
		ps.mu.Lock()
		ps.byID["tool"] = p2
		ps.mu.Unlock()
		close(p1.done)
	}()

	hub := &lineWriter{w: &bytes.Buffer{}}
	got := ps.attach(t.TempDir(), hdr, hub)
	if got != p2 {
		t.Fatalf("attach returned %p, want concurrent replacement p2 %p", got, p2)
	}
	ps.mu.Lock()
	current := ps.byID["tool"]
	ps.mu.Unlock()
	if current != p2 {
		t.Fatalf("map holds %p, want p2; a second process was orphaned", current)
	}
	p2.mu.Lock()
	attachedHub := p2.hub
	p2.mu.Unlock()
	if attachedHub != hub {
		t.Fatal("hub was not attached to the surviving process")
	}
	select {
	case <-p1.done:
	case <-time.After(time.Second):
		t.Fatal("stale process did not finish shutdown")
	}
}

// A matching-key attachment adopts the existing process without starting one.
func TestC1002AttachAdoptsMatchingProcess(t *testing.T) {
	ps := &extProcs{byID: map[string]*extProc{}}
	hdr := extStartHeader{ID: "tool", Manifest: fakeManifest("tool", "actions")}
	key := extKey(hdr)
	p := &extProc{id: "tool", key: key,
		inflight: map[string]struct{}{}, own: map[string]chan extproto.Frame{},
		quit: make(chan struct{}), done: make(chan struct{})}
	ps.byID["tool"] = p
	hub := &lineWriter{w: &bytes.Buffer{}}
	if got := ps.attach(t.TempDir(), hdr, hub); got != p {
		t.Fatal("matching process was not adopted")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hub != hub {
		t.Fatal("hub not attached")
	}
}
