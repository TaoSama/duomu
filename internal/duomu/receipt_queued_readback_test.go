package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withAgentLog(t *testing.T, sp *Super, p *fakePane, kind string) {
	t.Helper()
	if externalKinds[kind] == "agy" {
		const sessID = "agy-session-1"
		logPath := filepath.Join(sp.s.agyCLIHome(), "brain", sessID, agyTranscriptRelPath)
		if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logPath, []byte(`{"step_index":0,"source":"USER","type":"USER_INPUT","content":"init"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		p.session = sessID
		return
	}
	withLog(t, sp, p)
}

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
	case "codex-multiline":
		return strings.Join([]string{
			"• Working (18s • esc to interrupt)",
			"",
			"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
			"  ↳ [collie] Session start. Read ROUTER.md first.",
			"    Then handle the events below.",
			"    …",
			"",
			"› Ask Codex to do anything",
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
		{"codex_multiline", "codex", busyQueuedScreen("codex-multiline")},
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
	withLog(t, sp, pane)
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

func TestQuotedCodexArrowInOutputDoesNotConfirmDelivery(t *testing.T) {
	// Item 1: a quoted "↳ [collie] 1 new event #t789" in Codex output above a
	// blank line and indented output must never be parsed as a queued prompt or
	// confirm delivery.
	screen := strings.Join([]string{
		"• Working (12s • esc to interrupt)",
		"  ↳ [collie] 1 new event #t789 · chat:main",
		"",
		"  quoted line from tool output",
		"",
		"› Ask Codex to do anything",
		"",
		"  gpt-5 · 90% left",
	}, "\n")
	if raw := codexQueuedRaw(screen); len(raw) != 0 {
		t.Fatalf("codexQueuedRaw parsed quoted output across blank line: %q", raw)
	}
	if receiptOnScreenWithBaseline(screen, "codex", "t789", nil) {
		t.Fatal("receiptOnScreenWithBaseline falsely confirmed delivery from quoted output")
	}
}

func TestUntrackedAmbiguousQueuedSurvivesSingleMissingFrame(t *testing.T) {
	// Item 2: untracked ambiguous delivery sees a queued sign at +20s, then one
	// frame misses the sign at +21s -> must NOT fail immediately; settles 15s
	// after last sighting (+35s) without retrying.
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	advance := newTestFakeClock(sp)
	const target, paneID = "worker-1", "wA:p1"
	sp.st.Workers[target] = &Worker{Name: target, Kind: "codex", Thread: mainThread, Status: "working", PaneID: paneID}
	pane.kind, pane.sim, pane.status, pane.screen = "codex", false, "working", busyQueuedScreen("codex")

	tr := sp.Ingest("timer", mainThread, "timer", "untracked missing frame", "", target, "")
	if !sp.beginDeliveryLocked(target, paneID, []*Trigger{tr}, false) {
		t.Fatal("could not journal delivery")
	}
	tracker := &promptAttemptTracker{}
	tracker.wrote.Store(true)
	sp.recordInterruptedDeliveryLocked(target, []*Trigger{tr}, tracker)

	live := map[string]liveAgent{target: {Pane: paneID, Kind: "codex", Status: "working"}}

	// Sighting at +10s and +20s updates last-seen time to +20s (deadline +35s).
	advance(10 * time.Second)
	sp.recoverDeliveries(t.Context(), nil, live)
	advance(10 * time.Second)
	sp.recoverDeliveries(t.Context(), nil, live)
	if tr.Status != "queued" {
		t.Fatalf("settled early at +20s: status=%q", tr.Status)
	}

	// Single frame at +21s misses the queued sign: must keep waiting, not fail.
	advance(time.Second)
	pane.screen = "• Working (21s • esc to interrupt)\n\n› \n"
	sp.recoverDeliveries(t.Context(), nil, live)
	if tr.Status != "queued" || f.count("agent.prompt") != 0 {
		t.Fatalf("single missing frame at +21s failed untracked delivery: status=%q prompts=%d", tr.Status, f.count("agent.prompt"))
	}

	// Even if agent goes idle with readable log at +35s (15s after +20s), it
	// must settle as failed/unknown without auto-retrying because a queued sign
	// was already seen in this attempt.
	advance(14 * time.Second)
	pane.status = "idle"
	pane.screen = "› Ask Codex to do anything\n"
	live[target] = liveAgent{Pane: paneID, Kind: "codex", Status: "idle"}
	sp.recoverDeliveries(t.Context(), nil, live)
	if tr.Status != "failed" || tr.RetryCount != 0 || f.count("agent.prompt") != 0 {
		t.Fatalf("at +35s got status=%q retry=%d prompts=%d, want failed with 0 retries", tr.Status, tr.RetryCount, f.count("agent.prompt"))
	}
}

func TestQueuedReadBackExtensionDoesNotExtendRecoveryEnter(t *testing.T) {
	// Item 3: a queued sign extends read-back only; recovery Enter must keep its
	// original 15s limit and must NOT be sent at +18s.
	f, sp, pane := simAgent(t)
	advance := newTestFakeClock(sp)
	const paneID, worker = "wA:p1", "worker-1"
	tr := queueBatchReceipt(t, sp, paneID)
	pane.kind, pane.sim, pane.status, pane.screen = "claude", false, "working", busyQueuedScreen("claude-composer-placeholder")

	if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) {
		t.Fatal("could not journal delivery")
	}
	tracker := &promptAttemptTracker{}
	tracker.wrote.Store(true)
	sp.recordInterruptedDeliveryLocked(worker, []*Trigger{tr}, tracker)

	live := map[string]liveAgent{worker: {Pane: paneID, Kind: "claude", Status: "working"}}
	sp.recoverDeliveries(t.Context(), nil, live)

	// Sighting at +10s extends read-back to +25s, but Enter limit remains +15s.
	advance(10 * time.Second)
	sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
	if tr.Status != "queued" {
		t.Fatalf("settled early at +10s: %+v", tr.Receipt)
	}

	// At +18s (past original 15s limit), the message ID appears in the input box:
	// must NOT press Enter.
	advance(8 * time.Second)
	pane.screen = "────────\n❯ " + receiptProbe(tr.ID) + "chat:main\n────────\n"
	sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
	if n := f.count("pane.send_keys"); n != 0 {
		t.Fatalf("sent recovery Enter %d times at +18s, want 0", n)
	}
	if rb := tr.Deliveries[worker].ReadBack; rb != nil && rb.EnterSent {
		t.Fatal("EnterSent was claimed at +18s past original 15s limit")
	}
}

func TestQueuedSignEverSeenNeverAutoRetriesOrDuplicatePrompts(t *testing.T) {
	// Item 4: once a queued sign is seen in an attempt, a missing frame at +25s
	// must never schedule an auto-retry; and even if the footer returns at +30s,
	// agent.prompt must never be sent again.
	t.Run("missing_frame_at_25s_never_schedules_retry", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		advance := newTestFakeClock(sp)
		const paneID, worker = "wA:p1", "worker-1"
		tr := queueBatchReceipt(t, sp, paneID)
		pane.kind, pane.sim, pane.status, pane.screen = "claude", false, "working", busyQueuedScreen("claude-footer-only")

		if !sp.beginDeliveryLocked(worker, paneID, []*Trigger{tr}, false) {
			t.Fatal("could not journal delivery")
		}
		tracker := &promptAttemptTracker{}
		tracker.wrote.Store(true)
		sp.recordInterruptedDeliveryLocked(worker, []*Trigger{tr}, tracker)

		live := map[string]liveAgent{worker: {Pane: paneID, Kind: "claude", Status: "working"}}
		sp.recoverDeliveries(t.Context(), nil, live)

		// Sighting at +10s extends read-back deadline to +25s.
		advance(10 * time.Second)
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "queued" {
			t.Fatalf("settled early at +10s: %+v", tr.Receipt)
		}

		// At +25s (deadline reached) the footer is absent in this frame: must
		// settle as unknown without scheduling any retry.
		advance(15 * time.Second)
		pane.status = "idle"
		pane.screen = "────────\n❯ \n────────\n"
		live[worker] = liveAgent{Pane: paneID, Kind: "claude", Status: "idle"}
		sp.reconcilePendingReceipts(t.Context(), sp.now(), live, nil)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" || tr.RetryCount != 0 {
			t.Fatalf("at +25s got status=%q state=%q retry=%d, want failed/unknown with retry=0",
				tr.Status, tr.Receipt.State, tr.RetryCount)
		}
		if n := f.count("agent.prompt"); n != 0 {
			t.Fatalf("agent.prompt called %d times, want 0", n)
		}
	})

	t.Run("pre_retry_gate_holds_when_footer_or_placeholder_returns", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
		}{
			{"claude_footer_only", busyQueuedScreen("claude-footer-only")},
			{"claude_composer_placeholder", busyQueuedScreen("claude-composer-placeholder")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				withLog(t, sp, pane)
				const paneID, worker = "wA:p1", "worker-1"
				tr := queueBatchReceipt(t, sp, paneID)
				tr.RetryCount = 1
				pane.kind, pane.sim, pane.status, pane.screen = "claude", false, "working", tc.screen
				if !sp.checkBeforeRetry(t.Context(), worker, paneID, []*Trigger{tr}) {
					t.Fatal("checkBeforeRetry allowed duplicate prompt while queued footer/placeholder was visible")
				}
				if n := f.count("agent.prompt"); n != 0 {
					t.Fatalf("agent.prompt called %d times, want 0", n)
				}
			})
		}
	})
}

func TestPreRetryQueuedSignPersistsAndNeverPromptsOnNextMissingFrame(t *testing.T) {
	for _, tc := range []struct {
		name         string
		kind         string
		idleScreen   string
		queuedScreen string
	}{
		{
			name:         "claude",
			kind:         "claude",
			idleScreen:   "────────\n❯ \n────────\n",
			queuedScreen: busyQueuedScreen("claude-footer-only"),
		},
		{
			name:         "agy",
			kind:         "antigravity",
			idleScreen:   "────────\n>\n────────\n? for shortcuts   auto\n",
			queuedScreen: busyQueuedScreen("agy"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			withAgentLog(t, sp, pane, tc.kind)
			origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
			promptConfirmWait = 500 * time.Millisecond
			routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
			t.Cleanup(func() {
				promptConfirmWait = origConfirm
				routerSendRetryWaits = origWaits
			})

			now := time.Now().Add(-time.Hour)
			sp.nowFn = func() time.Time { return now }
			tr := queueWorkerReceipt(t, sp)
			const worker, paneID = "worker-1", "wA:p1"
			sp.st.Workers[worker].Kind = tc.kind
			pane.kind, pane.sim, pane.dropPrompts = tc.kind, false, 1
			pane.status, pane.screen = "idle", tc.idleScreen

			// 1. Initial delivery drops without any queued sign, then schedules retry 1.
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("initial agent.prompt count = %d, want 1", got)
			}
			live := map[string]liveAgent{worker: {Pane: paneID, Kind: tc.kind, Status: "idle"}}
			now = tr.Deliveries[worker].ReadBack.Until
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			if tr.Status != "queued" || tr.RetryCount != 1 {
				t.Fatalf("expected retry 1 scheduled, got status=%q retry=%d", tr.Status, tr.RetryCount)
			}

			// 2. First queued sign appears right before retry 1 in checkBeforeRetry.
			now = tr.RetryAt
			pane.status, pane.screen = "working", tc.queuedScreen
			live[worker] = liveAgent{Pane: paneID, Kind: tc.kind, Status: "working"}
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if got := f.count("agent.prompt"); got != 1 || tr.Status != "queued" {
				t.Fatalf("after pre-retry queued sign: prompts=%d status=%q", got, tr.Status)
			}
			if tr.Deliveries[worker].QueuedSeenAt.IsZero() {
				t.Fatal("checkBeforeRetry did not persist QueuedSeenAt on the attempt")
			}

			// 3. Next frame misses the queued sign and agent looks idle: must NOT
			// re-prompt (keep reading until QueuedSeenAt + 15s).
			now = now.Add(5 * time.Second)
			pane.status, pane.screen = "idle", tc.idleScreen
			live[worker] = liveAgent{Pane: paneID, Kind: tc.kind, Status: "idle"}
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("next frame without sign sent duplicate prompt: prompts=%d, want 1", got)
			}
			if tr.Status != "queued" {
				t.Fatalf("settled before QueuedSeenAt + 15s: status=%q receipt=%+v", tr.Status, tr.Receipt)
			}

			// 4. At QueuedSeenAt + 15s with no confirmation: settles as unknown
			// without ever calling agent.prompt a second time.
			now = now.Add(10 * time.Second)
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
				t.Fatalf("at QueuedSeenAt + 15s got status=%q receipt=%+v, want failed/unknown", tr.Status, tr.Receipt)
			}
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("agent.prompt called %d times total, want 1", got)
			}
		})
	}
}

func TestPreRetryCollapsedDraftWithQueuedFooterPersistsAndNeverResends(t *testing.T) {
	for _, tc := range []struct {
		name              string
		kind              string
		idleScreen        string
		draftFooterScreen string
	}{
		{
			name:       "claude",
			kind:       "claude",
			idleScreen: "────────\n❯ \n────────\n",
			draftFooterScreen: strings.Join([]string{
				"✶ Working… (18s · esc to interrupt)",
				"────────",
				"❯ [Pasted text #1 +9 lines]",
				"────────",
				"  Press up to edit queued messages · ctrl+x ctrl+s",
			}, "\n"),
		},
		{
			name:       "agy",
			kind:       "antigravity",
			idleScreen: "────────\n>\n────────\n? for shortcuts   auto\n",
			draftFooterScreen: strings.Join([]string{
				"⠋ Running... (18s · esc to cancel)",
				"────────",
				"> [Pasted text #1 +9 lines]",
				"────────",
				"  Press up to edit queued messages   auto",
			}, "\n"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			withAgentLog(t, sp, pane, tc.kind)
			origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
			promptConfirmWait = 500 * time.Millisecond
			routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
			t.Cleanup(func() {
				promptConfirmWait = origConfirm
				routerSendRetryWaits = origWaits
			})

			now := time.Now().Add(-time.Hour)
			sp.nowFn = func() time.Time { return now }
			tr := queueWorkerReceipt(t, sp)
			const worker, paneID = "worker-1", "wA:p1"
			sp.st.Workers[worker].Kind = tc.kind
			pane.kind, pane.sim, pane.dropPrompts = tc.kind, false, 1
			pane.status, pane.screen = "idle", tc.idleScreen

			// 1. Initial delivery drops without any sign, then schedules retry 1.
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("initial agent.prompt count = %d, want 1", got)
			}
			live := map[string]liveAgent{worker: {Pane: paneID, Kind: tc.kind, Status: "idle"}}
			now = tr.Deliveries[worker].ReadBack.Until
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			if tr.Status != "queued" || tr.RetryCount != 1 {
				t.Fatalf("expected retry 1 scheduled, got status=%q retry=%d", tr.Status, tr.RetryCount)
			}

			// 2. Right before retry 1: unnumbered collapsed draft AND valid queued
			// footer appear on screen together. Must record QueuedSeenAt instead
			// of taking the plain collapsed-draft hold.
			now = tr.RetryAt
			pane.status, pane.screen = "working", tc.draftFooterScreen
			live[worker] = liveAgent{Pane: paneID, Kind: tc.kind, Status: "working"}
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if got := f.count("agent.prompt"); got != 1 || tr.Status != "queued" {
				t.Fatalf("after collapsed draft + queued footer: prompts=%d status=%q", got, tr.Status)
			}
			if tr.Deliveries[worker].QueuedSeenAt.IsZero() {
				t.Fatal("checkBeforeRetry took collapsed-draft hold without persisting QueuedSeenAt")
			}

			// 3. Next frame: both the collapsed draft and the queued footer are
			// gone and the agent looks idle. Must NOT resend agent.prompt.
			now = now.Add(5 * time.Second)
			pane.status, pane.screen = "idle", tc.idleScreen
			live[worker] = liveAgent{Pane: paneID, Kind: tc.kind, Status: "idle"}
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("next frame without draft/footer resent agent.prompt: prompts=%d, want 1", got)
			}
			if tr.Status != "queued" {
				t.Fatalf("settled before QueuedSeenAt + 15s: status=%q receipt=%+v", tr.Status, tr.Receipt)
			}

			// 4. At QueuedSeenAt + 15s with no confirmation: settles as unknown
			// with zero duplicate prompts.
			now = now.Add(10 * time.Second)
			sp.reconcilePendingReceipts(t.Context(), now, live, nil)
			sp.deliver(t.Context(), worker, []*Trigger{tr})
			if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
				t.Fatalf("at QueuedSeenAt + 15s got status=%q receipt=%+v, want failed/unknown", tr.Status, tr.Receipt)
			}
			if got := f.count("agent.prompt"); got != 1 {
				t.Fatalf("agent.prompt called %d times total, want 1", got)
			}
		})
	}

	t.Run("real_loss_without_sign_still_resends", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			kind       string
			idleScreen string
		}{
			{"claude", "claude", "────────\n❯ \n────────\n"},
			{"agy", "antigravity", "────────\n>\n────────\n? for shortcuts   auto\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				withAgentLog(t, sp, pane, tc.kind)
				origConfirm, origWaits := promptConfirmWait, routerSendRetryWaits
				promptConfirmWait = 500 * time.Millisecond
				routerSendRetryWaits = []time.Duration{5 * time.Second, 15 * time.Second}
				t.Cleanup(func() {
					promptConfirmWait = origConfirm
					routerSendRetryWaits = origWaits
				})

				now := time.Now().Add(-time.Hour)
				sp.nowFn = func() time.Time { return now }
				tr := queueWorkerReceipt(t, sp)
				const worker, paneID = "worker-1", "wA:p1"
				sp.st.Workers[worker].Kind = tc.kind
				pane.kind, pane.sim, pane.dropPrompts = tc.kind, false, 1
				pane.status, pane.screen = "idle", tc.idleScreen

				sp.deliver(t.Context(), worker, []*Trigger{tr})
				live := map[string]liveAgent{worker: {Pane: paneID, Kind: tc.kind, Status: "idle"}}
				now = tr.Deliveries[worker].ReadBack.Until
				sp.reconcilePendingReceipts(t.Context(), now, live, nil)
				if tr.Status != "queued" || tr.RetryCount != 1 {
					t.Fatalf("expected retry 1 scheduled, got status=%q retry=%d", tr.Status, tr.RetryCount)
				}

				// Retry 1 with empty idle composer and empty transcript must resend.
				now = tr.RetryAt
				sp.deliver(t.Context(), worker, []*Trigger{tr})
				if got := f.count("agent.prompt"); got != 2 {
					t.Fatalf("real loss without any sign did not resend: prompts=%d, want 2", got)
				}
			})
		}
	})
}
