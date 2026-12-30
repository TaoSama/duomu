package duomu

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCachedWatchSnapshotCannotRestoreRevokedRoute(t *testing.T) {
	remote := newFakeHerdr(t)
	const proj = "/remote/proj"
	remote.ws["manual"] = "manual-space"
	remote.panes["manual:p1"] = &fakePane{
		ws:     "manual",
		name:   "victim",
		kind:   "claude",
		cwd:    proj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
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

	paneID := join("manual:p1", m.ID)
	h.Remember(paneID, "victim")
	if _, err := h.Agents(t.Context()); err != nil {
		t.Fatal(err)
	}

	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	remote.mu.Lock()
	remote.panes["manual:p1"].name = ""
	remote.mu.Unlock()

	victim := &Worker{
		Name:      "victim",
		Kind:      "claude",
		Machine:   m.ID,
		Thread:    mainThread,
		Cwd:       proj,
		Status:    "starting",
		CreatedAt: time.Now().Add(-3 * time.Minute),
	}
	sp.st.Workers[victim.Name] = victim
	sp.startingRecoveryPending = true

	sp.recoverStartingWorkers(t.Context())

	loc := agentLocation{name: "victim", machine: m.ID, cwd: proj}
	assertRevoked := func(phase string) {
		t.Helper()
		if got := h.namedFor(paneID); got != "" {
			t.Fatalf("%s: remembered name = %q, want empty", phase, got)
		}
		if got := h.listedPaneOfName("victim"); got != "" {
			t.Fatalf("%s: h.names route = %q, want empty", phase, got)
		}
		if got := h.listedPaneAt(loc); got != "" {
			t.Fatalf("%s: h.located route = %q, want empty", phase, got)
		}
		if h.hasName("victim") {
			t.Fatalf("%s: hasName(victim) = true, want false", phase)
		}
		if got := h.paneOfName(t.Context(), "victim"); got != "" {
			t.Fatalf("%s: paneOfName = %q, want empty", phase, got)
		}
		if got := h.paneOfName(withCachedLists(t.Context()), "victim"); got != "" {
			t.Fatalf("%s: cached-ctx paneOfName = %q, want empty", phase, got)
		}
	}

	if !victim.Ended || victim.Status != "failed" {
		t.Fatalf("victim did not fail recovery: status=%q ended=%v", victim.Status, victim.Ended)
	}
	assertRevoked("after recovery")

	// Confirm the cached pre-swap watch frame is still populated before reading superState.
	if _, ok := m.snap.get("agent.list"); !ok {
		t.Fatal("pre-swap watch snapshot unexpectedly missing before superState")
	}
	_ = s.superState(t.Context())
	assertRevoked("after superState cached watch read")

	if _, err := h.Agents(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertRevoked("after fresh Agents read")
}

func TestSpawnAfterSuperStateSkipsTakenNamesWithoutTick(t *testing.T) {
	t.Run("local external agents after superState auto-advance to fix-bug-3", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.add("wH", "mine", "fix-bug", "claude", sp.s.home)
		f.add("wJ", "other", "fix-bug-2", "codex", sp.s.home)

		// Refresh status view via cached display path without running a scheduler tick.
		_ = sp.s.superState(t.Context())
		if !sp.s.herdr.hasName("fix-bug") || !sp.s.herdr.hasName("fix-bug-2") {
			t.Fatal("live local superState did not refresh local h.names")
		}

		w, started, err := sp.Spawn(SpawnSpec{
			Name: "fix-bug",
			Kind: "claude",
			Cwd:  sp.s.home,
			Task: "check spare name after superState",
		})
		if err != nil {
			t.Fatalf("spawn failed: %v", err)
		}
		select {
		case err := <-started:
			if err != nil {
				t.Fatalf("spawn startup failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not finish")
		}
		if w.Name != "fix-bug-3" {
			t.Fatalf("worker name = %q, want fix-bug-3", w.Name)
		}
		f.mu.Lock()
		pane := f.panes[w.PaneID]
		gotPaneName := ""
		if pane != nil {
			gotPaneName = pane.name
		}
		f.mu.Unlock()
		if gotPaneName != "fix-bug-3" {
			t.Fatalf("herdr pane %q name = %q, want fix-bug-3", w.PaneID, gotPaneName)
		}
	})

	t.Run("remote watch-cached agents stay isolated from h.names yet spawn advances to fix-bug-3", func(t *testing.T) {
		remote := newFakeHerdr(t)
		const proj = "/remote/proj"
		remote.add("wH", "mine", "fix-bug", "claude", proj)
		remote.add("wJ", "other", "fix-bug-2", "codex", proj)

		nodeAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"path":"` + proj + `"}`))
		})
		h, m := remoteNode(t, remote, nodeAPI, true)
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

		s := &Server{herdr: h, home: t.TempDir()}
		sp, err := openTestSuper(t, s, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s.sup = sp

		_ = s.superState(t.Context())
		if h.hasName("fix-bug") || h.hasName("fix-bug-2") {
			t.Fatal("cached remote watch frame unexpectedly populated h.names")
		}

		w, started, err := sp.Spawn(SpawnSpec{
			Name:    "fix-bug",
			Kind:    "claude",
			Machine: m.ID,
			Cwd:     proj,
			Task:    "check remote spare name after superState",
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
		if h.hasName("fix-bug") || h.hasName("fix-bug-2") {
			t.Fatal("remote liveTakenNames unexpectedly mutated h.names")
		}
	})

	t.Run("agent_name_taken race refreshes live names before suggesting spare", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)

		var injected atomic.Bool
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "agent.start" && injected.CompareAndSwap(false, true) {
				f.mu.Lock()
				f.add("wH", "mine", "fix-bug", "claude", sp.s.home)
				f.add("wJ", "other", "fix-bug-2", "codex", sp.s.home)
				f.mu.Unlock()
			}
			return nil
		})

		_, started, err := sp.Spawn(SpawnSpec{
			Name: "fix-bug",
			Kind: "claude",
			Cwd:  sp.s.home,
			Task: "race against concurrent taken names",
		})
		if err != nil {
			t.Fatalf("spawn setup failed: %v", err)
		}
		select {
		case err := <-started:
			if err == nil {
				t.Fatal("expected agent_name_taken error")
			}
			if !strings.Contains(err.Error(), "fix-bug-3") || strings.Contains(err.Error(), "such as fix-bug-2") {
				t.Fatalf("agent_name_taken suggestion did not skip newly occupied fix-bug-2: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not report failure")
		}
	})
}
