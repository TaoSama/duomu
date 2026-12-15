package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setupTrackedWorkerRetryWithLog(t *testing.T, createEmpty, removeLog bool) (*fakeHerdr, *Super, *fakePane, *Worker, *Trigger, string) {
	t.Helper()
	f, sp, pane := simAgent(t)
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })

	pane.kind, pane.sim, pane.status, pane.screen = "claude", false, "idle", "❯"
	pane.onPrompt = func(string) {}
	withLog(t, sp, pane)

	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "tracked"}
	sp.st.Workers[w.Name] = w
	e := sp.addEntryLocked("event", mainThread, "派出 worker-1", w.Name, "spawn")
	tr := sp.Ingest("system", mainThread, routerName, workerBrief("collie", w), "", w.Name, w.Name)
	trackReceipt(e, tr, w.Name, "")
	if tr.Receipt == nil {
		t.Fatalf("expected tracked trigger, got nil receipt")
	}

	oldPrompt := sp.deliveryPrompt(w.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
	appendReceiptTestLog(t, pane.log, "user", oldPrompt)
	oldLogCopy := filepath.Join(t.TempDir(), "old-inode.jsonl")
	if err := os.Rename(pane.log, oldLogCopy); err != nil {
		t.Fatal(err)
	}
	if createEmpty {
		if err := os.WriteFile(pane.log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	} else if !removeLog {
		if err := os.Rename(oldLogCopy, pane.log); err != nil {
			t.Fatal(err)
		}
	}

	if !sp.beginDeliveryLocked(w.Name, w.PaneID, []*Trigger{tr}, false) {
		t.Fatal("journal initial rejected attempt")
	}
	sp.deliveryRejectedLocked(w.Name, w.PaneID, []*Trigger{tr}, sendFailure)
	w.ResumeAt = time.Now().Add(-time.Second)
	return f, sp, pane, w, tr, oldLogCopy
}

func TestRejectedRetryEmptyLogSwapBackToOldInodeStaysUncertain(t *testing.T) {
	t.Run("sync_swap_back", func(t *testing.T) {
		f, sp, pane, w, tr, oldInode := setupTrackedWorkerRetryWithLog(t, true, false)
		pane.onPrompt = func(string) {
			if err := os.Rename(oldInode, pane.log); err != nil {
				t.Errorf("swap old inode back: %v", err)
			}
		}

		sp.tick(t.Context())
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
			t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
		}
		attempt := tr.Deliveries[w.Name]
		if tr.Status != "queued" || attempt.ReadBack == nil {
			t.Fatalf("sync swap-back confirmed stale inode: status=%s attempt=%+v", tr.Status, attempt)
		}
		if attempt.Baseline == nil || attempt.Baseline.LogOK {
			t.Fatalf("sync did not persist broken log baseline: %+v", attempt.Baseline)
		}

		reloaded := reopenRouterHub(t, sp)
		cur := reloaded.st.trigger(tr.ID)
		if cur.Deliveries[w.Name].Baseline == nil || cur.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("reloaded baseline lost broken state: %+v", cur.Deliveries[w.Name].Baseline)
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
		rb := cur.Deliveries[w.Name].ReadBack
		reloaded.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
		if cur.Status != "queued" {
			t.Fatalf("grace confirmed swapped old inode: status=%s", cur.Status)
		}
		reloaded.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
		if cur.Status != "failed" || cur.Receipt == nil || cur.Receipt.State != "unknown" || cur.Receipt.Baseline == nil || cur.Receipt.Baseline.LogOK {
			t.Fatalf("expected failed/unknown with broken baseline: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}
		reloaded.receiptReconcileAt = time.Time{}
		reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if cur.Status != "failed" || cur.Receipt.State != "unknown" {
			t.Fatalf("late reconcile confirmed swapped old inode: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}
	})

	t.Run("grace_swap_back_and_reload", func(t *testing.T) {
		f, sp, pane, w, tr, oldInode := setupTrackedWorkerRetryWithLog(t, true, false)
		sp.tick(t.Context())
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
			t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
		}
		base := tr.Deliveries[w.Name].Baseline
		if tr.Status != "queued" || tr.Deliveries[w.Name].ReadBack == nil || base == nil || !base.LogOK || !strings.HasPrefix(base.Log.Generation, "file:") {
			t.Fatalf("expected queued grace with file-identity baseline: status=%s attempt=%+v", tr.Status, tr.Deliveries[w.Name])
		}

		reloaded := reopenRouterHub(t, sp)
		if err := os.Rename(oldInode, pane.log); err != nil {
			t.Fatal(err)
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
		cur := reloaded.st.trigger(tr.ID)
		rb := cur.Deliveries[w.Name].ReadBack
		reloaded.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
		if cur.Status != "queued" {
			t.Fatalf("grace confirmed swapped old inode: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}
		if cur.Deliveries[w.Name].Baseline == nil || cur.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("grace did not invalidate broken log baseline: %+v", cur.Deliveries[w.Name].Baseline)
		}

		reloaded2 := reopenRouterHub(t, reloaded)
		cur2 := reloaded2.st.trigger(tr.ID)
		if cur2.Deliveries[w.Name].Baseline == nil || cur2.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("reloaded grace baseline lost invalidation: %+v", cur2.Deliveries[w.Name].Baseline)
		}
		reloaded2.reconcilePendingReceipts(t.Context(), cur2.Deliveries[w.Name].ReadBack.Until, live, nil)
		if cur2.Status != "failed" || cur2.Receipt == nil || cur2.Receipt.State != "unknown" {
			t.Fatalf("grace did not expire failed/unknown: status=%s receipt=%+v", cur2.Status, cur2.Receipt)
		}
	})

	t.Run("late_reconcile_swap_back_and_reload", func(t *testing.T) {
		f, sp, pane, w, tr, oldInode := setupTrackedWorkerRetryWithLog(t, true, false)
		sp.tick(t.Context())
		if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
			t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
		sp.reconcilePendingReceipts(t.Context(), tr.Deliveries[w.Name].ReadBack.Until, live, nil)
		if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" || tr.Receipt.Baseline == nil || !tr.Receipt.Baseline.LogOK {
			t.Fatalf("expected failed/unknown with valid empty-file baseline: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}

		reloaded := reopenRouterHub(t, sp)
		cur := reloaded.st.trigger(tr.ID)
		if cur.Receipt == nil || cur.Receipt.Baseline == nil || !cur.Receipt.Baseline.LogOK || !reloaded.currentReceiptLocked(cur) {
			t.Fatalf("reloaded receipt lost ownership or baseline: receipt=%+v", cur.Receipt)
		}
		if err := os.Rename(oldInode, pane.log); err != nil {
			t.Fatal(err)
		}
		reloaded.receiptReconcileAt = time.Time{}
		reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if cur.Status != "failed" || cur.Receipt.State != "unknown" || reloaded.receiptReconcileAfter != tr.ID {
			t.Fatalf("late reconcile confirmed swapped old inode or skipped trigger: status=%s receipt=%+v after=%q", cur.Status, cur.Receipt, reloaded.receiptReconcileAfter)
		}
		if cur.Receipt.Baseline == nil || cur.Receipt.Baseline.LogOK {
			t.Fatalf("late reconcile did not persist broken log baseline: %+v", cur.Receipt.Baseline)
		}

		reloaded2 := reopenRouterHub(t, reloaded)
		cur2 := reloaded2.st.trigger(tr.ID)
		if cur2.Receipt == nil || cur2.Receipt.Baseline == nil || cur2.Receipt.Baseline.LogOK {
			t.Fatalf("reloaded late receipt lost broken baseline: %+v", cur2.Receipt)
		}
		reloaded2.receiptReconcileAt = time.Time{}
		reloaded2.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if cur2.Status != "failed" || cur2.Receipt.State != "unknown" {
			t.Fatalf("second late reconcile confirmed swapped old inode: status=%s receipt=%+v", cur2.Status, cur2.Receipt)
		}
	})

	t.Run("missing_log_at_baseline_pauses_log_confirmation", func(t *testing.T) {
		_, sp, pane, w, tr, oldInode := setupTrackedWorkerRetryWithLog(t, false, true)
		pane.onPrompt = func(string) {
			if err := os.Rename(oldInode, pane.log); err != nil {
				t.Errorf("restore old inode after missing baseline: %v", err)
			}
		}
		sp.tick(t.Context())
		if tr.Status != "queued" || tr.Deliveries[w.Name].Baseline == nil || tr.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("missing log baseline did not pause log confirmation: status=%s attempt=%+v", tr.Status, tr.Deliveries[w.Name])
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
		rb := tr.Deliveries[w.Name].ReadBack
		sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
		if tr.Status != "queued" {
			t.Fatalf("grace confirmed log despite missing baseline: status=%s", tr.Status)
		}
		sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
		if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
			t.Fatalf("expected failed/unknown: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}
		sp.receiptReconcileAt = time.Time{}
		sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" {
			t.Fatalf("late reconcile confirmed log despite missing baseline: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}
	})

	t.Run("empty_file_same_inode_append_confirms", func(t *testing.T) {
		for _, phase := range []string{"sync", "grace", "late"} {
			t.Run(phase, func(t *testing.T) {
				_, sp, pane, w, tr, _ := setupTrackedWorkerRetryWithLog(t, true, false)
				var sent string
				pane.onPrompt = func(s string) {
					sent = s
					if phase == "sync" {
						appendReceiptTestLog(t, pane.log, "user", s)
					}
				}
				sp.tick(t.Context())
				if phase == "sync" {
					if tr.Status != "delivered" || tr.Receipt.State != "in_session" {
						t.Fatalf("sync did not confirm genuine append to same empty inode: status=%s receipt=%+v", tr.Status, tr.Receipt)
					}
					return
				}
				live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
				rb := tr.Deliveries[w.Name].ReadBack
				if phase == "grace" {
					appendReceiptTestLog(t, pane.log, "user", sent)
					sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
					if tr.Status != "delivered" || tr.Receipt.State != "in_session" {
						t.Fatalf("grace did not confirm genuine append to same empty inode: status=%s receipt=%+v", tr.Status, tr.Receipt)
					}
					return
				}
				sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
				reloaded := reopenRouterHub(t, sp)
				cur := reloaded.st.trigger(tr.ID)
				appendReceiptTestLog(t, pane.log, "user", sent)
				reloaded.receiptReconcileAt = time.Time{}
				reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
				if cur.Status != "delivered" || cur.Receipt.State != "in_session" {
					t.Fatalf("late reconcile did not confirm genuine append to same empty inode: status=%s receipt=%+v", cur.Status, cur.Receipt)
				}
			})
		}
	})
}

func TestRejectedRetrySameInodeTruncateRewriteStaysUncertain(t *testing.T) {
	t.Run("low_level_anchor_rejects_same_inode_rewrite_keeping_first_line", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		header := `{"type":"assistant","message":{"content":"session start header"}}` + "\n"
		oldInput := `{"type":"user","message":{"role":"user","content":"[collie] 1 new event\n\n#t9 · rejected"}}` + "\n"
		if err := os.WriteFile(path, []byte(header+oldInput), 0o600); err != nil {
			t.Fatal(err)
		}
		base, ok := promptLogBaseline(path)
		if !ok || base.Offset != int64(len(header+oldInput)) || base.Anchor == "" {
			t.Fatalf("unexpected baseline: ok=%v cur=%+v", ok, base)
		}
		base.Nonce = retryNonce()

		// Truncate same inode back to first line: must report broken and no hits.
		if err := os.Truncate(path, int64(len(header))); err != nil {
			t.Fatal(err)
		}
		truncRes := logPromptEventsWithMode(path, []string{"t9"}, base, true)
		if len(truncRes.Found) != 0 || !truncRes.Broken || !truncRes.Strict {
			t.Fatalf("truncated same inode not rejected: %+v", truncRes)
		}

		// Rewrite same inode keeping identical first line, pushing old #t9 past base.Offset.
		padding := `{"type":"assistant","message":{"content":"` + strings.Repeat("p", len(oldInput)+32) + `"}}` + "\n"
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(padding + oldInput); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()

		rewrittenRes := logPromptEventsWithMode(path, []string{"t9"}, base, true)
		if len(rewrittenRes.Found) != 0 || !rewrittenRes.Broken || !rewrittenRes.Strict {
			t.Fatalf("same-inode rewrite keeping first line bypassed strict anchor: %+v", rewrittenRes)
		}

		// Positive control: genuine append with this attempt's retry marker confirms.
		freshPath := filepath.Join(t.TempDir(), "fresh.jsonl")
		if err := os.WriteFile(freshPath, []byte(header+oldInput), 0o600); err != nil {
			t.Fatal(err)
		}
		freshBase, ok := promptLogBaseline(freshPath)
		if !ok {
			t.Fatal("capture fresh baseline")
		}
		freshBase.Nonce = retryNonce()
		retryInput := `{"type":"user","message":{"role":"user","content":"[collie] 1 new event\n\n#t9 · retry · ` + retryMarker(freshBase.Nonce) + `"}}` + "\n"
		ff, err := os.OpenFile(freshPath, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ff.WriteString(retryInput); err != nil {
			ff.Close()
			t.Fatal(err)
		}
		ff.Close()
		okRes := logPromptEventsWithMode(freshPath, []string{"t9"}, freshBase, true)
		if len(okRes.Found) != 1 || okRes.Found[0] != "t9" || okRes.Broken || !okRes.Strict {
			t.Fatalf("genuine append to untouched inode failed: %+v", okRes)
		}
	})

	t.Run("persisted_broken_state_blocks_reacceptance_across_grace_and_late_reconcile", func(t *testing.T) {
		_, sp, pane, w, tr, _ := setupTrackedWorkerRetryWithLog(t, false, false)
		origBytes, err := os.ReadFile(pane.log)
		if err != nil {
			t.Fatal(err)
		}

		sp.tick(t.Context())
		rb := tr.Deliveries[w.Name].ReadBack
		if tr.Status != "queued" || rb == nil || tr.Deliveries[w.Name].Baseline == nil || !tr.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("expected queued grace with valid baseline: status=%s attempt=%+v", tr.Status, tr.Deliveries[w.Name])
		}

		// Observe truncation on same inode during grace -> must persist LogOK=false.
		if err := os.Truncate(pane.log, 0); err != nil {
			t.Fatal(err)
		}
		live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
		sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
		if tr.Deliveries[w.Name].Baseline == nil || tr.Deliveries[w.Name].Baseline.LogOK {
			t.Fatalf("truncation during grace did not persist broken log baseline: %+v", tr.Deliveries[w.Name].Baseline)
		}

		// Even if the same inode is rewritten with the original bytes + duplicate old record past baseline,
		// persisted broken state prevents re-acceptance across reload, grace, and late reconcile.
		f, err := os.OpenFile(pane.log, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(origBytes, origBytes...)); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()

		reloaded := reopenRouterHub(t, sp)
		cur := reloaded.st.trigger(tr.ID)
		reloaded.reconcilePendingReceipts(t.Context(), cur.Deliveries[w.Name].ReadBack.Until.Add(-500*time.Millisecond), live, nil)
		if cur.Status != "queued" {
			t.Fatalf("reloaded grace re-accepted broken log: status=%s", cur.Status)
		}
		reloaded.reconcilePendingReceipts(t.Context(), cur.Deliveries[w.Name].ReadBack.Until, live, nil)
		if cur.Status != "failed" || cur.Receipt == nil || cur.Receipt.State != "unknown" || cur.Receipt.Baseline == nil || cur.Receipt.Baseline.LogOK {
			t.Fatalf("expected failed/unknown with persisted broken baseline: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}
		reloaded.receiptReconcileAt = time.Time{}
		reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if cur.Status != "failed" || cur.Receipt.State != "unknown" {
			t.Fatalf("late reconcile re-accepted broken log: status=%s receipt=%+v", cur.Status, cur.Receipt)
		}
	})
}
