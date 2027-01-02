package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestKBCompressBacklogDrainsBeforeDownstream(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "live"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			testKBCompressBacklog(t, legacy, false)
		})
	}
}

func TestKBCompressBacklogSkippedUnblocksProjectRefresh(t *testing.T) {
	t.Run("live", func(t *testing.T) { testKBCompressBacklog(t, false, true) })
	t.Run("legacy", func(t *testing.T) { testKBCompressBacklog(t, true, true) })
}

func testKBCompressBacklog(t *testing.T, legacy, skip bool) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	// Drive ticks explicitly so the test controls when downstream jobs can run.
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()
	ev := kbEvent{Source: "ext:larkx", Ref: "backlog", ChatKind: "dm"}
	for i := 1; i <= 3; i++ {
		ev.MsgID = fmt.Sprintf("m%d", i)
		ev.Text = fmt.Sprintf("message-%d %s", i, strings.Repeat("x", kbJobInputMaxBytes/2))
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	id := kbObjectIDFor(ev)
	future := time.Now().Add(kbCompressQuietWindow + time.Minute)
	sp.kb.clock = func() time.Time { return future }
	var prompts []string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneCompress {
			t.Fatalf("premature downstream call: %s", req.Lane)
		}
		prompts = append(prompts, req.User)
		if len(prompts) == 2 {
			return nil, errors.New("temporary compression failure")
		}
		n := len(prompts)
		if n > 2 {
			n--
		}
		return json.RawMessage(fmt.Sprintf(`{"summary":"summary-%d","importance":"P2","relevance":50,"points":[]}`, n)), nil
	})
	checkJobs := func(status string, downstream int) {
		t.Helper()
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		var compress, other int
		err := sp.db.QueryRow(`SELECT count(*) FILTER (WHERE lane='compress' AND status=?),
			count(*) FILTER (WHERE lane IN ('topic','project')) FROM kb_jobs WHERE object_id=?`,
			status, id).Scan(&compress, &other)
		if err != nil {
			t.Fatal(err)
		}
		if compress != 1 || other != downstream {
			t.Fatalf("want one %s compress job and %d downstream jobs, got %d and %d", status, downstream, compress, other)
		}
	}
	run := func() {
		t.Helper()
		if err := in.runDueJobs(ctx, 10); err != nil {
			t.Fatal(err)
		}
	}
	checkCursor := func(n int) {
		t.Helper()
		meta, err := loadKBEntityMeta(sp.db, id)
		if err != nil {
			t.Fatal(err)
		}
		if suffix := fmt.Sprintf(":m%d", n); !strings.HasSuffix(meta.CoveredEventID, suffix) {
			t.Fatalf("covered event = %q, want suffix %q", meta.CoveredEventID, suffix)
		}
	}
	checkJobs(kbJobPending, 0)
	run()
	checkCursor(1)
	if legacy {
		// Recreate the old persisted state (pre-single-pass), including downstream
		// jobs scheduled against the partial summary, then exercise the schema migration.
		sp.kb.settings.LegacyExtract = true
		if _, err := sp.db.Exec(`UPDATE kb_entity_meta SET distill_mark='', distill_at=0 WHERE object_id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET status='done' WHERE object_id=?`, id); err != nil {
			t.Fatal(err)
		}
		checkJobs(kbJobDone, 2)
		sp.kb.settings.LegacyExtract = false
		if _, err := sp.db.Exec(`ALTER TABLE kb_entity_meta DROP COLUMN compress_partial`); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`UPDATE kv SET v='9' WHERE k=?`, kbSchemaKey); err != nil {
			t.Fatal(err)
		}
		if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
			t.Fatal(err)
		}
	}
	project := &kbObject{ID: "backlog-project", Kind: kbKindProject, Status: kbObjectActive,
		Path: "projects/backlog-project/profile.md", Title: "Backlog"}
	if err := (&kbObjectStore{db: sp.db}).upsert(project); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,updated_at) VALUES(?,?,?,?)`, project.ID, id, kbDerivedLinkRelation, future.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,dirty) VALUES(?,1)`, project.ID); err != nil {
		t.Fatal(err)
	}
	checkJobs(kbJobPending, 0)
	var refreshJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id=?`, project.ID).Scan(&refreshJobs); err != nil {
		t.Fatal(err)
	}
	if refreshJobs != 0 {
		t.Fatal("project refresh scheduled against an incomplete summary")
	}
	if _, err := in.buildProjectRefreshInput(sp.db, project.ID); !errors.Is(err, errKBProjectCompressPending) {
		t.Fatalf("project refresh read an incomplete summary: %v", err)
	}
	if skip {
		allowed := sp.kb.currentRules()
		excluded := allowed
		excluded.Overrides = []kbOverride{{Source: ev.Source, Ref: ev.Ref, Mode: "skip"}}
		saved, err := sp.kb.saveRules(excluded)
		if err != nil {
			t.Fatal(err)
		}
		run()
		checkCursor(1)
		checkJobs(kbJobSkipped, 0)
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id=? AND lane=? AND status=?`,
			project.ID, kbLaneProjectRefresh, kbJobPending).Scan(&refreshJobs); err != nil || refreshJobs != 1 {
			t.Fatalf("project refresh after skipped compress = %d, %v; want one pending job", refreshJobs, err)
		}
		sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
			if req.Lane != kbLaneProjectRefresh {
				t.Fatalf("unexpected model lane after skip: %s", req.Lane)
			}
			return json.RawMessage(`{"summary":"Project refreshed","one_line":"Project refreshed"}`), nil
		})
		run()
		meta, err := loadKBEntityMeta(sp.db, project.ID)
		if err != nil || meta.Dirty || meta.OneLine != "Project refreshed" {
			t.Fatalf("refresh did not finish after skipped compress: %+v, %v", meta, err)
		}
		allowed.Version = saved.Version
		if _, err := sp.kb.saveRules(allowed); err != nil {
			t.Fatal(err)
		}
		checkJobs(kbJobPending, 0)
		if _, err := in.buildProjectRefreshInput(sp.db, project.ID); !errors.Is(err, errKBProjectCompressPending) {
			t.Fatalf("project refresh must wait when rules rearm compression: %v", err)
		}
		return
	}
	// Simulate a project refresh already pending when compression began.
	if err := in.enqueueJob(kbLaneProjectRefresh, project.ID, "old-snapshot"); err != nil {
		t.Fatal(err)
	}
	run()
	checkCursor(1) // a failed batch advances neither cursor nor downstream lanes
	checkJobs(kbJobPending, 0)
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=0 WHERE object_id=?`, id); err != nil {
		t.Fatal(err)
	}
	run()
	checkCursor(2)
	checkJobs(kbJobPending, 0)
	run()
	checkCursor(3)
	checkJobs(kbJobDone, 1)
	refresh, err := in.buildProjectRefreshInput(sp.db, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(refresh.Input.Chats) != 1 || refresh.Input.Chats[0].Summary != "summary-3" {
		t.Fatalf("project refresh did not get the final chat summary: %+v", refresh.Input.Chats)
	}
	want := []int{1, 2, 2, 3}
	if len(prompts) != len(want) {
		t.Fatalf("got %d compress calls, want %d", len(prompts), len(want))
	}
	for i, message := range want {
		for n := 1; n <= 3; n++ {
			if strings.Contains(prompts[i], fmt.Sprintf("message-%d", n)) != (n == message) {
				t.Fatalf("compress call %d should include only message %d", i+1, message)
			}
		}
		if message > 1 && !strings.Contains(prompts[i], fmt.Sprintf("summary-%d", message-1)) {
			t.Fatalf("compress call %d missing previous summary", i+1)
		}
	}
}
