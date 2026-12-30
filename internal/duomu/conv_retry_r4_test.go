package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestR4P1NonLeadingAuthLineAfterReplyNeverAutoSwitches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		screen string
	}{
		{
			name: "gateway_returned_http_401_with_2_stack_lines",
			screen: strings.Join([]string{
				"⏺ 正在排查问题",
				"gateway returned HTTP 401",
				"at upstream.Client.Do (client.go:88)",
				"at proxy.Forward (proxy.go:41)",
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
			}, "\n"),
		},
		{
			name: "gateway_returned_http_403_with_5_stack_lines",
			screen: strings.Join([]string{
				"⏺ 正在排查日志",
				"gateway returned HTTP 403 Forbidden",
				"stack 1: request-id=req_403_a",
				"stack 2: upstream=edge-gateway",
				"stack 3: tenant=default",
				"stack 4: policy=denied",
				"stack 5: fallback-quota-hint=true",
				"API Error: 429 usage limit reached",
				"Retrying in 15s (attempt 3/10)",
			}, "\n"),
		},
		{
			name: "bracketed_log_gateway_http_403_with_3_lines",
			screen: strings.Join([]string{
				"⏺ 正在执行命令",
				"[gateway] returned HTTP 403",
				"trace: abc-1",
				"trace: abc-2",
				"trace: abc-3",
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
			}, "\n"),
		},
		{
			name: "non_leading_auth_phrase_with_3_lines",
			screen: strings.Join([]string{
				"⏺ 正在读取配置",
				"upstream proxy rejected request: invalid api key",
				"detail 1: credential check failed",
				"detail 2: request-id=req_auth_9",
				"detail 3: secondary throttle header set",
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
			}, "\n"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg, hit := detectWorkerHardQuotaScreen(tc.screen, "排查问题"); hit {
				t.Fatalf("non-leading post-reply auth error misclassified as hard quota: %q", msg)
			}
		})
	}

	// Positive control: historical non-leading HTTP 403 BEFORE a newer normal
	// assistant reply must NOT block detection of a later independent hard quota.
	recoveredThenQuota := strings.Join([]string{
		"gateway returned HTTP 403 Forbidden",
		"stack 1: old failure",
		"⏺ 鉴权问题已恢复，继续处理请求",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	if msg, hit := detectWorkerHardQuotaScreen(recoveredThenQuota, "继续处理请求"); !hit || !strings.Contains(msg, "额度已用完") {
		t.Fatalf("independent 429 after newer reply should still detect hard quota, got (%q, %v)", msg, hit)
	}
}

func TestR4P2RetryPreservesFailedMarkerWhenDrainingTurnStartsDuringStop(t *testing.T) {
	f := newFakeHerdr(t)
	oldPane := f.add("ws-old", "label", "larkx-old-err", "claude", "/tmp/old")
	drainPane := f.add("ws-drain", "label", "larkx-drain-t2", "claude", "/tmp/drain")

	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}

	var sp *Super
	var h *extHost
	var conv InboxConv
	var t1, t2 *Trigger
	var armed, injected atomic.Bool

	hrd.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if armed.Load() && injected.CompareAndSwap(false, true) {
			// Simulate a draining worker for a new turn t2 appearing while oldPane is closing.
			sp.mu.Lock()
			wDrain := &Worker{
				Name:             "larkx-drain-t2",
				OwnerSession:     true,
				Kind:             "claude",
				Thread:           conv.threadOf(""),
				Conv:             conv.ID,
				ConvTrigger:      t2.ID,
				Status:           "working",
				PaneID:           drainPane,
				WorkspaceID:      "ws-drain",
				BotAgentRetiring: true,
				CreatedAt:        time.Now(),
			}
			sp.st.Workers[wDrain.Name] = wDrain
			sp.mu.Unlock()
		}
		return f.dial(ctx)
	}

	var srv *Server
	sp, h, srv = newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	conv, t1 = seedDedicatedLarkConv(t, sp, h, "oc_r4_preserve_retry", larkOwner)
	sp.mu.Lock()
	t1.Status = "failed"
	var th *Thread
	t2, th = sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "成员A", "新回合请求", "om_r4_t2", "", "")
	t2.WaitForConvWorker = true
	t2.LarkRequest = &larkRequest{Actor: larkOwner, Sender: "u_owner"}
	t2.Status = "delivered"
	sp.publishTriggerLocked(t2, th)
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	oldErr := &Worker{
		Name:              "larkx-old-err",
		OwnerSession:      true,
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		PaneID:            oldPane,
		WorkspaceID:       "ws-old",
		RuntimeError:      true,
		LastError:         "API Error: 401 Unauthorized",
		LastFailedTrigger: t1.ID,
		CreatedAt:         now,
	}
	histErr := &Worker{
		Name:              "larkx-hist-err",
		OwnerSession:      true,
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "error",
		Ended:             true,
		RuntimeError:      true,
		LastError:         "API Error: 401 Unauthorized",
		LastFailedTrigger: t1.ID,
		CreatedAt:         now.Add(-time.Minute),
	}
	sp.st.Workers[oldErr.Name] = oldErr
	sp.st.Workers[histErr.Name] = histErr
	h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.OwnerWorker = oldErr.Name }) })
	sp.mu.Unlock()
	armed.Store(true)

	body, _ := json.Marshal(map[string]string{
		"trigger_id": t1.ID,
		"worker":     oldErr.Name,
		"channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409 when draining t2 starts during old pane stop", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	wDrain := sp.st.Workers["larkx-drain-t2"]
	if wDrain == nil || wDrain.Ended || wDrain.ConvTrigger != t2.ID {
		t.Fatalf("draining worker for t2 was mutated: %+v", wDrain)
	}
	if _, ok := f.panes[drainPane]; !ok {
		t.Fatalf("draining worker pane %s was closed!", drainPane)
	}
	if t1.ConvChannel != nil {
		t.Fatalf("t1 should not have been requeued on 409: %+v", t1)
	}
	if !oldErr.RuntimeError || oldErr.LastFailedTrigger != t1.ID || oldErr.LastError == "" {
		t.Fatalf("old worker failed/retry marker was prematurely wiped on 409: %+v", oldErr)
	}
	if !histErr.RuntimeError || histErr.LastFailedTrigger != t1.ID || histErr.LastError == "" {
		t.Fatalf("historical worker failed/retry marker was prematurely wiped on 409: %+v", histErr)
	}
}
