package duomu

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReviewR1RetryQueuedEvent(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 500 * time.Millisecond
	routerSendRetryWaits = []time.Duration{5 * time.Second}
	t.Cleanup(func() {
		promptConfirmWait = origConfirm
		routerSendRetryWaits = origWaits
	})

	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	tr := queueWorkerReceipt(t, sp)
	sp.st.Workers["worker-1"].Kind = "antigravity"
	pane.kind = "antigravity"
	pane.sim = false
	pane.status = "idle"
	pane.screen = "────────\n>\n────────\n? for shortcuts   auto"

	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "antigravity", Status: "idle"}}
	now = tr.Deliveries["worker-1"].ReadBack.Until
	sp.reconcilePendingReceipts(context.Background(), now, live, nil)
	if tr.RetryCount != 1 {
		t.Fatalf("expected retry 1 scheduled, got %+v", tr)
	}

	pane.status = "working"
	pane.screen = strings.Join([]string{
		"⠋ Working... (8s · esc to cancel)",
		"────────",
		">",
		"────────",
		"▸ [collie] " + receiptProbe(tr.ID) + "chat:main (alt+m to send immediately)",
		"  Press up to edit queued messages   auto",
	}, "\n")
	if !receiptOnScreen(pane.screen, "antigravity", tr.ID) {
		t.Fatal("screen parser must recognize attributable queued event")
	}

	now = tr.RetryAt
	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	if tr.Status != "delivered" || tr.Receipt.State != "in_session" {
		t.Fatalf("delayed queued event was not settled: status=%s receipt=%+v", tr.Status, tr.Receipt)
	}
	if f.count("agent.prompt") != 1 {
		t.Fatalf("re-pasted already queued event: agent.prompt=%d", f.count("agent.prompt"))
	}
}

// Review r1 #3 + r2 #3: delayed original draft sends at most ONE persisted
// recovery Enter and subsequent reconcile passes do not send a second Enter.
func TestReviewR1RetryOriginalDraft(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 500 * time.Millisecond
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

	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "codex", Status: "idle"}}
	now = tr.Deliveries["worker-1"].ReadBack.Until
	sp.reconcilePendingReceipts(context.Background(), now, live, nil)
	if tr.RetryCount != 1 {
		t.Fatalf("expected retry 1 scheduled, got %+v", tr)
	}

	pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n  ? for shortcuts"
	now = tr.RetryAt
	sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
	if f.count("agent.prompt") != 1 {
		t.Fatalf("re-pasted over original draft: agent.prompt=%d", f.count("agent.prompt"))
	}
	if f.count("pane.send_keys") != 1 {
		t.Fatalf("expected single protected Enter for original draft, got send_keys=%d", f.count("pane.send_keys"))
	}
	if rb := tr.Deliveries["worker-1"].ReadBack; rb == nil || !rb.EnterSent {
		t.Fatalf("pre-retry draft Enter did not persist EnterSent=true: %+v", rb)
	}

	// Next reconcile while the draft is still visible must NOT send a second Enter.
	sp.reconcilePendingReceipts(context.Background(), now.Add(time.Second), live, nil)
	if f.count("pane.send_keys") != 1 {
		t.Fatalf("subsequent reconcile sent duplicate Enter: send_keys=%d", f.count("pane.send_keys"))
	}
}

// Review r2 P1 #3: unreadable/missing transcript logs, collapsed unattributable
// drafts, and anonymous queues must all hold without re-calling agent.prompt.
func TestReviewR2RetryUnreadableLogAndCollapsedDraftHold(t *testing.T) {
	t.Run("unreadable-missing-log-holds", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		// Intentionally do NOT call withLog -> promptLogged returns found=false, ok=false.
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 500 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		now := time.Now().Add(-time.Hour)
		sp.nowFn = func() time.Time { return now }
		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "claude"
		pane.kind = "claude"
		pane.sim = false
		pane.status = "idle"
		pane.screen = "────────\n❯ \n────────\n  ? for shortcuts"

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude", Status: "idle"}}
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)

		now = tr.RetryAt
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("agent.prompt") != 1 {
			t.Fatalf("re-pasted when transcript log was unreadable: agent.prompt=%d", f.count("agent.prompt"))
		}
		if tr.Status != "queued" {
			t.Fatalf("expected trigger to stay queued while log unreadable, got %s", tr.Status)
		}
	})

	t.Run("collapsed-unattributable-draft-holds", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 500 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		now := time.Now().Add(-time.Hour)
		sp.nowFn = func() time.Time { return now }
		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "claude"
		pane.kind = "claude"
		pane.sim = false
		pane.dropPrompts = 1
		pane.status = "idle"
		pane.screen = "────────\n❯ \n────────\n  ? for shortcuts"

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude", Status: "idle"}}
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)

		// Collapsed paste in Claude box: typed=1, probeTyped=false.
		pane.screen = "────────\n❯ [Pasted text #1 +9 lines]\n────────\n  ? for shortcuts"
		now = tr.RetryAt
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("agent.prompt") != 1 || f.count("pane.send_keys") != 0 {
			t.Fatalf("re-pasted or sent Enter for collapsed draft: prompts=%d keys=%d",
				f.count("agent.prompt"), f.count("pane.send_keys"))
		}
	})

	t.Run("anonymous-queue-holds", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 500 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		now := time.Now().Add(-time.Hour)
		sp.nowFn = func() time.Time { return now }
		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "antigravity"
		pane.kind = "antigravity"
		pane.sim = false
		pane.dropPrompts = 1
		pane.status = "idle"
		pane.screen = "────────\n>\n────────\n? for shortcuts   auto"

		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "antigravity", Status: "idle"}}
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)

		pane.screen = "────────\n>\n────────\n▸ [collie] 1 new event... (alt+m to send immediately)\n  Press up to edit queued messages   auto"
		now = tr.RetryAt
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("agent.prompt") != 1 || tr.Status != "queued" {
			t.Fatalf("re-pasted during anonymous queue: prompts=%d status=%s", f.count("agent.prompt"), tr.Status)
		}
	})
}

func TestReviewR1StoppedSendRemainsVisible(t *testing.T) {
	_, sp, _ := simAgent(t)
	now := time.Now().Add(-time.Hour)
	sp.nowFn = func() time.Time { return now }
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now, Status: "working"}
	sp.st.Workers[w.Name] = w

	rec := httptest.NewRecorder()
	sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"未发出的指令"}`)))
	if rec.Code != 202 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	tr := sp.st.trigger(sp.st.Entries[0].TriggerID)

	sp.mu.Lock()
	tr.cancelWorkerDelivery("worker-1")
	entries := sp.receiptEntriesLocked(sp.st.Entries, nil, nil)
	sp.mu.Unlock()

	if tr.Receipt == nil || tr.Receipt.State != "failed" || !strings.Contains(tr.Receipt.Reason, "原会话已停止") {
		t.Fatalf("expected stopped cancellation receipt, got %+v", tr.Receipt)
	}
	var found *Entry
	for _, e := range entries {
		if e.Tone == "send" && e.TriggerID == tr.ID {
			found = e
			break
		}
	}
	if found == nil || found.Receipt == nil || found.Receipt.State != "failed" {
		t.Fatalf("stopped worker send receipt was hidden: %+v", entries)
	}
}

func TestReviewR1NewFailureNeedsVisibleSummary(t *testing.T) {
	_, sp, pane := simAgent(t)
	origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
	promptConfirmWait = 400 * time.Millisecond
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
		return tr
	}

	first := failSend("旧失败消息")
	firstSummaryID := first.Receipt.SummaryEntryID
	if firstSummaryID == "" {
		t.Fatal("first failure did not link a summary entry")
	}

	sp.mu.Lock()
	for i := 0; i < superSnapshotEntries+5; i++ {
		now = now.Add(time.Second)
		sp.addEntryLocked("collie", mainThread, fmt.Sprintf("spacer %d", i), "", "")
	}
	sp.mu.Unlock()

	second := failSend("新失败消息")
	if second.Receipt.SummaryEntryID == "" || second.Receipt.SummaryEntryID == firstSummaryID {
		t.Fatalf("new failure merged into out-of-window summary %s: %+v", firstSummaryID, second.Receipt)
	}
	view := sp.s.superState(context.Background())
	var visibleSummary *Entry
	for _, e := range view.Entries {
		if e.ID == second.Receipt.SummaryEntryID {
			visibleSummary = e
			break
		}
	}
	if visibleSummary == nil || !strings.Contains(visibleSummary.Text, "新失败消息") || visibleSummary.Receipt == nil || !visibleSummary.Receipt.Retry {
		t.Fatalf("new summary missing preview or manual recovery: %+v", visibleSummary)
	}
}

// Review r2 P1 #5: coalesced summary preserves every failed item's preview,
// reason, and resend target (even >8 items), and allows resending earlier items.
func TestReviewR2SummaryResendEarlierItemsAndAllDetails(t *testing.T) {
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

	var triggers []*Trigger
	for i := 1; i <= 10; i++ {
		text := fmt.Sprintf("任务指令-%02d", i)
		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"`+text+`"}`)))
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		triggers = append(triggers, tr)
		pane.dropPrompts = 1
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)
		now = now.Add(time.Second)
	}

	view := sp.s.superState(context.Background())
	var sum *Entry
	for _, e := range view.Entries {
		if e.Tone == "error" {
			sum = e
			break
		}
	}
	if sum == nil || len(sum.FailedItems) != 10 {
		t.Fatalf("expected 1 summary with 10 failed items, got %+v", sum)
	}
	for i := 1; i <= 10; i++ {
		want := fmt.Sprintf("任务指令-%02d", i)
		if !strings.Contains(sum.Text, want) {
			t.Fatalf("summary truncated earlier item %s:\n%s", want, sum.Text)
		}
		if sum.FailedItems[i-1].Receipt == nil || !sum.FailedItems[i-1].Receipt.Retry {
			t.Fatalf("failed item %d missing retryable receipt: %+v", i, sum.FailedItems[i-1])
		}
	}

	// Resend an explicit earlier item (#1) by trigger_id on the summary.
	rec := httptest.NewRecorder()
	sp.s.superReceiptAction(rec, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(fmt.Sprintf(`{"action":"resend","ids":[%q],"trigger_id":%q}`, sum.ID, triggers[0].ID))))
	if rec.Code != 200 {
		t.Fatalf("targeted resend of earlier item #1 failed: %d %s", rec.Code, rec.Body)
	}

	// Sequential POSTs on summary ID without trigger_id resend every remaining item (#10 down to #2), then 409.
	for step := 0; step < 9; step++ {
		w := httptest.NewRecorder()
		sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
			strings.NewReader(fmt.Sprintf(`{"action":"resend","ids":[%q]}`, sum.ID))))
		if w.Code != 200 {
			t.Fatalf("sequential resend step %d failed: %d %s", step, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	sp.s.superReceiptAction(w, httptest.NewRequest("POST", "/api/super/receipts",
		strings.NewReader(fmt.Sprintf(`{"action":"resend","ids":[%q]}`, sum.ID))))
	if w.Code != 409 {
		t.Fatalf("expected 409 after all 10 items resent, got %d %s", w.Code, w.Body)
	}
}

func TestRouterWorkerAutoRetryBackoffAndCoalescedSummary(t *testing.T) {
	t.Run("retries with backoff and succeeds silently without chat error", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 600 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		now := time.Now().Add(-time.Hour)
		sp.nowFn = func() time.Time { return now }
		sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, PaneID: "wA:p1", CreatedAt: now}

		rec := httptest.NewRecorder()
		sp.s.superSend(rec, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"补回归测试"}`)))
		tr := sp.st.trigger(sp.st.Entries[0].TriggerID)

		pane.dropPrompts = 1
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		live := map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude", Status: "idle"}}
		now = tr.Deliveries["worker-1"].ReadBack.Until
		sp.reconcilePendingReceipts(context.Background(), now, live, nil)
		if tr.Status != "queued" || tr.RetryCount != 1 || !tr.RetryAt.Equal(now.Add(5*time.Second)) {
			t.Fatalf("expected scheduled retry 1, got status=%s retry=%d at=%v", tr.Status, tr.RetryCount, tr.RetryAt)
		}

		now = now.Add(2 * time.Second)
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if f.count("agent.prompt") != 1 {
			t.Fatalf("retried before backoff elapsed: prompts=%d", f.count("agent.prompt"))
		}

		now = tr.RetryAt
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})
		if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "in_session" {
			t.Fatalf("retry did not confirm: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}
		if errEvents := countErrorEntries(sp); errEvents != 0 {
			t.Fatalf("unexpected error entries after successful retry: %d", errEvents)
		}
	})

	t.Run("permanent prompt_rejected skips retries and surfaces immediately", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
		promptConfirmWait = 600 * time.Millisecond
		routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
		t.Cleanup(func() {
			promptConfirmWait = origConfirm
			routerSendRetryWaits = origWaits
		})

		pane.kind = "agy"
		pane.sim = false
		pane.status = "idle"
		pane.screen = "────\n>\n────\n? for shortcuts"
		pane.onPrompt = func(string) {
			pane.screen = "⚠ Send Message Error\n⎿ Failed to start a conversation: HTTP 413 Payload Too Large\n────\n>\n────\n? for shortcuts"
		}
		tr := queueWorkerReceipt(t, sp)
		sp.st.Workers["worker-1"].Kind = "agy"
		sp.deliver(context.Background(), "worker-1", []*Trigger{tr})

		if tr.Status != "failed" || tr.RetryCount != 0 || f.count("agent.prompt") != 1 {
			t.Fatalf("permanent rejection should not retry: status=%s retry=%d prompts=%d", tr.Status, tr.RetryCount, f.count("agent.prompt"))
		}
		if errEvents := countErrorEntries(sp); errEvents != 1 {
			t.Fatalf("want 1 immediate error summary, got %d", errEvents)
		}
	})
}

func countErrorEntries(sp *Super) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, e := range sp.st.Entries {
		if e.Tone == "error" && !e.Removed {
			n++
		}
	}
	return n
}
