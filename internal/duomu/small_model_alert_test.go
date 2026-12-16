package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func setupSmallModelAlertHub(t *testing.T, base time.Time) (*Super, *extHost, *time.Time) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	cur := base
	sp.nowFn = func() time.Time { return cur }
	sp.mu.Lock()
	sp.st.Settings.NotifyLevel = "quiet"
	sp.mu.Unlock()
	return sp, h, &cur
}

func addAlertTestSemanticRule(t *testing.T, sp *Super, name, providerID, model string) ExtWatchRule {
	t.Helper()
	rule := ExtWatchRule{
		ID:      "rule-" + strings.ReplaceAll(name, " ", "-"),
		Kind:    "rule",
		Name:    name,
		Enabled: true,
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scope: watchScopeGroup},
		Semantic: map[string]any{
			"provider_id":   providerID,
			"model":         model,
			"filter_prompt": "判断是否为需要处理的告警消息",
		},
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, &rule)
	sp.mu.Unlock()
	return rule
}

func waitPushNotes(t *testing.T, ps *pushService, want int) []pushNote {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ps.mu.Lock()
		n := len(ps.got)
		ps.mu.Unlock()
		if n >= want {
			return ps.take()
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := ps.take()
	t.Fatalf("timed out waiting for %d push note(s), got %d: %+v", want, len(got), got)
	return nil
}

func TestSmallModelAlertConsecutiveFailuresAndQuietPush(t *testing.T) {
	const secretKey = "sk-test-alert-secret-9876543210"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream 502 with leaked key ` + secretKey + ` and Bearer tok_abcdefghij1234"}`))
	}))
	defer ts.Close()

	base := time.Date(2026, 12, 16, 16, 40, 0, 0, time.UTC)
	sp, h, cur := setupSmallModelAlertHub(t, base)
	ps := withPush(t, sp)

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "gateway-a",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      ts.URL,
		Models:       []string{"fast-mini"},
		DefaultModel: "fast-mini",
		APIKey:       secretKey,
	})
	if err != nil {
		t.Fatalf("upsertProvider: %v", err)
	}
	rule := addAlertTestSemanticRule(t, sp, "值班提醒", p.ID, "fast-mini")

	ev := IngressEvent{Channel: larkxID, ChatKind: "group", Chat: "c1", ChatName: "值班群", Sender: "u1", Text: "线上异常"}

	// First 2 failures must not alert.
	for i := range 2 {
		*cur = base.Add(time.Duration(i) * time.Minute)
		if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
			t.Fatalf("call %d unexpectedly succeeded", i+1)
		}
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("unexpected alert after 2 failures: %+v", views)
	}

	// 3rd consecutive failure triggers alert + activity log + quiet-mode push.
	*cur = base.Add(2 * time.Minute)
	if _, err := h.smallModel.classify(context.Background(), rule, ev); err == nil {
		t.Fatal("call 3 unexpectedly succeeded")
	}

	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 {
		t.Fatalf("resourceAlertViews = %+v, want 1", views)
	}
	v := views[0]
	if v.Kind != smallModelAlertKind || v.Severity != "danger" {
		t.Fatalf("alert view = %+v", v)
	}
	for _, want := range []string{"gateway-a", "fast-mini"} {
		if !strings.Contains(v.Summary, want) {
			t.Errorf("summary %q missing %q", v.Summary, want)
		}
	}
	for _, want := range []string{"连续失败 3 次", "16:40–16:42", "值班提醒", "HTTP 502", "自动化 → 接入 → 小模型"} {
		if !strings.Contains(v.Reason, want) {
			t.Errorf("reason %q missing %q", v.Reason, want)
		}
	}
	if strings.Contains(v.Reason, secretKey) || strings.Contains(v.Reason, "tok_abcdefghij1234") {
		t.Fatalf("secret leaked into alert view reason: %q", v.Reason)
	}

	// Flush notifications: must push even when NotifyLevel == "quiet".
	sp.sendNotificationsForce(true)
	notes := waitPushNotes(t, ps, 1)
	n := notes[0]
	if n.Hash != "#/auto/events/logs?cat=alert" {
		t.Errorf("push hash = %q, want #/auto/events/logs?cat=alert", n.Hash)
	}
	if n.Tag != smallModelAlertTag(smallModelAlertKey{providerID: p.ID, model: "fast-mini"}) {
		t.Errorf("push tag = %q", n.Tag)
	}
	for _, want := range []string{"gateway-a", "fast-mini", "值班提醒", "连续失败 3 次", "16:40–16:42", "HTTP 502", "建议："} {
		if !strings.Contains(n.Body, want) {
			t.Errorf("push body %q missing %q", n.Body, want)
		}
	}
	if strings.Contains(n.Body, secretKey) || strings.Contains(n.Body, "tok_abcdefghij1234") {
		t.Fatalf("secret leaked into push body: %q", n.Body)
	}

	// Verify persistent activity log entry.
	var failLogs []ActivityLog
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == smallModelAlertLogFail {
			failLogs = append(failLogs, row)
		}
	}
	if len(failLogs) != 1 {
		t.Fatalf("activity_logs fail count = %d, want 1", len(failLogs))
	}
	if strings.Contains(failLogs[0].Detail["raw"], secretKey) || strings.Contains(failLogs[0].Detail["raw"], "tok_abcdefghij1234") {
		t.Fatalf("secret leaked into activity log raw detail: %q", failLogs[0].Detail["raw"])
	}
}

func TestSmallModelAlertWindowFailureRate(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	sp, _, cur := setupSmallModelAlertHub(t, base)
	ps := withPush(t, sp)

	failErr := &smallModelCallError{message: "上游返回 HTTP 403: Forbidden", httpStatus: http.StatusForbidden}
	record := func(offset time.Duration, err error) {
		*cur = base.Add(offset)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_win", providerName: "gateway-win", model: "mini-v1",
			caller: "飞书规则「客户咨询」", err: err,
		})
	}

	// 40% failure rate across 5 calls (2/5) must NOT trigger.
	record(0*time.Minute, failErr)
	record(1*time.Minute, nil)
	record(2*time.Minute, nil)
	record(3*time.Minute, failErr)
	record(4*time.Minute, nil)
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("40%% failure rate unexpectedly alerted: %+v", views)
	}

	// Let the earlier calls age out (>10m), then run alternating F, S, F, S, F = 3/5 (60%) without 3 consecutive failures.
	record(20*time.Minute, failErr)
	record(21*time.Minute, nil)
	record(22*time.Minute, failErr)
	record(23*time.Minute, nil)
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("4 calls (2/4) unexpectedly alerted: %+v", views)
	}
	record(24*time.Minute, failErr)

	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 {
		t.Fatalf("5 calls at 60%% failure rate should trigger 1 alert, got %+v", views)
	}
	if !strings.Contains(views[0].Reason, "近 10 分钟失败 3/5 次（60%，10:20–10:24）") {
		t.Errorf("unexpected window alert reason: %q", views[0].Reason)
	}
	sp.sendNotificationsForce(true)
	notes := waitPushNotes(t, ps, 1)
	if !strings.Contains(notes[0].Body, "近 10 分钟失败 3/5 次（60%，10:20–10:24）") {
		t.Errorf("push body missing window rate details: %q", notes[0].Body)
	}
}

func TestSmallModelAlertCooldownNoRepeat(t *testing.T) {
	base := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	sp, _, cur := setupSmallModelAlertHub(t, base)
	ps := withPush(t, sp)

	failErr := &smallModelCallError{message: "context deadline exceeded", failure: smallModelCallTimeout}
	record := func(offset time.Duration, err error) {
		*cur = base.Add(offset)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_cd", providerName: "gateway-cd", model: "mini-fast",
			caller: "飞书规则「告警分流」", err: err,
		})
	}

	// Trigger initial alert at +2m.
	record(0, failErr)
	record(1*time.Minute, failErr)
	record(2*time.Minute, failErr)
	sp.sendNotificationsForce(true)
	_ = waitPushNotes(t, ps, 1)

	// Failures within 1 hour cooldown must NOT enqueue another alert.
	for _, m := range []int{5, 15, 30, 59, 61} {
		record(time.Duration(m)*time.Minute, failErr)
	}
	sp.mu.Lock()
	bufLen := len(sp.notifyBuf)
	sp.mu.Unlock()
	if bufLen != 0 {
		t.Fatalf("cooldown failed to suppress repeat alerts, notifyBuf=%d", bufLen)
	}

	// After 1 hour (+62m = 60m after +2m alert), next failure triggers again.
	record(62*time.Minute, failErr)
	sp.sendNotificationsForce(true)
	notes := waitPushNotes(t, ps, 1)
	if !strings.Contains(notes[0].Body, "连续失败 9 次") {
		t.Errorf("post-cooldown alert should report updated streak, got %q", notes[0].Body)
	}
}

func TestSmallModelAlertRecoveryNotification(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sp, _, cur := setupSmallModelAlertHub(t, base)
	ps := withPush(t, sp)

	failErr := &smallModelCallError{message: "上游返回 HTTP 503: Service Unavailable", httpStatus: http.StatusServiceUnavailable}
	record := func(offset time.Duration, err error) {
		*cur = base.Add(offset)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_rec", providerName: "gateway-rec", model: "mini-rec",
			caller: "飞书规则「值班分流」", err: err,
		})
	}

	// Trigger alert.
	record(0, failErr)
	record(1*time.Minute, failErr)
	record(2*time.Minute, failErr)
	sp.sendNotificationsForce(true)
	_ = waitPushNotes(t, ps, 1)

	// 2 successes followed by a failure must NOT recover.
	record(3*time.Minute, nil)
	record(4*time.Minute, nil)
	if views := sp.resourceAlertViews(*cur); len(views) != 1 {
		t.Fatalf("should still be alerting after 2 successes: %+v", views)
	}
	record(5*time.Minute, failErr)

	// 2 successes after failure still not enough.
	record(6*time.Minute, nil)
	record(7*time.Minute, nil)
	if views := sp.resourceAlertViews(*cur); len(views) != 1 {
		t.Fatalf("should still be alerting after reset + 2 successes: %+v", views)
	}

	// 3rd consecutive success sends "已恢复" and clears the alert bar.
	record(8*time.Minute, nil)
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("alert view should clear after 3 consecutive successes: %+v", views)
	}
	sp.sendNotificationsForce(true)
	notes := waitPushNotes(t, ps, 1)
	if !strings.Contains(notes[0].Body, "小模型已恢复：gateway-rec / mini-rec") || !strings.Contains(notes[0].Body, "已连续成功 3 次") {
		t.Errorf("unexpected recovery push body: %q", notes[0].Body)
	}

	var okLogs []ActivityLog
	for _, row := range activityRows(t, sp.db) {
		if row.Kind == smallModelAlertLogOK {
			okLogs = append(okLogs, row)
		}
	}
	if len(okLogs) != 1 {
		t.Fatalf("activity_logs recovery count = %d, want 1", len(okLogs))
	}

	// 4th success must NOT emit another recovery notification.
	record(9*time.Minute, nil)
	sp.mu.Lock()
	bufLen := len(sp.notifyBuf)
	sp.mu.Unlock()
	if bufLen != 0 {
		t.Fatalf("4th success emitted duplicate recovery notice: buf=%d", bufLen)
	}

	// Flapping again inside the 1h cooldown stays suppressed and does not emit spurious recovery later.
	record(10*time.Minute, failErr)
	record(11*time.Minute, failErr)
	record(12*time.Minute, failErr)
	record(13*time.Minute, nil)
	record(14*time.Minute, nil)
	record(15*time.Minute, nil)
	sp.mu.Lock()
	bufLen = len(sp.notifyBuf)
	sp.mu.Unlock()
	if bufLen != 0 {
		t.Fatalf("flapping inside cooldown emitted notice: buf=%d", bufLen)
	}
}

func TestSmallModelAlertCapabilityErrorsExcluded(t *testing.T) {
	base := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)
	sp, h, cur := setupSmallModelAlertHub(t, base)

	capErrors := []error{
		&smallModelCallError{message: "上游返回 HTTP 400: model does not support image inputs", httpStatus: http.StatusBadRequest},
		&smallModelCallError{message: "上游返回 HTTP 422: 该模型不支持图片输入", httpStatus: http.StatusUnprocessableEntity},
		&smallModelCallError{message: "上游返回 HTTP 400: response_format json_schema is not supported", httpStatus: http.StatusBadRequest},
		&smallModelCallError{message: "上游返回 HTTP 415: unsupported media type image/png", httpStatus: http.StatusUnsupportedMediaType},
		context.Canceled,
	}
	for i, err := range capErrors {
		*cur = base.Add(time.Duration(i) * time.Minute)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_cap", providerName: "gateway-cap", model: "text-only-mini",
			caller: "飞书规则「图片消息」", err: err,
		})
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("capability/cancel errors should not trigger alert: %+v", views)
	}

	// Non-capability errors (HTTP 403, timeout, unparseable reply, model_not_found) MUST still count.
	realErrors := []error{
		&smallModelCallError{message: "上游返回 HTTP 403: forbidden even with image mention", httpStatus: http.StatusForbidden},
		&smallModelCallError{message: "context deadline exceeded", failure: smallModelCallTimeout},
		errors.New("无法解析小模型判定结果: not-json"),
	}
	for i, err := range realErrors {
		*cur = base.Add(time.Duration(10+i) * time.Minute)
		sp.observeSmallModelOutcome(smallModelOutcome{
			providerID: "prov_real", providerName: "gateway-real", model: "mini-real",
			caller: "飞书规则「工单分流」", err: err,
		})
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 1 {
		t.Fatalf("real HTTP/timeout/parse failures should trigger alert, got %+v", views)
	}

	// End-to-end classify with multimodal fallback: initial 400 image rejection followed by
	// text-only success must never count as a failure.
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"This model does not support image_url inputs"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"match":false,"reason":"ok"}`}},
			},
		})
	}))
	defer ts.Close()

	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "vision-fallback-gw", Protocol: smallModelProtoOpenAIChat,
		BaseURL: ts.URL, Models: []string{"text-mini"}, DefaultModel: "text-mini",
	})
	if err != nil {
		t.Fatalf("upsertProvider: %v", err)
	}
	imgPath := filepath.Join(t.TempDir(), "tiny.png")
	// Minimal valid 1x1 PNG.
	tinyPNG := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xde,
		0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41, 0x54,
		0x08, 0xd7, 0x63, 0xf8, 0xff, 0xff, 0x3f, 0x00,
		0x05, 0xfe, 0x02, 0xfe, 0xdc, 0xcc, 0x59, 0xe7,
		0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44,
		0xae, 0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(imgPath, tinyPNG, 0o600); err != nil {
		t.Fatalf("write tiny png: %v", err)
	}
	rule := addAlertTestSemanticRule(t, sp, "看图规则", p.ID, "text-mini")
	ev := IngressEvent{Channel: larkxID, ChatKind: "group", Chat: "c2", Text: "看下截图", Images: []string{imgPath}}
	for range 3 {
		if _, err := h.smallModel.classify(context.Background(), rule, ev); err != nil {
			t.Fatalf("classify with fallback failed: %v", err)
		}
	}
	for _, v := range sp.resourceAlertViews(*cur) {
		if strings.Contains(v.ID, p.ID) {
			t.Fatalf("multimodal fallback created unexpected alert: %+v", v)
		}
	}
}

func TestSmallModelAlertMuteDeleteAndKBUnparseable(t *testing.T) {
	base := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	sp, h, cur := setupSmallModelAlertHub(t, base)

	// Unparseable JSON from KB executor (with colon in model name).
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "plain text, not json"}},
			},
		})
	}))
	defer ts.Close()

	const modelWithColon = "qwen2.5:7b"
	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "local-gw", Protocol: smallModelProtoOpenAIChat,
		BaseURL: ts.URL, Models: []string{modelWithColon}, DefaultModel: modelWithColon,
	})
	if err != nil {
		t.Fatalf("upsertProvider: %v", err)
	}
	exec := &kbSmallModelExecutor{
		host: h.smallModel,
		settingsFn: func() kbSettings {
			return kbSettings{Enabled: true, ProviderID: p.ID, Model: modelWithColon}
		},
	}
	for i := range 3 {
		*cur = base.Add(time.Duration(i) * time.Minute)
		if _, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "sys", User: "usr"}); err == nil {
			t.Fatalf("KB call %d unexpectedly succeeded", i+1)
		}
	}

	views := sp.resourceAlertViews(*cur)
	if len(views) != 1 {
		t.Fatalf("expected 1 alert for KB unparseable replies, got %+v", views)
	}
	if !strings.Contains(views[0].Reason, "知识库整理") || !strings.Contains(views[0].Reason, "自动化 → 知识库 → 设置") {
		t.Errorf("KB alert reason missing KB context/advice: %q", views[0].Reason)
	}

	// Alert tag with colon in model name parses and tracks liveness.
	tag := smallModelAlertTag(smallModelAlertKey{providerID: p.ID, model: modelWithColon})
	if !sp.alertTagStillLive(tag, *cur) {
		t.Fatalf("expected alert tag %q to be live", tag)
	}

	// Mute via existing /api/super/resource-alert/mute endpoint.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/super/resource-alert/mute",
		strings.NewReader(`{"machine_id":"hub","kind":"small_model_fail"}`))
	(&Server{sup: sp}).superMuteResourceAlert(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mute status = %d body %s", rec.Code, rec.Body.String())
	}
	if sp.alertTagStillLive(tag, *cur) {
		t.Fatal("muted small-model alert tag should not be live")
	}

	// Deleting the provider clears its active alert immediately.
	deleted, err := h.smallModel.deleteProvider(p.ID)
	if err != nil || !deleted {
		t.Fatalf("deleteProvider = (%v, %v)", deleted, err)
	}
	if views := sp.resourceAlertViews(*cur); len(views) != 0 {
		t.Fatalf("deleting provider should clear active alert, got %+v", views)
	}
}
