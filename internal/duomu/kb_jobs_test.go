package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

// applyLaneResult simulates a compress response against the current prompt
// batch for tests that do not launch the model worker.
func (in *kbIngest) applyLaneResult(j kbJob, obj *kbObject, raw json.RawMessage) error {
	batch, err := in.rollingCompressNews(in.engine.db, obj)
	if err != nil {
		return err
	}
	batch.singlePass = in.engine.singlePassExtract()
	return in.applyCompressBatch(j, obj, raw, batch)
}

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
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, objs[0].ID, objs[0].InputHash); err != nil {
		t.Fatal(err)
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
	startKBEngineByHand(t, sp)
	obj := kbJobObject(t, sp)
	fake := &kbFakeExecutor{replies: []json.RawMessage{json.RawMessage(`{"summary":"短摘要","one_line":"一句话","importance":"P2","relevance":40,"tags":["a"],"points":[]}`)}}
	sp.kb.executor = fake

	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 || fake.calls[0].Lane != kbLaneCompress || fake.calls[0].MaxTokens != kbCompressMaxTokens {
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

func TestKBJobBudgetAndLeaseByLane(t *testing.T) {
	const projectName = "Synthetic model release"
	const projectEvidence = projectName + " is underway and scheduled for the next milestone."
	for _, tc := range []struct {
		lane         string
		timeout      time.Duration
		leaseSeconds int64
		replies      []json.RawMessage
	}{
		{
			lane:         kbLaneProject,
			timeout:      360 * time.Second,
			leaseSeconds: 365,
			replies: []json.RawMessage{
				json.RawMessage(`{"projects":[{"name":"` + projectName + `","kind":"short","evidence":"` + projectEvidence + `"}]}`),
				json.RawMessage(`{"summary":"The synthetic release is underway."}`),
			},
		},
		{
			lane:         kbLaneCompress,
			timeout:      115 * time.Second,
			leaseSeconds: 120,
			replies:      []json.RawMessage{json.RawMessage(`{"summary":"A short summary.","importance":"P2","relevance":40,"points":[]}`)},
		},
		{
			lane:         kbLaneTopic,
			timeout:      115 * time.Second,
			leaseSeconds: 120,
			replies:      []json.RawMessage{json.RawMessage(`{"points":[]}`)},
		},
	} {
		t.Run(tc.lane, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			startKBEngine(t, sp)
			// Drive claims synchronously so the background ticker cannot take the test job.
			sp.kb.cancel()
			sp.kb.wg.Wait()

			obj := kbJobObject(t, sp)
			if _, err := sp.db.Exec(`DELETE FROM kb_jobs`); err != nil {
				t.Fatal(err)
			}
			switch tc.lane {
			case kbLaneProject:
				if _, err := sp.db.Exec(`UPDATE search_docs SET body=? WHERE doc_id=?`, projectEvidence, "kb:chat:"+obj.ID); err != nil {
					t.Fatal(err)
				}
			case kbLaneTopic:
				if err := sp.kb.store.writeText(summaryPathFor(obj), "A stored summary."); err != nil {
					t.Fatal(err)
				}
			}
			if err := sp.kb.ingest.enqueueJob(tc.lane, obj.ID, obj.InputHash); err != nil {
				t.Fatal(err)
			}

			var firstDeadline time.Time
			calls := 0
			startedAt := time.Now()
			sp.kb.executor = kbTestCompletion(func(ctx context.Context, req kbModelRequest) (json.RawMessage, error) {
				if req.Lane != tc.lane || calls >= len(tc.replies) {
					t.Fatalf("unexpected model call %d for lane %q", calls+1, req.Lane)
				}
				deadline, ok := ctx.Deadline()
				latestDeadline := time.Now().Add(tc.timeout)
				if !ok || deadline.Before(startedAt.Add(tc.timeout)) || deadline.After(latestDeadline) {
					t.Fatalf("deadline %v must be %s from context creation", deadline, tc.timeout)
				}
				if calls == 0 {
					firstDeadline = deadline
				} else if !deadline.Equal(firstDeadline) {
					t.Fatalf("call %d deadline %v differs from the job deadline %v", calls+1, deadline, firstDeadline)
				}
				var status string
				var claimedAt, leaseUntil int64
				if err := sp.db.QueryRow(`SELECT status, updated_at, lease_until FROM kb_jobs WHERE object_id=? AND lane=?`,
					obj.ID, tc.lane).Scan(&status, &claimedAt, &leaseUntil); err != nil {
					t.Fatal(err)
				}
				if status != kbJobRunning || leaseUntil-claimedAt != tc.leaseSeconds {
					t.Fatalf("claim state=%q lease=%ds, want running with %ds", status, leaseUntil-claimedAt, tc.leaseSeconds)
				}
				reply := tc.replies[calls]
				calls++
				return reply, nil
			})

			if err := sp.kb.ingest.runDueJobs(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			if calls != len(tc.replies) {
				t.Fatalf("got %d calls, want %d", calls, len(tc.replies))
			}
			var status string
			var leaseUntil int64
			if err := sp.db.QueryRow(`SELECT status, lease_until FROM kb_jobs WHERE object_id=? AND lane=?`,
				obj.ID, tc.lane).Scan(&status, &leaseUntil); err != nil {
				t.Fatal(err)
			}
			if status != kbJobDone || leaseUntil != 0 {
				t.Fatalf("finished job state=%q lease_until=%d, want done with released lease", status, leaseUntil)
			}
			if tc.lane == kbLaneProject {
				var projects int
				if err := sp.db.QueryRow(`SELECT COUNT(*) FROM kb_objects WHERE kind=? AND title=?`, kbKindProject, projectName).Scan(&projects); err != nil {
					t.Fatal(err)
				}
				if projects != 1 {
					t.Fatalf("expected one generated project, got %d", projects)
				}
			}
		})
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
	sp.kb.executor = &kbFakeExecutor{replies: []json.RawMessage{json.RawMessage(`{"summary":"x","importance":"P3","relevance":10,"points":[]}`)}}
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
