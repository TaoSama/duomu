package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// R2 P0-1: Real remote KB owner running a call on an independent ctx (like
// kb_items / kb_dedupe). While primary is blocked in flight, Hub pushes v6
// removing backup b1 and its key on the same epoch. When primary returns 503,
// the remote owner MUST NOT dispatch to revoked b1 or send its old key.
func TestKBRemoteOwnerFailoverR2_P0_InFlightConfigRemovalNeverSendsRevokedBackupKey(t *testing.T) {
	primEntered := make(chan struct{})
	releasePrim := make(chan struct{})
	var mu sync.Mutex
	var gotModels []string
	var gotAuths []string

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		auth := r.Header.Get("Authorization")
		mu.Lock()
		gotModels = append(gotModels, model)
		gotAuths = append(gotAuths, auth)
		mu.Unlock()
		if model == "kb-prim" {
			close(primEntered)
			<-releasePrim
			http.Error(w, `{"error":{"message":"primary 503"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"revoked-backup"}`}}},
		})
	}))
	defer mock.Close()

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	pPrim := SmallModelProvider{ID: "p-prim", Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, HasAPIKey: true}
	pBak := SmallModelProvider{ID: "p-bak", Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, HasAPIKey: true}
	polV5 := SmallModelFailoverPolicy{
		Version: 5, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}
	cfgV5 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 5,
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &polV5,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-bak-revoked"},
		ProviderEpochs:    map[string]uint64{pPrim.ID: 1, pBak.ID: 2},
	}
	if _, err := rt.activate(context.Background(), cfgV5, false); err != nil {
		t.Fatal(err)
	}

	// Start CompleteJSON on an independent ctx (not tied to e.cancelModel).
	done := make(chan error, 1)
	go func() {
		_, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{
			Lane: kbLaneItems, System: "s", User: "u", MaxTokens: 64,
		})
		done <- err
	}()

	<-primEntered

	// Push v6 on the same epoch removing b1 and its key while primary is in flight.
	polV6 := SmallModelFailoverPolicy{Version: 6, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true, Chain: nil}
	cfgV6 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 6,
		Settings:       kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:       &pPrim,
		Key:            "sk-prim",
		FallbackPolicy: &polV6,
		ProviderEpochs: map[string]uint64{pPrim.ID: 1},
	}
	if _, err := rt.activate(context.Background(), cfgV6, false); err != nil {
		t.Fatal(err)
	}
	close(releasePrim)

	err := <-done
	if err == nil {
		t.Fatalf("expected error after primary 503 with b1 revoked in flight, got nil")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotModels) != 1 || gotModels[0] != "kb-prim" {
		t.Fatalf("revoked backup must NEVER be called: gotModels=%v", gotModels)
	}
	for _, a := range gotAuths {
		if strings.Contains(a, "sk-bak-revoked") {
			t.Fatalf("revoked backup key leaked to upstream: %q", a)
		}
	}
}

// R2 P1-2: Out-of-order older ConfigRevision (v5 arriving after v6, or v6
// arriving after v7 disable) MUST NOT roll back slots, keys, or disabled state.
// Old Hubs sending ConfigRevision==0 remain accepted.
func TestKBRemoteOwnerFailoverR2_P1_StaleConfigRevisionCannotRollbackNewerConfig(t *testing.T) {
	var mu sync.Mutex
	var gotModels []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		mu.Lock()
		gotModels = append(gotModels, model)
		mu.Unlock()
		if model == "kb-prim" {
			http.Error(w, `{"error":{"message":"503"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"bak"}`}}},
		})
	}))
	defer mock.Close()

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	pPrim := SmallModelProvider{ID: "p-prim", Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, HasAPIKey: true}
	pBak := SmallModelProvider{ID: "p-bak", Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, HasAPIKey: true}
	polV5 := SmallModelFailoverPolicy{
		Version: 5, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}
	polV6 := SmallModelFailoverPolicy{Version: 6, Enabled: false, BaseCooldownMinutes: 15, AutoRestore: true}

	cfgV6 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 6,
		Settings:       kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:       &pPrim,
		Key:            "sk-prim",
		FallbackPolicy: &polV6,
	}
	cfgV5 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 5,
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &polV5,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-old-bak"},
	}

	if _, err := rt.activate(context.Background(), cfgV6, false); err != nil {
		t.Fatal(err)
	}
	// Stale v5 arrives after v6 on same epoch & instance: must NOT restore b1/sk-old-bak.
	if _, err := rt.activate(context.Background(), cfgV5, false); err != nil {
		t.Fatal(err)
	}
	_, _ = rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	mu.Lock()
	modelsCopy := append([]string(nil), gotModels...)
	mu.Unlock()
	if len(modelsCopy) != 1 || modelsCopy[0] != "kb-prim" {
		t.Fatalf("stale v5 rolled back v6: gotModels=%v, want [kb-prim]", modelsCopy)
	}

	// Disable at v7, then stale v6 (enabled) arrives -> must stay disabled with empty keys.
	cfgV7 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 7,
		Settings: kbSettings{Enabled: false, ProviderID: pPrim.ID, Model: "kb-prim"},
	}
	if _, err := rt.activate(context.Background(), cfgV7, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.activate(context.Background(), cfgV6, false); err != nil {
		t.Fatal(err)
	}
	if rt.model.key != "" || len(rt.model.fbKeys) != 0 {
		t.Fatalf("stale v6 re-enabled disabled v7: key=%q fbKeys=%v", rt.model.key, rt.model.fbKeys)
	}
}

// R2 P1-3: Primary + 3 backups (total 4 candidates) must NOT truncate at 3:
// when primary, b1, b2 all return 503, healthy b3 MUST be reached and succeed.
func TestKBModelFailoverR2_P1_ReachesThirdBackupWhenPrimaryAndFirstTwoFail(t *testing.T) {
	var mu sync.Mutex
	var gotModels []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		mu.Lock()
		gotModels = append(gotModels, model)
		mu.Unlock()
		if model != "kb-b3" {
			http.Error(w, `{"error":{"message":"503"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"b3"}`}}},
		})
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-0"})
	p1, _ := sm.upsertProvider(SmallModelUpsert{Name: "B1", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-b1"}, DefaultModel: "kb-b1", APIKey: "sk-1"})
	p2, _ := sm.upsertProvider(SmallModelUpsert{Name: "B2", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-b2"}, DefaultModel: "kb-b2", APIKey: "sk-2"})
	p3, _ := sm.upsertProvider(SmallModelUpsert{Name: "B3", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-b3"}, DefaultModel: "kb-b3", APIKey: "sk-3"})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: p1.ID, Model: "kb-b1"},
			{ID: "fb_2", Enabled: true, ProviderID: p2.ID, Model: "kb-b2"},
			{ID: "fb_3", Enabled: true, ProviderID: p3.ID, Model: "kb-b3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	exec := &kbSmallModelExecutor{
		host:       sm,
		settingsFn: func() kbSettings { return kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"} },
	}
	raw, err := exec.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw) != `{"ok":"b3"}` {
		t.Fatalf("expected 3rd backup to succeed, got (%s, %v)", string(raw), err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(gotModels, ",") != "kb-prim,kb-b1,kb-b2,kb-b3" {
		t.Fatalf("call order = %v, want [kb-prim kb-b1 kb-b2 kb-b3]", gotModels)
	}
}

// R2 P1-4: Remote failover events must require Hub-issued provider epochs,
// non-zero PolicyVersion, and matching takeover identity under a single lock.
func TestKBRemoteOwnerFailoverR2_P1_RemoteEventsRejectStaleKeyEpochWrongSlotAndVersionZero(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	now := time.Date(2026, 12, 30, 23, 30, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: "http://127.0.0.1:1/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim"})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: "http://127.0.0.1:1/v1", Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-bak-1"})
	pol, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: false,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	primEp := sm.providerEpoch(pPrim.ID)
	oldBakEp := sm.providerEpoch(pBak.ID)

	// Rotate backup key (PolicyVersion stays unchanged!).
	if _, err := sm.upsertProvider(SmallModelUpsert{
		ID: pBak.ID, Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: "http://127.0.0.1:1/v1",
		Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-bak-2",
	}); err != nil {
		t.Fatal(err)
	}
	newBakEp := sm.providerEpoch(pBak.ID)
	if newBakEp == oldBakEp {
		t.Fatalf("expected backup key rotation to bump provider epoch")
	}

	// 1. Stale switch with old BackupEpoch (same PolicyVersion!) MUST be rejected.
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "switch", PolicyVersion: pol.Version, PrimaryEpoch: primEp, BackupEpoch: oldBakEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_1", SlotNumber: 1, BackupProviderID: pBak.ID, BackupModel: "kb-bak",
		CooldownEnd: now.Add(15 * time.Minute),
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 0 {
		t.Fatalf("stale backup-epoch switch must be ignored, got %+v", fv.ActiveTakeovers)
	}

	// 2. Version-0 switch MUST be rejected.
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "switch", PolicyVersion: 0, PrimaryEpoch: primEp, BackupEpoch: newBakEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_1", SlotNumber: 1, BackupProviderID: pBak.ID, BackupModel: "kb-bak",
		CooldownEnd: now.Add(15 * time.Minute),
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 0 {
		t.Fatalf("version-0 switch must be rejected, got %+v", fv.ActiveTakeovers)
	}

	// 3. Valid switch with current epochs succeeds.
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "switch", PolicyVersion: pol.Version, PrimaryEpoch: primEp, BackupEpoch: newBakEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_1", SlotNumber: 1, BackupProviderID: pBak.ID, BackupModel: "kb-bak",
		CooldownEnd: now.Add(15 * time.Minute),
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 1 {
		t.Fatalf("valid switch should create 1 takeover, got %+v", fv.ActiveTakeovers)
	}

	// 4. Wrong-slot restore or version-0 restore MUST NOT clear valid takeover.
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "restore", PolicyVersion: pol.Version, PrimaryEpoch: primEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_wrong", BackupProviderID: pBak.ID, BackupModel: "kb-bak",
	})
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "restore", PolicyVersion: 0, PrimaryEpoch: primEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_1", BackupProviderID: pBak.ID, BackupModel: "kb-bak",
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 1 {
		t.Fatalf("wrong-slot / version-0 restore must NOT clear active takeover, got %+v", fv.ActiveTakeovers)
	}

	// 5. Valid restore matching takeover identity clears it cleanly.
	sm.applyRemoteFailoverEvent(kbFailoverEvent{
		Kind: "restore", PolicyVersion: pol.Version, PrimaryEpoch: primEp, RestoreEpoch: 0,
		PrimaryProviderID: pPrim.ID, PrimaryModel: "kb-prim",
		SlotID: "fb_1", BackupProviderID: pBak.ID, BackupModel: "kb-bak",
	})
	if fv := sm.failoverView(); len(fv.ActiveTakeovers) != 0 {
		t.Fatalf("matching restore should clear takeover, got %+v", fv.ActiveTakeovers)
	}
}

// R2 P1-5: Manual restore on Hub with auto_restore=false MUST propagate a
// RestoreEpoch to the remote KB owner so it clears manual takeover and returns
// to primary.
func TestKBRemoteOwnerFailoverR2_P1_HubManualRestorePropagatesToRemoteOwner(t *testing.T) {
	var primHealthy atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" && !primHealthy.Load() {
			http.Error(w, `{"error":{"message":"insufficient_quota"}}`, http.StatusPaymentRequired)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"` + model + `"}`}}},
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
	now := time.Date(2026, 12, 30, 23, 30, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim"})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-bak"})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: false,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	sp.kb.mu.Lock()
	sp.kb.settings = kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	sp.kb.mu.Unlock()
	placement := &kbPlacement{host: sp.s}

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	cfg1 := placement.configuration(1)
	if _, err := rt.activate(context.Background(), cfg1, false); err != nil {
		t.Fatal(err)
	}
	rt.model.client.failoverNow = func() time.Time { return now }

	// Step 1: Primary 402 -> remote owner switches to kb-bak (manual mode).
	raw, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw) != `{"ok":"kb-bak"}` {
		t.Fatalf("initial failover = (%s, %v), want kb-bak", string(raw), err)
	}

	// Step 2: Hub executes manual restore (skipProbe=true -> Restored=true).
	primHealthy.Store(true)
	res, err := sm.probePrimary(context.Background(), pPrim.ID, "kb-prim", nil, true)
	if err != nil || !res.Restored {
		t.Fatalf("Hub manual restore = (%+v, %v), want Restored=true", res, err)
	}

	// Step 3: Next placement refresh pushes RestoreEpochs to remote owner.
	cfg2 := placement.configuration(1)
	if _, err := rt.activate(context.Background(), cfg2, false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(16 * time.Minute)

	// Step 4: Remote owner MUST now call kb-prim, NOT stick on kb-bak!
	raw2, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if err != nil || string(raw2) != `{"ok":"kb-prim"}` {
		t.Fatalf("after Hub manual restore, remote owner = (%s, %v), want kb-prim", string(raw2), err)
	}
}

// R2 P1-6: Two consecutive 503s on remote primary (caught by the same backup)
// MUST sync CooldownEnd to Hub on the 2nd failure WITHOUT emitting a duplicate
// switch Activity Log entry.
func TestKBRemoteOwnerFailoverR2_P1_Second503SyncsCooldownWithoutDuplicateSwitchLog(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" {
			http.Error(w, `{"error":{"message":"503 overloaded"}}`, http.StatusServiceUnavailable)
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
	now := time.Date(2026, 12, 30, 23, 30, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }

	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim"})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-bak"})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}); err != nil {
		t.Fatal(err)
	}

	sp.kb.mu.Lock()
	sp.kb.settings = kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	sp.kb.mu.Unlock()
	placement := &kbPlacement{host: sp.s}

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	if _, err := rt.activate(context.Background(), placement.configuration(1), false); err != nil {
		t.Fatal(err)
	}
	rt.model.client.failoverNow = func() time.Time { return now }

	// Two consecutive 503s on remote primary (1st: no cooldown yet; 2nd: enters 15m cooldown).
	for i := 1; i <= 2; i++ {
		if _, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err != nil {
			t.Fatalf("call %d failed: %v", i, err)
		}
	}

	view, err := rt.activate(context.Background(), placement.configuration(1), false)
	if err != nil {
		t.Fatal(err)
	}
	placement.observeRemoteModelOutcomes(view)

	// Hub MUST show non-empty CooldownEnd for the active takeover!
	fv := sm.failoverView()
	if len(fv.ActiveTakeovers) != 1 || fv.ActiveTakeovers[0].CooldownEnd.IsZero() {
		t.Fatalf("expected Hub to receive CooldownEnd after 2nd 503, got %+v", fv.ActiveTakeovers)
	}

	// Activity Log MUST contain exactly 1 switch entry (not 2!).
	logs, err := sp.loadStoredActivityLogs(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	switches := 0
	for _, l := range logs {
		if l.Kind == smallModelFailoverLogSwitch {
			switches++
		}
	}
	if switches != 1 {
		t.Fatalf("expected exactly 1 switch activity log, got %d", switches)
	}
}

// R2 P1-7: Distinguish pre-expired ctx (ignore), active cancel (ignore), and
// real upstream request timeout (observe once) in both no-backup and failover paths.
func TestKBModelFailoverR2_P1_ObservesRealTimeoutsIgnoresPreExpiredAndActiveCancel(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer mock.Close()

	sp, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim"})
	pBak, _ := sm.upsertProvider(SmallModelUpsert{Name: "B", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, DefaultModel: "kb-bak", APIKey: "sk-bak"})

	exec := &kbSmallModelExecutor{
		host:       sm,
		settingsFn: func() kbSettings { return kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"} },
	}
	key := smallModelAlertKey{providerID: pPrim.ID, model: "kb-prim"}
	getFailCount := func() int {
		sp.smallModelAlerts.mu.Lock()
		defer sp.smallModelAlerts.mu.Unlock()
		if st := sp.smallModelAlerts.states[key]; st != nil {
			return st.incidentFailCount
		}
		return 0
	}

	// 1. No backup: pre-expired ctx -> 0 observed.
	expCtx, expCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	_, _ = exec.CompleteJSON(expCtx, kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	expCancel()
	if c := getFailCount(); c != 0 {
		t.Fatalf("pre-expired ctx should observe 0 failures, got %d", c)
	}

	// 2. No backup: active cancel -> 0 observed.
	canCtx, canCancel := context.WithCancel(context.Background())
	time.AfterFunc(25*time.Millisecond, canCancel)
	_, _ = exec.CompleteJSON(canCtx, kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if c := getFailCount(); c != 0 {
		t.Fatalf("active cancel should observe 0 failures, got %d", c)
	}

	// 3. No backup: real request timeout -> observed (+1).
	toCtx, toCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	_, _ = exec.CompleteJSON(toCtx, kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	toCancel()
	if c := getFailCount(); c != 1 {
		t.Fatalf("no-backup real timeout should observe 1 failure, got %d", c)
	}

	// 4. With failover enabled: real request timeout exhausting parent ctx -> observed (+1 => total 2).
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}); err != nil {
		t.Fatal(err)
	}
	toCtx2, toCancel2 := context.WithTimeout(context.Background(), 60*time.Millisecond)
	_, _ = exec.CompleteJSON(toCtx2, kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	toCancel2()
	if c := getFailCount(); c != 2 {
		t.Fatalf("failover real timeout should observe failure (total 2), got %d", c)
	}
}

// R2 P1-9: tagDueItems(maxCalls=1) MUST cap total real upstream HTTP requests
// to 1 even when failover is enabled and primary returns 503.
func TestKBModelFailoverR2_P1_TagDueItemsMaxCallsCapsRealUpstreamSends(t *testing.T) {
	var httpSent atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpSent.Add(1)
		http.Error(w, `{"error":{"message":"503 PRIVATE_UPSTREAM_MARKER"}}`, http.StatusServiceUnavailable)
	}))
	defer mock.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	sm := h.smallModel
	pPrim, _ := sm.upsertProvider(SmallModelUpsert{Name: "P", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, DefaultModel: "kb-prim", APIKey: "sk-prim"})
	pBak1, _ := sm.upsertProvider(SmallModelUpsert{Name: "B1", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-b1"}, DefaultModel: "kb-b1", APIKey: "sk-b1"})
	pBak2, _ := sm.upsertProvider(SmallModelUpsert{Name: "B2", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-b2"}, DefaultModel: "kb-b2", APIKey: "sk-b2"})
	if _, err := sm.saveFailoverPolicy(SmallModelFailoverPolicy{
		Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{
			{ID: "fb_1", Enabled: true, ProviderID: pBak1.ID, Model: "kb-b1"},
			{ID: "fb_2", Enabled: true, ProviderID: pBak2.ID, Model: "kb-b2"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	db, err := openKBRuntimeDB(dir + "/kb.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e, err := openKBEngine(db, newKBStore(dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.settings = kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"}
	e.status = kbStatusOn
	e.mu.Unlock()
	e.modelAvailable = func(cfg kbSettings) bool { return kbModelAvailable(sm, cfg.ProviderID, cfg.Model) }
	e.executor = &kbSmallModelExecutor{host: sm, settingsFn: e.currentSettings}

	// Seed real kb_items via e.ingest so tagDueItems runs its real SQL + model path.
	now := time.Now()
	e.clock = func() time.Time { return now }
	if err := e.ingest.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "oc_budget", ChatName: "研发群",
		MsgID: "m-budget-1", Sender: "Alice", SenderID: "ou_alice", ChatKind: "group", Mine: true,
		At:   now,
		Text: "方案评审文档 [支付方案评审](https://team.feishu.cn/docx/BudgetDoc123) 请查看",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	_, _ = e.tagDueItems(context.Background(), 1)
	if got := httpSent.Load(); got != 1 {
		t.Fatalf("tagDueItems(maxCalls=1) sent %d upstream calls, want 1", got)
	}
	if strings.Contains(logBuf.String(), "PRIVATE_UPSTREAM_MARKER") {
		t.Fatalf("kb_items log leaked upstream body: %s", logBuf.String())
	}
}

// R2 P2-10: When recovery budget Limit=1 is consumed by primary (503) and backup
// #1 is refused before send with errKBModelUnbound, CompleteJSON MUST return
// errKBModelUnbound directly without claiming "1 个备用通道均失败".
func TestKBModelFailoverR2_P2_RecoveryBudgetRefusalReturnsDirectlyWithoutFalseBackupFailure(t *testing.T) {
	var httpSent atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpSent.Add(1)
		http.Error(w, `{"error":{"message":"503"}}`, http.StatusServiceUnavailable)
	}))
	defer mock.Close()

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	pPrim := SmallModelProvider{ID: "p-prim", Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, HasAPIKey: true}
	pBak := SmallModelProvider{ID: "p-bak", Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, HasAPIKey: true}
	pol := SmallModelFailoverPolicy{
		Version: 1, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}
	cfg := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 1,
		Recovery:          &kbRecoveryBudget{ID: "rec-1", Limit: 1},
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &pol,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-bak"},
		ProviderEpochs:    map[string]uint64{pPrim.ID: 1, pBak.ID: 2},
	}
	if _, err := rt.activate(context.Background(), cfg, false); err != nil {
		t.Fatal(err)
	}

	_, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
	if !errors.Is(err, errKBModelUnbound) {
		t.Fatalf("expected errKBModelUnbound when recovery budget refuses backup, got %v", err)
	}
	if strings.Contains(err.Error(), "备用通道均失败") {
		t.Fatalf("budget refusal must NOT claim unsent backup failed: %v", err)
	}
	if got := httpSent.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream HTTP send (primary), got %d", got)
	}
	if cur := rt.model.recovery.current.Load(); cur == nil || cur.Used != 1 {
		t.Fatalf("expected recovery Used=1, got %+v", cur)
	}
}

// R3: If failover is disabled while the backup attempt is waiting inside
// recovery.reserve(), the post-reserve shared verifyCandidateBeforeSend check
// MUST abort before HTTP dispatch so the fake backup server receives 0 requests.
func TestKBRemoteOwnerFailoverR3_RecoveryWaitInvalidationNeverSendsBackup(t *testing.T) {
	var primHits, bakHits atomic.Int32
	primDone := make(chan struct{})

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" {
			if primHits.Add(1) == 1 {
				// Lock recovery.mu before returning 503 so the backup candidate
				// passes the pre-check and blocks waiting inside recovery.reserve().
				rt.model.recovery.mu.Lock()
				close(primDone)
			}
			http.Error(w, `{"error":{"message":"primary 503"}}`, http.StatusServiceUnavailable)
			return
		}
		bakHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"bak"}`}}},
		})
	}))
	defer mock.Close()

	pPrim := SmallModelProvider{ID: "p-prim", Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, HasAPIKey: true}
	pBak := SmallModelProvider{ID: "p-bak", Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, HasAPIKey: true}
	polV1 := SmallModelFailoverPolicy{
		Version: 1, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}
	cfg := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 1,
		Recovery:          &kbRecoveryBudget{ID: "rec-wait", Limit: 5},
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &polV1,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-bak"},
		ProviderEpochs:    map[string]uint64{pPrim.ID: 1, pBak.ID: 2},
	}
	if _, err := rt.activate(context.Background(), cfg, false); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64})
		done <- err
	}()

	<-primDone
	// Wait briefly so the backup attempt has entered recovery.reserve() and is
	// waiting on recovery.mu, then disable failover before releasing recovery.mu.
	time.Sleep(40 * time.Millisecond)
	polDisabled := SmallModelFailoverPolicy{Version: 2, Enabled: false, BaseCooldownMinutes: 15, AutoRestore: true}
	rt.model.syncClientFailover(pPrim, "sk-prim", polDisabled, nil, nil, map[string]uint64{pPrim.ID: 1}, nil)
	rt.model.recovery.mu.Unlock()

	if err := <-done; err == nil {
		t.Fatalf("expected error after primary 503 when failover disabled during recovery wait, got nil")
	}
	if got := bakHits.Load(); got != 0 {
		t.Fatalf("backup server received %d requests after disable during recovery wait, want 0", got)
	}
}

// R3: Remote owner MUST NOT apply revisionless (ConfigRevision==0) backup
// configs, late revisionless configs after a versioned config, or late configs
// from a retired Hub instance.
func TestKBRemoteOwnerFailoverR3_RejectsRevisionlessBackupAndLateConfig(t *testing.T) {
	var bakHits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		if model == "kb-prim" {
			http.Error(w, `{"error":{"message":"503"}}`, http.StatusServiceUnavailable)
			return
		}
		bakHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"ok":"bak"}`}}},
		})
	}))
	defer mock.Close()

	rt, _ := makeKBActiveRuntime(t, 1)
	t.Cleanup(func() { rt.pause() })

	pPrim := SmallModelProvider{ID: "p-prim", Name: "Prim", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-prim"}, HasAPIKey: true}
	pBak := SmallModelProvider{ID: "p-bak", Name: "Bak", Protocol: smallModelProtoOpenAIChat, BaseURL: mock.URL + "/v1", Models: []string{"kb-bak"}, HasAPIKey: true}
	polOn := SmallModelFailoverPolicy{
		Version: 1, Enabled: true, BaseCooldownMinutes: 15, AutoRestore: true,
		Chain: []SmallModelFallbackSlot{{ID: "fb_1", Enabled: true, ProviderID: pBak.ID, Model: "kb-bak"}},
	}
	polOff := SmallModelFailoverPolicy{Version: 2, Enabled: false, BaseCooldownMinutes: 15, AutoRestore: true}

	// 1. Fresh owner receives ConfigRevision==0 carrying backup config -> failover must be ignored.
	cfgRev0 := kbOwnerConfig{
		Epoch: 1, ConfigRevision: 0,
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &polOn,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-bak"},
	}
	if _, err := rt.activate(context.Background(), cfgRev0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatalf("revisionless backup config must not activate failover")
	}
	if got := bakHits.Load(); got != 0 {
		t.Fatalf("revisionless backup config sent %d backup calls, want 0", got)
	}

	// 2. Apply hub-1 v6 (disabled), then late ConfigRevision==0 arrives -> rejected.
	cfgV6 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 6,
		Settings:       kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:       &pPrim,
		Key:            "sk-prim",
		FallbackPolicy: &polOff,
	}
	if _, err := rt.activate(context.Background(), cfgV6, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.activate(context.Background(), cfgRev0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatalf("late revisionless config after v6 must not activate failover")
	}

	// 3. Switch to hub-2 v1 (disabled), then late delayed hub-1 v7 (enabled) arrives -> rejected because hub-1 is retired.
	cfgHub2V1 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-2", ConfigRevision: 1,
		Settings:       kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:       &pPrim,
		Key:            "sk-prim",
		FallbackPolicy: &polOff,
	}
	if _, err := rt.activate(context.Background(), cfgHub2V1, false); err != nil {
		t.Fatal(err)
	}
	cfgLateHub1 := kbOwnerConfig{
		Epoch: 1, ConfigInstance: "hub-1", ConfigRevision: 7,
		Settings:          kbSettings{Enabled: true, ProviderID: pPrim.ID, Model: "kb-prim"},
		Provider:          &pPrim,
		Key:               "sk-prim",
		FallbackPolicy:    &polOn,
		FallbackProviders: []SmallModelProvider{pBak},
		FallbackKeys:      map[string]string{pBak.ID: "sk-bak"},
	}
	if _, err := rt.activate(context.Background(), cfgLateHub1, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.engine.executor.CompleteJSON(context.Background(), kbModelRequest{Lane: kbLaneCompress, System: "s", User: "u", MaxTokens: 64}); err == nil {
		t.Fatalf("late config from retired hub-1 must not override hub-2")
	}
	if got := bakHits.Load(); got != 0 {
		t.Fatalf("stale/revisionless configs sent %d backup calls, want 0", got)
	}
}
