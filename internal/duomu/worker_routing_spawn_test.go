package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func seedRemoteWatchCache(t *testing.T, m *Machine) {
	t.Helper()
	rawAgents, err := m.conn.call(t.Context(), "agent.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	rawPanes, err := m.conn.call(t.Context(), "pane.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	rawWS, err := m.conn.call(t.Context(), "workspace.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	m.snap.set(map[string]json.RawMessage{
		"agent.list":     suffixIDs(rawAgents, m.ID),
		"pane.list":      suffixIDs(rawPanes, m.ID),
		"workspace.list": suffixIDs(rawWS, m.ID),
	})
}

func remoteEnsureDirAPI(proj string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path":"` + proj + `"}`))
	})
}

func TestRemoteSpawnAfterWatchCacheInvalidationAdvancesName(t *testing.T) {
	const proj = "/remote/proj"

	runCase := func(t *testing.T, invalidate func(t *testing.T, h *Herdr, m *Machine)) {
		remote := newFakeHerdr(t)
		remote.add("wH", "mine", "fix-bug", "claude", proj)
		remote.add("wJ", "other", "fix-bug-2", "codex", proj)
		remote.add("wK", "scratch", "", "", proj)

		h, m := remoteNode(t, remote, remoteEnsureDirAPI(proj), true)
		seedRemoteWatchCache(t, m)

		s := &Server{herdr: h, home: t.TempDir()}
		sp, err := openTestSuper(t, s, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s.setSuper(sp)

		_ = s.superState(t.Context())
		if h.hasName("fix-bug") || h.hasName("fix-bug-2") {
			t.Fatal("cached remote watch frame unexpectedly populated h.names")
		}

		invalidate(t, h, m)
		if _, ok := m.snap.get("agent.list"); ok {
			t.Fatal("watch cache still present after invalidation")
		}

		w, started, err := sp.Spawn(SpawnSpec{
			Name:    "fix-bug",
			Kind:    "claude",
			Machine: m.ID,
			Cwd:     proj,
			Task:    "advance spare name after remote cache invalidation",
		})
		if err != nil {
			t.Fatalf("remote spawn failed: %v", err)
		}
		select {
		case err := <-started:
			if err != nil {
				t.Fatalf("remote spawn startup failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("remote spawn did not finish")
		}
		if w.Name != "fix-bug-3" {
			t.Fatalf("remote worker name = %q, want fix-bug-3", w.Name)
		}
		localPane, _ := split(w.PaneID)
		remote.mu.Lock()
		pane := remote.panes[localPane]
		gotName := ""
		if pane != nil {
			gotName = pane.name
		}
		remote.mu.Unlock()
		if gotName != "fix-bug-3" {
			t.Fatalf("remote herdr pane %q name = %q, want fix-bug-3", w.PaneID, gotName)
		}
	}

	t.Run("watch cache cleared after superState still auto-advances to fix-bug-3", func(t *testing.T) {
		runCase(t, func(t *testing.T, _ *Herdr, m *Machine) {
			m.snap.clear()
		})
	})

	t.Run("unrelated workspace.close after superState invalidates watch yet auto-advances to fix-bug-3", func(t *testing.T) {
		runCase(t, func(t *testing.T, h *Herdr, m *Machine) {
			if _, err := h.call(t.Context(), "workspace.close", map[string]any{
				"workspace_id": join("wK", m.ID),
			}); err != nil {
				t.Fatalf("workspace.close failed: %v", err)
			}
		})
	})
}

func TestSuperStateDoesNotOverwriteRemoteRouteWithSameNamedLocalAgent(t *testing.T) {
	const (
		sharedName = "shared-name"
		localProj  = "/local/proj"
		remoteProj = "/remote/proj"
		marker     = "route-check-marker-9182"
	)

	local := newFakeHerdr(t)
	local.ws["local"] = "local-space"
	local.panes["local:p1"] = &fakePane{
		ws:     "local",
		name:   sharedName,
		kind:   "claude",
		cwd:    localProj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	remote := newFakeHerdr(t)
	remote.ws["remote"] = "remote-space"
	remote.panes["remote:p1"] = &fakePane{
		ws:     "remote",
		name:   sharedName,
		kind:   "claude",
		cwd:    remoteProj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	h.local.conn.dial = local.dial

	// Full live list establishes cross-machine priority (hub first, remote wins).
	if _, err := h.Agents(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantRemotePane := join("remote:p1", m.ID)
	if got := h.listedPaneOfName(sharedName); got != wantRemotePane {
		t.Fatalf("initial route = %q, want %q", got, wantRemotePane)
	}

	seedRemoteWatchCache(t, m)
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.setSuper(sp)

	// superState samples local live while serving remote from watch cache.
	_ = s.superState(t.Context())

	if got := h.listedPaneOfName(sharedName); got != wantRemotePane {
		t.Fatalf("route after superState = %q, want %q", got, wantRemotePane)
	}
	if got := h.paneOfName(t.Context(), sharedName); got != wantRemotePane {
		t.Fatalf("paneOfName after superState = %q, want %q", got, wantRemotePane)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, "", localProj}); got != "local:p1" {
		t.Fatalf("local located route = %q, want local:p1", got)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, m.ID, remoteProj}); got != wantRemotePane {
		t.Fatalf("remote located route = %q, want %q", got, wantRemotePane)
	}

	var gotAgent struct {
		Agent struct {
			PaneID string `json:"pane_id"`
		} `json:"agent"`
	}
	if err := h.Call(t.Context(), "agent.get", map[string]any{"target": sharedName}, &gotAgent); err != nil {
		t.Fatalf("agent.get by name failed: %v", err)
	}
	if gotAgent.Agent.PaneID != wantRemotePane {
		t.Fatalf("agent.get pane_id = %q, want %q", gotAgent.Agent.PaneID, wantRemotePane)
	}

	if err := h.Prompt(t.Context(), sharedName, marker); err != nil {
		t.Fatalf("Prompt(%q) failed: %v", sharedName, err)
	}
	if got := remote.count("agent.prompt"); got != 1 {
		t.Fatalf("remote agent.prompt count = %d, want 1", got)
	}
	if got := local.count("agent.prompt"); got != 0 {
		t.Fatalf("local agent.prompt count = %d, want 0", got)
	}
}

func TestRemoteSpawnLiveTakenNamesTimeoutReleasesSuperLockAndRecoversSuggestion(t *testing.T) {
	const proj = "/remote/proj"
	remote := newFakeHerdr(t)
	remote.add("wH", "mine", "fix-bug", "claude", proj)
	remote.add("wJ", "other", "fix-bug-2", "codex", proj)

	api := remoteEnsureDirAPI(proj)
	h, m := remoteNode(t, remote, api, true)
	// Fake time stands still while a real connection is open.
	m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		return w.Result(), nil
	})
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.setSuper(sp)
	// The backfill runs on real time and shares the database with the bubble below.
	sp.stopSearchBackfill()
	if !searchBackfillEnded(sp) {
		t.Fatal("the search backfill is still running after it was stopped")
	}

	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		defer close(release)

		var calls atomic.Int32
		baseDial := m.conn.dial
		m.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "agent.list" && calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return nil
		})

		type spawnRes struct {
			started <-chan error
			err     error
		}
		done := make(chan spawnRes, 1)
		start := time.Now()
		go func() {
			_, started, err := sp.Spawn(SpawnSpec{
				Name:    "fix-bug",
				Kind:    "claude",
				Machine: m.ID,
				Cwd:     proj,
				Task:    "verify timeout degrades without holding sp.mu",
			})
			done <- spawnRes{started: started, err: err}
		}()

		// Everything is blocked now: Spawn on the remote list, the list on release.
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("first remote live agent.list did not start")
		}

		// sp.mu must remain free while the remote liveTakenNames query is in flight.
		if !sp.mu.TryLock() {
			t.Fatal("sp.mu was held while remote liveTakenNames was blocked")
		}
		sp.mu.Unlock()

		res := <-done
		if elapsed := time.Since(start); elapsed != tickListWait {
			t.Fatalf("Spawn gave up on the list after %v, want %v", elapsed, tickListWait)
		}
		if res.err != nil {
			t.Fatalf("Spawn setup failed unexpectedly: %v", res.err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		select {
		case err := <-res.started:
			if !nameTaken(err) {
				t.Fatalf("start err = %v, want agent_name_taken", err)
			}
			if !strings.Contains(err.Error(), "fix-bug-3") || strings.Contains(err.Error(), "such as fix-bug-2") {
				t.Fatalf("agent_name_taken suggestion = %v, want fix-bug-3", err)
			}
		case <-ctx.Done():
			t.Fatal("Spawn startup did not report agent_name_taken")
		}
	})
}
