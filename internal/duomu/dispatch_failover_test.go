package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func strPtr(s string) *string { return &s }

func seedDispatchFailover(sp *Super, chain []RouterFallbackTarget) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := defaultDispatchFailoverPolicy()
	p.Enabled = true
	p.Chain = chain
	sp.st.Settings.DispatchFailover = p
}

func seedLarkBotProfileConv(t *testing.T, sp *Super, h *extHost, botID string, profile larkBotAgentSettings) (InboxConv, *Trigger) {
	t.Helper()
	binding := &extproto.ChannelBinding{ID: "bind-" + botID, Owner: "owner-1"}
	h.mu.Lock()
	h.sets[larkBotID] = ExtSetting{ID: larkBotID, Enabled: true, Machine: ""}
	h.botAgents[botAgentKey(botID, binding)] = profile
	run := h.runs[larkBotID]
	if run == nil {
		run = &extRun{h: h, peer: &extproto.Peer{}}
		h.runs[larkBotID] = run
	}
	run.status.Bots = append(run.status.Bots, extproto.BotStatus{ID: botID, State: extproto.StateOK, Binding: binding})
	h.mu.Unlock()

	chat := binding.ID + "/oc_bot_chat"
	conv := InboxConv{
		ID:      convID(larkBotID, chat),
		Ext:     larkBotID,
		Chat:    chat,
		Kind:    chatGroup,
		Name:    "值班机器人群",
		On:      true,
		Handler: handlerAgent,
	}
	h.store.ensureConv(conv)

	sp.mu.Lock()
	trig, th := sp.prepareTriggerLocked(larkBotSource, conv.threadOf(""), "成员A", "检查服务状态", "om_"+botID, "", "")
	trig.WaitForConvWorker = true
	trig.Status = "delivered"
	sp.publishTriggerLocked(trig, th)
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	return conv, trig
}

func TestDispatchFailoverUnconfiguredPreservesLegacyBehavior(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// DispatchFailover is disabled by default; legacy RouterFailover path must remain intact.
	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 3
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	dispatch := dispatchConvTarget(sp.st.Settings, "")
	picked, ok := sp.pickDedicatedFallbackTargetLocked(dispatch, now)
	sp.mu.Unlock()
	if !ok || picked.SlotID != "backup1" || picked.FallbackGen != 3 {
		t.Fatalf("unconfigured DispatchFailover must keep legacy borrow: ok=%v picked=%+v", ok, picked)
	}

	// Enabled=true with empty chain also keeps legacy behavior.
	sp.mu.Lock()
	sp.st.Settings.DispatchFailover.Enabled = true
	sp.st.Settings.DispatchFailover.Chain = nil
	if sp.dispatchFailoverConfiguredLocked() {
		sp.mu.Unlock()
		t.Fatal("enabled DispatchFailover with empty chain must not count as configured")
	}
	sp.mu.Unlock()

	// Menu API still resolves router backup1 when DispatchFailover is unconfigured.
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_legacy", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "backup1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("legacy menu retry status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}
	_ = conv
}

func TestDispatchFailoverNeverSelectsDisabledSlotOrMissingAlias(t *testing.T) {
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	emptyHome := t.TempDir()
	srv.home = emptyHome
	t.Setenv("HOME", emptyHome)
	t.Setenv("ZDOTDIR", emptyHome)
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccf", Kind: "claude"}}}, nil)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// Populate fresh alias list on hub: only "valid-alias" exists; "removed-alias" does not.
	srv.aliases.put("", aliasReport{
		Shell: "zsh",
		RC:    "~/.zshrc",
		Aliases: []LauncherAlias{
			{Name: "valid-alias", Kind: "agy"},
			{Name: "wrong-kind-alias", Kind: "claude"},
		},
	}, nil)

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "d1", Enabled: false, Kind: "codex", Machine: "", Alias: "disabled-slot"},
		{ID: "d2", Enabled: true, Kind: "codex", Machine: "", Alias: "removed-alias"},
		{ID: "d3", Enabled: true, Kind: "antigravity", Machine: "", Alias: "valid-alias"},
	})

	sp.mu.Lock()
	failed := primaryDispatchTarget(sp.st.Settings)
	picked, ok := sp.pickDispatchFallbackTargetLocked(failed, nil, nil, now)
	sp.mu.Unlock()
	if !ok {
		t.Fatal("expected slot d3 to be selected")
	}
	if picked.SlotID != "d3" || picked.Alias != "valid-alias" {
		t.Fatalf("picked = %+v, want d3 (valid-alias); must skip disabled slot d1 and missing alias d2", picked)
	}

	// Manual retry API also rejects disabled slot d1 and missing alias d2, accepts d3.
	_, trig := seedDedicatedLarkConv(t, sp, h, "oc_alias_guard", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	for _, bad := range []string{"d1", "d2"} {
		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": bad})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("channel %q status=%d body=%s, want 400", bad, rec.Code, rec.Body.String())
		}
	}

	okBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "d3"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("channel d3 status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	// When DispatchFailover is unconfigured, legacy RouterFailover keeps main's
	// original behavior and does not apply dispatch strict-alias blocking.
	sp.mu.Lock()
	sp.st.Settings.DispatchFailover.Enabled = false
	sp.st.Settings.RouterKind = failed.Kind
	sp.st.Settings.RouterAlias = failed.Alias
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
		{ID: "r1", Enabled: true, Kind: "claude", Machine: "", Alias: "removed-alias"},
	}
	sp.routerFallback.Active = false
	if pickedLegacy, legacyOK := sp.pickDedicatedFallbackTargetLocked(failed, now); !legacyOK || pickedLegacy.SlotID != "r1" {
		sp.mu.Unlock()
		t.Fatalf("unconfigured legacy fallback should preserve main behavior, got ok=%v picked=%+v", legacyOK, pickedLegacy)
	}
	sp.mu.Unlock()
}

func TestDispatchFailoverMultiSlotProgressionAndNoLoop(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{
			"macbook": {ID: "macbook", Online: true, Agents: []string{"claude", "codex", "agy"}},
		},
	}
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// RouterFailover has an active backup channel that must NEVER be borrowed once DispatchFailover is configured.
	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 7
	sp.routerFallback.Current = routerTargetRef{SlotID: "router-b1", Kind: "codex", Alias: "router-only"}
	sp.routerFallback.CurrentSlotID = "router-b1"
	sp.st.Settings.WorkerKind = "codex"
	sp.st.Settings.WorkerAlias = "cx"
	sp.mu.Unlock()

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "disp-1", Enabled: true, Kind: "claude", Machine: "", Alias: "ccf"},
		{ID: "disp-2", Enabled: true, Kind: "codex", Machine: "macbook", Alias: "cxm"},
		{ID: "disp-3", Enabled: true, Kind: "antigravity", Machine: "", Alias: "agp"},
	})

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_multihop", larkOwner)

	// Step 1: Default channel (codex/cx) hits hard quota -> hops to disp-1.
	w0 := &Worker{Name: "larkx-0", Kind: "codex", Machine: "", Alias: strPtr("cx"), Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: now}
	sp.mu.Lock()
	sp.st.Workers[w0.Name] = w0
	sp.mu.Unlock()
	proveConvTurn(sp, w0, trig)
	if !sp.tryAutoFallbackConv(w0, trig, "API Error: 429 quota exceeded") {
		t.Fatal("hop 1 (default -> disp-1) failed")
	}
	sp.mu.Lock()
	if trig.ConvChannel == nil || trig.ConvChannel.SlotID != "disp-1" || trig.ConvChannel.Alias != "ccf" {
		sp.mu.Unlock()
		t.Fatalf("hop 1 target = %+v, want disp-1/ccf", trig.ConvChannel)
	}
	if len(sp.routerFallback.Cooldowns) != 0 {
		sp.mu.Unlock()
		t.Fatalf("routerFallback.Cooldowns mutated by dispatch failover: %+v", sp.routerFallback.Cooldowns)
	}
	if !sp.dispatchTargetCoolingLocked(routerTargetRef{Kind: "codex", Alias: "cx"}, now) {
		sp.mu.Unlock()
		t.Fatal("default dispatch channel should be cooling in dispatch_failover")
	}
	sp.mu.Unlock()

	// Step 2: disp-1 hits hard quota -> hops to disp-2 (macbook/cxm).
	w1 := &Worker{Name: "larkx-1", Kind: "claude", Machine: "", Alias: strPtr("ccf"), Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: now.Add(time.Second)}
	sp.mu.Lock()
	trig.ConvChannel = nil
	sp.st.Workers[w1.Name] = w1
	sp.mu.Unlock()
	proveConvTurn(sp, w1, trig)
	if !sp.tryAutoFallbackConv(w1, trig, "API Error: 429 weekly limit reached") {
		t.Fatal("hop 2 (disp-1 -> disp-2) failed")
	}
	sp.mu.Lock()
	if trig.ConvChannel == nil || trig.ConvChannel.SlotID != "disp-2" || trig.ConvChannel.Machine != "macbook" || trig.ConvChannel.Alias != "cxm" {
		sp.mu.Unlock()
		t.Fatalf("hop 2 target = %+v, want disp-2/macbook/cxm", trig.ConvChannel)
	}
	sp.mu.Unlock()

	// Step 3: disp-2 hits hard quota -> hops to disp-3 (hub/agp).
	w2 := &Worker{Name: "larkx-2", Kind: "codex", Machine: "macbook", Alias: strPtr("cxm"), Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: now.Add(2 * time.Second)}
	sp.mu.Lock()
	trig.ConvChannel = nil
	sp.st.Workers[w2.Name] = w2
	sp.mu.Unlock()
	proveConvTurn(sp, w2, trig)
	if !sp.tryAutoFallbackConv(w2, trig, "API Error: 429 usage limit") {
		t.Fatal("hop 3 (disp-2 -> disp-3) failed")
	}
	sp.mu.Lock()
	if trig.ConvChannel == nil || trig.ConvChannel.SlotID != "disp-3" || trig.ConvChannel.Alias != "agp" {
		sp.mu.Unlock()
		t.Fatalf("hop 3 target = %+v, want disp-3/agp", trig.ConvChannel)
	}
	sp.mu.Unlock()

	// Step 4: disp-3 fails -> exhausted, must NOT loop or borrow router-b1.
	w3 := &Worker{Name: "larkx-3", Kind: "antigravity", Machine: "", Alias: strPtr("agp"), Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: now.Add(3 * time.Second)}
	sp.mu.Lock()
	trig.ConvChannel = nil
	sp.st.Workers[w3.Name] = w3
	sp.mu.Unlock()
	proveConvTurn(sp, w3, trig)
	if sp.tryAutoFallbackConv(w3, trig, "API Error: 429 quota exhausted") {
		t.Fatalf("hop 4 must stop after all dispatch slots tried, got ConvChannel=%+v", trig.ConvChannel)
	}
	sp.mu.Lock()
	if len(trig.ConvTriedChannels) != 3 {
		sp.mu.Unlock()
		t.Fatalf("ConvTriedChannels = %v, want 3 tried channels before exhaustion", trig.ConvTriedChannels)
	}
	if !sp.dispatchTargetCoolingLocked(routerTargetRef{Kind: "antigravity", Alias: "agp"}, now) {
		sp.mu.Unlock()
		t.Fatal("final exhausted slot disp-3 must still record its cooldown in dispatch_failover")
	}
	sp.mu.Unlock()
}

func TestDispatchFailoverLarkBotProfileAndLimitToCwd(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{
			"macbook": {ID: "macbook", Online: true, Agents: []string{"claude", "codex", "agy"}},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	emptyHome := t.TempDir()
	srv.home = emptyHome
	t.Setenv("HOME", emptyHome)
	t.Setenv("ZDOTDIR", emptyHome)
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccf", Kind: "claude"}}}, nil)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "remote-1", Enabled: true, Kind: "codex", Machine: "macbook", Alias: "cxm"},
		{ID: "local-2", Enabled: true, Kind: "claude", Machine: "", Alias: "ccf"},
	})

	// Case A: LimitToCwd = true on hub ("") -> must skip cross-machine remote-1 and pick local-2.
	restrictedProfile := larkBotAgentSettings{
		Enabled:    true,
		LimitToCwd: true,
		WorkerAgentSettings: WorkerAgentSettings{
			WorkerKind:    "codex",
			WorkerMachine: "",
			WorkerAlias:   "bot-cx",
			WorkerCwd:     "~/project-a",
		},
	}
	convA, trigA := seedLarkBotProfileConv(t, sp, h, "bot-cwd", restrictedProfile)

	wA := &Worker{
		Name:           "lark-bot-cwd",
		Kind:           "codex",
		Machine:        "",
		Alias:          strPtr("bot-cx"),
		Thread:         convA.threadOf(""),
		Conv:           convA.ID,
		ConvTrigger:    trigA.ID,
		Status:         "idle",
		BotAgentLaunch: h.larkBotRoute(convA, h.setting(larkBotID)).launchKey(),
		CreatedAt:      now,
	}
	sp.mu.Lock()
	sp.st.Workers[wA.Name] = wA
	sp.mu.Unlock()

	proveConvTurn(sp, wA, trigA)
	if !sp.tryAutoFallbackConv(wA, trigA, "API Error: 429 quota exceeded") {
		t.Fatal("lark-bot with LimitToCwd must auto-fallback to same-machine dispatch slot local-2")
	}
	sp.mu.Lock()
	if trigA.ConvChannel == nil || trigA.ConvChannel.SlotID != "local-2" || trigA.ConvChannel.Machine != "" {
		sp.mu.Unlock()
		t.Fatalf("LimitToCwd fallback picked %+v, want local-2 on hub (skipping cross-machine remote-1)", trigA.ConvChannel)
	}
	// Reset ConvChannel to test manual retry API on the same restricted bot.
	trigA.ConvChannel = nil
	trigA.Status = "delivered"
	wA.RuntimeError = true
	wA.LastFailedTrigger = trigA.ID
	wA.ConvTrigger = ""
	wA.Ended = true
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Manual retry API must reject cross-machine remote-1 with 400 and accept local-2 with 202.
	crossBody, _ := json.Marshal(map[string]string{"trigger_id": trigA.ID, "worker": wA.Name, "channel_id": "remote-1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(crossBody)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "限制工作目录") {
		t.Fatalf("LimitToCwd cross-machine manual retry status=%d body=%s, want 400 with LimitToCwd error", rec.Code, rec.Body.String())
	}

	localBody, _ := json.Marshal(map[string]string{"trigger_id": trigA.ID, "worker": wA.Name, "channel_id": "local-2"})
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(localBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("LimitToCwd same-machine manual retry status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	// Case B: LimitToCwd = false -> allows cross-machine remote-1 and clears host-specific Cwd in launch spec.
	openProfile := restrictedProfile
	openProfile.LimitToCwd = false
	convB, trigB := seedLarkBotProfileConv(t, sp, h, "bot-open", openProfile)
	routeB := h.larkBotRoute(convB, h.setting(larkBotID))

	// Put bot-cx into dispatch cooldown so planConvWorkerLaunch auto-follows remote-1.
	sp.mu.Lock()
	if err := sp.recordDispatchCooldownLocked(routerTargetRef{Kind: "codex", Machine: "", Alias: "bot-cx"}, now, "quota", "429 quota exceeded"); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	planB := h.planConvWorkerLaunch(convB, Worker{}, trigB, routeB, false)
	if planB.chosen == nil || planB.chosen.SlotID != "remote-1" || planB.chosen.Machine != "macbook" {
		t.Fatalf("unrestricted lark-bot plan.chosen = %+v, want remote-1 on macbook", planB.chosen)
	}
	var spec SpawnSpec
	applyConvLaunchSpec(&spec, convB, &planB, Worker{}, false, "")
	if spec.Machine != "macbook" || spec.Kind != "codex" || spec.Alias == nil || *spec.Alias != "cxm" || spec.Cwd != "" || !spec.FollowedFallback {
		t.Fatalf("cross-machine bot fallback SpawnSpec = %+v, want macbook/codex/cxm with cleared Cwd and FollowedFallback", spec)
	}
	fallbackWorker := &Worker{Machine: "macbook", BotAgentLaunch: routeB.launchKey(), FollowedFallback: true}
	if !routeB.matches(fallbackWorker) {
		t.Fatal("larkBotRoute.matches must accept non-LimitToCwd fallback worker on another machine")
	}
	restrictedRoute := h.larkBotRoute(convA, h.setting(larkBotID))
	if restrictedRoute.matches(&Worker{Machine: "macbook", BotAgentLaunch: restrictedRoute.launchKey(), FollowedFallback: true}) {
		t.Fatal("larkBotRoute.matches must reject cross-machine fallback worker when LimitToCwd is true")
	}
}

func TestDispatchFailoverCooldownPersistenceDecouplingAndAutoReturn(t *testing.T) {
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{},
	}
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "disp-1", Enabled: true, Kind: "codex", Machine: "", Alias: "cxm"},
	})

	dispatch := routerTargetRef{Kind: "claude", Machine: "", Alias: ""}
	sp.mu.Lock()
	if err := sp.recordDispatchCooldownLocked(dispatch, now, "quota", "API Error: 429 quota exceeded"); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Verify persistence in kv.dispatch_failover and complete isolation from kv.router_fallback.
	var rawDispatch string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, dispatchFailoverKey).Scan(&rawDispatch); err != nil {
		t.Fatalf("kv.dispatch_failover missing: %v", err)
	}
	if !strings.Contains(rawDispatch, dispatch.key()) {
		t.Fatalf("kv.dispatch_failover = %s, want key %q", rawDispatch, dispatch.key())
	}
	var rawRouter string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, routerFallbackKey).Scan(&rawRouter)
	if err == nil && strings.Contains(rawRouter, dispatch.key()) {
		t.Fatalf("kv.router_fallback must remain completely decoupled, got: %s", rawRouter)
	}

	// Reload into a fresh Super sharing the same DB.
	reloaded := &Super{db: sp.db}
	if err := reloaded.loadDispatchFailover(); err != nil {
		t.Fatalf("loadDispatchFailover: %v", err)
	}
	if !reloaded.dispatchTargetCoolingLocked(dispatch, now.Add(time.Minute)) {
		t.Fatal("reloaded dispatch failover did not preserve cooldown")
	}

	// Auto-return check: depends ONLY on dispatch_failover cooldown, NOT routerFallback.Active.
	conv, _ := seedDedicatedLarkConv(t, sp, h, "oc_return", larkOwner)
	fbWorker := &Worker{
		Name:             "larkx-fb",
		Kind:             "codex",
		Machine:          "",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		Status:           "idle",
		FollowedFallback: true,
		FallbackGen:      1,
		CreatedAt:        now,
	}

	sp.mu.Lock()
	// Even if routerFallback is inactive, worker must stay on backup while dispatch default is cooling.
	sp.routerFallback.Active = false
	if sp.shouldReturnConvWorkerToDispatchLocked(fbWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("must not return to dispatch default while it is still cooling in dispatch_failover")
	}
	// Advance clock past cooldown: even if routerFallback IS active, worker MUST return to dispatch default!
	sp.routerFallback.Active = true
	sp.nowFn = func() time.Time { return now.Add(2 * time.Hour) }
	if !sp.shouldReturnConvWorkerToDispatchLocked(fbWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("idle fallback worker must return to dispatch default once dispatch_failover cooldown expires")
	}
	sp.mu.Unlock()
}

func TestDispatchFailoverOrdinarySpawnDefaultVsExplicitOverride(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"workstation": {ID: "workstation", Online: true, Agents: []string{"claude", "codex"}},
		},
	}
	sp, _, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "claude"
	sp.st.Settings.WorkerMachine = ""
	sp.st.Settings.WorkerAlias = "ccf"
	sp.mu.Unlock()

	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "disp-1", Enabled: true, Kind: "codex", Machine: "workstation", Alias: "cxm"},
	})

	// Put default dispatch channel into cooldown.
	sp.mu.Lock()
	if err := sp.recordDispatchCooldownLocked(primaryDispatchTarget(sp.st.Settings), now, "quota", "429 quota exceeded"); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}

	// 1. Implicit default spawn -> rewrites to disp-1 (codex / workstation / cxm).
	implicitSpec := SpawnSpec{Task: "run checks", Thread: mainThread, Machine: ""}
	if !sp.resolveDefaultDispatchSpecLocked(&implicitSpec) {
		sp.mu.Unlock()
		t.Fatal("implicit default spawn should switch to dispatch fallback slot #1 while primary is cooling")
	}
	if implicitSpec.Kind != "codex" || implicitSpec.Machine != "workstation" || implicitSpec.Alias == nil || *implicitSpec.Alias != "cxm" || !implicitSpec.FollowedFallback {
		sp.mu.Unlock()
		t.Fatalf("rewritten spec = %+v, want codex/workstation/cxm", implicitSpec)
	}

	// 2. Explicit --kind, --alias, --machine, or --model -> NEVER rewritten!
	explicitKind := SpawnSpec{Kind: "claude", Task: "t", Thread: mainThread, Machine: ""}
	if sp.resolveDefaultDispatchSpecLocked(&explicitKind) {
		sp.mu.Unlock()
		t.Fatalf("explicit --kind must not be rewritten: %+v", explicitKind)
	}
	explicitAlias := SpawnSpec{Alias: strPtr("ccf"), Task: "t", Thread: mainThread, Machine: ""}
	if sp.resolveDefaultDispatchSpecLocked(&explicitAlias) {
		sp.mu.Unlock()
		t.Fatalf("explicit --alias must not be rewritten: %+v", explicitAlias)
	}
	noAlias := SpawnSpec{Alias: strPtr(""), Task: "t", Thread: mainThread, Machine: ""}
	if sp.resolveDefaultDispatchSpecLocked(&noAlias) {
		sp.mu.Unlock()
		t.Fatalf("explicit --no-alias must not be rewritten: %+v", noAlias)
	}
	explicitMachine := SpawnSpec{Machine: "", ExplicitMachine: true, Task: "t", Thread: mainThread}
	if sp.resolveDefaultDispatchSpecLocked(&explicitMachine) {
		sp.mu.Unlock()
		t.Fatalf("explicit --machine must not be rewritten: %+v", explicitMachine)
	}
	explicitModel := SpawnSpec{Model: "sonnet", Task: "t", Thread: mainThread, Machine: ""}
	if sp.resolveDefaultDispatchSpecLocked(&explicitModel) {
		sp.mu.Unlock()
		t.Fatalf("explicit --model must not be rewritten: %+v", explicitModel)
	}
	sp.mu.Unlock()
}

func TestDispatchFailoverMenuAPIRejectsRouterSlotsAndSnapshotView(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{
			"macbook": {ID: "macbook", Online: true, Agents: []string{"claude", "codex"}},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	emptyHome := t.TempDir()
	srv.home = emptyHome
	t.Setenv("HOME", emptyHome)
	t.Setenv("ZDOTDIR", emptyHome)
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: "ccf", Kind: "claude"}}}, nil)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// RouterFailover has "backup1" & "backup2"; DispatchFailover has "disp-1" & "disp-2".
	seedDispatchFailover(sp, []RouterFallbackTarget{
		{ID: "disp-1", Enabled: true, Kind: "codex", Machine: "", Alias: "cxm"},
		{ID: "disp-2", Enabled: true, Kind: "antigravity", Machine: "", Alias: "agp"},
	})
	srv.aliases.put("", aliasReport{Aliases: []LauncherAlias{
		{Name: "cxm", Kind: "codex"},
		{Name: "agp", Kind: "agy"},
	}}, nil)

	sp.mu.Lock()
	// Mark disp-1 healthy and disp-2 cooling in dispatch_failover.
	if err := sp.recordDispatchProbeResultsLocked(
		[]routerTargetRef{
			{Kind: "codex", Machine: "", Alias: "cxm"},
			{Kind: "antigravity", Machine: "", Alias: "agp"},
		},
		[]routerQuotaProbe{
			{Status: probeHealthy},
			{Status: probeLimited, Reason: "quota exhausted"},
		},
		nil,
		time.Time{},
		now,
	); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// 1. Snapshot returns dispatch_fallback with enabled, primary, slots, policy, available_machines.
	snap := srv.superStateSnapshot(false, false, nil)
	if snap.DispatchFallback == nil {
		t.Fatal("snapshot missing dispatch_fallback")
	}
	df := snap.DispatchFallback
	if !df.Enabled || len(df.Slots) != 2 {
		t.Fatalf("dispatch_fallback = %+v, want enabled with 2 slots", df)
	}
	if df.Slots[0].ID != "disp-1" || df.Slots[0].Status != probeHealthy {
		t.Fatalf("slot 0 = %+v, want disp-1 healthy", df.Slots[0])
	}
	if df.Slots[1].ID != "disp-2" || df.Slots[1].Status != probeLimited || df.Slots[1].CooldownUntil.IsZero() || df.Slots[1].CooldownReason == "" {
		t.Fatalf("slot 1 = %+v, want disp-2 limited with cooldown_until & cooldown_reason", df.Slots[1])
	}
	if !slices.Contains(df.AvailableMachines, "") || !slices.Contains(df.AvailableMachines, "macbook") {
		t.Fatalf("available_machines = %v, want hub(\"\") and macbook", df.AvailableMachines)
	}

	// 2. Menu API rejects router-only channels ("active", "primary", "backup1") and accepts "disp-1" & "default".
	_, trig := seedDedicatedLarkConv(t, sp, h, "oc_menu_iso", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	for _, rejected := range []string{"active", "primary", "backup1", "backup2"} {
		body, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": rejected})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("channel_id=%q status=%d body=%s, want 400 (must not mix router channels)", rejected, rec.Code, rec.Body.String())
		}
	}

	okBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "disp-1"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("channel_id=disp-1 status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}
}

func TestDispatchFailoverSettingsSaveAndProbeAPIValidation(t *testing.T) {
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{},
	}
	sp, _, srv := newConvRetryTestEnvWithHerdr(t, herdr)

	// Save valid dispatch_failover (even if caller passes auto_restore:true, backend forces it false).
	payload := map[string]any{
		"settings": map[string]any{
			"router_kind": "claude",
			"worker_kind": "codex",
			"dispatch_failover": map[string]any{
				"enabled":                    true,
				"primary_account_mode":       "pool",
				"primary_same_alias_retries": 2,
				"base_cooldown_minutes":      15,
				"respect_reset":              true,
				"max_cooldown_hours":         168,
				"auto_restore":               true,
				"chain": []map[string]any{
					{"id": "dfb_1", "enabled": true, "kind": "claude", "alias": "ccf", "machine": "", "account_mode": "single", "same_alias_max_retries": 0},
				},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	rec := httptest.NewRecorder()
	srv.superSaveSettings(rec, httptest.NewRequest(http.MethodPost, "/api/super/settings", bytes.NewReader(raw)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save settings status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	saved := sp.st.Settings.DispatchFailover
	sp.mu.Unlock()
	if !saved.Enabled || saved.AutoRestore || saved.PrimaryAccountMode != RouterAccountPool || saved.PrimarySameAliasRetries != 2 || len(saved.Chain) != 1 || saved.Chain[0].ID != "dfb_1" {
		t.Fatalf("saved DispatchFailover = %+v", saved)
	}

	// Probe API rejects >3 slots with 400.
	badProbe, _ := json.Marshal(map[string]any{
		"settings": map[string]any{
			"worker_kind": "codex",
			"dispatch_failover": map[string]any{
				"enabled":                    true,
				"primary_account_mode":       "single",
				"primary_same_alias_retries": 0,
				"base_cooldown_minutes":      15,
				"max_cooldown_hours":         168,
				"chain": []map[string]any{
					{"id": "s1", "enabled": true, "kind": "claude", "account_mode": "single"},
					{"id": "s2", "enabled": true, "kind": "codex", "account_mode": "single"},
					{"id": "s3", "enabled": true, "kind": "antigravity", "account_mode": "single"},
					{"id": "s4", "enabled": true, "kind": "claude", "account_mode": "single"},
				},
			},
		},
	})
	rec = httptest.NewRecorder()
	srv.superProbeDispatchFallback(rec, httptest.NewRequest(http.MethodPost, dispatchFallbackAPI+"probe", bytes.NewReader(badProbe)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("probe >3 slots status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
}
