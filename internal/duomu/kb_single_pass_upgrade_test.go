package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// TestKBSinglePassPromptsThreeLanguagesAndSchemaContract verifies that single-pass
// and legacy prompts render cleanly in zh/en/ja, distinguish doc/pr/issue/dm/group,
// inject known topics, and bind the matching Responses API schema and token cap.
func TestKBSinglePassPromptsThreeLanguagesAndSchemaContract(t *testing.T) {
	t.Parallel()

	langs := []struct {
		code       string
		spMarker   string
		roleMarker string
		topicHdr   string
		docLabel   string
		prLabel    string
		issueLabel string
	}{
		{
			code:       kbLangChinese,
			spMarker:   "- points：",
			roleMarker: "具体职责",
			topicHdr:   "已有主题",
			docLabel:   "（文档 / 资料）",
			prLabel:    "（GitHub PR：描述、评论和评审）",
			issueLabel: "（GitHub issue：描述和评论）",
		},
		{
			code:       kbLangEnglish,
			spMarker:   "- points:",
			roleMarker: "concrete ownership/role",
			topicHdr:   "Existing topics",
			docLabel:   "(document / reference material)",
			prLabel:    "(GitHub pull request: description, comments and reviews)",
			issueLabel: "(GitHub issue: description and comments)",
		},
		{
			code:       kbLangJapanese,
			spMarker:   "- points：",
			roleMarker: "明確な担当",
			topicHdr:   "既存のトピック",
			docLabel:   "（ドキュメント / 資料）",
			prLabel:    "（GitHub PR：説明、コメント、レビュー）",
			issueLabel: "（GitHub issue：説明とコメント）",
		},
	}

	for _, tc := range langs {
		defPrompt, err := RenderKBCompressSystem(tc.code)
		if err != nil {
			t.Fatalf("RenderKBCompressSystem(%s): %v", tc.code, err)
		}
		spPrompt, err := RenderKBCompressSystemMode(tc.code, true)
		if err != nil {
			t.Fatalf("RenderKBCompressSystemMode(%s, true): %v", tc.code, err)
		}
		legPrompt, err := RenderKBCompressSystemMode(tc.code, false)
		if err != nil {
			t.Fatalf("RenderKBCompressSystemMode(%s, false): %v", tc.code, err)
		}
		if defPrompt != spPrompt {
			t.Fatalf("%s default compress system prompt must equal single-pass mode", tc.code)
		}
		if !strings.Contains(spPrompt, tc.spMarker) || !strings.Contains(spPrompt, tc.roleMarker) {
			t.Fatalf("%s single-pass prompt missing points or qualified-people rule:\n%s", tc.code, spPrompt)
		}
		if strings.Contains(legPrompt, tc.spMarker) {
			t.Fatalf("%s legacy compress prompt must omit single-pass points contract:\n%s", tc.code, legPrompt)
		}

		for kind, wantLabel := range map[string]string{
			"doc":   tc.docLabel,
			"pr":    tc.prLabel,
			"issue": tc.issueLabel,
		} {
			inText, err := RenderKBCompressInput(KBCompressInput{
				Language: tc.code,
				Name:     "Release Checklist",
				Kind:     kind,
				Topics:   []KBTopicRef{{Name: "Deployment", Note: "Rollout gates"}},
				News:     "- [2026-12-20 10:00] Sam: Require canary bake before promotion.",
			})
			if err != nil {
				t.Fatalf("RenderKBCompressInput(%s, %s): %v", tc.code, kind, err)
			}
			if !strings.Contains(inText, wantLabel) {
				t.Fatalf("%s kind=%s input missing label %q:\n%s", tc.code, kind, wantLabel, inText)
			}
			if !strings.Contains(inText, tc.topicHdr) || !strings.Contains(inText, "Deployment") {
				t.Fatalf("%s kind=%s input missing known topics:\n%s", tc.code, kind, inText)
			}
		}
	}

	// Verify renderLane binds single-pass vs legacy response format and token cap.
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err := in.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "schema-check", ChatName: "Schema Check", MsgID: "m1",
		Sender: "Sam", SenderID: "u_sam", ChatKind: "dm", At: base, Text: "Canary rollout takes 30 minutes.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var objID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='chat' LIMIT 1`).Scan(&objID); err != nil {
		t.Fatal(err)
	}
	obj, err := (&kbObjectStore{db: sp.db}).get(objID)
	if err != nil {
		t.Fatal(err)
	}

	_, _, spMax, spFmt, spBatch, err := in.renderLane(kbLaneCompress, obj, true)
	if err != nil {
		t.Fatal(err)
	}
	if !spBatch.singlePass || spMax != kbCompressMaxTokens || spFmt.maxTokens != kbResponsesSinglePassMaxTokens || string(spFmt.schema) != string(kbCompressSinglePassResponseFormat) {
		t.Fatalf("single-pass renderLane bound wrong schema/cap: singlePass=%v maxTokens=%d fmtMax=%d", spBatch.singlePass, spMax, spFmt.maxTokens)
	}
	_, _, legMax, legFmt, legBatch, err := in.renderLane(kbLaneCompress, obj, false)
	if err != nil {
		t.Fatal(err)
	}
	if legBatch.singlePass || legMax != kbCompressLegacyMaxTokens || legFmt.maxTokens != kbResponsesSummaryMaxTokens || string(legFmt.schema) != string(kbCompressResponseFormat) {
		t.Fatalf("legacy renderLane bound wrong schema/cap: singlePass=%v maxTokens=%d fmtMax=%d", legBatch.singlePass, legMax, legFmt.maxTokens)
	}
}

// downgradeKBSchemaToPreSinglePass removes the columns and table added by the
// single-pass upgrade so tests can populate a realistic pre-upgrade database
// and then execute ensureKBSchema(db) as a real upgrade migration.
func downgradeKBSchemaToPreSinglePass(t *testing.T, sp *Super) {
	t.Helper()
	stmts := []string{
		`ALTER TABLE kb_entity_meta DROP COLUMN covered_offset`,
		`ALTER TABLE kb_entity_meta DROP COLUMN compress_mode`,
		`ALTER TABLE kb_project_log DROP COLUMN distilled`,
		`DROP TABLE IF EXISTS kb_point_rejections`,
	}
	for _, q := range stmts {
		if _, err := sp.db.Exec(q); err != nil {
			t.Fatalf("downgrade schema %q: %v", q, err)
		}
	}
}

// TestKBUpgradeDoesNotReextractRewriteRemergeOrDeleteOldContent proves that
// upgrading an existing pre-single-pass KB database:
//   - triggers zero model calls at startup;
//   - does not re-extract, rewrite, re-merge, or delete old chats, docs,
//     projects, topic points, search docs, or existing person pages;
//   - leaves pre-upgrade failed topic_merge jobs (both 0-point single-candidate
//     and multi-point topics) and failed legacy project log:N jobs failed;
//   - only uses the new single-pass method for content arriving after upgrade.
func TestKBUpgradeDoesNotReextractRewriteRemergeOrDeleteOldContent(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// Step 1: downgrade schema to pre-upgrade layout before seeding old data.
	downgradeKBSchemaToPreSinglePass(t, sp)

	// Old already-compressed & distilled chat.
	seedKBNode(t, sp, "old-chat", kbKindChat, "Old Release Chat")
	if _, err := sp.db.Exec(`UPDATE kb_objects SET input_hash='old-chat-in', output_hash='old-chat-out', revision=3, last_seen_at=?, updated_at=? WHERE object_id='old-chat'`,
		base.Add(-24*time.Hour).Unix(), base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts)
		VALUES('ext:larkx','old-chat-ref','old-chat','chats/old-chat/messages.md','lh1','bh1',?)`, base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,importance,relevance,distill_mark,distill_at,updated_at)
		VALUES('old-chat','P1',80,'old-chat-out',?,?)`, base.Add(-23*time.Hour).Unix(), base.Add(-23*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_compress_projects(object_id,input_hash,projects) VALUES('old-chat','old-chat-in','[]')`); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []string{kbLaneCompress, kbLaneTopic} {
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
			VALUES(?,?,?,'d-'||?,'done','old-chat-in',?,?)`,
			"job-old-chat-"+lane, lane, "old-chat", lane, base.Add(-23*time.Hour).Unix(), base.Add(-23*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	oldChatObj, err := (&kbObjectStore{db: sp.db}).get("old-chat")
	if err != nil {
		t.Fatal(err)
	}
	const oldChatSummary = "## 进展\n- 旧版本摘要保持不变"
	if err := sp.kb.store.writeText(summaryPathFor(oldChatObj), oldChatSummary); err != nil {
		t.Fatal(err)
	}

	// Old already-compressed & distilled doc.
	seedKBNode(t, sp, "old-doc", kbKindDoc, "Old Architecture Spec")
	if _, err := sp.db.Exec(`UPDATE kb_objects SET input_hash='old-doc-in', output_hash='old-doc-out', revision=2, last_seen_at=?, updated_at=? WHERE object_id='old-doc'`,
		base.Add(-24*time.Hour).Unix(), base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts)
		VALUES('ext:larkx','old-doc-ref','old-doc','docs/old-doc/messages.md','lh2','bh2',?)`, base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,importance,relevance,distill_mark,distill_at,updated_at)
		VALUES('old-doc','P1',85,'old-doc-out',?,?)`, base.Add(-23*time.Hour).Unix(), base.Add(-23*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_compress_projects(object_id,input_hash,projects) VALUES('old-doc','old-doc-in','[]')`); err != nil {
		t.Fatal(err)
	}
	for _, lane := range []string{kbLaneCompress, kbLaneTopic} {
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
			VALUES(?,?,?,'doc-'||?,'done','old-doc-in',?,?)`,
			"job-old-doc-"+lane, lane, "old-doc", lane, base.Add(-23*time.Hour).Unix(), base.Add(-23*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	oldDocObj, err := (&kbObjectStore{db: sp.db}).get("old-doc")
	if err != nil {
		t.Fatal(err)
	}
	const oldDocSummary = "## 结论\n- 旧文档摘要保持不变"
	if err := sp.kb.store.writeText(summaryPathFor(oldDocObj), oldDocSummary); err != nil {
		t.Fatal(err)
	}

	// Old topic with already-merged point from old-chat.
	seedKBNode(t, sp, "old-topic-done", kbKindTopic, "Legacy Topic")
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES('old-topic-done','p1','["基线"]','fact','旧主题既有结论','历史确认','2026-12-18','[{"kind":"chat","id":"old-chat","day":"2026-12-18"}]',?,?)`,
		base.Add(-48*time.Hour).Unix(), base.Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	const oldTopicSummary = "# Legacy Topic\n\n## 基线\n- 【事实】旧主题既有结论（历史确认） · 2026-12-18\n"
	if err := sp.kb.store.writeText(kbTopicSummaryPath("old-topic-done"), oldTopicSummary); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_objects SET output_hash=? WHERE object_id='old-topic-done'`, kbHash(oldTopicSummary)); err != nil {
		t.Fatal(err)
	}

	// Old projects: one with plain distill_mark="2", one with "migrated:2",
	// and one with a pre-upgrade failed legacy log:2 topic distill job.
	for _, p := range []struct {
		id   string
		name string
		mark string
	}{
		{"old-proj-plain", "Plain Legacy Project", "2"},
		{"old-proj-migrated", "Migrated Baseline Project", "migrated:2"},
		{"old-proj-failed", "Failed Legacy Project", ""},
	} {
		seedKBNode(t, sp, p.id, kbKindProject, p.name)
		if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,project_status,distill_mark,distill_at,updated_at)
			VALUES(?,'active',?,?,?)`, p.id, p.mark, base.Add(-24*time.Hour).Unix(), base.Add(-24*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 2; i++ {
			if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
				VALUES(?,'old-chat','Old Release Chat','old-chat-in',?,?)`,
				p.id, "历史项目日志条目", base.Add(-time.Duration(30-i)*time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,attempt,input_hash,last_error,created_at,updated_at)
		VALUES('job-old-proj-failed','topic','old-proj-failed','topic:old-proj-failed:log:2','failed',?, 'log:2','upstream_error',?,?)`,
		kbJobMaxAttempts, base.Add(-12*time.Hour).Unix(), base.Add(-12*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	// Pre-upgrade failed topic_merge jobs:
	// (a) 0-point topic with 1 pending candidate -> must NOT be auto-promoted on startup!
	// (b) multi-point topic with 2 pending candidates -> stays failed, untouched!
	seedKBNode(t, sp, "old-topic-failed-single", kbKindTopic, "Failed Single Merge Topic")
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES('old-topic-failed-single','[]','fact','失败单候选保持不变','','2026-12-19','chat','old-chat','2026-12-19',?)`,
		base.Add(-12*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	singlePend, err := loadKBTopicPending(sp.db, "old-topic-failed-single", kbTopicPendingCap)
	if err != nil {
		t.Fatal(err)
	}
	singleFP := kbTopicFingerprint([]kbStoredTopicPoint{}, singlePend)
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,attempt,input_hash,last_error,created_at,updated_at)
		VALUES('job-failed-merge-single','topic_merge','old-topic-failed-single','tm:single','failed',?,?,'invalid_json',?,?)`,
		kbJobMaxAttempts, singleFP, base.Add(-12*time.Hour).Unix(), base.Add(-12*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	seedKBNode(t, sp, "old-topic-failed-multi", kbKindTopic, "Failed Multi Merge Topic")
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES('old-topic-failed-multi','p1','[]','fact','既有要点一','','2026-12-18','[{"kind":"chat","id":"old-chat","day":"2026-12-18"}]',?,?)`,
		base.Add(-24*time.Hour).Unix(), base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES
		('old-topic-failed-multi','[]','fact','待合并候选一','','2026-12-19','chat','old-chat','2026-12-19',?),
		('old-topic-failed-multi','[]','fact','待合并候选二','','2026-12-19','chat','old-doc','2026-12-19',?)`,
		base.Add(-12*time.Hour).Unix(), base.Add(-12*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	multiPts, err := loadKBTopicPoints(sp.db, "old-topic-failed-multi")
	if err != nil {
		t.Fatal(err)
	}
	multiPend, err := loadKBTopicPending(sp.db, "old-topic-failed-multi", kbTopicPendingCap)
	if err != nil {
		t.Fatal(err)
	}
	multiFP := kbTopicFingerprint(multiPts, multiPend)
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,attempt,input_hash,last_error,created_at,updated_at)
		VALUES('job-failed-merge-multi','topic_merge','old-topic-failed-multi','tm:multi','failed',?,?,'invalid_json',?,?)`,
		kbJobMaxAttempts, multiFP, base.Add(-12*time.Hour).Unix(), base.Add(-12*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	// Pre-upgrade existing person page with a generic note (Point 4: must stay).
	seedKBNode(t, sp, "auto-person-old-member", kbKindPerson, "Existing Member")
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,note,updated_at) VALUES('auto-person-old-member','同事',?)`, base.Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	const oldPersonSummary = "# Existing Member\n\n- 同事\n"
	if err := sp.kb.store.writeText("people/auto-person-old-member/summary.md", oldPersonSummary); err != nil {
		t.Fatal(err)
	}

	// Step 2: run real upgrade schema migration + startup reconciliation + scheduling ticks.
	if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
		t.Fatalf("upgrade ensureKBSchema: %v", err)
	}
	if err := in.initTopicRepairBaseline(); err != nil {
		t.Fatalf("initTopicRepairBaseline: %v", err)
	}
	if err := in.reconcileMaterializedFiles(); err != nil {
		t.Fatalf("reconcileMaterializedFiles: %v", err)
	}

	modelCalls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		modelCalls++
		t.Fatalf("unexpected startup model call after upgrade: lane=%s user=%s", req.Lane, req.User)
		return nil, nil
	})
	for range 3 {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}
	if modelCalls != 0 {
		t.Fatalf("expected 0 startup model calls, got %d", modelCalls)
	}

	// Verify old chats/docs were neither rewritten nor re-extracted.
	gotChatSum, err := sp.kb.store.readText(summaryPathFor(oldChatObj))
	if err != nil || string(gotChatSum) != oldChatSummary {
		t.Fatalf("old chat summary altered: %q (err=%v)", string(gotChatSum), err)
	}
	gotDocSum, err := sp.kb.store.readText(summaryPathFor(oldDocObj))
	if err != nil || string(gotDocSum) != oldDocSummary {
		t.Fatalf("old doc summary altered: %q (err=%v)", string(gotDocSum), err)
	}
	var chatRev, docRev int
	if err := sp.db.QueryRow(`SELECT revision FROM kb_objects WHERE object_id='old-chat'`).Scan(&chatRev); err != nil || chatRev != 3 {
		t.Fatalf("old-chat revision=%d, want 3 (err=%v)", chatRev, err)
	}
	if err := sp.db.QueryRow(`SELECT revision FROM kb_objects WHERE object_id='old-doc'`).Scan(&docRev); err != nil || docRev != 2 {
		t.Fatalf("old-doc revision=%d, want 2 (err=%v)", docRev, err)
	}

	// Verify project log distillation states migrated accurately.
	var plainDone, migDone int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id='old-proj-plain' AND distilled=?`, kbProjectLogDistilledDone).Scan(&plainDone); err != nil || plainDone != 2 {
		t.Fatalf("old-proj-plain distilled=1 rows=%d, want 2 (err=%v)", plainDone, err)
	}
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id='old-proj-migrated' AND distilled=?`, kbProjectLogDistilledMigrated).Scan(&migDone); err != nil || migDone != 2 {
		t.Fatalf("old-proj-migrated distilled=2 rows=%d, want 2 (err=%v)", migDone, err)
	}

	// Verify pre-upgrade failed jobs (topic_merge single/multi and project log:2) stayed failed & untouched.
	var pendingJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status IN ('pending','running')`).Scan(&pendingJobs); err != nil || pendingJobs != 0 {
		t.Fatalf("expected 0 pending/running jobs after upgrade on old data, got %d (err=%v)", pendingJobs, err)
	}
	var singlePts, singlePendLeft, multiPtsAfter, multiPendLeft int
	_ = sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE topic_id='old-topic-failed-single'`).Scan(&singlePts)
	_ = sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id='old-topic-failed-single'`).Scan(&singlePendLeft)
	_ = sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE topic_id='old-topic-failed-multi'`).Scan(&multiPtsAfter)
	_ = sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id='old-topic-failed-multi'`).Scan(&multiPendLeft)
	if singlePts != 0 || singlePendLeft != 1 {
		t.Fatalf("failed single-candidate topic was mutated on upgrade: pts=%d pending=%d", singlePts, singlePendLeft)
	}
	if multiPtsAfter != 1 || multiPendLeft != 2 {
		t.Fatalf("failed multi-candidate topic was mutated on upgrade: pts=%d pending=%d", multiPtsAfter, multiPendLeft)
	}

	// Verify existing person page stays untouched.
	var personStatus string
	if err := sp.db.QueryRow(`SELECT status FROM kb_objects WHERE object_id='auto-person-old-member'`).Scan(&personStatus); err != nil || personStatus != kbObjectActive {
		t.Fatalf("existing person page lost or altered: status=%q err=%v", personStatus, err)
	}
	gotPersonSum, err := sp.kb.store.readText("people/auto-person-old-member/summary.md")
	if err != nil || string(gotPersonSum) != oldPersonSummary {
		t.Fatalf("existing person summary altered: %q (err=%v)", string(gotPersonSum), err)
	}

	// Step 3: post-upgrade new content uses single-pass extraction while old content stays untouched.
	if err := in.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "post-upgrade-chat", ChatName: "Post Upgrade Chat", MsgID: "pm1",
		Sender: "Kai", SenderID: "u_kai", ChatKind: "dm", At: base.Add(time.Minute),
		Text: "上线后新规则：发布窗口统一改到周二和周四上午。",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + 2*time.Minute) }

	var postLanes []string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		postLanes = append(postLanes, req.Lane)
		if req.Lane != kbLaneCompress || !strings.Contains(req.User, "Post Upgrade Chat") {
			t.Fatalf("expected only post-upgrade compress call, got lane=%s user=%s", req.Lane, req.User)
		}
		return json.RawMessage(`{
			"summary":"## 结论\n- 发布窗口改为周二和周四上午",
			"one_line":"发布窗口调整",
			"importance":"P1",
			"relevance":85,
			"tags":["发布"],
			"projects":[],
			"people":[],
			"points":[{"topic":"发布规范","path":["窗口"],"kind":"decision","text":"发布窗口统一改到周二和周四上午","why":"降低周五风险","when":"2026-12-20"}]
		}`), nil
	})
	for range 2 {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}
	if len(postLanes) != 1 || postLanes[0] != kbLaneCompress {
		t.Fatalf("post-upgrade new content should take exactly 1 single-pass compress call, got %v", postLanes)
	}
	var newTopicPts int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE text LIKE '%周二和周四%'`).Scan(&newTopicPts); err != nil || newTopicPts != 1 {
		t.Fatalf("post-upgrade single-pass point not promoted, count=%d err=%v", newTopicPts, err)
	}
}

// TestKBUpgradeInFlightJobsAndRollback proves exact behavior for jobs queued or
// half-done at upgrade time, and proves rollback to legacy two-pass extraction
// via POST /api/super/kb/settings without re-extracting single-pass content.
func TestKBUpgradeInFlightJobsAndRollback(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// Seed 4 chats while schema is still current (so ingest works cleanly), then
	// downgrade schema to simulate pre-upgrade state for in-flight jobs.
	seedEvent := func(ref, name, msgID, text string, at time.Time) string {
		if err := in.enqueue(kbEvent{
			Source: "ext:larkx", Ref: ref, ChatName: name, MsgID: msgID,
			Sender: "Alex", SenderID: "u_alex", ChatKind: "dm", At: at, Text: text,
		}); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='chat' AND title=? LIMIT 1`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	halfID := seedEvent("half-ref", "HalfDoneChat", "h1", "CHUNK1_BEFORE_UPGRADE: "+strings.Repeat("旧分片信息", 40), base)
	_ = seedEvent("half-ref", "HalfDoneChat", "h2", "CHUNK2_AFTER_UPGRADE: 继续完成第二分片。", base.Add(time.Minute))
	queuedID := seedEvent("queued-ref", "QueuedChat", "q1", "QUEUED_BEFORE_UPGRADE: 上线后应走单阶段提取。", base)
	coveredID := seedEvent("covered-ref", "CoveredTopicChat", "c1", "ALREADY_COVERED_TOPIC: 已有覆盖。", base)
	uncoveredID := seedEvent("uncovered-ref", "UncoveredTopicChat", "u1", "UNCOVERED_LEGACY_TOPIC: 需补提炼一次。", base)

	// Record event-1 boundary for HalfDoneChat to mark chunk 1 as already compressed before upgrade.
	halfObj, err := (&kbObjectStore{db: sp.db}).get(halfID)
	if err != nil {
		t.Fatal(err)
	}
	queuedObj, err := (&kbObjectStore{db: sp.db}).get(queuedID)
	if err != nil {
		t.Fatal(err)
	}
	coveredObj, err := (&kbObjectStore{db: sp.db}).get(coveredID)
	if err != nil {
		t.Fatal(err)
	}
	uncoveredObj, err := (&kbObjectStore{db: sp.db}).get(uncoveredID)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate pre-upgrade DB state by downgrading schema first.
	downgradeKBSchemaToPreSinglePass(t, sp)

	// 1) HalfDoneChat: chunk 1 finished before upgrade (compress_partial=1, pending compress job).
	if err := sp.kb.store.writeText(summaryPathFor(halfObj), "## 进展\n- 第一分片已压缩完成"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,covered_ts,covered_event_id,compress_partial,updated_at)
		VALUES(?,?,?,1,?) ON CONFLICT(object_id) DO UPDATE SET covered_ts=excluded.covered_ts, covered_event_id=excluded.covered_event_id, compress_partial=1`,
		halfID, base.Unix(), "h1", base.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('job-half-compress','compress',?,'c:half','pending',?,?,?)`,
		halfID, halfObj.InputHash, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}

	// 2) QueuedChat: compress_partial=0, pending compress job queued before upgrade.
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('job-queued-compress','compress',?,'c:queued','pending',?,?,?)`,
		queuedID, queuedObj.InputHash, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}

	// 3) CoveredTopicChat: compress done, distill_mark == output_hash, stale pending topic job.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET output_hash='cov-out' WHERE object_id=?`, coveredID); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,distill_mark,distill_at,updated_at)
		VALUES(?,'cov-out',?,?) ON CONFLICT(object_id) DO UPDATE SET distill_mark='cov-out', distill_at=excluded.distill_at`,
		coveredID, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('job-cov-c','compress',?,'c:cov','done',?,?,?),('job-cov-t','topic',?,'t:cov','pending',?,?,?)`,
		coveredID, coveredObj.InputHash, base.Unix(), base.Unix(),
		coveredID, coveredObj.InputHash, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}

	// 4) UncoveredTopicChat: legacy compress done (output_hash='uncov-out'), distill_mark='', pending topic job.
	if err := sp.kb.store.writeText(summaryPathFor(uncoveredObj), "## 结论\n- 待补提炼的旧摘要"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_objects SET output_hash='uncov-out' WHERE object_id=?`, uncoveredID); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_entity_meta(object_id,distill_mark,distill_at,updated_at)
		VALUES(?,'',0,?) ON CONFLICT(object_id) DO UPDATE SET distill_mark='', distill_at=0`,
		uncoveredID, base.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('job-uncov-c','compress',?,'c:uncov','done',?,?,?),('job-uncov-t','topic',?,'t:uncov','pending',?,?,?)`,
		uncoveredID, uncoveredObj.InputHash, base.Unix(), base.Unix(),
		uncoveredID, uncoveredObj.InputHash, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}

	// Run real upgrade migration!
	if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
		t.Fatalf("ensureKBSchema upgrade: %v", err)
	}

	// Verify half-done compress was pinned to legacy while unstarted queued compress stays unpinned.
	halfMeta, err := loadKBEntityMeta(sp.db, halfID)
	if err != nil {
		t.Fatal(err)
	}
	if halfMeta.CompressMode != kbCompressModeLegacy {
		t.Fatalf("half-done compress_mode = %q, want %q", halfMeta.CompressMode, kbCompressModeLegacy)
	}
	queuedMeta, err := loadKBEntityMeta(sp.db, queuedID)
	if err != nil {
		t.Fatal(err)
	}
	if queuedMeta.CompressMode != "" {
		t.Fatalf("unstarted queued compress_mode = %q, want empty", queuedMeta.CompressMode)
	}

	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + 5*time.Minute) }

	var halfCompressSawPointsRule, queuedCompressSawPointsRule bool
	halfTopicCalls, queuedTopicCalls, coveredTopicCalls, uncoveredTopicCalls := 0, 0, 0, 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		switch {
		case req.Lane == kbLaneCompress && strings.Contains(req.User, "HalfDoneChat"):
			halfCompressSawPointsRule = strings.Contains(req.System, "- points：")
			// Legacy mode reply: no "points" field needed!
			return json.RawMessage(`{
				"summary":"## 进展\n- 合并第一与第二分片结论",
				"one_line":"两分片合并完成",
				"importance":"P1",
				"relevance":80,
				"tags":["分片"],
				"projects":[],
				"people":[]
			}`), nil
		case req.Lane == kbLaneTopic && strings.Contains(req.User, "HalfDoneChat"):
			halfTopicCalls++
			return json.RawMessage(`{"points":[{"topic":"分片恢复","path":[],"kind":"fact","text":"两分片完成后由旧提炼补齐","why":"","when":"2026-12-21"}]}`), nil
		case req.Lane == kbLaneCompress && strings.Contains(req.User, "QueuedChat"):
			queuedCompressSawPointsRule = strings.Contains(req.System, "- points：")
			return json.RawMessage(`{
				"summary":"## 结论\n- 排队未开始任务走单阶段",
				"one_line":"单阶段提取完成",
				"importance":"P1",
				"relevance":85,
				"tags":["单阶段"],
				"projects":[{"name":"RolloutProj","kind":"short","aliases":[],"update":"单阶段记录项目日志","my_role":""}],
				"people":[],
				"points":[{"topic":"单阶段上线","path":[],"kind":"fact","text":"升级前排队未开始的压缩走单阶段","why":"","when":"2026-12-21"}]
			}`), nil
		case req.Lane == kbLaneTopic && strings.Contains(req.User, "QueuedChat"):
			queuedTopicCalls++
			return json.RawMessage(`{"points":[]}`), nil
		case req.Lane == kbLaneTopic && strings.Contains(req.User, "CoveredTopicChat"):
			coveredTopicCalls++
			return json.RawMessage(`{"points":[]}`), nil
		case req.Lane == kbLaneTopic && strings.Contains(req.User, "UncoveredTopicChat"):
			uncoveredTopicCalls++
			return json.RawMessage(`{"points":[{"topic":"旧排队提炼","path":[],"kind":"fact","text":"升级前已排队的未覆盖提炼跑一次","why":"","when":"2026-12-21"}]}`), nil
		case req.Lane == kbLaneProjectRefresh:
			return json.RawMessage(`{"summary":"## 目标\n项目摘要","one_line":"项目进行中","goal":"交付","kind":"short","status":"active","importance":"P1","relevance":80,"tags":[],"keywords":[]}`), nil
		default:
			return json.RawMessage(`{"note":"note","ops":[]}`), nil
		}
	})

	for range 3 {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}

	if halfCompressSawPointsRule {
		t.Fatal("half-done multi-chunk compress should finish in legacy mode without single-pass points rule")
	}
	if halfTopicCalls != 1 {
		t.Fatalf("half-done compress should drain once via kbLaneTopic, got %d call(s)", halfTopicCalls)
	}
	if !queuedCompressSawPointsRule || queuedTopicCalls != 0 {
		t.Fatalf("queued unstarted compress should run single-pass (sawPoints=%v, topicCalls=%d)", queuedCompressSawPointsRule, queuedTopicCalls)
	}
	if coveredTopicCalls != 0 {
		t.Fatalf("already-covered queued kbLaneTopic job should be skipped with 0 calls, got %d", coveredTopicCalls)
	}
	var coveredJobStatus string
	if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE job_id='job-cov-t'`).Scan(&coveredJobStatus); err != nil || coveredJobStatus != kbJobSkipped {
		t.Fatalf("covered topic job status = %q, want %q (err=%v)", coveredJobStatus, kbJobSkipped, err)
	}
	if uncoveredTopicCalls != 1 {
		t.Fatalf("uncovered queued kbLaneTopic job should run once, got %d call(s)", uncoveredTopicCalls)
	}

	// --- Rollback to legacy extraction via POST /api/super/kb/settings ---
	cur := sp.kb.currentSettings()
	res := call("POST", "/api/super/kb/settings", map[string]any{
		"enabled":        true,
		"auto_fade":      cur.AutoFade,
		"version":        cur.Version,
		"legacy_extract": true,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("rollback settings POST status=%d body=%s", res.Code, res.Body.String())
	}
	if sp.kb.singlePassExtract() {
		t.Fatal("expected singlePassExtract() == false after rollback")
	}

	// Simulate UI save omitting legacy_extract -> rollback switch must persist!
	afterRollback := sp.kb.currentSettings()
	res = call("POST", "/api/super/kb/settings", map[string]any{
		"enabled":   true,
		"auto_fade": !afterRollback.AutoFade,
		"version":   afterRollback.Version,
	})
	if res.Code != http.StatusOK {
		t.Fatalf("UI settings save status=%d body=%s", res.Code, res.Body.String())
	}
	if !sp.kb.currentSettings().LegacyExtract {
		t.Fatal("UI save omitting legacy_extract must preserve rollback switch")
	}

	// Ingest a new chat after rollback and verify:
	// (a) already single-pass-extracted QueuedChat and RolloutProj (distilled=1) are NOT re-extracted;
	// (b) the new chat runs legacy 2-pass (compress without inline points + kbLaneTopic).
	rollbackChatTime := base.Add(2 * time.Hour)
	_ = seedEvent("after-rollback-ref", "AfterRollbackChat", "rb1", "ROLLBACK_NEW_MSG: 回退后走旧两阶段。", rollbackChatTime)
	sp.kb.clock = func() time.Time { return rollbackChatTime.Add(kbCompressQuietWindow + time.Hour) }

	rbCompressCalls, rbTopicCalls := 0, 0
	var rbSawPointsRule bool
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if strings.Contains(req.User, "会话：QueuedChat") || (req.Lane == kbLaneTopic && strings.Contains(req.User, "RolloutProj")) {
			t.Fatalf("rollback must not re-extract single-pass chat or project log: lane=%s user=%s", req.Lane, req.User)
		}
		if req.Lane == kbLaneCompress && strings.Contains(req.User, "AfterRollbackChat") {
			rbCompressCalls++
			rbSawPointsRule = strings.Contains(req.System, "- points：")
			return json.RawMessage(`{
				"summary":"## 结论\n- 回退后旧方法压缩摘要",
				"one_line":"回退后旧压缩",
				"importance":"P1",
				"relevance":80,
				"tags":["回退"],
				"projects":[],
				"people":[]
			}`), nil
		}
		if req.Lane == kbLaneTopic && strings.Contains(req.User, "AfterRollbackChat") {
			rbTopicCalls++
			return json.RawMessage(`{"points":[{"topic":"回退验证","path":[],"kind":"fact","text":"回退后由旧提炼阶段产出","why":"","when":"2026-12-21"}]}`), nil
		}
		return json.RawMessage(`{"note":"note","ops":[]}`), nil
	})
	for range 3 {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
	}
	if rbCompressCalls != 1 || rbSawPointsRule || rbTopicCalls != 1 {
		t.Fatalf("after rollback want legacy 2-pass (compress=1 without points, topic=1), got compress=%d sawPoints=%v topic=%d",
			rbCompressCalls, rbSawPointsRule, rbTopicCalls)
	}
}

// TestKBExistingPersonPagesStayAndOnlyClearResponsibilityCreatesNewPage covers
// requirement 4 explicitly across both DM and group chats, upgrade retention,
// and single-pass compression.
func TestKBExistingPersonPagesStayAndOnlyClearResponsibilityCreatesNewPage(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// Seed an existing pre-upgrade person page with an empty/generic note.
	existingHash, err := sp.kb.store.hashHandle("ext:larkx", "u_existing")
	if err != nil {
		t.Fatal(err)
	}
	existingID := "auto-person-" + existingHash
	seedKBNode(t, sp, existingID, kbKindPerson, "ExistingUser")
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: existingID, Note: ""}); err != nil {
		t.Fatal(err)
	}

	// Send messages from:
	// 1) ExistingUser in DM (existing page must stay & update)
	// 2) CasualDM in DM without clear responsibility (must NOT create kb_objects person page)
	// 3) CasualGroup in group without clear responsibility (must NOT create kb_objects person page)
	// 4) OwnerUser in group with clear responsibility (MUST create kb_objects person page)
	for _, ev := range []kbEvent{
		{Source: "ext:larkx", Ref: "dm-existing", ChatName: "Existing DM", MsgID: "m1", Sender: "ExistingUser", SenderID: "u_existing", ChatKind: "dm", At: base, Text: "早安，今天照常跟进。"},
		{Source: "ext:larkx", Ref: "dm-casual", ChatName: "Casual DM", MsgID: "m2", Sender: "CasualDM", SenderID: "u_casual_dm", ChatKind: "dm", At: base, Text: "收到，谢谢。"},
		{Source: "ext:larkx", Ref: "grp-work", ChatName: "Work Group", MsgID: "m3", Sender: "CasualGroup", SenderID: "u_casual_grp", ChatKind: "group", Mentioned: true, At: base, Text: "路过围观一下。"},
		{Source: "ext:larkx", Ref: "grp-work", ChatName: "Work Group", MsgID: "m4", Sender: "OwnerUser", SenderID: "u_owner", ChatKind: "group", Mentioned: true, At: base.Add(time.Second), Text: "我负责发布审批与灰度排障。"},
	} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 20); err != nil {
		t.Fatal(err)
	}

	// Raw ingest must NOT create person pages for CasualDM, CasualGroup, or OwnerUser yet.
	var peopleCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='person'`).Scan(&peopleCount); err != nil || peopleCount != 1 {
		t.Fatalf("after raw ingest only existing person page should exist, got %d (err=%v)", peopleCount, err)
	}
	// DM sender keeps lightweight provenance only.
	casualDMHash, err := sp.kb.store.hashHandle("ext:larkx", "u_casual_dm")
	if err != nil {
		t.Fatal(err)
	}
	var provCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_provenance WHERE object_id=?`, "auto-person-"+casualDMHash).Scan(&provCount); err != nil || provCount != 1 {
		t.Fatalf("expected lightweight provenance for DM sender, got %d (err=%v)", provCount, err)
	}

	// Compress all chats: following compress.md, the model omits casual/non-responsible
	// participants (or leaves note empty) and emits only people with a clear responsibility.
	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + time.Minute) }
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		switch {
		case strings.Contains(req.User, "Existing DM"):
			return json.RawMessage(`{
				"summary":"## 进展\n- 常规跟进",
				"one_line":"常规跟进",
				"importance":"P2",
				"relevance":50,
				"tags":[],
				"projects":[],
				"people":[],
				"points":[]
			}`), nil
		case strings.Contains(req.User, "Casual DM"):
			return json.RawMessage(`{
				"summary":"## 进展\n- 确认收到",
				"one_line":"确认收到",
				"importance":"P3",
				"relevance":20,
				"tags":[],
				"projects":[],
				"people":[{"name":"CasualDM","note":""}],
				"points":[]
			}`), nil
		default:
			return json.RawMessage(`{
				"summary":"## 进展\n- OwnerUser 负责发布审批与灰度排障",
				"one_line":"明确发布审批负责人",
				"importance":"P1",
				"relevance":85,
				"tags":["发布"],
				"projects":[],
				"people":[
					{"name":"OwnerUser","note":"负责发布审批与灰度排障"}
				],
				"points":[]
			}`), nil
		}
	})
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}

	rows, err := sp.db.Query(`SELECT object_id, title, status FROM kb_objects WHERE kind='person' ORDER BY title`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	gotPeople := map[string]string{}
	for rows.Next() {
		var id, title, status string
		if err := rows.Scan(&id, &title, &status); err != nil {
			t.Fatal(err)
		}
		gotPeople[title] = status
	}
	if len(gotPeople) != 2 || gotPeople["ExistingUser"] != kbObjectActive || gotPeople["OwnerUser"] != kbObjectActive {
		t.Fatalf("want only ExistingUser (kept) and OwnerUser (clear responsibility), got %+v", gotPeople)
	}
}

// TestKBSaveTopicPreservesUntouchedEvidenceAndMergedSources reproduces the
// whole-topic save check: when only one entry changes (via topic_merge OR
// single-pass direct-attach), every untouched entry keeps its exact source
// links, evidence payload, since/until timestamps, and created_at; merged
// entries keep every existing source plus the incoming source; human notes
// (note.md, kb_note_owners, locked meta.note) and all kb_links relations
// (pipeline derived_from, user links, excluded links) remain intact.
func TestKBSaveTopicPreservesUntouchedEvidenceAndMergedSources(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	const (
		tLegacy = int64(1700000050)
		tA1     = int64(1700000100)
		tA2     = int64(1700000120)
		tB1     = int64(1700000130)
		tB2     = int64(1700000150)
		tP3     = int64(1700000200)
		tCand   = int64(1700000300)
		tDirect = int64(1700000400)
	)
	sp.kb.clock = func() time.Time { return time.Unix(tCand+int64(kbTopicMergeSingleQuiet.Seconds())+10, 0).UTC() }

	for _, s := range []struct{ id, kind, title string }{
		{"src-a", kbKindChat, "Source A"},
		{"src-b", kbKindChat, "Source B"},
		{"src-c", kbKindChat, "Source C"},
		{"src-d", kbKindChat, "Source D"},
		{"src-e", kbKindChat, "Source E"},
		{"src-manual", kbKindChat, "Manual Source"},
		{"src-excl", kbKindChat, "Excluded Source"},
		{"topic-peer", kbKindTopic, "Peer Topic"},
		{"topic-save", kbKindTopic, "Save Integrity Topic"},
	} {
		seedKBNode(t, sp, s.id, s.kind, s.title)
	}

	// Untouched entry p1 (multi-source with explicit since/until/evidence).
	wantP1Sources := []kbMapSourceRef{
		{
			Kind: "chat", ID: "src-a", Day: "2026-12-10", Since: tA1, Until: tA2,
			Evidence: &KBPoint{Kind: "fact", Path: []string{"Alpha"}, Text: "Original fact A", Why: "reason A", When: "2026-12-10"},
		},
		{
			Kind: "chat", ID: "src-b", Day: "2026-12-11", Since: tB1, Until: tB2,
			Evidence: &KBPoint{Kind: "fact", Path: []string{"Alpha"}, Text: "Original fact B", Why: "reason B", When: "2026-12-11"},
		},
	}
	// Untouched legacy entry p2 (predates since/until; kbDecodeSourceRefs anchors until=created_at).
	p2RawSources := `[{"kind":"chat","id":"src-c","day":"2026-12-09"}]`
	// Entry p3 to be updated in topic_merge with a new source src-d, and later direct-attached with src-e.
	p3OrigSrc := kbMapSourceRef{
		Kind: "chat", ID: "src-a", Day: "2026-12-12", Since: tP3, Until: tP3,
		Evidence: &KBPoint{Kind: "decision", Path: []string{"Beta"}, Text: "Use staged rollout", Why: "limit blast radius", When: "2026-12-12"},
	}

	p1JSON, _ := json.Marshal(wantP1Sources)
	p3JSON, _ := json.Marshal([]kbMapSourceRef{p3OrigSrc})
	for _, row := range []struct {
		id, path, kind, text, why, when, srcs string
		createdAt                             int64
	}{
		{"p1", `["Alpha"]`, "fact", "Untouched multi-source fact", "reason A", "2026-12-11", string(p1JSON), tA1},
		{"p2", `["Legacy"]`, "fact", "Untouched legacy fact", "", "2026-12-09", p2RawSources, tLegacy},
		{"p3", `["Beta"]`, "decision", "Use staged rollout", "limit blast radius", "2026-12-12", string(p3JSON), tP3},
	} {
		if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
			VALUES('topic-save',?,?,?,?,?,?,?,?,?)`,
			row.id, row.path, row.kind, row.text, row.why, row.when, row.srcs, row.createdAt, row.createdAt); err != nil {
			t.Fatal(err)
		}
	}

	// Seed human note (note.md + kb_note_owners + locked meta.note) and relations (pipeline + user + excluded).
	const humanNoteBody = "Human review note: do not overwrite.\n"
	if err := sp.kb.store.writeText("topics/topic-save/note.md", humanNoteBody); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_note_owners(object_id) VALUES('topic-save')`); err != nil {
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{
		ObjectID:     "topic-save",
		Note:         "Locked human topic subtitle",
		LockedFields: []string{"note"},
		NextPointSeq: 4,
	}); err != nil {
		t.Fatal(err)
	}
	for _, lk := range []struct{ to, rel, state, holder string }{
		{"src-a", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
		{"src-b", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
		{"src-c", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
		{"src-manual", kbDerivedLinkRelation, kbLinkActive, kbWriterUser},
		{"topic-peer", "related", kbLinkActive, kbWriterUser},
		{"src-excl", kbDerivedLinkRelation, kbLinkExcluded, kbWriterUser},
	} {
		if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES('topic-save',?,?,?,?,'',?)`, lk.to, lk.rel, lk.state, lk.holder, tA1); err != nil {
			t.Fatal(err)
		}
	}

	// Snapshot helper for links.
	type linkRow struct{ to, rel, state, holder string }
	loadLinks := func() map[linkRow]bool {
		rows, err := sp.db.Query(`SELECT to_id, relation, state, holder FROM kb_links WHERE from_id='topic-save'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[linkRow]bool{}
		for rows.Next() {
			var r linkRow
			if err := rows.Scan(&r.to, &r.rel, &r.state, &r.holder); err != nil {
				t.Fatal(err)
			}
			got[r] = true
		}
		return got
	}

	// 1) Run topic_merge updating ONLY p3 with a candidate from src-d.
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES('topic-save','["Beta"]','decision','Use staged rollout with 10% canary','limit blast radius','2026-12-13','chat','src-d','2026-12-13',?)`, tCand); err != nil {
		t.Fatal(err)
	}
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		return json.RawMessage(`{
			"note":"Model suggested note that must not replace locked note",
			"ops":[{"op":"update","id":"p3","from":["c1"],"path":["Beta"],"kind":"decision","text":"Use staged rollout with 10% canary","why":"limit blast radius"}]
		}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}

	checkInvariants := func(stage string, wantP3SrcIDs []string, wantExtraLinks []linkRow) {
		t.Helper()
		pts, err := loadKBTopicPoints(sp.db, "topic-save")
		if err != nil {
			t.Fatalf("%s: loadKBTopicPoints: %v", stage, err)
		}
		byID := map[string]kbStoredTopicPoint{}
		for _, p := range pts {
			byID[p.ID] = p
		}
		// Untouched p1: exact sources, evidence, since, until, created_at.
		p1, ok := byID["p1"]
		if !ok {
			t.Fatalf("%s: missing p1", stage)
		}
		if p1.CreatedAt != tA1 {
			t.Fatalf("%s: p1.CreatedAt = %d, want %d", stage, p1.CreatedAt, tA1)
		}
		if !reflect.DeepEqual(p1.Sources, wantP1Sources) {
			t.Fatalf("%s: p1.Sources mutated:\ngot:  %+v\nwant: %+v", stage, p1.Sources, wantP1Sources)
		}
		// Untouched legacy p2: created_at preserved, until anchored to tLegacy (never wiped to 0).
		p2, ok := byID["p2"]
		if !ok {
			t.Fatalf("%s: missing p2", stage)
		}
		if p2.CreatedAt != tLegacy || len(p2.Sources) != 1 || p2.Sources[0].ID != "src-c" || p2.Sources[0].Until != tLegacy || p2.Sources[0].Since != 0 {
			t.Fatalf("%s: p2 mutated: createdAt=%d sources=%+v", stage, p2.CreatedAt, p2.Sources)
		}
		// Updated p3: keeps original src-a with exact since/until/evidence plus every new source.
		p3, ok := byID["p3"]
		if !ok {
			t.Fatalf("%s: missing p3", stage)
		}
		if p3.CreatedAt != tP3 {
			t.Fatalf("%s: p3.CreatedAt = %d, want %d", stage, p3.CreatedAt, tP3)
		}
		srcByID := map[string]kbMapSourceRef{}
		for _, s := range p3.Sources {
			srcByID[s.ID] = s
		}
		if len(srcByID) != len(wantP3SrcIDs) {
			t.Fatalf("%s: p3 source count=%d (%+v), want %v", stage, len(srcByID), p3.Sources, wantP3SrcIDs)
		}
		if !reflect.DeepEqual(srcByID["src-a"], p3OrigSrc) {
			t.Fatalf("%s: p3 original src-a mutated:\ngot:  %+v\nwant: %+v", stage, srcByID["src-a"], p3OrigSrc)
		}
		for _, wantID := range wantP3SrcIDs {
			ref, ok := srcByID[wantID]
			if !ok || ref.Since <= 0 || ref.Until <= 0 || !ref.hasEvidence() {
				t.Fatalf("%s: p3 source %s missing time/evidence: %+v", stage, wantID, ref)
			}
		}

		// Human notes: note.md, kb_note_owners, and locked meta.note unchanged.
		gotNoteFile, err := sp.kb.store.readText("topics/topic-save/note.md")
		if err != nil || string(gotNoteFile) != humanNoteBody {
			t.Fatalf("%s: note.md altered: %q (err=%v)", stage, string(gotNoteFile), err)
		}
		var ownerCnt int
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_note_owners WHERE object_id='topic-save'`).Scan(&ownerCnt); err != nil || ownerCnt != 1 {
			t.Fatalf("%s: kb_note_owners lost: %d (err=%v)", stage, ownerCnt, err)
		}
		meta, err := loadKBEntityMeta(sp.db, "topic-save")
		if err != nil || meta.Note != "Locked human topic subtitle" || !meta.isLocked("note") {
			t.Fatalf("%s: locked meta.note altered: %+v (err=%v)", stage, meta, err)
		}

		// Relations: all original pipeline, user, excluded links + new source links present.
		links := loadLinks()
		wantLinks := append([]linkRow{
			{"src-a", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
			{"src-b", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
			{"src-c", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
			{"src-manual", kbDerivedLinkRelation, kbLinkActive, kbWriterUser},
			{"topic-peer", "related", kbLinkActive, kbWriterUser},
			{"src-excl", kbDerivedLinkRelation, kbLinkExcluded, kbWriterUser},
		}, wantExtraLinks...)
		if len(links) != len(wantLinks) {
			t.Fatalf("%s: kb_links count=%d (%+v), want %d (%+v)", stage, len(links), links, len(wantLinks), wantLinks)
		}
		for _, wl := range wantLinks {
			if !links[wl] {
				t.Fatalf("%s: missing kb_link %+v in %+v", stage, wl, links)
			}
		}
	}

	checkInvariants("after-topic-merge",
		[]string{"src-a", "src-d"},
		[]linkRow{{"src-d", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline}},
	)

	// 2) Run single-pass direct-attach updating ONLY p3 with an exact match from src-e.
	sp.kb.clock = func() time.Time { return time.Unix(tDirect, 0).UTC() }
	srcE, err := (&kbObjectStore{db: sp.db}).get("src-e")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.fileTopicCandidatesTx(ctx, tx, srcE, json.RawMessage(`{"points":[{
		"topic":"Save Integrity Topic","path":["Beta"],"kind":"decision",
		"text":"Use staged rollout with 10% canary","why":"limit blast radius","when":"2026-12-14"
	}]}`)); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	checkInvariants("after-direct-attach",
		[]string{"src-a", "src-d", "src-e"},
		[]linkRow{
			{"src-d", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
			{"src-e", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline},
		},
	)
}

// TestKBTopicMergeNullOrEmptyWhyPreservesExistingAndStaysEmptyOnAdd verifies
// the nullable strict topic_merge schema and confirms that null or empty why
// keeps the existing why on an update and stays empty on a new point.
func TestKBTopicMergeNullOrEmptyWhyPreservesExistingAndStaysEmptyOnAdd(t *testing.T) {
	t.Parallel()

	// Verify strict Responses schema allows null on id, path, kind, text, why.
	var schema struct {
		Schema struct {
			Properties struct {
				Ops struct {
					Items struct {
						Properties map[string]struct {
							Type any `json:"type"`
						} `json:"properties"`
					} `json:"items"`
				} `json:"ops"`
			} `json:"properties"`
		} `json:"schema"`
	}
	if err := json.Unmarshal([]byte(kbTopicMergeResponsesOutput.schema), &schema); err != nil {
		t.Fatalf("unmarshal topic_merge schema: %v", err)
	}
	for _, field := range []string{"id", "kind", "text", "why"} {
		got, ok := schema.Schema.Properties.Ops.Items.Properties[field].Type.([]any)
		if !ok || len(got) != 2 || got[0] != "string" || got[1] != "null" {
			t.Fatalf("schema field %s type = %#v, want [string null]", field, schema.Schema.Properties.Ops.Items.Properties[field].Type)
		}
	}

	raw := []byte(`{
		"note": "Release notes",
		"ops": [
			{"op":"update","id":"p1","from":["c1"],"path":null,"kind":null,"text":"Updated text with null why","why":null},
			{"op":"update","id":"p2","from":["c2"],"path":null,"kind":null,"text":null,"why":""},
			{"op":"add","id":null,"from":["c3"],"path":["Ops"],"kind":"fact","text":"New point with null why","why":null},
			{"op":"add","id":null,"from":["c4"],"path":null,"kind":"fact","text":"New point with empty why","why":""}
		]
	}`)
	var res struct {
		Note string           `json:"note"`
		Ops  []kbTopicMergeOp `json:"ops"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal nullable topic_merge ops: %v", err)
	}

	existing := []kbStoredTopicPoint{
		{
			ID: "p1", Path: []string{"Rollout"}, Kind: "practice", Text: "Original text one", Why: "Keep original technical cause", When: "2026-12-10",
			Sources: []kbMapSourceRef{{Kind: "chat", ID: "s1", Day: "2026-12-10", Since: 100, Until: 100}},
		},
		{
			ID: "p2", Path: []string{"Rollout"}, Kind: "fact", Text: "Original text two", Why: "Keep second technical cause", When: "2026-12-10",
			Sources: []kbMapSourceRef{{Kind: "chat", ID: "s1", Day: "2026-12-10", Since: 100, Until: 100}},
		},
	}
	batch := []kbTopicPendingRow{
		{RowID: 1, Path: []string{"Rollout"}, Kind: "practice", Text: "Candidate one", Why: "", When: "2026-12-11", SourceKind: "chat", SourceID: "s2", SourceDay: "2026-12-11", CreatedAt: 200},
		{RowID: 2, Path: []string{"Rollout"}, Kind: "fact", Text: "Candidate two", Why: "", When: "2026-12-11", SourceKind: "chat", SourceID: "s2", SourceDay: "2026-12-11", CreatedAt: 201},
		{RowID: 3, Path: []string{"Ops"}, Kind: "fact", Text: "Candidate three", Why: "", When: "2026-12-12", SourceKind: "chat", SourceID: "s3", SourceDay: "2026-12-12", CreatedAt: 202},
		{RowID: 4, Path: []string{"Ops"}, Kind: "fact", Text: "Candidate four", Why: "", When: "2026-12-12", SourceKind: "chat", SourceID: "s3", SourceDay: "2026-12-12", CreatedAt: 203},
	}

	out, _, failed, _ := applyKBTopicMergeOpsWithRejections(existing, batch, res.Ops, 3)
	if len(failed) != 0 {
		t.Fatalf("unexpected failed rows: %+v", failed)
	}
	byID := map[string]kbStoredTopicPoint{}
	for _, p := range out {
		byID[p.ID] = p
	}
	if got := byID["p1"]; got.Text != "Updated text with null why" || got.Why != "Keep original technical cause" {
		t.Fatalf("update with null why lost existing why: %+v", got)
	}
	if got := byID["p2"]; got.Text != "Original text two" || got.Why != "Keep second technical cause" {
		t.Fatalf("update with empty why lost existing why: %+v", got)
	}
	if got := byID["p3"]; got.Text != "New point with null why" || got.Why != "" {
		t.Fatalf("add with null why should keep empty why: %+v", got)
	}
	if got := byID["p4"]; got.Text != "New point with empty why" || got.Why != "" {
		t.Fatalf("add with empty why should keep empty why: %+v", got)
	}
}

func TestKBTopicMergeRejectsUpdateWithNullOrMissingTarget(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	const (
		tBase = int64(1700000200)
		tCand = int64(1700000300)
	)
	sp.kb.clock = func() time.Time { return time.Unix(tCand+int64(kbTopicMergeSingleQuiet.Seconds())+10, 0).UTC() }

	seedKBNode(t, sp, "src-a", kbKindChat, "Source A")
	seedKBNode(t, sp, "src-d", kbKindChat, "Source D")
	seedKBNode(t, sp, "src-e", kbKindChat, "Source E")
	seedKBNode(t, sp, "topic-null-id", kbKindTopic, "Rollout Topic")

	origJSON, _ := json.Marshal([]kbMapSourceRef{{
		Kind: "chat", ID: "src-a", Day: "2026-12-12", Since: tBase, Until: tBase,
		Evidence: &KBPoint{Kind: "decision", Path: []string{"Beta"}, Text: "Use staged rollout", Why: "limit blast radius", When: "2026-12-12"},
	}})
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES('topic-null-id','p1','["Beta"]','decision','Use staged rollout','limit blast radius','2026-12-12',?,?,?)`,
		string(origJSON), tBase, tBase); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_pending(topic_id,path_json,kind,text,why,when_day,source_kind,source_id,source_day,created_at)
		VALUES('topic-null-id','["Beta"]','decision','Use staged rollout with 10% canary','limit blast radius','2026-12-13','chat','src-d','2026-12-13',?)`, tCand); err != nil {
		t.Fatal(err)
	}

	// Model returns update with id=null referencing c1. Candidate must NOT be cleared and job must NOT be done.
	sp.kb.executor = kbTestCompletion(func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
		return json.RawMessage(`{
			"note":"Rollout notes",
			"ops":[{"op":"update","id":null,"from":["c1"],"path":["Beta"],"kind":"decision","text":"Use staged rollout with 10% canary","why":"limit blast radius"}]
		}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}

	var status string
	var attempt int
	if err := sp.db.QueryRow(`SELECT status, attempt FROM kb_jobs WHERE object_id='topic-null-id' AND lane=?`, kbLaneTopicMerge).Scan(&status, &attempt); err != nil {
		t.Fatal(err)
	}
	if status != kbJobPending || attempt != 1 {
		t.Fatalf("update with id=null must backoff for retry instead of done: status=%s attempt=%d", status, attempt)
	}
	pending, err := loadKBTopicPending(sp.db, "topic-null-id", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].SourceID != "src-d" {
		t.Fatalf("candidate must remain pending after null-id update, got %+v", pending)
	}
	pts, err := loadKBTopicPoints(sp.db, "topic-null-id")
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 1 || pts[0].Text != "Use staged rollout" || len(pts[0].Sources) != 1 || pts[0].Sources[0].ID != "src-a" {
		t.Fatalf("existing point must not be guessed/mutated on null-id update: %+v", pts)
	}
	var rejReasons string
	if err := sp.db.QueryRow(`SELECT reasons_json FROM kb_point_rejections WHERE object_id='topic-null-id' ORDER BY id DESC LIMIT 1`).Scan(&rejReasons); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rejReasons, "invalid_merge_update_target") {
		t.Fatalf("expected invalid_merge_update_target rejection reason, got %s", rejReasons)
	}

	// Unit check: missing target (p999) and dropped target both reject their referenced candidates,
	// while a candidate absent from every from is deliberately skipped and not flagged failed.
	batch := []kbTopicPendingRow{
		{RowID: 10, Kind: "fact", Text: "Skip me", SourceKind: "chat", SourceID: "src-e"},
		{RowID: 11, Kind: "fact", Text: "Null target cand", SourceKind: "chat", SourceID: "src-d"},
		{RowID: 12, Kind: "fact", Text: "Missing target cand", SourceKind: "chat", SourceID: "src-d"},
		{RowID: 13, Kind: "fact", Text: "Dropped target cand", SourceKind: "chat", SourceID: "src-d"},
	}
	_, _, failed, reasons := applyKBTopicMergeOpsWithRejections(pts, batch, []kbTopicMergeOp{
		{Op: "update", ID: "", From: []string{"c2"}, Text: "x"},
		{Op: "update", ID: "p999", From: []string{"c3"}, Text: "y"},
		{Op: "drop", ID: "p1"},
		{Op: "update", ID: "p1", From: []string{"c4"}, Text: "z"},
	}, 2)
	if failed[10] {
		t.Fatalf("deliberately skipped candidate c1 (RowID 10) must not be marked failed: %+v", failed)
	}
	for _, wantID := range []int64{11, 12, 13} {
		if !failed[wantID] {
			t.Fatalf("expected candidate RowID %d marked failed, got %+v", wantID, failed)
		}
	}
	if reasons["invalid_merge_update_target"] != 3 {
		t.Fatalf("invalid_merge_update_target count = %d, want 3", reasons["invalid_merge_update_target"])
	}
}

func TestKBTopicMergeAddNullTextAppliesWhyIndependently(t *testing.T) {
	batch := []kbTopicPendingRow{{
		RowID: 1, Path: []string{"Ops"}, Kind: "fact", Text: "candidate text", Why: "candidate cause",
		When: "2026-12-20", SourceKind: "chat", SourceID: "src-a", SourceDay: "2026-12-20", CreatedAt: 100,
	}}
	cases := []struct {
		name    string
		whyJSON string
		wantWhy string
	}{
		{name: "null_why", whyJSON: "null", wantWhy: ""},
		{name: "empty_why", whyJSON: `""`, wantWhy: ""},
		{name: "explicit_why", whyJSON: `"new cause"`, wantWhy: "new cause"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ops []kbTopicMergeOp
			raw := `[{"op":"add","id":null,"from":["c1"],"path":null,"kind":null,"text":null,"why":` + tc.whyJSON + `}]`
			if err := json.Unmarshal([]byte(raw), &ops); err != nil {
				t.Fatal(err)
			}
			out, _, failed, _ := applyKBTopicMergeOpsWithRejections(nil, batch, ops, 1)
			if len(failed) != 0 {
				t.Fatalf("unexpected failed rows: %+v", failed)
			}
			if len(out) != 1 {
				t.Fatalf("expected 1 point, got %d", len(out))
			}
			got := out[0]
			if got.Kind != "fact" || got.Text != "candidate text" || got.Why != tc.wantWhy {
				t.Fatalf("got point (kind=%q text=%q why=%q), want (fact, candidate text, %q)", got.Kind, got.Text, got.Why, tc.wantWhy)
			}
			if len(got.Sources) != 1 || got.Sources[0].Evidence == nil || got.Sources[0].Evidence.Why != "candidate cause" {
				t.Fatalf("candidate original why must stay preserved in source evidence: %+v", got.Sources)
			}
		})
	}

	// Internal projection-to-add must still retain the candidate's own why verbatim.
	proj := []kbStoredTopicPoint{{ID: "p1", Kind: "fact", Text: "Projected", Why: "Hidden", projected: true}}
	out, _, failed, _ := applyKBTopicMergeOpsWithRejections(proj, batch, []kbTopicMergeOp{
		{Op: "update", ID: "p1", From: []string{"c1"}, Text: "Model rewrite"},
	}, 2)
	if len(failed) != 0 || len(out) != 1 || out[0].Text != "candidate text" || out[0].Why != "candidate cause" {
		t.Fatalf("internal projection-to-add must keep candidate text and why verbatim: out=%+v failed=%+v", out, failed)
	}
}

func TestKBUpgradeRecentProjectsDoNotTriggerStartupModelCalls(t *testing.T) {
	sp := kbB3TestSuper(t)
	in := sp.kb.ingest
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }

	seedKBNode(t, sp, "src-chat", kbKindChat, "Chat")
	for i := range 6 {
		id := fmt.Sprintf("auto-project-recent-%d", i)
		seedAutoProject(t, sp, id, id, kbEntityMeta{
			DistillMark:   "1",
			DistillAt:     now.Add(-10 * time.Minute).Unix(),
			ProjectStatus: "active",
		})
		if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,entry_text,created_at) VALUES(?,'src-chat','old',?),(?,'src-chat','new',?)`,
			id, now.Add(-15*time.Minute).Unix(), id, now.Add(-time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate upgrading from pre-single-pass schema.
	for _, q := range []string{
		`ALTER TABLE kb_entity_meta DROP COLUMN covered_offset`,
		`ALTER TABLE kb_entity_meta DROP COLUMN compress_mode`,
		`ALTER TABLE kb_project_log DROP COLUMN distilled`,
		`DROP TABLE IF EXISTS kb_point_rejections`,
	} {
		if _, err := sp.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
		t.Fatal(err)
	}

	calls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
		if r.Lane == kbLaneTopic {
			calls++
		}
		return json.RawMessage(`{"points":[]}`), nil
	})
	for tick := 1; tick <= 3; tick++ {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(context.Background(), 10); err != nil {
			t.Fatal(err)
		}
		if calls != 0 {
			t.Fatalf("tick %d: upgrade triggered %d premature project topic calls, want 0", tick, calls)
		}
	}
}

func TestKBLegacyRollbackRespectsChatTopicCooldown(t *testing.T) {
	sp := kbB3TestSuper(t)
	in := sp.kb.ingest
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	sp.kb.settings.LegacyExtract = true

	ev := kbEvent{Source: "ext:larkx", Ref: "rollback-dm", ChatName: "Chat", MsgID: "1", ChatKind: "dm", At: now, Text: "First batch fact"}
	compressCalls, topicCalls := 0, 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
		switch r.Lane {
		case kbLaneCompress:
			compressCalls++
			return json.RawMessage(fmt.Sprintf(`{"summary":"Summary #%d","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`, compressCalls)), nil
		case kbLaneTopic:
			topicCalls++
			return json.RawMessage(`{"points":[]}`), nil
		default:
			return json.RawMessage(`{}`), nil
		}
	})

	runBatch := func(msgID, text string) {
		ev.MsgID, ev.Text, ev.At = msgID, text, now
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(context.Background(), 10); err != nil {
			t.Fatal(err)
		}
		now = now.Add(kbCompressQuietWindow + time.Minute)
		for range 2 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(context.Background(), 10); err != nil {
				t.Fatal(err)
			}
		}
	}

	runBatch("1", "First batch fact")
	if compressCalls != 1 || topicCalls != 1 {
		t.Fatalf("epoch 1: compress=%d topic=%d, want 1/1", compressCalls, topicCalls)
	}
	runBatch("2", "Second batch 11 minutes later")
	if compressCalls != 2 || topicCalls != 1 {
		t.Fatalf("epoch 2 inside 12h cooldown: compress=%d topic=%d, want 2/1", compressCalls, topicCalls)
	}
	// Once past kbTopicChatDistillCooldown, legacy topic distillation runs again.
	now = now.Add(kbTopicChatDistillCooldown + time.Minute)
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if topicCalls != 2 {
		t.Fatalf("after 12h cooldown: topic=%d, want 2", topicCalls)
	}
}

func TestKBPersonPagesTrustModelAcrossLanguagesWithoutWordLists(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	existingHash, err := sp.kb.store.hashHandle("ext:larkx", "u_existing_keep")
	if err != nil {
		t.Fatal(err)
	}
	existingID := "auto-person-" + existingHash
	seedKBNode(t, sp, existingID, kbKindPerson, "ExistingUser")
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: existingID, Note: "原有负责人角色"}); err != nil {
		t.Fatal(err)
	}

	// Cover all three prompt qualification paths across Chinese, English, and Japanese:
	//   1) clear owned deliverable/module (including the four phrasing variants that word lists broke)
	//   2) explicit ongoing role
	//   3) sustained direct collaboration with the user (even with no title/role keyword)
	// plus structural rejections (omitted, empty note, bot, non-speaking ghost).
	for _, ev := range []kbEvent{
		{Source: "ext:larkx", Ref: "dm-existing-2", ChatName: "Existing DM", MsgID: "m1", Sender: "ExistingUser", SenderID: "u_existing_keep", ChatKind: "dm", At: base, Text: "同步一下进展"},
		{Source: "ext:larkx", Ref: "dm-empty", ChatName: "Empty Note DM", MsgID: "m2", Sender: "EmptyNotePeer", SenderID: "u_empty", ChatKind: "dm", At: base, Text: "路过"},
		// 1) Owned deliverable / module (zh, zh, ja, en)
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m3", Sender: "RelayOwner", SenderID: "u_relay_owner", ChatKind: "group", Mentioned: true, At: base, Text: "我负责消息转发模块"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m4", Sender: "ReminderOwner", SenderID: "u_reminder_owner", ChatKind: "group", Mentioned: true, At: base.Add(time.Second), Text: "我负责日程提醒服务"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m5", Sender: "TransferOwnerJP", SenderID: "u_jp_owner", ChatKind: "group", Mentioned: true, At: base.Add(2 * time.Second), Text: "データ転送基盤の開発担当です"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m6", Sender: "PipelineOwnerEN", SenderID: "u_en_owner", ChatKind: "group", Mentioned: true, At: base.Add(3 * time.Second), Text: "I manage the release pipeline"},
		// 2) Explicit ongoing role (zh, en, ja)
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m7", Sender: "RolePeerZH", SenderID: "u_role_zh", ChatKind: "group", Mentioned: true, At: base.Add(4 * time.Second), Text: "安全评审归口"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m8", Sender: "RolePeerEN", SenderID: "u_role_en", ChatKind: "group", Mentioned: true, At: base.Add(5 * time.Second), Text: "Standing release captain for weekly cuts"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m9", Sender: "RolePeerJP", SenderID: "u_role_jp", ChatKind: "group", Mentioned: true, At: base.Add(6 * time.Second), Text: "定例リリースレビューの窓口"},
		// 3) Sustained direct collaboration with the user (no title/role word needed, zh, en, ja)
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m10", Sender: "CollabPeerZH", SenderID: "u_collab_zh", ChatKind: "group", Mentioned: true, At: base.Add(7 * time.Second), Text: "每周一起核对灰度数据"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m11", Sender: "CollabPeerEN", SenderID: "u_collab_en", ChatKind: "group", Mentioned: true, At: base.Add(8 * time.Second), Text: "Pairs with me every sprint on rollout checks"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m12", Sender: "CollabPeerJP", SenderID: "u_collab_jp", ChatKind: "group", Mentioned: true, At: base.Add(9 * time.Second), Text: "私と毎スプリント一緒に検証を進めている"},
		// Omitted casual participant & bot
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m13", Sender: "CasualOmitted", SenderID: "u_omitted", ChatKind: "group", Mentioned: true, At: base.Add(10 * time.Second), Text: "收到"},
		{Source: "ext:larkx", Ref: "grp-release", ChatName: "Release Group", MsgID: "m14", Sender: "CI Bot", SenderID: "u_bot", ChatKind: "group", Mentioned: true, At: base.Add(11 * time.Second), Text: "Build green"},
	} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 20); err != nil {
		t.Fatal(err)
	}

	// Raw ingest must never passively create new person pages.
	var afterIngest int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='person'`).Scan(&afterIngest); err != nil || afterIngest != 1 {
		t.Fatalf("after raw ingest want 1 existing person, got %d (err=%v)", afterIngest, err)
	}

	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + time.Minute) }
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		switch {
		case strings.Contains(req.User, "Existing DM"):
			return json.RawMessage(`{
				"summary":"常规跟进","one_line":"跟进","importance":"P2","relevance":50,"tags":[],"projects":[],
				"people":[],
				"points":[]
			}`), nil
		case strings.Contains(req.User, "Empty Note DM"):
			return json.RawMessage(`{
				"summary":"路过","one_line":"路过","importance":"P3","relevance":20,"tags":[],"projects":[],
				"people":[{"name":"EmptyNotePeer","note":"   "}],
				"points":[]
			}`), nil
		default:
			return json.RawMessage(`{
				"summary":"发布分工","one_line":"发布分工","importance":"P1","relevance":85,"tags":[],"projects":[],
				"people":[
					{"name":"RelayOwner","note":"负责消息转发模块"},
					{"name":"ReminderOwner","note":"负责日程提醒服务"},
					{"name":"TransferOwnerJP","note":"データ転送基盤の開発担当"},
					{"name":"PipelineOwnerEN","note":"Manages the release pipeline"},
					{"name":"RolePeerZH","note":"长期担任安全评审归口人"},
					{"name":"RolePeerEN","note":"Standing release captain for weekly cuts"},
					{"name":"RolePeerJP","note":"定例リリースレビューの継続窓口"},
					{"name":"CollabPeerZH","note":"每周和我一起核对灰度与回滚指标"},
					{"name":"CollabPeerEN","note":"Works with me every sprint on rollout checks"},
					{"name":"CollabPeerJP","note":"私と毎スプリント一緒に検証を進めている"},
					{"name":"CI Bot","note":"Runs CI builds"},
					{"name":"GhostMention","note":"Mentioned without speaking"}
				],
				"points":[]
			}`), nil
		}
	})
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}

	rows, err := sp.db.Query(`SELECT title, status FROM kb_objects WHERE kind='person' ORDER BY title`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var title, status string
		if err := rows.Scan(&title, &status); err != nil {
			t.Fatal(err)
		}
		got[title] = status
	}
	wantTitles := []string{
		"CollabPeerEN", "CollabPeerJP", "CollabPeerZH",
		"ExistingUser",
		"PipelineOwnerEN", "RelayOwner", "ReminderOwner",
		"RolePeerEN", "RolePeerJP", "RolePeerZH",
		"TransferOwnerJP",
	}
	if len(got) != len(wantTitles) {
		t.Fatalf("unexpected person pages: %+v (want %v)", got, wantTitles)
	}
	for _, want := range wantTitles {
		if got[want] != kbObjectActive {
			t.Fatalf("missing active person page %q in %+v", want, got)
		}
	}
	existingMeta, err := loadKBEntityMeta(sp.db, existingID)
	if err != nil {
		t.Fatal(err)
	}
	if existingMeta.Note != "原有负责人角色" {
		t.Fatalf("existing person note altered when omitted from compress: got %q", existingMeta.Note)
	}
}

func TestKBQueuedLegacyProjectTopicJobContinuesRemainingSlices(t *testing.T) {
	sp := kbB3TestSuper(t)
	in := sp.kb.ingest
	seedAutoProject(t, sp, "auto-project-queued-slice", "SliceProj", kbEntityMeta{})
	seedKBNode(t, sp, "chat-slice", kbKindChat, "SliceChat")
	for i := 0; i < 40; i++ {
		if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
			VALUES('auto-project-queued-slice','chat-slice','SliceChat',?,?,?)`,
			fmt.Sprint(i), strings.Repeat("记", 100)+fmt.Sprintf("marker%02d", i), 1700000000+i); err != nil {
			t.Fatal(err)
		}
	}
	// Pre-upgrade queued total-count job.
	if err := in.enqueueJob(kbLaneTopic, "auto-project-queued-slice", "log:40"); err != nil {
		t.Fatal(err)
	}
	seen := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
		seen += strings.Count(r.User, "marker")
		return json.RawMessage(`{"points":[]}`), nil
	})
	for range 5 {
		if err := in.scheduleProjectTopicDistill(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(context.Background(), 10); err != nil {
			t.Fatal(err)
		}
	}
	if seen != 40 {
		t.Fatalf("remaining slices stalled after legacy log:40 done: seen=%d want 40", seen)
	}
	meta, err := loadKBEntityMeta(sp.kb.db, "auto-project-queued-slice")
	if err != nil {
		t.Fatal(err)
	}
	if meta.DistillMark != "40" {
		t.Fatalf("distill_mark = %q, want 40", meta.DistillMark)
	}

	// Verify a pre-upgrade FAILED legacy log:N job still blocks re-enqueuing until explicit retry.
	seedAutoProject(t, sp, "auto-project-failed-legacy", "FailedProj", kbEntityMeta{})
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES('auto-project-failed-legacy','chat-slice','SliceChat','h1','failed line',1700000000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at)
		VALUES('legacy-failed-1',?,'auto-project-failed-legacy','topic:auto-project-failed-legacy:log:1','failed','log:1','prior failure',1700000000,1700000000)`,
		kbLaneTopic); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	var newPending int
	if err := sp.kb.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id='auto-project-failed-legacy' AND status='pending'`).Scan(&newPending); err != nil {
		t.Fatal(err)
	}
	if newPending != 0 {
		t.Fatalf("pre-upgrade failed log:1 job must not be silently re-enqueued, got %d pending", newPending)
	}
}

func TestKBQueuedLegacyTopicJobStaleOnNewMessageStillDistillsPriorFacts(t *testing.T) {
	for _, fromPreUpgradeSchema := range []bool{false, true} {
		name := "runtime_switch"
		if fromPreUpgradeSchema {
			name = "pre_upgrade_schema_migration"
		}
		t.Run(name, func(t *testing.T) {
			sp := kbB3TestSuper(t)
			in := sp.kb.ingest
			now := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
			sp.kb.clock = func() time.Time { return now }
			sp.kb.settings.LegacyExtract = true

			ev := kbEvent{Source: "ext:larkx", Ref: "stale-race-dm", ChatName: "Chat", MsgID: "1", ChatKind: "dm", At: now, Text: "ALPHA_BEFORE_SWITCH"}
			compressCalls, topicCalls := 0, 0
			sp.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
				switch r.Lane {
				case kbLaneCompress:
					compressCalls++
					if compressCalls == 1 {
						return json.RawMessage(`{"summary":"ALPHA_BEFORE_SWITCH","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
					}
					return json.RawMessage(`{"summary":"ALPHA_BEFORE_SWITCH\nhello","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],"points":[]}`), nil
				case kbLaneTopic:
					topicCalls++
					if !strings.Contains(r.User, "ALPHA_BEFORE_SWITCH") {
						t.Errorf("topic distill prompt missing pre-switch fact: %s", r.User)
					}
					return json.RawMessage(`{"points":[{"topic":"Alpha","path":[],"kind":"fact","text":"ALPHA_BEFORE_SWITCH","why":"","when":"2026-12-24"}]}`), nil
				default:
					return json.RawMessage(`{}`), nil
				}
			})
			tick := func() {
				if err := in.scheduleGeneration(); err != nil {
					t.Fatal(err)
				}
				if err := in.runDueJobs(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
			}
			ingest := func(msgID, text string) {
				ev.MsgID, ev.Text, ev.At = msgID, text, now
				if err := in.enqueue(ev); err != nil {
					t.Fatal(err)
				}
				if err := in.drainDue(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				now = now.Add(kbCompressQuietWindow + time.Minute)
			}

			ingest("1", "ALPHA_BEFORE_SWITCH")
			tick()
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			var pendingAtSwitch int
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='pending'`).Scan(&pendingAtSwitch); err != nil {
				t.Fatal(err)
			}
			if pendingAtSwitch != 1 {
				t.Fatalf("expected 1 pending topic job before switch, got %d", pendingAtSwitch)
			}

			if fromPreUpgradeSchema {
				for _, q := range []string{
					`ALTER TABLE kb_entity_meta DROP COLUMN covered_offset`,
					`ALTER TABLE kb_entity_meta DROP COLUMN compress_mode`,
					`ALTER TABLE kb_project_log DROP COLUMN distilled`,
					`DROP TABLE IF EXISTS kb_point_rejections`,
				} {
					if _, err := sp.db.Exec(q); err != nil {
						t.Fatal(err)
					}
				}
				if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
					t.Fatal(err)
				}
			}

			// Switch to single-pass and deliver a new message before the queued topic job executes.
			sp.kb.settings.LegacyExtract = false
			ingest("2", "hello")
			for range 3 {
				tick()
			}
			now = now.Add(24 * time.Hour)
			tick()

			var done, stale int
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane='topic' AND status='done'`).Scan(&done); err != nil {
				t.Fatal(err)
			}
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane='topic' AND last_error='stale input'`).Scan(&stale); err != nil {
				t.Fatal(err)
			}
			if compressCalls != 2 || topicCalls != 1 || done != 1 || stale != 1 {
				t.Fatalf("got compress=%d topic=%d done=%d stale=%d, want 2/1/1/1", compressCalls, topicCalls, done, stale)
			}
			var alphaStored int
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE text='ALPHA_BEFORE_SWITCH'`).Scan(&alphaStored); err != nil {
				t.Fatal(err)
			}
			if alphaStored != 1 {
				t.Fatalf("expected ALPHA_BEFORE_SWITCH stored in topic points, got %d", alphaStored)
			}
		})
	}
}

func TestKBSinglePassCompletedSourceRepairsLegacyMixedPoint(t *testing.T) {
	f := newKBRepairFixture(t)
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	f.kb.clock = func() time.Time { return now }
	in := f.kb.ingest

	ev := kbEvent{Source: "ext:larkx", Ref: "repair-visible-room", ChatName: "Visible Room", MsgID: "m1", ChatKind: "dm", At: now, Text: "Visible source claim"}
	f.check(in.enqueue(ev))
	f.check(in.drainDue(context.Background(), 1))
	visibleID := kbObjectIDFor(ev)

	// Legacy mixed point with two evidence-less sources (hidden + visibleID).
	refs, err := json.Marshal([]kbMapSourceRef{{ID: "hidden", Kind: kbKindChat}, {ID: visibleID, Kind: kbKindChat}})
	f.check(err)
	f.exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at)
		VALUES('topic','p1','fact','shared legacy claim',?,1,1)`, string(refs))

	// Complete single-pass compression on visibleID (leaving compress_mode="", distill_mark=output_hash).
	f.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
		if r.Lane == kbLaneCompress {
			return json.RawMessage(`{"summary":"Visible source claim","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],"points":[]}`), nil
		}
		return json.RawMessage(`{"points":[]}`), nil
	})
	now = now.Add(kbCompressQuietWindow + time.Minute)
	for range 3 {
		f.check(in.scheduleGeneration())
		f.check(in.runDueJobs(context.Background(), 10))
	}
	meta, err := loadKBEntityMeta(f.db, visibleID)
	f.check(err)
	if meta.CompressMode != "" {
		t.Fatalf("expected completed single-pass compress_mode empty, got %q", meta.CompressMode)
	}
	var compressDone int
	f.check(f.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id=? AND lane='compress' AND status='done'`, visibleID).Scan(&compressDone))
	if compressDone != 1 {
		t.Fatalf("expected completed compress job for visible source, got %d", compressDone)
	}

	// Hide sibling source; reconciliation must enqueue a topic repair job for visibleID.
	f.exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden'`)
	for range 3 {
		f.check(in.reconcileMaterializedFiles())
		f.check(in.scheduleGeneration())
	}
	var repairs int
	f.check(f.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id=? AND lane='topic' AND status='pending' AND job_id LIKE 'repair:%'`, visibleID).Scan(&repairs))
	if repairs != 1 {
		t.Fatalf("completed single-pass source must enqueue 1 repair job when mixed sibling becomes hidden, got %d", repairs)
	}
}

// TestKBModeSwitchBothDirectionsWithMidwayRestart verifies the unified
// upgrade/rollback/mode-switch job rule across real SQLite close & engine
// restarts in both directions:
//   - work already queued or half-done finishes exactly once in its started mode,
//   - finished content is never re-extracted on restart or mode switch,
//   - switching either direction neither repeats nor strands any job.
func TestKBModeSwitchBothDirectionsWithMidwayRestart(t *testing.T) {
	openEnv := func(dir string, first bool) (*Super, func(method, path string, body any) *httptest.ResponseRecorder, func()) {
		t.Helper()
		dbPath := filepath.Join(dir, "herd.db")
		var (
			db  *sql.DB
			err error
		)
		if first {
			db, err = openFreshTestDB(dbPath)
		} else {
			db, err = openDB(dbPath)
		}
		if err != nil {
			t.Fatalf("open db (first=%v): %v", first, err)
		}
		st, err := loadState(db)
		if err != nil {
			db.Close()
			t.Fatalf("loadState: %v", err)
		}
		srv := &Server{token: "test-tok", home: dir, web: fstest.MapFS{}}
		sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}}
		srv.setSuper(sp)
		engine, err := newKBEngine(sp)
		if err != nil {
			db.Close()
			t.Fatalf("newKBEngine: %v", err)
		}
		sp.kb = engine
		mux := http.NewServeMux()
		srv.extRoutes(mux)
		srv.kbRoutes(mux)
		srv.superRoutes(mux)
		call := func(method, path string, body any) *httptest.ResponseRecorder {
			var rd *bytes.Reader
			if body != nil {
				b, _ := json.Marshal(body)
				rd = bytes.NewReader(b)
			} else {
				rd = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(method, path, rd)
			req.Header.Set("Authorization", "Bearer test-tok")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			return rec
		}
		if !first {
			sp.kb.start()
			if !sp.kbOn() {
				sp.kb.stop()
				db.Close()
				t.Fatal("reopened KB engine did not reach on state from persisted settings")
			}
			sp.kb.cancel()
			sp.kb.wg.Wait()
		}
		cleanup := func() {
			sp.kb.stop()
			db.Close()
		}
		return sp, call, cleanup
	}

	setMode := func(call func(string, string, any) *httptest.ResponseRecorder, sp *Super, legacy bool) {
		t.Helper()
		cur := sp.kb.currentSettings()
		res := call("POST", "/api/super/kb/settings", map[string]any{
			"enabled":        true,
			"auto_fade":      cur.AutoFade,
			"version":        cur.Version,
			"legacy_extract": legacy,
		})
		if res.Code != http.StatusOK {
			t.Fatalf("POST /api/super/kb/settings legacy=%v: %d %s", legacy, res.Code, res.Body.String())
		}
	}

	longBody := strings.Repeat("A", kbJobInputMaxBytes+2048) + " TAIL_MARKER_END"

	t.Run("legacy_to_single_pass_with_midway_restart", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

		sp, call, closeEnv := openEnv(dir, true)
		closed := false
		defer func() {
			if !closed {
				closeEnv()
			}
		}()
		setMode(call, sp, true)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		sp.kb.clock = func() time.Time { return now }
		in := sp.kb.ingest

		// 1) Finished legacy chat (must never re-run after switch/restart).
		doneEv := kbEvent{Source: "ext:larkx", Ref: "done-legacy-dm", ChatName: "DoneLegacyChat", MsgID: "d1", ChatKind: "dm", At: now, Text: "Already finished legacy fact"}
		// 2) Multi-chunk legacy chat (chunk 1 runs before switch/restart, chunk 2 after).
		chunkEv := kbEvent{Source: "ext:larkx", Ref: "chunk-legacy-dm", ChatName: "ChunkLegacyChat", MsgID: "c1", ChatKind: "dm", At: now, Text: longBody}
		// 3) Queued legacy topic chat that receives a new message right after switch.
		staleEv := kbEvent{Source: "ext:larkx", Ref: "queued-topic-dm", ChatName: "QueuedTopicChat", MsgID: "q1", ChatKind: "dm", At: now, Text: "PRIOR_LEGACY_FACT"}
		for _, ev := range []kbEvent{doneEv, chunkEv, staleEv} {
			if err := in.enqueue(ev); err != nil {
				t.Fatal(err)
			}
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		chunkID := kbObjectIDFor(chunkEv)

		// 4) Legacy project with 40 log rows and a pre-upgrade queued log:40 job.
		seedAutoProject(t, sp, "auto-project-restart-slice", "SliceRestartProj", kbEntityMeta{})
		seedKBNode(t, sp, "chat-src-restart", kbKindChat, "RestartSrc")
		for i := 0; i < 40; i++ {
			if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
				VALUES('auto-project-restart-slice','chat-src-restart','RestartSrc',?,?,?)`,
				fmt.Sprint(i), strings.Repeat("记", 100)+fmt.Sprintf("item%02d", i), now.Unix()+int64(i)); err != nil {
				t.Fatal(err)
			}
		}
		if err := in.enqueueJob(kbLaneTopic, "auto-project-restart-slice", "log:40"); err != nil {
			t.Fatal(err)
		}

		counts := map[string]int{}
		seenProjectItems := 0
		chunk2SawTail := false
		chunk2SawPoints := false
		makeExec := func() kbModelExecutor {
			return kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
				switch {
				case strings.Contains(r.User, "DoneLegacyChat"):
					counts["done:"+r.Lane]++
					if r.Lane == kbLaneCompress {
						return json.RawMessage(`{"summary":"DoneLegacy summary","one_line":"done","importance":"P2","relevance":60,"tags":[],"projects":[],"people":[]}`), nil
					}
					return json.RawMessage(`{"points":[{"topic":"DoneLegacy","path":[],"kind":"fact","text":"DoneLegacy fact","why":"","when":"2026-12-25"}]}`), nil
				case strings.Contains(r.User, "ChunkLegacyChat"):
					counts["chunk:"+r.Lane]++
					if r.Lane == kbLaneCompress {
						if counts["chunk:"+kbLaneCompress] == 2 {
							chunk2SawTail = strings.Contains(r.User, "TAIL_MARKER_END")
							chunk2SawPoints = strings.Contains(r.System, "- points：")
						}
						return json.RawMessage(`{"summary":"ChunkLegacy summary","one_line":"chunk","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
					}
					return json.RawMessage(`{"points":[{"topic":"ChunkLegacy","path":[],"kind":"fact","text":"ChunkLegacy combined fact","why":"","when":"2026-12-25"}]}`), nil
				case strings.Contains(r.User, "QueuedTopicChat"):
					counts["queued:"+r.Lane]++
					if r.Lane == kbLaneCompress {
						return json.RawMessage(`{"summary":"PRIOR_LEGACY_FACT\nfollowup","one_line":"queued","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
					}
					return json.RawMessage(`{"points":[{"topic":"QueuedTopic","path":[],"kind":"fact","text":"PRIOR_LEGACY_FACT","why":"","when":"2026-12-25"}]}`), nil
				case strings.Contains(r.User, "SliceRestartProj"):
					counts["proj:"+r.Lane]++
					seenProjectItems += strings.Count(r.User, "item")
					return json.RawMessage(`{"points":[]}`), nil
				default:
					return json.RawMessage(`{"note":"ok","ops":[]}`), nil
				}
			})
		}

		sp.kb.executor = makeExec()
		now = now.Add(kbCompressQuietWindow + time.Minute)
		// Tick 1: compresses DoneLegacyChat, ChunkLegacyChat (chunk 1 only), QueuedTopicChat, and runs SliceRestartProj slice 1 (17/40).
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}
		// Schedule legacy topic jobs for DoneLegacyChat and QueuedTopicChat; run ONLY DoneLegacyChat's topic job so ChunkLegacyChat chunk 2 and QueuedTopicChat topic stay pending.
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		doneID := kbObjectIDFor(doneEv)
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=? WHERE status='pending' AND NOT (lane=? AND object_id=?)`, time.Now().Unix()+3600, kbLaneTopic, doneID); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=0 WHERE status='pending'`); err != nil {
			t.Fatal(err)
		}

		// Verify midway state before restart: ChunkLegacyChat has partial=1, compress_mode=legacy, offset>0; SliceRestartProj at 17/40.
		chunkMeta, err := loadKBEntityMeta(sp.db, chunkID)
		if err != nil {
			t.Fatal(err)
		}
		if chunkMeta.CompressMode != kbCompressModeLegacy || chunkMeta.CoveredOffset == 0 {
			t.Fatalf("midway chunk meta = %+v, want legacy mode with offset>0", chunkMeta)
		}
		if seenProjectItems != 17 {
			t.Fatalf("midway project slice items = %d, want 17", seenProjectItems)
		}

		// Persist switch to single-pass, simulate an in-flight crash (expired running lease on chunk 2), and close SQLite.
		setMode(call, sp, false)
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET status=?, lease_until=? WHERE object_id=? AND lane=? AND status=?`,
			kbJobRunning, time.Now().Unix()-10, chunkID, kbLaneCompress, kbJobPending); err != nil {
			t.Fatal(err)
		}
		closeEnv()
		closed = true

		// Real restart onto the same SQLite DB.
		sp, call, closeEnv = openEnv(dir, false)
		closed = false
		if !sp.kb.singlePassExtract() {
			t.Fatal("expected single-pass mode persisted across restart")
		}
		sp.kb.clock = func() time.Time { return now }
		sp.kb.executor = makeExec()
		in = sp.kb.ingest

		// New message arrives on QueuedTopicChat before its queued legacy topic job runs.
		staleEv.MsgID, staleEv.Text, staleEv.At = "q2", "followup", now
		if err := in.enqueue(staleEv); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		now = now.Add(kbCompressQuietWindow + time.Minute)
		for range 4 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}
		// Advance past the 30-minute project quiet gate so the final 6 (<8) rows drain to 40/40.
		now = now.Add(kbTopicProjectDistillQuiet + time.Minute)
		for range 2 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}

		if counts["done:compress"] != 1 || counts["done:topic"] != 1 {
			t.Fatalf("finished legacy chat re-ran across switch/restart: %+v", counts)
		}
		if counts["chunk:compress"] != 2 || counts["chunk:topic"] != 1 || !chunk2SawTail || chunk2SawPoints {
			t.Fatalf("half-done legacy chunk failed after restart: counts=%+v sawTail=%v sawPoints=%v", counts, chunk2SawTail, chunk2SawPoints)
		}
		if counts["queued:compress"] != 2 || counts["queued:topic"] != 1 {
			t.Fatalf("queued legacy topic chat failed after restart+new message: counts=%+v", counts)
		}
		if seenProjectItems != 40 {
			t.Fatalf("project slices after restart saw %d items, want 40", seenProjectItems)
		}

		// Switch BACK to legacy, restart again, advance 24h, and verify zero repeats.
		setMode(call, sp, true)
		closeEnv()
		closed = true
		sp, call, closeEnv = openEnv(dir, false)
		closed = false
		if sp.kb.singlePassExtract() {
			t.Fatal("expected legacy_extract=true persisted across second restart")
		}
		now = now.Add(24 * time.Hour)
		sp.kb.clock = func() time.Time { return now }
		sp.kb.executor = makeExec()
		in = sp.kb.ingest
		beforeCounts := fmt.Sprint(counts)
		for range 3 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}
		if fmt.Sprint(counts) != beforeCounts {
			t.Fatalf("switching back to legacy after completion repeated work: before=%s after=%+v", beforeCounts, counts)
		}
	})

	t.Run("single_pass_to_legacy_with_midway_restart", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

		sp, call, closeEnv := openEnv(dir, true)
		closed := false
		defer func() {
			if !closed {
				closeEnv()
			}
		}()
		setMode(call, sp, false)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		sp.kb.clock = func() time.Time { return now }
		in := sp.kb.ingest

		doneEv := kbEvent{Source: "ext:larkx", Ref: "done-sp-dm", ChatName: "DoneSingleChat", MsgID: "s1", ChatKind: "dm", At: now, Text: "Single-pass finished fact"}
		chunkEv := kbEvent{Source: "ext:larkx", Ref: "chunk-sp-dm", ChatName: "ChunkSingleChat", MsgID: "c1", ChatKind: "dm", At: now, Text: longBody}
		for _, ev := range []kbEvent{doneEv, chunkEv} {
			if err := in.enqueue(ev); err != nil {
				t.Fatal(err)
			}
		}
		if err := in.drainDue(ctx, 10); err != nil {
			t.Fatal(err)
		}
		chunkID := kbObjectIDFor(chunkEv)

		counts := map[string]int{}
		chunk2SawTail := false
		chunk2SawPoints := false
		makeExec := func() kbModelExecutor {
			return kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
				switch {
				case strings.Contains(r.User, "DoneSingleChat"):
					counts["done:"+r.Lane]++
					return json.RawMessage(`{
						"summary":"DoneSingle summary","one_line":"done","importance":"P1","relevance":80,"tags":[],
						"projects":[{"name":"SingleProj","kind":"short","aliases":[],"update":"single-pass log entry","my_role":""}],
						"people":[],
						"points":[{"topic":"DoneSingle","path":[],"kind":"fact","text":"DoneSingle fact","why":"","when":"2026-12-26"}]
					}`), nil
				case strings.Contains(r.User, "ChunkSingleChat"):
					counts["chunk:"+r.Lane]++
					if r.Lane == kbLaneCompress && counts["chunk:"+kbLaneCompress] == 2 {
						chunk2SawTail = strings.Contains(r.User, "TAIL_MARKER_END")
						chunk2SawPoints = strings.Contains(r.System, "- points：")
					}
					return json.RawMessage(`{
						"summary":"ChunkSingle summary","one_line":"chunk","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
						"points":[{"topic":"ChunkSingle","path":[],"kind":"fact","text":"ChunkSingle fact","why":"","when":"2026-12-26"}]
					}`), nil
				case r.Lane == kbLaneProjectRefresh:
					return json.RawMessage(`{"summary":"Proj","one_line":"p","goal":"g","kind":"short","status":"active","importance":"P1","relevance":80,"tags":[],"keywords":[]}`), nil
				case r.Lane == kbLaneTopic && strings.Contains(r.User, "SingleProj"):
					counts["proj:"+r.Lane]++
					return json.RawMessage(`{"points":[]}`), nil
				default:
					return json.RawMessage(`{"note":"ok","ops":[]}`), nil
				}
			})
		}

		sp.kb.executor = makeExec()
		now = now.Add(kbCompressQuietWindow + time.Minute)
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 20); err != nil {
			t.Fatal(err)
		}

		chunkMeta, err := loadKBEntityMeta(sp.db, chunkID)
		if err != nil {
			t.Fatal(err)
		}
		if chunkMeta.CompressMode != kbCompressModeSinglePass || chunkMeta.CoveredOffset == 0 {
			t.Fatalf("midway single-pass chunk meta = %+v, want single_pass mode with offset>0", chunkMeta)
		}

		// Persist rollback to legacy, expire chunk 2 running lease, and close SQLite.
		setMode(call, sp, true)
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET status=?, lease_until=? WHERE object_id=? AND lane=? AND status=?`,
			kbJobRunning, time.Now().Unix()-10, chunkID, kbLaneCompress, kbJobPending); err != nil {
			t.Fatal(err)
		}
		closeEnv()
		closed = true

		// Real restart onto the same SQLite DB (now in legacy mode).
		sp, call, closeEnv = openEnv(dir, false)
		closed = false
		if sp.kb.singlePassExtract() {
			t.Fatal("expected legacy mode persisted across restart")
		}
		sp.kb.clock = func() time.Time { return now }
		sp.kb.executor = makeExec()
		in = sp.kb.ingest

		for range 4 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}
		// Advance 24h past legacy topic cooldown to prove neither finished nor resumed single-pass chats get re-distilled.
		now = now.Add(24 * time.Hour)
		for range 3 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}

		if counts["done:compress"] != 1 || counts["done:topic"] != 0 || counts["proj:topic"] != 0 {
			t.Fatalf("finished single-pass chat/project re-ran after rollback+restart: %+v", counts)
		}
		if counts["chunk:compress"] != 2 || counts["chunk:topic"] != 0 || !chunk2SawTail || !chunk2SawPoints {
			t.Fatalf("half-done single-pass chunk failed after rollback+restart: counts=%+v sawTail=%v sawPoints=%v", counts, chunk2SawTail, chunk2SawPoints)
		}

		// Switch BACK to single-pass, restart again, advance 24h, and verify zero repeats.
		setMode(call, sp, false)
		closeEnv()
		closed = true
		sp, call, closeEnv = openEnv(dir, false)
		closed = false
		if !sp.kb.singlePassExtract() {
			t.Fatal("expected single-pass mode persisted across second restart")
		}
		now = now.Add(24 * time.Hour)
		sp.kb.clock = func() time.Time { return now }
		sp.kb.executor = makeExec()
		in = sp.kb.ingest
		beforeCounts := fmt.Sprint(counts)
		for range 3 {
			if err := in.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := in.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}
		if fmt.Sprint(counts) != beforeCounts {
			t.Fatalf("switching back to single-pass repeated work: before=%s after=%+v", beforeCounts, counts)
		}
	})
}

// TestKBUpgradeAllEventOrdersWithRestartAndRollback exhaustively verifies every
// temporal order of the four upgrade-race events:
//   - compress done (ALPHA)
//   - topic pending
//   - new message (HELLO)
//   - upgrade (pre-upgrade schema migration -> single-pass)
//
// Each order includes a real SQLite close + engine restart midway and a switch
// back to legacy_extract=true after completion, proving both the old fact
// (ALPHA) and the new message fact (HELLO) are extracted exactly once, with
// negative controls ensuring settled/cooldown/genuinely-failed archives do not
// trigger startup model calls.
func TestKBUpgradeAllEventOrdersWithRestartAndRollback(t *testing.T) {
	openEnv := func(dir string, first bool) (*Super, func(method, path string, body any) *httptest.ResponseRecorder, func()) {
		t.Helper()
		dbPath := filepath.Join(dir, "herd.db")
		var (
			db  *sql.DB
			err error
		)
		if first {
			db, err = openFreshTestDB(dbPath)
		} else {
			db, err = openDB(dbPath)
		}
		if err != nil {
			t.Fatalf("open db (first=%v): %v", first, err)
		}
		st, err := loadState(db)
		if err != nil {
			db.Close()
			t.Fatalf("loadState: %v", err)
		}
		srv := &Server{token: "test-tok", home: dir, web: fstest.MapFS{}}
		sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}}
		srv.setSuper(sp)
		engine, err := newKBEngine(sp)
		if err != nil {
			db.Close()
			t.Fatalf("newKBEngine: %v", err)
		}
		sp.kb = engine
		mux := http.NewServeMux()
		srv.extRoutes(mux)
		srv.kbRoutes(mux)
		srv.superRoutes(mux)
		call := func(method, path string, body any) *httptest.ResponseRecorder {
			var rd *bytes.Reader
			if body != nil {
				b, _ := json.Marshal(body)
				rd = bytes.NewReader(b)
			} else {
				rd = bytes.NewReader(nil)
			}
			req := httptest.NewRequest(method, path, rd)
			req.Header.Set("Authorization", "Bearer test-tok")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			return rec
		}
		if !first {
			sp.kb.start()
			if !sp.kbOn() {
				sp.kb.stop()
				db.Close()
				t.Fatal("reopened KB engine did not start")
			}
			sp.kb.cancel()
			sp.kb.wg.Wait()
		}
		return sp, call, func() {
			sp.kb.stop()
			db.Close()
		}
	}

	setMode := func(call func(string, string, any) *httptest.ResponseRecorder, sp *Super, legacy bool) {
		t.Helper()
		cur := sp.kb.currentSettings()
		res := call("POST", "/api/super/kb/settings", map[string]any{
			"enabled":        true,
			"auto_fade":      cur.AutoFade,
			"version":        cur.Version,
			"legacy_extract": legacy,
		})
		if res.Code != http.StatusOK {
			t.Fatalf("POST settings legacy=%v: %d %s", legacy, res.Code, res.Body.String())
		}
	}

	downgradeAndUpgrade := func(sp *Super) {
		t.Helper()
		for _, q := range []string{
			`ALTER TABLE kb_entity_meta DROP COLUMN covered_offset`,
			`ALTER TABLE kb_entity_meta DROP COLUMN compress_mode`,
			`ALTER TABLE kb_project_log DROP COLUMN distilled`,
			`DROP TABLE IF EXISTS kb_point_rejections`,
		} {
			if _, err := sp.db.Exec(q); err != nil {
				t.Fatalf("downgrade %q: %v", q, err)
			}
		}
		if err := ensureKBSchema(sp.db, sp.kb.store); err != nil {
			t.Fatalf("upgrade ensureKBSchema: %v", err)
		}
	}

	type orderCase struct {
		name string
		run  func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(legacy bool), ingest func(id, text string), tick func(), now *time.Time)
	}

	orders := []orderCase{
		{
			name: "C_U_M",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick()                   // C done (topic NOT queued yet)
				downgradeAndUpgrade(*sp) // U before topic job queued
				restart(false)           // restart midway in single-pass
				ingest("m2", "HELLO_NEW_FACT")
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_M_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick()                         // C done (topic NOT queued yet)
				ingest("m2", "HELLO_NEW_FACT") // M arrives before topic queued & before upgrade
				downgradeAndUpgrade(*sp)       // U
				restart(false)                 // restart midway in single-pass
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_U_wait_M",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick()                   // C done (topic NOT queued yet)
				downgradeAndUpgrade(*sp) // U
				restart(false)           // restart midway
				for range 2 {
					tick() // ALPHA distills once before M arrives
				}
				ingest("m2", "HELLO_NEW_FACT")
				for range 4 {
					tick() // HELLO runs single-pass inline
				}
			},
		},
		{
			name: "C_M_C2_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C1 done
				ingest("m2", "HELLO_NEW_FACT")
				tick()                   // C2 done (no topic queued yet)
				downgradeAndUpgrade(*sp) // U
				restart(false)
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "M_C_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				for _, msg := range []struct{ id, text string }{{"m1", "ALPHA_OLD_FACT"}, {"m2", "HELLO_NEW_FACT"}} {
					ev := kbEvent{Source: "ext:larkx", Ref: "order-dm", ChatName: "OrderChat", MsgID: msg.id, ChatKind: "dm", At: *now, Text: msg.text}
					if err := (*sp).kb.ingest.enqueue(ev); err != nil {
						t.Fatal(err)
					}
				}
				if err := (*sp).kb.ingest.drainDue(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				*now = (*now).Add(kbCompressQuietWindow + time.Minute)
				tick()                   // C done (no topic queued yet)
				downgradeAndUpgrade(*sp) // U
				restart(false)
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_T_U_M",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C done
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T pending
				}
				downgradeAndUpgrade(*sp) // U
				restart(false)           // restart midway in single-pass before M
				ingest("m2", "HELLO_NEW_FACT")
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_T_M_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C done
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T pending
				}
				ingest("m2", "HELLO_NEW_FACT") // M arrives BEFORE upgrade!
				downgradeAndUpgrade(*sp)       // U with o.input_hash != T.input_hash
				restart(false)                 // real restart midway
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_T_M_Tstale_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C done
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T pending
				}
				// M arrives, T executes and fails with 'stale input' BEFORE upgrade (without compressing M yet).
				ev := kbEvent{Source: "ext:larkx", Ref: "order-dm", ChatName: "OrderChat", MsgID: "m2", ChatKind: "dm", At: *now, Text: "HELLO_NEW_FACT"}
				if err := (*sp).kb.ingest.enqueue(ev); err != nil {
					t.Fatal(err)
				}
				if err := (*sp).kb.ingest.drainDue(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				if err := (*sp).kb.ingest.runDueJobs(context.Background(), 10); err != nil {
					t.Fatal(err) // T fails 'stale input'
				}
				downgradeAndUpgrade(*sp) // U after T already failed 'stale input'
				restart(false)           // real restart midway
				*now = (*now).Add(kbCompressQuietWindow + time.Minute)
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_T_M_Tstale_C2_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C1 done
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T1 pending
				}
				ingest("m2", "HELLO_NEW_FACT")
				tick() // T1 fails 'stale input' AND C2 finishes before T2 is queued!
				downgradeAndUpgrade(*sp)
				restart(false)
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "C_T_U_Tdone_M",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ingest("m1", "ALPHA_OLD_FACT")
				tick() // C done
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T pending
				}
				downgradeAndUpgrade(*sp) // U
				restart(false)           // restart midway
				tick()                   // T completes ALPHA in legacy mode
				ingest("m2", "HELLO_NEW_FACT")
				for range 4 {
					tick() // M runs single-pass inline for HELLO
				}
			},
		},
		{
			name: "M_C_T_U",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				for _, msg := range []struct{ id, text string }{{"m1", "ALPHA_OLD_FACT"}, {"m2", "HELLO_NEW_FACT"}} {
					ev := kbEvent{Source: "ext:larkx", Ref: "order-dm", ChatName: "OrderChat", MsgID: msg.id, ChatKind: "dm", At: *now, Text: msg.text}
					if err := (*sp).kb.ingest.enqueue(ev); err != nil {
						t.Fatal(err)
					}
				}
				if err := (*sp).kb.ingest.drainDue(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				*now = (*now).Add(kbCompressQuietWindow + time.Minute)
				tick() // C done (both ALPHA + HELLO)
				if err := (*sp).kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err) // T pending
				}
				downgradeAndUpgrade(*sp) // U
				restart(false)           // restart midway
				for range 4 {
					tick()
				}
			},
		},
		{
			name: "U_M_C",
			run: func(t *testing.T, sp **Super, call *func(string, string, any) *httptest.ResponseRecorder, restart func(bool), ingest func(string, string), tick func(), now *time.Time) {
				ev := kbEvent{Source: "ext:larkx", Ref: "order-dm", ChatName: "OrderChat", MsgID: "m1", ChatKind: "dm", At: *now, Text: "ALPHA_OLD_FACT"}
				if err := (*sp).kb.ingest.enqueue(ev); err != nil {
					t.Fatal(err)
				}
				if err := (*sp).kb.ingest.drainDue(context.Background(), 10); err != nil {
					t.Fatal(err)
				}
				downgradeAndUpgrade(*sp) // U before any compress ran
				restart(false)           // restart midway
				ingest("m2", "HELLO_NEW_FACT")
				for range 4 {
					tick() // single-pass extracts both ALPHA and HELLO inline
				}
			},
		},
	}

	for _, tc := range orders {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := context.Background()
			now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

			sp, call, closeEnv := openEnv(dir, true)
			closed := false
			defer func() {
				if !closed {
					closeEnv()
				}
			}()
			setMode(call, sp, true)
			sp.kb.cancel()
			sp.kb.wg.Wait()

			extracted := map[string]int{}
			makeExec := func() kbModelExecutor {
				return kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
					switch r.Lane {
					case kbLaneCompress:
						singlePass := strings.Contains(r.System, "- points：")
						hasAlpha := strings.Contains(r.User, "ALPHA_OLD_FACT")
						hasHello := strings.Contains(r.User, "HELLO_NEW_FACT")
						var sumParts []string
						if hasAlpha {
							sumParts = append(sumParts, "ALPHA_OLD_FACT")
						}
						if hasHello {
							sumParts = append(sumParts, "HELLO_NEW_FACT")
						}
						summary := strings.Join(sumParts, "\n")
						if !singlePass {
							b, _ := json.Marshal(map[string]any{
								"summary": summary, "one_line": "s", "importance": "P1", "relevance": 80,
								"tags": []string{}, "projects": []any{}, "people": []any{},
							})
							return b, nil
						}
						// Single-pass prompt only extracts points from "# 新消息" (not from existing summary context).
						newMsgPart := r.User
						if idx := strings.Index(r.User, "# 新消息"); idx >= 0 {
							newMsgPart = r.User[idx:]
						}
						var pts []map[string]any
						if strings.Contains(newMsgPart, "ALPHA_OLD_FACT") {
							extracted["ALPHA"]++
							pts = append(pts, map[string]any{"topic": "AlphaTopic", "path": []string{}, "kind": "fact", "text": "ALPHA_OLD_FACT", "why": "", "when": "2026-12-27"})
						}
						if strings.Contains(newMsgPart, "HELLO_NEW_FACT") {
							extracted["HELLO"]++
							pts = append(pts, map[string]any{"topic": "HelloTopic", "path": []string{}, "kind": "fact", "text": "HELLO_NEW_FACT", "why": "", "when": "2026-12-27"})
						}
						b, _ := json.Marshal(map[string]any{
							"summary": summary, "one_line": "s", "importance": "P1", "relevance": 80,
							"tags": []string{}, "projects": []any{}, "people": []any{}, "points": pts,
						})
						return b, nil
					case kbLaneTopic:
						var pts []map[string]any
						if strings.Contains(r.User, "ALPHA_OLD_FACT") {
							extracted["ALPHA"]++
							pts = append(pts, map[string]any{"topic": "AlphaTopic", "path": []string{}, "kind": "fact", "text": "ALPHA_OLD_FACT", "why": "", "when": "2026-12-27"})
						}
						if strings.Contains(r.User, "HELLO_NEW_FACT") {
							extracted["HELLO"]++
							pts = append(pts, map[string]any{"topic": "HelloTopic", "path": []string{}, "kind": "fact", "text": "HELLO_NEW_FACT", "why": "", "when": "2026-12-27"})
						}
						b, _ := json.Marshal(map[string]any{"points": pts})
						return b, nil
					default:
						return json.RawMessage(`{"note":"ok","ops":[]}`), nil
					}
				})
			}
			attach := func() {
				sp.kb.clock = func() time.Time { return now }
				sp.kb.executor = makeExec()
			}
			attach()

			restart := func(legacy bool) {
				setMode(call, sp, legacy)
				closeEnv()
				closed = true
				sp, call, closeEnv = openEnv(dir, false)
				closed = false
				if sp.kb.singlePassExtract() == legacy {
					t.Fatalf("persisted legacy=%v mismatch after restart", legacy)
				}
				attach()
			}
			ingest := func(id, text string) {
				ev := kbEvent{Source: "ext:larkx", Ref: "order-dm", ChatName: "OrderChat", MsgID: id, ChatKind: "dm", At: now, Text: text}
				if err := sp.kb.ingest.enqueue(ev); err != nil {
					t.Fatal(err)
				}
				if err := sp.kb.ingest.drainDue(ctx, 10); err != nil {
					t.Fatal(err)
				}
				now = now.Add(kbCompressQuietWindow + time.Minute)
			}
			tick := func() {
				if err := sp.kb.ingest.scheduleGeneration(); err != nil {
					t.Fatal(err)
				}
				if err := sp.kb.ingest.runDueJobs(ctx, 20); err != nil {
					t.Fatal(err)
				}
			}

			tc.run(t, &sp, &call, restart, ingest, tick, &now)

			// Advance 24h in single-pass, then switch BACK to legacy + real restart + advance 24h.
			now = now.Add(24 * time.Hour)
			tick()
			restart(true)
			now = now.Add(24 * time.Hour)
			for range 3 {
				tick()
			}

			if extracted["ALPHA"] != 1 || extracted["HELLO"] != 1 {
				t.Fatalf("%s: extracted counts = %+v, want ALPHA=1 HELLO=1", tc.name, extracted)
			}
			var alphaStored, helloStored int
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE text='ALPHA_OLD_FACT'`).Scan(&alphaStored); err != nil {
				t.Fatal(err)
			}
			if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE text='HELLO_NEW_FACT'`).Scan(&helloStored); err != nil {
				t.Fatal(err)
			}
			if alphaStored != 1 || helloStored != 1 {
				t.Fatalf("%s: stored topic points alpha=%d hello=%d, want 1/1", tc.name, alphaStored, helloStored)
			}
		})
	}

	// Negative controls: settled archive, cooldown archive (no queued topic since
	// last done topic), and archive whose latest topic job genuinely failed
	// ('upstream_error') must NOT be marked legacy_needs_distill on upgrade.
	t.Run("negative_controls_no_startup_calls", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

		sp, call, closeEnv := openEnv(dir, true)
		defer closeEnv()
		setMode(call, sp, true)
		sp.kb.cancel()
		sp.kb.wg.Wait()
		sp.kb.clock = func() time.Time { return now }

		seedArchive := func(id, inHash, outHash, distillMark string, distillAt int64) {
			seedKBNode(t, sp, id, kbKindChat, id)
			if _, err := sp.db.Exec(`UPDATE kb_objects SET input_hash=?, output_hash=?, last_seen_at=?, updated_at=? WHERE object_id=?`,
				inHash, outHash, now.Add(-2*time.Hour).Unix(), now.Add(-2*time.Hour).Unix(), id); err != nil {
				t.Fatal(err)
			}
			if _, err := sp.db.Exec(`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,ts) VALUES('ext:larkx',?,?,?,'lh','bh',?)`,
				id, id, "chats/"+id+"/events.jsonl", now.Add(-2*time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
			if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: id, DistillMark: distillMark, DistillAt: distillAt}); err != nil {
				t.Fatal(err)
			}
		}

		// 1) Cooldown chat: had an older DONE topic on H1, then a recent compress on H2
		// inside the 12h cooldown (no topic job for H2 yet). Like old main, upgrade marks
		// it legacy_needs_distill, triggers 0 calls at startup, and distills it once after
		// the 12h cooldown elapses (or merges a new message inside cooldown and distills once).
		seedArchive("pos-cooldown", "h2", "out2", "out1", now.Add(-3*time.Hour).Unix())
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('pc-c1','compress','pos-cooldown','pc:1','done','h1','',100,100),
			('pc-t1','topic','pos-cooldown','pt:1','done','h1','',101,101),
			('pc-c2','compress','pos-cooldown','pc:2','done','h2','',102,102)`); err != nil {
			t.Fatal(err)
		}
		if err := sp.kb.store.writeText("chats/pos-cooldown/summary.md", "COOLDOWN_PRIOR_FACT"); err != nil {
			t.Fatal(err)
		}

		// 2) Historical chat whose latest compress already has a DONE topic job even though
		// distill_mark is empty (pre-distill_mark history) -> must NOT be marked or re-run!
		seedArchive("neg-done-old", "hd1", "outd1", "", 0)
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('nd-c1','compress','neg-done-old','cd:1','done','hd1','',100,100),
			('nd-t1','topic','neg-done-old','td:1','done','hd1','',101,101)`); err != nil {
			t.Fatal(err)
		}

		// 3) Genuinely failed latest topic job (upstream_error after earlier stale job).
		seedArchive("neg-failed", "hf2", "outf2", "", 0)
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('nf-c1','compress','neg-failed','cf:1','done','hf1','',100,100),
			('nf-t1','topic','neg-failed','tf:1','failed','hf1','stale input',101,101),
			('nf-c2','compress','neg-failed','cf:2','done','hf2','',102,102),
			('nf-t2','topic','neg-failed','tf:2','failed','hf2','upstream_error',103,103)`); err != nil {
			t.Fatal(err)
		}

		// 4) Skipped latest topic job -> must NOT be marked.
		seedArchive("neg-skipped", "hs1", "outs1", "", 0)
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('ns-c1','compress','neg-skipped','cs:1','done','hs1','',100,100),
			('ns-t1','topic','neg-skipped','ts:1','skipped','hs1','',101,101)`); err != nil {
			t.Fatal(err)
		}

		// 5) Trashed archive with uncovered summary -> must NOT be marked.
		seedArchive("neg-trashed", "ht1", "outt1", "", 0)
		if _, err := sp.db.Exec(`UPDATE kb_objects SET status='trashed' WHERE object_id='neg-trashed'`); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('nt-c1','compress','neg-trashed','ct:1','done','ht1','',100,100)`); err != nil {
			t.Fatal(err)
		}

		// 6) Archive with done normal topic + pending repair:* job -> must NOT be marked.
		seedArchive("neg-repair", "hr1", "outr1", "outr0", now.Add(-2*time.Hour).Unix())
		if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,last_error,created_at,updated_at) VALUES
			('nr-c1','compress','neg-repair','cr:1','done','hr1','',100,100),
			('nr-t1','topic','neg-repair','tr:1','done','hr1','',101,101),
			('repair:neg-repair:1','topic','neg-repair','repair:neg-repair:1','pending','hr1','',102,102)`); err != nil {
			t.Fatal(err)
		}

		downgradeAndUpgrade(sp)
		setMode(call, sp, false)
		sp.kb.cancel()
		sp.kb.wg.Wait()

		posMeta, err := loadKBEntityMeta(sp.db, "pos-cooldown")
		if err != nil {
			t.Fatal(err)
		}
		if posMeta.CompressMode != kbCompressModeLegacyNeedsDistill {
			t.Fatalf("pos-cooldown compress_mode = %q, want %q", posMeta.CompressMode, kbCompressModeLegacyNeedsDistill)
		}
		for _, id := range []string{"neg-done-old", "neg-failed", "neg-skipped", "neg-trashed", "neg-repair"} {
			meta, err := loadKBEntityMeta(sp.db, id)
			if err != nil {
				t.Fatal(err)
			}
			if meta.CompressMode != "" {
				t.Fatalf("%s unexpectedly marked compress_mode=%q on upgrade", id, meta.CompressMode)
			}
		}
		// Clear the synthetic repair job so we verify scheduleGeneration enqueues 0 new jobs at startup.
		if _, err := sp.db.Exec(`DELETE FROM kb_jobs WHERE job_id='repair:neg-repair:1'`); err != nil {
			t.Fatal(err)
		}

		calls := 0
		sp.kb.executor = kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{"points":[{"topic":"CooldownTopic","path":[],"kind":"fact","text":"COOLDOWN_PRIOR_FACT","why":"","when":"2026-12-27"}]}`), nil
		})
		// At startup (still inside 12h cooldown): 0 model calls across all archives including pos-cooldown!
		for range 3 {
			if err := sp.kb.ingest.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.ingest.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}
		if calls != 0 {
			t.Fatalf("startup inside cooldown triggered %d model calls, want 0", calls)
		}
		// Verify pos-cooldown has no topic job yet; once 12h cooldown elapses, it runs once
		// (only if eligible with real events) while all 5 negative controls still stay at 0 jobs!
		now = now.Add(kbTopicChatDistillCooldown + time.Minute)
		sp.kb.clock = func() time.Time { return now }
		if err := sp.kb.ingest.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		var posQueued, negQueued int
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id='pos-cooldown' AND lane='topic' AND status='pending'`).Scan(&posQueued); err != nil {
			t.Fatal(err)
		}
		if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE object_id IN ('neg-done-old','neg-failed','neg-skipped','neg-trashed','neg-repair') AND lane='topic' AND status='pending'`).Scan(&negQueued); err != nil {
			t.Fatal(err)
		}
		if posQueued != 1 || negQueued != 0 {
			t.Fatalf("after 12h cooldown: posQueued=%d negQueued=%d, want 1/0", posQueued, negQueued)
		}
	})

	// End-to-end cooldown chat with real events: upgrade during 12h cooldown triggers
	// 0 startup calls; new message during cooldown merges in pinned legacy mode; after
	// cooldown elapses, both prior cooldown fact and new message distill once; later
	// messages run single-pass.
	t.Run("cooldown_chat_no_startup_calls_then_distills_once", func(t *testing.T) {
		dir := t.TempDir()
		ctx := context.Background()
		now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

		sp, call, closeEnv := openEnv(dir, true)
		closed := false
		defer func() {
			if !closed {
				closeEnv()
			}
		}()
		setMode(call, sp, true)
		sp.kb.cancel()
		sp.kb.wg.Wait()

		extracted := map[string]int{}
		compressSinglePass := []bool{}
		makeExec := func() kbModelExecutor {
			return kbTestCompletion(func(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
				switch r.Lane {
				case kbLaneCompress:
					spMode := strings.Contains(r.System, "- points：")
					compressSinglePass = append(compressSinglePass, spMode)
					var parts []string
					for _, tok := range []string{"EPOCH1_FACT", "COOLDOWN_ALPHA", "COOLDOWN_HELLO", "POST_SINGLE_FACT"} {
						if strings.Contains(r.User, tok) {
							parts = append(parts, tok)
						}
					}
					summary := strings.Join(parts, "\n")
					if !spMode {
						b, _ := json.Marshal(map[string]any{
							"summary": summary, "one_line": "s", "importance": "P1", "relevance": 80,
							"tags": []string{}, "projects": []any{}, "people": []any{},
						})
						return b, nil
					}
					newPart := r.User
					if idx := strings.Index(r.User, "# 新消息"); idx >= 0 {
						newPart = r.User[idx:]
					}
					var pts []map[string]any
					for _, tok := range []string{"COOLDOWN_ALPHA", "COOLDOWN_HELLO", "POST_SINGLE_FACT"} {
						if strings.Contains(newPart, tok) {
							extracted[tok]++
							pts = append(pts, map[string]any{"topic": "CooldownE2E", "path": []string{}, "kind": "fact", "text": tok, "why": "", "when": "2026-12-28"})
						}
					}
					b, _ := json.Marshal(map[string]any{
						"summary": summary, "one_line": "s", "importance": "P1", "relevance": 80,
						"tags": []string{}, "projects": []any{}, "people": []any{}, "points": pts,
					})
					return b, nil
				case kbLaneTopic:
					var pts []map[string]any
					for _, tok := range []string{"EPOCH1_FACT", "COOLDOWN_ALPHA", "COOLDOWN_HELLO"} {
						if strings.Contains(r.User, tok) && extracted[tok] == 0 {
							extracted[tok]++
							pts = append(pts, map[string]any{"topic": "CooldownE2E", "path": []string{}, "kind": "fact", "text": tok, "why": "", "when": "2026-12-28"})
						}
					}
					b, _ := json.Marshal(map[string]any{"points": pts})
					return b, nil
				default:
					return json.RawMessage(`{"note":"ok","ops":[]}`), nil
				}
			})
		}
		attach := func() {
			sp.kb.clock = func() time.Time { return now }
			sp.kb.executor = makeExec()
		}
		attach()
		ingest := func(id, text string) {
			ev := kbEvent{Source: "ext:larkx", Ref: "cd-dm", ChatName: "CooldownChat", MsgID: id, ChatKind: "dm", At: now, Text: text}
			if err := sp.kb.ingest.enqueue(ev); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.ingest.drainDue(ctx, 10); err != nil {
				t.Fatal(err)
			}
			now = now.Add(kbCompressQuietWindow + time.Minute)
		}
		tick := func() {
			if err := sp.kb.ingest.scheduleGeneration(); err != nil {
				t.Fatal(err)
			}
			if err := sp.kb.ingest.runDueJobs(ctx, 20); err != nil {
				t.Fatal(err)
			}
		}

		// Epoch 1: legacy compress + topic distill completes.
		ingest("m1", "EPOCH1_FACT")
		tick()
		tick()
		if extracted["EPOCH1_FACT"] != 1 {
			t.Fatalf("epoch 1 distill failed: %+v", extracted)
		}

		// Epoch 2 (3h later, inside 12h cooldown): COOLDOWN_ALPHA compressed in legacy mode, no topic job yet.
		now = now.Add(3 * time.Hour)
		ingest("m2", "COOLDOWN_ALPHA")
		tick()
		tick()
		if extracted["COOLDOWN_ALPHA"] != 0 {
			t.Fatalf("expected COOLDOWN_ALPHA held by 12h cooldown before upgrade, got %+v", extracted)
		}

		// Upgrade to single-pass + real DB restart during cooldown!
		downgradeAndUpgrade(sp)
		setMode(call, sp, false)
		closeEnv()
		closed = true
		sp, call, closeEnv = openEnv(dir, false)
		closed = false
		attach()

		// Startup inside cooldown: 0 model calls!
		beforeCompress := len(compressSinglePass)
		for range 3 {
			tick()
		}
		if len(compressSinglePass) != beforeCompress || extracted["COOLDOWN_ALPHA"] != 0 {
			t.Fatalf("upgrade inside cooldown triggered premature startup calls: compress=%d extracted=%+v", len(compressSinglePass)-beforeCompress, extracted)
		}

		// New message arrives inside cooldown -> compresses pinned legacy once, still 0 topic calls until cooldown ends.
		now = now.Add(time.Hour)
		ingest("m3", "COOLDOWN_HELLO")
		tick()
		tick()
		if len(compressSinglePass) != beforeCompress+1 || compressSinglePass[len(compressSinglePass)-1] {
			t.Fatalf("new message during cooldown must pin legacy compress once, got singlePass history=%v", compressSinglePass)
		}
		if extracted["COOLDOWN_ALPHA"] != 0 || extracted["COOLDOWN_HELLO"] != 0 {
			t.Fatalf("expected 0 topic calls before 12h cooldown ends, got %+v", extracted)
		}

		// Advance past 12h cooldown -> single topic distill extracts both COOLDOWN_ALPHA and COOLDOWN_HELLO once!
		now = now.Add(kbTopicChatDistillCooldown)
		for range 3 {
			tick()
		}
		if extracted["COOLDOWN_ALPHA"] != 1 || extracted["COOLDOWN_HELLO"] != 1 {
			t.Fatalf("after cooldown expected COOLDOWN_ALPHA=1 COOLDOWN_HELLO=1, got %+v", extracted)
		}

		// Subsequent message runs single-pass inline!
		now = now.Add(time.Hour)
		ingest("m4", "POST_SINGLE_FACT")
		for range 3 {
			tick()
		}
		if !compressSinglePass[len(compressSinglePass)-1] || extracted["POST_SINGLE_FACT"] != 1 {
			t.Fatalf("post-cooldown message should run single-pass: singlePass=%v extracted=%+v", compressSinglePass, extracted)
		}
	})
}
