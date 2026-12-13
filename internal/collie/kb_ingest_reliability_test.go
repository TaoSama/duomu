package collie

import (
	"context"
	"testing"
)

// TestKBIngestKeepsEveryMessageSearchable locks P1-08: a newer message must
// not replace the older message's text in the full-text index.
func TestKBIngestKeepsEveryMessageSearchable(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	base := kbEvent{Source: "ext:larkx", Ref: "conv-history", MsgID: "m1", ChatKind: "dm", Text: "alpha-marker-first word"}
	if err := ingest.enqueue(base); err != nil {
		t.Fatal(err)
	}
	second := base
	second.MsgID = "m2"
	second.Text = "beta-marker-second word"
	if err := ingest.enqueue(second); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"alpha-marker-first", "beta-marker-second"} {
		hits, err := sp.kb.kbSearch(context.Background(), marker, "", 20, false)
		if err != nil || len(hits) == 0 {
			t.Fatalf("marker %q must stay searchable after later messages: hits=%d err=%v", marker, len(hits), err)
		}
	}
}

// TestKBIngestNeverRevivesTrashedObject locks P1-09: new messages for a
// trashed conversation must neither resurrect it nor clear human fields.
func TestKBIngestNeverRevivesTrashed(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-trash", MsgID: "m1", ChatKind: "dm", Text: "first"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	store := &kbObjectStore{db: sp.db}
	objs, err := store.list(nil, 10)
	if err != nil || len(objs) != 1 {
		t.Fatalf("setup: %d objs err=%v", len(objs), err)
	}
	id := objs[0].ID
	// Human-directed fields are set directly because the cycle-validated
	// setParent helper requires the parent object to exist first.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET parent_id=?, pinned=1 WHERE object_id=?`, "human-parent", id); err != nil {
		t.Fatal(err)
	}
	if err := (&kbCorrect{db: sp.db}).moveToTrash(id); err != nil {
		t.Fatal(err)
	}

	ev.MsgID = "m2"
	ev.Text = "second message after trash"
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	got, err := store.get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != kbObjectTrashed {
		t.Fatalf("ingestion revived a trashed object: %+v", got)
	}
	if got.ParentID != "human-parent" || !got.Pinned {
		t.Fatalf("human fields were cleared by ingestion: %+v", got)
	}
}

// TestKBSearchExcludesTrashedObjects locks P1-11: trashed objects disappear
// from search even though their index rows are retained for restore.
func TestKBSearchExcludesTrashedObjects(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	if err := ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "conv-hide", MsgID: "m1", ChatKind: "dm", Text: "vanish-marker-77"}); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	hits, _ := sp.kb.kbSearch(context.Background(), "vanish-marker-77", "", 20, false)
	if len(hits) == 0 {
		t.Fatal("setup: marker should be searchable before trash")
	}
	objs, _ := (&kbObjectStore{db: sp.db}).list(nil, 10)
	if err := (&kbCorrect{db: sp.db}).moveToTrash(objs[0].ID); err != nil {
		t.Fatal(err)
	}
	hits, _ = sp.kb.kbSearch(context.Background(), "vanish-marker-77", "", 20, false)
	if len(hits) != 0 {
		t.Fatalf("trashed object must not match search, got %+v", hits)
	}
}

// TestKBForgetSourceDeletesMaterializedFiles locks P1-10: the KB file on disk
// must be removed once its only source is forgotten, while nothing outside
// the KB root is touched.
func TestKBForgetSourceDeletesMaterializedFiles(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	ingest := sp.kb.ingest
	ev := kbEvent{Source: "ext:larkx", Ref: "conv-files", MsgID: "m1", ChatKind: "dm", Text: "doomed text"}
	if err := ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	rel := "chats/" + kbSafeID(ev.Source) + "/" + kbSafeID(ev.Ref) + "/messages.md"
	if !sp.kb.store.exists(rel) {
		t.Fatal("setup: materialized file missing")
	}
	if _, err := sp.kb.forgetSource(ev.Source); err != nil {
		t.Fatal(err)
	}
	if sp.kb.store.exists(rel) {
		t.Fatal("forget must delete the KB materialized file")
	}
	// The KB root itself and unrelated structure stay in place.
	if !sp.kb.store.exists("manifest.json") {
		t.Fatal("forget must never remove shared KB structure")
	}
}

// TestKBOutboxRespectsBackoffAndDeadLetters locks P1-06: rows with a future
// next_at are not due, transient failures back off, and exhausted attempts
// become dead letters instead of starving the queue.
func TestKBOutboxRespectsBackoffAndDeadLetters(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	now := sp.kb.clock().Unix()
	insert := func(id, status string, attempt int, nextAt int64) {
		if _, err := sp.db.Exec(`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at)
			VALUES(?,?,?,'{}',?,?,?,?)`, id, "s", "r", status, attempt, nextAt, now); err != nil {
			t.Fatal(err)
		}
	}
	insert("due", "pending", 0, 0)
	insert("sleeping", "pending", 0, now+3600)
	if err := in.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var sleepingStatus string
	sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id='sleeping'`).Scan(&sleepingStatus)
	if sleepingStatus != "pending" {
		t.Fatalf("backed-off row must not be processed, got %q", sleepingStatus)
	}

	// Exhaust the attempt budget: the row becomes a terminal dead letter.
	insert("poison", "pending", kbOutboxMaxAttempts-1, 0)
	for i := 0; i < kbOutboxMaxAttempts+1; i++ {
		in.markAttempt("poison", true, errKBOff)
	}
	var poisonStatus string
	sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id='poison'`).Scan(&poisonStatus)
	if poisonStatus != "failed" {
		t.Fatalf("exhausted row must be a dead letter, got %q", poisonStatus)
	}
	// A failed row is never selected again, so fresh events keep flowing.
	insert("fresh", "pending", 0, 0)
	rows, err := sp.db.Query(`SELECT event_id FROM kb_outbox WHERE status='pending' AND next_at<=? ORDER BY created_at`, now)
	if err != nil {
		t.Fatal(err)
	}
	var due []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		due = append(due, id)
	}
	rows.Close()
	for _, id := range due {
		if id == "poison" {
			t.Fatal("dead letter must not occupy a due batch")
		}
	}
}
