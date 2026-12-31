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

	"github.com/TaoSama/duomu/web"
)

func TestSmallModelFailoverPolicyValidationAndPersistence(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel

	// Defaults: disabled, 15m base cooldown, auto_restore=true.
	def := sm.failoverPolicySnapshot()
	if def.Enabled || def.BaseCooldownMinutes != 15 || !def.AutoRestore || len(def.Chain) != 0 {
		t.Fatalf("unexpected default policy: %+v", def)
	}

	// JSON unmarshal preserves auto_restore=true when omitted and respects explicit false.
	var omitted SmallModelFailoverPolicy
	if err := json.Unmarshal([]byte(`{"enabled":true}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if !omitted.AutoRestore || omitted.BaseCooldownMinutes != 15 {
		t.Fatalf("omitted fields should keep defaults: %+v", omitted)
	}
	var manual SmallModelFailoverPolicy
	if err := json.Unmarshal([]byte(`{"enabled":true,"auto_restore":false,"base_cooldown_minutes":30}`), &manual); err != nil {
		t.Fatal(err)
	}
	if manual.AutoRestore || manual.BaseCooldownMinutes != 30 {
		t.Fatalf("explicit false/30 not respected: %+v", manual)
	}

	// Validation errors.
	badCases := []struct {
		name   string
		policy SmallModelFailoverPolicy
	}{
		{"cooldown_too_low", SmallModelFailoverPolicy{BaseCooldownMinutes: 4}},
		{"cooldown_too_high", SmallModelFailoverPolicy{BaseCooldownMinutes: 61}},
		{"too_many_slots", SmallModelFailoverPolicy{
			BaseCooldownMinutes: 15,
			Chain: []SmallModelFallbackSlot{
				{ID: "fb_1", Enabled: true, ProviderID: "prov_a", Model: "m1"},
				{ID: "fb_2", Enabled: true, ProviderID: "prov_b", Model: "m2"},
				{ID: "fb_3", Enabled: true, ProviderID: "prov_c", Model: "m3"},
				{ID: "fb_4", Enabled: true, ProviderID: "prov_d", Model: "m4"},
			},
		}},
		{"duplicate_slot_id", SmallModelFailoverPolicy{
			BaseCooldownMinutes: 15,
			Chain: []SmallModelFallbackSlot{
				{ID: "fb_1", Enabled: true, ProviderID: "prov_a", Model: "m1"},
				{ID: "fb_1", Enabled: true, ProviderID: "prov_b", Model: "m2"},
			},
		}},
		{"missing_provider", SmallModelFailoverPolicy{
			BaseCooldownMinutes: 15,
			Chain:               []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, Model: "m1"}},
		}},
		{"missing_model", SmallModelFailoverPolicy{
			BaseCooldownMinutes: 15,
			Chain:               []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: "prov_a"}},
		}},
	}
	for _, tc := range badCases {
		if _, err := sm.saveFailoverPolicy(tc.policy); err == nil {
			t.Fatalf("%s: expected validation error, got nil", tc.name)
		}
	}

	// Save valid policy and verify reload from SQLite KV.
	want := SmallModelFailoverPolicy{
		Enabled:             true,
		BaseCooldownMinutes: 30,
		AutoRestore:         false,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: "prov_a", Model: "model-1"},
			{ID: "fb_2", Enabled: false, ProviderID: "prov_b", Model: "model-2"},
		},
	}
	saved, err := sm.saveFailoverPolicy(want)
	if err != nil {
		t.Fatalf("saveFailoverPolicy: %v", err)
	}
	if !saved.Enabled || saved.BaseCooldownMinutes != 30 || saved.AutoRestore || len(saved.Chain) != 2 {
		t.Fatalf("unexpected saved policy: %+v", saved)
	}

	reloaded := newSmallModelHost(h)
	got := reloaded.failoverPolicySnapshot()
	if !got.Enabled || got.BaseCooldownMinutes != 30 || got.AutoRestore || len(got.Chain) != 2 || got.Chain[0].Model != "model-1" {
		t.Fatalf("reloaded policy mismatch: %+v", got)
	}
}

func TestSmallModelFailoverCooldownLadder(t *testing.T) {
	for base, wantMinutes := range map[int][]int{
		5:  {5, 5, 10, 10, 20, 20},
		15: {15, 15, 30, 30, 60, 60},
		60: {60, 60, 60, 60, 60, 60},
	} {
		t.Run(fmt.Sprintf("base_%dm", base), func(t *testing.T) {
			_, h, _ := newExtTestHub(t)
			sm := h.smallModel
			now := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
			sm.failoverNow = func() time.Time { return now }
			sm.failoverPolicy.BaseCooldownMinutes = base
			fail := func(retryAfter time.Duration) smallModelCooldownEntry {
				t.Helper()
				entry, cooled := sm.recordTargetFailure("p1", "m1", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429", retryAfter: retryAfter})
				if !cooled {
					t.Fatal("failure did not cool the channel")
				}
				now = entry.CooldownEnd
				return entry
			}
			for i, want := range wantMinutes {
				if got := fail(0); got.CooldownDuration != time.Duration(want)*time.Minute || got.CooldownSource != "backoff_ladder" {
					t.Fatalf("failure %d cooled for %v (%s), want %dm", i+1, got.CooldownDuration, got.CooldownSource, want)
				}
			}
			if got := fail(3 * time.Hour); got.CooldownDuration != 3*time.Hour || got.CooldownSource != "retry_after" {
				t.Fatalf("provider wait = %v (%s), want 3h", got.CooldownDuration, got.CooldownSource)
			}
			sm.recordPrimarySuccess("p1", "m1")
			for i, want := range wantMinutes[:3] {
				if got := fail(0); got.CooldownDuration != time.Duration(want)*time.Minute {
					t.Fatalf("failure %d after a success cooled for %v, want %dm", i+1, got.CooldownDuration, want)
				}
			}
		})
	}
}

func TestSmallModelFailoverRetryAfterAndClassification(t *testing.T) {
	now := time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC)

	// Retry-After parsing: delta-seconds and HTTP-date.
	if d, ok := parseSmallModelRetryAfter("180", now); !ok || d != 3*time.Minute {
		t.Fatalf("delta Retry-After = %v, %v", d, ok)
	}
	httpDate := now.Add(10 * time.Minute).UTC().Format(http.TimeFormat)
	if d, ok := parseSmallModelRetryAfter(httpDate, now); !ok || d != 10*time.Minute {
		t.Fatalf("HTTP-date Retry-After = %v, %v", d, ok)
	}
	if _, ok := parseSmallModelRetryAfter("0", now); ok {
		t.Fatal("zero Retry-After should be ignored")
	}

	// Retry-After clamping [1m, 24h].
	pol := SmallModelFailoverPolicy{BaseCooldownMinutes: 15}
	if d, src := smallModelCooldownDuration(pol, 10*time.Second, 0); d != time.Minute || src != "retry_after" {
		t.Fatalf("min clamp = %v (%s), want 1m", d, src)
	}
	if d, src := smallModelCooldownDuration(pol, 48*time.Hour, 0); d != 24*time.Hour || src != "retry_after" {
		t.Fatalf("max clamp = %v (%s), want 24h", d, src)
	}

	// Classification matrix.
	for _, tc := range []struct {
		name   string
		err    error
		action smallModelFailoverAction
		reason string
	}{
		{"402_quota", &smallModelCallError{httpStatus: 402, message: "HTTP 402"}, smFailoverImmediateCool, "quota"},
		{"429_rate", &smallModelCallError{httpStatus: 429, message: "HTTP 429", retryAfter: 2 * time.Minute}, smFailoverImmediateCool, "rate_limit"},
		{"429_quota_body", &smallModelCallError{httpStatus: 429, message: "exceeded your current quota"}, smFailoverImmediateCool, "quota"},
		{"401_auth", &smallModelCallError{httpStatus: 401, message: "HTTP 401"}, smFailoverImmediateCool, "auth"},
		{"403_auth", &smallModelCallError{httpStatus: 403, message: "HTTP 403"}, smFailoverImmediateCool, "auth"},
		{"404_not_found", &smallModelCallError{httpStatus: 404, failure: smallModelCallModelNotFound}, smFailoverImmediateCool, "not_found"},
		{"400_quota_body", &smallModelCallError{httpStatus: 400, message: "余额不足"}, smFailoverImmediateCool, "quota"},
		{"400_generic_no_failover", &smallModelCallError{httpStatus: 400, message: "bad param"}, smFailoverNone, ""},
		{"500_transient", &smallModelCallError{httpStatus: 500, message: "HTTP 500"}, smFailoverTransient, "server"},
		{"503_transient", &smallModelCallError{httpStatus: 503, message: "HTTP 503"}, smFailoverTransient, "server"},
		{"timeout_transient", &smallModelCallError{failure: smallModelCallTimeout}, smFailoverTransient, "timeout"},
		{"network_transient", &smallModelCallError{failure: smallModelCallNetwork}, smFailoverTransient, "network"},
		{"invalid_json_transient", &smallModelCallError{failure: smallModelCallInvalidJSON}, smFailoverTransient, "invalid_reply"},
		{"tunnel_offline_never", &smallModelCallError{failure: smallModelCallMachineOffline, machine: "node1"}, smFailoverNone, ""},
		{"tunnel_timeout_never", &smallModelCallError{failure: smallModelCallTunnelTimeout, machine: "node1"}, smFailoverNone, ""},
		{"canceled_never", context.Canceled, smFailoverNone, ""},
		{"local_req_never", &smallModelCallError{failure: smallModelCallLocalRequest}, smFailoverNone, ""},
	} {
		act, reason, _ := classifySmallModelFailoverError(tc.err)
		if act != tc.action || reason != tc.reason {
			t.Fatalf("%s: got (%v, %q), want (%v, %q)", tc.name, act, reason, tc.action, tc.reason)
		}
	}
}

func TestSmallModelFailoverIndependentPrimariesSkipSelfAndImagePriority(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	p1, err := sm.upsertProvider(SmallModelUpsert{
		Name: "DeepSeek", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://ds.example/v1",
		Models: []string{"deepseek-chat"}, DefaultModel: "deepseek-chat", APIKey: "sk-p1",
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := sm.upsertProvider(SmallModelUpsert{
		Name: "OpenRouter", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://or.example/v1",
		Models: []string{"gpt-4.1-mini", "text-only-mini"}, DefaultModel: "gpt-4.1-mini", APIKey: "sk-p2",
	})
	if err != nil {
		t.Fatal(err)
	}
	p3, err := sm.upsertProvider(SmallModelUpsert{
		Name: "Anthropic", Protocol: smallModelProtoAnthropicMessages, BaseURL: "https://ant.example/v1",
		Models: []string{"claude-haiku"}, DefaultModel: "claude-haiku", APIKey: "sk-p3",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Global chain contains p1 (also Primary A) as #1, text-only as #2, vision as #3.
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled:             true,
		BaseCooldownMinutes: 15,
		AutoRestore:         true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: p1.ID, Model: "deepseek-chat"},
			{ID: "fb_2", Enabled: true, ProviderID: p2.ID, Model: "text-only-mini"},
			{ID: "fb_3", Enabled: true, ProviderID: p3.ID, Model: "claude-haiku"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Primary A = (p1, deepseek-chat): fb_1 is identical to Primary A and MUST be skipped.
	planA := sm.resolveFailoverPlan(p1.ID, "deepseek-chat", false)
	if len(planA.Candidates) != 3 {
		t.Fatalf("expected [primary p1, fb_2, fb_3], got %d: %+v", len(planA.Candidates), planA.Candidates)
	}
	if !planA.Candidates[0].IsPrimary || planA.Candidates[1].SlotID != "fb_2" || planA.Candidates[2].SlotID != "fb_3" {
		t.Fatalf("primary self-skip order wrong: %+v", planA.Candidates)
	}

	// Mark fb_2 as text-only: for an image call, vision-capable fb_3 must come before text-only fb_2.
	sm.markModelTextOnly(p2.ID, "text-only-mini")
	imgPlan := sm.resolveFailoverPlan(p1.ID, "deepseek-chat", true)
	if len(imgPlan.Candidates) != 2 || !imgPlan.Candidates[0].IsPrimary || imgPlan.Candidates[1].SlotID != "fb_3" {
		t.Fatalf("image plan should prioritize vision backup fb_3: %+v", imgPlan.Candidates)
	}
	if len(imgPlan.TextOnlyFallback) != 1 || imgPlan.TextOnlyFallback[0].SlotID != "fb_2" {
		t.Fatalf("image plan should place text-only backup in TextOnlyFallback: %+v", imgPlan.TextOnlyFallback)
	}

	// Primary A hits 429 and switches to fb_2; Primary B (p2, gpt-4.1-mini) must remain unaffected!
	rateErr := &smallModelCallError{httpStatus: 429, message: "HTTP 429", retryAfter: 5 * time.Minute}
	entry, cooled := sm.recordTargetFailure(p1.ID, "deepseek-chat", "sk-p1", "", rateErr)
	if !cooled || !entry.CooldownEnd.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("expected 5m Retry-After cooldown, got cooled=%v entry=%+v", cooled, entry)
	}
	if newly := sm.recordBackupSuccess(p1.ID, "deepseek-chat", planA.Candidates[1], rateErr, "sk-p1", ""); !newly {
		t.Fatal("expected newlySwitched=true on first takeover")
	}
	if newly := sm.recordBackupSuccess(p1.ID, "deepseek-chat", planA.Candidates[1], rateErr, "sk-p1", ""); newly {
		t.Fatal("expected newlySwitched=false on repeat call on same backup")
	}

	// While Primary A is cooling: Primary A skips itself -> starts with fb_2; Primary B still starts with Primary B.
	planACooling := sm.resolveFailoverPlan(p1.ID, "deepseek-chat", false)
	if !planACooling.PrimaryCooling || planACooling.Candidates[0].IsPrimary || planACooling.Candidates[0].SlotID != "fb_2" {
		t.Fatalf("Primary A should skip cooling primary: %+v", planACooling)
	}
	planB := sm.resolveFailoverPlan(p2.ID, "gpt-4.1-mini", false)
	if planB.PrimaryCooling || !planB.Candidates[0].IsPrimary || planB.Candidates[0].Provider.ID != p2.ID {
		t.Fatalf("Primary B should remain unaffected while Primary A cools: %+v", planB)
	}
	// Primary B's backup list should also skip cooling fb_1 (p1, deepseek-chat)!
	for _, c := range planB.Candidates[1:] {
		if c.SlotID == "fb_1" {
			t.Fatalf("Primary B should skip cooling backup fb_1: %+v", planB.Candidates)
		}
	}

	// Primary B also fails (500 x2 -> cools) and takes over to fb_3.
	err500 := &smallModelCallError{httpStatus: 500, message: "HTTP 500"}
	if _, cooled := sm.recordTargetFailure(p2.ID, "gpt-4.1-mini", "sk-p2", "", err500); cooled {
		t.Fatal("first transient 500 should not cool yet")
	}
	if _, cooled := sm.recordTargetFailure(p2.ID, "gpt-4.1-mini", "sk-p2", "", err500); !cooled {
		t.Fatal("second consecutive transient 500 must enter cooldown")
	}
	sm.recordBackupSuccess(p2.ID, "gpt-4.1-mini", smallModelCandidate{SlotID: "fb_3", Provider: p3, Model: "claude-haiku"}, err500, "sk-p2", "")

	// Advance 6m: Primary A's 5m cooldown expires (auto_restore=true -> Primary A is tried first again),
	// while Primary B's 15m cooldown is STILL active!
	now = now.Add(6 * time.Minute)
	planAAfter := sm.resolveFailoverPlan(p1.ID, "deepseek-chat", false)
	if planAAfter.PrimaryCooling || !planAAfter.Candidates[0].IsPrimary {
		t.Fatalf("Primary A should auto-probe after 5m cooldown expires: %+v", planAAfter)
	}
	planBAfter := sm.resolveFailoverPlan(p2.ID, "gpt-4.1-mini", false)
	if !planBAfter.PrimaryCooling || planBAfter.Candidates[0].IsPrimary {
		t.Fatalf("Primary B should still be cooling after 6m: %+v", planBAfter)
	}

	// Primary A recovers -> clears Primary A takeover while Primary B stays taken over.
	restored := sm.recordPrimarySuccess(p1.ID, "deepseek-chat")
	if restored == nil || restored.PrimaryProviderID != p1.ID {
		t.Fatalf("expected Primary A restoration record, got %+v", restored)
	}
	view := sm.failoverView()
	if len(view.ActiveTakeovers) != 1 || view.ActiveTakeovers[0].PrimaryProviderID != p2.ID {
		t.Fatalf("expected only Primary B takeover remaining, got %+v", view.ActiveTakeovers)
	}

	// Switch to manual restore (auto_restore=false) and advance past Primary B's 15m cooldown:
	// view must report phase=primary_ready and resolveFailoverPlan must keep routing to backup until manual restore.
	pol := sm.failoverPolicySnapshot()
	pol.AutoRestore = false
	if _, err := sm.saveFailoverPolicy(pol); err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Minute)
	viewManual := sm.failoverView()
	if len(viewManual.ActiveTakeovers) != 1 || viewManual.ActiveTakeovers[0].Phase != "primary_ready" {
		t.Fatalf("expected primary_ready in manual mode, got %+v", viewManual.ActiveTakeovers)
	}
	planBManual := sm.resolveFailoverPlan(p2.ID, "gpt-4.1-mini", false)
	if !planBManual.PrimaryManual || planBManual.Candidates[0].IsPrimary {
		t.Fatalf("manual mode must stay on backup until user restores: %+v", planBManual)
	}
}

func TestSmallModelFailoverHTTPAPIProbeRestoreAndDeleteRefs(t *testing.T) {
	var primaryStatus atomic.Int32
	primaryStatus.Store(http.StatusTooManyRequests)

	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		switch model {
		case "primary-m":
			code := int(primaryStatus.Load())
			if code != http.StatusOK {
				w.Header().Set("Retry-After", "120")
				http.Error(w, `{"error":{"message":"rate limit"}}`, code)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
			})
		case "backup-ok":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
			})
		case "backup-429":
			w.Header().Set("Retry-After", "300")
			http.Error(w, `{"error":{"message":"too many requests"}}`, http.StatusTooManyRequests)
		default:
			http.Error(w, `{"error":{"code":"model_not_found"}}`, http.StatusNotFound)
		}
	}))
	defer mockUpstream.Close()

	sp, h, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	enableSmallModelForTest(t, h)
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	h.smallModel.failoverNow = func() time.Time { return now }

	pPrim, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "Primary", Protocol: smallModelProtoOpenAIChat, BaseURL: mockUpstream.URL + "/v1",
		Models: []string{"primary-m"}, DefaultModel: "primary-m", APIKey: "sk-prim",
	})
	if err != nil {
		t.Fatal(err)
	}
	pBack, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "Backup", Protocol: smallModelProtoOpenAIChat, BaseURL: mockUpstream.URL + "/v1",
		Models: []string{"backup-ok", "backup-429"}, DefaultModel: "backup-ok", APIKey: "sk-back",
	})
	if err != nil {
		t.Fatal(err)
	}
	pNoKey, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "NoKey", Protocol: smallModelProtoOpenAIChat, BaseURL: mockUpstream.URL + "/v1",
		Models: []string{"m-nokey"}, DefaultModel: "m-nokey",
	})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	s.extRoutes(mux)
	mCode, _ := s.auths.newCode("machine")
	_, mToken, err := s.auths.redeem(mCode, "machine", "worker-box", "linux")
	if err != nil {
		t.Fatal(err)
	}
	bCode, _ := s.auths.newCode("browser")
	_, bToken, err := s.auths.redeem(bCode, "browser", "Chrome", "linux")
	if err != nil {
		t.Fatal(err)
	}

	// Machine token must be rejected on failover endpoints.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/ext/small-model/failover"},
		{http.MethodPost, "/api/ext/small-model/failover"},
		{http.MethodPost, "/api/ext/small-model/failover/probe"},
		{http.MethodPost, "/api/ext/small-model/failover/probe-primary"},
		{http.MethodPost, "/api/ext/small-model/failover/restore"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+mToken)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("machine token %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	doAPI := func(method, path, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+bToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Save policy via POST /api/ext/small-model/failover.
	savePayload, _ := json.Marshal(SmallModelFailoverPolicy{
		Enabled:             true,
		BaseCooldownMinutes: 15,
		AutoRestore:         true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBack.ID, Model: "backup-ok"},
			{ID: "fb_2", Enabled: true, ProviderID: pBack.ID, Model: "backup-429"},
			{ID: "fb_3", Enabled: true, ProviderID: pNoKey.ID, Model: "m-nokey"},
		},
	})
	rec := doAPI(http.MethodPost, "/api/ext/small-model/failover", string(savePayload))
	if rec.Code != http.StatusOK {
		t.Fatalf("save failover status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Probe chain: fb_1 healthy, fb_2 limited (Retry-After 300s), fb_3 no_key.
	probeRec := doAPI(http.MethodPost, "/api/ext/small-model/failover/probe", `{}`)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("probe failover status=%d body=%s", probeRec.Code, probeRec.Body.String())
	}
	var probeResp struct {
		Slots    []SmallModelFallbackSlotProbe `json:"slots"`
		Failover SmallModelFailoverView        `json:"failover"`
	}
	if err := json.Unmarshal(probeRec.Body.Bytes(), &probeResp); err != nil {
		t.Fatal(err)
	}
	if len(probeResp.Slots) != 3 ||
		probeResp.Slots[0].Status != "healthy" ||
		probeResp.Slots[1].Status != "limited" ||
		probeResp.Slots[2].Status != "no_key" {
		t.Fatalf("unexpected probe results: %+v", probeResp.Slots)
	}
	if !probeResp.Slots[1].CooldownEnd.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("fb_2 cooldown_end = %v, want +5m", probeResp.Slots[1].CooldownEnd)
	}

	// 3. Simulate primary takeover, then probe-primary while still 429, then recover after primary returns 200.
	rateErr := &smallModelCallError{httpStatus: 429, message: "HTTP 429", retryAfter: 5 * time.Minute}
	h.smallModel.recordTargetFailure(pPrim.ID, "primary-m", "sk-prim", "", rateErr)
	h.smallModel.recordBackupSuccess(pPrim.ID, "primary-m", smallModelCandidate{SlotID: "fb_1", Provider: pBack, Model: "backup-ok"}, rateErr, "sk-prim", "")

	ppBody, _ := json.Marshal(map[string]any{"provider_id": pPrim.ID, "model": "primary-m"})
	pp1 := doAPI(http.MethodPost, "/api/ext/small-model/failover/probe-primary", string(ppBody))
	if pp1.Code != http.StatusOK {
		t.Fatalf("probe-primary (429) status=%d body=%s", pp1.Code, pp1.Body.String())
	}
	var pp1Resp SmallModelPrimaryProbeResult
	_ = json.Unmarshal(pp1.Body.Bytes(), &pp1Resp)
	if pp1Resp.Status != "limited" || pp1Resp.Restored || len(pp1Resp.Failover.ActiveTakeovers) != 1 {
		t.Fatalf("expected still limited while primary returns 429: %+v", pp1Resp)
	}

	primaryStatus.Store(http.StatusOK)
	pp2 := doAPI(http.MethodPost, "/api/ext/small-model/failover/probe-primary", string(ppBody))
	if pp2.Code != http.StatusOK {
		t.Fatalf("probe-primary (200) status=%d body=%s", pp2.Code, pp2.Body.String())
	}
	var pp2Resp SmallModelPrimaryProbeResult
	_ = json.Unmarshal(pp2.Body.Bytes(), &pp2Resp)
	if pp2Resp.Status != "healthy" || !pp2Resp.Restored || len(pp2Resp.Failover.ActiveTakeovers) != 0 {
		t.Fatalf("expected primary restored when healthy: %+v", pp2Resp)
	}

	// Quiet activity log recorded under category "auto", kind "small_model_failover_ok".
	if sp != nil && sp.db != nil {
		page, qerr := sp.queryActivityLogs(context.Background(), ActivityLogQuery{Category: "auto", Limit: 10})
		if qerr != nil {
			t.Fatal(qerr)
		}
		found := false
		for _, item := range page.Items {
			if item.Kind == smallModelFailoverLogRestore && item.Severity == "info" && item.Surfaced == "log_only" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected quiet restore activity log, got %+v", page.Items)
		}
	}

	// 4. Uncheck "backup-429" on pBack: fb_2 becomes model_unavailable and skipped, while fb_1 stays healthy.
	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		ID: pBack.ID, Name: pBack.Name, Protocol: pBack.Protocol, BaseURL: pBack.BaseURL,
		Models: []string{"backup-ok"}, DefaultModel: "backup-ok",
	}); err != nil {
		t.Fatal(err)
	}
	getAfterUncheck := doAPI(http.MethodGet, "/api/ext/small-model/failover", "")
	var viewAfterUncheck SmallModelFailoverView
	_ = json.Unmarshal(getAfterUncheck.Body.Bytes(), &viewAfterUncheck)
	if len(viewAfterUncheck.Slots) != 3 || viewAfterUncheck.Slots[1].Status != "model_unavailable" {
		t.Fatalf("unchecked model slot should report model_unavailable: %+v", viewAfterUncheck.Slots)
	}

	// 5. Harmless model addition keeps active cooldown on pPrim, whereas rotating API key clears cooldown.
	h.smallModel.recordTargetFailure(pPrim.ID, "primary-m", "sk-prim", "", rateErr)
	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		ID: pPrim.ID, Name: pPrim.Name, Protocol: pPrim.Protocol, BaseURL: pPrim.BaseURL,
		Models: []string{"primary-m", "primary-m2"}, DefaultModel: "primary-m",
	}); err != nil {
		t.Fatal(err)
	}
	if plan := h.smallModel.resolveFailoverPlan(pPrim.ID, "primary-m", false); !plan.PrimaryCooling {
		t.Fatal("adding an extra model must not clear active cooldown")
	}
	if _, err := h.smallModel.upsertProvider(SmallModelUpsert{
		ID: pPrim.ID, Name: pPrim.Name, Protocol: pPrim.Protocol, BaseURL: pPrim.BaseURL,
		Models: []string{"primary-m", "primary-m2"}, DefaultModel: "primary-m", APIKey: "sk-prim-new",
	}); err != nil {
		t.Fatal(err)
	}
	if plan := h.smallModel.resolveFailoverPlan(pPrim.ID, "primary-m", false); plan.PrimaryCooling {
		t.Fatal("updating API key should clear stale cooldown for provider")
	}

	// 6. Delete backup provider: must report affected_failover_slots=2, keep slots as unbound, and not touch other providers.
	delRec := doAPI(http.MethodPost, "/api/ext/small-model/providers/"+pBack.ID+"/delete", `{}`)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete provider status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		Deleted               bool           `json:"deleted"`
		AffectedFailoverSlots int            `json:"affected_failover_slots"`
		FailoverRefCounts     map[string]int `json:"failover_ref_counts"`
	}
	_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
	if !delResp.Deleted || delResp.AffectedFailoverSlots != 2 {
		t.Fatalf("expected affected_failover_slots=2, got %+v", delResp)
	}

	getRec := doAPI(http.MethodGet, "/api/ext/small-model/failover", "")
	var viewAfterDel SmallModelFailoverView
	_ = json.Unmarshal(getRec.Body.Bytes(), &viewAfterDel)
	if len(viewAfterDel.Slots) != 3 || viewAfterDel.Slots[0].Status != "unbound" || viewAfterDel.Slots[1].Status != "unbound" {
		t.Fatalf("deleted provider slots should report unbound: %+v", viewAfterDel.Slots)
	}

	// 5. Manual restore with skip_probe clears takeover without hitting upstream.
	primaryStatus.Store(http.StatusInternalServerError)
	h.smallModel.recordTargetFailure(pPrim.ID, "primary-m", "sk-prim", "", errors.New("boom"))
	h.smallModel.recordTargetFailure(pPrim.ID, "primary-m", "sk-prim", "", errors.New("boom"))
	h.smallModel.recordBackupSuccess(pPrim.ID, "primary-m", smallModelCandidate{SlotID: "fb_3", Provider: pNoKey, Model: "m-nokey"}, errors.New("boom"), "sk-prim", "")
	skipBody, _ := json.Marshal(map[string]any{"provider_id": pPrim.ID, "model": "primary-m", "skip_probe": true})
	skipRec := doAPI(http.MethodPost, "/api/ext/small-model/failover/restore", string(skipBody))
	if skipRec.Code != http.StatusOK {
		t.Fatalf("restore skip_probe status=%d body=%s", skipRec.Code, skipRec.Body.String())
	}
	var skipResp SmallModelPrimaryProbeResult
	_ = json.Unmarshal(skipRec.Body.Bytes(), &skipResp)
	if !skipResp.Restored || len(skipResp.Failover.ActiveTakeovers) != 0 {
		t.Fatalf("expected skip_probe restore to clear takeover: %+v", skipResp)
	}
}

func TestSmallModelNodeRetryAfterPropagation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "240")
		http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	node := &smallModelHost{httpClient: upstream.Client()}
	in := smallModelNodeRequest{
		Method: http.MethodPost,
		URL:    upstream.URL + "/v1/chat/completions",
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(`{"model":"m1"}`),
	}
	rawIn, _ := json.Marshal(in)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, smallModelNodeHTTPPath, strings.NewReader(string(rawIn)))
	node.serveNodeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("node HTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out smallModelNodeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.StatusCode != http.StatusTooManyRequests || out.RetryAfter != "240" {
		t.Fatalf("unexpected node response: status=%d retry_after=%q", out.StatusCode, out.RetryAfter)
	}
}

// Cooldowns saved under the former ladder ran up to a day. Loading them caps
// them like any other, unless the provider named the time.
func TestSmallModelFailoverLoadCapsOldCooldowns(t *testing.T) {
	now := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		source        string
		saved, failed time.Duration // failed: how long ago
		want          time.Duration
	}{
		{"a day, just failed", "backoff_ladder", 24 * time.Hour, 10 * time.Minute, 50 * time.Minute},
		{"4h, failed 2h ago", "backoff_ladder", 4 * time.Hour, 2 * time.Hour, -time.Hour},
		{"a day, clock went back 2h", "backoff_ladder", 24 * time.Hour, -2 * time.Hour, time.Hour},
		{"30m is within the cap", "backoff_ladder", 30 * time.Minute, 10 * time.Minute, 20 * time.Minute},
		{"a day named by the provider", "retry_after", 24 * time.Hour, 10 * time.Minute, 23*time.Hour + 50*time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, h, _ := newExtTestHub(t)
			sm := h.smallModel
			sm.failoverNow = func() time.Time { return now }
			failedAt, key := now.Add(-tc.failed), smallModelTargetKey("p1", "m1")
			sm.failoverRuntime.Targets = map[string]smallModelCooldownEntry{key: {
				ProviderID: "p1", Model: "m1", FailedAt: failedAt, CooldownEnd: failedAt.Add(tc.saved),
				CooldownDuration: tc.saved, CooldownSource: tc.source, ConsecutiveCooldowns: 5,
			}}
			if err := sm.saveFailoverRuntimeLocked(); err != nil {
				t.Fatal(err)
			}
			for _, load := range []string{"first", "second"} {
				sm.loadFailoverLocked()
				if got := sm.failoverRuntime.Targets[key].CooldownEnd.Sub(now); got != tc.want {
					t.Fatalf("%s load leaves %v, want %v", load, got, tc.want)
				}
			}
		})
	}
}
