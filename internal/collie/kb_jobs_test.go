package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
)

func kbJobObject(t *testing.T, sp *Super) *kbObject {
	t.Helper()
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "job-conv", MsgID: "m1", ChatKind: "dm", Text: "source body text"}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list(nil, 10)
	if err != nil || len(objs) != 1 {
		t.Fatalf("setup object: %d err=%v", len(objs), err)
	}
	return &objs[0]
}

func TestKBJobWithoutExecutorStaysPendingAndMakesNoCalls(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var status string
	sp.db.QueryRow(`SELECT status FROM kb_jobs`).Scan(&status)
	if status != kbJobPending {
		t.Fatalf("unbound model must leave the job pending, got %q", status)
	}
}

func TestKBJobFakeExecutorUpdatesObjectAndWritesSummary(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	fake := &kbFakeExecutor{replies: []json.RawMessage{json.RawMessage(`{"summary":"短摘要","one_line":"一句话","importance":"P2","relevance":40,"tags":["a"]}`)}}
	sp.kb.executor = fake

	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 || fake.calls[0].Lane != kbLaneCompress || fake.calls[0].MaxTokens != 800 {
		t.Fatalf("expected one bounded compress call, got %+v", fake.calls)
	}
	var status string
	sp.db.QueryRow(`SELECT status FROM kb_jobs`).Scan(&status)
	if status != kbJobDone {
		t.Fatalf("job should be done, got %q", status)
	}
	updated, err := (&kbObjectStore{db: sp.db}).get(obj.ID)
	if err != nil || updated.Revision != obj.Revision+1 || updated.OutputHash == "" {
		t.Fatalf("object output not committed: %+v err=%v", updated, err)
	}
	if updated.InputHash != obj.InputHash {
		t.Fatal("the frozen input hash must be preserved")
	}
	wantPath := summaryPathFor(updated)
	if !sp.kb.store.exists(wantPath) {
		t.Fatalf("summary file was not written at %s", wantPath)
	}
}

func TestKBJobRejectBacksOffThenFailsAtCap(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	sp.kb.executor = &kbFakeExecutor{err: errKBModelUnbound}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	// Unbound is not a rejection: the job stays pending without consuming attempts.
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var attempt int
	sp.db.QueryRow(`SELECT attempt FROM kb_jobs`).Scan(&attempt)
	if attempt != 0 {
		t.Fatalf("unbound must not count an attempt, got %d", attempt)
	}

	// A hard model error drives exponential backoff and eventual failure.
	sp.kb.executor = &kbFakeExecutor{err: context.DeadlineExceeded}
	var id string
	sp.db.QueryRow(`SELECT job_id FROM kb_jobs`).Scan(&id)
	for i := 0; i < kbJobMaxAttempts; i++ {
		j := kbJob{ID: id, Lane: kbLaneCompress, ObjectID: obj.ID, Attempt: attempt, InputHash: obj.InputHash}
		sp.kb.ingest.processJob(context.Background(), j)
		var a int
		sp.db.QueryRow(`SELECT attempt FROM kb_jobs WHERE job_id=?`, id).Scan(&a)
		attempt = a
	}
	var status string
	sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE job_id=?`, id).Scan(&status)
	if status != kbJobFailed {
		t.Fatalf("job should fail after the attempt cap, got %q", status)
	}
}

func TestKBJobFrozenCommitRejectsStaleInput(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	// Freeze the job against hash A, then move the object to hash B.
	obj.InputHash = "hash-A"
	if err := (&kbObjectStore{db: sp.db}).upsert(obj); err != nil {
		t.Fatal(err)
	}
	moved := *obj
	moved.InputHash = "hash-B"
	if err := (&kbObjectStore{db: sp.db}).upsert(&moved); err != nil {
		t.Fatal(err)
	}
	sp.kb.executor = &kbFakeExecutor{replies: []json.RawMessage{json.RawMessage(`{"summary":"x","importance":"P3","relevance":10}`)}}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-A"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var status, lastErr string
	sp.db.QueryRow(`SELECT status,last_error FROM kb_jobs WHERE input_hash='hash-A'`).Scan(&status, &lastErr)
	if status != kbJobFailed || lastErr != "stale input" {
		t.Fatalf("stale job must be dropped, got status=%q err=%q", status, lastErr)
	}
}

// TestKBJobDedupeKeysOnInputHash locks P1-12: a finished job must not block a
// new job for the same object once its input hash changes, while identical
// live work still collapses.
func TestKBJobDedupeKeysOnInputHash(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	// Remove the job the ingest pipeline scheduled automatically so this test
	// controls every row it counts.
	if _, err := sp.db.Exec(`DELETE FROM kb_jobs`); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-A"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-A"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-B"); err != nil {
		t.Fatal(err)
	}
	var live int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status='pending'`).Scan(&live)
	if live != 2 {
		t.Fatalf("two distinct input hashes should give two live jobs, got %d", live)
	}
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET status='done' WHERE input_hash='hash-A'`); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-A"); err != nil {
		t.Fatal(err)
	}
	var total int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs`).Scan(&total)
	if total != 3 {
		t.Fatalf("a terminal job must not block re-queueing the same input, got %d rows", total)
	}
}

func TestKBJobBackoffRedactsCause(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)
	var id string
	if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE object_id=?`, obj.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	cause := errors.New("synthetic-backoff-cause")
	sp.kb.ingest.backoffJob(kbJob{ID: id, Lane: kbLaneCompress}, cause)
	log.SetOutput(previous)

	if strings.Contains(logs.String(), cause.Error()) || !strings.Contains(logs.String(), "generation_failed") {
		t.Fatalf("server log should contain a failure category without its raw cause: %q", logs.String())
	}
	var lastErr string
	if err := sp.db.QueryRow(`SELECT last_error FROM kb_jobs WHERE job_id=?`, id).Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastErr, "generation_failed") || strings.Contains(lastErr, cause.Error()) {
		t.Fatalf("persisted error should contain a generic category without its raw cause: %q", lastErr)
	}
}
