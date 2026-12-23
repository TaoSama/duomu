package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func newConvRetryTestEnv(t *testing.T) (*Super, *extHost, *Server) {
	t.Helper()
	srv := &Server{}
	sp, h, _ := newExtTestHubOn(t, srv)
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
	trig, th := sp.prepareTriggerLocked(larkSource, conv.threadOf(""), "成员A", "请查一下报错", "om_1", "", "")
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

	// Case 1: Dispatch channel (claude) is healthy while main router is on backup1 (codex)
	// whose primary was a DIFFERENT channel (agy). Dispatch is NOT in cooldown, so
	// fresh dedicated launch must stay on dispatch channel first.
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
	dispatch := dispatchConvTarget(sp.st.Settings, h.convMachine(larkxID))
	limited := sp.targetKnownQuotaLimitedLocked(dispatch, now)
	sp.mu.Unlock()
	if limited {
		t.Fatalf("healthy dispatch channel %+v must not be treated as quota-limited", dispatch)
	}

	// Case 2: Dispatch channel (claude) matches a hard-limited primary channel in cooldown.
	// Fresh launch skips dispatch and follows main session's current active channel (backup1).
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

	// Case 3: Main session is STILL on primary (claude == failed dispatch channel).
	// pickDedicatedFallbackTargetLocked must read-only borrow backup chain #1
	// without mutating sp.routerFallback.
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

func TestConvAutoFallbackSingleShotNoLoopAndAuthStaysManual(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_auto", larkMember)

	// Mark main router active on backup1 so auto-fallback prefers current active channel.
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

	// Auth errors (401/403) MUST NOT auto-fallback.
	if isConvAutoFallbackError("API Error: 401 Unauthorized - please run /login", stopHandOff, false) {
		t.Fatal("401 auth error must not trigger automatic fallback")
	}
	if isConvAutoFallbackError("HTTP 403 Forbidden: invalid api key", stopHandOff, false) {
		t.Fatal("403 auth error must not trigger automatic fallback")
	}
	// Hard quota MUST be eligible for automatic fallback.
	if !isConvAutoFallbackError("API Error: 429 quota exceeded, weekly limit reached", stopQuota, true) {
		t.Fatal("hard quota error must be eligible for automatic fallback")
	}

	// First hard-quota failure triggers single-shot auto-fallback.
	if !sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
		t.Fatal("first hard-quota failure should auto-fallback once")
	}
	sp.mu.Lock()
	if !trig.ConvFallbackTried {
		sp.mu.Unlock()
		t.Fatal("expected ConvFallbackTried=true after auto-fallback")
	}
	if trig.Status != "queued" || !trig.WaitForConvWorker || trig.ConvChannel == nil || trig.ConvChannel.Kind != "codex" || trig.ConvChannel.Alias != "codex-b1" {
		sp.mu.Unlock()
		t.Fatalf("unexpected requeued trigger: %+v", trig)
	}
	if !w.Ended && !w.BotAgentRetiring {
		sp.mu.Unlock()
		t.Fatal("old worker must be ended or retiring after auto-fallback")
	}
	// Verify mode=restricted is still enforced on replayed trigger!
	larkDel, allowed := sp.larkDeliveryLocked(trig)
	sp.mu.Unlock()
	if !allowed || larkDel.mode != larkRestricted {
		t.Fatalf("replayed non-owner trigger must keep mode=restricted, got allowed=%v mode=%q", allowed, larkDel.mode)
	}

	// Second failure on the fallback worker MUST NOT auto-fallback again (no infinite loop).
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

	if sp.tryAutoFallbackConv(w2, trig, "API Error: 429 quota exceeded again") {
		t.Fatal("second hard-quota failure must not auto-fallback again")
	}
	// Recording error must populate LastError and LastFailedTrigger (fixes missing #worker-error bug).
	sp.markWorkerConvError(w2, "API Error: 429 quota exceeded again", trig.ID)
	sp.mu.Lock()
	if !w2.RuntimeError || w2.LastError == "" || w2.LastFailedTrigger != trig.ID {
		sp.mu.Unlock()
		t.Fatalf("worker error state not recorded: runtime=%v last_error=%q failed_trigger=%q", w2.RuntimeError, w2.LastError, w2.LastFailedTrigger)
	}
	sp.mu.Unlock()
}

func TestFailWorkerHardQuotaDedicatedNeverLeaksToRouter(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_hq", larkMember)

	// Case 1: Exhausted fallback (ConvFallbackTried already true) -> failWorkerHardQuota
	// must NOT emit any worker trigger to Router, and MUST write LastError + notifyConvError with RetryTrigger.
	sp.mu.Lock()
	trig.ConvFallbackTried = true
	trig.Status = "delivered"
	w := &Worker{
		Name:        "larkx-hq",
		Kind:        "claude",
		Thread:      conv.threadOf(""),
		Conv:        conv.ID,
		ConvTrigger: trig.ID,
		Status:      "working",
		CreatedAt:   now,
	}
	sp.st.Workers[w.Name] = w
	beforeTriggers := len(sp.st.Triggers)
	beforeEntries := len(sp.st.Entries)
	sp.mu.Unlock()

	sp.failWorkerHardQuota(context.Background(), w, "API Error: 429 额度已用完")

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !w.Ended || !w.RuntimeError || w.LastError == "" || w.LastFailedTrigger != trig.ID {
		t.Fatalf("unexpected worker state after hard quota: %+v", w)
	}
	for _, tr := range sp.st.Triggers[beforeTriggers:] {
		if tr.Source == "worker" {
			t.Fatalf("dedicated hard quota leaked worker trigger to Router: %+v", tr)
		}
	}
	var foundNotice *Entry
	for _, e := range sp.st.Entries[beforeEntries:] {
		if e.Role == "collie" && e.Tone == "error" && e.RetryTrigger == trig.ID {
			foundNotice = e
			break
		}
	}
	if foundNotice == nil {
		t.Fatalf("expected human-visible collie error entry with RetryTrigger=%s, got entries=%+v", trig.ID, sp.st.Entries[beforeEntries:])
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

func TestOutboxTriggerDedupBlocksDuplicateSendAndReplay(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_dedup", larkOwner)

	// 1. First non-watch KindAnswer succeeds.
	o1 := &OutboxItem{
		Ref: "ref-1", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "首次答复", Trigger: trig.ID, State: outPending, At: time.Now(),
	}
	if err := h.saveThreadReply(o1, conv.threadOf(""), true); err != nil {
		t.Fatalf("first saveThreadReply failed: %v", err)
	}
	// 2. Second non-watch KindAnswer for same trigger is rejected with errDuplicateTriggerReply.
	o2 := &OutboxItem{
		Ref: "ref-2", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "重复答复", Trigger: trig.ID, State: outPending, At: time.Now(),
	}
	if err := h.saveThreadReply(o2, conv.threadOf(""), true); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("second saveThreadReply err=%v, want errDuplicateTriggerReply", err)
	}
	// 3. Auto-fallback also refuses when an active outbox answer exists.
	sp.mu.Lock()
	w := &Worker{Name: "larkx-dedup", Kind: "claude", Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: time.Now()}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	if sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
		t.Fatal("auto-fallback must refuse when outbox already has active answer for trigger")
	}
	// 4. Manual API returns 409 Conflict when outbox already has active answer.
	body, _ := json.Marshal(map[string]string{
		"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("manual retry with active outbox status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}

	// 5. If the previous outbox row failed, a new answer is allowed again.
	o1.State = extproto.DeliveryFailed
	if err := h.store.putOut(o1); err != nil {
		t.Fatal(err)
	}
	if err := h.saveThreadReply(o2, conv.threadOf(""), true); err != nil {
		t.Fatalf("saveThreadReply after failed outbox row should succeed, got: %v", err)
	}
}

func TestManualConvRetryChannelAPIStickinessAndRecovery(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_manual", larkMember)

	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	// Simulate pruned trigger from in-memory slice (still in SQLite).
	sp.st.Triggers = nil
	old := &Worker{
		Name:              "larkx-old",
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		RuntimeError:      true,
		LastError:         "API Error: 401 Unauthorized",
		LastFailedTrigger: trig.ID,
		CreatedAt:         now,
	}
	sp.st.Workers[old.Name] = old
	sp.mu.Unlock()

	// Unknown channel -> 400.
	badBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "nonexistent"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown channel status=%d, want 400", rec.Code)
	}

	// Valid manual switch to backup1 while main is on primary (!rt.Active) -> 202.
	okBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": old.Name, "channel_id": "backup1"})
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid manual retry status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	requeued := sp.st.trigger(trig.ID)
	if requeued == nil || requeued.Status != "queued" || !requeued.WaitForConvWorker || requeued.PendingWorking {
		sp.mu.Unlock()
		t.Fatalf("requeued trigger invalid: %+v", requeued)
	}
	if requeued.ConvChannel == nil || !requeued.ConvChannel.Manual || requeued.ConvChannel.Kind != "codex" || requeued.ConvChannel.Alias != "codex-b1" {
		sp.mu.Unlock()
		t.Fatalf("ConvChannel = %+v, want manual backup1", requeued.ConvChannel)
	}
	if !requeued.ConvChannel.Followed || requeued.ConvChannel.FallbackGen != 0 {
		sp.mu.Unlock()
		t.Fatalf("manual switch while main on primary must set Followed=true, FallbackGen=0; got %+v", requeued.ConvChannel)
	}
	if old.RuntimeError || old.LastFailedTrigger != "" || (!old.Ended && !old.BotAgentRetiring) {
		sp.mu.Unlock()
		t.Fatalf("old worker not cleaned/retired: %+v", old)
	}

	// Stickiness check: worker spawned from manual switch when !rt.Active (FollowedFallback=true, FallbackGen=0)
	// must NOT be prematurely retired on next follow-up message (reused until 12h idle GC / stop).
	manualWorker := &Worker{
		Name:             "larkx-manual",
		Kind:             "codex",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		Status:           "idle",
		FollowedFallback: true,
		FallbackGen:      0,
		Session:          "sess-backup1",
		CreatedAt:        now.Add(time.Second),
	}
	if sp.shouldReturnConvWorkerToDispatchLocked(manualWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("manual-switched worker (FallbackGen=0) must stay reused until 12h idle GC/stop")
	}

	// Recovery check: worker spawned during active fallback (FollowedFallback=true, FallbackGen=3)
	// stays reused while rt.Active==true, and returns to dispatch once !rt.Active && idle.
	fallbackWorker := &Worker{
		Name:             "larkx-fb",
		Kind:             "codex",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		Status:           "idle",
		FollowedFallback: true,
		FallbackGen:      3,
		CreatedAt:        now.Add(2 * time.Second),
	}
	sp.routerFallback.Active = true
	if sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("fallback worker must stay reused while main router is still in backup")
	}
	sp.routerFallback.Active = false
	fallbackWorker.ConvTrigger = "t-inflight"
	if sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("must not retire fallback worker during an in-flight turn")
	}
	fallbackWorker.ConvTrigger = ""
	if !sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("idle fallback worker should return to dispatch once main router restored")
	}

	// Revoked Feishu authorization -> 403 Forbidden.
	h.store.update(conv.ID, func(c *InboxConv) { c.Anyone = false })
	sp.mu.Unlock()

	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked lark auth status=%d body=%s, want 403", rec.Code, rec.Body.String())
	}
}

func TestSuperSnapshotExposesConvFailedTriggerAndFallbackSlotDetails(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_snap", larkOwner)

	sp.mu.Lock()
	sp.routerFallback.Active = true
	sp.routerFallback.Phase = fallbackActive
	sp.routerFallback.Current = sp.st.Settings.RouterFailover.Chain[0].target()
	sp.routerFallback.CurrentSlotID = "backup1"
	w := &Worker{
		Name:              "larkx-snap",
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		RuntimeError:      true,
		LastError:         "API Error: 429 quota exceeded",
		LastFailedTrigger: trig.ID,
		CreatedAt:         now,
	}
	sp.st.Workers[w.Name] = w
	fbView := sp.routerFallbackViewLocked(now)
	sp.mu.Unlock()

	if fbView == nil || len(fbView.Slots) != 2 {
		t.Fatalf("fallback slots = %+v, want 2 slots", fbView)
	}
	if fbView.Slots[0].Kind != "codex" || fbView.Slots[0].Alias != "codex-b1" || fbView.Slots[0].Number != 1 {
		t.Fatalf("slot[0] missing channel metadata: %+v", fbView.Slots[0])
	}
	summaries := srv.workerSummaries([]*Worker{w})
	if len(summaries) != 1 || summaries[0].FailedTrigger != trig.ID || summaries[0].ConvName != "研发讨论群" || !strings.Contains(summaries[0].LastError, "429") {
		t.Fatalf("workerSummary = %+v, want FailedTrigger=%s ConvName=研发讨论群", summaries, trig.ID)
	}
}
