package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestColdRouterAliasReadFailureKeepsSwitchPending(t *testing.T) {
	for _, tc := range []struct {
		name      string
		readErr   error
		stale     bool
		wrongKind bool
	}{
		{name: "offline", readErr: errors.New("node offline")},
		{name: "timeout with stale list", readErr: context.DeadlineExceeded, stale: true},
		{name: "confirmed absent"},
		{name: "confirmed wrong kind", wrongKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := coldRouterTest(t, coldSwitchLaunching)
			target := &sp.routerFallback.Intent.Target
			target.Machine, target.Alias = "test-node", "launcher"
			if tc.stale {
				sp.s.aliases.put(target.Machine, aliasReport{RC: "~/.profile"}, nil)
			}
			machine := &Machine{ID: target.Machine, Online: true, client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.readErr != nil {
					return nil, tc.readErr
				}
				rep := aliasReport{RC: "~/.profile"}
				if tc.wrongKind {
					rep.Aliases = []LauncherAlias{{Name: target.Alias, Kind: "codex"}}
				}
				w := httptest.NewRecorder()
				writeJSON(w, http.StatusOK, rep)
				return w.Result(), nil
			})}}
			if tc.readErr == nil || tc.stale {
				sp.s.herdr.attach(machine)
				t.Cleanup(func() { sp.s.herdr.detach(machine.ID, nil) })
			}
			intent := *sp.routerFallback.Intent
			err := sp.launchColdSwitchRouter(t.Context(), sp.routerFallback.HubInstanceID, &intent)
			rt := sp.routerFallback
			if err == nil {
				t.Fatal("launch succeeded without a matching alias")
			}
			reason := rt.Cooldowns[target.key()].ExhaustReason
			if tc.readErr != nil {
				if reason != "" || rt.Intent == nil || rt.Intent.Gen != intent.Gen || rt.Intent.State != intent.State || rt.Phase != fallbackSwitching ||
					rt.HopsThisOutage != 0 || rt.RecoveryEntryID != "" {
					t.Fatalf("communication error changed switch state: phase=%s reason=%q intent=%+v", rt.Phase, reason, rt.Intent)
				}
				if tc.stale {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("live read error lost its cause: %v", err)
					}
					err = sp.launchColdSwitchRouter(t.Context(), rt.HubInstanceID, &intent)
					if err == nil || sp.routerFallback.Intent == nil || sp.routerFallback.Phase != fallbackSwitching {
						t.Errorf("cached read error changed switch state: phase=%s, err=%v", sp.routerFallback.Phase, err)
					}
				}
			} else if reason != "alias_missing" || rt.Phase != fallbackExhausted {
				t.Fatalf("confirmed alias error: phase=%s reason=%q", rt.Phase, reason)
			}
		})
	}
}

func TestDelegatedPaneTransportErrorIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"timeout", context.DeadlineExceeded, http.StatusServiceUnavailable},
		{"unreachable", errors.New("socket unavailable"), http.StatusServiceUnavailable},
		{"missing", &HerdrError{Code: "agent_not_found"}, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{herdr: newHerdr("", "test", t.TempDir())}
			s.herdr.local.conn.dial = func(context.Context) (net.Conn, error) { return nil, tc.err }
			for _, path := range []string{delegatedPath + "?pane=sample:p1", delegatedLogPath + "?pane=sample:p1&task=task-1"} {
				w := httptest.NewRecorder()
				s.serveDelegated(w, httptest.NewRequest(http.MethodGet, path, nil))
				if w.Code != tc.code {
					t.Errorf("%s got %d, want %d", path, w.Code, tc.code)
				}
			}
		})
	}
}

func TestDelegatedLogReadErrorIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	delegatedFixture(t, dir, "bad.jsonl.zst", "invalid compressed log\n")
	for _, tc := range []struct {
		path string
		code int
	}{
		{"bad.jsonl.zst", http.StatusServiceUnavailable},
		{"missing.jsonl", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		serveDelegatedLog(t.Context(), w, nil, delegatedTask{root: dir, path: tc.path, format: "codex", HasLog: true})
		if w.Code != tc.code {
			t.Errorf("%s got %d, want %d", tc.path, w.Code, tc.code)
		}
	}
}

func TestDelegatedProcessScanFailureKeepsSnapshot(t *testing.T) {
	scanned := time.Now().Add(-delegatedProcessTTL)
	cache := delegatedProcessCache{scanned: scanned, processes: map[int]*proc{42: {pid: 42}}}
	rows, at := cache.snapshot(t.Context(), func(context.Context) (map[int]*proc, error) {
		return nil, context.DeadlineExceeded
	})
	if rows[42] == nil || !at.Equal(scanned) {
		t.Errorf("failed scan replaced snapshot or scan time: %v at %v", rows, at)
	}
	rows, _ = cache.snapshot(t.Context(), func(context.Context) (map[int]*proc, error) {
		return map[int]*proc{43: {pid: 43}}, nil
	})
	if rows[43] == nil || rows[42] != nil {
		t.Errorf("successful retry did not replace snapshot: %v", rows)
	}
}

func TestNativeArchiveCanceledNodeRequestWarmsCache(t *testing.T) {
	s := lifecycleFixture(t)
	const id = "38d7f3d4-6dda-405f-9712-31eaed874f33"
	rollout := delegatedFixture(t, s.codexHome(), "archived_sessions/rollout-2026-10-30-"+id+".jsonl", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.nodeNativeArchives(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, nativeArchivePath, nil).WithContext(ctx))
	waitFor(t, "node archive index", func() bool {
		s.nativeIndex.Lock()
		defer s.nativeIndex.Unlock()
		return !s.nativeIndex.at.IsZero()
	})
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.nodeNativeArchives(w, httptest.NewRequest(http.MethodGet, nativeArchivePath, nil))
	var page nativeArchives
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Sessions) != 1 || page.Sessions[0].ID != id {
		t.Fatalf("warm response = %s, decode error = %v", w.Body.String(), err)
	}
}

func TestNativeArchiveCanceledScanSkipsSources(t *testing.T) {
	s := lifecycleFixture(t)
	delegatedFixture(t, s.codexHome(), "state_5.sqlite", "invalid database")
	for _, root := range []string{"antigravity", "antigravity-cli"} {
		delegatedFixture(t, s.home, filepath.Join(".gemini", root, "conversation_summaries.db"), "invalid database")
	}
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	catalog := s.readNativeArchives(ctx)
	log.SetOutput(old)
	if len(catalog.rows) != 0 || !slices.Equal(catalog.incomplete, []string{"codex", "agy"}) {
		t.Errorf("canceled catalog = %+v", catalog)
	}
	if logs.Len() > 0 {
		t.Errorf("canceled scan logged errors: %s", logs.String())
	}
}

func TestNativeArchiveHubTimeoutDoesNotRestartImmediately(t *testing.T) {
	s := lifecycleFixture(t)
	s.herdr = newHerdr("", "test", s.home)
	var calls atomic.Int32
	machine := &Machine{ID: "test-node", Online: true, nativeArchives: true,
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			w := httptest.NewRecorder()
			writeJSON(w, http.StatusOK, nativeArchives{})
			return w.Result(), nil
		})}}
	s.herdr.attach(machine)
	t.Cleanup(func() { s.herdr.detach(machine.ID, nil) })
	s.refreshNativeArchiveInventory(t.Context())
	s.refreshNativeArchiveInventory(t.Context())
	if n := calls.Load(); n != 1 {
		t.Fatalf("Hub immediately repeated inventory request after deadline: %d calls", n)
	}
	s.nativeInventory.Lock()
	s.nativeInventory.retryAt = time.Now().Add(-time.Second)
	s.nativeInventory.Unlock()
	s.refreshNativeArchiveInventory(t.Context())
	if n := calls.Load(); n != 2 || s.nativeInventory.at.IsZero() {
		t.Fatalf("inventory did not recover after backoff: %d calls", n)
	}
}

func TestNativeArchiveIndexSharesScanAndDiscardsInvalidatedResult(t *testing.T) {
	var index nativeArchiveIndex
	var scans atomic.Int32
	started, release := make(chan context.Context, 1), make(chan struct{})
	defer func() {
		close(release)
		index.Lock()
		done := index.done
		index.Unlock()
		if done != nil {
			<-done
		}
	}()
	scan := func(ctx context.Context) nativeArchiveCatalog {
		if scans.Add(1) == 1 {
			started <- ctx
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nativeArchiveCatalog{rows: []nativeArchive{{ID: "before-change"}}}
		}
		return nativeArchiveCatalog{rows: []nativeArchive{{ID: "after-change"}}}
	}

	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, _, err := index.snapshot(ctx, scan)
		result <- err
	}()
	scanCtx := <-started
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) || scanCtx.Err() != nil {
		t.Fatalf("request cancellation: request=%v scan=%v", err, scanCtx.Err())
	}
	for range 3 {
		if _, _, err := index.snapshot(ctx, scan); !errors.Is(err, context.Canceled) {
			t.Fatalf("additional canceled request = %v", err)
		}
	}
	index.invalidate()
	index.Lock()
	done := index.done
	index.Unlock()
	// A scan from before the write must finish without publishing a fresh index.
	select {
	case release <- struct{}{}:
	case <-scanCtx.Done():
		t.Fatal("shared scan ended before the invalidation check")
	}
	<-done
	index.Lock()
	at := index.at
	index.Unlock()
	if !at.IsZero() {
		t.Fatal("invalidated scan published an index")
	}
	catalog, _, err := index.snapshot(t.Context(), scan)
	if err != nil || len(catalog.rows) != 1 || catalog.rows[0].ID != "after-change" || scans.Load() != 2 {
		t.Fatalf("refresh after invalidation: rows=%v scans=%d err=%v", catalog.rows, scans.Load(), err)
	}
}

func TestSysmonVersionProbeRetainsLastGoodValue(t *testing.T) {
	dir := t.TempDir()
	for _, name := range append(append([]string{}, agentKinds...), "herdr") {
		bin := filepath.Join(dir, name)
		body := "#!/bin/sh\nprintf '2.3.4\\n'\n"
		if name == "agy" {
			body = "#!/bin/sh\nexit 1\n"
		}
		if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		old, had := binCache.Swap(name, bin)
		t.Cleanup(func() {
			if had {
				binCache.Store(name, old)
			} else {
				binCache.Delete(name)
			}
		})
	}
	m := &sysMonitor{versions: map[string]string{"agy": "1.2.3", "herdr": "1.0.0"}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.readVersions(ctx)
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "successful version probe", func() bool { return m.report(0).Versions["herdr"] == "2.3.4" })
	if got := m.report(0).Versions["agy"]; got != "1.2.3" {
		t.Fatalf("failed version probe erased agy version: %q", got)
	}
}

func TestBinVersionAllowsSlowStartup(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n/bin/sleep 5.25\nprintf '2.3.4\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := binVersion(t.Context(), bin); got != "2.3.4" {
		t.Fatalf("slow startup got version %q", got)
	}
}
