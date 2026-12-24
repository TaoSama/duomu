package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const (
	codexLoginScreen  = "Welcome to Codex\nChoose how you want to use Codex.\n› 1. Sign in with ChatGPT\n  2. Sign in with Device Code\n  3. Sign in in another way\n\nEnter to confirm"
	claudeLoginScreen = "Select login method:\n❯ 1. Anthropic account\n  2. API key\n\nEnter to confirm · Esc to cancel"
	codexTrustScreen  = "Welcome to Codex, OpenAI's command-line coding agent\n\n> You are in /workspaces/sample-repo\n\n  Do you trust the contents of this directory?\n\n› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue"
	agyProxy407Screen = "Error: 407 Proxy Authentication Required via http://127.0.0.1:7890\nSelect authentication method:\n> 1. Retry\n  2. Exit\n\n↑/↓ Navigate · enter Select"
	agyProxy403Screen = "proxy http://127.0.0.1:7890: CONNECT cloudcode-pa.googleapis.com:443: 403 Forbidden\nSelect login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n\n↑/↓ Navigate · enter Select"
	bashApprovalScr   = "Bash command\n  git push origin main\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel · Tab to amend"
)

func requestCancelStartup(sp *Super, body string) *httptest.ResponseRecorder {
	sp.s.web = web.FS
	sp.s.token = "test-token"
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	req := httptest.NewRequest(http.MethodPost, "/api/super/router/cancel-startup", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+sp.s.token)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestIsLoginHeadingAndApproval(t *testing.T) {
	agyLoginScreen := readDialogFixture(t, "agy-login")
	agyTermsScreen := readDialogFixture(t, "agy-terms")
	for _, tc := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"claude login", claudeLoginScreen, true},
		{"claude console login", "How would you like to authenticate?\n❯ 1. Claude.ai\n  2. Claude Console\n\nEnter to confirm", true},
		{"codex login", codexLoginScreen, true},
		{"agy login fixture", agyLoginScreen, true},
		{"agy terms fixture", agyTermsScreen, true},
		{"codex trust dialog not login", codexTrustScreen, false},
		{"agy proxy 407 not login", agyProxy407Screen, false},
		{"agy proxy CONNECT 403 not login", agyProxy403Screen, false},
		{"agy quota dialog not login", agyFullQuotaDialogOpus, false},
		{"bash command", bashApprovalScr, false},
		{"plain idle prompt", "codex> ready", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, visible := visibleApproval(tc.screen)
			got := visible && isLoginApproval(ap)
			if got != tc.want {
				t.Fatalf("isLoginApproval(%s) = %t (visible=%t), want %t", tc.name, got, visible, tc.want)
			}
		})
	}
	for _, heading := range []string{
		"select login method:",
		"how would you like to authenticate?",
		"choose how you want to use codex.",
		"welcome to codex",
		"welcome to the antigravity cli. you are currently not signed in.",
	} {
		if !isLoginHeading(heading) {
			t.Fatalf("expected heading %q to be recognized by isLoginHeading", heading)
		}
	}
}

func TestCancelRouterStartupCoversClaudeCodexAndAgy(t *testing.T) {
	isolateHistory(t)
	agyLoginScreen := readDialogFixture(t, "agy-login")
	agyTermsScreen := readDialogFixture(t, "agy-terms")

	for _, tc := range []struct {
		name      string
		kind      string
		screen    string
		wantCode  int
		wantEvent string
	}{
		{"claude login", "claude", claudeLoginScreen, http.StatusOK, "已取消 Claude 启动"},
		{"codex login", "codex", codexLoginScreen, http.StatusOK, "已取消 Codex 启动"},
		{"agy login", "agy", agyLoginScreen, http.StatusOK, "已取消 Antigravity 启动"},
		{"agy terms onboarding", "agy", agyTermsScreen, http.StatusOK, "已取消 Antigravity 启动"},
		{"codex trust rejected", "codex", codexTrustScreen, http.StatusConflict, ""},
		{"agy proxy 407 rejected", "agy", agyProxy407Screen, http.StatusConflict, ""},
		{"agy proxy CONNECT 403 rejected", "agy", agyProxy403Screen, http.StatusConflict, ""},
		{"agy quota dialog rejected", "agy", agyFullQuotaDialogOpus, http.StatusConflict, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("wCLI", routerLabel, routerName, tc.kind, sp.routerDir())
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = tc.screen

			rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
			if rec.Code != tc.wantCode {
				t.Fatalf("cancel %s = %d, want %d (%s)", tc.name, rec.Code, tc.wantCode, rec.Body.String())
			}
			wantClosed := 0
			if tc.wantCode == http.StatusOK {
				wantClosed = 1
			}
			if f.count("workspace.close") != wantClosed {
				t.Fatalf("workspace.close = %d, want %d", f.count("workspace.close"), wantClosed)
			}
			view := sp.s.superState(t.Context())
			if view.Router.StartupCancelled != (tc.wantCode == http.StatusOK) {
				t.Fatalf("StartupCancelled = %t, want %t", view.Router.StartupCancelled, tc.wantCode == http.StatusOK)
			}
			if tc.wantEvent != "" {
				found := false
				for _, e := range sp.st.Entries {
					if e.Role == "event" && e.Text == tc.wantEvent {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("missing timeline event %q in %+v", tc.wantEvent, sp.st.Entries)
				}
			}
		})
	}
}

func TestCancelRouterStartupClosesLoginAndPausesAutoRelaunch(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wLogin", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = codexLoginScreen

	// Enqueue pending work so background ticks would normally relaunch the Router.
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{
		ID: "tr1", Source: "chat", Thread: mainThread, Text: "ping", Status: "queued", At: time.Now(),
	})
	sp.mu.Unlock()

	rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel login startup = %d: %s", rec.Code, rec.Body.String())
	}
	if f.count("workspace.close") != 1 {
		t.Fatalf("workspace.close count = %d, want 1", f.count("workspace.close"))
	}

	view := sp.s.superState(t.Context())
	if view.Router.Alive || !view.Router.StartupCancelled {
		t.Fatalf("router view after cancel = %+v, want !Alive && StartupCancelled", view.Router)
	}

	// Idempotent re-submit with the exact same pane_id returns 200 without duplicating entries.
	entriesBefore := len(sp.st.Entries)
	again := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
	if again.Code != http.StatusOK {
		t.Fatalf("idempotent cancel = %d: %s", again.Code, again.Body.String())
	}
	if len(sp.st.Entries) != entriesBefore {
		t.Fatalf("idempotent cancel added duplicate entries: %d -> %d", entriesBefore, len(sp.st.Entries))
	}

	// Stale different pane_id after cancel returns 409.
	stale := requestCancelStartup(sp, `{"pane_id":"other:p9"}`)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale pane cancel = %d, want 409 (%s)", stale.Code, stale.Body.String())
	}

	// Normal tick must NOT relaunch while startup is cancelled, even with queued triggers.
	sp.tick(t.Context())
	if f.count("agent.start") != 0 {
		t.Fatalf("normal tick relaunched Router while paused: agent.start=%d", f.count("agent.start"))
	}

	// Quota cold-switch tick & direct reconcileColdSwitch must ALSO stay paused.
	sp.mu.Lock()
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.RouterFailover.AutoRestore = true
	sp.routerFallback.Phase = fallbackReady
	sp.routerFallback.Intent = &routerSwitchIntent{
		Gen:    1,
		State:  coldSwitchLaunching,
		Target: routerTargetRef{Kind: "claude"},
	}
	sp.mu.Unlock()
	sp.tickRouterFallback(t.Context())
	sp.reconcileColdSwitch(t.Context())
	if f.count("agent.start") != 0 {
		t.Fatalf("cold-switch tick relaunched Router while paused: agent.start=%d", f.count("agent.start"))
	}

	// Explicit RestartRouter clears the pause flag and launches the Router.
	sp.mu.Lock()
	sp.routerFallback.Intent = nil
	sp.routerFallback.Phase = ""
	sp.mu.Unlock()
	if err := sp.RestartRouter(t.Context()); err != nil {
		t.Fatalf("RestartRouter: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		launching := sp.routerLaunching
		cancelled := sp.routerStartupCancelled
		sp.mu.Unlock()
		if !launching && !cancelled && f.count("agent.start") >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sp.mu.Lock()
	cancelled := sp.routerStartupCancelled
	sp.mu.Unlock()
	if cancelled {
		t.Fatal("RestartRouter did not clear routerStartupCancelled")
	}
	if f.count("agent.start") < 1 {
		t.Fatalf("RestartRouter did not relaunch Router: agent.start=%d", f.count("agent.start"))
	}
}

func TestCancelRouterStartupGuardsActiveAndNonLoginSessions(t *testing.T) {
	isolateHistory(t)

	t.Run("missing pane_id rejected", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		rec := requestCancelStartup(sp, `{}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing pane_id = %d, want 400", rec.Code)
		}
	})

	t.Run("non-login tool approval rejected", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wActive", routerLabel, routerName, "claude", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].session = "sess-active"
		f.panes[pane].screen = bashApprovalScr

		rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("non-login approval cancel = %d, want 409 (%s)", rec.Code, rec.Body.String())
		}
		if f.count("workspace.close") != 0 {
			t.Fatal("non-login Router pane must not be closed")
		}
		if sp.s.superState(t.Context()).Router.StartupCancelled {
			t.Fatal("routerStartupCancelled must stay false on rejection")
		}
	})

	t.Run("recovered idle session rejected", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wIdle", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[pane].status = "idle"
		f.panes[pane].screen = "codex> ready for tasks"

		rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("idle session cancel = %d, want 409 (%s)", rec.Code, rec.Body.String())
		}
		if f.count("workspace.close") != 0 {
			t.Fatal("recovered Router pane must not be closed")
		}
	})

	t.Run("stale pane_id rejected", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wCurrent", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = codexLoginScreen

		rec := requestCancelStartup(sp, `{"pane_id":"wOld:p1"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("stale pane cancel = %d, want 409 (%s)", rec.Code, rec.Body.String())
		}
		if f.count("workspace.close") != 0 {
			t.Fatal("stale pane_id must not close current Router pane")
		}
	})

	t.Run("active session fallen back to login dialog is allowed", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wRelogin", routerLabel, routerName, "claude", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].session = "sess-expired"
		f.panes[pane].screen = claudeLoginScreen

		rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("expired login cancel = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		if f.count("workspace.close") != 1 {
			t.Fatalf("workspace.close count = %d, want 1", f.count("workspace.close"))
		}
	})

	t.Run("exited login pane pauses without zeroing routerLaunchAt", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		launchAt := time.Now().Add(-5 * time.Second)
		sp.mu.Lock()
		sp.routerLaunchAt = launchAt
		sp.mu.Unlock()

		rec := requestCancelStartup(sp, `{"pane_id":"wGone:p1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("exited pane cancel = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		sp.mu.Lock()
		gotAt := sp.routerLaunchAt
		gotCancelled := sp.routerStartupCancelled
		sp.mu.Unlock()
		if !gotCancelled || !gotAt.Equal(launchAt) {
			t.Fatalf("cancelled=%t launchAt=%v, want true and preserved %v", gotCancelled, gotAt, launchAt)
		}
	})
}

func TestCancelRouterStartupClearedBySettingsAndSwitch(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	// Verify skipRouterHandoverLocked allows skipping handover when blocked with no session.
	sp.mu.Lock()
	if !sp.skipRouterHandoverLocked(liveAgent{Status: "blocked", Session: ""}) {
		sp.mu.Unlock()
		t.Fatal("expected blocked agent without session to skip handover")
	}
	sp.routerStartupCancelled = true
	sp.routerCancelledPane = "wOld:p1"
	sp.mu.Unlock()

	// Saving updated Router settings clears routerStartupCancelled.
	edited := sp.st.Settings
	edited.RouterKind = "codex"
	payload, err := json.Marshal(map[string]any{"settings": edited})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(string(payload)))
	rec := httptest.NewRecorder()
	sp.s.superSaveSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("superSaveSettings = %d: %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	cancelledAfterSettings := sp.routerStartupCancelled
	sp.mu.Unlock()
	if cancelledAfterSettings {
		t.Fatal("saving new Router settings should clear routerStartupCancelled")
	}
}

func TestCancelRouterStartupRace(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wRace", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = codexLoginScreen

	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				_ = sp.CancelRouterStartup(ctx, pane)
			case 1:
				sp.tick(ctx)
				sp.tickRouterFallback(ctx)
			case 2:
				_ = sp.s.superState(ctx)
			}
		}(i)
	}
	wg.Wait()
}
