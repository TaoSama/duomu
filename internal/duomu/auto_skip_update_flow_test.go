package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAutoSkipCLIUpdateWorkerGuardsAndQuietRecord(t *testing.T) {
	codexUpdate := readDialogFixture(t, "codex-update-npm")

	guardCases := []struct {
		name  string
		setup func(*Super, *Worker)
	}{
		{"disabled", func(sp *Super, _ *Worker) { sp.st.Settings.AutoApproveCommand = false }},
		{"paused delivery", func(sp *Super, _ *Worker) { sp.st.Settings.AutoApproveCommand = true; sp.st.Settings.Paused = true }},
	}

	for _, tc := range guardCases {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = codexUpdate
			tc.setup(sp, w)
			sp.workerDialog(context.Background(), w)
			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("expected zero keys sent under %q, got %v", tc.name, keys)
			}
			if sp.lastAskLocked(w.PaneID) == nil {
				t.Fatalf("expected human DialogAsk under %q", tc.name)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		setup func(*Worker)
	}{
		{"restricted worker skips update", func(w *Worker) { w.Restricted = true }},
		{"restricted launch skips update", func(w *Worker) { w.RestrictedLaunch = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.panes[w.PaneID].screen = codexUpdate
			sp.st.Settings.AutoApproveCommand = true
			tc.setup(w)
			sp.workerDialog(context.Background(), w)
			f.mu.Lock()
			keys := slices.Clone(f.panes[w.PaneID].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, []string{"down", "down", "enter"}) {
				t.Fatalf("sentKeys = %v, want [down down enter]", keys)
			}
		})
	}

	t.Run("enabled skips codex update with dynamic keys and quiet event", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.panes[w.PaneID].screen = codexUpdate
		sp.st.Settings.AutoApproveCommand = true

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		keys := slices.Clone(f.panes[w.PaneID].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(keys, []string{"down", "down", "enter"}) {
			t.Fatalf("sentKeys = %v, want [down down enter]", keys)
		}
		if len(sp.st.Entries) != 0 {
			t.Fatalf("expected no chat decision card, got %+v", sp.st.Entries)
		}
		if len(sp.notifyBuf) != 0 {
			t.Fatalf("expected no push/webhook notifications, got %d", len(sp.notifyBuf))
		}
		if len(sp.st.Triggers) != 0 {
			t.Fatalf("auto-skip must not enqueue a system trigger, got %+v", sp.st.Triggers)
		}
		if got := countActivityKind(t, sp.db, "auto_skip"); got != 1 {
			t.Fatalf("expected one auto_skip activity row, got %d", got)
		}
		if !activityContains(t, sp.db, "自动跳过 CLI 升级") || !activityContains(t, sp.db, "Skip until next version") {
			t.Fatalf("auto_skip row missing wording: %+v", activityRows(t, sp.db))
		}
	})

	t.Run("reordered option 1 Skip until next version sends enter only", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.panes[w.PaneID].screen = "  Update available · 0.167.0 → 0.172.0\n\n" +
			"› 1. Skip until next version\n" +
			"  2. Update now (runs `npm install -g @openai/codex`)\n" +
			"  3. Skip\n\n" +
			"  enter continue · esc skip"
		sp.st.Settings.AutoApproveCommand = true

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		keys := slices.Clone(f.panes[w.PaneID].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(keys, []string{"enter"}) {
			t.Fatalf("sentKeys = %v, want [enter]", keys)
		}
	})

	t.Run("fail-closed update modal without skip leaves human card", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.panes[w.PaneID].screen = "  Update available · 0.167.0 → 0.172.0\n\n" +
			"› 1. Update now (runs `npm install -g @openai/codex`)\n" +
			"  2. View release notes\n\n" +
			"  enter continue · esc skip"
		sp.st.Settings.AutoApproveCommand = true

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		keys := slices.Clone(f.panes[w.PaneID].sentKeys)
		f.mu.Unlock()
		if len(keys) != 0 {
			t.Fatalf("fail-closed update modal must send zero keys, got %v", keys)
		}
		if sp.lastAskLocked(w.PaneID) == nil {
			t.Fatal("expected human DialogAsk for fail-closed update modal")
		}
	})

	t.Run("consecutive startup update then folder trust handles both", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		sp.st.Settings.AutoApproveCommand = true
		sp.st.Settings.AskPermissions = true
		f.panes[w.PaneID].screen = codexUpdate

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		f.panes[w.PaneID].screen = readDialogFixture(t, "codex-folder-child")
		f.mu.Unlock()
		sp.mu.Lock()
		w.Status = "blocked"
		delete(sp.lastAnswer, w.PaneID)
		sp.mu.Unlock()

		sp.workerDialog(context.Background(), w)

		f.mu.Lock()
		keys := slices.Clone(f.panes[w.PaneID].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(keys, []string{"down", "down", "enter", "enter"}) {
			t.Fatalf("update then folder trust keys=%v, want [down down enter enter]", keys)
		}
		if sp.lastAskLocked(w.PaneID) != nil {
			t.Fatal("folder trust after update should also be automatic")
		}
	})
}

func TestAutoSkipCLIUpdateOtherPanesAndRouter(t *testing.T) {
	codexUpdate := readDialogFixture(t, "codex-update-curl")

	t.Run("non-worker pane concurrent scan skips once", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.AutoApproveCommand = true

		pane := f.add("w2", "dev", "codex-1", "codex", "/tmp/work")
		f.panes[pane].screen = codexUpdate
		f.panes[pane].status = "blocked"

		kind := "codex"
		name := "codex-1"
		list := []Agent{{PaneID: pane, Name: &name, Agent: &kind, AgentStatus: "blocked"}}

		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() { sp.autoApproveOtherPanes(context.Background(), list, "") })
		}
		wg.Wait()

		f.mu.Lock()
		keys := slices.Clone(f.panes[pane].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(keys, []string{"down", "down", "enter"}) {
			t.Fatalf("non-worker pane sentKeys = %v, want single [down down enter]", keys)
		}
	})

	t.Run("router trustOwnDir skips update only when enabled and unpaused", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			enabled  bool
			paused   bool
			screen   string
			wantKeys []string
		}{
			{"disabled", false, false, codexUpdate, nil},
			{"paused", true, true, codexUpdate, nil},
			{"enabled update modal", true, false, codexUpdate, []string{"down", "down", "enter"}},
			{"enabled command modal ignored on router", true, false, agyCommandDialog, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				sp.st.Settings.AutoApproveCommand = tc.enabled
				sp.st.Settings.Paused = tc.paused

				routerPane := f.add("w0", routerLabel, routerName, "codex", sp.routerDir())
				f.panes[routerPane].screen = tc.screen
				f.panes[routerPane].status = "blocked"

				sp.trustOwnDir(context.Background(), routerPane)

				f.mu.Lock()
				keys := slices.Clone(f.panes[routerPane].sentKeys)
				f.mu.Unlock()
				if !slices.Equal(keys, tc.wantKeys) {
					t.Fatalf("%s: router sentKeys = %v, want %v", tc.name, keys, tc.wantKeys)
				}
			})
		}
	})
}

// TestAutoSkipCLIUpdateRouterTickEmptyQueueAndControl verifies that a blocked
// Router skips CLI update prompts during a normal sp.tick even when no triggers
// are queued (including right after hot-enabling via settings API), while
// keeping disabled/paused/non-update/dangerous dialogs strictly fail-closed.
func TestAutoSkipCLIUpdateRouterTickEmptyQueueAndControl(t *testing.T) {
	codexUpdate := readDialogFixture(t, "codex-update-npm")
	claudeUpdate := "╭────╮\n" +
		"│ Update available: 2.1.338\n" +
		"│ Install update?\n" +
		"│ ❯ 1. Install update\n" +
		"│   2. Remind me later\n" +
		"│   3. Skip until next version\n" +
		"╰────╯"
	agyUpdate := "Antigravity CLI update available (1.5.26 → 1.6.0)\n" +
		"> 1. Install update\n" +
		"  2. Not now\n" +
		"  3. Skip until next version\n" +
		"↑/↓ Navigate · enter Confirm · esc Cancel"
	dangerousCmd := "Would you like to run the following command outside the sandbox?\n" +
		"  $ rm -rf /tmp/demo\n" +
		"› 1. Yes, proceed\n" +
		"  2. Yes, and don't ask again for this command in this session\n" +
		"  3. No, and tell Codex what to do differently\n" +
		"  Press enter to confirm or esc to cancel"
	failClosedUpdate := "  Update available · 0.167.0 → 0.172.0\n\n" +
		"› 1. Update now (runs `npm install -g @openai/codex`)\n" +
		"  2. View release notes\n\n" +
		"  enter continue · esc skip"

	cases := []struct {
		name     string
		kind     string
		screen   string
		enabled  bool
		paused   bool
		queued   bool
		wantKeys []string
	}{
		{"codex empty queue skips update", "codex", codexUpdate, true, false, false, []string{"down", "down", "enter"}},
		{"claude empty queue skips update", "claude", claudeUpdate, true, false, false, []string{"down", "down", "enter"}},
		{"agy empty queue skips update", "agy", agyUpdate, true, false, false, []string{"down", "down", "enter"}},
		{"codex queued delivery control", "codex", codexUpdate, true, false, true, []string{"down", "down", "enter"}},
		{"disabled empty queue sends zero keys", "codex", codexUpdate, false, false, false, nil},
		{"paused empty queue sends zero keys", "codex", codexUpdate, true, true, false, nil},
		{"non-update command approval ignored on router", "agy", agyCommandDialog, true, false, false, nil},
		{"dangerous command approval ignored on router", "codex", dangerousCmd, true, false, false, nil},
		{"folder trust ignored on empty queue", "codex", readDialogFixture(t, "codex-folder-child"), true, false, false, nil},
		{"login modal ignored on empty queue", "agy", readDialogFixture(t, "agy-login"), true, false, false, nil},
		{"fail-closed update without skip ignored on empty queue", "codex", failClosedUpdate, true, false, false, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.AutoApproveCommand = tc.enabled
			sp.st.Settings.Paused = tc.paused

			routerPane := f.add("w0", routerLabel, routerName, tc.kind, sp.routerDir())
			f.panes[routerPane].screen = tc.screen
			f.panes[routerPane].status = "blocked"

			if tc.queued {
				sp.mu.Lock()
				sp.st.Triggers = append(sp.st.Triggers, &Trigger{
					ID:     sp.st.nextID("t"),
					Source: "chat",
					Thread: mainThread,
					From:   "human",
					Text:   "ping router",
					At:     sp.now(),
					Action: "respond",
					Status: "queued",
				})
				sp.mu.Unlock()
			}

			sp.tick(t.Context())

			f.mu.Lock()
			keys := slices.Clone(f.panes[routerPane].sentKeys)
			f.mu.Unlock()
			if !slices.Equal(keys, tc.wantKeys) {
				t.Fatalf("%s: router sentKeys = %v, want %v", tc.name, keys, tc.wantKeys)
			}
		})
	}

	t.Run("hot-enable via settings API skips waiting router update on next empty tick", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		routerPane := f.add("w0", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[routerPane].screen = codexUpdate
		f.panes[routerPane].status = "blocked"

		// Start disabled: empty tick sends no keys.
		sp.st.Settings.AutoApproveCommand = false
		sp.tick(t.Context())
		f.mu.Lock()
		beforeKeys := slices.Clone(f.panes[routerPane].sentKeys)
		f.mu.Unlock()
		if len(beforeKeys) != 0 {
			t.Fatalf("expected zero keys while disabled, got %v", beforeKeys)
		}

		// Hot-enable via settings API, then run an empty-queue tick.
		cur := sp.settings()
		cur.AutoApproveCommand = true
		body, _ := json.Marshal(map[string]any{"settings": cur})
		rec := httptest.NewRecorder()
		sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
		}

		sp.tick(t.Context())
		f.mu.Lock()
		afterKeys := slices.Clone(f.panes[routerPane].sentKeys)
		f.mu.Unlock()
		if !slices.Equal(afterKeys, []string{"down", "down", "enter"}) {
			t.Fatalf("after hot-enable empty tick sentKeys = %v, want [down down enter]", afterKeys)
		}
	})
}

func TestAutoSkipCLIUpdateStopsWhenMutatedDuringSecondRead(t *testing.T) {
	codexUpdate := readDialogFixture(t, "codex-update-npm")

	for _, tc := range []struct {
		name   string
		mutate func(*Settings)
	}{
		{"paused during second read", func(s *Settings) { s.Paused = true }},
		{"disabled during second read", func(s *Settings) { s.AutoApproveCommand = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("w1", "cx", "worker-cx", "codex", "/")
			f.panes[pane].screen, f.panes[pane].status = codexUpdate, "blocked"
			w := &Worker{Name: "worker-cx", Kind: "codex", Thread: mainThread, PaneID: pane, Status: "blocked"}
			sp.st.Workers[w.Name] = w
			sp.st.Settings.AutoApproveCommand = true

			inSecondRead := make(chan struct{})
			releaseRead := make(chan struct{})
			var reads atomic.Int32
			wrapHerdrDial(sp, f, func(method string, params map[string]any) bool {
				if method == "pane.read" && params["pane_id"] == pane && reads.Add(1) == 2 {
					close(inSecondRead)
					<-releaseRead
				}
				return false
			})

			done := make(chan struct{})
			go func() {
				defer close(done)
				sp.workerDialog(context.Background(), w)
			}()

			<-inSecondRead
			cur := sp.settings()
			tc.mutate(&cur)
			body, _ := json.Marshal(map[string]any{"settings": cur})
			rec := httptest.NewRecorder()
			sp.s.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(body)))
			if rec.Code != http.StatusOK {
				t.Fatalf("save settings status %d: %s", rec.Code, rec.Body.String())
			}
			close(releaseRead)
			<-done

			f.mu.Lock()
			keys := slices.Clone(f.panes[pane].sentKeys)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("expected zero keys sent after %s, got %v", tc.name, keys)
			}
		})
	}
}
