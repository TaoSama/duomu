package duomu

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// routerRetryClock keeps the test's time advances synchronized with the
// asynchronous resource guard started by tick.
type routerRetryClock struct {
	mu  sync.RWMutex
	now time.Time
}

func newRouterRetryClock() *routerRetryClock {
	return &routerRetryClock{now: time.Now().UTC().Add(time.Minute)}
}

func (c *routerRetryClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *routerRetryClock) Add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

func TestRouterScreenErrorWarningsAndExplicitStops(t *testing.T) {
	// Non-fatal warnings (including warnings quoting an earlier recovered API
	// error in prose, and their ordinary tree continuations) must be ignored.
	for _, screen := range []string{
		"⚠ Warning: model preview is deprecated\n  ⎿  continuing with default settings\n  └  details\n❯",
		"⚠ 警告：当前会话较长\n  │ 建议稍后交接\n❯",
		"⚠ gpt-x is no longer available. Using gpt-y instead\n❯",
		"⚠ Warning: model fallback recovered after API Error: connection reset; continuing\n❯",
		"⚠ Warning: rate limit approaching\n  └  recovered after API Error: connection reset\n❯",
	} {
		if msg, _ := routerScreenError(screen, false); msg != "" {
			t.Errorf("non-fatal warning matched as fatal error: %q from %q", msg, screen)
		}
	}

	// Explicit CLI API error on a continuation line after a warning must NOT be swallowed.
	for _, tc := range []struct {
		screen string
		want   string
	}{
		{"⚠ Warning: retry fallback active\n⎿ API Error: connection reset\n❯", "⎿ API Error: connection reset"},
		{"⚠ Warning: model fallback\n  ⎿  API Error: Overloaded\n❯", "⎿  API Error: Overloaded"},
		{"⚠ API Error: 429 Too Many Requests\n❯", "⚠ API Error: 429 Too Many Requests"},
	} {
		if got, _ := routerScreenError(tc.screen, false); got != tc.want {
			t.Fatalf("routerScreenError(%q) = %q, want %q", tc.screen, got, tc.want)
		}
	}

	// Region 400 and quick-cancel executor errors must be detected.
	for _, tc := range []struct {
		screen string
		want   routerErrorClass
	}{
		{"■ API Error: 400 FAILED_PRECONDITION: User location is not supported for the API use\n❯", routerErrRegion},
		{"■ Agent executor error: CORTEX_STEP_STATUS_CANCELLED\n❯", routerErrQuickTransient},
		{"■ API Error: 404 model not found\n❯", routerErrPermanent},
	} {
		msg, _ := routerScreenError(tc.screen, false)
		if msg == "" {
			t.Fatalf("missed router error on screen: %q", tc.screen)
		}
		if got := classifyRouterTurnError(msg); got != tc.want {
			t.Fatalf("classifyRouterTurnError(%q) = %v, want %v", msg, got, tc.want)
		}
	}
}

func TestClassifyRouterTurnErrorFourTiersAndPrecedence(t *testing.T) {
	for _, tc := range []struct {
		msg      string
		want     routerErrorClass
		wantKind agentStop
	}{
		// Quick transient (2s, 5s) — incidental numbers like "429 ms" or "index 503" must NOT hijack classification
		{"Agent executor error: CORTEX_STEP_STATUS_CANCELLED", routerErrQuickTransient, stopBlip},
		{"expected pending step, got completed", routerErrQuickTransient, stopBlip},
		{"Send Message Error: Failed to start a conversation: backend returned an empty conversation id", routerErrQuickTransient, stopBlip},
		{"operation canceled", routerErrQuickTransient, stopBlip},
		{"API Error: step at index 503 failed: operation canceled", routerErrQuickTransient, stopBlip},
		{"executor error; stopped after 429 ms", routerErrQuickTransient, stopBlip},
		// Region restricted (0 retries with dedicated proxy hint) — explicit 400 wins even when body mentions tenant 403
		{"API Error: 400 FAILED_PRECONDITION: User location is not supported for the API use", routerErrRegion, stopBlip},
		{"API Error: 400; region is not supported in tenant 403", routerErrRegion, stopBlip},
		{"API Error: 400; tenant (403 Forbidden); region is not supported", routerErrRegion, stopBlip},
		{"API Error: Bad Request (400); User location is not supported", routerErrRegion, stopBlip},
		{"API Error: tenant (403); region is not supported", routerErrRegion, stopBlip},
		{"Error: country, region, or territory not supported", routerErrRegion, stopBlip},
		{"当前网络出口落在了该引擎不支持的地区", routerErrRegion, stopBlip},
		// Server transient (20s, 1m, 3m) — explicit labeled HTTP status wins over incidental parens/phrases/words
		{"429", routerErrServerTransient, stopQuota},
		{"API Error: 429 Too Many Requests", routerErrServerTransient, stopQuota},
		{"API Error: Too Many Requests (429); region is not supported", routerErrServerTransient, stopQuota},
		{"API Error: Request rejected (429); region is not supported", routerErrServerTransient, stopQuota},
		{"API Error: 501; region is not supported", routerErrServerTransient, stopBlip},
		{"API Error: 503 Service Unavailable", routerErrServerTransient, stopBlip},
		{"API Error: Service Unavailable (503); region is not supported", routerErrServerTransient, stopBlip},
		{"API Error: 503 Service Unavailable; region is not supported", routerErrServerTransient, stopBlip},
		{"API Error: 503; the upstream authentication service is unavailable", routerErrServerTransient, stopBlip},
		{"Send Message Error: tenant (403); HTTP 503 Service Unavailable", routerErrServerTransient, stopBlip},
		{"Send Message Error: tenant (403 Forbidden); HTTP 503 Service Unavailable", routerErrServerTransient, stopBlip},
		{"API Error: HTTP Version Not Supported (505); HTTP 503 Service Unavailable", routerErrServerTransient, stopBlip},
		{"API Error: tenant (403 Forbidden); status code 503", routerErrServerTransient, stopBlip},
		{"API Error: tenant (403); status code 503", routerErrServerTransient, stopBlip},
		{"API Error: 408 Request Timeout; region is not supported", routerErrServerTransient, stopBlip},
		{"Send Message Error: Connection dropped", routerErrServerTransient, stopBlip},
		{"API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 可于 03:02 UTC 后重试", routerErrServerTransient, stopQuota},
		// Permanent (0 retries) — 413 produces stopPayload; 402/505 use non-auth generic rejection; explicit 4xx wins over region
		{"Not logged in", routerErrPermanent, stopHandOff},
		{"API Error: 401 Unauthorized", routerErrPermanent, stopHandOff},
		{"API Error: 403 Forbidden; user location is not supported", routerErrPermanent, stopHandOff},
		{"API Error: Forbidden (403); user location is not supported", routerErrPermanent, stopHandOff},
		{"API Error: (403 Forbidden)", routerErrPermanent, stopHandOff},
		{"API Error: 404 model not found", routerErrPermanent, stopBlip},
		{"API Error: Not Found (404)", routerErrPermanent, stopBlip},
		{"API Error: Unsupported Media Type (415)", routerErrPermanent, stopBlip},
		{"Error: 415 Unsupported Media Type", routerErrPermanent, stopBlip},
		{"API Error: Payment Required (402)", routerErrPermanent, stopBlip},
		{"API Error: 402 Payment Required", routerErrPermanent, stopBlip},
		{"API Error: 414 URI Too Long", routerErrPermanent, stopBlip},
		{"API Error: Request Header Fields Too Large (431)", routerErrPermanent, stopBlip},
		{"API Error: HTTP Version Not Supported (505)", routerErrPermanent, stopBlip},
		{"API Error: 505 HTTP Version Not Supported", routerErrPermanent, stopBlip},
		{"API Error: Request rejected (410); region is not supported", routerErrPermanent, stopBlip},
		{"API Error: 451 Unavailable For Legal Reasons; region is not supported", routerErrPermanent, stopBlip},
		{"API Error: 400 invalid_request_error", routerErrPermanent, stopBlip},
		{"API Error: 400 context length exceeded", routerErrPermanent, stopBlip},
		{"unexpected status 413 Payload Too Large", routerErrPermanent, stopPayload},
		{"API Error: 413 Payload Too Large; user location is not supported", routerErrPermanent, stopPayload},
		{"API Error:(413)", routerErrPermanent, stopPayload},
		{"API Error: (413)", routerErrPermanent, stopPayload},
		{"API Error: Content Too Large (413)", routerErrPermanent, stopPayload},
		{"API Error: Payload Too Large (413); user location is not supported", routerErrPermanent, stopPayload},
		{"API Error: Request rejected (413)", routerErrPermanent, stopPayload},
		{"API Error: Request rejected (413); user location is not supported", routerErrPermanent, stopPayload},
		{"Send Message Error: Failed to start a conversation: unauthorized", routerErrPermanent, stopHandOff},
		{"Send Message Error: Failed to start a conversation: HTTP 413 Payload Too Large", routerErrPermanent, stopPayload},
		{"Send Message Error: Request rejected (413)", routerErrPermanent, stopPayload},
		{"Send Message Error:(413)", routerErrPermanent, stopPayload},
	} {
		gotClass, gotKind := classifyRouterFailure(tc.msg)
		if gotClass != tc.want || gotKind != tc.wantKind {
			t.Errorf("classifyRouterFailure(%q) = (%v, %v), want (%v, %v)", tc.msg, gotClass, gotKind, tc.want, tc.wantKind)
		}
	}

	for _, msg413 := range []string{
		"API Error: 413 Payload Too Large; user location is not supported",
		"API Error:(413)",
		"API Error: Content Too Large (413)",
		"API Error: Request rejected (413)",
		"Send Message Error: Request rejected (413)",
		"Send Message Error:(413)",
	} {
		class, kind := classifyRouterFailure(msg413)
		if waits := routerRetrySchedule(class); len(waits) != 0 {
			t.Fatalf("%q must have 0 retries, got %v", msg413, waits)
		}
		if notice := formatRouterErrorNotice(msg413, msg413, kind, class, 0, false); !strings.Contains(notice, routerPayloadStopNotice) {
			t.Fatalf("%q notice = %q, want payload notice", msg413, notice)
		}
		turn := &routerTurn{Alerted: true, FailReason: msg413}
		if got := turn.problem(); got != routerPayloadStopNotice {
			t.Fatalf("%q turn.problem() = %q, want %q", msg413, got, routerPayloadStopNotice)
		}
	}
}

func TestRouterFourTierSilentRetryAndTerminalNotices(t *testing.T) {
	t.Run("quick transient retries silently at 2s and 5s then surfaces once", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		clock := newRouterRetryClock()
		cur := clock.Now()
		sp.nowFn = clock.Now

		pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
		p := f.panes[pane]
		p.sim = true
		if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
			t.Fatal(err)
		}
		sp.tick(t.Context())
		entriesBefore := len(sp.st.Entries)

		p.sim, p.status, p.screen = false, "idle", "■ Agent executor error: CORTEX_STEP_STATUS_CANCELLED\n❯"
		cur = clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)

		if sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(cur.Add(2*time.Second)) || sp.routerTurn.Alerted {
			t.Fatalf("expected 2s silent retry: %+v", sp.routerTurn)
		}
		if len(sp.st.Entries) != entriesBefore {
			t.Fatalf("silent retry spammed chat: %+v", sp.st.Entries[entriesBefore:])
		}

		cur = clock.Add(2 * time.Second)
		p.onPrompt = func(s string) { p.said = append(p.said, s); p.seq++ }
		sp.routerSettled(t.Context(), pane)
		cur = clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)
		if sp.routerTurn.Retries != 1 || !sp.routerTurn.RetryAt.Equal(cur.Add(5*time.Second)) || sp.routerTurn.Alerted {
			t.Fatalf("expected 5s silent retry: %+v", sp.routerTurn)
		}
		if len(sp.st.Entries) != entriesBefore {
			t.Fatalf("second silent retry spammed chat: %+v", sp.st.Entries[entriesBefore:])
		}

		cur = clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)
		cur = clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)
		if !sp.routerTurn.Alerted || !sp.routerTurn.RetryAt.IsZero() {
			t.Fatalf("expected terminal alert after 2 retries: %+v", sp.routerTurn)
		}
		if len(sp.st.Entries) != entriesBefore+1 {
			t.Fatalf("expected exactly 1 terminal error entry, got %d", len(sp.st.Entries)-entriesBefore)
		}
		last := sp.st.Entries[len(sp.st.Entries)-1]
		if last.Tone != "error" || !strings.Contains(last.Text, "自动重试 2 次后仍未恢复") || !strings.Contains(last.Text, "换 Agent 重试") {
			t.Fatalf("unexpected terminal quick-retry notice: %+v", last)
		}
	})

	t.Run("region 400 fails immediately with zero retries and keeps proxy hint across reload", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		clock := newRouterRetryClock()
		sp.nowFn = clock.Now

		pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
		p := f.panes[pane]
		p.sim = true
		if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
			t.Fatal(err)
		}
		sp.tick(t.Context())
		entriesBefore := len(sp.st.Entries)

		p.sim, p.status, p.screen = false, "idle", "■ API Error: 400 FAILED_PRECONDITION: User location is not supported for the API use\n❯"
		clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)

		if sp.routerTurn == nil || !sp.routerTurn.Alerted || !sp.routerTurn.RetryAt.IsZero() || sp.routerTurn.FailClass != "region" {
			t.Fatalf("region 400 must fail immediately with 0 retries: %+v", sp.routerTurn)
		}
		if len(sp.st.Entries) != entriesBefore+1 {
			t.Fatalf("expected 1 immediate region notice, got %d", len(sp.st.Entries)-entriesBefore)
		}
		last := sp.st.Entries[len(sp.st.Entries)-1]
		if !strings.Contains(last.Text, "不支持的地区") || !strings.Contains(last.Text, "代理") || !strings.Contains(last.Text, "换 Agent 重试") {
			t.Fatalf("unexpected region notice: %+v", last)
		}
		if !strings.Contains(sp.routerProblem, "代理") {
			t.Fatalf("routerProblem missing proxy hint: %q", sp.routerProblem)
		}
		reopened := reopenRouterHub(t, sp)
		if !strings.Contains(reopened.routerProblem, "代理") || reopened.routerTurn == nil || !reopened.routerTurn.RetryAt.IsZero() {
			t.Fatalf("reopened region turn = %+v problem=%q", reopened.routerTurn, reopened.routerProblem)
		}
	})

	t.Run("generic 429 retries silently and private turn redacts notices", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		clock := newRouterRetryClock()
		cur := clock.Now()
		sp.nowFn = clock.Now

		pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
		p := f.panes[pane]
		p.sim = true
		if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
			t.Fatal(err)
		}
		sp.tick(t.Context())
		entriesBefore := len(sp.st.Entries)

		p.sim, p.status, p.screen = false, "idle", "API Error: 429 Too Many Requests\n❯"
		cur = clock.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)
		if sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(cur.Add(20*time.Second)) || sp.routerTurn.Alerted || len(sp.st.Entries) != entriesBefore {
			t.Fatalf("generic 429 should schedule 20s silent retry: turn=%+v entries=%d", sp.routerTurn, len(sp.st.Entries)-entriesBefore)
		}

		// Private turn redacts region errors immediately with zero retries and no secret leak.
		f2 := newFakeHerdr(t)
		sp2 := newRouterTestSuper(t, f2)
		sp2.nowFn = clock.Now
		pane2 := f2.add("router", routerLabel, routerName, "claude", sp2.routerDir())
		p2 := f2.panes[pane2]
		p2.sim = true
		sp2.Ingest("system", "ext:private:room", "fixture", "private work", "", routerName, "")
		sp2.tick(t.Context())
		p2.sim, p2.status, p2.screen = false, "idle", "■ API Error: 400 FAILED_PRECONDITION: User location is not supported (secret-proxy-token)\n❯"
		cur = clock.Add(5 * time.Second)
		sp2.routerSettled(t.Context(), pane2)
		if !sp2.routerTurn.Alerted || !sp2.routerTurn.RetryAt.IsZero() || sp2.routerTurn.FailReason != "Agent API error" || sp2.routerTurn.FailClass != "redacted" {
			t.Fatalf("private region turn = %+v", sp2.routerTurn)
		}
		ev := chatEvents(sp2)
		if strings.Contains(ev, "secret-proxy-token") || strings.Contains(ev, "代理") || !strings.Contains(ev, "Agent API error") {
			t.Fatalf("private turn leaked details or lost redaction: %q", ev)
		}
	})

	t.Run("explicit HTTP status drives both routerSettled and deliveryRejectedLocked", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			errLine      string
			wantWait     time.Duration
			wantPayload  bool
			wantSubstr   string
			forbidSubstr string
		}{
			{"400 region with tenant 403", "API Error: 400; region is not supported in tenant 403", 0, false, "代理", "鉴权失效"},
			{"503 with authentication wording", "API Error: 503; the upstream authentication service is unavailable", 20 * time.Second, false, "", ""},
			{"labeled HTTP 503 beats tenant (403)", "Send Message Error: tenant (403); HTTP 503 Service Unavailable", 20 * time.Second, false, "", ""},
			{"labeled HTTP 503 beats tenant (403 Forbidden)", "Send Message Error: tenant (403 Forbidden); HTTP 503 Service Unavailable", 20 * time.Second, false, "", ""},
			{"labeled HTTP 503 beats 505 phrase", "API Error: HTTP Version Not Supported (505); HTTP 503 Service Unavailable", 20 * time.Second, false, "", ""},
			{"executor error with 429 ms", "executor error; stopped after 429 ms", 2 * time.Second, false, "", ""},
			{"compact API Error:(413) payload notice", "API Error:(413)", 0, true, "", ""},
			{"text-prefixed Content Too Large (413) payload notice", "API Error: Content Too Large (413)", 0, true, "", ""},
			{"text-prefixed Not Found (404) zero retry", "API Error: Not Found (404)", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"text-prefixed Unsupported Media Type (415) zero retry", "API Error: Unsupported Media Type (415)", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"forward Error: 415 Unsupported Media Type zero retry", "Error: 415 Unsupported Media Type", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"forward 402 Payment Required non-auth notice", "API Error: 402 Payment Required", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"reverse Payment Required (402) non-auth notice", "API Error: Payment Required (402)", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"forward 505 HTTP Version Not Supported zero retry", "API Error: 505 HTTP Version Not Supported", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"reverse HTTP Version Not Supported (505) zero retry", "API Error: HTTP Version Not Supported (505)", 0, false, "请求被模型服务拒绝", "鉴权失效"},
			{"long >240B diagnostic with trailing HTTP 503 after Not Found (404)", "API Error: previous check Not Found (404); " + strings.Repeat("diag ", 52) + "; HTTP 503 Service Unavailable", 20 * time.Second, false, "", ""},
			{"long >240B diagnostic with trailing HTTP 413 Content Too Large", "API Error: upload staging " + strings.Repeat("detail ", 40) + "; HTTP 413 Content Too Large", 0, true, "", ""},
			{"long >240B 400 diagnostic with trailing region after 411", "API Error: Length Required (411); " + strings.Repeat("context ", 36) + "; HTTP 400 Bad Request; location_not_supported", 0, false, "代理", "鉴权失效"},
			{"parenthesized 413 payload notice", "API Error: Request rejected (413)", 0, true, "", ""},
		} {
			t.Run("settled/"+tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				clock := newRouterRetryClock()
				cur := clock.Now()
				sp.nowFn = clock.Now
				pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
				p := f.panes[pane]
				p.sim = true
				if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
					t.Fatal(err)
				}
				sp.tick(t.Context())
				p.sim, p.status, p.screen = false, "idle", "■ "+tc.errLine+"\n❯"
				cur = clock.Add(5 * time.Second)
				sp.routerSettled(t.Context(), pane)
				if tc.wantPayload {
					if sp.routerTurn == nil || !sp.routerTurn.Alerted || !sp.routerTurn.RetryAt.IsZero() {
						t.Fatalf("expected 0-retry alerted payload turn: %+v", sp.routerTurn)
					}
					if sp.routerProblem != routerPayloadStopNotice || !strings.Contains(chatEvents(sp), routerPayloadStopNotice) {
						t.Fatalf("missing payload stop notice: problem=%q events=%q", sp.routerProblem, chatEvents(sp))
					}
					return
				}
				if tc.wantWait == 0 {
					if sp.routerTurn == nil || !sp.routerTurn.Alerted || !sp.routerTurn.RetryAt.IsZero() {
						t.Fatalf("expected 0-retry terminal turn: %+v", sp.routerTurn)
					}
					ev := chatEvents(sp)
					if sp.routerProblem == "" || (tc.wantSubstr != "" && !strings.Contains(ev, tc.wantSubstr)) || (tc.forbidSubstr != "" && strings.Contains(ev, tc.forbidSubstr)) {
						t.Fatalf("unexpected terminal notice: problem=%q events=%q", sp.routerProblem, ev)
					}
					reopened := reopenRouterHub(t, sp)
					if reopened.routerTurn == nil || !reopened.routerTurn.RetryAt.IsZero() || reopened.routerProblem != sp.routerProblem {
						t.Fatalf("after reload: turn=%+v problem=%q, want %q", reopened.routerTurn, reopened.routerProblem, sp.routerProblem)
					}
					return
				}
				if sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(cur.Add(tc.wantWait)) || sp.routerTurn.Alerted {
					t.Fatalf("got retryAt=%v alerted=%v, want +%s silent", sp.routerTurn.RetryAt, sp.routerTurn.Alerted, tc.wantWait)
				}
			})

			t.Run("rejected/"+tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				clock := newRouterRetryClock()
				cur := clock.Now()
				sp.nowFn = clock.Now
				pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
				_, tr, err := sp.sayLocked("work", "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				sp.mu.Lock()
				sp.deliveryRejectedLocked(routerName, pane, []*Trigger{tr}, tc.errLine)
				sp.mu.Unlock()
				if tc.wantPayload {
					if tr.Status != "failed" || !strings.Contains(chatEvents(sp), routerPayloadStopNotice) {
						t.Fatalf("expected 0-retry payload notice on rejected delivery: status=%s events=%q", tr.Status, chatEvents(sp))
					}
					return
				}
				if tc.wantWait == 0 {
					ev := chatEvents(sp)
					if tr.Status != "failed" || (sp.routerTurn != nil && !sp.routerTurn.RetryAt.IsZero()) {
						t.Fatalf("expected 0-retry rejected delivery: status=%s turn=%+v", tr.Status, sp.routerTurn)
					}
					if (tc.wantSubstr != "" && !strings.Contains(ev, tc.wantSubstr)) || (tc.forbidSubstr != "" && strings.Contains(ev, tc.forbidSubstr)) {
						t.Fatalf("unexpected rejected notice: events=%q", ev)
					}
					return
				}
				if sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(cur.Add(tc.wantWait)) || tr.Status != "queued" {
					t.Fatalf("rejected %s: turn=%+v status=%s, want +%s queued", tc.name, sp.routerTurn, tr.Status, tc.wantWait)
				}
			})
		}

		// Real Prompt -> deliver -> deliveryRejectedLocked -> SQLite reload: 0 resends for long region 400, 505, and 402.
		for _, tc := range []struct {
			name, errText, wantSubstr, forbidSubstr string
		}{
			{"long_region_400", "Length Required (411); " + strings.Repeat("context ", 36) + "; HTTP 400 Bad Request; location_not_supported", "代理", "鉴权失效"},
			{"505_forward", "505 HTTP Version Not Supported", "请求被模型服务拒绝", "鉴权失效"},
			{"505_reverse", "HTTP Version Not Supported (505)", "请求被模型服务拒绝", "鉴权失效"},
			{"402_forward", "402 Payment Required", "请求被模型服务拒绝", "鉴权失效"},
			{"402_reverse", "Payment Required (402)", "请求被模型服务拒绝", "鉴权失效"},
		} {
			t.Run("deliver_rejected_reload/"+tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				wait := promptConfirmWait
				promptConfirmWait = 800 * time.Millisecond
				t.Cleanup(func() { promptConfirmWait = wait })
				clock := newRouterRetryClock()
				sp.nowFn = clock.Now
				pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
				p := f.panes[pane]
				p.sim, p.status, p.screen = false, "idle", "╭────╮\n│ > \n╰────╯"
				p.onPrompt = func(string) {
					p.seq++
					p.screen = "⚠ Send Message Error\n  ⎿  Failed to start a conversation: " + tc.errText + "\n╭────╮\n│ > \n╰────╯"
				}
				_, tr, err := sp.sayLocked("work", "", "", "")
				if err != nil {
					t.Fatal(err)
				}
				sp.deliver(t.Context(), routerName, []*Trigger{tr})
				ev := chatEvents(sp)
				if tr.Status != "failed" || f.count("agent.prompt") != 1 || !strings.Contains(ev, tc.wantSubstr) || strings.Contains(ev, tc.forbidSubstr) {
					t.Fatalf("status=%s prompts=%d events=%q", tr.Status, f.count("agent.prompt"), ev)
				}
				reopened := reopenRouterHub(t, sp)
				reopened.nowFn = func() time.Time { return clock.Now().Add(time.Minute) }
				reopened.tick(t.Context())
				if f.count("agent.prompt") != 1 {
					t.Fatalf("reopened hub resent zero-retry error: prompts=%d", f.count("agent.prompt"))
				}
			})
		}

		// Verify persisted FailClass survives SQLite reload after clipping a >240B 413 diagnostic.
		t.Run("long 413 FailClass persists across hub restart", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			clock := newRouterRetryClock()
			sp.nowFn = clock.Now
			pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
			p := f.panes[pane]
			p.sim = true
			if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			long413 := "■ API Error: upload staging " + strings.Repeat("detail ", 40) + "; HTTP 413 Content Too Large\n❯"
			p.sim, p.status, p.screen = false, "idle", long413
			clock.Add(5 * time.Second)
			sp.routerSettled(t.Context(), pane)
			if sp.routerProblem != routerPayloadStopNotice || sp.routerTurn.FailClass != "payload" {
				t.Fatalf("before reload: problem=%q failClass=%q", sp.routerProblem, sp.routerTurn.FailClass)
			}
			reopened := reopenRouterHub(t, sp)
			if reopened.routerProblem != routerPayloadStopNotice {
				t.Fatalf("after reload: problem=%q, want %q", reopened.routerProblem, routerPayloadStopNotice)
			}
		})
	})
}
