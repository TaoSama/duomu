package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestDeferPendingUnpinAfterSevenDaysRestoresActivePending(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	card, _ := sp.Reply(mainThread, "超 7 天退钉恢复测试", "", []string{"方案 A", "方案 B"})
	// Align card.At with the injected test clock so age calculations are deterministic.
	sp.mu.Lock()
	card.At = now
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": card.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer = %d %s", rec.Code, rec.Body.String())
	}

	// Push card outside the 600-entry memory window AND advance past 7 days.
	sp.mu.Lock()
	for i := 0; i < keepEntries+10; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("filler %d", i),
			At:     now.Add(time.Duration(i+1) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	sp.holdPendingLocked(now)
	sp.st.trim()
	sp.mu.Unlock()
	sp.flush()

	now = now.Add(pendingMaxAge + 72*time.Hour)
	if !askExpired(card, now) {
		t.Fatalf("expected card created at %v to be expired before un-defer at %v", card.At, now)
	}

	// Un-deferring after >7 days must restore card into active pending & Held (not expire it!).
	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": card.ID, "deferred": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("un-defer after 7d = %d %s", rec.Code, rec.Body.String())
	}
	var out deferPendingResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Restored || out.Deferred || out.Pinned {
		t.Fatalf("un-defer after 7d result = %+v, want restored=true deferred=false pinned=false", out)
	}
	if got := pendingIDs(t, call); !slices.Contains(got, card.ID) {
		t.Fatalf("card missing from pending after >7d un-defer: %v", got)
	}
	sp.mu.Lock()
	d := sp.decisionLocked(card.ID)
	sp.mu.Unlock()
	if d == nil || d.Status != decisionOpen {
		t.Fatalf("decision after >7d un-defer = %+v, want open", d)
	}

	// Reload from SQLite: restored window survives restart and expires cleanly after a fresh 7d window.
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	tResumed := now
	sp2 := &Super{s: &Server{token: "t", home: sp.dir}, db: db, dir: sp.dir, st: reloaded, subs: map[chan struct{}]bool{}, nowFn: func() time.Time { return tResumed }}
	sp2.mu.Lock()
	pendBeforeEdge := sp2.pendingLocked(tResumed.Add(pendingMaxAge - time.Second))
	pendAfterEdge := sp2.pendingLocked(tResumed.Add(pendingMaxAge + time.Second))
	sp2.mu.Unlock()
	foundBeforeEdge := false
	for _, p := range pendBeforeEdge {
		if p.ID == card.ID {
			foundBeforeEdge = true
		}
	}
	if !foundBeforeEdge {
		t.Fatalf("restored >7d card lost before 7d-1s boundary after SQLite reload: %+v", pendBeforeEdge)
	}
	for _, p := range pendAfterEdge {
		if p.ID == card.ID {
			t.Fatalf("restored card should expire after 7d+1s boundary: %+v", pendAfterEdge)
		}
	}
}

func TestDeferPendingProtectedAtMaxPinnedCapAndAtomicRestoreOnAllDeferredCap(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// Part A: A deferred confirmation card must NOT be evicted by ordinary pins past maxPinned.
	deferredCard, _ := sp.Reply(mainThread, "满200保护测试卡", "", []string{"同意", "拒绝"})
	sp.mu.Lock()
	deferredCard.At = now
	sp.changed()
	sp.mu.Unlock()
	sp.flush()
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": deferredCard.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer = %d %s", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	normalIDs := make([]string, 0, maxPinned+4)
	for i := 0; i < maxPinned+4; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   fmt.Sprintf("normal-pin-%d", i),
			At:     now.Add(time.Duration(i+1) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		normalIDs = append(normalIDs, e.ID)
	}
	sp.st.Pinned = append(sp.st.Pinned, normalIDs[:maxPinned-1]...)
	sp.mu.Unlock()
	sp.flush()

	for _, nid := range normalIDs[maxPinned-1:] {
		if err := sp.Pin(nid, true); err != nil {
			t.Fatalf("Pin(%s): %v", nid, err)
		}
	}
	pins := superPinnedSnapshot(t, call)
	if len(pins) != maxPinned {
		t.Fatalf("pinned len = %d, want %d", len(pins), maxPinned)
	}
	protected := false
	for _, p := range pins {
		if p.ID == deferredCard.ID && p.Deferred {
			protected = true
		}
	}
	if !protected {
		t.Fatalf("deferred confirmation card was evicted by ordinary pins")
	}

	// Part B: When ALL maxPinned slots are open deferred cards, adding one more pin
	// atomically restores the evicted oldest deferred card back into Pending + Held.
	sp.mu.Lock()
	sp.st.Pinned = []string{deferredCard.ID}
	sp.st.Deferred = map[string]bool{deferredCard.ID: true}
	for i := 0; i < maxPinned-1; i++ {
		e := &Entry{
			ID:      sp.st.nextID("e"),
			Role:    "collie",
			Thread:  mainThread,
			Text:    fmt.Sprintf("def-card-%d", i),
			Options: []string{"A", "B"},
			At:      now.Add(time.Duration(i+10) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		sp.st.Pinned = append(sp.st.Pinned, e.ID)
		sp.st.Deferred[e.ID] = true
	}
	// Push deferredCard outside the 600-entry memory window & advance >7 days.
	for i := 0; i < keepEntries+5; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("pad-%d", i),
			At:     now.Add(time.Duration(i+500) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	extra := sp.addEntryReplyLocked("collie", mainThread, "extra-normal-pin", "", "", nil, nil, false)
	sp.mu.Unlock()
	sp.flush()

	now = now.Add(pendingMaxAge + 48*time.Hour)
	if err := sp.Pin(extra.ID, true); err != nil {
		t.Fatalf("Pin overflow over all-deferred cap: %v", err)
	}
	if got := pendingIDs(t, call); !slices.Contains(got, deferredCard.ID) {
		t.Fatalf("evicted open deferred card was NOT restored to pending: %v", got)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reloaded.Held, deferredCard.ID) {
		t.Fatalf("evicted open deferred card missing from persisted Held: %v", reloaded.Held)
	}
}

func TestDeferPendingBlocksTaskWaitRebindAndFailedReviewRetry(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	q1, _ := sp.Reply(mainThread, "原问题 Q1", "", []string{"是", "否"})
	q2, _ := sp.Reply(mainThread, "新问题 Q2", "", []string{"继续", "停止"})

	taskPath := "tasks/rebind-test.md"
	sp.mu.Lock()
	if sp.st.TaskFollowups == nil {
		sp.st.TaskFollowups = map[string]*TaskFollowup{}
	}
	sp.st.TaskFollowups[taskPath] = &TaskFollowup{
		Path:   taskPath,
		NextAt: now.Add(time.Hour),
	}
	sp.mu.Unlock()
	if _, err := sp.updateTaskAt(TaskUpdate{
		Path:     taskPath,
		Action:   "wait",
		Decision: q1.ID,
		At:       now.Add(2 * time.Hour),
	}, now); err != nil {
		t.Fatalf("bind q1: %v", err)
	}
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": q1.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer q1 = %d %s", rec.Code, rec.Body.String())
	}

	// Attempting to rebind task wait to Q2 while Q1 is deferred MUST be rejected.
	if _, err := sp.updateTaskAt(TaskUpdate{
		Path:     taskPath,
		Action:   "wait",
		Decision: q2.ID,
		At:       now.Add(4 * time.Hour),
	}, now); err == nil {
		t.Fatalf("expected rebind to Q2 while Q1 is deferred to fail")
	}
	sp.mu.Lock()
	dq1 := sp.decisionLocked(q1.ID)
	sp.mu.Unlock()
	if dq1 == nil || dq1.Status != decisionOpen {
		t.Fatalf("q1 decision after rejected rebind = %+v, want open", dq1)
	}

	// Existing failed "decision" review trigger must NOT retry while decision is deferred.
	sp.mu.Lock()
	failedTrig := &Trigger{
		ID:     sp.st.nextID("t"),
		Source: taskFollowupSource,
		Thread: mainThread,
		Status: "failed",
		At:     now.Add(-time.Hour),
	}
	sp.st.Triggers = append(sp.st.Triggers, failedTrig)
	task := sp.st.TaskFollowups[taskPath]
	task.Review = failedTrig.ID
	task.ReviewKind = "decision"
	task.ReviewAt = now.Add(-taskReviewRetry - time.Minute)
	task.ReviewRetried = false
	reason := sp.taskReviewReasonLocked(task, now.Add(24*time.Hour), map[string]bool{}, false)
	sp.mu.Unlock()
	if reason != "" {
		t.Fatalf("taskReviewReasonLocked retried failed review for deferred decision: %q", reason)
	}
}

func TestDeferPendingFiltersAndDropsAlreadyQueuedDailyReminder(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 10, 5, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	var delivered []string
	var mu sync.Mutex
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		delivered = append(delivered, fmt.Sprint(payload["text"]))
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer hook.Close()

	sp.mu.Lock()
	sp.st.Settings.NotifyWebhook = hook.URL
	sp.mu.Unlock()

	cardA, _ := sp.Reply(mainThread, "旧审批卡 ALPHA", "", []string{"同意", "拒绝"})
	cardB, _ := sp.Reply(mainThread, "旧审批卡 BETA", "", []string{"同意", "拒绝"})
	sp.mu.Lock()
	for _, e := range sp.st.Entries {
		if e.ID == cardA.ID || e.ID == cardB.ID {
			e.At = now.Add(-30 * time.Hour)
		}
	}
	sp.notifyBuf = nil
	sp.remindPendingLocked(now)
	sp.mu.Unlock()

	// Defer cardA AFTER daily reminder was already queued in notifyBuf, BEFORE flush.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": cardA.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer cardA = %d %s", rec.Code, rec.Body.String())
	}
	sp.sendNotificationsForce(true)

	mu.Lock()
	got1 := slices.Clone(delivered)
	delivered = nil
	mu.Unlock()
	if len(got1) != 1 || strings.Contains(got1[0], "ALPHA") || !strings.Contains(got1[0], "BETA") {
		t.Fatalf("flushed daily reminder after deferring A = %+v, want only BETA", got1)
	}

	// Re-queue reminder for cardB only, defer cardB before flush -> MUST drop completely.
	sp.mu.Lock()
	sp.st.RemindedAt = time.Time{}
	sp.remindLookAt = time.Time{}
	sp.notifyBuf = nil
	sp.remindPendingLocked(now)
	sp.mu.Unlock()

	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": cardB.ID, "deferred": true}); rec.Code != http.StatusOK {
		t.Fatalf("defer cardB = %d %s", rec.Code, rec.Body.String())
	}
	sp.sendNotificationsForce(true)

	mu.Lock()
	got2 := slices.Clone(delivered)
	mu.Unlock()
	if len(got2) != 0 {
		t.Fatalf("expected queued daily reminder to be dropped completely when all items deferred, got %+v", got2)
	}
}

func TestDeferPendingCoversManagedWorkerAndExternalPaneAsks(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// 1. Managed worker blocked on terminal approval dialog (e.Ask != nil).
	paneW := "w9:p1"
	sigW := "sig-worker-approval"
	sp.mu.Lock()
	sp.st.Workers["worker-a"] = &Worker{
		Name:   "worker-a",
		PaneID: paneW,
		Status: "blocked",
		Thread: mainThread,
	}
	askEntry := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "event",
		Thread: mainThread,
		Tone:   "blocked",
		Ref:    "worker-a",
		Text:   "worker-a 等待权限审批",
		At:     now.Add(-26 * time.Hour),
		Ask: &DialogAsk{
			Pane:    paneW,
			Sig:     sigW,
			Choices: []string{"允许一次", "拒绝"},
		},
	}
	sp.st.Entries = append(sp.st.Entries, askEntry)
	sp.mu.Unlock()
	sp.flush()

	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane":     paneW,
		"sig":      sigW,
		"summary":  "worker-a：允许执行脚本？",
		"choices":  []string{"允许一次", "拒绝"},
		"deferred": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("defer managed pane = %d %s", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	if !sp.isAskMutedLocked(paneW, sigW) {
		sp.mu.Unlock()
		t.Fatalf("expected managed pane to be ask-muted after defer")
	}
	if sp.decisionOpenLocked(askEntry.ID) {
		sp.mu.Unlock()
		t.Fatalf("expected decisionOpenLocked=false for deferred managed pane ask")
	}
	sp.mu.Unlock()

	pins := superPinnedSnapshot(t, call)
	foundPanePin := false
	for _, p := range pins {
		if p.ID == panePinID(paneW) && p.Pane == paneW && p.Deferred && len(p.Options) == 2 {
			foundPanePin = true
		}
	}
	if !foundPanePin {
		t.Fatalf("managed pane missing from pinned snapshot: %+v", pins)
	}

	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if ma, ok := reloaded.MutedAsks[paneW]; !ok || !ma.Deferred || ma.Sig != sigW {
		t.Fatalf("reloaded MutedAsks[%s] = %+v, want Deferred=true Sig=%q", paneW, ma, sigW)
	}

	// Answering the dialog automatically clears the deferred pane pin.
	sp.mu.Lock()
	sp.settleAskLocked(paneW, "允许一次", byYou)
	sp.mu.Unlock()
	if pinsAfter := superPinnedSnapshot(t, call); len(pinsAfter) != 0 {
		t.Fatalf("expected deferred pane pin to auto-clear on settleAskLocked, got %+v", pinsAfter)
	}

	// 2. External non-worker pane approval dialog deferred by pane+sig and unpinned via /api/super/pin.
	paneExt := "ext-4:p1"
	sigExt := "sig-ext-approval"
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane":     paneExt,
		"sig":      sigExt,
		"summary":  "external-cli：确认运行迁移？",
		"choices":  []string{"继续", "取消"},
		"deferred": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("defer external pane = %d %s", rec.Code, rec.Body.String())
	}
	pinsExt := superPinnedSnapshot(t, call)
	if len(pinsExt) != 1 || pinsExt[0].ID != panePinID(paneExt) || !pinsExt[0].Deferred {
		t.Fatalf("external pane pin = %+v", pinsExt)
	}
	if rec := call(http.MethodPost, "/api/super/pin", map[string]any{"id": panePinID(paneExt), "pinned": false}); rec.Code != http.StatusOK {
		t.Fatalf("unpin external pane = %d %s", rec.Code, rec.Body.String())
	}
	if pinsFinal := superPinnedSnapshot(t, call); len(pinsFinal) != 0 {
		t.Fatalf("expected external pane pin cleared after unpin, got %+v", pinsFinal)
	}
}

func TestDeferPendingFullCapPinWriteFailureRejectsAndPreservesConsistency(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// Fill all maxPinned slots with open deferred confirmation cards.
	sp.mu.Lock()
	firstID := ""
	for i := 0; i < maxPinned; i++ {
		e := &Entry{
			ID:      sp.st.nextID("e"),
			Role:    "collie",
			Thread:  mainThread,
			Text:    fmt.Sprintf("full-def-%d", i),
			Options: []string{"A", "B"},
			At:      now.Add(time.Duration(i) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		sp.st.Pinned = append(sp.st.Pinned, e.ID)
		sp.st.Deferred[e.ID] = true
		if i == 0 {
			firstID = e.ID
		}
	}
	extra := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "collie",
		Thread: mainThread,
		Text:   "ordinary-pin-201",
		At:     now.Add(time.Hour),
	}
	sp.st.Entries = append(sp.st.Entries, extra)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Inject SQLite write failure on kv.pinned updates.
	if _, err := db.Exec(`CREATE TRIGGER fail_pinned_write BEFORE UPDATE ON kv WHEN NEW.k = 'pinned' BEGIN SELECT RAISE(ABORT, 'inject pinned write failure'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	rec := call(http.MethodPost, "/api/super/pin", map[string]any{"id": extra.ID, "pinned": true})
	if rec.Code == http.StatusOK || rec.Code == http.StatusNotFound {
		t.Fatalf("pin on DB write failure = HTTP %d %s, want 5xx error (not 200 or 404)", rec.Code, rec.Body.String())
	}

	// Memory and disk must remain strictly identical (no split-brain).
	sp.mu.Lock()
	memDeferred := sp.st.Deferred[firstID]
	_, memResumed := sp.st.PendingResumed[firstID]
	memHasExtra := slices.Contains(sp.st.Pinned, extra.ID)
	memHasFirst := slices.Contains(sp.st.Pinned, firstID)
	sp.mu.Unlock()
	if !memDeferred || memResumed || memHasExtra || !memHasFirst {
		t.Fatalf("in-memory state mutated despite SQLite write failure: deferred=%v resumed=%v hasExtra=%v hasFirst=%v", memDeferred, memResumed, memHasExtra, memHasFirst)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Deferred[firstID] || !reloaded.PendingResumed[firstID].IsZero() || slices.Contains(reloaded.Pinned, extra.ID) || !slices.Contains(reloaded.Pinned, firstID) {
		t.Fatalf("disk state diverged: deferred=%v resumed=%v hasExtra=%v hasFirst=%v", reloaded.Deferred[firstID], reloaded.PendingResumed[firstID], slices.Contains(reloaded.Pinned, extra.ID), slices.Contains(reloaded.Pinned, firstID))
	}

	// Drop the fault trigger and verify retry succeeds cleanly.
	if _, err := db.Exec(`DROP TRIGGER fail_pinned_write`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	recOK := call(http.MethodPost, "/api/super/pin", map[string]any{"id": extra.ID, "pinned": true})
	if recOK.Code != http.StatusOK {
		t.Fatalf("retry pin after trigger dropped = %d %s", recOK.Code, recOK.Body.String())
	}
	reloadedOK, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedOK.Deferred[firstID] || reloadedOK.PendingResumed[firstID].IsZero() || !slices.Contains(reloadedOK.Pinned, extra.ID) {
		t.Fatalf("retry commit did not persist expected state: deferred=%v resumed=%v hasExtra=%v", reloadedOK.Deferred[firstID], reloadedOK.PendingResumed[firstID], slices.Contains(reloadedOK.Pinned, extra.ID))
	}
}

func TestDeferAskRejectsStaleSignatureOverwriteAndUnpin(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	paneW := "w9:p1"
	sigOld := "sig-old-1"
	sigNew := "sig-new-2"
	sp.mu.Lock()
	sp.st.Workers["worker-a"] = &Worker{
		Name:   "worker-a",
		PaneID: paneW,
		Status: "blocked",
		Thread: mainThread,
	}
	oldAsk := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "event",
		Thread: mainThread,
		Tone:   "blocked",
		Ref:    "worker-a",
		Text:   "worker-a 旧审批",
		At:     now.Add(-2 * time.Minute),
		Ask: &DialogAsk{
			Pane:    paneW,
			Sig:     sigOld,
			Choices: []string{"允许", "拒绝"},
			Done:    &Answer{Choice: "允许", By: byYou, At: now.Add(-time.Minute)},
		},
	}
	newAsk := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "event",
		Thread: mainThread,
		Tone:   "blocked",
		Ref:    "worker-a",
		Text:   "worker-a 新审批",
		At:     now,
		Ask: &DialogAsk{
			Pane:    paneW,
			Sig:     sigNew,
			Choices: []string{"允许一次", "取消"},
		},
	}
	sp.st.Entries = append(sp.st.Entries, oldAsk, newAsk)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Defer current approval sigNew.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": paneW, "sig": sigNew, "summary": "新审批", "choices": []string{"允许一次", "取消"}, "deferred": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("defer sigNew = %d %s", rec.Code, rec.Body.String())
	}

	// Stale un-defer with sigOld must fail with 409 and preserve sigNew pin/mute on disk.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": paneW, "sig": sigOld, "deferred": false,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale un-defer with sigOld = HTTP %d %s, want 409", rec.Code, rec.Body.String())
	}
	reloaded1, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if ma, ok := reloaded1.MutedAsks[paneW]; !ok || !ma.Deferred || ma.Sig != sigNew {
		t.Fatalf("stale un-defer corrupted SQLite MutedAsks[%s] = %+v, want sig=%q", paneW, ma, sigNew)
	}

	// Stale defer with sigOld must fail with 409 and preserve sigNew pin/mute on disk.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": paneW, "sig": sigOld, "summary": "旧审批", "deferred": true,
	}); rec.Code != http.StatusConflict {
		t.Fatalf("stale defer with sigOld = HTTP %d %s, want 409", rec.Code, rec.Body.String())
	}
	reloaded2, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if ma, ok := reloaded2.MutedAsks[paneW]; !ok || !ma.Deferred || ma.Sig != sigNew {
		t.Fatalf("stale defer overwrote SQLite MutedAsks[%s] = %+v, want sig=%q", paneW, ma, sigNew)
	}

	// Matching sigNew un-defer succeeds cleanly.
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": paneW, "sig": sigNew, "deferred": false,
	}); rec.Code != http.StatusOK {
		t.Fatalf("matching un-defer sigNew = %d %s", rec.Code, rec.Body.String())
	}
	if pins := superPinnedSnapshot(t, call); len(pins) != 0 {
		t.Fatalf("expected empty pins after matching un-defer, got %+v", pins)
	}
}

func TestDeferAskRespectsMaxPinnedCapAndEvictsCleanly(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// Part A: 200 ordinary pins + 1 deferred pane ask must stay capped at 200 (evicting oldest ordinary pin).
	sp.mu.Lock()
	var normalIDs []string
	for i := 0; i < maxPinned; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   fmt.Sprintf("ord-pin-%d", i),
			At:     now.Add(time.Duration(i) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		sp.st.Pinned = append(sp.st.Pinned, e.ID)
		normalIDs = append(normalIDs, e.ID)
	}
	paneW := "w9:p1"
	sigW := "sig-cap-1"
	sp.st.Workers["worker-cap"] = &Worker{Name: "worker-cap", PaneID: paneW, Status: "blocked", Thread: mainThread}
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Tone: "blocked", Ref: "worker-cap",
		Text: "worker-cap waiting", At: now.Add(time.Hour),
		Ask: &DialogAsk{Pane: paneW, Sig: sigW, Choices: []string{"允许", "拒绝"}},
	})
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": paneW, "sig": sigW, "summary": "worker-cap 审批", "choices": []string{"允许", "拒绝"}, "deferred": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("defer pane at 200 cap = %d %s", rec.Code, rec.Body.String())
	}
	pins := superPinnedSnapshot(t, call)
	if len(pins) != maxPinned {
		t.Fatalf("pinned snapshot len = %d, want %d (must not exceed cap)", len(pins), maxPinned)
	}
	if pins[len(pins)-1].ID != panePinID(paneW) || !pins[len(pins)-1].Deferred {
		t.Fatalf("last pin = %+v, want %s", pins[len(pins)-1], panePinID(paneW))
	}
	for _, p := range pins {
		if p.ID == normalIDs[0] {
			t.Fatalf("oldest ordinary pin %s was not evicted", normalIDs[0])
		}
	}

	// Auto-pin against 200 pins (199 ordinary + 1 deferred pane ask) must skip.
	sp.mu.Lock()
	autoCand := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "auto-cand", At: now.Add(2 * time.Hour)}
	sp.st.Entries = append(sp.st.Entries, autoCand)
	sp.mu.Unlock()
	skipped, err := sp.PinWithSource(autoCand.ID, true, pinSourceAuto)
	if err != nil || !skipped {
		t.Fatalf("auto-pin at unified 200 cap = (skipped=%v, err=%v), want (true, nil)", skipped, err)
	}

	// Part B: 1 deferred pane ask (oldest) + 199 open deferred entry cards; adding 201st pin
	// evicts the oldest deferred pane ask AND atomically unmutes it in memory & SQLite.
	sp.mu.Lock()
	sp.st.Pinned = []string{panePinID(paneW)}
	sp.st.Deferred = map[string]bool{panePinID(paneW): true}
	for i := 0; i < maxPinned-1; i++ {
		e := &Entry{
			ID:      sp.st.nextID("e"),
			Role:    "collie",
			Thread:  mainThread,
			Text:    fmt.Sprintf("def-entry-%d", i),
			Options: []string{"A", "B"},
			At:      now.Add(time.Duration(i+10) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		sp.st.Pinned = append(sp.st.Pinned, e.ID)
		sp.st.Deferred[e.ID] = true
	}
	extra := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "extra-pin", At: now.Add(3 * time.Hour)}
	sp.st.Entries = append(sp.st.Entries, extra)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if rec := call(http.MethodPost, "/api/super/pin", map[string]any{"id": extra.ID, "pinned": true}); rec.Code != http.StatusOK {
		t.Fatalf("pin 201st over deferred pane ask = %d %s", rec.Code, rec.Body.String())
	}
	pinsB := superPinnedSnapshot(t, call)
	if len(pinsB) != maxPinned {
		t.Fatalf("Part B pinned len = %d, want %d", len(pinsB), maxPinned)
	}
	for _, p := range pinsB {
		if p.ID == panePinID(paneW) {
			t.Fatalf("oldest deferred pane ask should have been evicted")
		}
	}
	sp.mu.Lock()
	stillMuted := sp.isAskMutedLocked(paneW, sigW)
	sp.mu.Unlock()
	if stillMuted {
		t.Fatalf("evicted deferred pane ask remained muted in memory")
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.MutedAsks[paneW]; ok {
		t.Fatalf("evicted deferred pane ask remained in SQLite MutedAsks: %+v", reloaded.MutedAsks[paneW])
	}
	if len(reloaded.Pinned) != maxPinned {
		t.Fatalf("reloaded pinned len = %d, want %d", len(reloaded.Pinned), maxPinned)
	}
}

func TestPinOrdinaryPreservesOtherPendingCardAcrossTrimWindow(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Date(2026, 6, 1, 9, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	// Pending card sits at the front of the window; push keepEntries messages after it
	// so the next atomic commit that calls st.trim() will push e1 past the live window.
	e1, _ := sp.Reply(mainThread, "跨窗口普通置顶保留测试卡", "", []string{"同意", "拒绝"})
	sp.mu.Lock()
	e1.At = now
	var pinTarget *Entry
	for i := 0; i < keepEntries; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   fmt.Sprintf("filler-note-%d", i),
			At:     now.Add(time.Duration(i+1) * time.Second),
		}
		sp.st.Entries = append(sp.st.Entries, e)
		pinTarget = e
	}
	sp.changed()
	sp.mu.Unlock()

	// Perform an ordinary pin directly (without prior flush) so PinWithSource's atomic
	// commit + st.trim() runs while e1 is still inside Entries[:cutoff].
	rec := call(http.MethodPost, "/api/super/pin", map[string]any{"id": pinTarget.ID, "pinned": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("ordinary pin = %d %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); !slices.Contains(got, e1.ID) {
		t.Fatalf("pending card %s lost after ordinary pin trim: %v", e1.ID, got)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reloaded.Held, e1.ID) {
		t.Fatalf("SQLite Held missing %s after ordinary pin trim: %v", e1.ID, reloaded.Held)
	}
	sp2 := &Super{s: &Server{token: "t", home: sp.dir}, db: db, dir: sp.dir, st: reloaded, subs: map[chan struct{}]bool{}, nowFn: func() time.Time { return now.Add(time.Hour) }}
	sp2.mu.Lock()
	pend2 := sp2.pendingLocked(now.Add(time.Hour))
	sp2.mu.Unlock()
	found := false
	for _, p := range pend2 {
		if p.ID == e1.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("pending card %s missing after SQLite reload: %+v", e1.ID, pend2)
	}

	// Same check for deferAskLocked trimming a second pending card past keepEntries.
	e2, _ := sp.Reply(mainThread, "跨窗口窗格钉住保留测试卡", "", []string{"方案一", "方案二"})
	sp.mu.Lock()
	e2.At = now.Add(2 * time.Hour)
	for i := 0; i < keepEntries; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("filler2-%d", i),
			At:     now.Add(2*time.Hour + time.Duration(i+1)*time.Second),
		})
	}
	sp.changed()
	sp.mu.Unlock()
	if rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{
		"pane": "ext-trim:p1", "sig": "sig-ext-trim", "summary": "外部审批", "deferred": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("defer external pane = %d %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); !slices.Contains(got, e2.ID) {
		t.Fatalf("pending card %s lost after deferAsk trim: %v", e2.ID, got)
	}
	reloaded2, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reloaded2.Held, e2.ID) {
		t.Fatalf("SQLite Held missing %s after deferAsk trim: %v", e2.ID, reloaded2.Held)
	}
}

func TestDeferAskLiveNewApprovalSurvivesTransientReadFailureAndWorkerSampling(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	oldScreen := "Do you want to proceed?\n\n❯ 1. Yes\n  2. No\n"
	newScreen := "Allow running deploy_canary.sh?\n\n❯ 1. Allow once\n  2. Cancel\n"
	thirdScreen := "Allow running rollback_canary.sh?\n\n❯ 1. Rollback now\n  2. Cancel\n"

	oldApp, ok := visibleApproval(oldScreen)
	if !ok {
		t.Fatal("oldScreen did not parse")
	}
	newApp, ok := visibleApproval(newScreen)
	if !ok {
		t.Fatal("newScreen did not parse")
	}
	thirdApp, ok := visibleApproval(thirdScreen)
	if !ok {
		t.Fatal("thirdScreen did not parse")
	}
	sigOld, sigNew, sigThird := askSig(oldApp), askSig(newApp), askSig(thirdApp)
	if sigOld == sigNew || sigNew == sigThird {
		t.Fatalf("expected distinct sigs: old=%q new=%q third=%q", sigOld, sigNew, sigThird)
	}

	pane := f.add("w1", "worker-live", "worker-live", "claude", "/tmp")
	f.mu.Lock()
	f.panes[pane].screen = oldScreen
	f.panes[pane].status = "blocked"
	f.mu.Unlock()

	w := &Worker{Name: "worker-live", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	sp.workerDialog(ctx, w)

	sp.mu.Lock()
	if got := sp.currentAskSigLocked(pane); got != sigOld {
		sp.mu.Unlock()
		t.Fatalf("initial historical Entry.Ask sig = %q, want %q", got, sigOld)
	}
	sp.mu.Unlock()

	// Live terminal screen advances to newScreen BEFORE the next worker tick runs.
	f.mu.Lock()
	f.panes[pane].screen = newScreen
	f.mu.Unlock()

	// 1. Pinning sigNew via live Herdr succeeds AND is immediately visible in pinnedLocked().
	code, raw := postJSON(t, sp.s.superDeferPending, "/api/super/defer-pending", map[string]any{
		"pane": pane, "sig": sigNew, "summary": "worker-live：允许 deploy_canary.sh？", "choices": []string{"Allow once", "Cancel"}, "deferred": true,
	})
	if code != http.StatusOK {
		t.Fatalf("defer live sigNew = HTTP %d %s", code, string(raw))
	}
	sp.mu.Lock()
	pins1 := sp.pinnedLocked()
	sp.mu.Unlock()
	if len(pins1) != 1 || pins1[0].ID != panePinID(pane) || pins1[0].Sig != sigNew || !pins1[0].Deferred {
		t.Fatalf("pinned snapshot immediately after live defer = %+v, want 1 item with sig=%q", pins1, sigNew)
	}

	// 2. Transient pane.read failure must NOT fall back to stale Entry.Ask (sigOld) or overwrite sigNew.
	var failRead atomic.Bool
	failRead.Store(true)
	wrapPaneRead(sp, func(<-chan struct{}) error {
		if failRead.Load() {
			return errors.New("simulated transient pane.read error")
		}
		return nil
	})
	codeFail, rawFail := postJSON(t, sp.s.superDeferPending, "/api/super/defer-pending", map[string]any{
		"pane": pane, "sig": sigOld, "summary": "旧审批", "deferred": true,
	})
	if codeFail == http.StatusOK {
		t.Fatalf("stale sigOld defer during transient read failure = HTTP 200 %s, want non-200 rejection", string(rawFail))
	}
	reloadedAfterFail, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if ma, ok := reloadedAfterFail.MutedAsks[pane]; !ok || !ma.Deferred || ma.Sig != sigNew {
		t.Fatalf("SQLite MutedAsks[%s] overwritten during read failure: %+v, want sig=%q", pane, ma, sigNew)
	}

	// 3. Herdr recovers and worker sampling runs: history updates to sigNew while preserving pin & mute!
	failRead.Store(false)
	sp.workerDialog(ctx, w)
	sp.mu.Lock()
	curSig := sp.currentAskSigLocked(pane)
	mutedNew := sp.isAskMutedLocked(pane, sigNew)
	pinsAfterSample := sp.pinnedLocked()
	sp.mu.Unlock()
	if curSig != sigNew {
		t.Fatalf("currentAskSigLocked after workerDialog = %q, want %q", curSig, sigNew)
	}
	if !mutedNew {
		t.Fatalf("expected sigNew to remain muted after workerDialog recorded its Entry.Ask")
	}
	if len(pinsAfterSample) != 1 || pinsAfterSample[0].ID != panePinID(pane) || pinsAfterSample[0].Sig != sigNew {
		t.Fatalf("workerDialog cleared live-verified pin: %+v, want sig=%q", pinsAfterSample, sigNew)
	}

	// 4. When live screen later advances to a genuinely newer thirdScreen, worker sampling clears sigNew pin/mute.
	f.mu.Lock()
	f.panes[pane].screen = thirdScreen
	f.mu.Unlock()
	sp.workerDialog(ctx, w)
	sp.mu.Lock()
	curSig3 := sp.currentAskSigLocked(pane)
	muted3 := sp.isAskMutedLocked(pane, sigThird)
	pins3 := sp.pinnedLocked()
	sp.mu.Unlock()
	if curSig3 != sigThird || muted3 || len(pins3) != 0 {
		t.Fatalf("expected thirdScreen to clear old pin/mute: curSig=%q muted=%v pins=%+v", curSig3, muted3, pins3)
	}
}
