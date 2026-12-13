package collie

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWatchBatchQuietSparseMessagesFlushIndividually(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 13, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	for i, arrivedAt := range []int{0, 16, 32, 48} {
		now = base.Add(time.Duration(arrivedAt) * time.Second)
		finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_sparse", i+1, now))
		now = now.Add(3 * time.Second)
		if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
			t.Fatalf("flush after arrival %ds: n=%d err=%v", arrivedAt, n, err)
		}
	}
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 4 {
		t.Fatalf("sparse stream triggers=%d, want 4", len(triggers))
	}
	for i, trig := range triggers {
		wantKey := []string{"oc_sparse:m1", "oc_sparse:m2", "oc_sparse:m3", "oc_sparse:m4"}[i]
		if len(trig.WatchBatchMsgs) != 1 || trig.WatchBatchMsgs[0].MsgKey != wantKey {
			t.Fatalf("sparse batch %d was not a singleton: %+v", i, trig.WatchBatchMsgs)
		}
	}
}

func TestWatchBatchDeadlineBoundaryFlushesOldBatchBeforeAddingMessage(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 13, 10, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_boundary", 1, now))
	now = base.Add(3 * time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_boundary", 2, now))

	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 1 ||
		triggers[0].WatchBatchMsgs[0].MsgKey != "oc_boundary:m1" {
		t.Fatalf("message at the quiet deadline did not close the old batch first: %+v", triggers)
	}
	var active int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_batches WHERE rule_id=? AND status=?`,
		rule.ID, watchBatchStatusCollecting).Scan(&active); err != nil || active != 1 {
		t.Fatalf("new active batch after boundary: count=%d err=%v", active, err)
	}

	now = base.Add(6 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush boundary message as new batch: n=%d err=%v", n, err)
	}
	triggers = watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 2 || len(triggers[1].WatchBatchMsgs) != 1 ||
		triggers[1].WatchBatchMsgs[0].MsgKey != "oc_boundary:m2" {
		t.Fatalf("boundary message did not form a new singleton batch: %+v", triggers)
	}
}

func TestWatchBatchFullCapClosesOnlyWhenNextMessageNeedsRoom(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 13, 20, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	for i := 0; i < watchBatchMaxMessages; i++ {
		finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_cap", i+1, now))
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("reaching exactly the message cap shortened the quiet window: %d triggers", got)
	}

	now = base.Add(time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_cap", watchBatchMaxMessages+1, now))
	triggers := watchRuleTriggers(sp, rule.ID)
	if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != watchBatchMaxMessages {
		t.Fatalf("overflow did not flush the full old batch: triggers=%d items=%d", len(triggers), batchItemCount(triggers))
	}
	var reason string
	if err := sp.db.QueryRow(`SELECT flush_reason FROM ext_watch_batches WHERE trigger_id=?`, triggers[0].ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != watchBatchFlushMessages {
		t.Fatalf("flush reason=%q, want %q", reason, watchBatchFlushMessages)
	}
}

func TestWatchBatchPromptOrdersBySourceEventTime(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 13, 30, 0, 0, time.Local)
	now := base.Add(2 * time.Second)
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

	newer := watchBatchTestEvent("oc_order", 2, base.Add(2*time.Second))
	older := watchBatchTestEvent("oc_order", 1, base)
	finishWatchBatchTestEvent(t, sp, rule.ID, newer)
	finishWatchBatchTestEvent(t, sp, rule.ID, older)
	now = base.Add(5 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]
	if len(trig.WatchBatchMsgs) != 2 ||
		trig.WatchBatchMsgs[0].MsgKey != "oc_order:m1" || trig.WatchBatchMsgs[1].MsgKey != "oc_order:m2" {
		t.Fatalf("source order=%+v, want m1 then m2", trig.WatchBatchMsgs)
	}
	if trig.WatchMsgKey != "oc_order:m2" {
		t.Fatalf("latest source anchor=%q, want m2", trig.WatchMsgKey)
	}
	if strings.Index(trig.Text, "原文 1") > strings.Index(trig.Text, "原文 2") {
		t.Fatal("prompt did not preserve source event order")
	}
}

func TestWatchBatchReplySelectionFromCLIAndAPI(t *testing.T) {
	s, sp, _ := newWatchTestServer(t)
	base := time.Date(2026, 12, 13, 13, 40, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_reply", 1, now))
	now = base.Add(time.Second)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_reply", 2, now))
	now = base.Add(4 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
		t.Fatalf("flush: n=%d err=%v", n, err)
	}
	trig := watchRuleTriggers(sp, rule.ID)[0]
	const inbox = "#/inbox/larkx/oc_reply"

	body, err := parseReply([]string{
		"--re", trig.ID, "--inbox", inbox, "--draft", "只回复第一条",
		"--msg-key", "oc_reply:m1",
	}, strings.NewReader("草稿已准备好，请确认。"), false)
	if err != nil {
		t.Fatalf("parseReply with --msg-key: %v", err)
	}
	if body["watch_msg_key"] != "oc_reply:m1" {
		t.Fatalf("CLI body watch_msg_key=%v", body["watch_msg_key"])
	}

	post := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(raw)))
		return rec
	}
	invalid := maps.Clone(body)
	invalid["watch_msg_key"] = "oc_reply:not-in-batch"
	if rec := post(invalid); rec.Code != http.StatusBadRequest {
		t.Fatalf("out-of-batch msg-key status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	missingRef := maps.Clone(body)
	delete(missingRef, "re")
	if rec := post(missingRef); rec.Code != http.StatusBadRequest {
		t.Fatalf("msg-key without re status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	rec := post(body)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid selected reply status=%d body=%s", rec.Code, rec.Body.String())
	}
	var reply struct {
		Entry string `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Entry == "" {
		t.Fatalf("reply response=%s err=%v", rec.Body.String(), err)
	}
	sp.mu.Lock()
	entry, _ := sp.entryLocked(reply.Entry)
	var reminder inboxReminder
	if entry != nil && entry.InboxReminder != nil {
		reminder = *entry.InboxReminder
	}
	sp.mu.Unlock()
	if reminder.WatchRuleID != rule.ID || reminder.WatchMsgKey != "oc_reply:m1" {
		t.Fatalf("selected approval attribution=%+v, want m1 for rule %s", reminder, rule.ID)
	}
}
