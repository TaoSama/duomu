package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRejectedRouterCanReceiveWorkAgain(t *testing.T) {
	isolateHistory(t)
	for _, mode := range []string{"manual retry", "switch agent", "legacy turn after restart"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("old", routerLabel, routerName, "agy", sp.routerDir())
			f.panes[pane].sim = true
			f.onCreate = func(p *fakePane) { p.sim = true }
			entry, event, err := sp.sayLocked("original work", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			list := []*Trigger{event}
			reason := "Send Message Error: Failed to start a conversation"
			if mode == "switch agent" {
				reason += ": unauthorized"
			}
			for attempt := 0; attempt <= len(routerRetryWait); attempt++ {
				if !sp.beginDeliveryLocked(routerName, pane, list, false) {
					t.Fatal("journal rejected delivery")
				}
				sp.deliveryRejectedLocked(routerName, pane, list, reason)
				if event.Status == "failed" {
					break
				}
				ageRouterTurn(t, sp, true)
			}
			if event.Status != "failed" || event.Receipt.State != "failed" || sp.routerTurn != nil || sp.routerProblem != "" {
				t.Errorf("failure left the Router blocked: receipt=%+v turn=%+v problem=%q", event.Receipt, sp.routerTurn, sp.routerProblem)
			}
			if mode == "legacy turn after restart" {
				if !sp.saveRouterProgressLocked(&routerTurn{Pane: pane, Failed: true, Alerted: true}, false) {
					t.Fatal("save legacy Router turn")
				}
				sp = reopenRouterHub(t, sp)
				if sp.routerTurn != nil || sp.routerProblem != "" {
					t.Fatal("restored an empty failed turn")
				}
			}
			if mode == "switch agent" {
				sp.st.Settings.DreamAt = "off" // The switch tick runs before the retry is queued.
				rec := httptest.NewRecorder()
				sp.s.superSwitchAgent(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
					`{"kind":"claude","model":"replacement-model","machine":"","confirm":true}`)))
				if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"handover":false`) {
					t.Fatalf("switch blocked: %d %s", rec.Code, rec.Body)
				}
				sp.tick(t.Context())
				launchRouter(t, sp)
			}
			if err := sp.retryReceiptLocked(entry, event, event.Receipt); err != nil {
				t.Fatal(err)
			}
			retryEntry, _ := sp.entryLocked(entry.ID)
			retry := sp.st.trigger(retryEntry.TriggerID)
			sp.tick(t.Context())
			if retry.Status != "delivered" || sp.routerTurn == nil || (mode == "switch agent" && sp.routerTurn.Pane == pane) {
				t.Fatalf("receipt retry did not reach the Router: status=%s turn=%+v", retry.Status, sp.routerTurn)
			}
		})
	}
}

func TestCanceledRejectedDeliveryUnblocksTarget(t *testing.T) {
	for _, target := range []string{routerName, "worker-1"} {
		t.Run(target, func(t *testing.T) {
			f, sp, workerPane := simAgent(t)
			sp.st.Settings.Paused = false
			pane := "wA:p1"
			routerPane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
			f.panes[routerPane].sim = true
			var original *Trigger
			var worker *Worker
			if target == routerName {
				pane = routerPane
				original = sp.Ingest("timer", mainThread, "timer", "old request", "", target, "")
			} else {
				worker = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane, Task: "old brief"}
				sp.st.Workers[target] = worker
				original = sp.Ingest("system", mainThread, routerName, workerBrief("collie", worker), "", target, target)
			}
			list := []*Trigger{original}
			if !sp.beginDeliveryLocked(target, pane, list, false) {
				t.Fatal("journal rejected delivery")
			}
			sp.deliveryRejectedLocked(target, pane, list, "Send Message Error")
			if !sp.updateDeliveryLocked(list, nil, func(tr *Trigger) {
				if target == routerName {
					tr.Status = "ignored"
				} else {
					tr.Targets = []string{routerName}
				}
			}) {
				t.Fatal("cancel or retarget the queued retry")
			}
			followup := sp.Ingest("timer", mainThread, "timer", "new request", "", target, "")
			sp.tick(t.Context())
			if followup.Status != "delivered" {
				t.Fatalf("new request is stuck: %s", followup.Status)
			}
			if worker != nil {
				saved, err := loadState(sp.db)
				if err != nil || worker.RetryBrief != "" || saved.Workers[target].RetryBrief != "" ||
					len(workerPane.said) != 1 || strings.Contains(workerPane.said[0], "old brief") {
					t.Fatalf("obsolete worker retry survived: worker=%+v err=%v", worker, err)
				}
			} else if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 0 {
				t.Fatalf("obsolete Router retry survived: %+v", sp.routerTurn)
			}
		})
	}
}

func TestUntrackedRejectedRetryStrictReadBack(t *testing.T) {
	for _, mode := range []string{
		"stuck_in_box_with_seq_change",
		"seq_change_without_evidence",
		"confirmed_by_log_during_grace",
		"confirmed_by_screen_echo",
		"unconfirmed_idle_expires",
	} {
		t.Run(mode, func(t *testing.T) {
			f, sp, pane := simAgent(t)
			kind := "agy"
			if mode == "confirmed_by_log_during_grace" {
				kind = "claude"
				withLog(t, sp, pane)
			}
			worker := &Worker{Name: "worker-1", Kind: kind, Thread: "chat:other", Status: "idle", PaneID: "wA:p1", Task: "original brief"}
			sp.st.Workers[worker.Name] = worker
			sp.st.Settings.Paused = false
			pane.kind, pane.sim, pane.screen = kind, false, "❯"
			original := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)
			sends := 0
			var sentText string
			pane.onPrompt = func(s string) {
				sends++
				sentText = s
				if sends == 1 {
					pane.screen = sendFailure + "\n❯"
					return
				}
				switch mode {
				case "stuck_in_box_with_seq_change":
					pane.status, pane.seq = "working", pane.seq+1
					pane.screen = "╭────╮\n│ > [collie] 1 new event\n  #" + original.ID + " · chat:other\n╰────╯"
				case "seq_change_without_evidence", "confirmed_by_log_during_grace":
					pane.status, pane.seq = "working", pane.seq+1
					pane.screen = "❯"
				case "confirmed_by_screen_echo":
					pane.status, pane.seq = "working", pane.seq+1
					pane.screen = "❯ " + s + "\n❯"
				}
			}
			if kind == "claude" {
				// First attempt uses deliveryRejectedLocked directly to simulate prior CLI refusal on a logged pane.
				if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, []*Trigger{original}, false) {
					t.Fatal("journal rejected initial delivery")
				}
				sp.deliveryRejectedLocked(worker.Name, worker.PaneID, []*Trigger{original}, sendFailure)
				sends = 1
			} else {
				sp.tick(t.Context())
			}
			if original.Status != "queued" || worker.RetryBrief != original.ID {
				t.Fatalf("first rejection did not schedule retry: status=%s retry=%q", original.Status, worker.RetryBrief)
			}

			worker.ResumeAt = time.Now().Add(-time.Second)
			sp.tick(t.Context())
			if sends != 2 || f.count("pane.send_text") != 0 {
				t.Fatalf("retry send count=%d pastes=%d, want 2/0", sends, f.count("pane.send_text"))
			}

			if mode == "confirmed_by_screen_echo" {
				if original.Status != "delivered" || worker.RetryBrief != "" {
					t.Fatalf("screen echo did not confirm retry: status=%s retry=%q", original.Status, worker.RetryBrief)
				}
				return
			}

			rb := original.Deliveries[worker.Name].ReadBack
			if original.Status != "queued" || rb == nil || rb.Submitted == nil || worker.RetryBrief != original.ID {
				t.Fatalf("%s: expected deferred read-back without premature settlement: status=%s rb=%+v retry=%q",
					mode, original.Status, rb, worker.RetryBrief)
			}

			live := map[string]liveAgent{worker.Name: {Pane: worker.PaneID, Kind: kind, Status: pane.status}}
			switch mode {
			case "stuck_in_box_with_seq_change":
				// Even while working, a visible unsent draft in the box must NOT pause the deadline.
				sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
				if original.Status != "failed" || worker.RetryBrief != "" || !strings.Contains(chatEvents(sp), promptTyped.why()) {
					t.Fatalf("stuck retry settled wrongly: status=%s retry=%q events=%q", original.Status, worker.RetryBrief, chatEvents(sp))
				}
			case "seq_change_without_evidence":
				// Working without draft pauses grace; once idle without evidence it expires failed.
				sp.reconcilePendingReceipts(t.Context(), rb.Until.Add(time.Second), live, nil)
				if original.Status != "queued" || original.Deliveries[worker.Name].ReadBack == nil {
					t.Fatalf("working without draft settled before idle: status=%s", original.Status)
				}
				pane.status = "idle"
				live[worker.Name] = liveAgent{Pane: worker.PaneID, Kind: kind, Status: "idle"}
				idleAt := rb.Until.Add(2 * time.Second)
				sp.reconcilePendingReceipts(t.Context(), idleAt, live, nil)
				sp.reconcilePendingReceipts(t.Context(), idleAt.Add(receiptReadBackWait), live, nil)
				if original.Status != "failed" || worker.RetryBrief != "" {
					t.Fatalf("unconfirmed working->idle retry settled wrongly: status=%s retry=%q", original.Status, worker.RetryBrief)
				}
			case "confirmed_by_log_during_grace":
				appendReceiptTestLog(t, pane.log, "user", sentText)
				sp.reconcilePendingReceipts(t.Context(), rb.Submitted.Add(time.Second), live, nil)
				if original.Status != "delivered" || worker.RetryBrief != "" {
					t.Fatalf("log evidence did not confirm retry: status=%s retry=%q", original.Status, worker.RetryBrief)
				}
			case "unconfirmed_idle_expires":
				sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
				if original.Status != "failed" || worker.RetryBrief != "" {
					t.Fatalf("unconfirmed idle retry settled wrongly: status=%s retry=%q", original.Status, worker.RetryBrief)
				}
			}
			if f.count("pane.send_text") != 0 {
				t.Fatalf("%s: retry pasted duplicate text (%d)", mode, f.count("pane.send_text"))
			}
		})
	}
}

func TestUntrackedRouterRejectedRetryStrictReadBack(t *testing.T) {
	for _, mode := range []string{
		"stuck_in_box_with_seq_change",
		"stuck_in_box_recovers_on_enter",
		"confirmed_by_event_log",
		"re_rejected_advances_backoff",
	} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wait := promptConfirmWait
			promptConfirmWait = time.Second
			t.Cleanup(func() { promptConfirmWait = wait })

			kind := "agy"
			if mode == "confirmed_by_event_log" {
				kind = "claude"
			}
			paneID := f.add("router", routerLabel, routerName, kind, sp.routerDir())
			pane := f.panes[paneID]
			pane.sim, pane.status, pane.screen = false, "idle", "❯"
			if mode == "confirmed_by_event_log" {
				withLog(t, sp, pane)
			}

			tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
			if tr.Receipt != nil {
				t.Fatalf("expected untracked timer trigger, got receipt=%+v", tr.Receipt)
			}
			if !sp.beginDeliveryLocked(routerName, paneID, []*Trigger{tr}, false) {
				t.Fatal("journal initial delivery")
			}
			sp.deliveryRejectedLocked(routerName, paneID, []*Trigger{tr}, sendFailure)
			if sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 || sp.routerTurn.Retries != 1 {
				t.Fatalf("setup rejected router turn failed: %+v", sp.routerTurn)
			}

			pane.onPrompt = func(s string) {
				switch mode {
				case "stuck_in_box_with_seq_change":
					pane.status, pane.seq = "working", pane.seq+1
					pane.screen = "╭────╮\n│ > [collie] 1 new event\n  #" + tr.ID + " · chat:main\n╰────╯"
				case "stuck_in_box_recovers_on_enter":
					pane.seq++
					pane.screen = "╭────╮\n│ > [collie] 1 new event\n  #" + tr.ID + " · chat:main\n╰────╯"
					pane.onKeys = func([]string) {
						pane.status, pane.seq = "working", pane.seq+1
						pane.screen = "❯ " + s + "\n╭────╮\n│ > \n╰────╯"
					}
				case "confirmed_by_event_log":
					appendReceiptTestLog(t, pane.log, "user", s)
				case "re_rejected_advances_backoff":
					pane.seq++
					pane.screen = sendFailure + "\n❯"
				}
			}

			ageRouterTurn(t, sp, true)
			sp.tick(t.Context())
			if f.count("agent.prompt") != 1 || f.count("pane.send_text") != 0 {
				t.Fatalf("%s: prompts=%d pastes=%d, want 1/0", mode, f.count("agent.prompt"), f.count("pane.send_text"))
			}

			switch mode {
			case "stuck_in_box_with_seq_change":
				rb := tr.Deliveries[routerName].ReadBack
				if tr.Status != "queued" || rb == nil || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 {
					t.Fatalf("stuck router retry settled prematurely: status=%s rb=%+v turn=%+v", tr.Status, rb, sp.routerTurn)
				}
				live := map[string]liveAgent{routerName: {Pane: paneID, Kind: kind, Status: pane.status}}
				sp.reconcilePendingReceipts(t.Context(), rb.Until, live, nil)
				if tr.Status != "failed" || (sp.routerTurn != nil && len(sp.routerTurn.Rejected) != 0) ||
					!strings.Contains(chatEvents(sp), promptTyped.why()) {
					t.Fatalf("expired stuck router retry: status=%s turn=%+v events=%q", tr.Status, sp.routerTurn, chatEvents(sp))
				}
			case "stuck_in_box_recovers_on_enter":
				if tr.Status != "delivered" || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 0 || f.count("pane.send_keys") == 0 {
					t.Fatalf("enter recovery failed: status=%s turn=%+v keys=%d", tr.Status, sp.routerTurn, f.count("pane.send_keys"))
				}
			case "confirmed_by_event_log":
				if tr.Status != "delivered" || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 0 {
					t.Fatalf("log confirmation failed: status=%s turn=%+v", tr.Status, sp.routerTurn)
				}
			case "re_rejected_advances_backoff":
				if tr.Status != "queued" || sp.routerTurn == nil || sp.routerTurn.Retries != 2 || len(sp.routerTurn.Rejected) != 1 {
					t.Fatalf("re-rejection did not advance backoff: status=%s turn=%+v", tr.Status, sp.routerTurn)
				}
			}
			if f.count("pane.send_text") != 0 {
				t.Fatalf("%s: duplicate paste detected (%d)", mode, f.count("pane.send_text"))
			}
		})
	}
}

func TestJudgePromptPrioritizesTypedBoxOverStateChange(t *testing.T) {
	before := promptLook{kind: "claude", status: "idle", seq: 3}
	for _, tc := range []struct {
		name string
		now  promptLook
	}{
		{"probe in box with seq bump", promptLook{kind: "claude", status: "idle", seq: 4, typed: 1, probeTyped: true}},
		{"probe in box with status change", promptLook{kind: "claude", status: "working", seq: 4, typed: 1, probeTyped: true}},
		{"collapsed paste in box with seq bump", promptLook{kind: "claude", status: "working", seq: 4, typed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := judgePrompt(before, tc.now); got != promptTyped {
				t.Fatalf("judgePrompt = %v, want promptTyped", got)
			}
		})
	}
}

func TestRejectedWorkerDoesNotPublishFailedTransaction(t *testing.T) {
	_, sp, _ := simAgent(t)
	worker := &Worker{Name: "worker-1", Thread: mainThread, Status: "idle", PaneID: "wA:p1", Task: "original brief", Resumed: len(routerRetryWait)}
	sp.st.Workers[worker.Name] = worker
	original := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", worker.Name, worker.Name)
	list := []*Trigger{original}
	if !sp.beginDeliveryLocked(worker.Name, worker.PaneID, list, false) {
		t.Fatal("journal rejected delivery")
	}
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_failure BEFORE UPDATE ON triggers
		WHEN NEW.status = 'failed' BEGIN SELECT RAISE(ABORT, 'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	sp.deliveryRejectedLocked(worker.Name, worker.PaneID, list, "Send Message Error")
	if worker.RuntimeError || worker.Resumed != len(routerRetryWait) || routerHasWorkerError(sp, worker.Name) ||
		original.Status != "queued" || len(original.Deliveries) != 1 {
		t.Fatalf("failed transaction leaked into memory: worker=%+v trigger=%+v", worker, original)
	}
}

func TestRejectedDeliveryPayloadStop(t *testing.T) {
	for _, target := range []string{routerName, "worker-1"} {
		t.Run(target, func(t *testing.T) {
			_, sp, _ := simAgent(t)
			pane := "wA:p1"
			text := "original request"
			var worker *Worker
			if target != routerName {
				worker = &Worker{Name: target, Thread: mainThread, Status: "idle", PaneID: pane}
				sp.st.Workers[target] = worker
				text = workerBrief("collie", worker)
			}
			tr := sp.Ingest("system", mainThread, routerName, text, "", target, target)
			batch := []*Trigger{tr}
			if !sp.beginDeliveryLocked(target, pane, batch, false) {
				t.Fatal("journal rejected delivery")
			}
			sp.deliveryRejectedLocked(target, pane, batch, "Send Message Error: Failed to start a conversation: HTTP 413 Payload Too Large")
			if tr.Status != "failed" || sp.routerTurn != nil || !strings.Contains(chatEvents(sp), payloadStopNotice) {
				t.Fatalf("oversized request: trigger=%s turn=%+v events=%s", tr.Status, sp.routerTurn, chatEvents(sp))
			}
			if worker != nil && (worker.recovery() != "error" || !worker.ResumeAt.IsZero() || !routerHasWorkerError(sp, worker.Name)) {
				t.Fatalf("oversized worker request: %+v", worker)
			}
		})
	}
}
