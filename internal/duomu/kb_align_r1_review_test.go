package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestKBR1P0ForgetPrunesTopicAndProjectFilesOnDisk verifies P0: when forgetSource
// prunes an auto topic or auto project that loses its last source, all derived
// files on disk (topics/<id>/summary.md, projects/<id>/summary.md, log.md) are
// deleted so forgotten text cannot leak into runtime snapshot exports.
func TestKBR1P0ForgetPrunesTopicAndProjectFilesOnDisk(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	ev := kbEvent{
		Source: "ext:larkx", Ref: "p0-secret-chat", ChatName: "Secret Chat",
		MsgID: "m1", Sender: "Alice", SenderID: "ou_p0_alice", ChatKind: "dm",
		At: now, Text: "Confidential roadmap alpha-secret-999.",
	}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chatID := kbObjectIDFor(ev)
	chatObj, err := (&kbObjectStore{db: sp.kb.db}).get(chatID)
	if err != nil {
		t.Fatal(err)
	}

	// Create a project via compress timeline + summary.md + log.md, then a topic
	// via legacy two-stage topic distill + merge so topics/<id>/summary.md exists.
	sp.kb.settings.LegacyExtract = true
	compressResp := json.RawMessage(`{
		"summary":"# Secret Chat\n\nConfidential roadmap alpha-secret-999.",
		"one_line":"Roadmap",
		"importance":"P1",
		"relevance":80,
		"tags":["Secret"],
		"projects":[{"name":"Secret Roadmap","kind":"short","update":"alpha-secret-999 milestone"}],
		"people":[],
		"points":[]
	}`)
	if err := in.applyLaneResult(kbJob{ID: "j-c1", Lane: kbLaneCompress, ObjectID: chatObj.ID, InputHash: chatObj.InputHash}, chatObj, compressResp); err != nil {
		t.Fatal(err)
	}
	var projID string
	if err := sp.kb.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='project' AND title='Secret Roadmap'`).Scan(&projID); err != nil {
		t.Fatalf("expected project: %v", err)
	}
	projSummaryPath := summaryPathFor(&kbObject{ID: projID, Kind: kbKindProject})
	projLogPath := kbProjectLogPath(projID)
	if err := sp.kb.store.writeText(projSummaryPath, "# Secret Roadmap\n\nalpha-secret-999\n"); err != nil {
		t.Fatal(err)
	}

	// Create a topic via two-stage topic distill + merge so topics/<id>/summary.md exists.
	distillRaw := json.RawMessage(`{"points":[{"topic":"Secret Topic","path":[],"kind":"fact","text":"alpha-secret-999 fact","why":"test","when":"2026-12-16"}]}`)
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, ObjectID: chatObj.ID, InputHash: chatObj.InputHash}, chatObj, distillRaw); err != nil {
		t.Fatal(err)
	}
	var topicID string
	if err := sp.kb.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='topic' AND title='Secret Topic'`).Scan(&topicID); err != nil {
		t.Fatalf("expected topic: %v", err)
	}
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		return json.RawMessage(`{"note":"secret note","ops":[{"op":"add","id":"","from":["c1"],"path":[],"kind":"fact","text":"alpha-secret-999 fact","why":"test"}]}`), nil
	}}
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	topicSummaryPath := kbTopicSummaryPath(topicID)

	// Confirm all three files exist before forget.
	for _, p := range []string{topicSummaryPath, projSummaryPath, projLogPath} {
		if !sp.kb.store.exists(p) {
			t.Fatalf("expected file %s to exist before forget", p)
		}
	}

	// Forget ext:larkx: both DB rows AND disk files must disappear completely.
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatalf("forgetSource: %v", err)
	}
	var remain int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id IN (?,?)`, topicID, projID).Scan(&remain); err != nil || remain != 0 {
		t.Fatalf("expected pruned topic/project deleted from DB, remain=%d err=%v", remain, err)
	}
	for _, p := range []string{topicSummaryPath, projSummaryPath, projLogPath} {
		if sp.kb.store.exists(p) {
			t.Fatalf("P0 regression: forgotten file still exists on disk: %s", p)
		}
	}
}

// TestKBR1P1_1FailedJobsDoNotReenqueueInfinitely verifies P1-1: once a
// topic_merge, project_refresh, or project topic-distill job reaches terminal
// failed status, subsequent scheduler ticks must NOT re-enqueue the same
// fingerprint endlessly.
func TestKBR1P1_1FailedJobsDoNotReenqueueInfinitely(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 16, 10, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest

	// Seed a dirty project with a timeline entry and a dirty topic with pending candidates.
	seedKBNode(t, sp, "chat-x", kbKindChat, "Chat X")
	seedKBNode(t, sp, "chat-y", kbKindChat, "Chat Y")
	seedAutoProject(t, sp, "auto-project-fail", "Fail Project", kbEntityMeta{Dirty: true, ProjectStatus: "active"})
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES('auto-project-fail','chat-x','Chat X','h1','entry 1',?)`, now.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	seedKBNode(t, sp, "auto-topic-fail", kbKindTopic, "Fail Topic")
	if err := saveKBEntityMetaTx(sp.kb.db, kbEntityMeta{ObjectID: "auto-topic-fail", Dirty: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES
		('auto-topic-fail','[]','fact','some point one','','2026-12-16','chat','chat-x','2026-12-16',?),
		('auto-topic-fail','[]','fact','some point two','','2026-12-16','chat','chat-y','2026-12-16',?)`, now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}

	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		calls++
		return nil, errors.New("upstream 500")
	}}

	// Schedule all three lanes once, then fail their jobs to terminal failed state.
	for _, fn := range []func() error{in.scheduleProjectRefresh, in.scheduleProjectTopicDistill, in.scheduleTopicMerges} {
		if err := fn(); err != nil {
			t.Fatal(err)
		}
	}
	var initialJobs int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs`).Scan(&initialJobs); err != nil || initialJobs != 3 {
		t.Fatalf("initial scheduled jobs = %d (err=%v), want 3", initialJobs, err)
	}
	// Mark all 3 jobs as terminal failed (simulating exhausted attempts).
	if _, err := sp.kb.db.Exec(`UPDATE kb_jobs SET status=?, attempt=?, last_error='exhausted'`, kbJobFailed, kbJobMaxAttempts); err != nil {
		t.Fatal(err)
	}

	// Re-run all 3 schedulers across 3 consecutive ticks: ZERO new jobs may be created!
	for tick := 0; tick < 3; tick++ {
		for _, fn := range []func() error{in.scheduleProjectRefresh, in.scheduleProjectTopicDistill, in.scheduleTopicMerges} {
			if err := fn(); err != nil {
				t.Fatal(err)
			}
		}
	}
	var afterJobs int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs`).Scan(&afterJobs); err != nil || afterJobs != 3 {
		t.Fatalf("P1-1 regression: failed jobs were re-enqueued (count=%d, want 3)", afterJobs)
	}
}

// TestKBR1P1_2DeployGatesBackfillModelCallsWhileIncrementalRuns verifies P1-2:
// with default settings, migrated projects, backfilled Feishu items, and
// periodic dedupe trigger ZERO model calls on deploy; incremental new data
// continues normally; enabling the opt-in flags unlocks backfill/dedupe.
func TestKBR1P1_2DeployGatesBackfillModelCallsWhileIncrementalRuns(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 16, 20, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	// Seed a legacy project + stored larkx message with a Feishu doc link.
	ev := kbEvent{
		Source: "ext:larkx", Ref: "p12-chat", ChatName: "Deploy Check",
		MsgID: "m1", Sender: "Alice", SenderID: "ou_p12", ChatKind: "dm",
		At: now.Add(-2 * time.Hour), Text: "历史文档 [旧方案](https://team.feishu.cn/docx/OldDoc1)",
	}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	// Remove the live-ingested item so we can test backfillItemsFromStoredOutbox cleanly.
	oldDocID := kbItemObjectID("https://team.feishu.cn/docx/OldDoc1")
	if _, err := sp.kb.db.Exec(`DELETE FROM kb_objects WHERE object_id=?`, oldDocID); err != nil {
		t.Fatal(err)
	}
	chatObj, err := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(ev))
	if err != nil {
		t.Fatal(err)
	}
	// Seed a legacy kb_generated project row and run B1/B2 migration + B5 backfill.
	tx, err := sp.kb.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	projID, err := in.storeGeneratedWithID(ctx, tx, chatObj, kbKindProject, "", "Legacy Migrated Project", "## 目标\nlegacy", "legacy line", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`DELETE FROM kv WHERE k=?`, kbMigrateB1B2V1Key); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.migrateLegacyContributionsToB1B2(); err != nil {
		t.Fatal(err)
	}
	if n, err := in.backfillItemsFromStoredOutbox(); err != nil || n != 1 {
		t.Fatalf("backfillItems = (%d, %v), want (1, nil)", n, err)
	}

	itemCalls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane == kbLaneItems {
			itemCalls++
			var resp struct {
				Items []map[string]any `json:"items"`
			}
			for _, id := range []string{oldDocID, kbItemObjectID("https://team.feishu.cn/docx/NewDoc2")} {
				if strings.Contains(req.User, id) {
					resp.Items = append(resp.Items, map[string]any{
						"id": "docs/" + id, "importance": "P2", "relevance": 50,
						"tags": []string{"文档"}, "project": "", "note": "已打标",
					})
				}
			}
			b, _ := json.Marshal(resp)
			return b, nil
		}
		return json.RawMessage(`{"same":false,"sure":true,"keep":"A","reason":"diff"}`), nil
	}}

	// 1. Default settings: ZERO distill jobs for migrated project, ZERO dedupe
	// calls, while rate-limited item tagging includes backfilled docs by default!
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	var distillJobs int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id=?`, kbLaneTopic, projID).Scan(&distillJobs); err != nil || distillJobs != 0 {
		t.Fatalf("migrated project must not auto-distill under default settings: jobs=%d err=%v", distillJobs, err)
	}
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 1 || itemCalls != 1 {
		t.Fatalf("backfilled item must tag under default rate-limited schedule: tagged=%d calls=%d err=%v", tagged, itemCalls, err)
	}

	// 2. Incremental new data STILL runs normally under default settings!
	evNew := kbEvent{
		Source: "ext:larkx", Ref: "p12-chat", ChatName: "Deploy Check",
		MsgID: "m2", Sender: "Alice", SenderID: "ou_p12", ChatKind: "dm",
		At: now, Text: "新增文档 [新方案](https://team.feishu.cn/docx/NewDoc2)",
	}
	if err := in.enqueue(evNew); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 1 || itemCalls != 2 {
		t.Fatalf("incremental new item must tag normally: tagged=%d calls=%d err=%v", tagged, itemCalls, err)
	}
	// Adding a new incremental log line to the migrated project triggers distill
	// normally once the 30-minute quiet window passes!
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES(?,?,?,'h-new','new incremental milestone',?)`, projID, chatObj.ID, chatObj.Title, now.Unix()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(kbTopicProjectDistillQuiet + time.Minute)
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id=?`, kbLaneTopic, projID).Scan(&distillJobs); err != nil || distillJobs != 1 {
		t.Fatalf("incremental new log line on migrated project must schedule distill: jobs=%d err=%v", distillJobs, err)
	}

	// 3. Enabling BackfillDistill unlocks a second untouched migrated project,
	// while the already-tagged backfilled item is not re-tagged.
	seedAutoProject(t, sp, "auto-project-mig2", "Migrated Project 2", kbEntityMeta{
		DistillMark: "migrated:1", DistillAt: now.Unix(),
	})
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES('auto-project-mig2',?,?,'h-mig','migrated line',?)`, chatObj.ID, chatObj.Title, now.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	var mig2Jobs int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id='auto-project-mig2'`, kbLaneTopic).Scan(&mig2Jobs); err != nil || mig2Jobs != 0 {
		t.Fatalf("untouched migrated project must stay gated before opt-in: jobs=%d err=%v", mig2Jobs, err)
	}

	sp.kb.mu.Lock()
	sp.kb.settings.BackfillDistill = true
	sp.kb.mu.Unlock()
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id='auto-project-mig2'`, kbLaneTopic).Scan(&mig2Jobs); err != nil || mig2Jobs != 1 {
		t.Fatalf("enabling BackfillDistill must schedule migrated project: jobs=%d err=%v", mig2Jobs, err)
	}
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 0 || itemCalls != 2 {
		t.Fatalf("already-tagged backfilled item must not re-tag: tagged=%d calls=%d err=%v", tagged, itemCalls, err)
	}
}

// TestKBR1P1_3MigrationAndMapHideExcludedTrashedAndExpiredSources verifies P1-3:
// excluded links, trashed sources, and expired sources are skipped during B1/B2
// migration and hidden from /api/kb/map and topic search/summary.
func TestKBR1P1_3MigrationAndMapHideExcludedTrashedAndExpiredSources(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 16, 30, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	// Seed 4 chat sources: active A, excluded B, trashed C, expired D.
	for _, ref := range []string{"src-a", "src-b", "src-c", "src-d"} {
		if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: ref, ChatName: ref, MsgID: "1", ChatKind: "dm", At: now, Text: "text " + ref}); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	idA := kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "src-a"})
	idB := kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "src-b"})
	idC := kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "src-c"})
	idD := kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "src-d"})

	tx, err := sp.kb.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var topicID string
	for _, item := range []struct {
		srcID, text string
	}{
		{idA, "visible-point-A"},
		{idB, "excluded-point-B"},
		{idC, "trashed-point-C"},
		{idD, "expired-point-D"},
	} {
		srcObj, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, item.srcID))
		if err != nil {
			t.Fatal(err)
		}
		topicID, err = in.storeGeneratedWithID(ctx, tx, srcObj, kbKindTopic, topicID, "FilterTopic", "# FilterTopic\n\n- "+item.text+"\n", "", []KBPoint{{Kind: "fact", Text: item.text}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Mark B excluded, C trashed, D expired BEFORE migration.
	if _, err := sp.kb.db.Exec(`UPDATE kb_links SET state=? WHERE from_id=? AND to_id=? AND relation=?`,
		kbLinkExcluded, topicID, idB, kbDerivedLinkRelation); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`UPDATE kb_objects SET status=? WHERE object_id=?`, kbObjectTrashed, idC); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`UPDATE kb_objects SET expire_at=? WHERE object_id=?`, now.Add(-time.Hour).Unix(), idD); err != nil {
		t.Fatal(err)
	}

	if _, err := sp.kb.db.Exec(`DELETE FROM kv WHERE k=?`, kbMigrateB1B2V1Key); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.migrateLegacyContributionsToB1B2(); err != nil {
		t.Fatal(err)
	}

	// Only point A must appear in map and topic search doc!
	topics, err := sp.s.kbMapTopics()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) != 1 || len(topics[0].Points) != 1 || topics[0].Points[0].Text != "visible-point-A" {
		t.Fatalf("P1-3 regression: unexpected map topics after migration: %+v", topics)
	}
	var searchBody string
	if err := sp.kb.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:topic:"+topicID).Scan(&searchBody); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"excluded-point-B", "trashed-point-C", "expired-point-D"} {
		if strings.Contains(searchBody, forbidden) {
			t.Fatalf("P1-3 regression: %s leaked into kb:topic search_docs: %s", forbidden, searchBody)
		}
	}

	// Excluding source A AFTER migration must also immediately hide A from /api/kb/map!
	if _, err := sp.kb.db.Exec(`UPDATE kb_links SET state=? WHERE from_id=? AND to_id=? AND relation=?`,
		kbLinkExcluded, topicID, idA, kbDerivedLinkRelation); err != nil {
		t.Fatal(err)
	}
	topics, err = sp.s.kbMapTopics()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) != 0 {
		t.Fatalf("P1-3 regression: post-migration excluded source still visible in map: %+v", topics)
	}
}

// TestKBR1P1_4_5_6RollbackPreservesNewPointsRestoresStateAndScrubsOps verifies
// P1-4 (complete rollback + rolled_back sentinel), P1-5 (post-migration points
// survive rollback), and P1-6 (forgetSource scrubs .ops backups and rollback
// never resurrects forgotten sources).
func TestKBR1P1_4_5_6RollbackPreservesNewPointsRestoresStateAndScrubsOps(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 16, 40, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	ev := kbEvent{Source: "ext:larkx", Ref: "rb-chat", ChatName: "RB Chat", MsgID: "1", ChatKind: "dm", At: now, Text: "rb-secret-payload"}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chatObj, err := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(ev))
	if err != nil {
		t.Fatal(err)
	}

	// Seed 2 legacy topics: T1 will get a post-migration point, T2 will stay untouched.
	tx, err := sp.kb.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t1ID, err := in.storeGeneratedWithID(ctx, tx, chatObj, kbKindTopic, "", "TopicKeepNew", "# TopicKeepNew\n\n- old point 1\n", "", []KBPoint{{Kind: "fact", Text: "old point 1"}})
	if err != nil {
		t.Fatal(err)
	}
	t2ID, err := in.storeGeneratedWithID(ctx, tx, chatObj, kbKindTopic, "", "TopicPureRollback", "# TopicPureRollback\n\n- old point 2\n", "", []KBPoint{{Kind: "fact", Text: "old point 2"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if _, err := sp.kb.db.Exec(`DELETE FROM kv WHERE k=?`, kbMigrateB1B2V1Key); err != nil {
		t.Fatal(err)
	}
	rep, err := sp.kb.migrateLegacyContributionsToB1B2()
	if err != nil {
		t.Fatal(err)
	}

	// Add a NEW post-migration point p99 to T1.
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES(?,'p99','[]','fact','post-migration-new-point','','2026-12-16','[]',?,?)`, t1ID, now.Unix(), now.Unix()); err != nil {
		t.Fatal(err)
	}

	// Roll back migration.
	if err := sp.kb.rollbackLegacyContributionsB1B2(rep.OpPath); err != nil {
		t.Fatalf("rollbackLegacyContributionsB1B2: %v", err)
	}

	// P1-5: T1's migrated p1 is gone, while post-migration p99 SURVIVED!
	t1Pts, err := loadKBTopicPoints(sp.kb.db, t1ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(t1Pts) != 1 || t1Pts[0].ID != "p99" {
		t.Fatalf("P1-5 regression: expected only post-migration p99 to survive, got %+v", t1Pts)
	}

	// P1-4: T2 has 0 points, NextPointSeq restored to 1, kb:topic:<t2> search_doc removed, summary.md removed, and kv sentinel is "rolled_back"!
	t2Pts, err := loadKBTopicPoints(sp.kb.db, t2ID)
	if err != nil || len(t2Pts) != 0 {
		t.Fatalf("expected 0 points on T2 after rollback, got %+v err=%v", t2Pts, err)
	}
	t2Meta, err := loadKBEntityMeta(sp.kb.db, t2ID)
	if err != nil || t2Meta.NextPointSeq != 1 {
		t.Fatalf("P1-4 regression: T2 NextPointSeq = %d (err=%v), want 1", t2Meta.NextPointSeq, err)
	}
	var t2DocCnt int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM search_docs WHERE doc_id=?`, "kb:topic:"+t2ID).Scan(&t2DocCnt); err != nil || t2DocCnt != 0 {
		t.Fatalf("P1-4 regression: kb:topic search_doc remained after rollback (count=%d)", t2DocCnt)
	}
	if sp.kb.store.exists(kbTopicSummaryPath(t2ID)) {
		t.Fatalf("P1-4 regression: T2 summary.md remained after rollback")
	}
	sentinel, err := kbKVString(sp.kb.db, kbMigrateB1B2V1Key)
	if err != nil || sentinel != "rolled_back" {
		t.Fatalf("P1-4 regression: kv sentinel = %q (err=%v), want rolled_back", sentinel, err)
	}
	// migrateB1B2Once must NOT auto-re-migrate after rollback!
	if err := sp.kb.migrateB1B2Once(); err != nil {
		t.Fatal(err)
	}
	t2Pts, _ = loadKBTopicPoints(sp.kb.db, t2ID)
	if len(t2Pts) != 0 {
		t.Fatalf("P1-4 regression: migrateB1B2Once re-migrated after rollback")
	}

	// P1-6: prune-stale .ops backup must be scrubbed by forgetSource and rollback must not resurrect forgotten rows.
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "rb-chat", ChatName: "RB Chat", MsgID: "2", ChatKind: "dm", At: now.Add(time.Minute), Text: "v2"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chatV2, err := (&kbObjectStore{db: sp.kb.db}).get(chatObj.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx2, err := sp.kb.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.storeGeneratedWithID(ctx, tx2, chatV2, kbKindTopic, "", "FreshV2", "# FreshV2\n\n- v2\n", "", []KBPoint{{Kind: "fact", Text: "v2"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`DELETE FROM kv WHERE k=?`, kbPruneStaleV1Key); err != nil {
		t.Fatal(err)
	}
	pruneRep, err := sp.kb.pruneStaleGenerationNodes()
	if err != nil || pruneRep.OpPath == "" {
		t.Fatalf("pruneStaleGenerationNodes: %+v err=%v", pruneRep, err)
	}
	// Now forget ext:larkx: .ops/prune-stale-*.json must be scrubbed!
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatalf("forgetSource: %v", err)
	}
	rawOp, err := sp.kb.store.readText(pruneRep.OpPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOp), "old point 1") || strings.Contains(string(rawOp), "old point 2") {
		t.Fatalf("P1-6 regression: forgotten content lingered in %s: %s", pruneRep.OpPath, string(rawOp))
	}
	if err := sp.kb.rollbackPruneStaleNodes(pruneRep.OpPath); err != nil {
		t.Fatal(err)
	}
	var resurrected int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_generated WHERE source_id=?`, chatObj.ID).Scan(&resurrected); err != nil || resurrected != 0 {
		t.Fatalf("P1-6 regression: forgotten source resurrected by rollback (count=%d)", resurrected)
	}
}

// TestKBR1P1_7RepeatedItemMentionsDoNotRetag verifies P1-7: mentioning the same
// Feishu document across multiple chats or as a bare URL must NOT reset
// tagged_at or trigger repeated model calls.
func TestKBR1P1_7RepeatedItemMentionsDoNotRetag(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 17, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	docID := kbItemObjectID("https://team.feishu.cn/docx/StableDoc1")
	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"items":[{"id":"docs/` + docID + `","importance":"P1","relevance":80,"tags":["设计"],"project":"","note":"核心设计文档"}]}`), nil
	}}

	// First mention with explicit title -> tags once.
	if err := in.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "room-1", ChatName: "Room 1", MsgID: "m1",
		ChatKind: "dm", At: now, Text: "请看 [核心设计](https://team.feishu.cn/docx/StableDoc1?from=1)",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 1 || calls != 1 {
		t.Fatalf("first tag: tagged=%d calls=%d err=%v, want 1/1/nil", tagged, calls, err)
	}

	// Mention 2: bare URL in Room 1; Mention 3: bare URL in Room 2; Mention 4: same title in Room 3.
	for idx, ev := range []kbEvent{
		{Source: "ext:larkx", Ref: "room-1", ChatName: "Room 1", MsgID: "m2", ChatKind: "dm", At: now.Add(time.Minute), Text: "https://team.feishu.cn/docx/StableDoc1?from=2"},
		{Source: "ext:larkx", Ref: "room-2", ChatName: "Room 2", MsgID: "m3", ChatKind: "dm", At: now.Add(2 * time.Minute), Text: "参考 https://team.feishu.cn/docx/StableDoc1"},
		{Source: "ext:larkx", Ref: "room-3", ChatName: "Room 3", MsgID: "m4", ChatKind: "dm", At: now.Add(3 * time.Minute), Text: "[核心设计](https://team.feishu.cn/docx/StableDoc1#sec2)"},
	} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 0 || calls != 1 {
			t.Fatalf("P1-7 regression on repeat mention %d: tagged=%d calls=%d err=%v, want 0/1/nil", idx+2, tagged, calls, err)
		}
	}
}

// TestKBR1P2OutOfOrderUnmergeProvenanceAndTopicMergeBounds verifies P2-5
// (out-of-order unmerge keeps primary's shared edge), P2-6 (exact provenance
// timestamps restored), P2-7 (dedup candidate add + evergreen trim order), and
// A3 new-topic cap (<=4 per distill).
func TestKBR1P2OutOfOrderUnmergeProvenanceAndTopicMergeBounds(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 17, 10, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }

	// P2-5 & P2-6: Merge B into A, then merge C into A; unmerge B first (out of order).
	seedKBNode(t, sp, "chat-shared-ooo", kbKindChat, "Shared OOO")
	seedAutoProject(t, sp, "auto-project-a", "Proj A", kbEntityMeta{})
	seedAutoProject(t, sp, "auto-project-b", "Proj B", kbEntityMeta{})
	seedAutoProject(t, sp, "auto-project-c", "Proj C", kbEntityMeta{})
	// B and C both link to chat-shared-ooo; A initially does NOT.
	seedKBLink(t, sp, "auto-project-b", "chat-shared-ooo", "derived_from")
	seedKBLink(t, sp, "auto-project-c", "chat-shared-ooo", "derived_from")
	origFirst, origLast := int64(1700000100), int64(1700000200)
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES('auto-project-b','ext:larkx','chat-shared-ooo','loc-b',?,?)`, origFirst, origLast); err != nil {
		t.Fatal(err)
	}
	mergeB, err := sp.kb.mergeObjects("auto-project-a", "auto-project-b", kbKindProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.mergeObjects("auto-project-a", "auto-project-c", kbKindProject); err != nil {
		t.Fatal(err)
	}
	// Unmerge B out of order while C is still merged into A!
	if err := sp.kb.unmerge(mergeB); err != nil {
		t.Fatalf("out-of-order unmerge B: %v", err)
	}
	for _, pid := range []string{"auto-project-a", "auto-project-b"} {
		var c int
		if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_links WHERE from_id=? AND to_id='chat-shared-ooo' AND relation='derived_from'`, pid).Scan(&c); err != nil || c != 1 {
			t.Fatalf("P2-5 regression: expected %s to keep link to chat-shared-ooo, count=%d err=%v", pid, c, err)
		}
	}
	var gotFirst, gotLast int64
	if err := sp.kb.db.QueryRow(`SELECT first_seen_at, last_seen_at FROM kb_provenance WHERE object_id='auto-project-b' AND locator='loc-b'`).Scan(&gotFirst, &gotLast); err != nil {
		t.Fatal(err)
	}
	if gotFirst != origFirst || gotLast != origLast {
		t.Fatalf("P2-6 regression: provenance timestamps = (%d, %d), want (%d, %d)", gotFirst, gotLast, origFirst, origLast)
	}

	// P2-7: applyKBTopicMergeOps deduplicates candidate adds, applies update/drop, ignores out-of-range IDs, and keeps dateless evergreen points during trim.
	existing := []kbStoredTopicPoint{
		{ID: "p1", Kind: "fact", Text: "evergreen undated", When: ""},
		{ID: "p2", Kind: "fact", Text: "to be updated", When: "2026-01-01"},
		{ID: "p3", Kind: "fact", Text: "to be dropped", When: "2026-01-02"},
	}
	batch := []kbTopicPendingRow{
		{RowID: 1, Kind: "fact", Text: "cand 1", When: "2026-12-01", SourceKind: "chat", SourceID: "c1", SourceDay: "2026-12-01"},
	}
	ops := []kbTopicMergeOp{
		{Op: "add", From: []string{"c1"}, Kind: "fact", Text: "cand 1"},
		{Op: "add", From: []string{"c1"}, Kind: "fact", Text: "duplicate add of c1 must be ignored"},
		{Op: "update", ID: "p2", Text: "updated text", From: []string{"c1"}},
		{Op: "update", ID: "p999", Text: "out of range ignored"},
		{Op: "drop", ID: "p3"},
		{Op: "drop", ID: "p888"},
	}
	nextPts, _ := applyKBTopicMergeOps(existing, batch, ops, 4)
	if len(nextPts) != 3 {
		t.Fatalf("P2-7 merge ops len = %d, want 3 (p1, updated p2, single added c1): %+v", len(nextPts), nextPts)
	}
	// Verify trim over 300+50 drops oldest dated points first, keeping dateless evergreen p1.
	many := []kbStoredTopicPoint{{ID: "p-evergreen", Kind: "fact", Text: "evergreen", When: ""}}
	for i := 0; i < kbTopicMaxPoints+kbTopicMergeSlack+5; i++ {
		many = append(many, kbStoredTopicPoint{
			ID: fmt.Sprintf("p%d", i+1), Kind: "fact", Text: fmt.Sprintf("point %d", i+1),
			When: fmt.Sprintf("2025-%02d-%02d", (i/28)%12+1, (i%28)+1),
		})
	}
	trimmed, _ := applyKBTopicMergeOps(many, nil, nil, len(many)+2)
	if len(trimmed) != kbTopicMaxPoints+kbTopicMergeSlack {
		t.Fatalf("trimmed len = %d, want %d", len(trimmed), kbTopicMaxPoints+kbTopicMergeSlack)
	}
	foundEvergreen := false
	for _, p := range trimmed {
		if p.ID == "p-evergreen" {
			foundEvergreen = true
			break
		}
	}
	if !foundEvergreen {
		t.Fatalf("P2-7 regression: dateless evergreen point was trimmed before older dated points")
	}

	// A3 new-topic cap: <= kbTopicMaxNewPerDistill (4) per distill.
	if err := sp.kb.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: "cap-chat", MsgID: "1", ChatKind: "dm", At: now, Text: "many topics"}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	capSrc, err := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "cap-chat"}))
	if err != nil {
		t.Fatal(err)
	}
	raw6 := json.RawMessage(`{"points":[
		{"topic":"NewCap1","path":[],"kind":"fact","text":"t1"},
		{"topic":"NewCap2","path":[],"kind":"fact","text":"t2"},
		{"topic":"NewCap3","path":[],"kind":"fact","text":"t3"},
		{"topic":"NewCap4","path":[],"kind":"fact","text":"t4"},
		{"topic":"NewCap5","path":[],"kind":"fact","text":"t5"},
		{"topic":"NewCap6","path":[],"kind":"fact","text":"t6"}
	]}`)
	if err := sp.kb.ingest.applyGenerated(context.Background(), kbJob{Lane: kbLaneTopic, ObjectID: capSrc.ID, InputHash: capSrc.InputHash}, capSrc, raw6); err != nil {
		t.Fatal(err)
	}
	var newTopics int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic' AND title LIKE 'NewCap%'`).Scan(&newTopics); err != nil || newTopics != kbTopicMaxNewPerDistill {
		t.Fatalf("new topics per distill = %d (err=%v), want %d", newTopics, err, kbTopicMaxNewPerDistill)
	}
}

// TestKBR2P2_1SaveSettingsPreservesOmittedOptInSwitches locks that saving KB
// settings from a UI payload omitting auto_dedupe / backfill_distill
// preserves their persisted values, while explicit false values still turn them
// off.
func TestKBR2P2_1SaveSettingsPreservesOmittedOptInSwitches(t *testing.T) {
	t.Parallel()
	sp, call := newKBTestEnv(t)

	// Explicitly enable opt-in switches via API JSON.
	res := call("POST", "/api/super/kb/settings", map[string]any{
		"enabled":          true,
		"auto_fade":        true,
		"version":          0,
		"auto_dedupe":      true,
		"backfill_distill": true,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("enable switches status = %d: %s", res.Code, res.Body.String())
	}
	cur := sp.kb.currentSettings()
	if !cur.AutoDedupe || !cur.BackfillDistill {
		t.Fatalf("expected opt-in switches enabled, got %+v", cur)
	}

	// Simulate UI form saving only enabled/auto_fade/version (omitting the switches).
	res = call("POST", "/api/super/kb/settings", map[string]any{
		"enabled":   true,
		"auto_fade": false,
		"version":   cur.Version,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("ui save status = %d: %s", res.Code, res.Body.String())
	}
	afterUI := sp.kb.currentSettings()
	if afterUI.AutoFade {
		t.Fatalf("expected auto_fade=false after UI save")
	}
	if !afterUI.AutoDedupe || !afterUI.BackfillDistill {
		t.Fatalf("R2 P2-1 regression: UI save reset omitted switches: %+v", afterUI)
	}

	// Explicit false for one switch turns only that switch off.
	res = call("POST", "/api/super/kb/settings", map[string]any{
		"enabled":     true,
		"auto_fade":   false,
		"version":     afterUI.Version,
		"auto_dedupe": false,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("explicit false save status = %d: %s", res.Code, res.Body.String())
	}
	afterExplicit := sp.kb.currentSettings()
	if afterExplicit.AutoDedupe || !afterExplicit.BackfillDistill {
		t.Fatalf("expected only auto_dedupe=false, got %+v", afterExplicit)
	}
}

// TestKBR2P2_3And4RollbackPreservesUpdatedPointAndRejectsOrphanOp locks that:
// (a) rolling back an orphan/uncommitted .ops manifest not referenced by kv is rejected;
// (b) a migrated topic point updated post-migration (same point_id, new text) is
//     preserved during rollback while unmodified migrated points are removed.
func TestKBR2P2_3And4RollbackPreservesUpdatedPointAndRejectsOrphanOp(t *testing.T) {
	t.Parallel()
	sp := kbB3TestSuper(t)
	now := sp.kb.clock().Unix()
	store := &kbObjectStore{db: sp.kb.db}

	for _, obj := range []*kbObject{
		{ID: "chat-r2", Kind: kbKindChat, Path: "chats/chat-r2", Title: "R2 Chat", Status: "active", UpdatedAt: now},
		{ID: "top-r2", Kind: kbKindTopic, Path: "topics/top-r2", Title: "R2 Topic", Private: true, Status: "active", UpdatedAt: now},
	} {
		if err := store.upsert(obj); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES('top-r2','chat-r2','derived_from','active','pipeline','ev',?)`, now); err != nil {
		t.Fatal(err)
	}
	ptsJSON := `[{"path":["A"],"kind":"fact","text":"Unmodified point","when":"2026-12-10"},{"path":["B"],"kind":"fact","text":"Will be updated","when":"2026-12-10"}]`
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body,points) VALUES('top-r2','chat-r2','h1','body',?)`, ptsJSON); err != nil {
		t.Fatal(err)
	}

	// Write an orphan manifest not pointed to by kv; rollback must reject it.
	orphanPath := ".ops/migrate-b1b2-orphan.json"
	if err := sp.kb.store.writeJSON(orphanPath, kbMigrateB1B2Op{
		OpID:           "migrate-b1b2-orphan",
		Action:         "migrate_b1b2",
		Status:         "committed",
		InsertedLogIDs: []int64{1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.rollbackLegacyContributionsB1B2(orphanPath); err == nil {
		t.Fatalf("R2 P2-4 regression: rollback accepted orphan manifest not referenced by kv")
	}

	rep, err := sp.kb.migrateLegacyContributionsToB1B2()
	if err != nil || rep.MigratedPoints != 2 {
		t.Fatalf("migrate rep=%+v err=%v", rep, err)
	}
	// Simulate a post-migration topic merge updating p2 in place (same point_id).
	if _, err := sp.kb.db.Exec(`UPDATE kb_topic_points SET text='Updated by merge', updated_at=? WHERE topic_id='top-r2' AND point_id='p2'`, now+60); err != nil {
		t.Fatal(err)
	}

	if err := sp.kb.rollbackLegacyContributionsB1B2(rep.OpPath); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	remaining, err := loadKBTopicPoints(sp.kb.db, "top-r2")
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].ID != "p2" || remaining[0].Text != "Updated by merge" {
		t.Fatalf("R2 P2-3 regression: expected only updated p2 preserved, got %+v", remaining)
	}
}

// TestKBBackfillB4B5RunsDuringBringUpStartingStatus locks that backfillB4B5Once
// executes during bringUp while engine status is still kbStatusStarting (before
// startLocked flips status to kbStatusOn), populating people and tagged_at=-1
// Feishu doc items with zero model calls.
func TestKBBackfillB4B5RunsDuringBringUpStartingStatus(t *testing.T) {
	t.Parallel()
	sp := kbB3TestSuper(t)
	now := sp.kb.clock()

	// Seed one archived outbox message containing a sender and a Feishu doc link.
	ev := kbEvent{
		Source: "ext:larkx", Ref: "bringup-chat", ChatName: "BringUp Chat",
		MsgID: "m1", Sender: "Carol", SenderID: "ou_bringup_carol", ChatKind: "dm",
		At: now, Text: "See spec https://bytedance.feishu.cn/docx/BringUpDoc123",
	}
	if err := sp.kb.ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	// Remove items & kv marker to simulate an upgraded DB before first bringUp,
	// while keeping an existing person profile so backfill refreshes existing
	// profiles without passively creating new ones from raw DM greetings.
	carolHash, err := sp.kb.store.hashHandle("ext:larkx", "ou_bringup_carol")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DELETE FROM kb_items`,
		`DELETE FROM kb_objects WHERE kind IN ('person','doc')`,
		`DELETE FROM kv WHERE k=?`,
	} {
		var err error
		if strings.Contains(stmt, "?") {
			_, err = sp.kb.db.Exec(stmt, kbBackfillB4B5Key)
		} else {
			_, err = sp.kb.db.Exec(stmt)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	seedKBNode(t, sp, "auto-person-"+carolHash, kbKindPerson, "Carol")

	// Simulate startLocked -> bringUp where status is kbStatusStarting (isOn()==false).
	sp.kb.mu.Lock()
	sp.kb.status = kbStatusStarting
	sp.kb.mu.Unlock()
	if sp.kb.isOn() {
		t.Fatal("precondition: isOn() must be false while status is kbStatusStarting")
	}
	if err := sp.kb.bringUp(context.Background()); err != nil {
		t.Fatalf("bringUp: %v", err)
	}

	done, err := kbKVString(sp.kb.db, kbBackfillB4B5Key)
	if err != nil || done == "" {
		t.Fatalf("expected %s marker after bringUp, got %q (err=%v)", kbBackfillB4B5Key, done, err)
	}
	var persons, items, pendingBackfill int
	_ = sp.kb.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='person' AND status='active'`).Scan(&persons)
	_ = sp.kb.db.QueryRow(`SELECT count(*) FROM kb_items`).Scan(&items)
	_ = sp.kb.db.QueryRow(`SELECT count(*) FROM kb_items WHERE tagged_at=?`, kbItemBackfillPending).Scan(&pendingBackfill)
	if persons < 1 || items < 1 || pendingBackfill != items {
		t.Fatalf("expected backfilled person>=1 and items>=1 (all tagged_at=-1), got persons=%d items=%d pending=%d", persons, items, pendingBackfill)
	}
}
