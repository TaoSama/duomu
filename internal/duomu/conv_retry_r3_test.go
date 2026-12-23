package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestR3P1AuthSeparatedByContextLinesNeverAutoSwitches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		screen string
	}{
		{
			name: "403_separated_by_2_context_lines",
			screen: strings.Join([]string{
				"HTTP 403 Forbidden",
				"request-id: req_001",
				"upstream: gateway-a",
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
			}, "\n"),
		},
		{
			name: "401_separated_by_3_context_lines_after_reply",
			screen: strings.Join([]string{
				"⏺ 正在查询数据",
				"HTTP/1.1 401 Unauthorized",
				"endpoint: https://api.example.com/v1/messages",
				"request-id: req_002",
				"detail: token rejected by gateway",
				"API Error: 429 usage limit reached",
				"Retrying in 15s (attempt 3/10)",
			}, "\n"),
		},
		{
			name: "403_separated_by_5_context_lines_after_reply",
			screen: strings.Join([]string{
				"⏺ 开始分析日志",
				"Error: HTTP 403",
				"line 1: upstream gateway rejected request",
				"line 2: account scope check returned error",
				"line 3: trace-id=abc123",
				"line 4: region=us-east",
				"line 5: fallback billing header present",
				"API Error: 429 quota exceeded",
				"Retrying in 20s (attempt 2/8)",
			}, "\n"),
		},
		{
			name: "401_status_code_below_429_separated_by_3_lines",
			screen: strings.Join([]string{
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
				"detail: gateway response summary",
				"trace-id: xyz789",
				"upstream: auth-proxy",
				"status=401",
			}, "\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg, hit := detectWorkerHardQuotaScreen(tc.screen, "排查问题"); hit {
				t.Fatalf("auth error separated by context lines misclassified as hard quota: %q", msg)
			}
		})
	}

	// Positive control: an earlier 403 BEFORE a newer normal assistant reply is
	// historical and must NOT veto a fresh genuine 429 hard-quota failure tail.
	recoveredThenQuota := strings.Join([]string{
		"HTTP 403 Forbidden",
		"⏺ 鉴权已恢复，继续执行任务",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	if msg, hit := detectWorkerHardQuotaScreen(recoveredThenQuota, "继续任务"); !hit || !strings.Contains(msg, "额度已用完") {
		t.Fatalf("fresh genuine 429 after newer reply should still detect hard quota, got (%q, %v)", msg, hit)
	}
}

func TestR3P2RetryHistoricalTriggerRefusesKillingDrainingWorkerRunningNewTurn(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	f := newFakeHerdr(t)
	pane := f.add("ws-drain", "label", "larkx-draining-t2", "claude", "/tmp/drain")
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.conn.dial = f.dial
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	srv.herdr = hrd

	conv, t1 := seedDedicatedLarkConv(t, sp, h, "oc_r3_draining", larkOwner)
	sp.mu.Lock()
	t1.Status = "failed"
	t2, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "成员A", "正在执行的新请求", "om_r3_t2", "", "")
	t2.WaitForConvWorker = true
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2.Status = "delivered"
	sp.publishTriggerLocked(t2, th)
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	draining := &Worker{
		Name:             "larkx-draining-t2",
		Kind:             "claude",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		ConvTrigger:      t2.ID,
		Status:           "working",
		PaneID:           pane,
		WorkspaceID:      "ws-drain",
		BotAgentRetiring: true,
		CreatedAt:        now,
	}
	sp.st.Workers[draining.Name] = draining
	h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.Worker = draining.Name }) })
	sp.mu.Unlock()

	assertDrainingIntact := func(label string) {
		t.Helper()
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if draining.Ended || !draining.BotAgentRetiring || draining.ConvTrigger != t2.ID || draining.PaneID != pane {
			t.Fatalf("%s: draining worker for t2 was mutated/killed: %+v", label, draining)
		}
		if t1.ConvChannel != nil {
			t.Fatalf("%s: historical trigger t1 should not have been requeued: %+v", label, t1)
		}
		if _, ok := f.panes[pane]; !ok {
			t.Fatalf("%s: draining worker pane %s was closed! calls=%v", label, pane, f.calls)
		}
	}

	// Subcase A: Passing worker=draining.Name while draining worker is working on t2 -> 409, never kills pane or clears t2 anchor.
	bodyWithWorker, _ := json.Marshal(map[string]string{
		"trigger_id": t1.ID,
		"worker":     draining.Name,
		"channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyWithWorker)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("subcase A status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	assertDrainingIntact("subcase A (working + explicit worker)")

	// Subcase B: Even if status briefly reads "idle" while still anchored to t2 -> still 409!
	sp.mu.Lock()
	draining.Status = "idle"
	sp.mu.Unlock()
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyWithWorker)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("subcase B status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	assertDrainingIntact("subcase B (idle anchor + explicit worker)")

	// Subcase C: Omitting worker param while draining worker is still anchored to t2 -> still 409!
	bodyNoWorker, _ := json.Marshal(map[string]string{
		"trigger_id": t1.ID,
		"channel_id": "backup1",
	})
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyNoWorker)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("subcase C status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	assertDrainingIntact("subcase C (omitted worker)")

	// Subcase D: Once draining worker finishes t2 (no anchor, idle), retrying t1 succeeds with 202.
	sp.mu.Lock()
	draining.ConvTrigger = ""
	draining.Status = "idle"
	sp.mu.Unlock()
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(bodyWithWorker)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("subcase D (drained idle worker) status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}
}
