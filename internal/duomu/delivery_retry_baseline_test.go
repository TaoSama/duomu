package duomu

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestRejectedRetryIgnoresStaleEchoAcrossWorkerRouterAndReload(t *testing.T) {
	t.Run("worker_untracked_stale_echo_and_reload", func(t *testing.T) {
		for _, mode := range []string{"in_memory_expire", "reload_expire", "reload_then_new_echo"} {
			t.Run(mode, func(t *testing.T) {
				f, sp, pane := simAgent(t)
				worker := &Worker{Name: "worker-1", Kind: "agy", Thread: "chat:other", Status: "idle", PaneID: "wA:p1", Task: "original brief"}
				sp.st.Workers[worker.Name] = worker
				sp.st.Settings.Paused = false
				pane.kind, pane.sim, pane.screen = "agy", false, "❯"
				original := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)

				var payload string
				sends := 0
				pane.onPrompt = func(s string) {
					sends++
					payload = s
					if sends == 1 {
						// Rejected attempt still left an echo of the same trigger ID above the prompt.
						pane.screen = "❯ " + s + "\n" + sendFailure + "\n❯"
					}
					// Attempt #2 returns RPC ok without drawing any new echo or writing a log.
				}

				sp.tick(t.Context())
				if sends != 1 || original.Status != "queued" || worker.RetryBrief != original.ID {
					t.Fatalf("first rejection: sends=%d status=%s retry=%q", sends, original.Status, worker.RetryBrief)
				}

				worker.ResumeAt = time.Now().Add(-time.Second)
				sp.tick(t.Context())
				attempt := original.Deliveries[worker.Name]
				if sends != 2 || original.Status != "queued" || attempt.ReadBack == nil ||
					attempt.Baseline == nil || !attempt.Baseline.ScreenOK || attempt.Baseline.Seen != 1 ||
					f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
					t.Fatalf("after retry sync: sends=%d status=%s attempt=%+v pastes=%d keys=%d",
						sends, original.Status, attempt, f.count("pane.send_text"), f.count("pane.send_keys"))
				}

				targetSp := sp
				if mode != "in_memory_expire" {
					targetSp = reopenRouterHub(t, sp)
				}
				tr := targetSp.st.trigger(original.ID)
				w := targetSp.st.Workers[worker.Name]
				rb := tr.Deliveries[worker.Name].ReadBack
				if rb == nil || tr.Deliveries[worker.Name].Baseline == nil || tr.Deliveries[worker.Name].Baseline.Seen != 1 {
					t.Fatalf("%s: lost persisted retry baseline after reload: %+v", mode, tr.Deliveries[worker.Name])
				}

				live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: "agy", Status: "idle"}}
				targetSp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
				if tr.Status != "queued" || w.RetryBrief != tr.ID {
					t.Fatalf("%s: stale rejected echo falsely confirmed retry before deadline: status=%s retry=%q",
						mode, tr.Status, w.RetryBrief)
				}

				if mode == "reload_then_new_echo" {
					pane.screen = "❯ " + payload + "\n" + sendFailure + "\n❯ " + payload + "\n❯"
					targetSp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-500*time.Millisecond), live, nil)
					if tr.Status != "delivered" || w.RetryBrief != "" {
						t.Fatalf("new echo after reload did not confirm retry: status=%s retry=%q", tr.Status, w.RetryBrief)
					}
				} else {
					targetSp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
					if tr.Status != "failed" || w.RetryBrief != "" {
						t.Fatalf("%s: expired retry with only stale echo did not fail: status=%s retry=%q",
							mode, tr.Status, w.RetryBrief)
					}
				}
				if f.count("agent.prompt") != 2 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
					t.Fatalf("%s: unexpected terminal writes: prompts=%d pastes=%d keys=%d",
						mode, f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
				}
			})
		}
	})

	t.Run("router_timer_stale_echo_and_reload", func(t *testing.T) {
		for _, mode := range []string{"in_memory_expire", "reload_then_new_echo"} {
			t.Run(mode, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				wait := promptConfirmWait
				promptConfirmWait = time.Second
				t.Cleanup(func() { promptConfirmWait = wait })

				paneID := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
				pane := f.panes[paneID]
				pane.sim, pane.status, pane.screen = false, "idle", "❯"
				tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")

				var payload string
				sends := 0
				pane.onPrompt = func(s string) {
					sends++
					payload = s
					if sends == 1 {
						pane.screen = "❯ " + s + "\n" + sendFailure + "\n❯"
					}
				}

				sp.tick(t.Context())
				if sends != 1 || tr.Status != "queued" || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 {
					t.Fatalf("first router rejection: sends=%d status=%s turn=%+v", sends, tr.Status, sp.routerTurn)
				}

				ageRouterTurn(t, sp, true)
				sp.tick(t.Context())
				attempt := tr.Deliveries[routerName]
				if sends != 2 || tr.Status != "queued" || attempt.ReadBack == nil ||
					attempt.Baseline == nil || !attempt.Baseline.ScreenOK || attempt.Baseline.Seen != 1 {
					t.Fatalf("router retry sync: sends=%d status=%s attempt=%+v", sends, tr.Status, attempt)
				}

				targetSp := sp
				if mode == "reload_then_new_echo" {
					targetSp = reopenRouterHub(t, sp)
				}
				cur := targetSp.st.trigger(tr.ID)
				rb := cur.Deliveries[routerName].ReadBack
				live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "agy", Status: "idle"}}

				targetSp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
				if cur.Status != "queued" || targetSp.routerTurn == nil || len(targetSp.routerTurn.Rejected) != 1 {
					t.Fatalf("%s: stale echo falsely confirmed router retry: status=%s turn=%+v",
						mode, cur.Status, targetSp.routerTurn)
				}

				if mode == "reload_then_new_echo" {
					pane.screen = "❯ " + payload + "\n" + sendFailure + "\n❯ " + payload + "\n❯"
					targetSp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-500*time.Millisecond), live, nil)
					if cur.Status != "delivered" || targetSp.routerTurn == nil || len(targetSp.routerTurn.Rejected) != 0 {
						t.Fatalf("new router echo after reload did not confirm: status=%s turn=%+v", cur.Status, targetSp.routerTurn)
					}
				} else {
					targetSp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
					if cur.Status != "failed" || (targetSp.routerTurn != nil && len(targetSp.routerTurn.Rejected) != 0) ||
						!strings.Contains(chatEvents(targetSp), "#"+cur.ID) {
						t.Fatalf("expired router retry with stale echo: status=%s turn=%+v events=%q",
							cur.Status, targetSp.routerTurn, chatEvents(targetSp))
					}
				}
				if f.count("agent.prompt") != 2 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
					t.Fatalf("%s: unexpected router terminal writes: prompts=%d pastes=%d keys=%d",
						mode, f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
				}
			})
		}
	})
}

func TestRejectedRetryBaselineGuardsLogAndUnknownReconcile(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	worker := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "tracked brief"}
	sp.st.Workers[worker.Name] = worker
	sp.st.Settings.Paused = false
	pane.kind, pane.sim, pane.screen = "claude", false, "────\n❯\n────\n"

	e := sp.addEntryLocked("event", mainThread, "派出 worker-1", worker.Name, "spawn")
	tr := sp.Ingest("system", mainThread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)
	trackReceipt(e, tr, worker.Name, "")

	// Simulate an earlier rejected attempt that already left both an echo and an old log entry.
	oldPrompt := sp.deliveryPrompt(worker.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
	pane.screen = "❯ " + oldPrompt + "\n────\n❯\n────\n"
	appendReceiptTestLog(t, pane.log, "user", oldPrompt)
	if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, []*Trigger{tr}, false) {
		t.Fatal("journal initial attempt")
	}
	sp.deliveryRejectedLocked(worker.Name, worker.PaneID, []*Trigger{tr}, sendFailure)

	// Retry does nothing new on screen or in the log.
	var retryPrompt string
	pane.onPrompt = func(s string) { retryPrompt = s }
	worker.ResumeAt = time.Now().Add(-time.Second)
	sp.tick(t.Context())

	rb := tr.Deliveries[worker.Name].ReadBack
	base := tr.Deliveries[worker.Name].Baseline
	if tr.Status != "queued" || rb == nil || base == nil || !base.ScreenOK || base.Seen != 1 || !base.LogOK || base.Log.Generation == "" || base.Nonce == "" {
		t.Fatalf("expected persisted screen+log baseline on retry: status=%s rb=%+v base=%+v", tr.Status, rb, base)
	}

	live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: "claude", Status: "idle"}}
	sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
	if tr.Status != "queued" {
		t.Fatalf("old screen echo or old log entry confirmed retry during grace: status=%s", tr.Status)
	}

	// Expire grace -> receipt turns unknown while retaining the retry baseline.
	sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
	if tr.Status != "failed" || tr.Receipt.State != "unknown" || tr.Receipt.Baseline == nil {
		t.Fatalf("expired tracked retry lost unknown state or baseline: status=%s receipt=%+v", tr.Status, tr.Receipt)
	}
	if view := sp.receiptViewLocked(tr, nil); view.Baseline != nil {
		t.Fatalf("receiptViewLocked leaked internal baseline: %+v", view.Baseline)
	}

	// Late 5-minute reconcile must ALSO ignore the old echo and old log entry.
	now := time.Now()
	sp.reconcileUnknownReceipts(t.Context(), now, live)
	if tr.Receipt.State != "unknown" || tr.Status != "failed" {
		t.Fatalf("late reconcile falsely confirmed retry from old evidence: status=%s receipt=%+v", tr.Status, tr.Receipt)
	}

	// Appending a genuinely NEW log entry (with this attempt's retry marker) DOES confirm it.
	appendReceiptTestLog(t, pane.log, "user", retryPrompt)
	sp.reconcileUnknownReceipts(t.Context(), now.Add(receiptReconcileEvery), live)
	if tr.Receipt.State != "in_session" || tr.Status != "delivered" || tr.Receipt.Baseline != nil {
		t.Fatalf("new log entry past baseline did not confirm late receipt: status=%s receipt=%+v", tr.Status, tr.Receipt)
	}
	if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
		t.Fatalf("unexpected sends: prompts=%d pastes=%d", f.count("agent.prompt"), f.count("pane.send_text"))
	}
}

func TestRejectedRetryWithoutBaselineStaysUncertain(t *testing.T) {
	_, sp, pane := simAgent(t)
	withLog(t, sp, pane)
	worker := &Worker{Name: "worker-1", Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: "wA:p1", Task: "brief"}
	sp.st.Workers[worker.Name] = worker
	tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)
	oldPrompt := sp.deliveryPrompt(worker.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
	pane.kind, pane.sim, pane.screen = "claude", false, "❯ "+oldPrompt+"\n────\n❯\n────\n"
	appendReceiptTestLog(t, pane.log, "user", oldPrompt)

	// Stage a retrying delivery that lacks any persisted baseline (e.g. baseline read failed).
	worker.RetryBrief = tr.ID
	submitted := receiptTime()
	if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, []*Trigger{tr}, false) ||
		!sp.deferDeliveryReadBackLocked(worker.Name, []*Trigger{tr}, promptUnknown.why(), submitted) {
		t.Fatal("could not stage retrying delivery without baseline")
	}

	rb := tr.Deliveries[worker.Name].ReadBack
	live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: "claude", Status: "idle"}}
	sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
	if tr.Status != "queued" || worker.RetryBrief != tr.ID {
		t.Fatalf("retry without baseline confirmed from unanchored evidence: status=%s retry=%q", tr.Status, worker.RetryBrief)
	}

	sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
	if tr.Status != "failed" || worker.RetryBrief != "" {
		t.Fatalf("retry without baseline did not expire failed: status=%s retry=%q", tr.Status, worker.RetryBrief)
	}
}

func TestRejectedRetryLogRotationAndTruncationStayUncertain(t *testing.T) {
	t.Run("inode_rotation_grace_and_late_reconcile", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		worker := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "tracked brief"}
		sp.st.Workers[worker.Name] = worker
		sp.st.Settings.Paused = false
		pane.kind, pane.sim, pane.screen = "claude", false, "────\n❯\n────\n"

		e := sp.addEntryLocked("event", mainThread, "派出 worker-1", worker.Name, "spawn")
		tr := sp.Ingest("system", mainThread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)
		trackReceipt(e, tr, worker.Name, "")

		oldPrompt := sp.deliveryPrompt(worker.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
		appendReceiptTestLog(t, pane.log, "user", oldPrompt)
		if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, []*Trigger{tr}, false) {
			t.Fatal("journal initial attempt")
		}
		sp.deliveryRejectedLocked(worker.Name, worker.PaneID, []*Trigger{tr}, sendFailure)

		// Retry succeeds at RPC layer without producing any new echo or log entry.
		pane.onPrompt = func(string) {}
		worker.ResumeAt = time.Now().Add(-time.Second)
		sp.tick(t.Context())
		if tr.Status != "queued" || tr.Deliveries[worker.Name].ReadBack == nil || tr.Deliveries[worker.Name].Baseline == nil {
			t.Fatalf("retry did not stage baseline+readback: status=%s attempt=%+v", tr.Status, tr.Deliveries[worker.Name])
		}

		// Copy exact bytes to a new inode and atomically replace pane.log.
		raw, err := os.ReadFile(pane.log)
		if err != nil {
			t.Fatal(err)
		}
		rotated := pane.log + ".rotated"
		if err := os.WriteFile(rotated, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(rotated, pane.log); err != nil {
			t.Fatal(err)
		}

		reopened := reopenRouterHub(t, sp)
		cur := reopened.st.trigger(tr.ID)
		attempt := cur.Deliveries[worker.Name]
		if attempt.ReadBack == nil || attempt.Baseline == nil || attempt.Baseline.Log.Generation == "" {
			t.Fatalf("reloaded attempt lost baseline: %+v", attempt)
		}
		live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: "claude", Status: "idle"}}

		reopened.reconcilePendingReceipts(t.Context(), attempt.ReadBack.Until.Add(-time.Second), live, nil)
		if cur.Status != "queued" {
			t.Fatalf("rotated old log falsely confirmed retry in grace: status=%s", cur.Status)
		}
		reopened.reconcilePendingReceipts(t.Context(), attempt.ReadBack.Until, live, nil)
		if cur.Status != "failed" || cur.Receipt.State != "unknown" || cur.Receipt.Baseline == nil {
			t.Fatalf("expired retry lost unknown+baseline: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}

		reopened2 := reopenRouterHub(t, reopened)
		cur2 := reopened2.st.trigger(tr.ID)
		if cur2.Receipt == nil || cur2.Receipt.Baseline == nil || !reopened2.currentReceiptLocked(cur2) {
			t.Fatalf("reloaded receipt lost baseline or ownership: %+v", cur2.Receipt)
		}
		reopened2.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if cur2.Status != "failed" || cur2.Receipt.State != "unknown" {
			t.Fatalf("rotated old log falsely confirmed late reconcile: status=%s receipt=%+v", cur2.Status, cur2.Receipt)
		}
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
			t.Fatalf("unexpected writes: prompts=%d pastes=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
		}
	})

	t.Run("sync_truncation_ignores_earlier_old_record", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		worker := &Worker{Name: "worker-1", Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: "wA:p1", Task: "brief"}
		sp.st.Workers[worker.Name] = worker
		sp.st.Settings.Paused = false
		pane.kind, pane.sim, pane.screen = "claude", false, "────\n❯\n────\n"
		tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)

		oldPrompt := sp.deliveryPrompt(worker.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
		appendReceiptTestLog(t, pane.log, "user", oldPrompt)
		fiBeforeTrail, err := os.Stat(pane.log)
		if err != nil {
			t.Fatal(err)
		}
		appendReceiptTestLog(t, pane.log, "assistant", "unrelated trailing line to truncate during retry")

		if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, []*Trigger{tr}, false) {
			t.Fatal("journal initial attempt")
		}
		sp.deliveryRejectedLocked(worker.Name, worker.PaneID, []*Trigger{tr}, sendFailure)

		pane.onPrompt = func(string) {
			// Truncate only the trailing unrelated line while keeping the earlier old prompt.
			if err := os.Truncate(pane.log, fiBeforeTrail.Size()); err != nil {
				t.Errorf("truncate log: %v", err)
			}
		}
		worker.ResumeAt = time.Now().Add(-time.Second)
		sp.tick(t.Context())

		rb := tr.Deliveries[worker.Name].ReadBack
		if tr.Status != "queued" || rb == nil || worker.RetryBrief != tr.ID {
			t.Fatalf("truncated old log falsely confirmed sync retry: status=%s rb=%+v retry=%q", tr.Status, rb, worker.RetryBrief)
		}
		live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: "claude", Status: "idle"}}
		sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
		if tr.Status != "queued" {
			t.Fatalf("truncated old log falsely confirmed retry during grace: status=%s", tr.Status)
		}
		sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
		if tr.Status != "failed" || worker.RetryBrief != "" {
			t.Fatalf("truncated retry did not expire failed: status=%s retry=%q", tr.Status, worker.RetryBrief)
		}
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
			t.Fatalf("unexpected writes: prompts=%d pastes=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
		}
	})

	t.Run("strict_cursor_rejects_out_of_window_offset", func(t *testing.T) {
		path := t.TempDir() + "/big.jsonl"
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		// Write a valid old event line, then > promptLogTail bytes of unrelated filler.
		if _, err := f.WriteString(`{"type":"user","message":{"role":"user","content":"[collie] 1 new event\n\n#t9 · old"}}` + "\n"); err != nil {
			t.Fatal(err)
		}
		baseCur, ok := promptLogBaseline(path)
		if !ok {
			t.Fatal("capture log baseline")
		}
		baseCur.Nonce = retryNonce()
		chunk := strings.Repeat(`{"type":"assistant","message":{"content":"x"}}`+"\n", 1024)
		for written := int64(0); written <= promptLogTail+64; written += int64(len(chunk)) {
			if _, err := f.WriteString(chunk); err != nil {
				t.Fatal(err)
			}
		}
		// Append a line with #t9 and matching nonce inside the tail; strict mode must still refuse because baseOffset fell out of window.
		if _, err := f.WriteString(`{"type":"user","message":{"role":"user","content":"[collie] 1 new event\n\n#t9 · later · ` + retryMarker(baseCur.Nonce) + `"}}` + "\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()

		strictRes := logPromptEventsWithMode(path, []string{"t9"}, baseCur, true)
		if len(strictRes.Found) != 0 || !strictRes.Broken || !strictRes.Strict {
			t.Fatalf("strict mode returned hits or missed broken cursor outside tail window: %+v", strictRes)
		}
		plainRes := logPromptEvents(path, []string{"t9"}, baseCur)
		if len(plainRes.Found) != 1 || plainRes.Found[0] != "t9" {
			t.Fatalf("plain mode did not keep tail fallback: %+v", plainRes)
		}
	})
}

func TestStrictPromptLogReadErrorBreaksCursor(t *testing.T) {
	mark := promptEventCursor{Generation: "old", Offset: 1, Anchor: "anchor", Nonce: "nonce"}
	// A directory opens and stats successfully, then fails the header read.
	res := logPromptEventsWithMode(t.TempDir(), []string{"t1"}, mark, true)
	if !res.Broken || !res.Strict || len(res.Found) != 0 {
		t.Fatalf("strict read error = %+v, want a broken cursor without hits", res)
	}
}

func TestRecoverDeliveriesReadBackPersistFailurePreservesRetryBaseline(t *testing.T) {
	for _, target := range []string{"worker-1", routerName} {
		t.Run(target, func(t *testing.T) {
			f, sp, workerPane := simAgent(t)
			paneID := "wA:p1"
			pane := workerPane
			var tr *Trigger
			if target == routerName {
				paneID = f.add("router", routerLabel, routerName, "agy", sp.routerDir())
				pane = f.panes[paneID]
				tr = sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
			} else {
				w := &Worker{Name: target, Kind: "agy", Thread: "chat:other", Status: "idle", PaneID: paneID, Task: "brief"}
				sp.st.Workers[target] = w
				tr = sp.Ingest("system", w.Thread, routerName, workerBrief("collie", w), "", target, target)
			}
			oldPrompt := sp.deliveryPrompt(target, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
			pane.kind, pane.sim, pane.status = "agy", false, "idle"
			pane.screen = "❯ " + oldPrompt + "\n" + sendFailure + "\n❯"

			// Prior rejection + pre-submit baseline persisted before restart (0 retry prompts sent).
			if !sp.beginDeliveryLocked(target, paneID, []*Trigger{tr}, false) {
				t.Fatal("journal rejected initial attempt")
			}
			sp.deliveryRejectedLocked(target, paneID, []*Trigger{tr}, sendFailure)
			if target == routerName {
				ageRouterTurn(t, sp, true)
			}
			base := &deliveryBaseline{ScreenOK: true, Seen: 1, LogOK: true}
			if !sp.beginDeliveryLocked(target, paneID, []*Trigger{tr}, false, base) {
				t.Fatal("journal retry attempt with baseline")
			}

			reopened := reopenRouterHub(t, sp)
			if _, err := reopened.db.Exec(`CREATE TRIGGER fail_readback_write BEFORE UPDATE ON triggers
				WHEN NEW.data LIKE '%"read_back"%' BEGIN SELECT RAISE(ABORT, 'simulated read-back journal failure'); END`); err != nil {
				t.Fatal(err)
			}

			live := map[string]liveAgent{target: {Pane: paneID, Kind: "agy", Status: "idle"}}
			reopened.recoverDeliveries(t.Context(), nil, live)

			cur := reopened.st.trigger(tr.ID)
			if cur.Status != "queued" || cur.Deliveries[target].ReadBack != nil ||
				cur.Deliveries[target].Baseline == nil || cur.Deliveries[target].Baseline.Seen != 1 {
				t.Fatalf("readback persist failure bypassed baseline or dropped attempt: status=%s attempt=%+v", cur.Status, cur.Deliveries[target])
			}
			if f.count("agent.prompt") != 0 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
				t.Fatalf("unexpected terminal writes: prompts=%d pastes=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
			}

			// Once SQLite is writable again, recoverDeliveries stages ReadBack with the baseline intact.
			if _, err := reopened.db.Exec(`DROP TRIGGER fail_readback_write`); err != nil {
				t.Fatal(err)
			}
			reopened.recoverDeliveries(t.Context(), nil, live)
			rb := cur.Deliveries[target].ReadBack
			if rb == nil || cur.Deliveries[target].Baseline == nil || cur.Deliveries[target].Baseline.Seen != 1 {
				t.Fatalf("recovery after DB heal lost ReadBack or baseline: %+v", cur.Deliveries[target])
			}
			reopened.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
			if cur.Status != "queued" {
				t.Fatalf("stale echo confirmed recovered retry: status=%s", cur.Status)
			}
			reopened.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
			if cur.Status != "failed" {
				t.Fatalf("recovered retry with only stale echo did not expire failed: status=%s", cur.Status)
			}
			if target == routerName && reopened.routerTurn != nil && len(reopened.routerTurn.Rejected) != 0 {
				t.Fatalf("router Rejected not cleared: %+v", reopened.routerTurn)
			}
			if target != routerName && reopened.st.Workers[target].RetryBrief != "" {
				t.Fatalf("worker RetryBrief not cleared: %+v", reopened.st.Workers[target])
			}
		})
	}
}
