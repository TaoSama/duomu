package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

// R1 P1-1: Expired cooldown admits only ONE concurrent primary probe while
// other concurrent callers stay on backup; concurrent probe-primary calls
// coalesce into one upstream request; global probe concurrency is bounded.
func TestSmallModelFailoverR1P1_SingleFlightProbeAndConcurrencyCap(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var totalReqs atomic.Int32
	gate := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		totalReqs.Add(1)
		<-gate
		inFlight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer upstream.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m1", "m2", "m3", "m4", "m5"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	p2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"bak1"}, DefaultModel: "bak1", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "bak1"}},
	}); err != nil {
		t.Fatal(err)
	}

	// (a) 8 concurrent resolveFailoverPlan after cooldown expiry: exactly 1 gets primary, 7 route to backup.
	sm.recordTargetFailure(p1.ID, "m1", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429"})
	now = now.Add(16 * time.Minute)
	var plans [8]smallModelFailoverPlan
	var wg sync.WaitGroup
	primaryCount := atomic.Int32{}
	for i := range 8 {
		i := i
		wg.Go(func() {
			plans[i] = sm.resolveFailoverPlan(p1.ID, "m1", false)
			if len(plans[i].Candidates) > 0 && plans[i].Candidates[0].IsPrimary {
				primaryCount.Add(1)
			}
		})
	}
	wg.Wait()
	if got := primaryCount.Load(); got != 1 {
		t.Fatalf("concurrent expired-cooldown plans choosing primary = %d, want 1", got)
	}
	// Release all plans -> next plan can acquire the probe slot again.
	for i := range 8 {
		plans[i].Release()
	}
	nextPlan := sm.resolveFailoverPlan(p1.ID, "m1", false)
	defer nextPlan.Release()
	if !nextPlan.PrimaryProbeReserved || len(nextPlan.Candidates) == 0 || !nextPlan.Candidates[0].IsPrimary {
		t.Fatalf("after Release, next plan should acquire primary probe slot: %+v", nextPlan)
	}

	// (b) 8 concurrent probePrimary calls for the same target -> exactly 1 upstream HTTP request.
	totalReqs.Store(0)
	var pwg sync.WaitGroup
	for range 8 {
		pwg.Go(func() {
			res, err := sm.probePrimary(context.Background(), p1.ID, "m1", nil, false)
			if err != nil || res.Status != "healthy" {
				t.Errorf("probePrimary = (%+v, %v), want healthy", res, err)
			}
		})
	}
	// Wait until the single upstream request arrives, then release gate.
	deadline := time.Now().Add(2 * time.Second)
	for totalReqs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if got := totalReqs.Load(); got != 1 {
		close(gate)
		t.Fatalf("8 concurrent probePrimary sent %d upstream requests, want 1", got)
	}
	close(gate)
	pwg.Wait()

	// (c) Global probe concurrency cap across distinct targets (<= smallModelMaxConcurrentProbes).
	gate2 := make(chan struct{})
	var capInFlight, capMax atomic.Int32
	capServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := capInFlight.Add(1)
		for {
			prev := capMax.Load()
			if c <= prev || capMax.CompareAndSwap(prev, c) {
				break
			}
		}
		<-gate2
		capInFlight.Add(-1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer capServer.Close()

	pCap, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Cap", Protocol: smallModelProtoOpenAIChat, BaseURL: capServer.URL + "/v1",
		Models: []string{"m1", "m2", "m3", "m4", "m5"}, DefaultModel: "m1", APIKey: "sk-cap",
	})
	var cwg sync.WaitGroup
	for _, m := range []string{"m1", "m2", "m3", "m4", "m5"} {
		m := m
		cwg.Go(func() {
			_, _ = sm.probePrimary(context.Background(), pCap.ID, m, nil, false)
		})
	}
	deadline = time.Now().Add(2 * time.Second)
	for capInFlight.Load() < smallModelMaxConcurrentProbes && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	if got := capMax.Load(); got > smallModelMaxConcurrentProbes {
		close(gate2)
		t.Fatalf("global concurrent probes reached %d, want <= %d", got, smallModelMaxConcurrentProbes)
	}
	close(gate2)
	cwg.Wait()
}

// R1 P1-2: Failed probes extend cooldown for 503, 401, 404, timeout (not only 429),
// while canceled contexts and node tunnel failures do NOT cool the target.
func TestSmallModelFailoverR1P2_ProbeFailureExtendsCooldownExcludesCancelAndTunnel(t *testing.T) {
	var mode atomic.Value
	mode.Store("503")
	done := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "503":
			http.Error(w, `{"error":{"message":"unavailable"}}`, http.StatusServiceUnavailable)
		case "401":
			http.Error(w, `{"error":{"message":"invalid key"}}`, http.StatusUnauthorized)
		case "404":
			http.Error(w, `{"error":{"code":"model_not_found"}}`, http.StatusNotFound)
		case "block":
			select {
			case <-r.Context().Done():
			case <-done:
			}
		}
	}))
	defer func() {
		close(done)
		upstream.Close()
	}()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	p2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"bak"}, DefaultModel: "bak", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 503, 401, 404 probes MUST all set cooldown!
	for _, code := range []string{"503", "401", "404"} {
		sm.recordPrimarySuccess(p1.ID, "m1")
		mode.Store(code)
		res, err := sm.probePrimary(context.Background(), p1.ID, "m1", nil, false)
		if err != nil {
			t.Fatalf("probePrimary(%s): %v", code, err)
		}
		if res.CooldownEnd.IsZero() || !res.CooldownEnd.After(now) {
			t.Fatalf("probePrimary(%s) must extend cooldown, got CooldownEnd=%v", code, res.CooldownEnd)
		}
		plan := sm.resolveFailoverPlan(p1.ID, "m1", false)
		plan.Release()
		if !plan.PrimaryCooling {
			t.Fatalf("probePrimary(%s) must leave primary cooling=true", code)
		}
	}

	// Timeout probe MUST extend cooldown.
	sm.recordPrimarySuccess(p1.ID, "m1")
	mode.Store("block")
	toCtx, toCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer toCancel()
	resTO, err := sm.probePrimary(toCtx, p1.ID, "m1", nil, false)
	if err != nil {
		t.Fatalf("probePrimary(timeout): %v", err)
	}
	if resTO.CooldownEnd.IsZero() {
		t.Fatalf("probePrimary(timeout) must extend cooldown, got %+v", resTO)
	}

	// Explicit context cancellation MUST NOT cool target.
	sm.recordPrimarySuccess(p1.ID, "m1")
	cancelCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	resCancel, err := sm.probePrimary(cancelCtx, p1.ID, "m1", nil, false)
	if err != nil {
		t.Fatalf("probePrimary(cancel): %v", err)
	}
	if !resCancel.CooldownEnd.IsZero() {
		t.Fatalf("canceled probe must NOT set cooldown, got %+v", resCancel)
	}
	planAfterCancel := sm.resolveFailoverPlan(p1.ID, "m1", false)
	planAfterCancel.Release()
	if planAfterCancel.PrimaryCooling {
		t.Fatal("canceled probe must leave primary cooling=false")
	}

	// Node tunnel failure (offline machine) MUST NOT cool target.
	sm.recordPrimarySuccess(p1.ID, "m1")
	offlineMachine := "offline-box"
	resTunnel, err := sm.probePrimary(context.Background(), p1.ID, "m1", &offlineMachine, false)
	if err != nil {
		t.Fatalf("probePrimary(tunnel): %v", err)
	}
	if !resTunnel.CooldownEnd.IsZero() {
		t.Fatalf("node tunnel failure must NOT set cooldown, got %+v", resTunnel)
	}
}

// R1 P1-3: Huge Retry-After saturates to 24h without int64 multiplication
// overflow; backward wall-clock jump re-bounds cooldown to original duration.
func TestSmallModelFailoverR1P3_RetryAfterOverflowAndClockRollback(t *testing.T) {
	now := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)

	// 18446744074 * 1e9 overflows int64 to ~290ms if multiplied before clamping.
	for _, raw := range []string{"18446744074", "999999999999999999999999"} {
		d, ok := parseSmallModelRetryAfter(raw, now)
		if !ok || d != 24*time.Hour {
			t.Fatalf("parseSmallModelRetryAfter(%q) = (%v, %v), want (24h, true)", raw, d, ok)
		}
	}

	// Persist a 15m cooldown at T, then roll clock back 48h and reload/read view.
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	sm.failoverNow = func() time.Time { return now }
	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p1.example/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	p2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p2.example/v1",
		Models: []string{"m2"}, DefaultModel: "m2", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "m2"}},
	}); err != nil {
		t.Fatal(err)
	}
	sm.recordTargetFailure(p1.ID, "m1", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429"})

	// Roll clock back 48 hours and reload host.
	rolledBack := now.Add(-48 * time.Hour)
	reloaded := &smallModelHost{
		h:           h,
		httpClient:  &http.Client{},
		classifyTO:  smallModelClassifyTimeout,
		failoverNow: func() time.Time { return rolledBack },
	}
	reloaded.mu.Lock()
	reloaded.loadLocked()
	reloaded.mu.Unlock()

	key := smallModelTargetKey(p1.ID, "m1")
	entry := reloaded.failoverRuntime.Targets[key]
	remaining := entry.CooldownEnd.Sub(rolledBack)
	if remaining != 15*time.Minute {
		t.Fatalf("after 48h clock rollback, remaining cooldown = %v, want 15m", remaining)
	}
	// Verify re-bounded cooldown was persisted to KV as well.
	reloaded2 := &smallModelHost{
		h:           h,
		httpClient:  &http.Client{},
		classifyTO:  smallModelClassifyTimeout,
		failoverNow: func() time.Time { return rolledBack },
	}
	reloaded2.mu.Lock()
	reloaded2.loadLocked()
	reloaded2.mu.Unlock()
	if rem2 := reloaded2.failoverRuntime.Targets[key].CooldownEnd.Sub(rolledBack); rem2 != 15*time.Minute {
		t.Fatalf("persisted re-bounded cooldown = %v, want 15m", rem2)
	}
}

// R1 P1-4: Concurrent saves from two devices detect stale version and return
// HTTP 409 Conflict instead of silently overwriting newer settings.
func TestSmallModelFailoverR1P4_OptimisticVersionConflict409(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	enableSmallModelForTest(t, h)

	p1, _ := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p1.example/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	mux := http.NewServeMux()
	s.extRoutes(mux)
	bCode, _ := s.auths.newCode("browser")
	_, bToken, _ := s.auths.redeem(bCode, "browser", "Chrome", "linux")

	doAPI := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Device A and Device B both read initial version 0.
	var viewA, viewB SmallModelFailoverView
	_ = json.Unmarshal(doAPI(http.MethodGet, "/api/ext/small-model/failover", "").Body.Bytes(), &viewA)
	_ = json.Unmarshal(doAPI(http.MethodGet, "/api/ext/small-model/failover", "").Body.Bytes(), &viewB)

	// Device A updates cooldown to 45m -> succeeds, bumps version to 1.
	polA := viewA.Policy
	polA.Enabled = true
	polA.BaseCooldownMinutes = 45
	rawA, _ := json.Marshal(polA)
	recA := doAPI(http.MethodPost, "/api/ext/small-model/failover", string(rawA))
	if recA.Code != http.StatusOK {
		t.Fatalf("Device A save = %d, want 200: %s", recA.Code, recA.Body.String())
	}

	// Device B tries to save with stale version 0 (still 15m + adding slot) -> MUST get 409!
	polB := viewB.Policy
	polB.Enabled = true
	polB.Chain = []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p1.ID, Model: "m1"}}
	rawB, _ := json.Marshal(polB)
	recB := doAPI(http.MethodPost, "/api/ext/small-model/failover", string(rawB))
	if recB.Code != http.StatusConflict {
		t.Fatalf("Device B stale save = %d, want 409 Conflict: %s", recB.Code, recB.Body.String())
	}
	// Stored policy must still have Device A's 45m setting.
	if got := h.smallModel.failoverPolicySnapshot(); got.BaseCooldownMinutes != 45 || got.Version != 1 {
		t.Fatalf("Device A setting overwritten: %+v", got)
	}
}

// R1 P1-5: Replacing an active takeover slot's target (same slot ID, b -> c)
// clears the stale takeover so c is NOT falsely marked active and manual mode
// does not keep skipping the primary.
func TestSmallModelFailoverR1P5_ReplacingActiveSlotClearsStaleTakeover(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 17, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pA, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "A", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://a.example/v1",
		Models: []string{"ma"}, DefaultModel: "ma", APIKey: "sk-a",
	})
	pB, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://b.example/v1",
		Models: []string{"mb"}, DefaultModel: "mb", APIKey: "sk-b",
	})
	pC, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "C", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://c.example/v1",
		Models: []string{"mc"}, DefaultModel: "mc", APIKey: "sk-c",
	})

	saved, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: false,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pB.ID, Model: "mb"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Primary A enters cooldown and is taken over by slot fb_1 (B/mb).
	rateErr := &smallModelCallError{httpStatus: 429, message: "HTTP 429"}
	sm.recordTargetFailure(pA.ID, "ma", "sk-a", "", rateErr)
	sm.recordBackupSuccess(pA.ID, "ma", smallModelCandidate{SlotID: "fb_1", Provider: pB, Model: "mb"}, rateErr, "sk-a", "")

	// Replace fb_1 in place from B/mb to C/mc.
	saved.Chain[0] = SmallModelFallbackSlot{ID: "fb_1", Enabled: true, ProviderID: pC.ID, Model: "mc"}
	if _, err := sm.saveFailoverPolicy(saved); err != nil {
		t.Fatal(err)
	}

	view := sm.failoverView()
	if len(view.ActiveTakeovers) != 0 {
		t.Fatalf("stale takeover for B must be cleared after fb_1 changed to C: %+v", view.ActiveTakeovers)
	}
	if len(view.Slots) != 1 || view.Slots[0].Status == "active" {
		t.Fatalf("replaced slot C must NOT be marked active: %+v", view.Slots)
	}

	// After cooldown expires in manual mode, Primary A must NOT remain stuck skipped!
	now = now.Add(20 * time.Minute)
	plan := sm.resolveFailoverPlan(pA.ID, "ma", false)
	defer plan.Release()
	if plan.PrimaryManual || len(plan.Candidates) == 0 || !plan.Candidates[0].IsPrimary {
		t.Fatalf("manual mode must not stay stuck skipping primary after takeover slot replaced: %+v", plan)
	}
}

// R1 P1-6: HA DB swap (extHost.reloadFromDB) reloads small-model providers,
// failover policy, and runtime cooldowns from the newly installed database.
func TestSmallModelFailoverR1P6_ReloadFromDBAfterSwap(t *testing.T) {
	sp1, h, _ := newExtTestHub(t)
	sp2, h2, _ := newExtTestHub(t)
	_ = sp1

	// Write enabled 45m policy + provider into DB #2.
	p2, err := h2.smallModel.upsertProvider(SmallModelUpsert{
		Name: "SnapshotProv", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://snap.example/v1",
		Models: []string{"m-snap"}, DefaultModel: "m-snap", APIKey: "sk-snap",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h2.smallModel.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 45, AutoRestore: false,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "m-snap"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Before DB swap, h has default disabled 15m policy.
	if before := h.smallModel.failoverPolicySnapshot(); before.Enabled || before.BaseCooldownMinutes != 15 {
		t.Fatalf("unexpected pre-swap policy: %+v", before)
	}

	// Simulate HA snapshot install swapping DB to sp2.
	h.reloadFromDB(sp2)

	after := h.smallModel.failoverPolicySnapshot()
	if !after.Enabled || after.BaseCooldownMinutes != 45 || after.AutoRestore || len(after.Chain) != 1 || after.Chain[0].Model != "m-snap" {
		t.Fatalf("reloadFromDB did not reload failover policy: %+v", after)
	}
	provs := h.smallModel.listProviders()
	if len(provs) != 1 || provs[0].ID != p2.ID {
		t.Fatalf("reloadFromDB did not reload providers: %+v", provs)
	}
}

// R1 P1-7: Rotating API key while an old probe is in-flight prevents BOTH:
// (a) old key's 429 from cooling the new key, and
// (b) old key's 200 OK from clearing the new key's fresh cooldown.
func TestSmallModelFailoverR1P7_InFlightOldKeyCannotMutateNewKey(t *testing.T) {
	oldStarted := make(chan struct{}, 2)
	oldRelease := make(chan struct{})
	var oldReturnCode atomic.Int32
	oldReturnCode.Store(http.StatusTooManyRequests)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "Bearer sk-old" {
			oldStarted <- struct{}{}
			<-oldRelease
			code := int(oldReturnCode.Load())
			if code != http.StatusOK {
				http.Error(w, `{"error":{"message":"old key limited"}}`, code)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
			})
			return
		}
		http.Error(w, `{"error":{"message":"new key limited"}}`, http.StatusTooManyRequests)
	}))
	defer upstream.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-old",
	})
	p2, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m2"}, DefaultModel: "m2", APIKey: "sk-2",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "m2"}},
	}); err != nil {
		t.Fatal(err)
	}

	// (a) Old key 429 in-flight -> rotate to sk-new -> release old 429 -> new key MUST NOT be cooled!
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		_, _ = sm.probePrimary(context.Background(), p1.ID, "m1", nil, false)
	}()
	<-oldStarted
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: p1.ID, Name: p1.Name, Protocol: p1.Protocol, BaseURL: p1.BaseURL,
		Models: p1.Models, DefaultModel: p1.DefaultModel, APIKey: "sk-new",
	}); err != nil {
		t.Fatal(err)
	}
	close(oldRelease)
	<-doneA
	planA := sm.resolveFailoverPlan(p1.ID, "m1", false)
	planA.Release()
	if planA.PrimaryCooling {
		t.Fatal("stale 429 from old API key must NOT cool new API key")
	}

	// (b) Reverse direction: old key 200 OK in-flight -> rotate to sk-new2 -> new key enters cooldown ->
	// release old 200 OK -> MUST NOT clear new key's cooldown!
	oldRelease = make(chan struct{})
	oldReturnCode.Store(http.StatusOK)
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: p1.ID, Name: p1.Name, Protocol: p1.Protocol, BaseURL: p1.BaseURL,
		Models: p1.Models, DefaultModel: p1.DefaultModel, APIKey: "sk-old",
	}); err != nil {
		t.Fatal(err)
	}
	var oldRes SmallModelPrimaryProbeResult
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		oldRes, _ = sm.probePrimary(context.Background(), p1.ID, "m1", nil, false)
	}()
	<-oldStarted
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: p1.ID, Name: p1.Name, Protocol: p1.Protocol, BaseURL: p1.BaseURL,
		Models: p1.Models, DefaultModel: p1.DefaultModel, APIKey: "sk-new2",
	}); err != nil {
		t.Fatal(err)
	}
	// New key hits 429 and enters cooldown.
	sm.recordTargetFailure(p1.ID, "m1", "sk-new2", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429"})
	close(oldRelease)
	<-doneB
	if oldRes.Restored {
		t.Fatalf("stale 200 OK from old key must NOT report restored=true: %+v", oldRes)
	}
	planB := sm.resolveFailoverPlan(p1.ID, "m1", false)
	planB.Release()
	if !planB.PrimaryCooling {
		t.Fatal("stale 200 OK from old API key must NOT clear new API key's cooldown")
	}
}

// R1 P1-8: skip_probe=true on /restore validates provider, key, and model
// binding instead of reporting healthy/restored for deleted or invalid targets.
func TestSmallModelFailoverR1P8_SkipProbeValidatesTargetBinding(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel

	pNoKey, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "NoKey", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://nk.example/v1",
		Models: []string{"m1"}, DefaultModel: "m1",
	})
	pValid, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Valid", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://v.example/v1",
		Models: []string{"m-checked"}, DefaultModel: "m-checked", APIKey: "sk-v",
	})

	// Deleted / nonexistent provider -> unbound, restored=false.
	resDel, err := sm.probePrimary(context.Background(), "prov_deleted", "m1", nil, true)
	if err != nil || resDel.Status != "unbound" || resDel.Restored {
		t.Fatalf("skip_probe on deleted provider = (%+v, %v), want unbound/restored=false", resDel, err)
	}

	// Provider without API key -> no_key, restored=false.
	resNoKey, err := sm.probePrimary(context.Background(), pNoKey.ID, "m1", nil, true)
	if err != nil || resNoKey.Status != "no_key" || resNoKey.Restored {
		t.Fatalf("skip_probe on no-key provider = (%+v, %v), want no_key/restored=false", resNoKey, err)
	}

	// Unchecked model -> model_unavailable, restored=false.
	resUnchecked, err := sm.probePrimary(context.Background(), pValid.ID, "m-unchecked", nil, true)
	if err != nil || resUnchecked.Status != "model_unavailable" || resUnchecked.Restored {
		t.Fatalf("skip_probe on unchecked model = (%+v, %v), want model_unavailable/restored=false", resUnchecked, err)
	}

	// Valid bound provider + key + checked model -> healthy, restored=true.
	resOK, err := sm.probePrimary(context.Background(), pValid.ID, "m-checked", nil, true)
	if err != nil || resOK.Status != "healthy" || !resOK.Restored {
		t.Fatalf("skip_probe on valid target = (%+v, %v), want healthy/restored=true", resOK, err)
	}
}

// R2 P0: Concurrent probeTargetSingleflight (with unconfigured larkx so
// defaultMachine() queries sp.routerOn() -> sp.mu) and real inbox ingest
// (h.fileIncoming -> sp.mu -> store.mu -> sp.semanticGatesLocked -> sm.hasProvider -> sm.mu)
// MUST NEVER deadlock under -race.
func TestSmallModelFailoverR2P0_ProbeConcurrentWithRealInboxIngestNoDeadlock(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer upstream.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel

	p1, err := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Register a real v7 semantic watch rule (without semanticHook override) so
	// h.fileIncoming -> sp.semanticGatesLocked calls sm.hasProvider(p1.ID) while
	// holding sp.mu + store.mu.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: "rule", Name: "DeadlockCheckRule", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id":   p1.ID,
			"model":         "m1",
			"filter_prompt": "match",
			"llm_prompt":    "reply",
			"reply_mode":    "approval",
		},
	}); err != nil {
		t.Fatal(err)
	}

	manifest := fakeManifest(larkxID, "archive")
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		// Goroutine group A: real inbox ingest path (sp.mu -> store.mu -> sm.mu).
		for g := range 3 {
			g := g
			wg.Go(func() {
				for i := range 35 {
					_, _, _ = h.fileIncoming(manifest, incomingMsg{
						ID:       fmt.Sprintf("msg_%d_%d", g, i),
						Chat:     fmt.Sprintf("dm_%d", g),
						ChatKind: "dm",
						Sender:   "user_1",
						Text:     "hello",
						At:       time.Now(),
					})
				}
			})
		}
		// Goroutine group B: probeTargetSingleflight with machine=nil (unconfigured larkx -> defaultMachine -> sp.routerOn -> sp.mu).
		for range 3 {
			wg.Go(func() {
				for range 35 {
					res := sm.probeTargetSingleflight(context.Background(), p1.ID, "m1", nil)
					if res.status != "healthy" {
						t.Errorf("probe status = %q, want healthy", res.status)
					}
				}
			})
		}
		wg.Wait()
		sp.semanticWg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("deadlock detected between probeTargetSingleflight and real h.fileIncoming")
	}
}

// R2 P1-2: After reloadFromDB(), calling Release() on an old pre-reload
// failoverPlan MUST NOT delete a newly acquired post-reload primary probe slot.
func TestSmallModelFailoverR2P1_StaleReleaseAfterReloadDoesNotDropNewProbeSlot(t *testing.T) {
	sp1, h, _ := newExtTestHub(t)
	_, h2, _ := newExtTestHub(t)
	_ = sp1

	now := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	setup := func(target *smallModelHost) (SmallModelProvider, SmallModelProvider) {
		target.failoverNow = func() time.Time { return now }
		p1, err := target.upsertProvider(SmallModelUpsert{
			ID: "prov_p1", Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p1.example/v1",
			Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		p2, err := target.upsertProvider(SmallModelUpsert{
			ID: "prov_p2", Name: "P2", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p2.example/v1",
			Models: []string{"m2"}, DefaultModel: "m2", APIKey: "sk-2",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := target.saveFailoverPolicy(SmallModelFailoverPolicy{
			Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
			Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: p2.ID, Model: "m2"}},
		}); err != nil {
			t.Fatal(err)
		}
		target.recordTargetFailure(p1.ID, "m1", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "HTTP 429"})
		return p1, p2
	}

	p1, _ := setup(h.smallModel)
	setup(h2.smallModel)

	// Advance past cooldown so primary probe slot is reservable in both DBs.
	now = now.Add(20 * time.Minute)
	h.smallModel.failoverNow = func() time.Time { return now }

	// Step 1: Acquire old probe reservation before reloadFromDB.
	oldPlan := h.smallModel.resolveFailoverPlan(p1.ID, "m1", false)
	if !oldPlan.PrimaryProbeReserved {
		t.Fatal("expected oldPlan to reserve primary probe slot")
	}

	// Step 2: Simulate HA DB swap reload.
	h.reloadFromDB(h2.sp)

	// Step 3: Acquire new probe reservation after reload.
	newPlan := h.smallModel.resolveFailoverPlan(p1.ID, "m1", false)
	defer newPlan.Release()
	if !newPlan.PrimaryProbeReserved {
		t.Fatal("expected newPlan after reloadFromDB to reserve primary probe slot")
	}

	// Step 4: Old pre-reload plan releases -> MUST NOT drop newPlan's probe slot!
	oldPlan.Release()

	// Step 5: A third caller MUST still see PrimaryProbeBusy == true.
	thirdPlan := h.smallModel.resolveFailoverPlan(p1.ID, "m1", false)
	defer thirdPlan.Release()
	if !thirdPlan.PrimaryProbeBusy || thirdPlan.PrimaryProbeReserved {
		t.Fatalf("stale Release dropped post-reload probe slot: thirdPlan=(busy=%v reserved=%v)",
			thirdPlan.PrimaryProbeBusy, thirdPlan.PrimaryProbeReserved)
	}
}

// R2 P1-3: Rotating API keys while an old backup call is in-flight MUST prevent
// the stale backup success from writing an active takeover (which would trap
// manual-restore mode on backup).
func TestSmallModelFailoverR2P1_StaleBackupSuccessAfterKeyRotationDoesNotEnterTakeover(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 22, 10, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p.example/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-prim-old",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://b.example/v1",
		Models: []string{"m-bak"}, DefaultModel: "m-bak", APIKey: "sk-bak-old",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: false, // manual restore mode
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "m-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Plan captured under old primary/backup keys.
	plan := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	defer plan.Release()
	if len(plan.Candidates) < 2 {
		t.Fatalf("expected primary + backup candidates, got %d", len(plan.Candidates))
	}
	staleBakCand := plan.Candidates[1]

	// User rotates PRIMARY API key while the old backup call is still in-flight.
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: pPrim.ID, Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://p.example/v1",
		Models: []string{"m-prim"}, DefaultModel: "m-prim", APIKey: "sk-prim-new",
	}); err != nil {
		t.Fatal(err)
	}

	// Stale backup call completes and tries to record takeover -> MUST be rejected!
	switched := sm.recordBackupSuccess(pPrim.ID, "m-prim", staleBakCand, &smallModelCallError{httpStatus: 401, message: "old key"}, "sk-prim-old", "")
	if switched {
		t.Fatal("stale backup success after primary key rotation must NOT record takeover")
	}
	if view := sm.failoverView(); len(view.ActiveTakeovers) != 0 {
		t.Fatalf("expected 0 active takeovers after stale backup success, got %+v", view.ActiveTakeovers)
	}
	nextPlan := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	defer nextPlan.Release()
	if nextPlan.PrimaryManual || len(nextPlan.Candidates) == 0 || !nextPlan.Candidates[0].IsPrimary {
		t.Fatalf("manual mode got stuck on backup after primary key rotation: %+v", nextPlan)
	}

	// Also verify rotating BACKUP API key rejects stale backup takeover.
	plan2 := sm.resolveFailoverPlan(pPrim.ID, "m-prim", false)
	defer plan2.Release()
	staleBakCand2 := plan2.Candidates[1]
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: pBak.ID, Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: "https://b.example/v1",
		Models: []string{"m-bak"}, DefaultModel: "m-bak", APIKey: "sk-bak-new",
	}); err != nil {
		t.Fatal(err)
	}
	if sm.recordBackupSuccess(pPrim.ID, "m-prim", staleBakCand2, &smallModelCallError{httpStatus: 503, message: "err"}, "sk-prim-new", "") {
		t.Fatal("stale backup success after backup key rotation must NOT record takeover")
	}
	if view := sm.failoverView(); len(view.ActiveTakeovers) != 0 {
		t.Fatalf("expected 0 active takeovers after backup key rotation, got %+v", view.ActiveTakeovers)
	}
}

// R2 extra: Canceling the leader caller of a coalesced singleflight probe MUST
// NOT abort a healthy second caller waiting on the same probe.
func TestSmallModelFailoverR2_LeaderCancelDoesNotAbortCoalescedWaiter(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
			})
		case <-r.Context().Done():
		}
	}))
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		upstream.Close()
	}()

	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	p1, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1",
	})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan smallModelProbeOutcome, 1)
	go func() {
		leaderDone <- sm.probeTargetSingleflight(leaderCtx, p1.ID, "m1", nil)
	}()
	<-entered

	waiterDone := make(chan smallModelProbeOutcome, 1)
	go func() {
		waiterDone <- sm.probeTargetSingleflight(context.Background(), p1.ID, "m1", nil)
	}()
	time.Sleep(30 * time.Millisecond)

	// Cancel leader while waiter is still waiting on the coalesced flight.
	cancelLeader()
	leaderRes := <-leaderDone
	if !errors.Is(leaderRes.err, context.Canceled) {
		t.Fatalf("canceled leader expected context.Canceled, got %+v", leaderRes)
	}

	// Release upstream -> waiter MUST still receive healthy result!
	close(release)
	waiterRes := <-waiterDone
	if waiterRes.status != "healthy" {
		t.Fatalf("coalesced waiter aborted by leader cancel: got %+v, want healthy", waiterRes)
	}
}

// R2 P1-4 (queued probe stale-key window): When all 3 probe semaphore slots are
// busy and a 4th probe is queued waiting for a slot, rotating the 4th provider's
// API key before a slot frees MUST cancel the queued probe without sending the
// old API key to upstream.
func TestSmallModelFailoverR2P1_QueuedProbeRechecksEpochBeforeSending(t *testing.T) {
	var oldKeySent atomic.Int32
	blockerEntered := make(chan struct{}, 3)
	blockerRelease := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth == "Bearer sk-queued-old" {
			oldKeySent.Add(1)
		}
		if strings.HasPrefix(auth, "Bearer sk-block-") {
			blockerEntered <- struct{}{}
			select {
			case <-blockerRelease:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "OK"}}},
		})
	}))
	defer func() {
		select {
		case <-blockerRelease:
		default:
			close(blockerRelease)
		}
		upstream.Close()
	}()

	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	var blockers []SmallModelProvider
	for i := range smallModelMaxConcurrentProbes {
		p, err := sm.upsertProvider(SmallModelUpsert{
			Name: fmt.Sprintf("Block%d", i), Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
			Models: []string{"m-b"}, DefaultModel: "m-b", APIKey: fmt.Sprintf("sk-block-%d", i),
		})
		if err != nil {
			t.Fatal(err)
		}
		blockers = append(blockers, p)
	}
	pTarget, err := sm.upsertProvider(SmallModelUpsert{
		Name: "QueuedTarget", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m-q"}, DefaultModel: "m-q", APIKey: "sk-queued-old",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fill all 3 global probe slots.
	var blockerWG sync.WaitGroup
	for _, p := range blockers {
		p := p
		blockerWG.Go(func() {
			_ = sm.probeTargetSingleflight(context.Background(), p.ID, "m-b", nil)
		})
	}
	for range smallModelMaxConcurrentProbes {
		<-blockerEntered
	}

	// Queue the 4th probe while holding old key; wait briefly so it enters the sem wait.
	queuedDone := make(chan smallModelProbeOutcome, 1)
	go func() {
		queuedDone <- sm.probeTargetSingleflight(context.Background(), pTarget.ID, "m-q", nil)
	}()
	time.Sleep(40 * time.Millisecond)

	// Rotate pTarget's API key BEFORE freeing semaphore slots.
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: pTarget.ID, Name: "QueuedTarget", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1",
		Models: []string{"m-q"}, DefaultModel: "m-q", APIKey: "sk-queued-new",
	}); err != nil {
		t.Fatal(err)
	}

	// Release semaphore slots; queued probe must detect epoch change and abort WITHOUT sending old key.
	close(blockerRelease)
	queuedRes := <-queuedDone
	blockerWG.Wait()

	if oldKeySent.Load() != 0 {
		t.Fatalf("queued probe sent old rotated API key %d times, want 0", oldKeySent.Load())
	}
	if !errors.Is(queuedRes.err, context.Canceled) {
		t.Fatalf("queued stale probe expected context.Canceled, got %+v", queuedRes)
	}
}
