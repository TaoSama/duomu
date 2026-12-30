package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKBModelFailoverLocalAndRecoveryBudget(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var primaryMode atomic.Value // "429" | "bad_json" | "ok"
	var backupMode atomic.Value  // "ok" | "500"
	primaryMode.Store("429")
	backupMode.Store("ok")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		mu.Lock()
		calls = append(calls, model)
		mu.Unlock()

		switch model {
		case "kb-prim":
			switch primaryMode.Load().(string) {
			case "429":
				w.Header().Set("Retry-After", "120")
				http.Error(w, `{"error":{"message":"rate limited"}}`, http.StatusTooManyRequests)
			case "bad_json":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": "definitely not json"}}},
				})
			case "ok":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]any{"content": `{"source":"primary"}`}}},
				})
			}
		case "kb-bak1":
			if backupMode.Load().(string) == "500" {
				http.Error(w, `{"error":{"message":"backup down"}}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"source":"backup1"}`}}},
			})
		}
	}))
	defer mock.Close()

	sp, h, home := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	if sp.kb == nil {
		kb, kerr := openKBEngine(sp.db, newKBStore(home), nil)
		if kerr != nil {
			t.Fatal(kerr)
		}
		sp.kb = kb
	}
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 17, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "KBPrim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "KBBak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-bak1"}, DefaultModel: "kb-bak1", APIKey: "sk-bak",
	})

	settings := kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	exec := &kbSmallModelExecutor{host: sm, settingsFn: func() kbSettings { return settings }}

	reset := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), calls...)
		calls = nil
		return out
	}

	// 1. Disabled failover -> single call to primary, returns error.
	if _, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatal("disabled failover must fail on 429 primary")
	}
	if got := reset(); len(got) != 1 || got[0] != "kb-prim" {
		t.Fatalf("disabled failover calls = %v, want [kb-prim]", got)
	}

	// 2. Enable failover -> primary 429 fails over to backup1, quiet activity log, 0 alerts!
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_self", Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
			{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak1"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw) != `{"source":"backup1"}` {
		t.Fatalf("429 failover = (%s, %v), want backup1", string(raw), err)
	}
	if got := reset(); len(got) != 2 || got[0] != "kb-prim" || got[1] != "kb-bak1" {
		t.Fatalf("429 failover calls = %v, want [kb-prim kb-bak1] (self skipped)", got)
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) != 0 {
		t.Fatalf("backup takeover must NOT raise alert, got %+v", alerts)
	}

	// 3. Invalid JSON on primary -> fails over to backup1!
	sm.recordPrimarySuccess(pPrim.ID, "kb-prim")
	primaryMode.Store("bad_json")
	raw, err = exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw) != `{"source":"backup1"}` {
		t.Fatalf("bad_json failover = (%s, %v), want backup1", string(raw), err)
	}
	reset()

	// 4. Recovery budget metering: budget=1 stops after primary POST without calling backup; budget=2 meters both!
	sm.recordPrimarySuccess(pPrim.ID, "kb-prim")
	primaryMode.Store("429")
	meter, err := openKBRecoveryMeter(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := meter.configure(context.Background(), &kbRecoveryBudget{ID: "rec-1", Limit: 1}); err != nil {
		t.Fatal(err)
	}
	ownerModel := &kbOwnerModel{recovery: meter, hub: sm, client: sm, provider: pPrim, key: "sk-prim"}
	meteredExec := &kbSmallModelExecutor{host: ownerModel, settingsFn: func() kbSettings { return settings }}
	if _, err := meteredExec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatal("expected budget-exhausted stop when limit=1 and primary fails")
	}
	if got := reset(); len(got) != 1 || got[0] != "kb-prim" {
		t.Fatalf("limit=1 must stop after 1st POST, got calls=%v", got)
	}
	if b := meter.active(); b == nil || b.Used != 1 {
		t.Fatalf("meter.Used = %+v, want 1", b)
	}

	// Raise budget to 3 -> next call (primary is cooling) uses 1 slot for backup1 -> Used == 2!
	if err := meter.configure(context.Background(), &kbRecoveryBudget{ID: "rec-1", Limit: 3}); err != nil {
		t.Fatal(err)
	}
	raw, err = meteredExec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw) != `{"source":"backup1"}` {
		t.Fatalf("metered backup call = (%s, %v)", string(raw), err)
	}
	if b := meter.active(); b == nil || b.Used != 2 {
		t.Fatalf("meter.Used = %+v, want 2", b)
	}
	reset()

	// 5. All channels fail -> raises small_model_fail alert!
	sm.recordPrimarySuccess(pPrim.ID, "kb-prim")
	backupMode.Store("500")
	for range smallModelAlertConsecutiveFailures {
		if _, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
			t.Fatal("expected error when both primary and backup fail")
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) == 0 {
		t.Fatal("expected small_model_fail alert when all KB channels fail")
	}
}

func TestKBRemoteOwnerFailoverSyncAndEventRelay(t *testing.T) {
	var primaryMode atomic.Value
	primaryMode.Store("402")

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" && primaryMode.Load().(string) == "402" {
			http.Error(w, `{"error":{"message":"insufficient balance"}}`, http.StatusPaymentRequired)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":true,"model":"` + model + `"}`}}},
		})
	}))
	defer mock.Close()

	sp, h, home := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	if sp.kb == nil {
		kb, kerr := openKBEngine(sp.db, newKBStore(home), nil)
		if kerr != nil {
			t.Fatal(kerr)
		}
		sp.kb = kb
	}
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "RemotePrim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-rprim",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "RemoteBak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-rbak",
	})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Build Hub placement config and verify FallbackPolicy/Providers/Keys are attached.
	sp.kb.mu.Lock()
	sp.kb.settings = kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	sp.kb.mu.Unlock()
	placement := &kbPlacement{host: sp.s}
	cfg := placement.configuration(1)
	if cfg.FallbackPolicy == nil || !cfg.FallbackPolicy.Enabled || len(cfg.FallbackProviders) != 1 || cfg.FallbackKeys[pBak.ID] != "sk-rbak" {
		t.Fatalf("expected failover config synced in kbOwnerConfig: %+v", cfg)
	}

	// Activate remote KB owner runtime (o.host == nil) with cfg.
	remoteOwner, _ := makeKBActiveRuntime(t, 1)
	defer remoteOwner.pause()
	if _, err := remoteOwner.activate(context.Background(), cfg, false); err != nil {
		t.Fatalf("remote activate: %v", err)
	}
	remoteOwner.model.client.failoverNow = func() time.Time { return now }

	// Remote CompleteJSON fails over from 402 primary to backup and queues a switch event.
	raw, err := remoteOwner.engine.executor.CompleteJSON(context.Background(), kbModelRequest{
		Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64,
	})
	if err != nil || string(raw) != `{"ok":true,"model":"kb-bak"}` {
		t.Fatalf("remote CompleteJSON failover = (%s, %v)", string(raw), err)
	}

	view, err := remoteOwner.activate(context.Background(), cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.FailoverEvents) != 1 || view.FailoverEvents[0].Kind != "switch" || view.FailoverEvents[0].BackupModel != "kb-bak" {
		t.Fatalf("expected 1 remote switch event, got %+v", view.FailoverEvents)
	}

	// Hub processes remote failover events idempotently (calling twice must only log once & mirror takeover!).
	placement.observeRemoteModelOutcomes(view)
	placement.observeRemoteModelOutcomes(view)
	hubView := sm.failoverView()
	if len(hubView.ActiveTakeovers) != 1 || hubView.ActiveTakeovers[0].PrimaryProviderID != pPrim.ID || hubView.ActiveTakeovers[0].BackupModel != "kb-bak" {
		t.Fatalf("hub failoverView should mirror remote KB takeover: %+v", hubView.ActiveTakeovers)
	}

	// Ack clears queued remote failover events.
	cfgAck := placement.configuration(1)
	ackedView, err := remoteOwner.activate(context.Background(), cfgAck, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(ackedView.FailoverEvents) != 0 {
		t.Fatalf("expected acked FailoverEvents to be empty, got %+v", ackedView.FailoverEvents)
	}

	// Advance past 15m cooldown, restore primary on remote -> queues restore event -> Hub clears takeover!
	now = now.Add(16 * time.Minute)
	primaryMode.Store("ok")
	raw, err = remoteOwner.engine.executor.CompleteJSON(context.Background(), kbModelRequest{
		Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64,
	})
	if err != nil || string(raw) != `{"ok":true,"model":"kb-prim"}` {
		t.Fatalf("remote restore CompleteJSON = (%s, %v)", string(raw), err)
	}
	recView, err := remoteOwner.activate(context.Background(), cfgAck, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(recView.FailoverEvents) != 1 || recView.FailoverEvents[0].Kind != "restore" {
		t.Fatalf("expected remote restore event, got %+v", recView.FailoverEvents)
	}
	placement.observeRemoteModelOutcomes(recView)
	if hv := sm.failoverView(); len(hv.ActiveTakeovers) != 0 {
		t.Fatalf("hub takeover should clear after remote restore: %+v", hv.ActiveTakeovers)
	}

	// Pause remote owner: in-memory fallback keys must be wiped.
	remoteOwner.pause()
	if len(remoteOwner.model.client.memSecrets) != 0 || len(remoteOwner.model.fbKeys) != 0 {
		t.Fatal("pause must wipe in-memory fallback keys on remote KB owner")
	}
}

func TestKBModelFailoverSafetyEdgesAndNoBodyLeak(t *testing.T) {
	const secretBody = "KB-SECRET-CONTENT-998811"
	var mode atomic.Int32 // 1=503 echo secret, 2=422 param err, 3=prim503+bakOK, 4=allOK
	var primCalls, bakCalls atomic.Int32

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" {
			primCalls.Add(1)
			switch mode.Load() {
			case 1, 3:
				http.Error(w, `{"error":{"message":"echo `+secretBody+`"}}`, http.StatusServiceUnavailable)
				return
			case 2:
				http.Error(w, `{"error":{"message":"invalid parameter"}}`, http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"prim"}`}}},
			})
			return
		}
		bakCalls.Add(1)
		if mode.Load() == 1 {
			http.Error(w, `{"error":{"message":"bak echo `+secretBody+`"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"bak"}`}}},
		})
	}))
	defer mock.Close()

	sp, h, home := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	if sp.kb == nil {
		kb, kerr := openKBEngine(sp.db, newKBStore(home), nil)
		if kerr != nil {
			t.Fatal(kerr)
		}
		sp.kb = kb
	}
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 19, 0, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "KBPrim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-1",
	})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{
		Name: "KBBak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1",
		Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-2",
	})
	pol, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	settings := kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	exec := &kbSmallModelExecutor{host: sm, settingsFn: func() kbSettings { return settings }}

	// 1. Expired parent ctx sends 0 requests and cools nothing.
	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	mode.Store(1)
	if _, err := exec.CompleteJSON(expiredCtx, kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired ctx err = %v, want DeadlineExceeded", err)
	}
	if primCalls.Load() != 0 || bakCalls.Load() != 0 {
		t.Fatalf("expired ctx made upstream calls: prim=%d bak=%d", primCalls.Load(), bakCalls.Load())
	}

	// 2. Alternating all-failed (mode 1) and backup-success (mode 3) resets alert streak.
	for i, m := range []int32{1, 3, 3, 1, 3, 3, 1, 3} {
		mode.Store(m)
		if m == 3 {
			sm.recordPrimarySuccess(pBak.ID, "kb-bak")
		}
		_, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
		if m == 1 && err == nil {
			t.Fatalf("step %d: expected error", i)
		}
		if m == 3 && err != nil {
			t.Fatalf("step %d: expected backup success, got %v", i, err)
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) != 0 {
		t.Fatalf("alternating KB fail + backup success must NOT raise alert: %+v", alerts)
	}

	// 3. HTTP 422 stops immediately (0 backup calls, 0 cooldown).
	sm.recordPrimarySuccess(pPrim.ID, "kb-prim")
	primCalls.Store(0)
	bakCalls.Store(0)
	mode.Store(2)
	if _, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatal("expected HTTP 422 error")
	}
	if primCalls.Load() != 1 || bakCalls.Load() != 0 {
		t.Fatalf("HTTP 422 calls: prim=%d bak=%d, want 1 and 0", primCalls.Load(), bakCalls.Load())
	}

	// 4. Remote KB owner outcome RawError MUST NOT leak upstream response body.
	remoteModel := &kbOwnerModel{}
	remoteModel.observeOutcome(smallModelOutcome{
		providerID: pPrim.ID, providerName: "KBPrim", model: "kb-prim",
		err: &smallModelCallError{httpStatus: 503, message: "upstream echoed " + secretBody},
	})
	_, outs, _ := remoteModel.snapshotOutcomes()
	if len(outs) != 1 || strings.Contains(outs[0].RawError, secretBody) || strings.Contains(outs[0].SafeError, secretBody) {
		t.Fatalf("remote KB outcome leaked upstream body: %+v", outs)
	}

	// 5. Stale remote failover event with mismatched policy version is ignored by Hub.
	sm.recordPrimarySuccess(pPrim.ID, "kb-prim")
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind:              "switch",
		PolicyVersion:     pol.Version + 99,
		PrimaryProviderID: pPrim.ID,
		PrimaryModel:      "kb-prim",
		SlotID:            "fb_1",
		SlotNumber:        1,
		BackupProviderID:  pBak.ID,
		BackupModel:       "kb-bak",
		CooldownEnd:       now.Add(15 * time.Minute),
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 0 {
		t.Fatalf("stale policy-version remote switch event should be ignored, got %+v", fv.ActiveTakeovers)
	}

	// 6. Primary recovery after cooldown leaves 0 leaked inFlightPrimaryProbes.
	sm.recordTargetFailure(pPrim.ID, "kb-prim", "sk-1", "", &smallModelCallError{httpStatus: 429, message: "429"})
	now = now.Add(16 * time.Minute)
	mode.Store(4)
	if raw, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err != nil || string(raw) != `{"ok":"prim"}` {
		t.Fatalf("post-recovery KB call = (%s, %v), want prim", string(raw), err)
	}
	sm.mu.Lock()
	leaked := len(sm.inFlightPrimaryProbes)
	sm.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("leaked %d inFlightPrimaryProbes slots after KB recovery", leaked)
	}

	// 7. While KB primary is cooling after an alert, backup succeeding 3x MUST NOT
	// falsely emit small_model_ok (both locally and via remote kbModelOutcomeEvent).
	mode.Store(1) // both 503 -> triggers small_model_fail after 3 calls
	for i := 0; i < 3; i++ {
		_, _ = exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) == 0 {
		t.Fatalf("expected active small_model_fail alert after 3 all-failed KB calls")
	}
	mode.Store(0) // primary still cooling, backup succeeds
	sm.recordPrimarySuccess(pBak.ID, "kb-bak")
	for i := 0; i < 3; i++ {
		if _, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err != nil {
			t.Fatalf("KB backup call %d failed: %v", i, err)
		}
	}
	if alerts := sp.smallModelAlertViews(now); len(alerts) == 0 {
		t.Fatalf("KB backup succeeding while primary is cooling must NOT falsely clear small_model_fail alert")
	}
	// Remote owner preserves BackupHandled=true in kbModelOutcomeEvent.
	remoteModel.observeOutcome(smallModelOutcome{
		providerID: pPrim.ID, providerName: "KBPrim", model: "kb-prim", backupHandled: true,
	})
	_, outs2, _ := remoteModel.snapshotOutcomes()
	if len(outs2) < 2 || !outs2[len(outs2)-1].BackupHandled {
		t.Fatalf("expected remote kbModelOutcomeEvent to carry BackupHandled=true: %+v", outs2)
	}
}
