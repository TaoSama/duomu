package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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

	// Round 1: must skip the 20 unchanged failed projects and enqueue exactly
	// kbProjectRefreshBatch (3) of the remaining projects, highest relevance first.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantRound1 := ids[failedCount : failedCount+kbProjectRefreshBatch]
	if got := pendingIDs(); !slices.Equal(got, wantRound1) {
		t.Fatalf("round 1 pending = %v, want %v", got, wantRound1)
	}

	// Round 2: enqueues the remaining 2 projects without re-enqueuing failed ones.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantRound2 := ids[failedCount:]
	if got := pendingIDs(); !slices.Equal(got, wantRound2) {
		t.Fatalf("round 2 pending = %v, want %v", got, wantRound2)
	}

	// Round 3: no more dirty projects have changed snapshots -> zero new jobs.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if got := pendingIDs(); !slices.Equal(got, wantRound2) {
		t.Fatalf("round 3 pending = %v, want %v", got, wantRound2)
	}

	// Once a failed project receives new evidence, its snapshot changes and it
	// gets scheduled again.
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{
		ObjectID:  ids[0],
		Dirty:     true,
		Relevance: 100,
		Tags:      []string{"new-evidence"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	wantAfterEvidence := append([]string{ids[0]}, wantRound2...)
	if got := pendingIDs(); !slices.Equal(got, wantAfterEvidence) {
		t.Fatalf("after new evidence pending = %v, want %v", got, wantAfterEvidence)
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
	for i := range total {
		id := fmt.Sprintf("auto-project-backoff-%02d", i+1)
		ids[i] = id
		seedAutoProject(t, sp, id, fmt.Sprintf("Backoff %02d", i+1), kbEntityMeta{
			Dirty:     true,
			Relevance: 100 - i,
		})
	}
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneProjectRefresh {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		if strings.Contains(req.User, "Backoff 01") || strings.Contains(req.User, "Backoff 02") || strings.Contains(req.User, "Backoff 03") {
			return nil, errors.New("upstream 503")
		}
		return json.Marshal(kbProjectRefreshResult{Summary: "ok summary", Kind: "short"})
	})

	// Round 1 schedules only kbProjectRefreshBatch (3) projects and fails them into backoff.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:kbProjectRefreshBatch] {
		var status string
		var attempt int
		var nextRunAt int64
		if err := sp.db.QueryRow(`SELECT status, attempt, next_run_at FROM kb_jobs WHERE lane=? AND object_id=?`,
			kbLaneProjectRefresh, id).Scan(&status, &attempt, &nextRunAt); err != nil {
			t.Fatalf("job %s: %v", id, err)
		}
		if status != kbJobPending || attempt != 1 || nextRunAt <= 0 {
			t.Fatalf("failed job %s did not back off: status=%q attempt=%d next_run_at=%d", id, status, attempt, nextRunAt)
		}
	}

	// Round 2 schedules the remaining 2 projects while the first 3 are backing off,
	// and runs them to completion without re-enqueuing the backing-off ones.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(t.Context(), 10); err != nil {
		t.Fatal(err)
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
