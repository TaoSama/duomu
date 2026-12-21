package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type pendingRequest func(string, string, any) *httptest.ResponseRecorder

func deferRequest(t *testing.T, call pendingRequest, id string, deferred bool, want int) {
	t.Helper()
	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": id, "deferred": deferred})
	if rec.Code != want {
		t.Fatalf("defer %q to %v = %d, want %d: %s", id, deferred, rec.Code, want, rec.Body)
	}
}

func deferSnapshot(t *testing.T, call pendingRequest) superView {
	t.Helper()
	rec := call(http.MethodGet, "/api/super", nil)
	var snap superView
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("snapshot = %d: %s (%v)", rec.Code, rec.Body, err)
	}
	return snap
}

func TestDeferPendingAcrossChatThreads(t *testing.T) {
	for _, thread := range []string{mainThread, "chat:secondary", "session:managed", "external:session"} {
		t.Run(thread, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			for _, check := range []bool{false, true} {
				body := map[string]any{"thread": thread, "text": "Review the draft", "check": check}
				if !check {
					body["options"] = []string{"Proceed", "Pause"}
				}
				rec := call(http.MethodPost, "/api/super/reply", body)
				var out struct{ Entry string }
				if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil || out.Entry == "" {
					t.Fatalf("reply = %d: %s (%v)", rec.Code, rec.Body, err)
				}
				for range 2 {
					deferRequest(t, call, out.Entry, true, http.StatusOK)
				}
				snap := deferSnapshot(t, call)
				if len(snap.Pending)+len(snap.OtherPending) != 0 || len(snap.Pinned) != 1 ||
					!snap.Pinned[0].Deferred || snap.Pinned[0].Check != check || (len(snap.Pinned[0].Options) == 0) != check {
					t.Fatalf("wrong deferred projection: %+v", snap.Pinned)
				}
				if d := decisionOf(t, sp, "id="+out.Entry); d.Status != decisionOpen {
					t.Fatalf("deferred card isn't open: %+v", d)
				}
				deferRequest(t, call, out.Entry, false, http.StatusOK)
				snap = deferSnapshot(t, call)
				pending := append(snap.Pending, snap.OtherPending...)
				if len(snap.Pinned) != 0 || len(pending) != 1 || pending[0].ID != out.Entry {
					t.Fatalf("restore: pins=%+v pending=%+v", snap.Pinned, pending)
				}
				deferRequest(t, call, out.Entry, true, http.StatusOK)
				if code, response := decide(t, sp, map[string]any{"id": out.Entry, "choice": "Proceed"}); code != http.StatusOK {
					t.Fatalf("settle = %d: %+v", code, response)
				}
				if snap = deferSnapshot(t, call); len(snap.Pinned)+len(snap.Pending)+len(snap.OtherPending) != 0 {
					t.Fatalf("settled card still projected: %+v", snap.Pinned)
				}
			}
		})
	}
}

func TestDeferPendingPreservesRegularPin(t *testing.T) {
	for _, action := range []string{"answer", "restore", "dismiss"} {
		t.Run(action, func(t *testing.T) {
			sp, db, call := newPendingTestEnv(t)
			e, _ := sp.Reply(mainThread, "Choose an approach", "", []string{"One", "Two"})
			if err := sp.Pin(e.ID, true); err != nil {
				t.Fatal(err)
			}
			deferRequest(t, call, e.ID, true, http.StatusOK)
			pins := deferSnapshot(t, call).Pinned
			if len(pins) != 1 || !pins[0].Regular || !pins[0].Deferred {
				t.Fatalf("missing independent ownership: %+v", pins)
			}
			switch action {
			case "answer":
				if rec := call(http.MethodPost, "/api/super/say", map[string]any{"re": e.ID, "text": "One", "pick": true}); rec.Code != 200 {
					t.Fatalf("say = %d: %s", rec.Code, rec.Body)
				}
			case "restore":
				deferRequest(t, call, e.ID, false, http.StatusOK)
			case "dismiss":
				if rec := call(http.MethodPost, "/api/super/dismiss", map[string]any{"id": e.ID}); rec.Code != 200 {
					t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body)
				}
			}
			state, err := loadState(db)
			if err != nil || !slices.Equal(state.Pinned, []string{e.ID}) || state.isDeferred(e.ID) {
				t.Fatalf("pin ownership after %s: %v", action, err)
			}
		})
	}
}

func TestDeferPendingRejectsTerminalAndPreservesReminderRetry(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Now()
	pane := "w1:p1"
	w := &Worker{Name: "fixture", PaneID: pane, Status: "blocked"}
	sp.st.Workers[w.Name] = w
	// Include chat-shaped fields so Ask itself is the decisive disqualifier.
	e := &Entry{ID: sp.st.nextID("e"), Role: "collie", At: now.Add(-25 * time.Hour), Thread: mainThread,
		Ref: w.Name, Options: []string{"Continue"}, Ask: &DialogAsk{Pane: pane, Choices: []string{"Continue"}}}
	sp.st.Entries = append(sp.st.Entries, e)
	review := &Trigger{ID: sp.st.nextID("t"), Status: "failed"}
	sp.st.Triggers = append(sp.st.Triggers, review)
	task := &TaskFollowup{Path: "test.md", Decision: e.ID, Waiting: true, NextAt: now, Review: review.ID, ReviewKind: "decision", ReviewAt: now.Add(-taskReviewRetry)}
	sp.st.TaskFollowups[task.Path] = task
	for _, deferred := range []bool{true, false} {
		deferRequest(t, call, e.ID, deferred, http.StatusBadRequest)
		deferRequest(t, call, "pane", deferred, http.StatusBadRequest)
		deferRequest(t, call, "pane:"+pane, deferred, http.StatusBadRequest)
		rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": e.ID, "pane": pane, "deferred": deferred})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("pane payload = %d: %s", rec.Code, rec.Body)
		}
	}
	state, err := loadState(db)
	if err != nil || len(state.Deferred)+len(state.Pinned)+len(state.MutedAsks)+len(state.Dismissed) != 0 ||
		len(sp.st.Deferred)+len(sp.st.Pinned)+len(sp.st.MutedAsks)+len(sp.st.Dismissed) != 0 {
		t.Fatalf("terminal state changed: %v", err)
	}
	old, _ := sp.reminderItemsLocked(now)
	if len(old) != 1 || old[0].ID != e.ID || !sp.decisionOpenLocked(e.ID) {
		t.Fatalf("terminal reminder changed: %+v", old)
	}
	if reason := sp.taskReviewReasonLocked(task, now, nil, true); reason != "decision" || !task.ReviewRetried {
		t.Fatalf("terminal retry changed: %q, retried=%v", reason, task.ReviewRetried)
	}
}

func TestDeferPendingSilencesNotificationsAndAutoPick(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	hook, received := webhookSink(t)
	sp.st.Settings.NotifyWebhook = hook
	now := time.Now()
	digestAt := dailyReminderTime(now).Add(30 * time.Minute)
	card := createTestAutoPick(t, sp, "Muted draft")
	card.At = digestAt.Add(-26 * time.Hour)
	other := sp.addEntryReplyLocked("collie", mainThread, "Keep this reminder", "", "", nil, nil, true)
	other.At = digestAt.Add(-25 * time.Hour)
	task := &TaskFollowup{Path: "test.md", Decision: card.ID, Waiting: true, NextAt: digestAt, Review: "t900", ReviewKind: "decision"}
	sp.st.TaskFollowups[task.Path] = task

	worker := &Worker{Name: "terminal-fixture", PaneID: "w2:p1", Status: "blocked"}
	sp.st.Workers[worker.Name] = worker
	dialog := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: digestAt.Add(-25 * time.Hour),
		Ref: worker.Name, Tone: "blocked", Ask: &DialogAsk{Pane: worker.PaneID, Choices: []string{"Continue"}}}
	sp.appendEntryLocked(dialog)
	sp.st.TaskFollowups["terminal.md"] = &TaskFollowup{Path: "terminal.md", Waiting: true, Decision: dialog.ID, NextAt: digestAt}

	sp.remindPendingLocked(digestAt)
	if got := sp.buildAPNSLiveState(digestAt); got.Decisions != 3 {
		t.Fatalf("live activity before transfer: %+v", got)
	}
	deferRequest(t, call, card.ID, true, http.StatusOK)
	// Already-queued terminal reminders keep their original delivery semantics.
	dialog.Ask.Done = &Answer{By: byYou, At: digestAt}
	assertStoredAutoPickCancelled(t, db, card.ID)
	if got := sp.buildAPNSLiveState(digestAt); got.Decisions != 1 || got.DecisionID != other.ID {
		t.Fatalf("live activity after transfer: %+v", got)
	}
	if view := sp.taskViewLocked(task, digestAt); view.Decision != card.ID || !view.NextAt.IsZero() {
		t.Fatalf("deferred task still has a countdown or lost its card: %+v", view)
	}
	if got := sp.taskReviewReasonLocked(task, digestAt, nil, false); got != "" ||
		!sp.taskTriggerDeferredLocked(&Trigger{ID: task.Review, Ref: task.Path, Source: taskFollowupSource}) {
		t.Fatalf("deferred review may wake Router: %q", got)
	}
	if old, _ := sp.reminderItemsLocked(digestAt); len(old) != 1 || old[0].ID != other.ID {
		t.Fatalf("daily reminders after transfer: %+v", old)
	}
	sp.sendNotificationsNow()
	sp.notifications.wg.Wait()
	sent := strings.Join(received(), "\n")
	if strings.Contains(sent, card.Text) || !strings.Contains(sent, other.Text) || !strings.Contains(sent, worker.Name+" 等你确认") || !strings.Contains(sent, "有 2 件事") {
		t.Fatalf("queued reminders and notices = %s", sent)
	}
}

func TestDeferPendingCapacityAndWriteRollback(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	card := createTestAutoPick(t, sp, "Review before applying")
	for i := range maxPinned {
		sp.st.Pinned = append(sp.st.Pinned, fmt.Sprintf("e%d", i+1000))
	}
	deferRequest(t, call, card.ID, true, http.StatusUnprocessableEntity)
	if len(sp.st.Pinned) != maxPinned || sp.st.isDeferred(card.ID) || !sp.autoPickTimerLocked(card.AutoPick.TimerID).Enabled {
		t.Fatal("full capacity changed state")
	}
	// A card already pinned occupies one slot. A storage failure still rolls back every change.
	sp.st.Pinned[0] = card.ID
	if err := saveState(db, sp.st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_defer BEFORE UPDATE ON kv WHEN NEW.k = 'deferred_pending'
		BEGIN SELECT RAISE(ABORT, 'forced defer failure'); END`); err != nil {
		t.Fatal(err)
	}
	rec := call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": card.ID, "deferred": true})
	if rec.Code < 500 {
		t.Fatalf("storage failure = %d: %s", rec.Code, rec.Body)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	persisted, _ := reloaded.entryByIDForTest(card.ID)
	if reloaded.isDeferred(card.ID) || !slices.Equal(sp.st.Pinned, reloaded.Pinned) || sp.st.isDeferred(card.ID) ||
		persisted.AutoPick.State != autoPickScheduled || card.AutoPick.State != autoPickScheduled ||
		!sp.autoPickTimerLocked(card.AutoPick.TimerID).Enabled {
		t.Fatal("failed transfer partially committed")
	}
}

func TestDeferPendingRetainsHistoryAndTopic(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	topic := "Release notes"
	card, _, err := sp.reply(mainThread, "Draft decision", "", []string{"Use it", "Revise"}, false, nil, nil, "", "", topic)
	if err != nil {
		t.Fatal(err)
	}
	external, _ := sp.Reply("chat:secondary", "Old secondary draft", "", []string{"Continue", "Pause"})
	deferRequest(t, call, card.ID, true, http.StatusOK)
	deferRequest(t, call, external.ID, true, http.StatusOK)
	for range keepEntries + 1 {
		sp.addEntryLocked("event", mainThread, "Later event", "", "")
	}
	sp.flush()
	now = now.Add(pendingMaxAge + time.Hour)
	state, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.st = state
	if sp.memEntryLocked(card.ID) != nil || sp.memEntryLocked(external.ID) != nil || !sp.st.isDeferred(card.ID) {
		t.Fatal("fixture did not move the cards across the window")
	}
	rec := call(http.MethodGet, "/api/super/earlier?around="+external.ID, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), external.Text) {
		t.Fatalf("history jump = %d: %s", rec.Code, rec.Body)
	}
	if d := decisionOf(t, sp, "id="+card.ID); d.Status != decisionOpen {
		t.Fatalf("expired or trimmed deferred card: %+v", d)
	}
	regular, _, err := sp.reply(mainThread, "Other decision", "", []string{"Yes", "No"}, false, nil, nil, "", "", topic)
	if err != nil {
		t.Fatal(err)
	}
	regular.At = now
	if code, d := decide(t, sp, map[string]any{"id": regular.ID, "choice": "Yes"}); code != 200 {
		t.Fatalf("settle sibling: %d %+v", code, d)
	}
	findTopic := func() topicView {
		t.Helper()
		for _, view := range deferSnapshot(t, call).Topics {
			if view.Name == topic {
				return view
			}
		}
		t.Fatal("topic missing from snapshot")
		return topicView{}
	}
	if view := findTopic(); view.State == topicDone || len(view.PendingIDs) != 0 || !sp.topicDoneAt[topic].IsZero() {
		t.Fatalf("premature completion or reminder: %+v", view)
	}
	sibling, _, err := sp.reply(mainThread, "Review the summary", "", nil, true, nil, nil, "", "", topic)
	if err != nil {
		t.Fatal(err)
	}
	sibling.At = now
	if rec := call(http.MethodPost, "/api/super/clear-pending", map[string]any{"pending_ids": []string{sibling.ID}}); rec.Code != http.StatusOK {
		t.Fatalf("clear sibling: %d %s", rec.Code, rec.Body)
	}
	if view := findTopic(); view.State == topicDone || len(view.PendingIDs) != 0 || !sp.topicDoneAt[topic].IsZero() {
		t.Fatalf("bulk clear finished a topic with a parked card: %+v", view)
	}
	if code, d := decide(t, sp, map[string]any{"id": card.ID, "choice": "Use it"}); code != 200 {
		t.Fatalf("settle deferred: %d %+v", code, d)
	}
	if view := findTopic(); view.State != topicDone || view.DoneAt.IsZero() || sp.st.isDeferred(card.ID) {
		t.Fatalf("topic did not close: %+v", view)
	}
	deferRequest(t, call, external.ID, false, http.StatusOK)
	if d := decisionOf(t, sp, "id="+external.ID); d.Status != decisionOpen {
		t.Fatalf("restoring an expired card did not renew the review: %+v", d)
	}
}

func TestDeferPendingRacesCountdown(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	card := createTestAutoPick(t, sp, "Choose when ready")
	var wg sync.WaitGroup
	var transfer int
	gate := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-gate
		transfer = call(http.MethodPost, "/api/super/defer-pending", map[string]any{"id": card.ID, "deferred": true}).Code
	}()
	go func() {
		defer wg.Done()
		<-gate
		err := fireTestAutoPick(t, sp, card)
		if err != nil && !strings.Contains(err.Error(), "is not scheduled") {
			t.Errorf("unexpected timer failure: %v", err)
		}
	}()
	close(gate)
	wg.Wait()
	state, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := state.entryByIDForTest(card.ID)
	switch transfer {
	case http.StatusOK:
		if !state.isDeferred(card.ID) || stored.AutoPick.State != autoPickCancelled {
			t.Fatal("deferred card was auto-picked")
		}
	case http.StatusConflict:
		if state.isDeferred(card.ID) || stored.AutoPick.State != autoPickFired {
			t.Fatal("auto-picked card was deferred")
		}
	default:
		t.Fatalf("transfer = %d", transfer)
	}
}
