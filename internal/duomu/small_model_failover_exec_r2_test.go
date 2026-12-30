package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func writeR2TestPNG(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "sample.png")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// R2 P0: Unicode case-folding length expansion (e.g. "Ⱥ" U+023A -> "ⱥ" U+2C65,
// 2 UTF-8 bytes -> 3 UTF-8 bytes) must NEVER panic in smallModelHasMeaningfulMessageText
// or classify() with failover enabled.
func TestSmallModelFailoverExecR2_P0_UnicodePlaceholderNoPanic(t *testing.T) {
	if !smallModelHasMeaningfulMessageText("Ⱥ[图片]") {
		t.Fatalf("expected meaningful text for 'Ⱥ[图片]'")
	}
	if !smallModelHasMeaningfulMessageText("İ[image]") {
		t.Fatalf("expected meaningful text for 'İ[image]'")
	}
	if smallModelHasMeaningfulMessageText("  [图片] [附件] [IMAGE] ") {
		t.Fatalf("expected placeholder-only string to be non-meaningful")
	}

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"ok"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	p2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"m2"}, DefaultModel: "m2", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "m2"}},
	}); err != nil {
		t.Fatal(err)
	}

	rule := ExtWatchRule{
		ID: "r-unicode", Name: "UnicodeRule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": p1.ID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	res, err := sm.classify(context.Background(), rule, IngressEvent{
		Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "Ⱥ[图片]",
	})
	if err != nil {
		t.Fatalf("classify with 'Ⱥ[图片]' failed: %v", err)
	}
	if res.Verdict != watchActionWake {
		t.Fatalf("verdict=%q, want %q", res.Verdict, watchActionWake)
	}
}

// R2 P1-2: Preview (both non-stream & stream) and Day Summary with configured
// failover MUST keep observing all-failed outcomes even after backups enter
// cooldown, so 3 consecutive all-failed rounds reliably fire small_model_fail.
func TestSmallModelFailoverExecR2_P1_PreviewAll503StillAlertsAfterBackupsCool(t *testing.T) {
	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, `{"error":{"message":"upstream overloaded"}}`, http.StatusServiceUnavailable)
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak1", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-1"}, DefaultModel: "bak-1", APIKey: "sk-2",
	})
	pBak2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak2", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-2"}, DefaultModel: "bak-2", APIKey: "sk-3",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak1.ID, Model: "bak-1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak2.ID, Model: "bak-2"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	prefs := promptButtonsPreviewPrefs{
		PreviewEngine:     promptPreviewEngineSmall,
		PreviewProviderID: pPrim.ID,
		PreviewModel:      "prim-m",
	}

	// Run 4 rounds of non-streaming preview (after round 2, both backups are cooling).
	for i := 1; i <= 4; i++ {
		_, _, ok, err := sp.s.runSmallModelPreview(context.Background(), "quote", "question", prefs)
		if !ok || err == nil {
			t.Fatalf("round %d: expected preview error (ok=%v err=%v)", i, ok, err)
		}
	}

	if sm.hasEligibleBackup(pPrim.ID, "prim-m") {
		t.Fatalf("expected all backups to be cooling after 2+ 503 rounds")
	}
	if !sm.hasConfiguredBackup(pPrim.ID, "prim-m") {
		t.Fatalf("expected hasConfiguredBackup to stay true while backups are cooling")
	}

	logs, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	foundFail := false
	for _, l := range logs {
		if l.Kind == smallModelAlertLogFail && l.DedupKey == smallModelAlertTag(smallModelAlertKey{providerID: pPrim.ID, model: "prim-m"}) {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("expected small_model_fail alert after 4 all-503 preview rounds (hits=%d), got none", hits.Load())
	}

	// Also verify streaming preview observes all-failed rounds when backups are already cooling.
	pPrim2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "PrimStream", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-stream"}, DefaultModel: "prim-stream", APIKey: "sk-4",
	})
	prefsStream := promptButtonsPreviewPrefs{
		PreviewEngine:     promptPreviewEngineSmall,
		PreviewProviderID: pPrim2.ID,
		PreviewModel:      "prim-stream",
	}
	for i := 1; i <= 3; i++ {
		_, _, tried, emitted, serr := sp.s.runSmallModelPreviewStream(context.Background(), "quote", "question", prefsStream, nil, nil)
		if !tried || emitted || serr == nil {
			t.Fatalf("stream round %d: tried=%v emitted=%v err=%v", i, tried, emitted, serr)
		}
	}
	logs2, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	foundStreamAlert := false
	for _, l := range logs2 {
		if l.Kind == smallModelAlertLogFail && l.DedupKey == smallModelAlertTag(smallModelAlertKey{providerID: pPrim2.ID, model: "prim-stream"}) {
			foundStreamAlert = true
		}
	}
	if !foundStreamAlert {
		t.Fatalf("expected small_model_fail alert for streaming preview even when backups were already cooling")
	}
}

// R2 P1-3: Multimodal classify where primary is known text-only (or rejects image),
// vision backup returns 503, and text-only fallback to primary ALSO returns 503
// MUST still observe failure and emit small_model_fail after 3 rounds.
func TestSmallModelFailoverExecR2_P1_MultimodalDegradeAllFailedAlerts(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"backend unavailable"}}`, http.StatusServiceUnavailable)
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "PrimText", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-text"}, DefaultModel: "prim-text", APIKey: "sk-1",
	})
	pVis, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "BakVis", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-vis"}, DefaultModel: "bak-vis", APIKey: "sk-2",
	})
	sm.markModelTextOnly(pPrim.ID, "prim-text")
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pVis.ID, Model: "bak-vis"}},
	}); err != nil {
		t.Fatal(err)
	}

	imgPath := writeR2TestPNG(t)

	rule := ExtWatchRule{
		ID: "r-mm-fail", Name: "MMFail", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-text",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{
		Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "看一下这张报错截图", Images: []string{imgPath},
	}

	for i := 1; i <= 3; i++ {
		if _, err := sm.classify(context.Background(), rule, ev); err == nil {
			t.Fatalf("round %d: expected failure when vision backup and text primary both 503", i)
		}
	}

	logs, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range logs {
		if l.Kind == smallModelAlertLogFail {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected small_model_fail alert when multimodal degrade path fails 3 times, got 0")
	}
}

// R2 P1-4: While primary is cooling after an incident that triggered small_model_fail,
// backup succeeding 3+ times MUST NOT emit small_model_ok ("小模型已恢复：主模型").
// Only actual primary successes after cooldown expiry may emit small_model_ok.
func TestSmallModelFailoverExecR2_P1_BackupSuccessDoesNotFalselyEmitPrimaryRecovered(t *testing.T) {
	var primaryHealthy atomic.Bool
	var backupHealthy atomic.Bool
	var primaryCalls atomic.Int32

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "prim-m" {
			primaryCalls.Add(1)
			if !primaryHealthy.Load() {
				w.Header().Set("Retry-After", "900")
				http.Error(w, `{"error":{"message":"rate limit exceeded"}}`, http.StatusTooManyRequests)
				return
			}
		} else if !backupHealthy.Load() {
			http.Error(w, `{"error":{"message":"backup unavailable"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"ok"}`}}},
		})
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)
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
		ID: "r-rec", Name: "RecRule", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	ev := IngressEvent{Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello"}

	// Step 1: Primary 429 (cools immediately) + Backup 503 x3 -> triggers small_model_fail.
	for i := 1; i <= 3; i++ {
		if _, err := sm.classify(context.Background(), rule, ev); err == nil {
			t.Fatalf("round %d: expected failure", i)
		}
	}
	allLogs1, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	failCount := 0
	for _, l := range allLogs1 {
		if l.Kind == smallModelAlertLogFail {
			failCount++
		}
	}
	if failCount == 0 {
		t.Fatalf("expected small_model_fail after 3 all-failed rounds")
	}

	// Step 2: Backup recovers and handles 4 calls while primary is STILL cooling (0 new calls to primary).
	backupHealthy.Store(true)
	sm.recordPrimarySuccess(pBak.ID, "bak-m") // clear backup's own 503 cooldown
	primBefore := primaryCalls.Load()
	for i := 1; i <= 4; i++ {
		if _, err := sm.classify(context.Background(), rule, ev); err != nil {
			t.Fatalf("backup-handled call %d failed: %v", i, err)
		}
	}
	if primaryCalls.Load() != primBefore {
		t.Fatalf("primary should still be cooling during backup takeover (calls %d -> %d)", primBefore, primaryCalls.Load())
	}

	allLogs2, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	okCount := 0
	for _, l := range allLogs2 {
		if l.Kind == smallModelAlertLogOK {
			okCount++
		}
	}
	if okCount != 0 {
		t.Fatalf("must NOT emit small_model_ok while primary is still cooling, got %d logs", okCount)
	}

	// Step 3: Advance clock past 15m cooldown, primary recovers and succeeds 3 times -> NOW small_model_ok fires!
	now = now.Add(16 * time.Minute)
	primaryHealthy.Store(true)
	for i := 1; i <= 3; i++ {
		if _, err := sm.classify(context.Background(), rule, ev); err != nil {
			t.Fatalf("primary recovery call %d failed: %v", i, err)
		}
	}
	allLogs3, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	okCountAfter := 0
	for _, l := range allLogs3 {
		if l.Kind == smallModelAlertLogOK {
			okCountAfter++
		}
	}
	if okCountAfter == 0 {
		t.Fatalf("expected small_model_ok once primary itself succeeded 3 times")
	}
}

// R2 P1-5: Without configured failover, multimodal classify MUST preserve exact
// main behavior: HTTP 422 "bad parameter" and HTTP 400 "insufficient_quota" on
// an image request fall back to text-only retry once.
func TestSmallModelFailoverExecR2_P1_NoBackupPreservesMainMultimodal422And400Retry(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"422_bad_parameter", http.StatusUnprocessableEntity, `{"error":{"message":"bad parameter"}}`},
		{"400_insufficient_quota", http.StatusBadRequest, `{"error":{"message":"insufficient_quota"}}`},
	}

	imgPath := writeR2TestPNG(t)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == 1 {
					http.Error(w, tc.body, tc.status)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"text retry ok"}`}}},
				})
			}))
			defer mock.Close()

			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			pPrim, _ := sm.upsertProvider(SmallModelUpsert{
				Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
				Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
			})
			// Failover explicitly disabled (default main behavior).
			rule := ExtWatchRule{
				ID: "r-nobak", Name: "NoBak", Action: watchActionSemantic,
				Semantic: map[string]any{
					"provider_id": pPrim.ID, "model": "prim-m",
					"filter_prompt": "match", "llm_prompt": "reply",
				},
			}
			res, err := sm.classify(context.Background(), rule, IngressEvent{
				Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1",
				Text: "请看图", Images: []string{imgPath},
			})
			if err != nil {
				t.Fatalf("expected main text-only retry to succeed, got err: %v", err)
			}
			if res.Verdict != watchActionWake {
				t.Fatalf("verdict=%q, want wake", res.Verdict)
			}
			if calls.Load() != 2 {
				t.Fatalf("expected exactly 2 calls (multimodal + text-only retry), got %d", calls.Load())
			}
		})
	}
}

// R2 P1-6: With failover enabled, HTTP 422 "max_tokens too large" is a parameter
// error, NOT an image error — must stop immediately after 1 call without trying
// vision backups, degrading to text-only, or cooling primary.
func TestSmallModelFailoverExecR2_P1_Failover422MaxTokensTooLargeStopsImmediately(t *testing.T) {
	var primCalls, bakCalls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "prim-m" {
			primCalls.Add(1)
			http.Error(w, `{"error":{"message":"max_tokens too large"}}`, http.StatusUnprocessableEntity)
			return
		}
		bakCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"should not run"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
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
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "bak-m"}},
	}); err != nil {
		t.Fatal(err)
	}

	imgPath := writeR2TestPNG(t)

	rule := ExtWatchRule{
		ID: "r-param", Name: "ParamErr", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id": pPrim.ID, "model": "prim-m",
			"filter_prompt": "match", "llm_prompt": "reply",
		},
	}
	_, err := sm.classify(context.Background(), rule, IngressEvent{
		Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1",
		Text: "看一下这张图", Images: []string{imgPath},
	})
	if err == nil {
		t.Fatalf("expected 422 max_tokens too large to fail immediately")
	}
	if primCalls.Load() != 1 || bakCalls.Load() != 0 {
		t.Fatalf("expected primCalls=1 bakCalls=0 (no failover, no text-only retry), got prim=%d bak=%d", primCalls.Load(), bakCalls.Load())
	}
	sm.mu.Lock()
	entry := sm.failoverRuntime.Targets[smallModelTargetKey(pPrim.ID, "prim-m")]
	sm.mu.Unlock()
	if !entry.CooldownEnd.IsZero() {
		t.Fatalf("422 parameter error must NOT cool primary, got cooldown %v", entry.CooldownEnd)
	}
}

// R2 P2 (Router decision): Classify total wall-clock budget with failover enabled
// must match main's single classifyTO (15s in production, scaled here to 180ms)
// so hanging upstreams never delay queued watch messages past main's latency.
func TestSmallModelFailoverExecR2_P2_ClassifyTotalBudgetMatchesMainTimeout(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	sm.classifyTO = 180 * time.Millisecond

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"prim-m"}, DefaultModel: "prim-m", APIKey: "sk-1",
	})
	pBak1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak1", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-1"}, DefaultModel: "bak-1", APIKey: "sk-2",
	})
	pBak2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak2", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"bak-2"}, DefaultModel: "bak-2", APIKey: "sk-3",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak1.ID, Model: "bak-1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak2.ID, Model: "bak-2"},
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
		Channel: larkxID, ChatKind: "dm", Chat: "c1", Sender: "u1", Text: "hello",
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected timeout error when all channels hang")
	}
	// On 25fbe1d9e9a5 (4/3 * classifyTO = 240ms), elapsed would be ~240ms+.
	// With main-aligned 1x classifyTO (180ms), elapsed stays <= 220ms.
	if elapsed > 220*time.Millisecond {
		t.Fatalf("classify with failover exceeded 1x classifyTO (180ms): elapsed=%v", elapsed)
	}
}
