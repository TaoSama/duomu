package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unicode/utf8"
)

func TestKBProjectRefreshIgnoresUnrelatedTagChanges(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	const project = "auto-project-tag-fixture"
	seedAutoProject(t, sp, project, "Project fixture", kbEntityMeta{Dirty: true, Tags: []string{"own-tag"}})
	seedKBNode(t, sp, "unrelated-topic", kbKindTopic, "Unrelated topic")
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec("UPDATE kb_jobs SET status=? WHERE lane=?", kbJobFailed, kbLaneProjectRefresh); err != nil {
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: "unrelated-topic", Tags: []string{"unrelated-tag"}}); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&count); err != nil || count != 1 {
		t.Fatalf("unrelated tag changes produced %d refresh jobs, err = %v", count, err)
	}
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: project, Dirty: true, Tags: []string{"new-own-tag"}}); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE lane=? AND status=?", kbLaneProjectRefresh, kbJobPending).Scan(&count); err != nil || count != 1 {
		t.Fatalf("project evidence did not enqueue a refresh: %d, err = %v", count, err)
	}
}

func TestKBProjectRefreshPersistsValidationReasonAndAcceptsLongSummary(t *testing.T) {
	for _, tc := range []struct {
		name, kind, code, reply string
		limit                   int
	}{
		{name: "empty summary", kind: "short", code: kbJobErrorProjectSummary, reply: `{"summary":" ","goal":"fixture-private"}`},
		{name: "invalid fields", kind: "short", code: kbJobErrorProjectFields, reply: `{"summary":["fixture-private"]}`},
		{name: "oversized short summary", kind: "short", limit: 1500},
		{name: "oversized long summary", kind: "long", limit: 2500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, call := newKBTestEnv(t)
			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			fixtureKBProvider(sp)
			if res := call(http.MethodPost, "/api/super/kb/model", kbModelSelection{
				ProviderID: "fixture", Model: "summary",
			}); res.Code != http.StatusOK {
				t.Fatalf("model binding: %d %s", res.Code, res.Body)
			}
			const project = "auto-project-validation-fixture"
			seedAutoProject(t, sp, project, "Project fixture", kbEntityMeta{Dirty: true, ProjectKind: tc.kind})
			in := sp.kb.ingest
			sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
				if req.Lane != kbLaneProjectRefresh {
					t.Fatalf("unexpected lane %q", req.Lane)
				}
				if tc.limit == 0 {
					return json.RawMessage(tc.reply), nil
				}
				return json.Marshal(kbProjectRefreshResult{Summary: strings.Repeat("测", tc.limit+5), Kind: tc.kind})
			})
			if err := in.scheduleProjectRefresh(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			var state, diagnostic string
			if err := sp.db.QueryRow("SELECT status,last_error FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&state, &diagnostic); err != nil {
				t.Fatal(err)
			}
			if tc.code != "" {
				if state != kbJobPending || decodeKBJobDiagnostic(diagnostic).Code != tc.code || strings.Contains(diagnostic, "fixture-private") {
					t.Fatalf("backoff status = %q, diagnostic = %q", state, diagnostic)
				}
				res := call(http.MethodGet, "/api/super/kb/settings", nil)
				var got struct{ Generation kbGenerationStatus }
				if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Generation.Code != tc.code || strings.Contains(res.Body.String(), "fixture-private") {
					t.Fatalf("settings response = %d %s, err = %v", res.Code, res.Body, err)
				}
				if _, err := sp.db.Exec("UPDATE kb_jobs SET status=? WHERE lane=?", kbJobFailed, kbLaneProjectRefresh); err != nil {
					t.Fatal(err)
				}
				retry := call(http.MethodPost, "/api/super/kb/model/retry", nil)
				if retry.Code != http.StatusOK {
					t.Fatalf("retry response = %d %s", retry.Code, retry.Body)
				}
				var attempt int
				if err := sp.db.QueryRow("SELECT status,attempt,last_error FROM kb_jobs WHERE lane=?", kbLaneProjectRefresh).Scan(&state, &attempt, &diagnostic); err != nil || state != kbJobPending || attempt != 0 || diagnostic != "" {
					t.Fatalf("manual retry did not reset the failed attempt: status = %q, attempt = %d, diagnosis = %q, err = %v", state, attempt, diagnostic, err)
				}
				return
			}
			summary := call(http.MethodGet, "/api/kb/entries/"+project+"/summary", nil)
			var got struct{ Summary string }
			if err := json.Unmarshal(summary.Body.Bytes(), &got); err != nil || summary.Code != http.StatusOK ||
				state != kbJobDone || utf8.RuneCountInString(strings.TrimSpace(got.Summary)) != tc.limit || !strings.HasSuffix(strings.TrimSpace(got.Summary), "…") {
				t.Fatalf("persisted summary: status = %d, job = %q, runes = %d, err = %v", summary.Code, state, utf8.RuneCountInString(got.Summary), err)
			}
		})
	}
}

func TestKBProjectRefreshDoesNotStarveBehindFailedProjects(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest

	const failedCount = 20
	const totalProjects = 25
	ids := make([]string, totalProjects)
	for i := range totalProjects {
		id := fmt.Sprintf("auto-project-starve-%02d", i+1)
		ids[i] = id
		seedAutoProject(t, sp, id, fmt.Sprintf("Project %02d", i+1), kbEntityMeta{
			Dirty:     true,
			Relevance: 100 - i,
		})
	}

	// Mark the top 20 projects as terminally failed for their unchanged snapshot.
	for i := range failedCount {
		snap, err := in.projectRefreshSnapshotHash(sp.db, ids[i])
		if err != nil {
			t.Fatalf("snapshot %s: %v", ids[i], err)
		}
		if err := in.enqueueJob(kbLaneProjectRefresh, ids[i], snap); err != nil {
			t.Fatalf("enqueue %s: %v", ids[i], err)
		}
	}
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET status=?, attempt=?, last_error='exhausted' WHERE lane=?`,
		kbJobFailed, kbJobMaxAttempts, kbLaneProjectRefresh); err != nil {
		t.Fatal(err)
	}

	pendingIDs := func() []string {
		got, err := kbStringColumn(sp.db.Query(`SELECT object_id FROM kb_jobs WHERE lane=? AND status=? ORDER BY object_id`,
			kbLaneProjectRefresh, kbJobPending))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Round 1 scans the first kbProjectRefreshScanLimit (20) unchanged failed
	// projects and advances the cursor past them without stalling on the full set.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(); len(got) != 0 {
		t.Fatalf("round 1 pending = %v, want empty after scanning 20 terminal failures", got)
	}

	// Round 2 continues past the 20 terminal failures and enqueues exactly
	// kbProjectRefreshBatch (3) of the remaining projects, highest relevance first.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantRound2 := ids[failedCount : failedCount+kbProjectRefreshBatch]
	if got := pendingIDs(); !slices.Equal(got, wantRound2) {
		t.Fatalf("round 2 pending = %v, want %v", got, wantRound2)
	}

	// Round 3 enqueues the remaining 2 projects without re-enqueuing failed ones.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantRound3 := ids[failedCount:]
	if got := pendingIDs(); !slices.Equal(got, wantRound3) {
		t.Fatalf("round 3 pending = %v, want %v", got, wantRound3)
	}

	// Round 4: no more dirty projects have changed snapshots -> zero new jobs.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(); !slices.Equal(got, wantRound3) {
		t.Fatalf("round 4 pending = %v, want %v", got, wantRound3)
	}

	// Once a failed project receives new evidence, its snapshot changes and it
	// gets scheduled again when the cursor wraps around.
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{
		ObjectID:  ids[0],
		Dirty:     true,
		Relevance: 100,
		Tags:      []string{"new-evidence"},
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := in.scheduleProjectRefresh(); err != nil {
			t.Fatal(err)
		}
	}
	wantAfterEvidence := append([]string{ids[0]}, wantRound3...)
	if got := pendingIDs(); !slices.Equal(got, wantAfterEvidence) {
		t.Fatalf("after new evidence pending = %v, want %v", got, wantAfterEvidence)
	}
}

func TestKBProjectRefreshBoundedScanAtScale(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest

	const failedCount = 1000
	const healthyCount = kbProjectRefreshBatch + 2
	const total = failedCount + healthyCount
	now := sp.kb.clock().Unix()

	ids := make([]string, total)
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var failedSnap string
	for i := range total {
		id := fmt.Sprintf("auto-project-scale-%04d", i+1)
		ids[i] = id
		rel := 10000 - i
		title := "Scale failed"
		if i >= failedCount {
			title = fmt.Sprintf("Scale healthy %04d", i+1)
		}
		if _, err := tx.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,revision,updated_at)
			VALUES(?,?,?,?,'active',1,?)`, id, kbKindProject, "projects/"+kbSafeID(id)+"/summary.md", title, now); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO kb_entity_meta(object_id,project_kind,project_status,relevance,dirty,updated_at)
			VALUES(?,'short','active',?,1,?)`, id, rel, now); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if i < failedCount {
			if failedSnap == "" {
				failedSnap, err = in.projectRefreshSnapshotHash(tx, id)
				if err != nil {
					tx.Rollback()
					t.Fatalf("snapshot %s: %v", id, err)
				}
			}
			if _, err := tx.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,attempt,input_hash,last_error,created_at,updated_at)
				VALUES(?,?,?,?,?,?,?,'exhausted',?,?)`,
				fmt.Sprintf("job-scale-%04d", i+1), kbLaneProjectRefresh, id,
				fmt.Sprintf("%s:%s:%s", kbLaneProjectRefresh, id, failedSnap),
				kbJobFailed, kbJobMaxAttempts, failedSnap, now, now); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	pendingIDs := func() []string {
		got, err := kbStringColumn(sp.db.Query(`SELECT object_id FROM kb_jobs WHERE lane=? AND status=? ORDER BY object_id`,
			kbLaneProjectRefresh, kbJobPending))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// Each tick must scan at most kbProjectRefreshScanLimit (20) candidates along
	// the sort order rather than all 1,000 unchanged failed projects.
	ticksToReachHealthy := failedCount / kbProjectRefreshScanLimit
	for tick := 1; tick <= ticksToReachHealthy; tick++ {
		if err := in.scheduleProjectRefresh(); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		wantCursor := ids[tick*kbProjectRefreshScanLimit-1]
		if got := in.refreshCursor.objectID; got != wantCursor {
			t.Fatalf("tick %d cursor = %q, want %q", tick, got, wantCursor)
		}
		if got := pendingIDs(); len(got) != 0 {
			t.Fatalf("tick %d pending = %v, want empty", tick, got)
		}
	}

	// Next tick passes all 1,000 terminal failures and respects the batch cap of 3.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantBatch1 := ids[failedCount : failedCount+kbProjectRefreshBatch]
	if got := pendingIDs(); !slices.Equal(got, wantBatch1) {
		t.Fatalf("first healthy tick pending = %v, want %v", got, wantBatch1)
	}

	// Following tick schedules the remaining 2 healthy projects and wraps back to the top.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantAllHealthy := ids[failedCount:]
	if got := pendingIDs(); !slices.Equal(got, wantAllHealthy) {
		t.Fatalf("second healthy tick pending = %v, want %v", got, wantAllHealthy)
	}
	wantWrappedCursor := ids[kbProjectRefreshScanLimit-(healthyCount-kbProjectRefreshBatch)-1]
	if got := in.refreshCursor.objectID; got != wantWrappedCursor {
		t.Fatalf("wrapped cursor = %q, want %q", got, wantWrappedCursor)
	}

	// Simulate restart: a fresh kbIngest has an empty cursor and starts from the top.
	restarted := &kbIngest{engine: sp.kb}
	if err := restarted.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if got := restarted.refreshCursor.objectID; got != ids[kbProjectRefreshScanLimit-1] {
		t.Fatalf("restarted tick 1 cursor = %q, want %q", got, ids[kbProjectRefreshScanLimit-1])
	}
}

func TestKBProjectRefreshSkipsUnreadableProjectAndContinuesScheduling(t *testing.T) {
	t.Run("bad_project_after_20_skipped_healthy_and_topics_scheduled", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		in := sp.kb.ingest

		const failedCount = 20
		const total = failedCount + 3 // 20 failed, 1 unreadable at #21, 2 healthy at #22-#23
		ids := make([]string, total)
		for i := range total {
			id := fmt.Sprintf("auto-project-bad-%02d", i+1)
			ids[i] = id
			seedAutoProject(t, sp, id, fmt.Sprintf("BadCheck %02d", i+1), kbEntityMeta{
				Dirty:     true,
				Relevance: 100 - i,
			})
		}
		for i := range failedCount {
			snap, err := in.projectRefreshSnapshotHash(sp.db, ids[i])
			if err != nil {
				t.Fatalf("snapshot %s: %v", ids[i], err)
			}
			if err := in.enqueueJob(kbLaneProjectRefresh, ids[i], snap); err != nil {
				t.Fatalf("enqueue %s: %v", ids[i], err)
			}
		}
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET status=?, attempt=?, last_error='exhausted' WHERE lane=?`,
			kbJobFailed, kbJobMaxAttempts, kbLaneProjectRefresh); err != nil {
			t.Fatal(err)
		}

		// Corrupt project #21 by turning its summary.md path into a directory.
		badID := ids[failedCount]
		badPath := sp.kb.store.path(summaryPathFor(&kbObject{ID: badID, Kind: kbKindProject}))
		if err := os.Remove(badPath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(badPath, 0o700); err != nil {
			t.Fatal(err)
		}

		// Seed a pending topic merge to verify scheduleGeneration still reaches
		// downstream topic scheduling on the same tick that skips the bad project.
		seedKBNode(t, sp, "chat-bad-check", kbKindChat, "Chat")
		seedKBNode(t, sp, "topic-bad-check", kbKindTopic, "Topic")
		now := sp.kb.clock().Unix()
		if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
			VALUES(?,'[]','fact','pending point 1','','','chat',?,'2027-01-02',?),(?,'[]','fact','pending point 2','','','chat',?,'2027-01-02',?)`,
			"topic-bad-check", "chat-bad-check", now, "topic-bad-check", "chat-bad-check", now); err != nil {
			t.Fatal(err)
		}

		// Tick 1 scans the first 20 failed projects; tick 2 hits the bad project at #21,
		// logs and skips it, schedules the healthy projects #22-#23 behind it, and still
		// runs downstream topic merge scheduling.
		if err := in.scheduleProjectRefresh(); err != nil {
			t.Fatalf("tick 1 scheduleProjectRefresh: %v", err)
		}
		if err := in.scheduleGeneration(); err != nil {
			t.Fatalf("tick 2 scheduleGeneration: %v", err)
		}

		pendingProjects, err := kbStringColumn(sp.db.Query(`SELECT object_id FROM kb_jobs WHERE lane=? AND status=? ORDER BY object_id`,
			kbLaneProjectRefresh, kbJobPending))
		if err != nil {
			t.Fatal(err)
		}
		wantHealthy := ids[failedCount+1:]
		if !slices.Equal(pendingProjects, wantHealthy) {
			t.Fatalf("pending projects = %v, want %v (bad project %s must be skipped)", pendingProjects, wantHealthy, badID)
		}

		var topicMergeJobs int
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id=? AND status=?`,
			kbLaneTopicMerge, "topic-bad-check", kbJobPending).Scan(&topicMergeJobs); err != nil || topicMergeJobs != 1 {
			t.Fatalf("downstream topic merge jobs = %d, want 1 (err=%v)", topicMergeJobs, err)
		}
	})

	t.Run("global_storage_error_still_returned", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		in := sp.kb.ingest

		if err := sp.db.Close(); err != nil {
			t.Fatal(err)
		}
		if err := in.scheduleProjectRefresh(); err == nil {
			t.Fatal("scheduleProjectRefresh returned nil on closed database, want error")
		}
	})

	t.Run("disk_eio_shared_path_and_unreadable_root_not_skipped", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		in := sp.kb.ingest

		const projID = "auto-project-scope-check"
		seedAutoProject(t, sp, projID, "Scope Check", kbEntityMeta{Dirty: true, Relevance: 100})
		ownPath := sp.kb.store.path(summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject}))

		// Own project missing / directory errors are local while shared projects/ exists.
		for _, localErr := range []error{os.ErrNotExist, syscall.EISDIR} {
			pe := &os.PathError{Op: "read", Path: ownPath, Err: localErr}
			if !isKBProjectRefreshLocalError(sp.kb.store, projID, pe) {
				t.Fatalf("expected %v on own project file to be treated as local", localErr)
			}
		}

		// Permission errors (including on the project's own file) and disk I/O
		// errors (EIO) must NOT be skipped.
		for _, nonLocalErr := range []error{os.ErrPermission, syscall.EIO} {
			pe := &os.PathError{Op: "read", Path: ownPath, Err: nonLocalErr}
			if isKBProjectRefreshLocalError(sp.kb.store, projID, pe) {
				t.Fatalf("%v must not be treated as a single-project local error", nonLocalErr)
			}
		}

		// An unreadable shared/linked chat summary must NOT be skipped as a single-project error.
		seedKBNode(t, sp, "chat-shared-bad", kbKindChat, "Shared Chat")
		now := sp.kb.clock().Unix()
		if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`, projID, "chat-shared-bad", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, "", now); err != nil {
			t.Fatal(err)
		}
		var chatObj kbObject
		if err := sp.db.QueryRow(`SELECT object_id,kind,path,title FROM kb_objects WHERE object_id='chat-shared-bad'`).
			Scan(&chatObj.ID, &chatObj.Kind, &chatObj.Path, &chatObj.Title); err != nil {
			t.Fatal(err)
		}
		chatSumPath := sp.kb.store.path(summaryPathFor(&chatObj))
		_ = os.Remove(chatSumPath)
		if err := os.MkdirAll(chatSumPath, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := in.scheduleProjectRefresh(); err == nil {
			t.Fatal("scheduleProjectRefresh skipped unreadable shared chat summary, want error")
		}
		if err := os.RemoveAll(chatSumPath); err != nil {
			t.Fatal(err)
		}

		// Mode 0400 on archive root or mode 0000 on shared projects/ must NOT be skipped.
		if os.Geteuid() != 0 {
			projectsDir := sp.kb.store.path("projects")
			if err := os.Chmod(sp.kb.store.root, 0o400); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = os.Chmod(sp.kb.store.root, 0o700)
				_ = os.Chmod(projectsDir, 0o700)
			})
			if err := in.scheduleProjectRefresh(); err == nil {
				t.Fatal("scheduleProjectRefresh skipped mode-0400 archive root, want error")
			}
			if err := os.Chmod(sp.kb.store.root, 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.Chmod(projectsDir, 0o000); err != nil {
				t.Fatal(err)
			}
			if err := in.scheduleProjectRefresh(); err == nil {
				t.Fatal("scheduleProjectRefresh skipped mode-0000 shared projects dir, want error")
			}
			if err := os.Chmod(projectsDir, 0o700); err != nil {
				t.Fatal(err)
			}
		}

		// A missing shared parent folder (projects/) must NOT be treated as a
		// single-project missing-file error.
		if err := os.RemoveAll(sp.kb.store.path("projects")); err != nil {
			t.Fatal(err)
		}
		if isKBProjectRefreshLocalError(sp.kb.store, projID, &os.PathError{Op: "open", Path: ownPath, Err: os.ErrNotExist}) {
			t.Fatal("missing shared projects/ parent folder must not be skipped as a local project error")
		}
	})
}

func TestKBProjectRefreshLogsBadProjectOnceUntilErrorChangesOrRecovers(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest

	const badID = "auto-project-log-dedup"
	seedAutoProject(t, sp, badID, "Log Dedup", kbEntityMeta{Dirty: true, Relevance: 100})
	badPath := sp.kb.store.path(summaryPathFor(&kbObject{ID: badID, Kind: kbKindProject}))
	if err := os.Remove(badPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badPath, 0o700); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	logCount := func() int {
		return strings.Count(buf.String(), "knowledge-base: project refresh snapshot "+badID+":")
	}

	// Pass 1 logs once; pass 2 with the same error does not repeat the log.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if got := logCount(); got != 1 {
		t.Fatalf("after pass 1 log count = %d, want 1", got)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if got := logCount(); got != 1 {
		t.Fatalf("after pass 2 (same error) log count = %d, want 1", got)
	}

	// Recovery clears the dedup entry; breaking again logs once more.
	if err := os.RemoveAll(badPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, []byte("# recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatalf("recovery pass: %v", err)
	}
	if _, err := sp.db.Exec(`DELETE FROM kb_jobs WHERE lane=? AND object_id=?`, kbLaneProjectRefresh, badID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(badPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatalf("post-recovery break pass: %v", err)
	}
	if got := logCount(); got != 2 {
		t.Fatalf("after recovery and new break log count = %d, want 2", got)
	}

	// Deleting a logged bad project must prune its entry from refreshLoggedErr
	// once a full pass completes.
	if _, err := sp.db.Exec(`DELETE FROM kb_objects WHERE object_id=?`, badID); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatalf("post-delete pass: %v", err)
	}
	if len(in.refreshLoggedErr) != 0 {
		t.Fatalf("deleted project remained in refreshLoggedErr: %v", in.refreshLoggedErr)
	}
}

func TestKBProjectRefreshFailingJobsBackOffWhileLaterProjectsRun(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest

	const total = kbProjectRefreshBatch + 2
	ids := make([]string, total)
	names := make([]string, total)
	for i := range total {
		id := fmt.Sprintf("auto-project-backoff-%02d", i+1)
		name := fmt.Sprintf("Backoff %02d", i+1)
		ids[i] = id
		names[i] = name
		seedAutoProject(t, sp, id, name, kbEntityMeta{
			Dirty:     true,
			Relevance: 100 - i,
		})
	}
	var callsMu sync.Mutex
	calls := map[string]int{}
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneProjectRefresh {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		for _, name := range names {
			if strings.Contains(req.User, name) {
				callsMu.Lock()
				calls[name]++
				callsMu.Unlock()
				break
			}
		}
		if strings.Contains(req.User, "Backoff 01") || strings.Contains(req.User, "Backoff 02") || strings.Contains(req.User, "Backoff 03") {
			return nil, errors.New("upstream 503")
		}
		return json.Marshal(kbProjectRefreshResult{Summary: "ok summary", Kind: "short"})
	})

	// Round 1 schedules only kbProjectRefreshBatch (3) projects and fails them into backoff.
	roundStart := sp.kb.clock().Unix()
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids[:kbProjectRefreshBatch] {
		var status string
		var attempt int
		var nextRunAt int64
		if err := sp.db.QueryRow(`SELECT status, attempt, next_run_at FROM kb_jobs WHERE lane=? AND object_id=?`,
			kbLaneProjectRefresh, id).Scan(&status, &attempt, &nextRunAt); err != nil {
			t.Fatalf("job %s: %v", id, err)
		}
		if status != kbJobPending || attempt != 1 || nextRunAt <= roundStart {
			t.Fatalf("failed job %s did not back off into future: status=%q attempt=%d next_run_at=%d roundStart=%d",
				id, status, attempt, nextRunAt, roundStart)
		}
		callsMu.Lock()
		n := calls[names[i]]
		callsMu.Unlock()
		if n != 1 {
			t.Fatalf("round 1 calls[%s] = %d, want 1", names[i], n)
		}
	}

	// Round 2 schedules the remaining 2 projects while the first 3 are backing off,
	// and runs them to completion without re-running or re-enqueuing the backing-off ones.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids[:kbProjectRefreshBatch] {
		callsMu.Lock()
		n := calls[names[i]]
		callsMu.Unlock()
		if n != 1 {
			t.Fatalf("backing-off project %s (%s) reran in round 2: calls=%d, want 1", id, names[i], n)
		}
	}
	for _, id := range ids[kbProjectRefreshBatch:] {
		var status string
		if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE lane=? AND object_id=?`,
			kbLaneProjectRefresh, id).Scan(&status); err != nil || status != kbJobDone {
			t.Fatalf("later project %s did not complete: status=%q err=%v", id, status, err)
		}
	}
	var totalJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneProjectRefresh).Scan(&totalJobs); err != nil || totalJobs != total {
		t.Fatalf("total refresh jobs = %d, want %d (err=%v)", totalJobs, total, err)
	}
}

func TestKBProjectRefreshOmitsUnrecordedChatSourceState(t *testing.T) {
	sp := kbB3TestSuper(t)
	in := sp.kb.ingest
	db := sp.kb.db

	const project = "auto-project-state-fixture"
	const chatID = "chat-pr-482"
	seedAutoProject(t, sp, project, "State Fixture", kbEntityMeta{ProjectStatus: "active"})
	seedKBNode(t, sp, chatID, kbKindChat, "pull/482")
	seedKBLink(t, sp, project, chatID, kbDerivedLinkRelation)
	chatObj, err := (&kbObjectStore{db: db}).get(chatID)
	if err != nil {
		t.Fatalf("get chat: %v", err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(chatObj), "PR #482 已合并，评审意见全部解决。"); err != nil {
		t.Fatalf("write summary: %v", err)
	}
	if _, err := db.Exec(`UPDATE kb_objects SET output_hash='h1' WHERE object_id=?`, chatID); err != nil {
		t.Fatalf("mark summary usable: %v", err)
	}

	payload, err := in.buildProjectRefreshInput(db, project)
	if err != nil {
		t.Fatalf("buildProjectRefreshInput: %v", err)
	}
	if len(payload.Input.Chats) != 1 {
		t.Fatalf("chats = %+v, want 1 chat", payload.Input.Chats)
	}
	if got := payload.Input.Chats[0]; got.State != "" || got.StateAt != "" {
		t.Fatalf("linked chat fabricated origin state: %+v", got)
	}
	rendered, err := RenderKBProjectInput(payload.Input)
	if err != nil {
		t.Fatalf("RenderKBProjectInput: %v", err)
	}
	if !strings.Contains(rendered, "PR #482 已合并") {
		t.Fatalf("rendered input missing chat summary:\n%s", rendered)
	}
	if strings.Contains(rendered, "来源状态（由出处记录的事实）：进行中") {
		t.Fatalf("rendered input must not fabricate open source state:\n%s", rendered)
	}
}
