package duomu

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func rewriteSameInodeKeepingBothAnchors(t *testing.T, path, eventID string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	if len(lines) < 3 {
		t.Fatalf("expected at least 3 log lines, got %d", len(lines))
	}
	header, oldLine, tail := lines[0], lines[1], bytes.Join(lines[2:], nil)
	marker := []byte("#" + eventID)
	masked := bytes.ReplaceAll(oldLine, marker, bytes.Repeat([]byte("X"), len(marker)))
	if len(masked) != len(oldLine) {
		t.Fatalf("masked line length changed: %d vs %d", len(masked), len(oldLine))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(header); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(masked); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(tail); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(oldLine); err != nil {
		t.Fatal(err)
	}
}

func TestRejectedRetrySameInodeMiddleRewritePreservingBothAnchors(t *testing.T) {
	for _, phase := range []string{"sync", "grace", "late"} {
		t.Run(phase, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			wait := promptConfirmWait
			promptConfirmWait = time.Second
			t.Cleanup(func() { promptConfirmWait = wait })

			pane.kind, pane.sim, pane.status, pane.screen = "claude", false, "idle", "❯"
			withLog(t, sp, pane)

			w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "tracked"}
			sp.st.Workers[w.Name] = w
			e := sp.addEntryLocked("event", mainThread, "派出 worker-1", w.Name, "spawn")
			tr := sp.Ingest("system", mainThread, routerName, workerBrief("collie", w), "", w.Name, w.Name)
			trackReceipt(e, tr, w.Name, "")

			// Header line + old rejected input + >256-byte tail log so both head and 256B tail anchor survive middle rewrite.
			appendReceiptTestLog(t, pane.log, "assistant", "session header")
			oldPrompt := sp.deliveryPrompt(w.Name, "collie", []*Trigger{tr}, larkDelivery{}, false, 0)
			appendReceiptTestLog(t, pane.log, "user", oldPrompt)
			appendReceiptTestLog(t, pane.log, "assistant", strings.Repeat("tail-anchor-padding-", 20))

			if !sp.beginDeliveryLocked(w.Name, w.PaneID, []*Trigger{tr}, false) {
				t.Fatal("journal initial rejected attempt")
			}
			sp.deliveryRejectedLocked(w.Name, w.PaneID, []*Trigger{tr}, sendFailure)
			w.ResumeAt = time.Now().Add(-time.Second)

			var retryPrompt string
			pane.onPrompt = func(s string) {
				retryPrompt = s
				if phase == "sync" {
					rewriteSameInodeKeepingBothAnchors(t, pane.log, tr.ID)
				}
			}

			sp.tick(t.Context())
			if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
				t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
			}
			if tr.Status != "queued" || tr.Deliveries[w.Name].ReadBack == nil {
				t.Fatalf("%s: middle rewrite confirmed retry during sync: status=%s attempt=%+v", phase, tr.Status, tr.Deliveries[w.Name])
			}

			live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}
			rb := tr.Deliveries[w.Name].ReadBack
			if phase == "grace" {
				rewriteSameInodeKeepingBothAnchors(t, pane.log, tr.ID)
				sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
				if tr.Status != "queued" {
					t.Fatalf("grace confirmed same-inode middle rewrite: status=%s receipt=%+v", tr.Status, tr.Receipt)
				}
			}
			sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
			if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
				t.Fatalf("%s: expected failed/unknown after grace: status=%s receipt=%+v", phase, tr.Status, tr.Receipt)
			}

			if phase == "late" {
				reloaded := reopenRouterHub(t, sp)
				cur := reloaded.st.trigger(tr.ID)
				rewriteSameInodeKeepingBothAnchors(t, pane.log, tr.ID)
				reloaded.receiptReconcileAt = time.Time{}
				reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
				if cur.Status != "failed" || cur.Receipt.State != "unknown" {
					t.Fatalf("late reconcile confirmed same-inode middle rewrite: status=%s receipt=%+v", cur.Status, cur.Receipt)
				}
				// Positive control: appending the actual retry prompt (with this attempt's nonce) confirms.
				appendReceiptTestLog(t, pane.log, "user", retryPrompt)
				reloaded.receiptReconcileAt = time.Time{}
				reloaded.reconcileUnknownReceipts(t.Context(), time.Now().Add(receiptReconcileEvery), live)
				if cur.Status != "delivered" || cur.Receipt.State != "in_session" {
					t.Fatalf("genuine retry prompt with nonce did not confirm: status=%s receipt=%+v", cur.Status, cur.Receipt)
				}
			}
		})
	}
}

func TestRejectedRetryInvalidationWriteFailureBlocksReacceptance(t *testing.T) {
	const failInvalidateTrigger = `CREATE TRIGGER fail_log_invalidation BEFORE UPDATE ON triggers
		WHEN OLD.data LIKE '%"log_ok":true%' AND NEW.data NOT LIKE '%"log_ok":true%'
		BEGIN SELECT RAISE(ABORT, 'simulated invalidation write failure'); END`

	for _, phase := range []string{"sync", "grace", "late"} {
		for _, mode := range []string{"reload_after_1811", "in_process_heal"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				f, sp, pane, w, tr, _ := setupTrackedWorkerRetryWithLog(t, false, false)
				origBytes, err := os.ReadFile(pane.log)
				if err != nil {
					t.Fatal(err)
				}
				live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}}

				if phase == "sync" {
					if _, err := sp.db.Exec(failInvalidateTrigger); err != nil {
						t.Fatal(err)
					}
					pane.onPrompt = func(string) {
						if err := os.Truncate(pane.log, 0); err != nil {
							t.Errorf("truncate during sync: %v", err)
						}
					}
					sp.tick(t.Context())
					// ReadBack must NOT be staged with stale log_ok:true when invalidation write failed.
					if tr.Status != "queued" || tr.Deliveries[w.Name].ReadBack != nil {
						t.Fatalf("sync staged ReadBack despite invalidation failure: status=%s attempt=%+v", tr.Status, tr.Deliveries[w.Name])
					}
					sp.mu.Lock()
					eff := sp.effectiveDeliveryBaselineLocked(w.Name, tr, tr.Deliveries[w.Name])
					sp.mu.Unlock()
					if eff == nil || eff.LogOK {
						t.Fatalf("in-memory baseline did not stay broken after 1811: %+v", eff)
					}
				} else {
					sp.tick(t.Context())
					rb := tr.Deliveries[w.Name].ReadBack
					if tr.Status != "queued" || rb == nil {
						t.Fatalf("setup grace failed: status=%s attempt=%+v", tr.Status, tr.Deliveries[w.Name])
					}
					if phase == "late" {
						sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
						if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
							t.Fatalf("setup late failed: status=%s receipt=%+v", tr.Status, tr.Receipt)
						}
					}
					if _, err := sp.db.Exec(failInvalidateTrigger); err != nil {
						t.Fatal(err)
					}
					if err := os.Truncate(pane.log, 0); err != nil {
						t.Fatal(err)
					}
					if phase == "grace" {
						sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
						sp.mu.Lock()
						eff := sp.effectiveDeliveryBaselineLocked(w.Name, tr, tr.Deliveries[w.Name])
						sp.mu.Unlock()
						if eff == nil || eff.LogOK {
							t.Fatalf("grace did not keep in-memory baseline broken after 1811: %+v", eff)
						}
					} else {
						sp.receiptReconcileAt = time.Time{}
						sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
						sp.mu.Lock()
						broken := sp.isLogBaselineBrokenLocked(tr.ID, tr.Receipt.Baseline)
						sp.mu.Unlock()
						if !broken {
							t.Fatalf("late reconcile did not retain in-memory broken state after 1811")
						}
					}
				}

				// Drop SQLite trigger and restore original bytes + replayed old input on same inode.
				if _, err := sp.db.Exec(`DROP TRIGGER fail_log_invalidation`); err != nil {
					t.Fatal(err)
				}
				wf, err := os.OpenFile(pane.log, os.O_WRONLY|os.O_TRUNC, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := wf.Write(append(append([]byte(nil), origBytes...), origBytes...)); err != nil {
					wf.Close()
					t.Fatal(err)
				}
				wf.Close()

				if mode == "in_process_heal" {
					switch phase {
					case "sync":
						sp.recoverDeliveries(t.Context(), nil, live)
						if tr.Deliveries[w.Name].Baseline == nil || tr.Deliveries[w.Name].Baseline.LogOK {
							t.Fatalf("in-process sync heal did not flush LogOK=false: %+v", tr.Deliveries[w.Name].Baseline)
						}
					case "grace":
						sp.reconcilePendingReceipts(t.Context(), tr.Deliveries[w.Name].ReadBack.Until.Add(-time.Second), live, nil)
						if tr.Deliveries[w.Name].Baseline == nil || tr.Deliveries[w.Name].Baseline.LogOK {
							t.Fatalf("in-process grace heal did not flush LogOK=false: %+v", tr.Deliveries[w.Name].Baseline)
						}
					case "late":
						sp.receiptReconcileAt = time.Time{}
						sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
						if tr.Receipt.Baseline == nil || tr.Receipt.Baseline.LogOK {
							t.Fatalf("in-process late heal did not flush LogOK=false: %+v", tr.Receipt.Baseline)
						}
					}
				}

				reloaded := reopenRouterHub(t, sp)
				cur := reloaded.st.trigger(tr.ID)
				switch phase {
				case "sync":
					if cur.Deliveries[w.Name].ReadBack == nil {
						reloaded.recoverDeliveries(t.Context(), nil, live)
					}
					rb := cur.Deliveries[w.Name].ReadBack
					if cur.Status != "queued" || rb == nil {
						t.Fatalf("reloaded sync recovery did not stage grace: status=%s attempt=%+v", cur.Status, cur.Deliveries[w.Name])
					}
					reloaded.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
					if cur.Status != "queued" {
						t.Fatalf("reloaded sync grace confirmed replayed old input: status=%s receipt=%+v", cur.Status, cur.Receipt)
					}
					reloaded.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
					if cur.Status != "failed" || cur.Receipt.State != "unknown" {
						t.Fatalf("reloaded sync grace did not expire failed/unknown: status=%s receipt=%+v", cur.Status, cur.Receipt)
					}
				case "grace":
					rb := cur.Deliveries[w.Name].ReadBack
					reloaded.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
					if cur.Status != "queued" {
						t.Fatalf("reloaded grace confirmed replayed old input: status=%s receipt=%+v", cur.Status, cur.Receipt)
					}
					reloaded.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
					if cur.Status != "failed" || cur.Receipt.State != "unknown" {
						t.Fatalf("reloaded grace did not expire failed/unknown: status=%s receipt=%+v", cur.Status, cur.Receipt)
					}
				case "late":
					reloaded.receiptReconcileAt = time.Time{}
					reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
					if cur.Status != "failed" || cur.Receipt.State != "unknown" {
						t.Fatalf("reloaded late reconcile confirmed replayed old input: status=%s receipt=%+v", cur.Status, cur.Receipt)
					}
				}
				if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
					t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
				}
			})
		}
	}
}

func TestRejectedRetryRemoteStrictProtocolDowngrade(t *testing.T) {
	f, sp, pane := simAgent(t)
	withLog(t, sp, pane)

	const remotePane = "wA:p1@node"
	oldLog := pane.log + ".old"
	appendReceiptTestLog(t, pane.log, "user", "[collie] 1 new event\n\n#t1 · chat:main · system · 15:00\nold rejected body")
	if err := os.Rename(pane.log, oldLog); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pane.log, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var downgrade atomic.Bool
	sp.s.herdr.attach(&Machine{
		ID:     "node",
		Online: true,
		conn:   &herdrConn{dial: f.dial},
		client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				r.SetPathValue("id", "wA:p1")
				if downgrade.Load() {
					// Simulate an older node that ignores strict/anchor/nonce and runs plain logPromptEvents.
					q := r.URL.Query()
					res := logPromptEvents(pane.log, q["event"], promptEventCursor{Generation: q.Get("generation")})
					writeJSON(w, 200, res)
					return w.Result(), nil
				}
				sp.s.paneLogged(w, r)
				return w.Result(), nil
			}),
		},
	})

	// Capture empty-file baseline from the new node.
	cursor, ok := sp.s.promptEventBaseline(t.Context(), remotePane, "t1")
	if !ok || !strings.HasPrefix(cursor.Generation, "file:") || cursor.Anchor == "" {
		t.Fatalf("new node did not return verifiable empty-file baseline: ok=%v cur=%+v", ok, cursor)
	}
	base := &deliveryBaseline{Log: cursor, LogOK: true, Nonce: retryNonce()}

	// Swap old inode back: new node strict check must report found=false, broken=true.
	if err := os.Rename(oldLog, pane.log); err != nil {
		t.Fatal(err)
	}
	found, _, broken := sp.checkBaselineLog(t.Context(), remotePane, "t1", base, promptEventCursor{})
	if found || !broken {
		t.Fatalf("new node strict check = (found=%v, broken=%v), want (false, true)", found, broken)
	}

	// Downgrade node handler to legacy protocol: Hub must reject unacknowledged Found response.
	downgrade.Store(true)
	found, cur, broken := sp.checkBaselineLog(t.Context(), remotePane, "t1", base, promptEventCursor{})
	if found || broken || cur.Generation != "" {
		t.Fatalf("downgraded node response accepted: found=%v broken=%v cur=%+v", found, broken, cur)
	}
}

func TestRejectedRouterBatchRetryLateLogConfirmsAllEvents(t *testing.T) {
	for _, mode := range []string{"grace", "late_after_reload"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wait := promptConfirmWait
			promptConfirmWait = time.Second
			t.Cleanup(func() { promptConfirmWait = wait })

			paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
			pane := f.panes[paneID]
			pane.sim, pane.status, pane.screen = false, "idle", "❯"
			withLog(t, sp, pane)

			_, tr1, err := sp.sayLocked("first batched event", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			_, tr2, err := sp.sayLocked("second batched event", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			batch := []*Trigger{tr1, tr2}
			if !sp.beginDeliveryLocked(routerName, paneID, batch, false) {
				t.Fatal("journal initial rejected batch")
			}
			sp.deliveryRejectedLocked(routerName, paneID, batch, sendFailure)

			var retryPrompt string
			pane.onPrompt = func(s string) { retryPrompt = s }
			ageRouterTurn(t, sp, true)
			sp.tick(t.Context())
			if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 || f.count("pane.send_keys") != 0 {
				t.Fatalf("unexpected writes: prompt=%d paste=%d keys=%d", f.count("agent.prompt"), f.count("pane.send_text"), f.count("pane.send_keys"))
			}
			base := tr1.Deliveries[routerName].Baseline
			if base == nil || base.Nonce == "" || strings.Count(retryPrompt, retryMarker(base.Nonce)) != 2 {
				t.Fatalf("batch retry did not tag every event header: nonce=%q prompt=%q", base.Nonce, retryPrompt)
			}

			live := map[string]liveAgent{routerName: {Pane: paneID, Kind: "claude", Status: "idle"}}
			rb := tr1.Deliveries[routerName].ReadBack
			if mode == "grace" {
				appendReceiptTestLog(t, pane.log, "user", retryPrompt)
				sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(-time.Second), live, nil)
				for _, tr := range batch {
					if tr.Status != "delivered" || tr.Receipt == nil || tr.Receipt.State != "delivered" {
						t.Fatalf("grace did not confirm %s: status=%s receipt=%+v", tr.ID, tr.Status, tr.Receipt)
					}
				}
				return
			}

			sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
			for _, tr := range batch {
				if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "unknown" {
					t.Fatalf("expired batch trigger %s not failed/unknown: status=%s receipt=%+v", tr.ID, tr.Status, tr.Receipt)
				}
			}
			reloaded := reopenRouterHub(t, sp)
			appendReceiptTestLog(t, pane.log, "user", retryPrompt)
			reloaded.receiptReconcileAt = time.Time{}
			reloaded.reconcileUnknownReceipts(t.Context(), time.Now(), live)
			for _, id := range []string{tr1.ID, tr2.ID} {
				cur := reloaded.st.trigger(id)
				if cur.Status != "delivered" || cur.Receipt == nil || cur.Receipt.State != "delivered" {
					t.Fatalf("late reconcile after reload did not confirm %s: status=%s receipt=%+v", id, cur.Status, cur.Receipt)
				}
			}
		})
	}
}

func TestLateReceiptBrokenLogKeyCleanupOnExplicitConfirmAndLifecycle(t *testing.T) {
	const failInvalidateTrigger = `CREATE TRIGGER fail_late_invalidation BEFORE UPDATE ON triggers
		WHEN OLD.data LIKE '%"state":"unknown"%' AND OLD.data LIKE '%"log_ok":true%'
		AND NEW.data LIKE '%"state":"unknown"%' AND NEW.data NOT LIKE '%"log_ok":true%'
		BEGIN SELECT RAISE(ABORT, 'simulated late invalidation failure'); END`

	setupBrokenLate := func(t *testing.T) (*Super, *fakePane, *Worker, *Trigger, []byte, string, map[string]liveAgent) {
		t.Helper()
		_, sp, pane, w, tr, _ := setupTrackedWorkerRetryWithLog(t, false, false)
		origBytes, err := os.ReadFile(pane.log)
		if err != nil {
			t.Fatal(err)
		}
		var retryPrompt string
		pane.onPrompt = func(s string) { retryPrompt = s }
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
		n := len(sp.brokenLogBaselines)
		sp.mu.Unlock()
		if n != 1 {
			t.Fatalf("expected 1 retained broken baseline key after 1811, got %d", n)
		}
		return sp, pane, w, tr, origBytes, retryPrompt, live
	}

	t.Run("explicit_reference_confirm", func(t *testing.T) {
		sp, pane, w, tr, origBytes, retryPrompt, live := setupBrokenLate(t)
		// Restoring prefix + genuine retry prompt must still be ignored while in-memory invalidation is active.
		if err := os.WriteFile(pane.log, origBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		appendReceiptTestLog(t, pane.log, "user", retryPrompt)
		sp.receiptReconcileAt = time.Time{}
		sp.reconcileUnknownReceipts(t.Context(), time.Now(), live)
		if tr.Status != "failed" || tr.Receipt.State != "unknown" {
			t.Fatalf("in-memory invalidation did not block log confirmation: status=%s receipt=%+v", tr.Status, tr.Receipt)
		}

		sp.mu.Lock()
		sp.confirmReferencedReceiptLocked("#"+tr.ID, w.Name, w.PaneID, time.Now())
		left := len(sp.brokenLogBaselines)
		sp.mu.Unlock()
		if tr.Status != "delivered" || tr.Receipt.State != "in_session" || tr.Receipt.Baseline != nil || left != 0 {
			t.Fatalf("explicit confirm did not settle and release broken key: status=%s receipt=%+v left=%d", tr.Status, tr.Receipt, left)
		}
	})

	t.Run("replaced_and_expired_reclaimed", func(t *testing.T) {
		sp, _, _, tr, _, _, live := setupBrokenLate(t)
		sp.mu.Lock()
		e, _ := sp.entryLocked(tr.Receipt.EntryID)
		err := sp.retryReceiptLocked(e, tr, tr.Receipt)
		left := len(sp.brokenLogBaselines)
		sp.mu.Unlock()
		if err != nil || left != 0 {
			t.Fatalf("replaced receipt leaked broken key: err=%v left=%d", err, left)
		}

		sp2, _, _, tr2, _, _, live2 := setupBrokenLate(t)
		sp2.mu.Lock()
		old := time.Now().Add(-receiptReconcileFor - time.Minute)
		tr2.Receipt.Finished = &old
		sp2.receiptReconcileAt = time.Time{}
		sp2.mu.Unlock()
		sp2.reconcileUnknownReceipts(t.Context(), time.Now(), live2)
		sp2.mu.Lock()
		left2 := len(sp2.brokenLogBaselines)
		sp2.mu.Unlock()
		if left2 != 0 {
			t.Fatalf("expired receipt leaked broken key: left=%d", left2)
		}
		_ = live
	})
}
