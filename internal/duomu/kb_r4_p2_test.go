package duomu

import (
	"context"
	"encoding/json"
	"testing"
)

// TestKBR4JobsMigrationRecoversHalfFinishedSwap locks the crash window in the
// kb_jobs dedupe migration: a surviving kb_jobs_new while the main table is
// gone holds the only job copy and must be completed, not dropped.
func TestKBR4JobsMigrationRecoversHalfFinishedSwap(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	db := sp.db

	// Crash window: main table dropped, _new table holds the only copy.
	if _, err := db.Exec(`DROP TABLE kb_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE kb_jobs_new (
		job_id TEXT PRIMARY KEY,
		lane TEXT NOT NULL,
		object_id TEXT NOT NULL,
		dedupe_key TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending',
		attempt INTEGER NOT NULL DEFAULT 0,
		next_run_at INTEGER NOT NULL DEFAULT 0,
		lease_until INTEGER NOT NULL DEFAULT 0,
		input_hash TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kb_jobs_new
		VALUES('only-copy','compress','o-r4','d','pending',0,0,0,'h','',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateKBJobsDedupe(db); err != nil {
		t.Fatalf("migration must finish the interrupted swap: %v", err)
	}
	mainExists, err := kbTableExists(db, "kb_jobs")
	if err != nil {
		t.Fatal(err)
	}
	newExists, err := kbTableExists(db, "kb_jobs_new")
	if err != nil {
		t.Fatal(err)
	}
	if !mainExists || newExists {
		t.Fatalf("after recovery main=%v stray_new=%v", mainExists, newExists)
	}
	var kept int
	if err := db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE job_id='only-copy'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatal("the only surviving job copy must be preserved")
	}

	// Opposite window: the main table survived, so a leftover _new is a stale
	// partial copy and is dropped without touching main data.
	if _, err := db.Exec(`CREATE TABLE kb_jobs_new AS SELECT * FROM kb_jobs WHERE 0`); err != nil {
		t.Fatal(err)
	}
	if err := migrateKBJobsDedupe(db); err != nil {
		t.Fatal(err)
	}
	newExists, _ = kbTableExists(db, "kb_jobs_new")
	if newExists {
		t.Fatal("a stale _new leftover next to a healthy main table must be removed")
	}
	if err := db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE job_id='only-copy'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatal("main-table data must survive the stale-copy cleanup")
	}
	if err := migrateKBJobsDedupe(db); err != nil {
		t.Fatalf("repeated migration must stay idempotent: %v", err)
	}
}

// TestKBR4LaneCommitDoesNotOverwriteHumanTrash locks the guarded final commit:
// a human trashing the object while the model job runs makes the job back off
// instead of reviving the row with a stale full-object snapshot.
func TestKBR4LaneCommitDoesNotOverwriteHumanTrash(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngineByHand(t, sp)
	obj := kbJobObject(t, sp)
	reply := json.RawMessage(`{"summary":"late summary","one_line":"x","importance":"P1","relevance":80,"tags":["t"],"points":[]}`)
	// The first run is rejected by the trash guard; queue a second reply for
	// the successful lease after the human restores the object.
	fake := &kbFakeExecutor{replies: []json.RawMessage{reply, reply}}
	sp.kb.executor = fake
	if err := (&kbCorrect{db: sp.db}).moveToTrash(obj.ID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	got, err := (&kbObjectStore{db: sp.db}).get(obj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != kbObjectTrashed {
		t.Fatalf("the lane commit must never revive a trashed object, got %q", got.Status)
	}
	if got.Revision != obj.Revision || got.OutputHash != "" {
		t.Fatalf("generation fields must not advance on a rejected commit: rev=%d output=%q", got.Revision, got.OutputHash)
	}
	var status string
	if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=?`, obj.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != kbJobPending {
		t.Fatalf("the rejected lane job must back off to pending, got %q", status)
	}
	// Restoring the object lets the same job succeed on its next lease without
	// touching any human-directed field.
	if err := (&kbCorrect{db: sp.db}).restore(obj.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=0`); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=?`, obj.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != kbJobDone {
		t.Fatalf("after the human conflict clears, the job must complete, got %q", status)
	}
}
