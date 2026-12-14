package collie

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestWatchBatchFormerCapacityGuardsDoNotShortenBDeadline(t *testing.T) {
	for _, tc := range []struct {
		name         string
		messageCount int
		largeBody    bool
	}{
		{name: "message count", messageCount: 11},
		{name: "payload chars", messageCount: 2, largeBody: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := newExtTestHub(t)
			base := time.Date(2026, 12, 13, 13, 20, 0, 0, time.Local)
			now := base
			sp.nowFn = func() time.Time { return now }
			rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)

			for i := 0; i < tc.messageCount; i++ {
				now = base
				if i == tc.messageCount-1 {
					now = base.Add(time.Second)
				}
				ev := watchBatchTestEvent("oc_cap", i+1, now)
				if tc.largeBody && i == 0 {
					ev.Text = strings.Repeat("长", 8001)
				}
				finishWatchBatchTestEvent(t, sp, rule.ID, ev)
			}
			if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
				t.Fatalf("overflow woke the model before B's deadline: %d triggers", got)
			}

			now = base.Add(3 * time.Second)
			if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
				t.Fatalf("batch closed at the old quiet deadline: n=%d err=%v", n, err)
			}
			now = base.Add(4 * time.Second)
			if n, err := sp.flushDueWatchBatches(now); err != nil || n != 1 {
				t.Fatalf("flush all overflow messages at min(last+3s, first+10s): n=%d err=%v", n, err)
			}
			triggers := watchRuleTriggers(sp, rule.ID)
			if len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != tc.messageCount {
				t.Fatalf("overflow was split or dropped: triggers=%d want items=%d", len(triggers), tc.messageCount)
			}
			if got := triggers[0].WatchBatchMsgs[tc.messageCount-1].MsgKey; got != "oc_cap:m"+strconv.Itoa(tc.messageCount) {
				t.Fatalf("last member=%q", got)
			}
		})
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
	// The fake channel does not produce a routable larkx inbox link; use the
	// real link shape for the API attribution assertion.
	sp.mu.Lock()
	for i := range trig.WatchBatchMsgs {
		trig.WatchBatchMsgs[i].InboxHref = inbox
	}
	sp.mu.Unlock()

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
	wrongInbox := maps.Clone(body)
	wrongInbox["inbox"] = "#/inbox/larkx/other_conversation"
	if rec := post(wrongInbox); rec.Code != http.StatusBadRequest {
		t.Fatalf("msg-key from A with B inbox status=%d body=%s, want 400", rec.Code, rec.Body.String())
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
	second := maps.Clone(body)
	delete(second, "watch_msg_key")
	if rec := post(second); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "一批只回复一条") {
		t.Fatalf("second draft for one batch status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
}

func TestWatchBatchOnceConsumptionAllowsAcceptedBatchButExplicitDisableCancels(t *testing.T) {
	for _, explicitDisable := range []bool{false, true} {
		name := "once consumed"
		if explicitDisable {
			name = "explicitly disabled"
		}
		t.Run(name, func(t *testing.T) {
			sp, _, _ := newExtTestHub(t)
			base := time.Date(2026, 12, 13, 13, 55, 0, 0, time.Local)
			now := base
			sp.nowFn = func() time.Time { return now }
			rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
			once := true
			if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Once: &once}); err != nil {
				t.Fatal(err)
			}
			finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_once", 1, now))

			sp.mu.Lock()
			_, current := sp.watchByIDLocked(rule.ID)
			sp.mu.Unlock()
			if current.Enabled {
				t.Fatal("once rule did not disable itself after its first hit")
			}
			if explicitDisable {
				enabled := false
				if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Enabled: &enabled}); err != nil {
					t.Fatal(err)
				}
			}

			now = base.Add(3 * time.Second)
			n, err := sp.flushDueWatchBatches(now)
			if err != nil {
				t.Fatal(err)
			}
			triggers := watchRuleTriggers(sp, rule.ID)
			if explicitDisable {
				if n != 0 || len(triggers) != 0 {
					t.Fatalf("explicitly disabled once rule flushed n=%d triggers=%d", n, len(triggers))
				}
				hits, err := sp.listWatchHits(rule.ID, watchVerdictHit, "all", 10)
				if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyCancelledDisabled {
					t.Fatalf("explicit disable hit ledger=%+v err=%v", hits, err)
				}
				return
			}
			if n != 1 || len(triggers) != 1 || len(triggers[0].WatchBatchMsgs) != 1 {
				t.Fatalf("consumed once rule lost its accepted batch: n=%d triggers=%+v", n, triggers)
			}
		})
	}
}

func TestWatchBatchExpiredRuleDoesNotFlushStalePrompt(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 14, 0, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_expired", 1, now))

	sp.mu.Lock()
	idx, current := sp.watchByIDLocked(rule.ID)
	current = current.clone()
	current.ExpiresAt = base.Add(2 * time.Second)
	sp.watches[idx] = current
	sp.mu.Unlock()

	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("expired rule flushed a batch: n=%d err=%v", n, err)
	}
	hits, err := sp.listWatchHits(rule.ID, watchVerdictHit, "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyCancelledExpired {
		t.Fatalf("expired hit ledger=%+v err=%v", hits, err)
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("expired rule created %d triggers", got)
	}
}

func TestWatchBatchExecutionPolicyUpdateCancelsStalePendingPrompt(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Date(2026, 12, 13, 13, 50, 0, 0, time.Local)
	now := base
	sp.nowFn = func() time.Time { return now }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_policy", 1, now))

	if wait, ok := sp.nextWatchBatchWait(); !ok || wait != 3*time.Second {
		t.Fatalf("scheduler next wait=%s ok=%v, want 3s/true", wait, ok)
	}
	name := "renamed without execution change"
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Name: &name}); err != nil {
		t.Fatalf("name-only update: %v", err)
	}
	var status string
	if err := sp.db.QueryRow(`SELECT status FROM ext_watch_batches WHERE rule_id=?`, rule.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != watchBatchStatusCollecting {
		t.Fatalf("name-only update changed pending batch status to %q", status)
	}

	semantic := maps.Clone(rule.Semantic)
	semantic["reply_mode"] = watchReplyModeAuto
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_batch_cancel
		BEFORE UPDATE OF status ON ext_watch_batches
		WHEN NEW.status='cancelled_disabled'
		BEGIN SELECT RAISE(ABORT, 'injected cancellation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: semantic}); err == nil {
		t.Fatal("rule update succeeded when batch cancellation failed")
	}
	var ruleJSON string
	if err := sp.db.QueryRow(`SELECT data FROM ext_watch_rules WHERE id=?`, rule.ID).Scan(&ruleJSON); err != nil {
		t.Fatal(err)
	}
	var persisted ExtWatchRule
	if err := json.Unmarshal([]byte(ruleJSON), &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Semantic["reply_mode"] != watchReplyModeApproval {
		t.Fatalf("failed cancellation did not roll back rule update: %+v", persisted.Semantic)
	}
	if err := sp.db.QueryRow(`SELECT status FROM ext_watch_batches WHERE rule_id=?`, rule.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != watchBatchStatusCollecting {
		t.Fatalf("failed cancellation changed batch status to %q", status)
	}
	if _, err := sp.db.Exec(`DROP TRIGGER reject_batch_cancel`); err != nil {
		t.Fatal(err)
	}

	semantic = maps.Clone(rule.Semantic)
	semantic["reply_mode"] = watchReplyModeAuto
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: semantic}); err != nil {
		t.Fatalf("switch to auto reply: %v", err)
	}
	var reason string
	if err := sp.db.QueryRow(`SELECT status,flush_reason FROM ext_watch_batches WHERE rule_id=?`, rule.ID).
		Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != watchBatchStatusCancelled || reason != watchBatchCancelExecutionChanged {
		t.Fatalf("execution update left batch status=%q reason=%q", status, reason)
	}
	var retained int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_batch_items
		WHERE rule_id=? AND event_json<>''`, rule.ID).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("cancelled batch retained payloads=%d err=%v, want 1", retained, err)
	}
	hits, err := sp.listWatchHits(rule.ID, watchVerdictHit, "all", 10)
	if err != nil || len(hits) != 1 || hits[0].ReplyKind != watchReplyCancelledChanged {
		t.Fatalf("cancelled hit ledger=%+v err=%v", hits, err)
	}
	now = base.Add(3 * time.Second)
	if n, err := sp.flushDueWatchBatches(now); err != nil || n != 0 {
		t.Fatalf("cancelled batch flushed: n=%d err=%v", n, err)
	}
	if got := len(watchRuleTriggers(sp, rule.ID)); got != 0 {
		t.Fatalf("stale approval prompt created %d triggers after policy change", got)
	}
}

func TestWatchBatchReplyTriggerReadErrorIsRetryable(t *testing.T) {
	s, sp, _ := newWatchTestServer(t)
	const inbox = "#/inbox/larkx/oc_reply"
	if _, err := sp.db.Exec("ALTER TABLE triggers RENAME TO triggers_unreadable"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--re", "x9", "--inbox", inbox, "--draft", "草稿", "--msg-key", "oc_reply:m1"},
		{"--re", "x9", "--inbox", inbox, "--draft", "草稿"},
	} {
		body, err := parseReply(args, strings.NewReader("草稿已准备好，请确认。"), false)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(raw)))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%v: status=%d body=%s, want 503", args, rec.Code, rec.Body.String())
		}
	}
}
