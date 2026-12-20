package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestDeferPendingRoundTripAndPersistence(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	opt, _ := sp.Reply(mainThread, "移动端离线缓存方案对比稿已就绪，请拍板。", "", []string{"采用方案一", "采用方案二"})
	chk, _ := sp.Reply(mainThread, "日志脱敏规则清单已整理完成，请查阅。", "", nil, true)

	if got := pendingIDs(t, call); !slices.Equal(got, []string{opt.ID, chk.ID}) {
		t.Fatalf("initial pending = %v, want [%s %s]", got, opt.ID, chk.ID)
	}

	// Defer opt card: exits pending, enters pinned with deferred=true and preserved options, never sets Dismissed.
	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": opt.ID, "deferred": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("defer-pending = %d %s", rec.Code, rec.Body.String())
	}
	var deferRes struct {
		OK                bool `json:"ok"`
		Deferred          bool `json:"deferred"`
		Pinned            bool `json:"pinned"`
		AutoPickCancelled bool `json:"auto_pick_cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &deferRes); err != nil {
		t.Fatal(err)
	}
	if !deferRes.OK || !deferRes.Deferred || !deferRes.Pinned || deferRes.AutoPickCancelled {
		t.Fatalf("unexpected defer response: %+v", deferRes)
	}

	if got := pendingIDs(t, call); !slices.Equal(got, []string{chk.ID}) {
		t.Fatalf("pending after defer = %v, want [%s]", got, chk.ID)
	}
	pins := superPinnedSnapshot(t, call)
	if len(pins) != 1 || pins[0].ID != opt.ID || !pins[0].Deferred || !slices.Equal(pins[0].Options, []string{"采用方案一", "采用方案二"}) {
		t.Fatalf("pinned after defer = %+v", pins)
	}
	sp.mu.Lock()
	if sp.st.Dismissed[opt.ID] {
		sp.mu.Unlock()
		t.Fatalf("deferring %s must not mark it Dismissed", opt.ID)
	}
	sp.mu.Unlock()

	// Survives SQLite reload cleanly.
	st, loadErr := loadState(db)
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	sp.mu.Lock()
	sp.st, sp.pinnedCache, sp.heldCache = st, nil, nil
	sp.mu.Unlock()

	if got := pendingIDs(t, call); !slices.Equal(got, []string{chk.ID}) {
		t.Fatalf("pending after reload = %v, want [%s]", got, chk.ID)
	}
	pins = superPinnedSnapshot(t, call)
	if len(pins) != 1 || pins[0].ID != opt.ID || !pins[0].Deferred {
		t.Fatalf("pinned after reload = %+v", pins)
	}

	// Un-defer restores back to pending and removes pin.
	rec = call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": opt.ID, "deferred": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("undefer = %d %s", rec.Code, rec.Body.String())
	}
	var undeferRes struct {
		OK       bool `json:"ok"`
		Deferred bool `json:"deferred"`
		Pinned   bool `json:"pinned"`
		Restored bool `json:"restored"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &undeferRes); err != nil {
		t.Fatal(err)
	}
	if !undeferRes.OK || undeferRes.Deferred || undeferRes.Pinned || !undeferRes.Restored {
		t.Fatalf("unexpected undefer response: %+v", undeferRes)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{opt.ID, chk.ID}) {
		t.Fatalf("pending after undefer = %v, want [%s %s]", got, opt.ID, chk.ID)
	}
	if pins := superPinnedSnapshot(t, call); len(pins) != 0 {
		t.Fatalf("pinned after undefer = %+v, want empty", pins)
	}

	// Defer again, then unpin via /api/super/pin {pinned:false}: must also clear Deferred & restore pending.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": chk.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer check = %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPost, "/api/super/pin", map[string]any{"id": chk.ID, "pinned": false}); rec.Code != http.StatusOK {
		t.Fatalf("unpin deferred = %d %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{opt.ID, chk.ID}) {
		t.Fatalf("pending after /api/super/pin unpin = %v, want [%s %s]", got, opt.ID, chk.ID)
	}
	sp.mu.Lock()
	stillDeferred := sp.st.Deferred[chk.ID]
	sp.mu.Unlock()
	if stillDeferred {
		t.Fatalf("unpinning deferred item left Deferred[%s]=true", chk.ID)
	}
}

func TestDeferPendingAtomicallyCancelsAutoPick(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	entry := createTestAutoPick(t, sp, "压测方案已生成，是否按默认阈值排期？")

	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": entry.ID, "deferred": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("defer-pending = %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		AutoPickCancelled bool `json:"auto_pick_cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.AutoPickCancelled {
		t.Fatal("expected auto_pick_cancelled=true when deferring scheduled auto-pick card")
	}

	// Verify DB persisted both deferred_pending and cancelled auto_pick + disabled timer.
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st, sp.pinnedCache = st, nil
	reloaded, _ := sp.entryLocked(entry.ID)
	timer := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	sp.mu.Unlock()
	if reloaded == nil || reloaded.AutoPick == nil || reloaded.AutoPick.State != autoPickCancelled {
		t.Fatalf("reloaded auto_pick state = %+v, want cancelled", reloaded)
	}
	if timer != nil && timer.Enabled {
		t.Fatalf("auto-pick timer %s remained enabled after defer", timer.ID)
	}

	// Firing timer must fail / not fire.
	if err := fireTestAutoPick(t, sp, reloaded); err == nil {
		t.Fatal("expected cancelled auto-pick timer not to fire")
	}

	// Un-deferring must NOT re-enable the cancelled auto-pick timer.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": entry.ID, "deferred": false}); rec.Code != http.StatusOK {
		t.Fatalf("undefer = %d %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	timerAfter := sp.autoPickTimerLocked(entry.AutoPick.TimerID)
	sp.mu.Unlock()
	if timerAfter != nil && timerAfter.Enabled {
		t.Fatal("un-deferring must not restart a previously cancelled auto-pick timer")
	}
}

func TestDeferPendingMutesAllReminderChainsAndTaskFollowup(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return base }

	entry, _ := sp.Reply(mainThread, "长文架构评审稿，待你细读拍板。", "", []string{"通过", "补充压测"})

	// Queue a 20s coalesced notification for this decision, and bind a TaskFollowup waiting on it.
	sp.mu.Lock()
	sp.st.Settings.NotifyWebhook = "https://example.invalid/hook"
	sp.queueNotifyLocked(entry)
	if len(sp.notifyBuf) == 0 {
		sp.mu.Unlock()
		t.Fatal("expected notifyBuf to hold queued decision notice")
	}
	task := &TaskFollowup{
		Path:     "arch-review",
		Waiting:  true,
		Decision: entry.ID,
		NextAt:   base.Add(25 * time.Hour),
		Manual:   true,
	}
	if sp.st.TaskFollowups == nil {
		sp.st.TaskFollowups = map[string]*TaskFollowup{}
	}
	sp.st.TaskFollowups[task.Path] = task
	sp.mu.Unlock()

	// Defer the card.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": entry.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer = %d %s", rec.Code, rec.Body.String())
	}

	// Advance 48 hours past daily 10:00 reminder & task.NextAt.
	later := base.Add(48 * time.Hour)
	sp.nowFn = func() time.Time { return later }

	// 1. Daily 10:00 reminder chain: excluded.
	sp.mu.Lock()
	remItems, _ := sp.reminderItemsLocked(later)
	if len(remItems) != 0 {
		sp.mu.Unlock()
		t.Fatalf("reminderItemsLocked = %+v, want empty", remItems)
	}
	// 2. 20s coalesced notification guard: decisionOpenLocked returns false so buffered notice is dropped.
	if sp.decisionOpenLocked(entry.ID) {
		sp.mu.Unlock()
		t.Fatal("decisionOpenLocked returned true for deferred item; buffered push/webhook would leak")
	}
	// 3. TaskFollowup (task wait) auto-review: must NOT trigger "decision" review waking Router.
	if reason := sp.taskReviewReasonLocked(task, later, map[string]bool{}, false); reason != "" {
		sp.mu.Unlock()
		t.Fatalf("taskReviewReasonLocked = %q, want empty (must not wake Router)", reason)
	}
	// 4. pendingLocked (drives browser desktop notifications, sidebar badge, mobile quickview, workbench today): empty.
	if pend := sp.pendingLocked(later); len(pend) != 0 {
		sp.mu.Unlock()
		t.Fatalf("pendingLocked = %+v, want empty", pend)
	}
	sp.mu.Unlock()

	// 5. iOS APNs Live Activity state: zero pending decisions.
	live := sp.buildAPNSLiveState(later)
	if live.Decisions != 0 || live.Kind == "decision" {
		t.Fatalf("APNS live state = %+v, want 0 decisions and non-decision kind", live)
	}

	// 6. Attention summary: zero pending / zero over-24h.
	att, err := sp.attentionSummaryAt(context.Background(), 7, later)
	if err != nil {
		t.Fatal(err)
	}
	if att.PendingTotal != 0 || att.PendingOver24h != 0 {
		t.Fatalf("attentionSummary = %+v, want 0 pending", att)
	}
}

func TestDeferPendingExemptsExpiryAndTrimAndAutoUnpinsOnSettlement(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	createdAt := time.Date(2026, 6, 1, 10, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return createdAt }

	opt, _ := sp.Reply(mainThread, "两周后再拍板的长方案", "", []string{"方案 A", "方案 B"})
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": opt.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer = %d %s", rec.Code, rec.Body.String())
	}

	// Push more than keepEntries (600) messages so opt slides out of memory, and advance 14 days (> 7d pendingMaxAge).
	chatter(sp, keepEntries+40)
	sp.flush()
	twoWeeksLater := createdAt.Add(14 * 24 * time.Hour)
	sp.nowFn = func() time.Time { return twoWeeksLater }

	// Reload from DB to verify survival outside the 600-entry window.
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st, sp.pinnedCache, sp.heldCache = st, nil, nil
	inMem := slices.ContainsFunc(sp.st.Entries, func(e *Entry) bool { return e.ID == opt.ID })
	sp.mu.Unlock()
	if inMem {
		t.Fatal("expected deferred entry to have slid out of in-memory 600-entry window")
	}

	pins := superPinnedSnapshot(t, call)
	if len(pins) != 1 || pins[0].ID != opt.ID || !pins[0].Deferred || !slices.Equal(pins[0].Options, []string{"方案 A", "方案 B"}) {
		t.Fatalf("pinned after trim+14d = %+v", pins)
	}
	sp.mu.Lock()
	d := sp.decisionLocked(opt.ID)
	sp.mu.Unlock()
	if d == nil || d.Status != decisionOpen {
		t.Fatalf("decisionLocked after 14d = %+v, want open", d)
	}

	// A non-answer quoted follow-up question must NOT clear the deferred pin.
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "方案 A 的内存开销是多少？", "re": opt.ID}); rec.Code != http.StatusOK {
		t.Fatalf("follow-up say = %d %s", rec.Code, rec.Body.String())
	}
	if pins := superPinnedSnapshot(t, call); len(pins) != 1 || !pins[0].Deferred {
		t.Fatalf("non-answer follow-up should keep deferred pin, got %+v", pins)
	}

	// Picking an option 14 days later settles the card and atomically clears both Deferred and Pinned.
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "方案 A", "re": opt.ID, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("pick option = %d %s", rec.Code, rec.Body.String())
	}
	if pins := superPinnedSnapshot(t, call); len(pins) != 0 {
		t.Fatalf("pinned after option pick = %+v, want empty", pins)
	}
	sp.mu.Lock()
	stillDef := sp.st.Deferred[opt.ID]
	settled := sp.decisionLocked(opt.ID)
	sp.mu.Unlock()
	if stillDef {
		t.Fatal("Deferred flag was not cleared after option pick")
	}
	if settled == nil || settled.Status != decisionDone || settled.Answer == nil || settled.Answer.Choice != "方案 A" {
		t.Fatalf("settled decision = %+v, want done with choice 方案 A", settled)
	}

	// Confirm the auto-unpin persisted to SQLite.
	stAfter, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(stAfter.Pinned) != 0 || len(stAfter.Deferred) != 0 {
		t.Fatalf("reloaded state after settlement: pinned=%v deferred=%v, want empty", stAfter.Pinned, stAfter.Deferred)
	}
}

func TestDeferPendingSettlementPathsAndClearPendingIsolation(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	customOpt, _ := sp.Reply(mainThread, "是否需要补充压测？", "", []string{"需要", "不需要"})
	checkCard, _ := sp.Reply(mainThread, "巡检清单已生成。", "", nil, true)
	normalPend, _ := sp.Reply(mainThread, "普通待确认项", "", []string{"好", "再等等"})

	// Defer customOpt and checkCard; keep normalPend pending.
	for _, id := range []string{customOpt.ID, checkCard.ID} {
		if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": id, "deferred": true}); rec.Code != http.StatusOK {
			t.Fatalf("defer %s = %d %s", id, rec.Code, rec.Body.String())
		}
	}

	// Bulk clear-pending must clear normalPend only, NEVER touching deferred-pinned cards.
	rec := call(http.MethodPost, "/api/super/clear-pending", clearPendingReq{
		PendingIDs: []string{normalPend.ID, customOpt.ID, checkCard.ID},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear-pending = %d %s", rec.Code, rec.Body.String())
	}
	pins := superPinnedSnapshot(t, call)
	if len(pins) != 2 {
		t.Fatalf("clear-pending touched deferred pins: %+v", pins)
	}

	// Custom "自己写" answer (answer: true) auto-clears deferred pin.
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": "先压核心接口即可", "re": customOpt.ID, "answer": true, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("custom answer = %d %s", rec.Code, rec.Body.String())
	}
	// Dismissing ("已看" / "忽略") deferred --check card auto-clears deferred pin.
	if rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": checkCard.ID}); rec.Code != http.StatusOK {
		t.Fatalf("dismiss deferred check = %d %s", rec.Code, rec.Body.String())
	}
	if pins := superPinnedSnapshot(t, call); len(pins) != 0 {
		t.Fatalf("pinned after custom answer + check dismiss = %+v, want empty", pins)
	}
}

func TestDeferPendingLeaderDecisionAndNonClosure(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)

	// Topic with one pending card: deferring must NOT close the topic.
	topicEntry, _, err := sp.replyWithAutoPick(mainThread, "话题待确认", "", []string{"继续", "暂缓"}, false, nil, nil, "", "", "缓存优化", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": topicEntry.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer topic entry = %d %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	if !sp.topicDoneAt["缓存优化"].IsZero() {
		sp.mu.Unlock()
		t.Fatalf("deferring pending entry wrongly marked topic done: %v", sp.topicDoneAt["缓存优化"])
	}
	sp.mu.Unlock()

	// Leader-decision (require_choice=true): defer is allowed, dismiss is still rejected with 409,
	// and answering clears the deferred pin.
	sp.mu.Lock()
	if sp.leaders.runs == nil {
		sp.leaders.runs = map[string]leaderRun{}
	}
	leaderEntry := &Entry{
		ID:      sp.st.nextID("e"),
		Role:    "collie",
		Thread:  mainThread,
		Tone:    "leader-decision",
		Ref:     "lead-1",
		Text:    "Leader 任务已到关键节点，请决定是否继续。",
		Options: []string{leaderExtend, leaderStop},
		At:      sp.now(),
	}
	run := leaderRun{
		ID:           "lead-1",
		State:        "waiting_human",
		Decision:     leaderEntry.ID,
		DecisionFrom: "running",
	}
	if err := sp.saveLeaderLocked(&run, nil, leaderEntry); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": leaderEntry.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer leader-decision = %d %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); slices.Contains(got, leaderEntry.ID) {
		t.Fatalf("deferred leader-decision remained in pending: %v", got)
	}
	pins := superPinnedSnapshot(t, call)
	foundLeader := false
	for _, p := range pins {
		if p.ID == leaderEntry.ID && p.Deferred && p.RequireChoice {
			foundLeader = true
		}
	}
	if !foundLeader {
		t.Fatalf("expected deferred leader-decision with require_choice=true in pinned, got %+v", pins)
	}
	if rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": leaderEntry.ID}); rec.Code != http.StatusConflict {
		t.Fatalf("dismiss leader-decision = %d, want 409", rec.Code)
	}
	if rec := call(http.MethodPost, "/api/super/say", map[string]any{"text": leaderStop, "re": leaderEntry.ID, "pick": true}); rec.Code != http.StatusOK {
		t.Fatalf("answer leader-decision = %d %s", rec.Code, rec.Body.String())
	}
	for _, p := range superPinnedSnapshot(t, call) {
		if p.ID == leaderEntry.ID {
			t.Fatalf("leader-decision pin was not cleared on settlement: %+v", p)
		}
	}
}
