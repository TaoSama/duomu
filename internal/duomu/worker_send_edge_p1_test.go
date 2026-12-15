package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// Review r3 P1 #1: a committed Claude echo above the composer ("❯ ...") must
// never be parsed as a queued item or authorize flushQueuedPrompt just because
// another event is queued below with a global queue footer.
func TestReviewR3P1ClaudeEchoDoesNotAuthorizeQueueFlush(t *testing.T) {
	t.Run("committed-echo-above-with-other-queued-below-does-not-send-keys", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		origFlush := promptQueueFlushWait
		promptQueueFlushWait = 300 * time.Millisecond
		t.Cleanup(func() { promptQueueFlushWait = origFlush })

		pane.kind = "claude"
		pane.sim = false
		pane.status = "working"
		pane.screen = strings.Join([]string{
			"❯ [collie] #t7 · chat:main · already committed task",
			"✶ Thinking… (5s · esc to interrupt)",
			"────────",
			"❯ ",
			"────────",
			"▸ [collie] #t900 · chat:main · actually queued",
			"  Press up to edit queued messages · ctrl+x ctrl+s",
		}, "\n")

		got := claudeQueuedRaw(pane.screen)
		if len(got) != 1 || !strings.Contains(got[0], "#t900 · ") {
			t.Fatalf("claudeQueuedRaw leaked committed echo: %q", got)
		}
		if n := queuedPromptCount(got, "#t7 · "); n != 0 {
			t.Fatalf("committed echo #t7 counted as queued: %d", n)
		}
		if n := queuedPromptCount(got, "#t900 · "); n != 1 {
			t.Fatalf("actually queued #t900 not counted: %d", n)
		}

		before := promptLook{kind: "claude", status: "working", queued: 0, queuedTotal: 0}
		if err := sp.s.herdr.flushQueuedPrompt(context.Background(), "wA:p1", "#t7 · ", before); err != nil {
			t.Fatalf("flushQueuedPrompt: %v", err)
		}
		if f.count("pane.send_keys") != 0 {
			t.Fatalf("committed echo authorized shortcut keys: send_keys=%d", f.count("pane.send_keys"))
		}
	})

	t.Run("committed-echo-above-dedicated-queued-item-above-composer-ignored", func(t *testing.T) {
		screen := strings.Join([]string{
			"❯ [collie] #t7 · chat:main · earlier committed",
			"▸ [collie] #t900 · chat:main · queued above composer",
			"────────",
			"❯ ",
			"────────",
			"  Press up to edit queued messages · ctrl+x ctrl+s",
		}, "\n")
		got := claudeQueuedRaw(screen)
		if len(got) != 1 || !strings.Contains(got[0], "#t900 · ") {
			t.Fatalf("committed echo swept into above queue: %q", got)
		}
	})

	t.Run("explicit-queued-suffix-and-section-header-still-recognized", func(t *testing.T) {
		suffixScreen := strings.Join([]string{
			"❯ [collie] #t7 · chat:main · earlier committed",
			"❯ [collie] #t901 · chat:main · queued suffix (queued)",
			"────────",
			"❯ ",
			"────────",
		}, "\n")
		if got := claudeQueuedRaw(suffixScreen); len(got) != 1 || !strings.Contains(got[0], "#t901 · ") {
			t.Fatalf("explicit (queued) suffix mismatch: %q", got)
		}

		sectionScreen := strings.Join([]string{
			"❯ [collie] #t7 · chat:main · earlier committed",
			"Queued messages:",
			"❯ [collie] #t902 · chat:main · inside queue section",
			"────────",
			"❯ ",
			"────────",
		}, "\n")
		if got := claudeQueuedRaw(sectionScreen); len(got) != 1 || !strings.Contains(got[0], "#t902 · ") {
			t.Fatalf("explicit queue section mismatch: %q", got)
		}
	})
}

// Review r3 P1 #2: once background recovery durably claims EnterSent=true,
// grace expiry must keep the delivery read-only and settle as unknown instead
// of scheduling an auto-retry that wipes EnterSent and sends a second Enter.
func TestReviewR3P1AutoRetryPreservesEnterSentClaim(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 400 * time.Millisecond
	routerSendRetryWaits = []time.Duration{5 * time.Second}
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
	})

	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	tr := queueWorkerReceipt(t, sp)
	sp.st.Workers["worker-1"].Kind = "codex"
	pane.kind = "codex"
	pane.sim = false
	pane.status = "idle"
	pane.screen = "› Ask Codex to do anything"

	// 1. Initial send records promptMissing ("终端里没看到这条消息") in ReadBack.
	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	rb := tr.Deliveries["worker-1"].ReadBack
	if rb == nil || rb.Reason != promptMissing.why() || rb.EnterSent {
		t.Fatalf("expected promptMissing read-back before claim, got %+v", rb)
	}

	// 2. Draft appears during grace -> claimEnter persists EnterSent=true and sends 1 Enter.
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "codex", Status: "idle"}}
	pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n  ? for shortcuts"
	now = rb.Until.Add(-5 * time.Second)
	sp.reconcilePendingReceipts(context.Background(), now, live, nil)

	if f.count("pane.send_keys") != 1 || f.count("agent.prompt") != 1 {
		t.Fatalf("expected 1 enter and 1 prompt after claim, got keys=%d prompts=%d",
			f.count("pane.send_keys"), f.count("agent.prompt"))
	}
	saved, err := triggerByID(sp.db, tr.ID)
	if err != nil || saved == nil || saved.Deliveries["worker-1"].ReadBack == nil || !saved.Deliveries["worker-1"].ReadBack.EnterSent {
		t.Fatalf("EnterSent=true not persisted in SQLite: saved=%+v err=%v", saved, err)
	}

	// 3. Draft is momentarily invisible at grace expiry: must NOT schedule auto-retry.
	pane.screen = "› Ask Codex to do anything"
	now = saved.Deliveries["worker-1"].ReadBack.Until
	sp.reconcilePendingReceipts(context.Background(), now, live, nil)

	if tr.RetryCount != 0 || tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
		t.Fatalf("EnterSent claim was dropped into auto-retry: status=%s retry=%d receipt=%+v",
			tr.Status, tr.RetryCount, tr.Receipt)
	}

	// 4. Draft reappears later: must never send a second Enter or second prompt.
	pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n  ? for shortcuts"
	now = now.Add(10 * time.Second)
	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	if f.count("pane.send_keys") != 1 || f.count("agent.prompt") != 1 {
		t.Fatalf("duplicate enter or prompt after EnterSent settlement: keys=%d prompts=%d",
			f.count("pane.send_keys"), f.count("agent.prompt"))
	}
}

// Review r3 P1 #3: sustained missing/unreadable transcript logs must settle as
// unknown after the persisted hold grace expires, surfacing a manual check/resend
// summary and unblocking subsequent queued sends to the same worker.
func TestReviewR3P1UnreadableLogHoldGraceUnblocksQueue(t *testing.T) {
	f, sp, pane := simAgent(t)
	// Intentionally no withLog -> transcript stays unreadable throughout.
	origConfirm, origWaits, origHold := promptConfirmWait, routerSendRetryWaits, routerRetryHoldGrace
	promptConfirmWait = 700 * time.Millisecond
	routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
	routerRetryHoldGrace = time.Minute
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
		routerRetryHoldGrace = origHold
	})

	now := time.Now().Add(-6 * time.Hour)
	sp.nowFn = func() time.Time { return now }
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now, Status: "idle"}
	pane.kind = "claude"
	pane.sim = false
	pane.status = "idle"
	pane.screen = "────────\n❯ \n────────\n  ? for shortcuts"
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude", Status: "idle"}}

	postSend := func(text string) *Trigger {
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		if rec.Code != 202 {
			t.Fatalf("superSend %q: %d %s", text, rec.Code, rec.Body)
		}
		return sp.st.Triggers[len(sp.st.Triggers)-1]
	}

	t1 := postSend("第一条无日志消息")

	// Deliver t1 first (initial send drops into read-back, then schedules retry 1).
	sp.deliver(context.Background(), "worker-1", []*Trigger{t1})
	now = t1.Deliveries["worker-1"].ReadBack.Until
	sp.reconcilePendingReceipts(context.Background(), now, live, nil)
	if t1.Status != "queued" || t1.RetryCount != 1 {
		t.Fatalf("expected t1 retry 1 scheduled, got status=%s retry=%d", t1.Status, t1.RetryCount)
	}

	// Second message arrives while t1 is waiting to retry.
	now = now.Add(time.Second)
	t2 := postSend("第二条排队消息")

	// First pre-retry hold persists RetryHoldUntil without re-pasting and keeps t2 isolated.
	now = t1.RetryAt
	sp.deliver(context.Background(), "worker-1", []*Trigger{t1, t2})
	if t1.Status != "queued" || t2.Status != "queued" || t1.RetryHoldUntil.IsZero() || f.count("agent.prompt") != 1 {
		t.Fatalf("first hold should keep t1/t2 queued with persisted deadline: t1=%s t2=%s holdUntil=%v prompts=%d",
			t1.Status, t2.Status, t1.RetryHoldUntil, f.count("agent.prompt"))
	}
	saved, err := triggerByID(sp.db, t1.ID)
	if err != nil || saved == nil || saved.RetryHoldUntil.IsZero() {
		t.Fatalf("RetryHoldUntil not persisted in SQLite: saved=%+v err=%v", saved, err)
	}

	// Advance past hold grace (simulating hours with unreadable transcript):
	// t1 must settle as unknown with a manual summary, without re-pasting.
	now = t1.RetryHoldUntil.Add(time.Second)
	sp.deliver(context.Background(), "worker-1", []*Trigger{t1, t2})
	if t1.Status != "failed" || t1.Receipt == nil || t1.Receipt.State != "unknown" {
		t.Fatalf("t1 did not settle as unknown after hold grace: status=%s receipt=%+v", t1.Status, t1.Receipt)
	}
	if !t1.RetryHoldUntil.IsZero() {
		t.Fatalf("expected RetryHoldUntil cleared after settlement, got %v", t1.RetryHoldUntil)
	}
	if f.count("agent.prompt") != 1 {
		t.Fatalf("re-pasted t1 despite unreadable log: agent.prompt=%d", f.count("agent.prompt"))
	}
	if got := countErrorEntries(sp); got != 1 {
		t.Fatalf("expected 1 failure summary for t1, got %d", got)
	}
	sp.mu.Lock()
	view := sp.receiptViewLocked(t1, nil)
	sp.mu.Unlock()
	if !view.Retry {
		t.Fatalf("settled unknown receipt must retain manual resend entry: %+v", view)
	}

	// Subsequent queued message t2 is now unblocked and delivered on the next pass.
	pane.onPrompt = func(string) {
		pane.screen = "❯ [collie] " + receiptProbe(t2.ID) + "chat:main\n────────\n❯ \n────────\n  ? for shortcuts"
	}
	queued := slices.DeleteFunc([]*Trigger{t1, t2}, func(tr *Trigger) bool { return tr.Status != "queued" })
	sp.deliver(context.Background(), "worker-1", queued)
	if t2.Status != "delivered" || t2.Receipt == nil || t2.Receipt.State != "in_session" {
		t.Fatalf("subsequent message t2 remained blocked after t1 settled: status=%s receipt=%+v", t2.Status, t2.Receipt)
	}
	if f.count("agent.prompt") != 2 {
		t.Fatalf("expected exactly 2 agent.prompt calls (t1 once + t2 once), got %d", f.count("agent.prompt"))
	}
}

// Review r3 P1 #4: when the latest trigger covered by a coalesced failure
// summary receives late confirmation, the summary must immediately drop it,
// advance TriggerID/Receipt/Text to the remaining earlier failed item, and
// allow both default and explicit trigger_id resends without returning 409.
func TestReviewR3P1LateConfirmUpdatesSummaryAndActionableItem(t *testing.T) {
	_, sp, pane := simAgent(t)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 120 * time.Millisecond
	routerSendRetryWaits = nil
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
	})

	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now}
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "agy", Status: "idle"}}

	failSend := func(text string) *Trigger {
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		pane.dropPrompts = 1
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)
		now = now.Add(time.Second)
		return tr
	}

	t1 := failSend("较早失败消息")
	t3 := failSend("最新失败消息")
	sumID := t3.Receipt.SummaryEntryID
	if sumID == "" || t1.Receipt.SummaryEntryID != sumID {
		t.Fatalf("expected coalesced summary, got t1=%+v t3=%+v", t1.Receipt, t3.Receipt)
	}

	// Late-confirm the latest trigger t3 through the normal referenced receipt path.
	sp.mu.Lock()
	sp.confirmReferencedReceiptLocked("#"+t3.ID, "worker-1", "wA:p1", now)
	sp.mu.Unlock()

	if t3.Status != "delivered" || t3.Receipt.State != "in_session" {
		t.Fatalf("t3 did not confirm late: status=%s receipt=%+v", t3.Status, t3.Receipt)
	}

	view := sp.s.superState(context.Background())
	var sum *Entry
	for _, e := range view.Entries {
		if e.ID == sumID {
			sum = e
			break
		}
	}
	if sum == nil {
		t.Fatalf("summary %s missing from snapshot", sumID)
	}
	if sum.TriggerID != t1.ID {
		t.Fatalf("summary TriggerID=%s, want earlier failed %s", sum.TriggerID, t1.ID)
	}
	if sum.Receipt == nil || sum.Receipt.State != "unknown" || !sum.Receipt.Retry || sum.Receipt.TriggerID != t1.ID {
		t.Fatalf("summary receipt must expose remaining failed t1, got %+v", sum.Receipt)
	}
	if len(sum.FailedItems) != 1 || sum.FailedItems[0].TriggerID != t1.ID {
		t.Fatalf("summary FailedItems not trimmed to t1: %+v", sum.FailedItems)
	}
	if !strings.Contains(sum.Text, "较早失败消息") || strings.Contains(sum.Text, "最新失败消息") {
		t.Fatalf("summary text not updated after late confirm:\n%s", sum.Text)
	}

	// Default resend on summary ID (without trigger_id) must succeed and resend t1 (not 409).
	rec := httptest.NewRecorder()
	sp.s.superReceiptAction(rec, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(fmt.Sprintf(`{"action":"resend","ids":[%q]}`, sumID))))
	if rec.Code != 200 {
		t.Fatalf("default summary resend after latest item confirmed failed: %d %s", rec.Code, rec.Body)
	}

	// Re-verify persisted summary no longer has failed items once t1 is resent.
	sp.mu.Lock()
	updatedSum, _ := sp.entryLocked(sumID)
	sp.mu.Unlock()
	if updatedSum == nil || len(updatedSum.FailedItems) != 0 {
		t.Fatalf("expected summary FailedItems empty after resending t1, got %+v", updatedSum)
	}
}

// Review edge-p1 r1 P1 #1: when the last remaining covered item in a failure
// summary receives late confirmation, the summary is retired (Removed=true,
// non-error tone, non-failure text) both in memory and after reloading SQLite.
func TestReviewEdgeP1R1LastLateConfirmRetiresSummaryInMemoryAndSQLite(t *testing.T) {
	_, sp, pane := simAgent(t)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 120 * time.Millisecond
	routerSendRetryWaits = nil
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
	})

	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now}
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "agy", Status: "idle"}}

	failSend := func(text string) *Trigger {
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		pane.dropPrompts = 1
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)
		now = now.Add(time.Second)
		return tr
	}

	t1 := failSend("第一条合并失败")
	t2 := failSend("第二条合并失败")
	sumID := t2.Receipt.SummaryEntryID

	sp.mu.Lock()
	sp.confirmReferencedReceiptLocked("#"+t2.ID, "worker-1", "wA:p1", now)
	sp.confirmReferencedReceiptLocked("#"+t1.ID, "worker-1", "wA:p1", now.Add(time.Second))
	memSum, _ := sp.entryLocked(sumID)
	sp.mu.Unlock()

	if t1.Receipt.State != "in_session" || t2.Receipt.State != "in_session" {
		t.Fatalf("expected both triggers in_session, got t1=%+v t2=%+v", t1.Receipt, t2.Receipt)
	}
	if memSum == nil || !memSum.Removed || memSum.Tone == "error" || len(memSum.FailedItems) != 0 || strings.Contains(memSum.Text, "没能把消息送进") {
		t.Fatalf("in-memory summary still shows failure after last late confirm: %+v", memSum)
	}
	if countErrorEntries(sp) != 0 {
		t.Fatalf("expected 0 active error entries, got %d", countErrorEntries(sp))
	}

	var raw string
	if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, sumID).Scan(&raw); err != nil {
		t.Fatalf("reload summary %s from sqlite: %v", sumID, err)
	}
	var dbSum Entry
	if err := json.Unmarshal([]byte(raw), &dbSum); err != nil {
		t.Fatalf("unmarshal sqlite summary: %v", err)
	}
	if !dbSum.Removed || dbSum.Tone == "error" || len(dbSum.FailedItems) != 0 || strings.Contains(dbSum.Text, "没能把消息送进") {
		t.Fatalf("sqlite summary still shows failure after last late confirm: %+v", dbSum)
	}
}

// Review edge-p1 r1 P1 #2 & #3: late-confirming items in a scrolled-out old
// summary publishes updated historical summary rows in LateSummaries and never
// clears a newer in-window summary's coalescing cache for the same worker.
func TestReviewEdgeP1R1HistoricalSummarySyncAndNewCoalesceWindow(t *testing.T) {
	_, sp, pane := simAgent(t)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 120 * time.Millisecond
	routerSendRetryWaits = nil
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
	})

	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "agy", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now}
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "agy", Status: "idle"}}

	failSend := func(text string) *Trigger {
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		pane.dropPrompts = 1
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)
		now = now.Add(time.Second)
		return tr
	}

	old1 := failSend("旧摘要首条")
	old2 := failSend("旧摘要次条")
	oldSumID := old2.Receipt.SummaryEntryID

	// Push oldSumID out of the 200-entry live snapshot window.
	sp.mu.Lock()
	for i := 0; i < superSnapshotEntries+5; i++ {
		now = now.Add(time.Second)
		sp.addEntryLocked("collie", mainThread, fmt.Sprintf("pad %d", i), "", "")
	}
	sp.mu.Unlock()

	new1 := failSend("新窗口首条")
	newSumID := new1.Receipt.SummaryEntryID
	if newSumID == "" || newSumID == oldSumID {
		t.Fatalf("expected distinct new summary after old scrolled out: old=%s new=%s", oldSumID, newSumID)
	}

	// Late-confirm old2 -> snapshot LateSummaries publishes oldSumID trimmed to old1.
	sp.mu.Lock()
	sp.confirmReferencedReceiptLocked("#"+old2.ID, "worker-1", "wA:p1", now)
	sp.mu.Unlock()

	view := sp.s.superState(context.Background())
	lateOld := view.LateSummaries[oldSumID]
	if lateOld == nil || lateOld.Removed || lateOld.TriggerID != old1.ID || len(lateOld.FailedItems) != 1 ||
		lateOld.FailedItems[0].TriggerID != old1.ID || lateOld.Receipt == nil || lateOld.Receipt.State != "unknown" || !lateOld.Receipt.Retry {
		t.Fatalf("LateSummaries missing updated historical summary %s: %+v", oldSumID, lateOld)
	}

	// Late-confirm old1 (last item of oldSumID) -> retires oldSumID without clearing newSumID's window.
	sp.mu.Lock()
	sp.confirmReferencedReceiptLocked("#"+old1.ID, "worker-1", "wA:p1", now.Add(time.Second))
	sp.mu.Unlock()

	view2 := sp.s.superState(context.Background())
	if retired := view2.LateSummaries[oldSumID]; retired == nil || !retired.Removed {
		t.Fatalf("expected retired historical summary in LateSummaries, got %+v", retired)
	}

	// Next failure for the same worker MUST still coalesce into newSumID.
	new2 := failSend("新窗口次条")
	if new2.Receipt.SummaryEntryID != newSumID {
		t.Fatalf("confirming old summary cleared new summary window: got %s, want %s", new2.Receipt.SummaryEntryID, newSumID)
	}
}
