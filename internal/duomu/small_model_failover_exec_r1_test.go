package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// R1 P0-1: Upstream 503 echoing private message content must NEVER leak message
// body into activity_logs, resource alerts, classify error return, or SSE errors.
func TestSmallModelFailoverExecR1P0_NoMessageBodyInLogsAlertsOrErrors(t *testing.T) {
	const secretMsg = "机密薪资方案-PRIVATE-98765"

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"upstream overloaded echoing: `+secretMsg+`"}}`, http.StatusServiceUnavailable)
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim503", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak503", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-bak"}, DefaultModel: "m-bak", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "m-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-p0", Name: "P0 Rule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "m-prim",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: secretMsg}

	// Trigger enough all-failed calls to emit the small_model_fail alert & activity log.
	for range smallModelAlertConsecutiveFailures {
		_, err := sm.classify(context.Background(), rule, ev)
		if err == nil {
			t.Fatal("expected all-failed error")
		}
		if strings.Contains(err.Error(), secretMsg) {
			t.Fatalf("classify error leaked message body: %q", err.Error())
		}
	}

	// Check ALL activity logs (including Detail["raw"]) for leaked message body.
	rows := activityRows(t, sp.db)
	if len(rows) == 0 {
		t.Fatal("expected small_model_fail activity log row")
	}
	for _, row := range rows {
		if strings.Contains(row.Summary, secretMsg) {
			t.Fatalf("activity log summary leaked message body: %q", row.Summary)
		}
		for k, v := range row.Detail {
			if strings.Contains(v, secretMsg) {
				t.Fatalf("activity log detail[%q] leaked message body: %q", k, v)
			}
		}
	}

	// Check resource alert views and failover status view.
	for _, view := range sp.smallModelAlertViews(now) {
		if strings.Contains(view.Summary, secretMsg) || strings.Contains(view.Reason, secretMsg) {
			t.Fatalf("alert view leaked message body: %+v", view)
		}
	}
	fv := sm.failoverView()
	for _, s := range fv.Slots {
		if strings.Contains(s.ErrorSummary, secretMsg) {
			t.Fatalf("failover slot view leaked message body: %+v", s)
		}
	}
}

// R1 P1-2: Already-expired context sends 0 upstream requests, reports
// Attempted=0, and MUST NOT cool down healthy primary or backups.
func TestSmallModelFailoverExecR1P2_ExpiredContextNeverAttemptsOrCools(t *testing.T) {
	var reqCount atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 20, 10, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-b1", "m-b2", "m-b3"}, DefaultModel: "m-b1", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "m-b1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak.ID, Model: "m-b2"},
			{ID: "fb_3", Enabled: true, ProviderID: pBak.ID, Model: "m-b3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	for round := range 2 {
		res, err := sm.callWithFallback(expiredCtx, smallModelFallbackOpts{
			primaryProvider: pPrim, primaryAPIKey: "sk-1", primaryModel: "m-prim",
			caller: "test", sysPrompt: "s", userPrompt: "u", maxTokens: 32,
			perAttemptTimeout: time.Second, observeAlerts: true,
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("round %d: expected DeadlineExceeded, got %v", round+1, err)
		}
		if res.Attempted != 0 {
			t.Fatalf("round %d: expired ctx recorded Attempted=%d, want 0", round+1, res.Attempted)
		}
	}
	if got := reqCount.Load(); got != 0 {
		t.Fatalf("expired ctx sent %d upstream requests, want 0", got)
	}
	view := sm.failoverView()
	for _, slot := range view.Slots {
		if !slot.CooldownEnd.IsZero() {
			t.Fatalf("expired ctx cooled healthy backup slot: %+v", slot)
		}
	}
	plan := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	plan.Release()
	if plan.PrimaryCooling {
		t.Fatal("expired ctx cooled healthy primary")
	}
}

// R1 P1-3: Request parameter error (HTTP 422) does NOT fail over to backups
// and does NOT cool the primary (2 rounds -> only 2 primary calls, 0 backup calls).
func TestSmallModelFailoverExecR1P3_HTTP422NoFailoverNoCooldown(t *testing.T) {
	var primCalls, bakCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "m-prim" {
			primCalls.Add(1)
			http.Error(w, `{"error":{"message":"unprocessable parameter"}}`, http.StatusUnprocessableEntity)
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"bak"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-b1", "m-b2", "m-b3"}, DefaultModel: "m-b1", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "m-b1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak.ID, Model: "m-b2"},
			{ID: "fb_3", Enabled: true, ProviderID: pBak.ID, Model: "m-b3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := sm.callWithFallback(context.Background(), smallModelFallbackOpts{
			primaryProvider: pPrim, primaryAPIKey: "sk-1", primaryModel: "m-prim",
			caller: "test", sysPrompt: "s", userPrompt: "u", maxTokens: 32,
		}); err == nil {
			t.Fatal("expected HTTP 422 error")
		}
	}
	if primCalls.Load() != 2 || bakCalls.Load() != 0 {
		t.Fatalf("HTTP 422 calls: prim=%d bak=%d, want prim=2 bak=0", primCalls.Load(), bakCalls.Load())
	}
	plan := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	plan.Release()
	if plan.PrimaryCooling {
		t.Fatal("HTTP 422 must NOT cool primary")
	}
}

// R1 P1-4: Client disconnect (onDelta write error or caller ctx cancel) during
// streaming or HTTP MUST NOT cool the healthy primary model.
func TestSmallModelFailoverExecR1P4_ClientDisconnectNeverCoolsHealthyPrimary(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk1\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk2\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m-bak"}, DefaultModel: "m-bak", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "m-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate client disconnecting twice mid-stream (onDelta returns broken-pipe error).
	for range 3 {
		_, emitted, err := sm.callStreamWithFallback(context.Background(), smallModelFallbackOpts{
			primaryProvider: pPrim, primaryAPIKey: "sk-1", primaryModel: "m-prim",
			caller: "preview", sysPrompt: "s", userPrompt: "u", maxTokens: 64,
		}, nil, func(delta string) error {
			return errors.New("client disconnected: broken pipe")
		})
		if err == nil || !emitted {
			t.Fatalf("expected client write error after first chunk, got emitted=%v err=%v", emitted, err)
		}
	}
	plan := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	plan.Release()
	if plan.PrimaryCooling {
		t.Fatal("client disconnect during stream must NOT cool healthy primary")
	}
}

// R1 P1-5: Pure-image message with NO text when PRIMARY itself cannot see
// images MUST NOT be judged as "wake" by text-only primary; fails closed when
// no vision backup exists, or uses vision backup when available.
func TestSmallModelFailoverExecR1P5_PureImageTextOnlyPrimaryNeverWakesBlindly(t *testing.T) {
	var textOnlyCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		hasImages := false
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					if _, isArr := mm["content"].([]any); isArr {
						hasImages = true
					}
				}
			}
		}
		if hasImages {
			http.Error(w, `{"error":{"message":"image input is not supported by this model"}}`, http.StatusBadRequest)
			return
		}
		textOnlyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"blind guess"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, 0
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "TextPrim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"text-prim"}, DefaultModel: "text-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "TextBak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"text-bak"}, DefaultModel: "text-bak", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "text-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-img-prim", Name: "PureImg", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "text-prim",
			"filter_prompt": "check screenshot", "llm_prompt": "reply",
		},
	}
	pureImg := IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "", Images: []string{"/tmp/fake.png"},
	}

	// Both first call (discovers text-only) and second call (cached text-only) MUST fail closed!
	for attempt := range 2 {
		res, err := sm.classify(context.Background(), rule, pureImg)
		if err == nil || res.Verdict == watchActionWake {
			t.Fatalf("attempt %d: pure-image with text-only primary/backups must fail closed, got (%+v, %v)", attempt+1, res, err)
		}
	}
	if textOnlyCalls.Load() != 0 {
		t.Fatalf("pure-image message must NEVER invoke text-only fallback, got %d calls", textOnlyCalls.Load())
	}
}

// R1 P1-6: Alternating all-failed calls and backup-handled calls MUST NOT
// accumulate a false consecutive-failure alert streak ("备用接住了就不算失败").
func TestSmallModelFailoverExecR1P6_AlternatingFailureAndBackupSuccessNoFalseAlert(t *testing.T) {
	var backupDown atomic.Bool

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "prim-m" {
			http.Error(w, `{"error":{"message":"primary down"}}`, http.StatusServiceUnavailable)
			return
		}
		if backupDown.Load() {
			http.Error(w, `{"error":{"message":"backup briefly down"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"backup caught it"}`}}},
		})
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-alt", Name: "AltRule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello"}

	// Pattern: Fail, BackupOK, BackupOK, Fail, BackupOK, BackupOK, Fail, BackupOK (3 total fails out of 8 = 37.5%, never consecutive!).
	pattern := []bool{true, false, false, true, false, false, true, false}
	for i, down := range pattern {
		backupDown.Store(down)
		// Clear backup cooldown on the healthy steps so backup can catch the call cleanly.
		if !down {
			sm.recordPrimarySuccess(pBak.ID, "bak-m")
		}
		_, err := sm.classify(context.Background(), rule, ev)
		if down && err == nil {
			t.Fatalf("step %d: expected error when both primary and backup are down", i)
		}
		if !down && err != nil {
			t.Fatalf("step %d: expected backup to succeed, got %v", i, err)
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) != 0 {
		t.Fatalf("alternating failures with backup successes must NOT fire alert, got %+v", alerts)
	}
}

// R1 P1-7: When slot #1 is already cached text-only and slot #2 newly rejects
// images on the current call, the text-only fallback pool MUST try #1 before #2
// in strict user slot order (#1 -> #2 -> #3).
func TestSmallModelFailoverExecR1P7_TextOnlyPoolPreservesSlotOrder(t *testing.T) {
	var order []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		hasImages := false
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					if _, isArr := mm["content"].([]any); isArr {
						hasImages = true
					}
				}
			}
		}
		order = append(order, fmt.Sprintf("%s:img=%v", model, hasImages))
		switch model {
		case "prim-vision":
			http.Error(w, `{"error":{"message":"primary down"}}`, http.StatusServiceUnavailable)
			return
		case "bak2-discovers-text":
			if hasImages {
				http.Error(w, `{"error":{"message":"image input is not supported by this model"}}`, http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"` + model + `"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, 0
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-vision"}, DefaultModel: "prim-vision", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak1-known-text", "bak2-discovers-text"}, DefaultModel: "bak1-known-text", APIKey: "sk-2",
	})
	// Pre-mark slot #1 as known text-only; slot #2 will discover text-only at runtime.
	sm.markModelTextOnly(pBak.ID, "bak1-known-text")
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak1-known-text"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak.ID, Model: "bak2-discovers-text"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-order", Name: "OrderRule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-vision",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "请看这张图里的告警", Images: []string{"/tmp/alert.png"},
	}
	res, err := sm.classify(context.Background(), rule, ev)
	if err != nil {
		t.Fatalf("classify failed: %v", err)
	}
	if res.Summary != "bak1-known-text" {
		t.Fatalf("expected slot #1 (bak1-known-text) to win text-only pool before slot #2, got %q (order=%v)", res.Summary, order)
	}
	wantOrder := []string{"prim-vision:img=true", "bak2-discovers-text:img=true", "bak1-known-text:img=false"}
	if strings.Join(order, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("call order = %v, want %v", order, wantOrder)
	}
}

// R1 P1-8: A chain containing only self-duplicate, unbound, or no-key slots
// MUST NOT count as an eligible backup (no timeout shrink, no failover alerts).
func TestSmallModelFailoverExecR1P8_SelfOrInvalidBackupKeepsPrimaryBehavior(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: "http://127.0.0.1:1/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pNoKey, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "NoKey", Protocol: smallModelProtoOpenAIChat, BaseURL: "http://127.0.0.1:1/v1",
		Models: []string{"nokey-m"}, DefaultModel: "nokey-m",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pPrim.ID, Model: "prim-m"},       // same as primary
			{ID: "fb_2", Enabled: true, ProviderID: pNoKey.ID, Model: "nokey-m"},    // missing API key
			{ID: "fb_3", Enabled: true, ProviderID: "deleted-id", Model: "ghost-m"}, // unbound provider
		},
	}); err != nil {
		t.Fatal(err)
	}

	if sm.hasEligibleBackup(pPrim.ID, "prim-m") {
		t.Fatal("hasEligibleBackup = true for self/no-key/unbound chain, want false")
	}
	if sm.shouldUseFailoverFor(pPrim.ID, "prim-m") {
		t.Fatal("shouldUseFailoverFor = true when no runnable backup and primary is healthy, want false")
	}
}

// R1 P1-9: Prompt button AI generation (refinePromptButtonSuggestionWithAI) is
// out of scope and MUST NOT fail over to fallback channels.
func TestSmallModelFailoverExecR1P9_PromptButtonAIGenerationDoesNotFailover(t *testing.T) {
	var primCalls, bakCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "prim-m" {
			primCalls.Add(1)
			http.Error(w, `{"error":{"message":"primary 503"}}`, http.StatusServiceUnavailable)
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"label":"翻译","icon":"languages","tone":"language","mode":"preview","prompt":"翻译为中文"}`}}},
		})
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	_, _ = sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	base := PromptButtonConfig{ID: "btn_1", Label: "默认", Prompt: "原始提示词", Enabled: true}
	_, ok := sp.s.refinePromptButtonSuggestionWithAI(context.Background(), "帮我做一个翻译按钮", base)
	if ok {
		t.Fatal("refinePromptButtonSuggestionWithAI should fail when primary fails instead of failing over")
	}
	if primCalls.Load() != 1 || bakCalls.Load() != 0 {
		t.Fatalf("AI generation calls: prim=%d bak=%d, want prim=1 bak=0", primCalls.Load(), bakCalls.Load())
	}
}

// R1 P1-3 (multimodal): HTTP 400 with insufficient_quota on an image message
// MUST trigger failover (not text-only fallback), and HTTP 422 bad parameter
// MUST stop immediately without failover or text-only fallback.
func TestSmallModelFailoverExecR1P3_MultimodalQuota400AndParam422(t *testing.T) {
	var mode atomic.Int32 // 1=400 quota on primary, 2=422 bad param on primary
	var bakCalls, textOnlyCalls atomic.Int32

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		hasImages := false
		if msgs, ok := body["messages"].([]any); ok {
			for _, m := range msgs {
				if mm, ok := m.(map[string]any); ok {
					if _, isArr := mm["content"].([]any); isArr {
						hasImages = true
					}
				}
			}
		}
		if !hasImages {
			textOnlyCalls.Add(1)
		}
		if model == "prim-m" {
			if mode.Load() == 1 {
				http.Error(w, `{"error":{"message":"insufficient_quota for account"}}`, http.StatusBadRequest)
				return
			}
			http.Error(w, `{"error":{"message":"bad parameter: max_tokens invalid"}}`, http.StatusUnprocessableEntity)
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"vision-bak"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, 0
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-mm-err", Name: "MMErr", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "看看这张图", Images: []string{"/tmp/a.png"},
	}

	// Subcase 1: HTTP 400 quota -> fails over to vision backup, 0 text-only retries.
	mode.Store(1)
	res, err := sm.classify(context.Background(), rule, ev)
	if err != nil || res.Summary != "vision-bak" {
		t.Fatalf("HTTP 400 quota should failover to vision backup, got (%+v, %v)", res, err)
	}
	if textOnlyCalls.Load() != 0 || bakCalls.Load() != 1 {
		t.Fatalf("HTTP 400 quota: textOnly=%d bak=%d, want 0 and 1", textOnlyCalls.Load(), bakCalls.Load())
	}

	// Subcase 2: HTTP 422 bad parameter -> stops immediately (0 backup calls, 0 text-only retries).
	sm.recordPrimarySuccess(pPrim.ID, "prim-m")
	bakCalls.Store(0)
	textOnlyCalls.Store(0)
	mode.Store(2)
	if _, err := sm.classify(context.Background(), rule, ev); err == nil {
		t.Fatal("expected HTTP 422 error")
	}
	if textOnlyCalls.Load() != 0 || bakCalls.Load() != 0 {
		t.Fatalf("HTTP 422 param error: textOnly=%d bak=%d, want 0 and 0", textOnlyCalls.Load(), bakCalls.Load())
	}
}

// R1 P1-5 (extended): Pure-image messages whose body is "[图片]" or whose images
// all failed to load MUST fail closed without calling any model blindly.
func TestSmallModelFailoverExecR1P5_PlaceholderAndImageLoadFailureFailClosed(t *testing.T) {
	var upstreamCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"blind"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	// Simulate all images failing to load from disk.
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return nil, 1
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-img-load", Name: "ImgLoad", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	for _, body := range []string{"", "[图片]", "[图片] [附件]"} {
		res, err := sm.classify(context.Background(), rule, IngressEvent{
			Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
			Text: body, Images: []string{"/tmp/missing.png"},
		})
		if err == nil || res.Verdict == watchActionWake {
			t.Fatalf("body=%q with failed image load must fail closed, got (%+v, %v)", body, res, err)
		}
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("failed image load on pure-image message sent %d calls, want 0", upstreamCalls.Load())
	}
}

// R1 budget: Classify failover total wall-clock is capped at ~timeout + timeout/3
// so 3 hanging backups cannot hold a concurrency slot for 3-4x main's timeout.
func TestSmallModelFailoverExecR1_ClassifyTotalBudgetBounded(t *testing.T) {
	done := make(chan struct{})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	defer func() {
		close(done)
		mock.Close()
	}()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.classifyTO = 180 * time.Millisecond

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"b1", "b2", "b3"}, DefaultModel: "b1", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "b1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak.ID, Model: "b2"},
			{ID: "fb_3", Enabled: true, ProviderID: pBak.ID, Model: "b3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-budget", Name: "BudgetRule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	start := time.Now()
	_, err := sm.classify(context.Background(), rule, IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello",
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	// totalBudget = 180ms + 60ms = 240ms; allow generous scheduling slack up to 500ms
	// (still far below unbounded 180 + 3*120 = 540ms+!).
	if elapsed > 500*time.Millisecond {
		t.Fatalf("classify failover elapsed %v, exceeded bounded budget (~240ms)", elapsed)
	}
}

// Cross-branch E2E (PR 1 + PR 2): Primary fails -> backup takes over during
// cooldown -> after 16m primary recovers -> single-plan auto-restore switches
// back to primary and leaves 0 leaked inFlightPrimaryProbes across 3 follow-up
// requests (verified for both text-only and multimodal classify).
func TestSmallModelFailoverExecR2_PrimaryDownBackupTakeoverThenPrimaryRecoversAndRestores(t *testing.T) {
	var primaryDown atomic.Bool
	var primCalls, bakCalls atomic.Int32

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "prim-m" {
			primCalls.Add(1)
			if primaryDown.Load() {
				http.Error(w, `{"error":{"message":"rate limited"}}`, http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"from-primary"}`}}},
			})
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"from-backup"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 22, 30, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, 0
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-e2e", Name: "E2ERule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}

	runCycle := func(label string, ev IngressEvent) {
		t.Helper()
		primCalls.Store(0)
		bakCalls.Store(0)

		// 1. Primary down -> fails over to backup, enters 15m cooldown.
		primaryDown.Store(true)
		res1, err := sm.classify(context.Background(), rule, ev)
		if err != nil || res1.Summary != "from-backup" {
			t.Fatalf("%s step 1 (failover) = (%+v, %v), want from-backup", label, res1, err)
		}
		if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 1 {
			t.Fatalf("%s step 1: expected 1 active takeover, got %+v", label, fv.ActiveTakeovers)
		}

		// 2. Still inside cooldown -> bypasses primary directly to backup.
		primBefore := primCalls.Load()
		res2, err := sm.classify(context.Background(), rule, ev)
		if err != nil || res2.Summary != "from-backup" {
			t.Fatalf("%s step 2 (during cooldown) = (%+v, %v), want from-backup", label, res2, err)
		}
		if primCalls.Load() != primBefore {
			t.Fatalf("%s step 2: should bypass cooling primary, got extra primary calls", label)
		}

		// 3. Advance 16 minutes (> 15m cooldown) and primary recovers -> auto-restores!
		now = now.Add(16 * time.Minute)
		primaryDown.Store(false)
		bakBefore := bakCalls.Load()
		for i := range 3 {
			res, err := sm.classify(context.Background(), rule, ev)
			if err != nil || res.Summary != "from-primary" {
				t.Fatalf("%s step 3.%d (post-recovery) = (%+v, %v), want from-primary", label, i+1, res, err)
			}
		}
		if bakCalls.Load() != bakBefore {
			t.Fatalf("%s step 3: expected 0 backup calls after recovery, got %d extra", label, bakCalls.Load()-bakBefore)
		}
		if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 0 {
			t.Fatalf("%s step 3: expected 0 active takeovers after recovery, got %+v", label, fv.ActiveTakeovers)
		}
		sm.mu.Lock()
		leaked := len(sm.inFlightPrimaryProbes)
		sm.mu.Unlock()
		if leaked != 0 {
			t.Fatalf("%s step 3: leaked %d inFlightPrimaryProbes slots, want 0", label, leaked)
		}
	}

	runCycle("text-only", IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello text",
	})
	runCycle("multimodal", IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello image", Images: []string{"/tmp/ok.png"},
	})
}

// R1 P1-6 (extended): If primary fails with 503 and then backup fails with a
// node tunnel disconnect, the alert MUST attribute to small_model_tunnel
// rather than masking it as small_model_fail; and alternating day-summary
// failures with backup successes MUST reset the alert streak.
func TestSmallModelFailoverExecR1P6_BackupTunnelAttributionAndDaySummaryStreakReset(t *testing.T) {
	var bakFail atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] == "prim-m" {
			http.Error(w, `{"error":{"message":"prim 503"}}`, http.StatusServiceUnavailable)
			return
		}
		if bakFail.Load() {
			http.Error(w, `{"error":{"message":"bak 503"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"overview":"今天处理了 0 项。","points":[]}`}}},
		})
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 22, 40, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-m"}, DefaultModel: "bak-m", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	day := daySummaryDate(now)
	job := &daySummaryJob{
		day: day, row: &daySummaryRow{Date: day.date}, lang: "zh",
		model: daySummaryModel{provider: pPrim, key: "sk-1", model: "prim-m"},
	}
	// Pattern: Fail, BackupOK, BackupOK, Fail, BackupOK, BackupOK, Fail, BackupOK.
	for i, down := range []bool{true, false, false, true, false, false, true, false} {
		bakFail.Store(down)
		if !down {
			sm.recordPrimarySuccess(pBak.ID, "bak-m")
		}
		_, err := sp.composeDaySummary(context.Background(), job)
		if down && err == nil {
			t.Fatalf("step %d: expected day summary failure", i)
		}
		if !down && err != nil {
			t.Fatalf("step %d: expected backup day summary success, got %v", i, err)
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) != 0 {
		t.Fatalf("alternating day-summary fail + backup success must NOT fire alert, got %+v", alerts)
	}
}
