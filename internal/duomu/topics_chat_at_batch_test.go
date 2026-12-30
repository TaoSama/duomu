package duomu

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func appendTrackedTopicChat(sp *Super, topic, text string, at time.Time) (*Entry, *Trigger) {
	e := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: topic, Text: text, At: at}
	tr := &Trigger{
		ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, From: "me",
		Text: text, At: at, Status: "queued", Targets: []string{routerName},
	}
	trackReceipt(e, tr, routerName, "")
	sp.appendEntryLocked(e)
	sp.st.Triggers = append(sp.st.Triggers, tr)
	sp.dirty = true
	return e, tr
}

func TestTopicBatchWithdrawalFailurePreservesPendingRecomputeAcrossRestart(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "a0", At: t0})
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "b", Text: "b0", At: t0})
	_, trA := appendTrackedTopicChat(sp, "a", "a1", t1)
	_, trB := appendTrackedTopicChat(sp, "b", "b1", t1)
	sp.st.Workers = map[string]*Worker{
		"w-a": {Name: "w-a", Status: "working", CreatedAt: t0, Topic: "a"},
		"w-b": {Name: "w-b", Status: "working", CreatedAt: t0, Topic: "b"},
	}
	sp.mu.Unlock()
	sp.flush()

	// Reject persisting b's corrected 10:00 timestamp so cache save fails after withdrawal commits.
	for _, stmt := range []string{
		`CREATE TRIGGER deny_b_cache_upd BEFORE UPDATE ON kv WHEN NEW.k='topic_chat_at' AND NEW.v LIKE '%"b":"2026-12-08T10:00:00Z"%' BEGIN SELECT RAISE(ABORT, 'b cache denied'); END`,
		`CREATE TRIGGER deny_b_cache_ins BEFORE INSERT ON kv WHEN NEW.k='topic_chat_at' AND NEW.v LIKE '%"b":"2026-12-08T10:00:00Z"%' BEGIN SELECT RAISE(ABORT, 'b cache denied'); END`,
	} {
		if _, err := sp.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}

	sp.mu.Lock()
	err := sp.removeReceiptsLocked([]*Trigger{trA, trB})
	sp.mu.Unlock()
	if err != nil {
		t.Fatalf("batch removeReceiptsLocked = %v", err)
	}

	var cacheRaw, pendingRaw string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, topicChatAtKVKey).Scan(&cacheRaw); err != nil {
		t.Fatalf("read topic_chat_at: %v", err)
	}
	if strings.Contains(cacheRaw, t1.Format(time.RFC3339)) {
		t.Fatalf("batch recompute wrote stale withdrawn timestamp back to SQLite: %s", cacheRaw)
	}
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, topicChatRecomputeKVKey).Scan(&pendingRaw); err != nil {
		t.Fatalf("expected persisted pending recompute marker, got err=%v", err)
	}
	if !strings.Contains(pendingRaw, `"b"`) {
		t.Fatalf("persisted pending recompute lost topic b: %s", pendingRaw)
	}

	if _, err := sp.db.Exec(`DROP TRIGGER deny_b_cache_upd; DROP TRIGGER deny_b_cache_ins`); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()

	restarted.mu.Lock()
	views := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	byName := map[string]time.Time{}
	for _, v := range views {
		byName[v.Name] = v.LastChatAt
	}
	if !byName["a"].Equal(t0) || !byName["b"].Equal(t0) {
		t.Fatalf("restarted topic times = %+v, want a=%v b=%v", byName, t0, t0)
	}
	if err := restarted.db.QueryRow(`SELECT v FROM kv WHERE k=?`, topicChatRecomputeKVKey).Scan(&pendingRaw); err != sql.ErrNoRows {
		t.Fatalf("pending recompute not cleared after restart recovery: val=%q err=%v", pendingRaw, err)
	}
}

func TestTopicPendingReadFailureDoesNotBlockUnrelatedWithdrawal(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)

	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "a0", At: t0})
	_, trA := appendTrackedTopicChat(sp, "a", "a1", t1)
	otherEntry, trOther := appendTrackedTopicChat(sp, "", "unrelated", t2)
	sp.st.Workers = map[string]*Worker{
		"w-a": {Name: "w-a", Status: "working", CreatedAt: t0, Topic: "a"},
	}
	sp.mu.Unlock()
	sp.flush()

	// Inject a malformed JSON row in entries on thread='' so lookupTopicChatInDBLocked
	// fails on data->>'topic' while normal state writes and withdrawals remain healthy.
	if _, err := sp.db.Exec(`
		DROP INDEX IF EXISTS entries_client_id;
		DROP INDEX IF EXISTS entries_topic;
		DROP INDEX IF EXISTS entries_reply_at;
		DROP INDEX IF EXISTS entries_re_entry;
		DROP INDEX IF EXISTS entries_decision_done_at;
		DROP INDEX IF EXISTS entries_retry_trigger;
		INSERT INTO entries(id, n, at, thread, data) VALUES('e-bad', 999999, 0, '', '{bad')`); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	if err := sp.removeReceiptsLocked([]*Trigger{trA}); err != nil {
		sp.mu.Unlock()
		t.Fatalf("withdraw topic a = %v", err)
	}
	if !sp.topicChatRecompute["a"] {
		sp.mu.Unlock()
		t.Fatal("expected topic a to stay pending recompute while entries query fails")
	}
	if _, readErr := sp.lookupTopicChatInDBLocked("a"); readErr == nil {
		sp.mu.Unlock()
		t.Fatal("expected lookupTopicChatInDBLocked to fail with malformed row present")
	}

	// Unrelated withdrawal calls flushLocked(); topic a's read error must not block it.
	if err := sp.removeReceiptsLocked([]*Trigger{trOther}); err != nil {
		sp.mu.Unlock()
		t.Fatalf("unrelated withdrawal blocked by pending topic read failure: %v", err)
	}
	stillPending := sp.topicChatRecompute["a"]
	sp.mu.Unlock()

	if !stillPending {
		t.Fatal("topic a pending recompute cleared despite continuing read failure")
	}
	var otherData string
	if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id=?`, otherEntry.ID).Scan(&otherData); err != nil || !strings.Contains(otherData, `"removed":true`) {
		t.Fatalf("unrelated withdrawal not committed: data=%q err=%v", otherData, err)
	}

	// Remove corrupt row: next flush recovers topic a to t0 and clears pending marker.
	if _, err := sp.db.Exec(`DELETE FROM entries WHERE id='e-bad'`); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	flushErr := sp.flushLocked()
	views := sp.topicViewsLocked(nil)
	pendingAfter := len(sp.topicChatRecompute)
	sp.mu.Unlock()
	if flushErr != nil || pendingAfter != 0 || len(views) != 1 || !views[0].LastChatAt.Equal(t0) {
		t.Fatalf("recovery failed: flushErr=%v pending=%d views=%+v want %v", flushErr, pendingAfter, views, t0)
	}
}

func TestTopicBatchRecomputeReturnsBothReadAndWriteErrors(t *testing.T) {
	sp := topicsTestSuper(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "a0", At: t0})
	sp.mu.Unlock()
	sp.flush()

	// Make BOTH history lookup (entries missing) AND cache write (kv trigger) fail simultaneously.
	if _, err := sp.db.Exec(`
		ALTER TABLE entries RENAME TO entries_hidden;
		CREATE TRIGGER deny_dual_cache_upd BEFORE UPDATE ON kv WHEN NEW.k='topic_chat_at' BEGIN SELECT RAISE(ABORT, 'cache write denied'); END;
		CREATE TRIGGER deny_dual_cache_ins BEFORE INSERT ON kv WHEN NEW.k='topic_chat_at' BEGIN SELECT RAISE(ABORT, 'cache write denied'); END`); err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	err := sp.recomputeTopicChatAtBatchLocked([]string{"a"})
	pending := sp.topicChatRecompute["a"]
	dirty := sp.topicChatDirty
	sp.mu.Unlock()

	if err == nil {
		t.Fatal("expected joined read+write error, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "no such table: entries") || !strings.Contains(msg, "cache write denied") {
		t.Fatalf("batch recompute err = %q, want both read and write errors", msg)
	}
	if !pending || !dirty {
		t.Fatalf("expected pending=true dirty=true after dual failure, got pending=%v dirty=%v", pending, dirty)
	}
}
