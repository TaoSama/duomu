package duomu

import (
	"strings"
	"testing"
	"time"
)

func busyQueuedScreen(kind string) string {
	switch kind {
	case "codex":
		return strings.Join([]string{
			"• Working (18s • esc to interrupt)",
			"",
			"Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
			"↳ [collie] 1 new event",
			"",
			"› ",
			"",
			"  gpt-5 · 90% left",
		}, "\n")
	case "codex-multiline-blank":
		return strings.Join([]string{
			"• Working (18s • esc to interrupt)",
			"",
			"  ↳ [collie] 1 new event",
			"",
			"    Reply when ready.",
			"",
			"› ",
			"",
			"  gpt-5 · 90% left",
		}, "\n")
	case "claude":
		return strings.Join([]string{
			"✶ Working… (18s · esc to interrupt)",
			"────────",
			"❯ ",
			"────────",
			"▸ [collie] 1 new event",
			"  Press up to edit queued messages · ctrl+x ctrl+s",
		}, "\n")
	case "claude-composer-placeholder":
		return strings.Join([]string{
			"❯ [Pasted text #1 +25 lines]",
			"  ⎿  Queued · ctrl+enter to send now",
			"",
			"✢ Working… (18s · ↓ 120 tokens)",
			"────────",
			"❯\u00a0Press up to edit queued messages",
			"────────",
			"  esc to interrupt",
		}, "\n")
	case "claude-footer-only":
		return strings.Join([]string{
			"✶ Working… (18s · esc to interrupt)",
			"────────",
			"❯ ",
			"────────",
			"  Press up to edit queued messages · ctrl+x ctrl+s",
		}, "\n")
	default: // agy
		return strings.Join([]string{
			"⠋ Running... (18s · esc to cancel)",
			"────────",
			">",
			"────────",
			"▸ [collie] 1 new event (alt+m to send immediately)",
			"  Press up to edit queued messages   auto",
		}, "\n")
	}
}

func TestAmbiguousBusyQueuedReadBackExtendsAndConfirms(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		screen string
	}{
		{"codex", "codex", busyQueuedScreen("codex")},
		{"codex_multiline_blank", "codex", busyQueuedScreen("codex-multiline-blank")},
		{"claude", "claude", busyQueuedScreen("claude")},
		{"claude_composer_placeholder", "claude", busyQueuedScreen("claude-composer-placeholder")},
		{"claude_footer_only", "claude", busyQueuedScreen("claude-footer-only")},
		{"agy", "agy", busyQueuedScreen("agy")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			advance := newTestFakeClock(sp)
			const paneID, worker = "wA:p1", "worker-1"
			tr := queueBatchReceipt(t, sp, paneID)
			pane.kind, pane.sim, pane.status, pane.screen = tc.kind, false, "working", tc.screen

			if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) {
				t.Fatal("could not journal delivery")
			}
			tracker := &promptAttemptTracker{}
			tracker.wrote.Store(true)
			sp.recordInterruptedDeliveryLocked(worker, []*Trigger{tr}, tracker)

			live := map[string]liveAgent{worker: {Pane: paneID, Kind: tc.kind, Status: "working"}}
			sp.recoverDeliveries(t.Context(), nil, live)
			if got := sp.receiptViewLocked(tr, nil); got.State != "sending" || got.Submitted != nil {
				t.Fatalf("recoverDeliveries state = %+v, want sending with nil Submitted", got)
			}

			// Past the 15s window (at 10s, 20s, 35s) while the queued sign is still
			// visible on screen: must keep reading back and never fail or resend.
			for _, step := range []time.Duration{10 * time.Second, 10 * time.Second, 15 * time.Second} {
				advance(step)
				sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
				if tr.Status != "queued" || tr.RetryCount != 0 || sp.receiptViewLocked(tr, nil).State != "sending" {
					t.Fatalf("prematurely settled while queued at +%s: status=%q retry=%d receipt=%+v",
						step, tr.Status, tr.RetryCount, tr.Receipt)
				}
			}
			if n := f.count("agent.prompt") + f.count("pane.send_text") + f.count("pane.send_keys"); n != 0 {
				t.Fatalf("wrote %d times during queued read-back, want 0", n)
			}

			// Agent dequeues and accepts the message at 40s: confirms without resending.
			advance(5 * time.Second)
			pane.status = "idle"
			pane.screen = "❯ [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n────────\n❯\n────────\n"
			live[worker] = liveAgent{Pane: paneID, Kind: tc.kind, Status: "idle"}
			sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
			assertReconciledReceipt(t, sp, tr, "in_session")
			if n := f.count("agent.prompt") + f.count("pane.send_text") + f.count("pane.send_keys"); n != 0 {
				t.Fatalf("wrote %d times after late confirmation, want 0", n)
			}
		})
	}
}

func TestAmbiguousBusyQueuedRealFailureStillSettlesBounded(t *testing.T) {
	t.Run("cap_reached_while_other_item_stays_queued", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		advance := newTestFakeClock(sp)
		const paneID, worker = "wA:p1", "worker-1"
		tr := queueBatchReceipt(t, sp, paneID)
		pane.kind, pane.sim, pane.status, pane.screen = "codex", false, "working", busyQueuedScreen("codex")

		if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) {
			t.Fatal("could not journal delivery")
		}
		tracker := &promptAttemptTracker{}
		tracker.wrote.Store(true)
		sp.recordInterruptedDeliveryLocked(worker, []*Trigger{tr}, tracker)

		live := map[string]liveAgent{worker: {Pane: paneID, Kind: "codex", Status: "working"}}
		sp.recoverDeliveries(t.Context(), nil, live)

		// Keep checking across the extended window up to 59s: stays sending.
		for _, step := range []time.Duration{10 * time.Second, 15 * time.Second, 20 * time.Second, 14 * time.Second} {
			advance(step)
			sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
			if tr.Status != "queued" || tr.Receipt.State != "" {
				t.Fatalf("settled before cap: status=%q receipt=%+v", tr.Status, tr.Receipt)
			}
		}

		// Reopen Hub before cap to prove restart does not reset the cap.
		now := sp.now()
		sp = reopenRouterHub(t, sp)
		sp.nowFn = func() time.Time { return now }
		tr = sp.st.trigger(tr.ID)

		// At 60s (cap reached): real failure is reported, never sent twice.
		now = now.Add(time.Second)
		sp.reconcilePendingReceipts(t.Context(), now, live, nil)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" || tr.RetryCount != 0 {
			t.Fatalf("did not settle at cap: status=%q retry=%d receipt=%+v", tr.Status, tr.RetryCount, tr.Receipt)
		}
		if n := f.count("agent.prompt") + f.count("pane.send_text") + f.count("pane.send_keys"); n != 0 {
			t.Fatalf("wrote %d times on cap expiry, want 0", n)
		}
	})

	t.Run("settles_promptly_once_queue_clears_without_message", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		advance := newTestFakeClock(sp)
		const paneID = "wA:p1"
		pane.name, pane.cwd = routerName, sp.routerDir()
		tr := queueRouterChat(t, sp, "real failure after queue clears")
		pane.kind, pane.sim, pane.status, pane.screen = "codex", false, "working", busyQueuedScreen("codex")

		if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{tr}, false) {
			t.Fatal("could not journal delivery")
		}
		tracker := &promptAttemptTracker{}
		tracker.wrote.Store(true)
		sp.recordInterruptedDeliveryLocked(routerName, []*Trigger{tr}, tracker)

		live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "codex", Status: "working"}}
		sp.recoverDeliveries(t.Context(), nil, live)

		// At 12s, queued sign extends until -> 27s.
		advance(12 * time.Second)
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "queued" {
			t.Fatalf("settled early at 12s: %+v", tr.Receipt)
		}

		// At 18s, the unrelated queued item finishes and disappears without our message.
		advance(6 * time.Second)
		pane.status = "idle"
		pane.screen = "› Ask Codex to do anything\n"
		live[routerName] = liveAgent{Pane: paneID, Kind: "codex", Status: "idle"}
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "queued" {
			t.Fatalf("settled before extended grace elapsed at 18s: %+v", tr.Receipt)
		}

		// At 27s (well before the 60s cap): settles as unknown without resending.
		advance(9 * time.Second)
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" {
			t.Fatalf("did not settle after queue cleared: status=%q receipt=%+v", tr.Status, tr.Receipt)
		}
		if n := f.count("agent.prompt") + f.count("pane.send_text"); n != 0 {
			t.Fatalf("resent %d times, want 0", n)
		}
	})

	t.Run("busy_without_queued_sign_keeps_15s_window", func(t *testing.T) {
		_, sp, pane := simAgent(t)
		advance := newTestFakeClock(sp)
		const paneID = "wA:p1"
		pane.name, pane.cwd = routerName, sp.routerDir()
		tr := queueRouterChat(t, sp, "busy without queued sign")
		pane.kind, pane.sim, pane.status = "codex", false, "working"
		pane.screen = "• Working (18s • esc to interrupt)\n\n› \n\n  tab to queue message\n"

		if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{tr}, false) {
			t.Fatal("could not journal delivery")
		}
		tracker := &promptAttemptTracker{}
		tracker.wrote.Store(true)
		sp.recordInterruptedDeliveryLocked(routerName, []*Trigger{tr}, tracker)

		live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "codex", Status: "working"}}
		sp.recoverDeliveries(t.Context(), nil, live)

		advance(receiptReadBackWait)
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" {
			t.Fatalf("busy pane without queued sign did not settle at 15s: status=%q receipt=%+v", tr.Status, tr.Receipt)
		}
	})

	t.Run("collapsed_paste_in_input_box_not_extended", func(t *testing.T) {
		_, sp, pane := simAgent(t)
		advance := newTestFakeClock(sp)
		const paneID, worker = "wA:p1", "worker-1"
		tr := queueBatchReceipt(t, sp, paneID)
		pane.kind, pane.sim, pane.status = "claude", false, "working"
		pane.screen = "────────\n❯ [Pasted text #1 +4 lines]\n────────\n  Press up to edit queued messages\n"

		if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) ||
			!sp.deferDeliveryReadBackLocked(worker, []*Trigger{tr}, promptTyped.why(), nil) {
			t.Fatal("could not stage typed read-back")
		}

		live := map[string]liveAgent{worker: {Pane: paneID, Kind: "claude", Status: "working"}}
		advance(receiptReadBackWait)
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" || tr.Receipt.Reason != promptTyped.why() {
			t.Fatalf("stuck draft was falsely extended: status=%q receipt=%+v", tr.Status, tr.Receipt)
		}
	})
}

func TestUntrackedAmbiguousBusyQueuedWaitsBeforeFailing(t *testing.T) {
	f, sp, pane := simAgent(t)
	advance := newTestFakeClock(sp)
	const target, paneID = "worker-1", "wA:p1"
	sp.st.Workers[target] = &Worker{Name: target, Kind: "codex", Thread: mainThread, Status: "working", PaneID: paneID}
	pane.kind, pane.sim, pane.status, pane.screen = "codex", false, "working", busyQueuedScreen("codex")

	tr := sp.Ingest("timer", mainThread, "timer", "untracked queued while busy", "", target, "")
	if !sp.beginDeliveryLocked(target, paneID, []*Trigger{tr}, false) {
		t.Fatal("could not journal delivery")
	}
	tracker := &promptAttemptTracker{}
	tracker.wrote.Store(true)
	sp.recordInterruptedDeliveryLocked(target, []*Trigger{tr}, tracker)

	live := map[string]liveAgent{target: {Pane: paneID, Kind: "codex", Status: "working"}}

	// Past 15s while queued item is still visible: must stay queued, not fail or resend.
	advance(20 * time.Second)
	sp.recoverDeliveries(t.Context(), nil, live)
	if tr.Status != "queued" || f.count("agent.prompt") != 0 {
		t.Fatalf("untracked queued message settled prematurely at 20s: status=%q prompts=%d", tr.Status, f.count("agent.prompt"))
	}

	// Dequeued and visible at 35s: confirms as delivered without resending.
	advance(15 * time.Second)
	pane.status = "idle"
	pane.screen = "› [collie] 1 new event\n  " + receiptProbe(tr.ID) + "chat:main\n› \n"
	live[target] = liveAgent{Pane: paneID, Kind: "codex", Status: "idle"}
	sp.recoverDeliveries(t.Context(), nil, live)
	if tr.Status != "delivered" || f.count("agent.prompt") != 0 {
		t.Fatalf("untracked queued message did not confirm: status=%q prompts=%d", tr.Status, f.count("agent.prompt"))
	}
}
