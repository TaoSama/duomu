package duomu

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func newConvRetryTestEnv(t *testing.T) (*Super, *extHost, *Server) {
	t.Helper()
	return newConvRetryTestEnvWithHerdr(t, nil)
}

func newConvRetryTestEnvWithHerdr(t *testing.T, herdr *Herdr) (*Super, *extHost, *Server) {
	t.Helper()
	srv := &Server{herdr: herdr}
	sp, h, _ := newExtTestHubOn(t, srv)
	sp.mu.Lock()
	ensureMap(&sp.lastScreen)
	ensureMap(&sp.lastAnswer)
	ensureMap(&sp.noAgent)
	sp.st.Settings.WorkerKind = "claude"
	sp.st.Settings.WorkerMachine = ""
	sp.st.Settings.WorkerAlias = ""
	sp.st.Settings.RouterKind = "claude"
	sp.st.Settings.RouterMachine = ""
	sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
		{ID: "backup1", Enabled: true, Kind: "codex", Machine: "", Alias: "codex-b1"},
		{ID: "backup2", Enabled: true, Kind: "antigravity", Machine: "", Alias: "agy-b2"},
	}
	sp.mu.Unlock()
	return sp, h, srv
}

func seedDedicatedLarkConv(t *testing.T, sp *Super, h *extHost, chat string, actor string) (InboxConv, *Trigger) {
	t.Helper()
	conv := InboxConv{
		ID:      convID(larkxID, chat),
		Ext:     larkxID,
		Chat:    chat,
		Kind:    chatGroup,
		Name:    "研发讨论群",
		On:      true,
		Anyone:  true,
		Handler: handlerAgent,
	}
	h.store.ensureConv(conv)
	req := &larkRequest{
		Actor:        actor,
		Sender:       "u_member",
		OtherTrigger: actor != larkOwner,
	}
	sp.mu.Lock()
	trig, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "成员A", "请查一下报错", "om_"+chat, "", "")
	trig.WaitForConvWorker = true
	trig.LarkRequest = req
	trig.LarkText = "请查一下报错"
	sp.publishTriggerLocked(trig, th)
	sp.mu.Unlock()
	return conv, trig
}

func TestConvChannelPriorityDispatchFirstThenActiveThenSpare(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// Case 1: Healthy dispatch channel stays primary even when main router is on backup.
	sp.mu.Lock()
	sp.st.Settings.RouterKind = "antigravity"
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 2
	sp.routerFallback.Primary = routerTargetRef{Kind: "antigravity"}
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	sp.routerFallback.Cooldowns = map[string]routerCooldownEntry{
		sp.routerFallback.Primary.key(): {Key: sp.routerFallback.Primary.key(), CooldownEnd: now.Add(time.Hour)},
	}
	dispatch := dispatchConvTarget(sp.st.Settings, h.convMachineWithSuperLocked(larkxID))
	limited := sp.targetKnownQuotaLimitedLocked(dispatch, now)
	sp.mu.Unlock()
	if limited {
		t.Fatalf("healthy dispatch channel %+v must not be treated as quota-limited", dispatch)
	}

	// Case 2: Dispatch channel in cooldown skips to main session's current active channel.
	sp.mu.Lock()
	sp.st.Settings.RouterKind = "claude"
	sp.routerFallback.Primary = routerTargetRef{Kind: "claude"}
	sp.routerFallback.Cooldowns[dispatch.key()] = routerCooldownEntry{
		Key:         dispatch.key(),
		CooldownEnd: now.Add(time.Hour),
	}
	if !sp.targetKnownQuotaLimitedLocked(dispatch, now) {
		sp.mu.Unlock()
		t.Fatalf("dispatch channel %+v should be detected as quota-limited", dispatch)
	}
	picked, ok := sp.pickDedicatedFallbackTargetLocked(dispatch, now)
	sp.mu.Unlock()
	if !ok {
		t.Fatal("expected fallback target when dispatch is quota-limited")
	}
	if picked.Kind != "codex" || picked.Alias != "codex-b1" || !picked.Followed || picked.FallbackGen != 2 {
		t.Fatalf("picked = %+v, want active backup1 (codex/codex-b1, followed=true, gen=2)", picked)
	}

	// Case 3: Active == failed -> read-only borrow backup #1 without mutating sp.routerFallback.
	sp.mu.Lock()
	sp.routerFallback.Active = false
	sp.routerFallback.Phase = ""
	sp.routerFallback.SwitchGen = 2
	sp.routerFallback.Current = routerTargetRef{}
	sp.routerFallback.CurrentSlotID = ""
	sp.routerFallback.Cooldowns = nil
	beforeActive := sp.routerFallback.Active
	beforePhase := sp.routerFallback.Phase
	pickedSpare, ok := sp.pickDedicatedFallbackTargetLocked(dispatch, now)
	afterActive := sp.routerFallback.Active
	afterPhase := sp.routerFallback.Phase
	sp.mu.Unlock()
	if !ok {
		t.Fatal("expected read-only spare #1 borrow when active == failed")
	}
	if pickedSpare.SlotID != "backup1" || pickedSpare.Kind != "codex" || pickedSpare.Alias != "codex-b1" || pickedSpare.FallbackGen != 0 {
		t.Fatalf("pickedSpare = %+v, want backup1 with FallbackGen=0", pickedSpare)
	}
	if beforeActive != afterActive || beforePhase != afterPhase {
		t.Fatalf("sp.routerFallback mutated by dedicated fallback lookup: active %v->%v phase %q->%q", beforeActive, afterActive, beforePhase, afterPhase)
	}
}

func TestPickDedicatedFallbackDoesNotSkipOfflineBackup1ToBackup2(t *testing.T) {
	// Online hub + online node-b2, but backup1 sits on offline node-b1.
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{
			"node-b2": {ID: "node-b2", Online: true, Agents: []string{"claude", "codex", "agy"}},
		},
	}
	sp, _, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
		{ID: "backup1", Enabled: true, Kind: "codex", Machine: "node-b1-offline", Alias: "codex-b1"},
		{ID: "backup2", Enabled: true, Kind: "antigravity", Machine: "node-b2", Alias: "agy-b2"},
	}
	failed := dispatchConvTarget(sp.st.Settings, "")
	picked, ok := sp.pickDedicatedFallbackTargetLocked(failed, now)
	sp.mu.Unlock()
	if ok {
		t.Fatalf("offline backup #1 must NOT silently skip to backup #2, got %+v", picked)
	}
}

func TestDispatchMachineOfflineFallsBackToActiveOrBackup1(t *testing.T) {
	// Dispatch machine is offline, while hub ("") is online with backup1.
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{},
	}
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-offline"}
	h.mu.Unlock()

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_offline", larkOwner)

	// Subcase A: Existing idle worker on offline dispatch machine gets retired so
	// routeExtensionLocked can trigger fallback instead of parking queued forever.
	sp.mu.Lock()
	sp.st.Settings.RouterMachine = ""
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 4
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	w := &Worker{
		Name:         "larkx-offline",
		OwnerSession: true,
		Kind:         "claude",
		Machine:      "node-offline",
		Thread:       conv.threadOf(""),
		Conv:         conv.ID,
		Status:       "idle",
		CreatedAt:    now,
	}
	sp.st.Workers[w.Name] = w
	h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.OwnerWorker = w.Name }) })

	// Pass paused=true so routeExtensionLocked retires w without launching an async goroutine.
	_ = sp.routeExtensionLocked(trig, map[string]liveAgent{}, map[string]bool{"node-offline": true}, true)
	retired := w.Ended || w.BotAgentRetiring
	sp.mu.Unlock()
	if !retired {
		t.Fatal("existing worker on offline dispatch machine must be retired when online active fallback exists")
	}

	// Subcase B: startConvWorker detects offline dispatch machine and falls back
	// to active online channel (hub / codex-b1) via tryAutoFallbackConvLaunch or autoFollow.
	sp.mu.Lock()
	dispatch := dispatchConvTarget(sp.st.Settings, h.convMachineWithSuperLocked(larkxID))
	avail := sp.convTargetAvailableLocked(dispatch, now)
	picked, ok := sp.pickDedicatedFallbackTargetLocked(dispatch, now)
	sp.mu.Unlock()
	if avail {
		t.Fatalf("offline dispatch machine %+v must report unavailable", dispatch)
	}
	if !ok || picked.Machine != "" || picked.Kind != "codex" || picked.Alias != "codex-b1" {
		t.Fatalf("expected fallback to online active channel on hub, got ok=%v picked=%+v", ok, picked)
	}

	// Also verify the line-284 machine-offline guard in startConvWorker falls back cleanly.
	if !sp.tryAutoFallbackConvLaunch(conv, trig, dispatch, "machine node-offline is offline") {
		t.Fatal("tryAutoFallbackConvLaunch must requeue onto online active channel when dispatch machine is offline")
	}
	sp.mu.Lock()
	if trig.Status != "queued" || trig.ConvChannel == nil || trig.ConvChannel.Machine != "" || trig.ConvChannel.Kind != "codex" {
		sp.mu.Unlock()
		t.Fatalf("unexpected trigger after offline dispatch fallback: %+v", trig)
	}
	sp.mu.Unlock()
}

func TestConvAutoFallbackSingleShotNoLoopAndAuthStaysManual(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_auto", larkMember)

	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 5
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	w := &Worker{
		Name:        "larkx-auto",
		Kind:        "claude",
		Machine:     "",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "idle",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	trig.Status = "delivered"
	sp.mu.Unlock()

	if isConvAutoFallbackError("API Error: 401 Unauthorized - please run /login", stopHandOff, false) {
		t.Fatal("401 auth error must not trigger automatic fallback")
	}
	if isConvAutoFallbackError("HTTP 403 Forbidden: quota exceeded", stopQuota, true) {
		t.Fatal("403 auth error must beat hard-quota wording and stay manual")
	}
	if !isConvAutoFallbackError("API Error: 429 quota exceeded, weekly limit reached", stopQuota, true) {
		t.Fatal("hard quota error must be eligible for automatic fallback")
	}

	proveConvTurn(sp, w, trig)
	if !sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
		t.Fatal("first hard-quota failure should auto-fallback once")
	}
	sp.mu.Lock()
	if !trig.ConvFallbackTried || trig.Status != "queued" || !trig.WaitForConvWorker || trig.ConvChannel == nil || trig.ConvChannel.Kind != "codex" || trig.ConvChannel.Alias != "codex-b1" {
		sp.mu.Unlock()
		t.Fatalf("unexpected requeued trigger: %+v", trig)
	}
	if !w.Ended && !w.BotAgentRetiring {
		sp.mu.Unlock()
		t.Fatal("old worker must be ended or retiring after auto-fallback")
	}
	larkDel, allowed := sp.larkDeliveryLocked(trig)
	sp.mu.Unlock()
	if !allowed || larkDel.mode != larkRestricted {
		t.Fatalf("replayed non-owner trigger must keep mode=restricted, got allowed=%v mode=%q", allowed, larkDel.mode)
	}

	// Second failure must NOT loop.
	sp.mu.Lock()
	w2 := &Worker{
		Name:        "larkx-auto-2",
		Kind:        "codex",
		Machine:     "",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "idle",
		CreatedAt:   now.Add(time.Second),
	}
	sp.st.Workers[w2.Name] = w2
	trig.Status = "delivered"
	sp.mu.Unlock()

	proveConvTurn(sp, w2, trig)
	if sp.tryAutoFallbackConv(w2, trig, "API Error: 429 quota exceeded again") {
		t.Fatal("second hard-quota failure must not auto-fallback again")
	}
	sp.markWorkerConvError(w2, "API Error: 429 quota exceeded again", trig.ID)
	sp.mu.Lock()
	if !w2.RuntimeError || w2.LastError == "" || w2.LastFailedTrigger != trig.ID {
		sp.mu.Unlock()
		t.Fatalf("worker error state not recorded: runtime=%v last_error=%q failed_trigger=%q", w2.RuntimeError, w2.LastError, w2.LastFailedTrigger)
	}
	sp.mu.Unlock()
}

func TestConvAuthErrorBeatsHardQuotaInWatchdogAndFallback(t *testing.T) {
	// Watchdog screen detector must NOT treat 403/401 + quota wording as hard quota.
	screen403 := strings.Join([]string{
		"API Error: 403 Forbidden: quota exceeded",
		"Retrying in 10s (attempt 2/5)",
	}, "\n")
	if msg, hit := detectWorkerHardQuotaScreen(screen403, "排查问题"); hit {
		t.Fatalf("403 + quota wording must not trigger watchdog hard-quota detection, got %q", msg)
	}
	screenSplit := strings.Join([]string{
		"Error: HTTP 401 Unauthorized",
		"usage limit reached for this account",
		"Retrying 1/5",
	}, "\n")
	if msg, hit := detectWorkerHardQuotaScreen(screenSplit, "排查问题"); hit {
		t.Fatalf("401 + quota wording across lines must not trigger watchdog hard-quota detection, got %q", msg)
	}

	// Even if failWorkerHardQuota is called directly with 403 + quota text,
	// auto-fallback MUST NOT run; it stays manual with LastFailedTrigger + error notice.
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_403_hq", larkOwner)

	sp.mu.Lock()
	trig.Status = "delivered"
	w := &Worker{
		Name:        "larkx-403",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 403 Forbidden: quota exceeded")

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if trig.ConvFallbackTried || trig.ConvChannel != nil {
		t.Fatalf("403 + quota error must NOT auto-switch channel, got trig=%+v", trig)
	}
	if !w.RuntimeError || w.LastFailedTrigger != trig.ID {
		t.Fatalf("403 failure must keep LastFailedTrigger=%s for manual retry, got %+v", trig.ID, w)
	}
}

func TestFailWorkerHardQuotaDedicatedIsolationAndEndedSnapshotExposure(t *testing.T) {
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	hrd.local.conn.dial = f.dial
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_hq", larkMember)
	pane := f.add("w1", "label", "larkx-hq", "claude", t.TempDir())

	sp.mu.Lock()
	trig.ConvFallbackTried = true
	trig.Status = "delivered"
	w := &Worker{
		Name:        "larkx-hq",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		PaneID:      pane,
		WorkspaceID: "w1",
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	beforeTriggers := len(sp.st.Triggers)
	beforeEntries := len(sp.st.Entries)
	sp.mu.Unlock()

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 额度已用完")

	sp.mu.Lock()
	if !w.Ended || !w.RuntimeError || w.LastError == "" || w.LastFailedTrigger != trig.ID {
		sp.mu.Unlock()
		t.Fatalf("unexpected worker state after hard quota: %+v", w)
	}
	for _, tr := range sp.st.Triggers[beforeTriggers:] {
		if tr.Source == "worker" {
			sp.mu.Unlock()
			t.Fatalf("dedicated hard quota leaked worker trigger to Router: %+v", tr)
		}
	}
	var foundNotice *Entry
	for _, e := range sp.st.Entries[beforeEntries:] {
		if e.Role == "collie" && e.Tone == "error" && e.RetryTrigger == trig.ID && e.RetryExt == larkxID {
			foundNotice = e
			break
		}
	}
	sp.mu.Unlock()
	if foundNotice == nil {
		t.Fatalf("expected human-visible collie error entry with RetryTrigger=%s RetryExt=%s", trig.ID, larkxID)
	}

	// P1-5: Ended dedicated hard-quota worker MUST still expose FailedTrigger
	// in workerSummaries so both top .crew-strip and #worker-error keep the retry entry.
	summaries := srv.workerSummaries([]*Worker{w})
	if len(summaries) != 1 || !summaries[0].Ended || summaries[0].FailedTrigger != trig.ID || summaries[0].LastError == "" {
		t.Fatalf("ended dedicated hard-quota worker lost FailedTrigger in summary: %+v", summaries)
	}
}

func TestFailWorkerHardQuotaDedicatedAutoFallback(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_hq_auto", larkOwner)

	sp.mu.Lock()
	trig.Status = "delivered"
	w := &Worker{
		Name:        "larkx-hq-auto",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	beforeTriggers := len(sp.st.Triggers)
	sp.mu.Unlock()

	proveConvTurn(sp, w, trig)
	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 quota reached")

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !trig.ConvFallbackTried || trig.Status != "queued" || trig.ConvChannel == nil || trig.ConvChannel.Kind != "codex" {
		t.Fatalf("expected auto-fallback requeue onto backup1 codex, got trig=%+v", trig)
	}
	for _, tr := range sp.st.Triggers[beforeTriggers:] {
		if tr.Source == "worker" {
			t.Fatalf("dedicated hard quota leaked worker trigger to Router: %+v", tr)
		}
	}
}

func TestStartConvWorkerFailoverReleasesTokenBeforeWakeAndPreservesNewLock(t *testing.T) {
	herdr := &Herdr{
		local:  &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex", "agy"}},
		remote: map[string]*Machine{},
	}
	sp, h, _ := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	sp.routerWakeCh = make(chan struct{}, 1)

	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.SwitchGen = 3
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	sp.mu.Unlock()

	for i := 0; i < 40; i++ {
		conv, trig := seedDedicatedLarkConv(t, sp, h, fmt.Sprintf("oc_race_%d", i), larkOwner)
		key := conv.convKey("")
		sp.mu.Lock()
		trig.ConvChannel = &convChannelTarget{
			Machine: "node-offline",
			Kind:    "claude",
			Manual:  false,
		}
		trig.ConvFallbackTried = false
		sp.mu.Unlock()

		// Drain any leftover wake notification.
		select {
		case <-sp.routerWakeCh:
		default:
		}

		tok1 := h.startingSeq.Add(1)
		if _, loaded := h.starting.LoadOrStore(key, tok1); loaded {
			t.Fatalf("iter %d: starting lock unexpectedly occupied before launch", i)
		}

		done1 := make(chan struct{})
		go func() {
			defer close(done1)
			h.startConvWorkerWithToken(conv, "", Worker{}, trig, larkBotRoute{}, tok1)
		}()

		// Mirror the real router loop: on each wake try to claim the starting lock.
		// Even if an earlier wake arrived while tok1 was still held (e.g. from
		// requeueConvTriggerLocked), defer must release tok1 before waking again,
		// and goroutine #1 exiting must never delete tok2.
		tok2 := h.startingSeq.Add(1)
		deadline := time.After(3 * time.Second)
		claimed := false
		for !claimed {
			select {
			case <-sp.routerWakeCh:
				var wg sync.WaitGroup
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, loaded := h.starting.LoadOrStore(key, tok2)
					claimed = !loaded
				}()
				wg.Wait()
			case <-deadline:
				t.Fatalf("iter %d: timed out waiting for failover wake after lock release", i)
			}
		}
		<-done1

		got, ok := h.starting.Load(key)
		if !ok || got != tok2 {
			t.Fatalf("iter %d: old startConvWorker deleted newer lock: ok=%v got=%v want=%v", i, ok, got, tok2)
		}
		h.starting.CompareAndDelete(key, tok2)
	}

	// Token-mismatch safeguard: a stale goroutine exiting with tok1 cannot delete tok2.
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_stale_tok", larkOwner)
	key := conv.convKey("")
	sp.mu.Lock()
	trig.ConvChannel = &convChannelTarget{Machine: "node-offline", Kind: "claude", Manual: false}
	sp.mu.Unlock()
	tok1 := h.startingSeq.Add(1)
	tok2 := h.startingSeq.Add(1)
	h.starting.Store(key, tok2)
	h.startConvWorkerWithToken(conv, "", Worker{}, trig, larkBotRoute{}, tok1)
	if got, ok := h.starting.Load(key); !ok || got != tok2 {
		t.Fatalf("stale tok1 exit clobbered tok2: ok=%v got=%v want=%v", ok, got, tok2)
	}
	h.starting.CompareAndDelete(key, tok2)
}
