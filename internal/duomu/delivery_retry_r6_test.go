package duomu

import (
	"os"
	"testing"
	"time"
)

func TestRejectedRouterBatchRetryPerTriggerScreenBaseline(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })

	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	pane := f.panes[paneID]
	pane.sim, pane.status = false, "idle"
	withLog(t, sp, pane)

	_, tr1, err := sp.sayLocked("first scrolled-off event", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, tr2, err := sp.sayLocked("second visible event", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	batch := []*Trigger{tr1, tr2}

	// Simulate an older rejected batch partially scrolled off screen:
	// tr1 has 0 visible echoes, while tr2 still has 1 old visible echo.
	staleScreen := receiptProbe(tr2.ID) + "chat:main · chat · from you · 17:00\n  second visible event\n" + sendFailure + "\n────\n❯\n────\n"
	pane.screen = staleScreen
	if !sp.beginDeliveryLocked(routerName, paneID, batch, false) {
		t.Fatal("journal initial rejected batch")
	}
	sp.deliveryRejectedLocked(routerName, paneID, batch, sendFailure)

	// Retry RPC succeeds without changing screen or log.
	pane.onPrompt = func(string) {}
	ageRouterTurn(t, sp, true)
	sp.tick(t.Context())
	if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
		t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
	}

	b1, b2 := tr1.Deliveries[routerName].Baseline, tr2.Deliveries[routerName].Baseline
	if b1 == nil || b2 == nil || !b1.ScreenOK || !b2.ScreenOK || b1.Seen != 0 || b2.Seen != 1 || b1.Nonce == "" || b1.Nonce != b2.Nonce {
		t.Fatalf("per-trigger baselines wrong: b1=%+v b2=%+v", b1, b2)
	}

	live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "claude", Status: "idle"}}
	sp.reconcilePendingReceipts(t.Context(), tr1.Deliveries[routerName].ReadBack.Until, live, nil)
	for _, tr := range batch {
		if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
			t.Fatalf("expired %s not failed/unknown: status=%s receipt=%+v", tr.ID, tr.Status, tr.Receipt)
		}
	}

	// Reload from SQLite and run late reconcile with completely unchanged screen and log.
	reloaded := reopenRouterHub(t, sp)
	reloaded.receiptReconcileAt = time.Time{}
	reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
	c1, c2 := reloaded.st.trigger(tr1.ID), reloaded.st.trigger(tr2.ID)
	if c1.Status != "failed" || c1.Receipt.State != "unknown" || c2.Status != "failed" || c2.Receipt.State != "unknown" {
		t.Fatalf("unchanged stale screen settled batch item: c1=(%s,%+v) c2=(%s,%+v)", c1.Status, c1.Receipt, c2.Status, c2.Receipt)
	}
	if c1.Receipt.Baseline.Seen != 0 || c2.Receipt.Baseline.Seen != 1 {
		t.Fatalf("reloaded receipt screen baselines lost: b1=%+v b2=%+v", c1.Receipt.Baseline, c2.Receipt.Baseline)
	}

	// Positive control: a genuinely new screen echo for tr2 (seen 2 > 1) confirms only tr2.
	pane.screen = receiptProbe(tr2.ID) + "chat:main · chat · from you · 17:00\n  second visible event\n" +
		sendFailure + "\n❯ [collie] 2 new events (batched)\n\n" + receiptProbe(tr2.ID) + "chat:main · chat · from you · 17:00\n  second visible event\n────\n❯\n────\n"
	reloaded.receiptReconcileAt = time.Time{}
	reloaded.reconcileUnknownReceipts(t.Context(), time.Now().Add(receiptReconcileEvery), live)
	if c1.Status != "failed" || c1.Receipt.State != "unknown" {
		t.Fatalf("tr1 falsely confirmed without echo: status=%s receipt=%+v", c1.Status, c1.Receipt)
	}
	if c2.Status != "delivered" || c2.Receipt.State != "delivered" {
		t.Fatalf("tr2 did not confirm on genuine new screen echo: status=%s receipt=%+v", c2.Status, c2.Receipt)
	}
}

func TestStartReceiptReconcilePrunesLastExpiredBrokenLogKey(t *testing.T) {
	const failInvalidateTrigger = `CREATE TRIGGER fail_late_invalidation BEFORE UPDATE ON triggers
		WHEN OLD.data LIKE '%"state":"unknown"%' AND OLD.data LIKE '%"log_ok":true%'
		AND NEW.data LIKE '%"state":"unknown"%' AND NEW.data NOT LIKE '%"log_ok":true%'
		BEGIN SELECT RAISE(ABORT, 'simulated late invalidation failure'); END`

	for _, tc := range []struct {
		name    string
		offline bool
	}{
		{name: "last_receipt_expires_online", offline: false},
		{name: "last_receipt_expires_offline", offline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sp, pane, w, tr, _ := setupTrackedWorkerRetryWithLog(t, false, false)
			sp.tick(t.Context())
			live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
			sp.reconcilePendingReceipts(t.Context(), tr.Deliveries[w.Name].ReadBack.Until, live, nil)

			if _, err := sp.db.Exec(failInvalidateTrigger); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(pane.log, 0); err != nil {
				t.Fatal(err)
			}
			sp.receiptReconcileAt = time.Time{}
			sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
			sp.mu.Lock()
			before := len(sp.brokenLogBaselines)
			sp.mu.Unlock()
			if before != 1 {
				t.Fatalf("expected 1 retained broken key after 1811, got %d", before)
			}

			// Advance past receiptReconcileFor and run the normal periodic scheduler
			// with no other unexpired unknown receipts to scan.
			future := tr.Receipt.Finished.Add(receiptReconcileFor + time.Minute)
			schedLive := live
			if tc.offline {
				schedLive = map[string]liveAgent{}
			}
			sp.startReceiptReconcile(t.Context(), future, schedLive, nil)
			sp.mu.Lock()
			after := len(sp.brokenLogBaselines)
			sp.mu.Unlock()
			if after != 0 {
				t.Fatalf("startReceiptReconcile leaked expired broken key: left=%d", after)
			}
		})
	}
}
