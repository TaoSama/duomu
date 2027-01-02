package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKBAlignB1RollingCompressTimelineAndFrozenRefresh(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngineByHand(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	now := base
	sp.kb.clock = func() time.Time { return now }

	// Round 1: initial chat message.
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "b1-chat", MsgID: "m1", ChatKind: "dm", Sender: "Bob", Text: "Started BuildCache redesign phase 1"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chat, err := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "b1-chat"}))
	if err != nil {
		t.Fatal(err)
	}

	var compressPrompts []string
	var refreshPrompts []string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		switch req.Lane {
		case kbLaneCompress:
			compressPrompts = append(compressPrompts, req.User)
			if len(compressPrompts) == 1 {
				return json.RawMessage(`{
					"summary":"## 这是什么\n讨论缓存重构\n## 进展\n启动阶段一",
					"one_line":"缓存重构阶段一",
					"importance":"P1",
					"relevance":85,
					"tags":["cache"],
					"projects":[{"name":"BuildCache","kind":"short","aliases":["CacheV2"],"update":"启动阶段一方案评审","my_role":"owner"}],
					"people":[],
					"points":[]
				}`), nil
			}
			return json.RawMessage(`{
				"summary":"## 这是什么\n讨论缓存重构\n## 进展\n阶段二压测通过",
				"one_line":"缓存重构阶段二通过",
				"importance":"P1",
				"relevance":90,
				"tags":["cache","perf"],
				"projects":[{"name":"CacheV2","kind":"long","aliases":[],"update":"阶段二压测延迟下降 40%","my_role":"lead"}],
				"people":[],
				"points":[]
			}`), nil
		case kbLaneProjectRefresh:
			refreshPrompts = append(refreshPrompts, req.User)
			return json.RawMessage(`{
				"summary":"## 目标\n完成构建缓存重构\n## 现状\n阶段二压测延迟下降 40%",
				"one_line":"构建缓存重构压测通过",
				"goal":"降低构建延迟",
				"kind":"long",
				"status":"active",
				"importance":"P1",
				"relevance":90,
				"tags":["cache"],
				"keywords":["BuildCache","缓存重构"]
			}`), nil
		default:
			return json.RawMessage(`{"points":[]}`), nil
		}
	})

	// Trigger round 1 compress after quiet window.
	now = base.Add(kbCompressQuietWindow + time.Second)
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if len(compressPrompts) != 1 || !strings.Contains(compressPrompts[0], "phase 1") {
		t.Fatalf("round 1 compress prompt unexpected: %+v", compressPrompts)
	}

	// Verify project created with timeline log and marked dirty.
	var projID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='project' AND title='BuildCache'`).Scan(&projID); err != nil {
		t.Fatalf("expected project BuildCache: %v", err)
	}
	if !sp.kb.store.exists(kbProjectLogPath(projID)) {
		t.Fatal("expected projects/<id>/log.md to be materialized")
	}

	// Round 2: new message arrives; rolling compress must include previous summary
	// and ONLY the new message, NOT repeat "phase 1".
	now = now.Add(time.Minute)
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "b1-chat", MsgID: "m2", ChatKind: "dm", Sender: "Bob", Text: "Phase 2 benchmark passed with 40% drop"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	now = now.Add(kbCompressQuietWindow + time.Second)
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if len(compressPrompts) != 2 {
		t.Fatalf("expected 2 compress calls, got %d", len(compressPrompts))
	}
	if !strings.Contains(compressPrompts[1], "启动阶段一") {
		t.Fatalf("round 2 compress missing previous summary:\n%s", compressPrompts[1])
	}
	if !strings.Contains(compressPrompts[1], "Phase 2 benchmark") || strings.Contains(compressPrompts[1], "phase 1") {
		t.Fatalf("round 2 compress should slice only new messages:\n%s", compressPrompts[1])
	}

	// Run project refresh.
	if err := in.scheduleProjectRefresh(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if len(refreshPrompts) == 0 || !strings.Contains(refreshPrompts[len(refreshPrompts)-1], "阶段二压测延迟下降 40%") {
		t.Fatalf("project refresh missing timeline entry: %+v", refreshPrompts)
	}
	meta, err := loadKBEntityMeta(sp.db, projID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Dirty || meta.Goal != "降低构建延迟" || meta.ProjectKind != "long" {
		t.Fatalf("project meta not updated: %+v", meta)
	}
	// Browser summary API serves the authoritative project summary.md.
	res := call(http.MethodGet, "/api/kb/entries/"+projID+"/summary", nil)
	if res.Code != 200 || !strings.Contains(res.Body.String(), "构建缓存重构") {
		t.Fatalf("project summary API: %d %s", res.Code, res.Body)
	}

	// Frozen snapshot check: append a new timeline line while refresh is in flight.
	meta.Dirty = true
	if err := saveKBEntityMetaTx(sp.db, meta); err != nil {
		t.Fatal(err)
	}
	projObj, err := (&kbObjectStore{db: sp.db}).get(projID)
	if err != nil {
		t.Fatal(err)
	}
	staleRaw, err := in.generateProjectRefresh(ctx, projObj)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate timeline after generateProjectRefresh captured its frozen snapshot.
	tx, _ := sp.db.Begin()
	_, _ = kbAppendProjectLogTx(tx, projID, chat.ID, chat.Title, "new-hash", "并发新进展", now.Unix()+10)
	_ = tx.Commit()
	if err := in.applyProjectRefresh(ctx, kbJob{Lane: kbLaneProjectRefresh, ObjectID: projID}, projObj, staleRaw); err != nil {
		t.Fatal(err)
	}
	metaAfter, _ := loadKBEntityMeta(sp.db, projID)
	if !metaAfter.Dirty {
		t.Fatal("frozen snapshot mismatch must leave project dirty for next rewrite")
	}
}

func TestKBAlignB2TwoStageTopicMergeAndPointLevelForget(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	for _, ev := range []kbEvent{
		{Source: "ext:larkx", Ref: "c1", MsgID: "1", ChatKind: "dm", Text: "Use WAL mode for SQLite concurrency"},
		{Source: "ext:wechat", Ref: "c2", MsgID: "1", ChatKind: "dm", Text: "WAL mode + busy_timeout avoids SQLITE_BUSY"},
	} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c1, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "c1"}))
	c2, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:wechat", Ref: "c2"}))
	_ = sp.kb.store.writeText(summaryPathFor(c1), "SQLite WAL 实践")
	_ = sp.kb.store.writeText(summaryPathFor(c2), "SQLite busy_timeout 实践")

	// Stage 1: distill from both sources -> candidates land in kb_topic_pending.
	distill1 := json.RawMessage(`{"points":[
		{"topic":"SQLite","path":["并发"],"kind":"practice","text":"开启 WAL 模式提升并发读","why":"减少写锁阻塞","when":"2026-12-15"},
		{"topic":"SQLite","path":["并发"],"kind":"pitfall","text":"Lark 独有踩坑记录","why":"仅来源一","when":"2026-12-15"}
	]}`)
	distill2 := json.RawMessage(`{"points":[
		{"topic":"sqlite","path":["并发"],"kind":"practice","text":"启用 WAL 模式并配 busy_timeout","why":"避免 SQLITE_BUSY","when":"2026-12-16"},
		{"topic":"sqlite","path":["配置"],"kind":"fact","text":"WeChat 独有配置事实","why":"仅来源二","when":"2026-12-16"}
	]}`)
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, InputHash: c1.InputHash}, c1, distill1); err != nil {
		t.Fatal(err)
	}
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, InputHash: c2.InputHash}, c2, distill2); err != nil {
		t.Fatal(err)
	}

	var pendingCnt int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&pendingCnt)
	if pendingCnt != 4 {
		t.Fatalf("expected 4 pending candidates, got %d", pendingCnt)
	}

	// Stage 2: topic_merge merges c1+c3 into mixed-source p1 (citing BOTH sources),
	// adds c2 as pure-larkx p2, and adds c4 as pure-wechat p3.
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneTopicMerge {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		return json.RawMessage(`{
			"note":"SQLite 工程实践与并发避坑",
			"ops":[
				{"op":"add","from":["c1","c3"],"path":["并发"],"kind":"practice","text":"开启 WAL 并设置 busy_timeout 防止写锁阻塞","why":"双来源验证"},
				{"op":"add","from":["c2"],"path":["并发"],"kind":"pitfall","text":"Lark 独有踩坑记录","why":"仅来源一"},
				{"op":"add","from":["c4"],"path":["配置"],"kind":"fact","text":"WeChat 独有配置事实","why":"仅来源二"}
			]
		}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}

	// Verify /api/kb/map serves merged points with point-level sources.
	mapRes := call(http.MethodGet, "/api/kb/map", nil)
	if mapRes.Code != 200 {
		t.Fatalf("kb map: %d %s", mapRes.Code, mapRes.Body)
	}
	var mapBody struct {
		Topics []kbMapTopic `json:"topics"`
	}
	if err := json.Unmarshal(mapRes.Body.Bytes(), &mapBody); err != nil {
		t.Fatal(err)
	}
	if len(mapBody.Topics) != 1 || len(mapBody.Topics[0].Points) != 3 {
		t.Fatalf("unexpected map topics: %+v", mapBody.Topics)
	}
	if len(mapBody.Topics[0].Points[0].Sources) != 2 {
		t.Fatalf("merged point should cite 2 sources, got %+v", mapBody.Topics[0].Points[0].Sources)
	}

	// Forget the first source. Keep the second source's own candidate and
	// standalone point, discarding the jointly worded sentence and its reason.
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatal(err)
	}
	var topicID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='topic'`).Scan(&topicID); err != nil {
		t.Fatalf("topic should survive with remaining pure-wechat point: %v", err)
	}
	pts, err := loadKBTopicPoints(sp.db, topicID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 || pts[0].Text != "启用 WAL 模式并配 busy_timeout" || pts[0].Why != "避免 SQLITE_BUSY" || pts[1].Text != "WeChat 独有配置事实" {
		t.Fatalf("point-level forget mismatch: %+v", pts)
	}
	for _, p := range pts {
		if len(p.Sources) != 1 || p.Sources[0].ID != c2.ID {
			t.Fatalf("incorrect surviving sources: %+v", p)
		}
	}

	// Forget ext:wechat -> all points gone -> auto topic pruned!
	if _, err := sp.kb.forgetSource("ext:wechat"); err != nil {
		t.Fatal(err)
	}
	var remainingTopics int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic'`).Scan(&remainingTopics)
	if remainingTopics != 0 {
		t.Fatalf("topic should auto-prune after last source forgotten, got %d", remainingTopics)
	}
}

func TestKBAlignB1B2MigrationAndRollbackPreservesNotes(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "mig-chat", MsgID: "1", ChatKind: "dm", Text: "legacy data"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	src, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "mig-chat"}))

	// Seed legacy kb_generated rows for one topic and one project, plus a manual note.
	tx, _ := sp.db.Begin()
	topicID, err := in.storeGeneratedWithID(ctx, tx, src, kbKindTopic, "", "LegacyTopic",
		"# LegacyTopic\n\n- 【事实】旧知识点\n", "", []KBPoint{{Kind: "fact", Text: "旧知识点", When: "2026-12-10"}})
	if err != nil {
		t.Fatal(err)
	}
	projID, err := in.storeGeneratedWithID(ctx, tx, src, kbKindProject, "", "LegacyProj",
		"## 目标\n旧项目目标", "旧项目进展证据", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.appendNote(topicID, "- 人工笔记必须保留\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k=?`, kbMigrateB1B2V1Key); err != nil {
		t.Fatal(err)
	}

	rep, err := sp.kb.migrateLegacyContributionsToB1B2()
	if err != nil {
		t.Fatal(err)
	}
	if rep.MigratedTopics != 1 || rep.MigratedPoints != 1 || rep.MigratedProjects != 1 || rep.MigratedLogs != 1 {
		t.Fatalf("unexpected migration report: %+v", rep)
	}
	if note, _ := sp.kb.store.readNote(topicID); !strings.Contains(note, "人工笔记必须保留") {
		t.Fatalf("manual note lost during migration: %q", note)
	}

	// Rollback reverses migrated points and project logs while preserving manual note & legacy rows.
	if err := sp.kb.rollbackLegacyContributionsB1B2(rep.OpPath); err != nil {
		t.Fatal(err)
	}
	var ptCnt, logCnt, noteOwnerCnt int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE topic_id=?`, topicID).Scan(&ptCnt)
	sp.db.QueryRow(`SELECT count(*) FROM kb_project_log WHERE project_id=?`, projID).Scan(&logCnt)
	sp.db.QueryRow(`SELECT count(*) FROM kb_note_owners WHERE object_id=?`, topicID).Scan(&noteOwnerCnt)
	if ptCnt != 0 || logCnt != 0 || noteOwnerCnt != 1 {
		t.Fatalf("rollback mismatch: pts=%d logs=%d noteOwners=%d", ptCnt, logCnt, noteOwnerCnt)
	}
}
