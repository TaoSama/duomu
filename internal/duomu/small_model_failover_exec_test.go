package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSmallModelClassifyFailoverAllRequiredScenarios(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var primaryMode atomic.Value // "ok" | "402" | "429" | "500" | "slow"
	var backup1Mode atomic.Value // "ok" | "500"
	primaryMode.Store("402")
	backup1Mode.Store("ok")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		mu.Lock()
		calls = append(calls, model)
		mu.Unlock()

		switch model {
		case "prim-m":
			switch primaryMode.Load().(string) {
			case "ok":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"primary ok"}`}}},
				})
			case "402":
				http.Error(w, `{"error":{"message":"insufficient balance"}}`, http.StatusPaymentRequired)
			case "429":
				w.Header().Set("Retry-After", "120")
				http.Error(w, `{"error":{"message":"rate limit exceeded"}}`, http.StatusTooManyRequests)
			case "500":
				http.Error(w, `{"error":{"message":"internal error"}}`, http.StatusInternalServerError)
			case "slow":
				select {
				case <-time.After(400 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": `{"match":false,"reason":"too late"}`}}},
				})
			}
		case "bak1-m":
			if backup1Mode.Load().(string) == "500" {
				http.Error(w, `{"error":{"message":"backup1 down"}}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"backup1 ok"}`}}},
			})
		case "bak2-m":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"backup2 ok"}`}}},
			})
		default:
			http.Error(w, "unknown model", http.StatusNotFound)
		}
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }
	sm.classifyTO = 120 * time.Millisecond

	pPrim, err := sm.upsertProvider(SmallModelUpsert{
		Name: "Primary", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-prim",
	})
	if err != nil {
		t.Fatal(err)
	}
	pBak, err := sm.upsertProvider(SmallModelUpsert{
		Name: "Backup", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak1-m", "bak2-m"}, DefaultModel: "bak1-m", APIKey: "sk-bak",
	})
	if err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r1", Name: "VIP Rule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match urgent", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "urgent help"}

	resetCalls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), calls...)
		calls = nil
		return out
	}

	// 0. Disabled failover: behaves identically to main (single call to prim-m, returns error).
	if _, err := sm.classify(context.Background(), rule, ev); err == nil {
		t.Fatal("disabled failover must fail when primary returns 402")
	}
	if got := resetCalls(); len(got) != 1 || got[0] != "prim-m" {
		t.Fatalf("disabled failover calls = %v, want [prim-m]", got)
	}

	// Enable global failover with prim-m itself as slot #1 (MUST be skipped!), bak1-m as #2, bak2-m as #3.
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_self", Enabled: true, ProviderID: pPrim.ID, Model: "prim-m"},
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak1-m"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak.ID, Model: "bak2-m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Quota exhausted (402): skips fb_self, falls over to bak1-m, NO alert raised, quiet activity log written.
	res, err := sm.classify(context.Background(), rule, ev)
	if err != nil || res.Verdict != watchActionWake || res.Summary != "backup1 ok" {
		t.Fatalf("402 failover = (%+v, %v), want backup1 ok", res, err)
	}
	if got := resetCalls(); len(got) != 2 || got[0] != "prim-m" || got[1] != "bak1-m" {
		t.Fatalf("402 calls = %v, want [prim-m bak1-m] (fb_self skipped)", got)
	}

	// 2. While primary is cooling: subsequent calls skip prim-m completely (0 calls to prim-m) and still raise 0 alerts!
	for range 4 {
		res, err = sm.classify(context.Background(), rule, ev)
		if err != nil || res.Summary != "backup1 ok" {
			t.Fatalf("during cooldown = (%+v, %v)", res, err)
		}
	}
	if got := resetCalls(); len(got) != 4 || got[0] != "bak1-m" {
		t.Fatalf("during cooldown should skip prim-m, got %v", got)
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) != 0 {
		t.Fatalf("successful backup takeover must NOT raise small_model_fail alert, got %+v", alerts)
	}

	// 3. Advance past 15m cooldown + primary healthy -> auto-probes primary and restores!
	now = now.Add(16 * time.Minute)
	primaryMode.Store("ok")
	res, err = sm.classify(context.Background(), rule, ev)
	if err != nil || res.Summary != "primary ok" {
		t.Fatalf("after cooldown restore = (%+v, %v), want primary ok", res, err)
	}
	if got := resetCalls(); len(got) != 1 || got[0] != "prim-m" {
		t.Fatalf("restore calls = %v, want [prim-m]", got)
	}
	if view := sm.failoverView(); len(view.ActiveTakeovers) != 0 {
		t.Fatalf("takeover should clear after restore: %+v", view.ActiveTakeovers)
	}

	// 4. Rate limit (429 + Retry-After=120s): switches to backup & respects 2m Retry-After cooldown.
	primaryMode.Store("429")
	res, err = sm.classify(context.Background(), rule, ev)
	if err != nil || res.Summary != "backup1 ok" {
		t.Fatalf("429 failover = (%+v, %v)", res, err)
	}
	resetCalls()
	now = now.Add(3 * time.Minute)
	primaryMode.Store("ok")
	res, err = sm.classify(context.Background(), rule, ev)
	if err != nil || res.Summary != "primary ok" {
		t.Fatalf("after 2m Retry-After should restore primary: (%+v, %v)", res, err)
	}
	resetCalls()

	// 5. Transient 500: switches immediately on 1st failure without cooling; cools on 2nd consecutive failure.
	primaryMode.Store("500")
	if res, err = sm.classify(context.Background(), rule, ev); err != nil || res.Summary != "backup1 ok" {
		t.Fatalf("first 500 failover = (%+v, %v)", res, err)
	}
	if got := resetCalls(); len(got) != 2 || got[0] != "prim-m" || got[1] != "bak1-m" {
		t.Fatalf("first 500 calls = %v, want [prim-m bak1-m]", got)
	}
	if plan := sm.resolveFailoverPlan(pPrim.ID, "prim-m", false); plan.PrimaryCooling {
		t.Fatal("single transient 500 must not cool primary yet")
	}
	if res, err = sm.classify(context.Background(), rule, ev); err != nil || res.Summary != "backup1 ok" {
		t.Fatalf("second 500 failover = (%+v, %v)", res, err)
	}
	resetCalls()
	if plan := sm.resolveFailoverPlan(pPrim.ID, "prim-m", false); !plan.PrimaryCooling {
		t.Fatal("second consecutive 500 must cool primary")
	}

	// 6. Timeout: primary exceeds 120ms timeout -> switches immediately to backup1 within budget!
	sm.recordPrimarySuccess(pPrim.ID, "prim-m")
	primaryMode.Store("slow")
	if res, err = sm.classify(context.Background(), rule, ev); err != nil || res.Summary != "backup1 ok" {
		t.Fatalf("timeout failover = (%+v, %v)", res, err)
	}
	if got := resetCalls(); len(got) != 2 || got[0] != "prim-m" || got[1] != "bak1-m" {
		t.Fatalf("timeout calls = %v, want [prim-m bak1-m]", got)
	}

	// 7. All channels fail -> raises existing small_model_fail alert after threshold!
	sm.recordPrimarySuccess(pPrim.ID, "prim-m")
	primaryMode.Store("500")
	backup1Mode.Store("500")
	// Disable fb_2 so prim-m + bak1-m both fail.
	pol := sm.failoverPolicySnapshot()
	pol.Chain = []SmallModelFallbackSlot{
		{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak1-m"},
	}
	if _, err := sm.saveFailoverPolicy(pol); err != nil {
		t.Fatal(err)
	}
	for range smallModelAlertConsecutiveFailures {
		if _, err := sm.classify(context.Background(), rule, ev); err == nil {
			t.Fatal("expected error when primary and all backups fail")
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) == 0 {
		t.Fatal("expected small_model_fail alert when all channels fail")
	}

	// Verify quiet activity logs recorded both switch and restore without alerts on switch.
	page, err := sp.queryActivityLogs(context.Background(), ActivityLogQuery{Category: "auto", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var sawSwitch, sawRestore bool
	for _, item := range page.Items {
		if item.Kind == smallModelFailoverLogSwitch && item.Severity == "info" && item.Surfaced == "log_only" {
			sawSwitch = true
		}
		if item.Kind == smallModelFailoverLogRestore && item.Severity == "info" && item.Surfaced == "log_only" {
			sawRestore = true
		}
	}
	if !sawSwitch || !sawRestore {
		t.Fatalf("expected both quiet switch and restore activity logs, sawSwitch=%v sawRestore=%v items=%+v", sawSwitch, sawRestore, page.Items)
	}
}

func TestSmallModelClassifyImageSkipsTextOnlyBackupAndPureImageFailsClosed(t *testing.T) {
	var mu sync.Mutex
	type callRec struct {
		model     string
		hasImages bool
	}
	var calls []callRec
	var visionBackupOK atomic.Bool
	visionBackupOK.Store(true)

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
		mu.Lock()
		calls = append(calls, callRec{model: model, hasImages: hasImages})
		mu.Unlock()

		switch model {
		case "prim-vision":
			http.Error(w, `{"error":{"message":"quota exceeded"}}`, http.StatusPaymentRequired)
		case "bak-text-only":
			if hasImages {
				http.Error(w, `{"error":{"message":"model does not support image input"}}`, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"text-only ok"}`}}},
			})
		case "bak-vision":
			if !visionBackupOK.Load() {
				http.Error(w, `{"error":{"message":"vision backup down"}}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"vision backup ok"}`}}},
			})
		}
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.loadImagesHook = func(_ context.Context, _ []string) ([]smallModelImage, int) {
		return []smallModelImage{{mime: "image/png", base64Data: "iVBORw0KGgo="}}, 0
	}

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "PrimV", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-vision"}, DefaultModel: "prim-vision", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-text-only", "bak-vision"}, DefaultModel: "bak-text-only", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_text", Enabled: true, ProviderID: pBak.ID, Model: "bak-text-only"},
			{ID: "fb_vision", Enabled: true, ProviderID: pBak.ID, Model: "bak-vision"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-img", Name: "Image Rule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-vision",
			"filter_prompt": "check invoice", "llm_prompt": "reply",
		},
	}
	imgWithText := IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "please check this screenshot", Images: []string{"/tmp/fake.png"},
	}

	reset := func() []callRec {
		mu.Lock()
		defer mu.Unlock()
		out := append([]callRec(nil), calls...)
		calls = nil
		return out
	}

	// 1. First image message: prim-vision 402 -> bak-text-only rejects images (learned as text-only, NOT cooled) -> bak-vision succeeds with image!
	res, err := sm.classify(context.Background(), rule, imgWithText)
	if err != nil || res.Summary != "vision backup ok" {
		t.Fatalf("first image failover = (%+v, %v), want vision backup ok", res, err)
	}
	got := reset()
	if len(got) != 3 || got[0].model != "prim-vision" || got[1].model != "bak-text-only" || got[2].model != "bak-vision" || !got[2].hasImages {
		t.Fatalf("unexpected first image calls: %+v", got)
	}
	if !sm.isModelTextOnly(pBak.ID, "bak-text-only") {
		t.Fatal("bak-text-only should be cached as text-only")
	}

	// 2. Second image message while prim-vision is cooling: bak-text-only MUST be skipped (0 calls!), straight to bak-vision!
	res, err = sm.classify(context.Background(), rule, imgWithText)
	if err != nil || res.Summary != "vision backup ok" {
		t.Fatalf("second image failover = (%+v, %v)", res, err)
	}
	got = reset()
	if len(got) != 1 || got[0].model != "bak-vision" || !got[0].hasImages {
		t.Fatalf("second image should skip known text-only backup directly to bak-vision, got %+v", got)
	}

	// 3. Pure-text message while prim-vision is cooling: bak-text-only was NOT cooled so it handles text-only messages!
	textOnlyEv := IngressEvent{Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "just text"}
	res, err = sm.classify(context.Background(), rule, textOnlyEv)
	if err != nil || res.Summary != "text-only ok" {
		t.Fatalf("text-only message should still use bak-text-only: (%+v, %v)", res, err)
	}
	reset()

	// 4. When bak-vision also fails:
	// (a) Image + text message degrades to bak-text-only with textOnlyNote and succeeds.
	visionBackupOK.Store(false)
	res, err = sm.classify(context.Background(), rule, imgWithText)
	if err != nil || res.Summary != "text-only ok" {
		t.Fatalf("image+text should degrade to bak-text-only when all vision backups fail: (%+v, %v)", res, err)
	}
	reset()

	// (b) Pure-image message (no text/quote/context/files) MUST fail closed and NOT call bak-text-only!
	pureImg := IngressEvent{
		Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "", Images: []string{"/tmp/fake.png"},
	}
	if _, err := sm.classify(context.Background(), rule, pureImg); err == nil {
		t.Fatal("pure-image message must fail closed when only text-only backup remains")
	}
	for _, c := range reset() {
		if c.model == "bak-text-only" {
			t.Fatalf("pure-image message must NOT invoke text-only backup")
		}
	}
}

func TestSmallModelDaySummaryAndPromptPreviewStreamFailover(t *testing.T) {
	var streamPrimaryFailAfterFirst atomic.Bool

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		stream, _ := body["stream"].(bool)

		if stream {
			if model == "prim-m" {
				if streamPrimaryFailAfterFirst.Load() {
					w.Header().Set("Content-Type", "text/event-stream")
					flusher, _ := w.(http.Flusher)
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
					if flusher != nil {
						flusher.Flush()
					}
					// Terminate stream without [DONE] / finish_reason so stream errors after emitting.
					_, _ = fmt.Fprint(w, "data: {\"error\":{\"message\":\"mid-stream drop\"}}\n\n")
					return
				}
				http.Error(w, `{"error":{"message":"rate limit"}}`, http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"backup stream ok\"}}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}

		if model == "prim-m" {
			http.Error(w, `{"error":{"message":"quota exhausted"}}`, http.StatusPaymentRequired)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{
				"content": `{"overview":"今日已完成 0 项记录。","points":[]}`,
			}}},
		})
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel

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
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Day summary fails over from 402 primary to backup cleanly.
	day := daySummaryDate(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	job := &daySummaryJob{
		day:   day,
		row:   &daySummaryRow{Date: day.date},
		lang:  "zh",
		model: daySummaryModel{provider: pPrim, key: "sk-1", model: "prim-m"},
	}
	summary, err := sp.composeDaySummary(context.Background(), job)
	if err != nil || summary == nil || !strings.Contains(summary.Text, "0") {
		t.Fatalf("composeDaySummary failover = (%+v, %v)", summary, err)
	}

	// 2. Prompt preview stream: fails over BEFORE first delta.
	sm.recordPrimarySuccess(pPrim.ID, "prim-m")
	prefs := promptButtonsPreviewPrefs{PreviewEngine: promptPreviewEngineSmall, PreviewProviderID: pPrim.ID, PreviewModel: "prim-m"}
	var startedModel string
	var chunks []string
	reply, usedModel, tried, emitted, err := sp.s.runSmallModelPreviewStream(
		context.Background(), "hello", "summarize", prefs,
		func(model string) error { startedModel = model; return nil },
		func(delta string) error { chunks = append(chunks, delta); return nil },
	)
	if err != nil || !tried || !emitted || usedModel != "bak-m" || startedModel != "bak-m" || reply != "backup stream ok" {
		t.Fatalf("stream pre-delta failover = (reply=%q model=%q start=%q tried=%v emitted=%v err=%v)",
			reply, usedModel, startedModel, tried, emitted, err)
	}

	// 3. Prompt preview stream: once first delta is emitted, MUST NOT fail over to backup!
	sm.recordPrimarySuccess(pPrim.ID, "prim-m")
	streamPrimaryFailAfterFirst.Store(true)
	chunks = nil
	startedModel = ""
	reply, usedModel, tried, emitted, err = sp.s.runSmallModelPreviewStream(
		context.Background(), "hello", "summarize", prefs,
		func(model string) error { startedModel = model; return nil },
		func(delta string) error { chunks = append(chunks, delta); return nil },
	)
	if err == nil || !tried || !emitted || usedModel != "prim-m" || startedModel != "prim-m" || strings.Contains(reply, "backup") {
		t.Fatalf("stream post-delta must NOT splice backup: (reply=%q model=%q start=%q emitted=%v err=%v)",
			reply, usedModel, startedModel, emitted, err)
	}
}

func TestSmallModelFailoverTunnelFailureNeverFailsOver(t *testing.T) {
	var backupCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"should not run"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	setSmallModelTestRuntime(h, larkxID, "offline-box", true, true)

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
		ID: "r-tunnel", Name: "Tunnel Rule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello"}
	if _, err := sm.classify(context.Background(), rule, ev); err == nil {
		t.Fatal("expected machine_offline error when chosen node is offline")
	}
	if backupCalls.Load() != 0 {
		t.Fatalf("node tunnel failure must NEVER fail over to backup, got %d backup calls", backupCalls.Load())
	}
	if plan := sm.resolveFailoverPlan(pPrim.ID, "prim-m", false); plan.PrimaryCooling {
		plan.Release()
		t.Fatal("node tunnel failure must NOT cool primary model")
	}
}

func TestSmallModelClassifySingleFlightExpiredCooldownProbe(t *testing.T) {
	var primCalls, bakCalls atomic.Int32
	primGate := make(chan struct{})
	primEntered := make(chan struct{}, 8)

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "prim-m" {
			primCalls.Add(1)
			primEntered <- struct{}{}
			<-primGate
			// Simulate primary still returning 503 on recovery probe -> must immediately re-cool!
			http.Error(w, `{"error":{"message":"still down"}}`, http.StatusServiceUnavailable)
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"bak ok"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 19, 0, 0, 0, time.UTC)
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

	// Put primary into cooldown, then advance past expiry so 8 concurrent calls arrive right at expiry.
	sm.recordTargetFailure(pPrim.ID, "prim-m", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429"})
	now = now.Add(16 * time.Minute)

	rule := ExtWatchRule{
		ID: "r-sf", Name: "SingleFlight Rule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: "larkx", ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hi"}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			res, err := sm.classify(context.Background(), rule, ev)
			if err != nil || res.Summary != "bak ok" {
				t.Errorf("concurrent classify = (%+v, %v), want bak ok", res, err)
			}
		})
	}
	<-primEntered
	time.Sleep(40 * time.Millisecond)
	if got := primCalls.Load(); got != 1 {
		close(primGate)
		t.Fatalf("expected exactly 1 primary recovery probe among 8 concurrent callers, got %d", got)
	}
	close(primGate)
	wg.Wait()

	// Primary's failed recovery probe (503) must have immediately re-cooled primary!
	afterPlan := sm.resolveFailoverPlan(pPrim.ID, "prim-m", false)
	afterPlan.Release()
	if !afterPlan.PrimaryCooling {
		t.Fatal("failed recovery probe (503) must immediately re-cool primary")
	}
}
