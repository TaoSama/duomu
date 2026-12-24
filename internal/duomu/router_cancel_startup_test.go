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
	codexLoginScreen     = "Welcome to Codex\nChoose how you want to use Codex.\n› 1. Sign in with ChatGPT\n  2. Sign in with Device Code\n  3. Sign in in another way\n\nEnter to confirm"
	claudeLoginScreen    = "Select login method:\n❯ 1. Anthropic account\n  2. API key\n\nEnter to confirm · Esc to cancel"
	codexTrustScreen     = "Welcome to Codex, OpenAI's command-line coding agent\n\n> You are in /workspaces/sample-repo\n\n  Do you trust the contents of this directory?\n\n› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue"
	agyProxy407Screen    = "Error: 407 Proxy Authentication Required via http://127.0.0.1:7890\nSelect authentication method:\n> 1. Retry\n  2. Exit\n\n↑/↓ Navigate · enter Select"
	agyProxy403Screen    = "proxy http://127.0.0.1:7890: CONNECT cloudcode-pa.googleapis.com:443: 403 Forbidden\nSelect login method:\n> 1. Google OAuth\n  2. Use a Google Cloud project\n\n↑/↓ Navigate · enter Select"
	bashApprovalScr      = "Bash command\n  git push origin main\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel · Tab to amend"
	bashSignInChatGPTScr = "Bash command\n  curl https://chatgpt.com\n  Sign in to check documentation\n\nDo you want to proceed?\n❯ 1. Yes\n  2. Yes, and don't ask again for: curl https://chatgpt.com\n  3. No\n\nEsc to cancel · Tab to amend"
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

func decodeErrorJSON(t *testing.T, rec *httptest.ResponseRecorder) (code, msg string) {
	t.Helper()
	var out struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode error json %q: %v", rec.Body.String(), err)
	}
	return out.Code, out.Error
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
		{"bash command mentioning Sign in and chatgpt.com", bashSignInChatGPTScr, false},
		{"plain idle prompt", "codex> ready", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, visible := visibleApproval(tc.screen)
			got := visible && isLoginApproval(ap)
			if got != tc.want {
				t.Fatalf("isLoginApproval(%s) = %t (visible=%t, mark=%+v), want %t", tc.name, got, visible, classifyApproval(ap), tc.want)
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
	if isLoginHeading("sign in to check documentation") {
		t.Fatal("command description prose must not match isLoginHeading")
	}
}

func TestPostChoiceAuthScreensAllThreeCLIsAndNoSecretLeak(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fixture   string
		wantTitle string
		secrets   []string
	}{
		{"codex browser", "codex-auth-browser", codexAuthTitle, []string{"auth.example.test", "secret-state-token"}},
		{"codex api key", "codex-auth-apikey", codexAuthTitle, []string{"sk-test-secret-api-key-value-never-show-on-card"}},
		{"codex device code", "codex-auth-device", codexAuthTitle, []string{"auth.example.test", "ABCD-9876"}},
		{"claude browser", "claude-auth-browser", claudeAuthTitle, []string{"auth.example.test", "secret-challenge", "secret-auth-code-12345"}},
		{"agy browser", "agy-auth-browser", agyAuthTitle, []string{"auth.example.test", "secret-agy-state", "secret-agy-callback-code"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := readDialogFixture(t, tc.fixture)
			ap, visible := visibleApproval(raw)
			if !visible || !ap.TerminalOnly || len(ap.Choices) != 0 {
				t.Fatalf("expected terminal-only login approval for %s, got visible=%t ap=%+v", tc.name, visible, ap)
			}
			if ap.Title != tc.wantTitle {
				t.Fatalf("title = %q, want %q", ap.Title, tc.wantTitle)
			}
			if !isLoginApproval(ap) {
				t.Fatalf("isLoginApproval(%s) = false, want true", tc.name)
			}
			mark := classifyApproval(ap)
			if mark == nil || mark.Label != loginApprovalLabel || mark.Tone != "attn" {
				t.Fatalf("mark = %+v, want %q/attn", mark, loginApprovalLabel)
			}
			if ap.Screen != "" {
				t.Fatalf("terminal-only auth card must not carry raw screen: %q", ap.Screen)
			}
			for _, secret := range tc.secrets {
				if strings.Contains(ap.Question, secret) || strings.Contains(ap.Title, secret) || strings.Contains(ap.Screen, secret) {
					t.Fatalf("auth card leaked secret %q: %+v", secret, ap)
				}
			}
			// Quoted in a normal reply above an idle composer must NOT trigger.
			quoted := "● Terminal showed:\n" + raw + "\n────\n> \n────\n? for shortcuts\n"
			if screenAsks(quoted) {
				t.Fatalf("quoted %s above idle composer must not trigger screenAsks", tc.name)
			}
		})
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
		{"claude post-choice browser auth", "claude", readDialogFixture(t, "claude-auth-browser"), http.StatusOK, "已取消 Claude 启动"},
		{"codex login", "codex", codexLoginScreen, http.StatusOK, "已取消 Codex 启动"},
		{"codex post-choice browser auth", "codex", readDialogFixture(t, "codex-auth-browser"), http.StatusOK, "已取消 Codex 启动"},
		{"codex post-choice api key", "codex", readDialogFixture(t, "codex-auth-apikey"), http.StatusOK, "已取消 Codex 启动"},
		{"codex post-choice device code", "codex", readDialogFixture(t, "codex-auth-device"), http.StatusOK, "已取消 Codex 启动"},
		{"agy login", "agy", agyLoginScreen, http.StatusOK, "已取消 Antigravity 启动"},
		{"agy post-choice browser auth", "agy", readDialogFixture(t, "agy-auth-browser"), http.StatusOK, "已取消 Antigravity 启动"},
		{"agy terms onboarding", "agy", agyTermsScreen, http.StatusOK, "已取消 Antigravity 启动"},
		{"codex trust rejected", "codex", codexTrustScreen, http.StatusConflict, ""},
		{"bash command with Sign in and chatgpt.com rejected", "claude", bashSignInChatGPTScr, http.StatusConflict, ""},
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

func TestCancelRouterStartupAbortsIfLoginCompletesBeforeWorkspaceClose(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("wRaceClose", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = codexLoginScreen

	// When the close path lists workspaces (2nd list call, after liveAgentsDetailed),
	// simulate the user finishing sign-in: the agent transitions to working with a
	// new session and leaves the login UI.
	listCalls := 0
	f.afterList = func() {
		listCalls++
		if listCalls == 2 {
			f.panes[pane].status = "working"
			f.panes[pane].session = "sess-signed-in"
			f.panes[pane].screen = "codex> Working on your request..."
		}
	}

	rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("cancel after login completed = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	code, _ := decodeErrorJSON(t, rec)
	if code != "not_login_prompt" {
		t.Fatalf("error code = %q, want not_login_prompt", code)
	}
	if f.count("workspace.close") != 0 || f.count("pane.close") != 0 {
		t.Fatalf("signed-in Router must not be closed: workspace.close=%d pane.close=%d", f.count("workspace.close"), f.count("pane.close"))
	}
	sp.mu.Lock()
	cancelled := sp.routerStartupCancelled
	sp.mu.Unlock()
	if cancelled {
		t.Fatal("routerStartupCancelled must remain false when close is aborted")
	}
}

func TestCancelRouterStartupStaleCardCannotRepauseAfterRestart(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	oldPane := f.add("wOld", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[oldPane].status = "blocked"
	f.panes[oldPane].screen = codexLoginScreen

	// 1. Cancel oldPane -> pauses.
	if rec := requestCancelStartup(sp, `{"pane_id":"`+oldPane+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("initial cancel = %d: %s", rec.Code, rec.Body.String())
	}

	// 2. User restarts -> pause clears and a new Router pane starts, then later exits.
	if err := sp.RestartRouter(t.Context()); err != nil {
		t.Fatalf("RestartRouter: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		launching := sp.routerLaunching
		sp.mu.Unlock()
		if !launching && f.count("agent.start") >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Remove all live panes to simulate the new Router exiting.
	f.mu.Lock()
	f.panes = map[string]*fakePane{}
	f.ws = map[string]string{}
	f.mu.Unlock()

	// 3. Replaying the stale oldPane card must return 409 and NOT re-enable pause.
	stale := requestCancelStartup(sp, `{"pane_id":"`+oldPane+`"}`)
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale cancel after restart = %d, want 409 (%s)", stale.Code, stale.Body.String())
	}
	code, _ := decodeErrorJSON(t, stale)
	if code != "session_changed" {
		t.Fatalf("stale cancel error code = %q, want session_changed", code)
	}
	sp.mu.Lock()
	cancelled := sp.routerStartupCancelled
	sp.mu.Unlock()
	if cancelled {
		t.Fatal("stale card replayed after new Router exited must not re-set routerStartupCancelled")
	}
}

func TestCancelRouterStartupOnlinePaneSucceedsWhenNextConfigMachineOffline(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	// Current Router runs on online hub (""); next-launch settings point to an offline node.
	pane := f.add("wHubLogin", routerLabel, routerName, "codex", sp.routerDir())
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = codexLoginScreen

	sp.mu.Lock()
	sp.setRouterOn("", "")
	sp.st.Settings.RouterMachine = "offline-node"
	sp.mu.Unlock()

	rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel online hub pane while next config machine offline = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if f.count("workspace.close") != 1 {
		t.Fatalf("workspace.close = %d, want 1", f.count("workspace.close"))
	}
}

func TestCancelRouterStartupQuotaDeadlockAndProbeCommitGuard(t *testing.T) {
	isolateHistory(t)

	t.Run("RestartRouter recovers from frozen CascadeProbe and preserves PendingTail", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wCascade", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = codexLoginScreen

		sp.mu.Lock()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.routerFallback.Phase = fallbackSwitching
		sp.routerFallback.CascadeProbe = true
		sp.routerFallback.PendingTail = sp.newColdSwitchTailLocked(1, sp.now())
		sp.mu.Unlock()

		if rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("cancel during CascadeProbe = %d: %s", rec.Code, rec.Body.String())
		}
		if err := sp.RestartRouter(t.Context()); err != nil {
			t.Fatalf("RestartRouter must recover from paused CascadeProbe: %v", err)
		}
		sp.mu.Lock()
		cancelled := sp.routerStartupCancelled
		cascade := sp.routerFallback.CascadeProbe
		intent := sp.routerFallback.Intent
		tail := sp.routerFallback.PendingTail
		sp.mu.Unlock()
		if cancelled || cascade || intent == nil || tail == nil {
			t.Fatalf("post-restart state: cancelled=%t cascade=%t intent=%+v tail=%+v", cancelled, cascade, intent, tail)
		}
	})

	t.Run("requestRouterSwitch replaces frozen CascadeProbe after cancel", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("wSwitch", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = codexLoginScreen

		sp.mu.Lock()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.routerFallback.Phase = fallbackSwitching
		sp.routerFallback.CascadeProbe = true
		sp.mu.Unlock()

		if rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`); rec.Code != http.StatusOK {
			t.Fatalf("cancel = %d: %s", rec.Code, rec.Body.String())
		}

		sp.s.web = web.FS
		sp.s.token = "test-token"
		mux := http.NewServeMux()
		sp.s.superRoutes(mux)
		req := httptest.NewRequest(http.MethodPost, "/api/super/router/switch-agent", strings.NewReader(`{"kind":"claude","machine":"","confirm":true}`))
		req.Header.Set("Authorization", "Bearer "+sp.s.token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("switch Agent after paused CascadeProbe = %d, want 202 (%s)", rec.Code, rec.Body.String())
		}
		sp.mu.Lock()
		cancelled := sp.routerStartupCancelled
		cascade := sp.routerFallback.CascadeProbe
		sp.mu.Unlock()
		if cancelled || cascade {
			t.Fatalf("switch did not clear pause/cascade: cancelled=%t cascade=%t", cancelled, cascade)
		}
	})

	t.Run("in-flight primary probe cannot commit new intent once startup is cancelled", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.mu.Lock()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.routerFallback.Active = true
		sp.routerFallback.Phase = fallbackReady
		sp.routerFallback.Primary = routerTargetRef{Kind: "claude"}
		sp.routerStartupCancelled = true
		err := sp.routerPrimaryProbeAllowedLocked(routerProbeCascade, liveAgent{}, sp.now())
		sp.mu.Unlock()
		if err != errRouterProbeBusy {
			t.Fatalf("routerPrimaryProbeAllowedLocked while cancelled = %v, want errRouterProbeBusy", err)
		}
	})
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

	// Explicit RestartRouter clears the frozen intent + pause flag and launches the Router.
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

	t.Run("invalid JSON returns stable error code", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		rec := requestCancelStartup(sp, `{bad`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid json = %d, want 400", rec.Code)
		}
		code, _ := decodeErrorJSON(t, rec)
		if code != "invalid_request" {
			t.Fatalf("code = %q, want invalid_request", code)
		}
	})

	t.Run("close failure returns 500 with stable close_failed code", func(t *testing.T) {
		f := newFakeHerdr(t)
		f.closeError = &HerdrError{Code: "internal", Message: "backend close failed"}
		sp := newRouterTestSuper(t, f)
		pane := f.add("wCloseErr", routerLabel, routerName, "codex", sp.routerDir())
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = codexLoginScreen

		rec := requestCancelStartup(sp, `{"pane_id":"`+pane+`"}`)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("close failure = %d, want 500 (%s)", rec.Code, rec.Body.String())
		}
		code, msg := decodeErrorJSON(t, rec)
		if code != "close_failed" || msg != "未能关闭登录窗格，请稍后再试" {
			t.Fatalf("got code=%q msg=%q, want close_failed / localized msg", code, msg)
		}
		sp.mu.Lock()
		cancelled := sp.routerStartupCancelled
		sp.mu.Unlock()
		if cancelled {
			t.Fatal("close failure must not set routerStartupCancelled")
		}
	})

	t.Run("missing pane_id rejected with stable code", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		rec := requestCancelStartup(sp, `{}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing pane_id = %d, want 400", rec.Code)
		}
		code, _ := decodeErrorJSON(t, rec)
		if code != "missing_pane_id" {
			t.Fatalf("code = %q, want missing_pane_id", code)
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

	t.Run("confirmed login pane that just exited pauses without zeroing routerLaunchAt", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		launchAt := time.Now().Add(-5 * time.Second)
		sp.mu.Lock()
		sp.routerLaunchAt = launchAt
		sp.noteRouterLoginPaneLocked("wGone:p1")
		sp.mu.Unlock()

		rec := requestCancelStartup(sp, `{"pane_id":"wGone:p1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("confirmed exited pane cancel = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		sp.mu.Lock()
		gotAt := sp.routerLaunchAt
		gotCancelled := sp.routerStartupCancelled
		sp.mu.Unlock()
		if !gotCancelled || !gotAt.Equal(launchAt) {
			t.Fatalf("cancelled=%t launchAt=%v, want true and preserved %v", gotCancelled, gotAt, launchAt)
		}
	})

	t.Run("unconfirmed unknown pane when Router is dead returns 409 without pausing", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)

		rec := requestCancelStartup(sp, `{"pane_id":"wUnknown:p1"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("unconfirmed dead pane cancel = %d, want 409 (%s)", rec.Code, rec.Body.String())
		}
		sp.mu.Lock()
		cancelled := sp.routerStartupCancelled
		sp.mu.Unlock()
		if cancelled {
			t.Fatal("unconfirmed pane must not set routerStartupCancelled")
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
