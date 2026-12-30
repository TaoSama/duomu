package duomu

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// chatter adds n event lines, enough to push older entries out of memory.
func chatter(sp *Super, n int) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for i := 0; i < n; i++ {
		sp.addEntryLocked("event", mainThread, fmt.Sprintf("worker-%d 完成了一轮", i), "worker-a", "done")
	}
}

// A --check outlives the entries kept in memory, and a hub restart.
func TestPendingHeldPastTheWindow(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	check, _ := sp.Reply(mainThread, "验收报告放好了，请过目。", "", nil, true)
	opt, _ := sp.Reply(mainThread, "部署要现在排队吗？", "", []string{"排", "等等"})
	quoted, _ := sp.Reply(mainThread, "这条稍后被引用回复。", "", nil, true)
	chatter(sp, keepEntries+50)
	sp.flush()
	sp.mu.Lock()
	inMemory := slices.ContainsFunc(sp.st.Entries, func(e *Entry) bool { return e.ID == check.ID })
	sp.mu.Unlock()
	if inMemory {
		t.Fatal("the test needs the --check out of memory")
	}
	want := []string{check.ID, opt.ID, quoted.ID}
	if got := pendingIDs(t, call); !slices.Equal(got, want) {
		t.Fatalf("pending = %v, want %v", got, want)
	}

	// A restart: only the last entries come back, the held ones with them.
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st, sp.heldCache = st, nil
	sp.mu.Unlock()
	if got := pendingIDs(t, call); !slices.Equal(got, want) {
		t.Fatalf("pending after restart = %v, want %v", got, want)
	}
	// Settled by a quote or by 已看, even from out of memory.
	call("POST", "/api/super/say", map[string]any{"text": "看过了", "re": quoted.ID})
	sp.Dismiss(opt.ID)
	if got := pendingIDs(t, call); !slices.Equal(got, []string{check.ID}) {
		t.Fatalf("pending after a quote and a dismiss = %v, want [%s]", got, check.ID)
	}
	sp.mu.Lock()
	d := sp.decisionLocked(quoted.ID)
	open := sp.decisionLocked(check.ID)
	sp.mu.Unlock()
	if d == nil || d.Status != decisionDone || d.Answer == nil || d.Answer.Choice != "看过了" {
		t.Errorf("the quoted one: %+v", d)
	}
	if open == nil || open.Status != decisionOpen {
		t.Errorf("the held --check opens as still waiting: %+v", open)
	}
	// Once settled, it is let go at the next save; the quote may scroll away.
	chatter(sp, keepEntries+10)
	sp.flush()
	sp.mu.Lock()
	held := slices.Clone(sp.st.Held)
	sp.mu.Unlock()
	if !slices.Equal(held, []string{check.ID}) {
		t.Errorf("held = %v, want [%s]", held, check.ID)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{check.ID}) {
		t.Fatalf("pending = %v, want [%s]", got, check.ID)
	}
}

func TestHeldOptionsRequireMatchingReply(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	opt, _ := sp.Reply(mainThread, "请选择方案", "", []string{"方案 A", "方案 B"})
	chatter(sp, keepEntries+10)
	sp.flush()
	for _, text := range []string{"方案 A 是什么意思？", "方案 B"} {
		if rec := call("POST", "/api/super/say", map[string]string{"text": text, "re": opt.ID}); rec.Code != 200 {
			t.Fatalf("say: %d %s", rec.Code, rec.Body)
		}
		sp.flush()
		sp.st, sp.heldCache = restoreTasks(t, db), nil
		d := decisionOf(t, sp, "id="+opt.ID)
		got := pendingIDs(t, call)
		if text == "方案 B" {
			if len(got) != 0 || d.Status != decisionDone || d.Answer == nil || d.Answer.Choice != text {
				t.Fatalf("exact reply: pending=%v decision=%+v", got, d)
			}
		} else if !slices.Equal(got, []string{opt.ID}) || d.Status != decisionOpen || d.Answer != nil {
			t.Fatalf("follow-up: pending=%v decision=%+v", got, d)
		}
	}
}

func TestDailyReminder(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	day := time.Date(2026, 11, 26, 0, 0, 0, 0, time.Local)
	sp.mu.Lock()
	for i, text := range []string{"审查结果 103 条请过目", "部署窗口要不要定在今晚", "这条才问了一小时"} {
		age := 30 * time.Hour
		if i == 2 {
			age = time.Hour
		}
		sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: text,
			At: day.Add(11*time.Hour - age), Check: true})
	}
	reminders := func() []*Entry {
		var out []*Entry
		for _, e := range sp.st.Entries {
			if e.Tone == toneRemind {
				out = append(out, e)
			}
		}
		return out
	}
	sp.remindPendingLocked(day.Add(9 * time.Hour)) // before the hour
	if n := len(reminders()); n != 0 {
		t.Fatalf("reminded at 09:00: %d", n)
	}
	sp.remindPendingLocked(day.Add(11 * time.Hour))
	sp.remindPendingLocked(day.Add(15 * time.Hour)) // the same day: no second one
	got := reminders()
	if len(got) != 1 {
		t.Fatalf("reminders = %d, want 1", len(got))
	}
	if r := got[0]; !strings.HasPrefix(r.Text, "有 2 件事等你超过一天：") || !strings.Contains(r.Text, "审查结果 103 条请过目") ||
		strings.Contains(r.Text, "才问了一小时") || r.Ref != sp.st.Entries[0].ID {
		t.Errorf("reminder: %+v", r)
	}
	sp.remindPendingLocked(day.Add(34 * time.Hour)) // the next day, 10:00
	if n := len(reminders()); n != 2 {
		t.Fatalf("next day: reminders = %d, want 2", n)
	}
	for _, e := range sp.st.Entries {
		if e.Role == "collie" {
			sp.dismissLocked(e.ID)
		}
	}
	sp.remindPendingLocked(day.Add(58 * time.Hour))
	if n := len(reminders()); n != 2 {
		t.Errorf("nothing waits, yet reminded: %d", n)
	}
	sp.mu.Unlock()

	n := noticeNote(notice{tone: toneRemind, text: got[0].Text, remind: got[0].Ref})
	if n == nil || n.Tag != "remind" || n.Hash != "#/d/"+got[0].Ref || n.Answer != nil || len(n.Choices) != 0 {
		t.Errorf("push: %+v", n)
	}
}

// Dismissing a card once in-memory entries cross the 600-entry window must hold
// any earlier pending card in the same SQLite transaction so immediate restart
// keeps the earlier card pending and never marks the topic done prematurely.
func TestDismissPastWindowBoundaryHoldsEarlierPendingCardAcrossRestart(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tDismiss1 := t0.Add(5 * time.Minute)
	tDismiss2 := t0.Add(10 * time.Minute)
	curNow := t0
	sp.nowFn = func() time.Time { return curNow }

	e1, _, err := sp.reply(mainThread, "first check", "", nil, true, nil, nil, "", "", "win-topic")
	if err != nil {
		t.Fatal(err)
	}
	sp.flush()

	chatter(sp, keepEntries-1)
	e601, _, err := sp.reply(mainThread, "second check", "", nil, true, nil, nil, "", "", "win-topic")
	if err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	if got := len(sp.st.Entries); got != keepEntries+1 {
		sp.mu.Unlock()
		t.Fatalf("entries = %d, want %d", got, keepEntries+1)
	}
	if sp.heldLocked(e1.ID) {
		sp.mu.Unlock()
		t.Fatalf("expected %s not held before dismiss", e1.ID)
	}
	curNow = tDismiss1
	sp.mu.Unlock()

	// Failed dismiss at the boundary must not mutate Held, Dismissed, or trim Entries.
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_dismiss_boundary BEFORE INSERT ON kv WHEN NEW.k = 'dismissed' BEGIN SELECT RAISE(ABORT, 'injected boundary failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if rec := call("POST", "/api/super/dismiss", map[string]string{"id": e601.ID}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/super/dismiss on injected failure = %d, want 503", rec.Code)
	}
	sp.mu.Lock()
	if len(sp.st.Entries) != keepEntries+1 || len(sp.st.Held) != 0 || sp.st.Dismissed[e601.ID] {
		sp.mu.Unlock()
		t.Fatalf("failed dismiss mutated boundary state: entries=%d held=%v dismissed=%v", len(sp.st.Entries), sp.st.Held, sp.st.Dismissed)
	}
	sp.mu.Unlock()
	if _, err := sp.db.Exec(`DROP TRIGGER temp.fail_dismiss_boundary;`); err != nil {
		t.Fatal(err)
	}

	// Successful dismiss of e601 must hold e1 and keep win-topic pending both in memory and after immediate restart.
	if rec := call("POST", "/api/super/dismiss", map[string]string{"id": e601.ID}); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/super/dismiss %s = %d, want 200", e601.ID, rec.Code)
	}

	checkTopicPending := func(label string, target *Super, now time.Time) {
		t.Helper()
		target.mu.Lock()
		defer target.mu.Unlock()
		pending := target.pendingLocked(now)
		held := target.heldLocked(e1.ID)
		views := target.topicViewsLocked(pending)
		orig, _ := target.entryLocked(e1.ID)
		if !held || len(pending) != 1 || pending[0].ID != e1.ID {
			t.Fatalf("%s: held=%v pending=%+v, want held=true pending=[%s]", label, held, pending, e1.ID)
		}
		if orig == nil || orig.ID != e1.ID || orig.Role != "collie" {
			t.Fatalf("%s: e1 unreadable: %+v", label, orig)
		}
		var found bool
		for _, v := range views {
			if v.Name == "win-topic" {
				found = true
				if v.State != topicPending || !v.DoneAt.IsZero() {
					t.Fatalf("%s: win-topic = %+v, want pending with zero done_at", label, v)
				}
			}
		}
		if !found {
			t.Fatalf("%s: win-topic missing from views %+v", label, views)
		}
	}

	checkTopicPending("in-memory after dismiss", sp, tDismiss1)

	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	checkTopicPending("immediate restart after dismiss", restarted, tDismiss1)

	// Dismissing the held e1 closes win-topic atomically across a second immediate restart.
	restarted.nowFn = func() time.Time { return tDismiss2 }
	if err := restarted.Dismiss(e1.ID); err != nil {
		t.Fatalf("dismiss held %s: %v", e1.ID, err)
	}
	restarted2, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted2.db.Close()
	restarted2.mu.Lock()
	pending2 := restarted2.pendingLocked(tDismiss2)
	views2 := restarted2.topicViewsLocked(pending2)
	held2 := slices.Clone(restarted2.st.Held)
	restarted2.mu.Unlock()
	if len(pending2) != 0 || len(held2) != 0 {
		t.Fatalf("after dismissing held card: pending=%+v held=%v, want empty", pending2, held2)
	}
	for _, v := range views2 {
		if v.Name == "win-topic" && (v.State != topicDone || !v.DoneAt.Equal(tDismiss2)) {
			t.Fatalf("win-topic after closing held card = %+v, want done at %v", v, tDismiss2)
		}
	}
}

// A failed dismiss (HTTP 503) must leave unrelated heldCache entries cold and
// preserve pending topicChatRecompute/topicChatAt state until a commit succeeds.
func TestDismissFailurePreservesColdHeldCacheAndTopicChatRecompute(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	tNow := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return tNow }

	oldCard, _, err := sp.reply(mainThread, "old held check", "", nil, true, nil, nil, "", "", "old-topic")
	if err != nil {
		t.Fatal(err)
	}
	chatter(sp, keepEntries+10)
	sp.flush()

	targetPlain, _, err := sp.reply(mainThread, "plain check", "", nil, true, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	targetTopic, _, err := sp.reply(mainThread, "other topic check", "", nil, true, nil, nil, "", "", "other-topic")
	if err != nil {
		t.Fatal(err)
	}
	sp.flush()

	sp.mu.Lock()
	if !sp.heldLocked(oldCard.ID) {
		sp.mu.Unlock()
		t.Fatalf("expected %s in Held", oldCard.ID)
	}
	sp.heldCache = nil
	sp.invalidateTopicChatAtLocked("old-topic")
	sp.mu.Unlock()

	sub, unsub := sp.subscribe()
	defer unsub()

	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_dismiss_update BEFORE UPDATE OF v ON kv WHEN NEW.k = 'dismissed' BEGIN SELECT RAISE(ABORT, 'injected dismiss update failure'); END;`); err != nil {
		t.Fatal(err)
	}
	for _, targetID := range []string{targetPlain.ID, targetTopic.ID} {
		if rec := call("POST", "/api/super/dismiss", map[string]string{"id": targetID}); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("POST /api/super/dismiss %s = %d, want 503", targetID, rec.Code)
		}
		select {
		case <-sub:
			t.Fatalf("failed dismiss %s must not notify subscribers", targetID)
		default:
		}
		sp.mu.Lock()
		_, cached := sp.heldCache[oldCard.ID]
		stillRecompute := sp.topicChatRecompute["old-topic"]
		chatAt := sp.topicChatAt["old-topic"]
		checked := sp.topicChatChecked["old-topic"]
		dismissed := sp.st.Dismissed[targetID]
		held := slices.Clone(sp.st.Held)
		sp.mu.Unlock()
		if dismissed || !slices.Equal(held, []string{oldCard.ID}) || cached || !stillRecompute || !chatAt.IsZero() || checked {
			t.Fatalf("503 dismiss %s mutated state: dismissed=%v held=%v cached=%v recompute=%v chatAt=%v checked=%v",
				targetID, dismissed, held, cached, stillRecompute, chatAt, checked)
		}
	}

	if _, err := sp.db.Exec(`DROP TRIGGER temp.fail_dismiss_update;`); err != nil {
		t.Fatal(err)
	}
	if rec := call("POST", "/api/super/dismiss", map[string]string{"id": targetPlain.ID}); rec.Code != http.StatusOK {
		t.Fatalf("retry POST /api/super/dismiss %s = %d, want 200", targetPlain.ID, rec.Code)
	}
	select {
	case <-sub:
	default:
		t.Fatal("successful dismiss did not notify subscribers")
	}
	sp.mu.Lock()
	if !sp.st.Dismissed[targetPlain.ID] || sp.topicChatRecompute["old-topic"] || !sp.topicChatAt["old-topic"].Equal(oldCard.At) {
		sp.mu.Unlock()
		t.Fatalf("after commit: dismissed=%v recompute=%v chatAt=%v (want %v)",
			sp.st.Dismissed[targetPlain.ID], sp.topicChatRecompute["old-topic"], sp.topicChatAt["old-topic"], oldCard.At)
	}
	sp.mu.Unlock()

	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	defer restarted.mu.Unlock()
	if !restarted.st.Dismissed[targetPlain.ID] || !restarted.heldLocked(oldCard.ID) || restarted.topicChatRecompute["old-topic"] || !restarted.topicChatAt["old-topic"].Equal(oldCard.At) {
		t.Fatalf("after restart: dismissed=%v held=%v recompute=%v chatAt=%v",
			restarted.st.Dismissed[targetPlain.ID], restarted.st.Held, restarted.topicChatRecompute["old-topic"], restarted.topicChatAt["old-topic"])
	}
}
