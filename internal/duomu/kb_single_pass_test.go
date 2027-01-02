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

func TestKBSinglePassDefaultStopsLegacyLanesAndExtractsInlinePoints(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	if !sp.kb.singlePassExtract() {
		t.Fatal("default mode must be single-pass extraction")
	}

	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// Seed an existing topic with visible support so compress receives it in # Existing topics.
	seedKBNode(t, sp, "seed-topic-src", kbKindChat, "历史缓存讨论")
	seedKBNode(t, sp, "auto-topic-cache", kbKindTopic, "构建缓存")
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: "auto-topic-cache", Note: "缓存机制与调优", LockedFields: []string{"note"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,why,when_day,sources_json,created_at,updated_at)
		VALUES('auto-topic-cache','p1','[]','fact','历史缓存基线','','2026-12-19','[{"kind":"chat","id":"seed-topic-src","day":"2026-12-19"}]',?,?)`,
		base.Add(-24*time.Hour).Unix(), base.Add(-24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	if err := in.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "sp-chat", ChatName: "缓存讨论", MsgID: "m1",
		Sender: "Lin", SenderID: "u_lin", ChatKind: "dm", At: base,
		Text: "决定启用分片缓存，明确弃用旧全量刷新方案；Lin 负责二期压测，周五前完成。",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}

	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + time.Second) }

	var seenLanes []string
	var compressUser string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		seenLanes = append(seenLanes, req.Lane)
		if req.Lane == kbLaneTopic {
			t.Fatal("legacy kbLaneTopic must not be scheduled in single-pass mode")
		}
		if req.Lane == kbLaneCompress {
			compressUser = req.User
			return json.RawMessage(`{
				"summary":"## 进展\n- 决定启用分片缓存，弃用旧全量刷新\n## 待办和未决\n- Lin 负责二期压测，周五前完成",
				"one_line":"分片缓存决策与压测分工",
				"importance":"P1",
				"relevance":85,
				"tags":["缓存"],
				"projects":[{"name":"缓存升级","kind":"short","aliases":[],"update":"决定启用分片缓存，Lin 负责二期压测","my_role":""}],
				"people":[{"name":"Lin","note":"负责二期压测"}],
				"points":[
					{"topic":"构建缓存","path":["策略"],"kind":"decision","text":"启用分片缓存，明确不采用旧全量刷新方案","why":"降低刷新峰值","when":"2026-12-20"},
					{"topic":"性能压测","path":[],"kind":"fact","text":"Lin 负责二期压测，计划周五前完成","why":"","when":"2026-12-20"}
				]
			}`), nil
		}
		if req.Lane == kbLaneProjectRefresh {
			return json.RawMessage(`{
				"summary":"## 目标\n完成分片缓存升级",
				"one_line":"分片缓存升级进行中",
				"goal":"降低刷新峰值",
				"kind":"short",
				"status":"active",
				"importance":"P1",
				"relevance":85,
				"tags":["缓存"],
				"keywords":["分片缓存"]
			}`), nil
		}
		return json.RawMessage(`{"note":"note","ops":[]}`), nil
	})

	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}
	// Second tick: schedules project_refresh and promotes single-candidate empty topics model-free.
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(compressUser, "已有主题") || !strings.Contains(compressUser, "构建缓存") {
		t.Fatalf("single-pass compress prompt must inject known topics:\n%s", compressUser)
	}

	// Verify ZERO kbLaneTopic jobs were ever enqueued (neither chat->topic nor project->topic).
	var topicJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneTopic).Scan(&topicJobs); err != nil || topicJobs != 0 {
		t.Fatalf("expected 0 kbLaneTopic jobs in single-pass mode, got %d (err=%v)", topicJobs, err)
	}
	// Verify BOTH single-candidate empty topics were promoted model-free with ZERO topic_merge LLM calls!
	for _, lane := range seenLanes {
		if lane == kbLaneTopicMerge {
			t.Fatalf("empty topic with 1 candidate should promote model-free without topic_merge call, lanes=%v", seenLanes)
		}
	}
	var ptCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points`).Scan(&ptCount); err != nil || ptCount != 2 {
		t.Fatalf("expected 2 promoted points, got %d (err=%v)", ptCount, err)
	}
	// Verify project log and summary still materialized normally.
	var logCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_project_log`).Scan(&logCount); err != nil || logCount != 1 {
		t.Fatalf("expected 1 project log row, got %d (err=%v)", logCount, err)
	}
}

func TestKBOverlongEventChunksWithoutSkippingTailAndRetriesAtOffset(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// Single event exceeding 2x kbJobInputMaxBytes (~52 KiB) with multibyte Chinese lines
	// and a distinct sentinel sentence at the very tail.
	lineUnit := "这是一段用于验证超长文档分段续读的中文日志记录0123456789\n"
	var body strings.Builder
	for body.Len() < kbJobInputMaxBytes*2+2048 {
		body.WriteString(lineUnit)
	}
	const tailSentinel = "TAIL_SENTENCE_MUST_BE_REACHED_9981"
	body.WriteString(tailSentinel)

	ev := kbEvent{
		Source: "wb:daily-notes", Ref: "long-doc", ChatName: "超长工作台文档", MsgID: "snap-1",
		IsDoc: true, DocSignals: map[string]bool{kbRuleAuthored: true}, At: base, Text: body.String(),
	}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	docID := kbObjectIDFor(ev)

	var chunks []string
	failedOnce := false
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneCompress {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		// Verify document is NOT mislabeled as GitHub PR.
		if strings.Contains(req.User, "GitHub PR") {
			t.Fatalf("workbench doc must not be labeled GitHub PR:\n%s", req.User[:min(len(req.User), 300)])
		}
		if !strings.Contains(req.User, "文档 / 资料") {
			t.Fatalf("workbench doc must be labeled 文档 / 资料:\n%s", req.User[:min(len(req.User), 300)])
		}
		// Extract the # 新消息 payload portion.
		_, news, _ := strings.Cut(req.User, "# 新消息\n")
		if len(chunks) == 1 && !failedOnce {
			failedOnce = true
			return nil, errors.New("transient model failure on chunk 2")
		}
		chunks = append(chunks, news)
		return json.RawMessage(fmt.Sprintf(`{"summary":"chunk-%d","one_line":"c%d","importance":"P2","relevance":50,"tags":[],"projects":[],"people":[],"points":[]}`, len(chunks), len(chunks))), nil
	})

	// Run ticks until the compress job settles to done.
	for step := 0; step < 8; step++ {
		if err := in.scheduleGeneration(); err != nil {
			t.Fatal(err)
		}
		// Clear backoff timer so retry executes immediately in test.
		if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=0 WHERE object_id=? AND status='pending'`, docID); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 10); err != nil {
			t.Fatal(err)
		}
		var st string
		if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=? AND lane='compress' ORDER BY rowid DESC LIMIT 1`, docID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st == kbJobDone {
			break
		}
	}

	if !failedOnce {
		t.Fatal("expected chunk 2 transient failure path to execute")
	}
	if len(chunks) < 3 {
		t.Fatalf("expected at least 3 chunks for >50KiB event, got %d", len(chunks))
	}
	if !strings.Contains(chunks[len(chunks)-1], tailSentinel) {
		t.Fatalf("final chunk missed tail sentinel %q", tailSentinel)
	}
	// Verify cursor offset reset to 0 after reaching end of event.
	meta, err := loadKBEntityMeta(sp.db, docID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.CoveredOffset != 0 {
		t.Fatalf("expected covered_offset=0 after completing event, got %d", meta.CoveredOffset)
	}
}

func TestKBLegacyProjectLogDistillAdvancesBySliceNotTotalCount(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	sp.kb.settings.LegacyExtract = true
	in := sp.kb.ingest
	ctx := context.Background()

	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	seedKBNode(t, sp, "chat-1", kbKindChat, "群聊")
	seedAutoProject(t, sp, "auto-project-biglog", "BigLogProj", kbEntityMeta{ProjectStatus: "active"})
	// Insert 24 long log lines (~550 bytes each -> >13 KiB total > 2x 6 KiB cap).
	const totalRows = 24
	for i := 1; i <= totalRows; i++ {
		txt := fmt.Sprintf("ROW-%02d %s", i, strings.Repeat("记录内容", 45))
		if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
			VALUES('auto-project-biglog','chat-1','群聊','h1',?,?)`, txt, base.Add(time.Duration(i)*time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
	}

	sp.kb.clock = func() time.Time { return base.Add(2 * time.Hour) }
	var prompts []string
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane == kbLaneTopic {
			prompts = append(prompts, req.User)
			return json.RawMessage(`{"points":[]}`), nil
		}
		return json.RawMessage(`{}`), nil
	})

	for i := 0; i < 6; i++ {
		if err := in.scheduleProjectTopicDistill(); err != nil {
			t.Fatal(err)
		}
		if err := in.runDueJobs(ctx, 10); err != nil {
			t.Fatal(err)
		}
	}

	if len(prompts) < 2 {
		t.Fatalf("expected multi-slice project log distill, got %d call(s)", len(prompts))
	}
	if !strings.Contains(prompts[0], "ROW-01") || strings.Contains(prompts[0], fmt.Sprintf("ROW-%02d", totalRows)) {
		t.Fatalf("first slice should start at ROW-01 and not include final row")
	}
	if !strings.Contains(prompts[len(prompts)-1], fmt.Sprintf("ROW-%02d", totalRows)) {
		t.Fatalf("final slice missed tail row ROW-%02d", totalRows)
	}
	meta, err := loadKBEntityMeta(sp.db, "auto-project-biglog")
	if err != nil {
		t.Fatal(err)
	}
	if meta.DistillMark != fmt.Sprint(totalRows) {
		t.Fatalf("final distill_mark = %q, want %d", meta.DistillMark, totalRows)
	}
}

func TestKBDocPromptKindDistinguishesDocPRAndIssue(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		ref      string
		chatKind string
		want     string
	}{
		{"wb-snap", "", "doc"},
		{"gh-pr-1", "pr", "pr"},
		{"gh-issue-2", "issue", "issue"},
	}
	for _, tc := range cases {
		ev := kbEvent{
			Source: "wb:notes", Ref: tc.ref, ChatName: tc.ref, MsgID: "m1",
			IsDoc: true, ChatKind: tc.chatKind, DocSignals: map[string]bool{kbRuleAuthored: true},
			At: now, Text: "doc body " + tc.ref,
		}
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		id := kbObjectIDFor(kbEvent{Source: "wb:notes", Ref: tc.ref})
		obj, err := (&kbObjectStore{db: sp.db}).get(id)
		if err != nil {
			t.Fatal(err)
		}
		if got := in.promptKindFor(obj); got != tc.want {
			t.Errorf("promptKindFor(%s) = %q, want %q", tc.ref, got, tc.want)
		}
		if got := kbPromptKindTx(sp.db, obj); got != tc.want {
			t.Errorf("kbPromptKindTx(%s) = %q, want %q", tc.ref, got, tc.want)
		}
	}
}

func TestKBIngestPointDedupBlocksCrossDayCrossTopicDuplicatesAndKeepsDistinctFacts(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	day1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)
	sp.kb.clock = func() time.Time { return day1 }

	ev1 := kbEvent{Source: "ext:larkx", Ref: "chat-d1", ChatName: "Day1", MsgID: "1", ChatKind: "dm", At: day1, Text: "day1"}
	ev2 := kbEvent{Source: "ext:larkx", Ref: "chat-d2", ChatName: "Day2", MsgID: "1", ChatKind: "dm", At: day2, Text: "day2"}
	for _, ev := range []kbEvent{ev1, ev2} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c1, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(ev1))
	c2, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(ev2))

	// Day 1: single candidate into empty topic -> direct model-free promotion into kb_topic_points.
	resp1 := json.RawMessage(`{
		"summary":"day1","one_line":"d1","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
		"points":[
			{"topic":"主动消息","path":[],"kind":"concept","text":"近期上下文只读不唤醒主链路","why":"","when":"2026-12-20"},
			{"topic":"版本发布","path":[],"kind":"fact","text":"技能服务版本门槛为 20400010","why":"","when":"2026-12-20"},
			{"topic":"记忆功能","path":[],"kind":"fact","text":"设计默认开启引导开关","why":"","when":"2026-12-20"}
		]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: c1.ID, InputHash: c1.InputHash}, c1, resp1); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}

	var ptsAfterDay1 int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points`).Scan(&ptsAfterDay1)
	if ptsAfterDay1 != 3 {
		t.Fatalf("expected 3 promoted points after day1, got %d", ptsAfterDay1)
	}

	// Day 2:
	// 1) Exact same body under a DIFFERENT topic ("智能助手") -> must be blocked and attach c2 to "主动消息"!
	// 2) Near-duplicate body under SAME topic ("近期上下文只读不唤醒主链路。" / slight rephrase) -> blocked & attached!
	// 3) DISTINCT version number (20400000 vs 20400010) -> MUST NOT merge/block!
	// 4) DISTINCT status/polarity (4.2 实测关闭 vs 设计默认开启) -> MUST NOT merge/block!
	sp.kb.clock = func() time.Time { return day2 }
	resp2 := json.RawMessage(`{
		"summary":"day2","one_line":"d2","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
		"points":[
			{"topic":"智能助手","path":[],"kind":"concept","text":"近期上下文只读不唤醒主链路","why":"","when":"2026-12-21"},
			{"topic":"主动消息","path":[],"kind":"concept","text":"近期上下文只读不唤醒主链路流程","why":"","when":"2026-12-21"},
			{"topic":"版本发布","path":[],"kind":"fact","text":"调用方版本门槛为 20400000","why":"","when":"2026-12-21"},
			{"topic":"记忆功能","path":[],"kind":"fact","text":"4.2 版本实测关闭引导开关","why":"","when":"2026-12-21"}
		]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: c2.ID, InputHash: c2.InputHash}, c2, resp2); err != nil {
		t.Fatal(err)
	}

	// "智能助手" must NOT have been created because its sole candidate matched "主动消息"!
	var dupTopicCnt int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic' AND title='智能助手'`).Scan(&dupTopicCnt)
	if dupTopicCnt != 0 {
		t.Fatalf("cross-topic exact duplicate must not create new topic 智能助手, got %d", dupTopicCnt)
	}
	// Existing point in "主动消息" must now cite BOTH c1 and c2!
	var activeTopicID string
	sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='topic' AND title='主动消息'`).Scan(&activeTopicID)
	activePts, err := loadKBTopicPoints(sp.db, activeTopicID)
	if err != nil || len(activePts) != 1 || len(activePts[0].Sources) != 2 {
		t.Fatalf("expected 1 merged point with 2 sources in 主动消息, got %+v (err=%v)", activePts, err)
	}
	// CreatedAt of Day 1 point must be preserved across Day 2 update!
	if activePts[0].CreatedAt != day1.Unix() {
		t.Fatalf("created_at was overwritten: got %d, want %d", activePts[0].CreatedAt, day1.Unix())
	}

	// Under strict dedup, the near-duplicate ("近期上下文只读不唤醒主链路流程") AND
	// both distinct facts (20400000 and 4.2 实测关闭) must enter kb_topic_pending
	// for topic_merge (NEVER silently dropped or direct-attached without exact match).
	var pendingCnt int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&pendingCnt)
	if pendingCnt != 3 {
		t.Fatalf("near-dup + distinct facts must remain pending for merge, got pending=%d", pendingCnt)
	}

	// Existing topic + 1 pending candidate must wait kbTopicMergeSingleQuiet before scheduling merge.
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	var mergeJobsBeforeQuiet int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneTopicMerge).Scan(&mergeJobsBeforeQuiet)
	if mergeJobsBeforeQuiet != 0 {
		t.Fatalf("single candidate on existing topic should wait quiet window, got %d jobs", mergeJobsBeforeQuiet)
	}
	// After quiet window elapses, merge jobs schedule cleanly (up to kbTopicMergePerTick=2 per tick).
	sp.kb.clock = func() time.Time { return day2.Add(kbTopicMergeSingleQuiet + time.Second) }
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	var mergeJobsAfterQuiet int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneTopicMerge).Scan(&mergeJobsAfterQuiet)
	if mergeJobsAfterQuiet != 2 {
		t.Fatalf("expected 2 merge jobs on first tick after quiet window, got %d", mergeJobsAfterQuiet)
	}
}

func TestKBPeopleRuleOnlyQualifiedCreateAndExistingStillUpdate(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	// Pre-seed an existing person profile ("LegacyUser") from prior history.
	legacyHash, err := sp.kb.store.hashHandle("ext:larkx", "u_legacy")
	if err != nil {
		t.Fatal(err)
	}
	legacyID := "auto-person-" + legacyHash
	seedKBNode(t, sp, legacyID, kbKindPerson, "LegacyUser")
	if err := saveKBEntityMetaTx(sp.kb.db, kbEntityMeta{ObjectID: legacyID, Note: "历史档案负责人"}); err != nil {
		t.Fatal(err)
	}

	events := []kbEvent{
		{Source: "ext:larkx", Ref: "dm-greeting", ChatName: "GreetingPeer", MsgID: "0", Sender: "GreetingPeer", SenderID: "u_greet", ChatKind: "dm", At: now, Text: "你好，早上好"},
		{Source: "ext:larkx", Ref: "dm-collab", ChatName: "DirectPeer", MsgID: "1", Sender: "DirectPeer", SenderID: "u_dm", ChatKind: "dm", At: now, Text: "我负责对接核心发布清单"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "2", Sender: "Me", SenderID: "u_me", Mine: true, ChatKind: "group", At: now, Text: "启动任务"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "3", Sender: "PasserBy", SenderID: "u_passer", ChatKind: "group", NearMine: true, At: now.Add(time.Minute), Text: "同步了一次排期"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "4", Sender: "OneOffFeedback", SenderID: "u_fb", ChatKind: "group", NearMine: true, At: now.Add(90 * time.Second), Text: "反馈了一个小问题"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "5", Sender: "PhaseLead", SenderID: "u_lead", ChatKind: "group", NearMine: true, At: now.Add(2 * time.Minute), Text: "我来牵头四期交付"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "6", Sender: "LegacyUser", SenderID: "u_legacy", ChatKind: "group", NearMine: true, At: now.Add(3 * time.Minute), Text: "收到"},
	}
	for _, ev := range events {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 20); err != nil {
		t.Fatal(err)
	}

	// On raw ingest: NEITHER DM nor group creates new person profiles passively;
	// ONLY existing LegacyUser exists (never deleted, still refreshed).
	people, err := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]bool{}
	for _, p := range people {
		titles[p.Title] = true
	}
	if !titles["LegacyUser"] || titles["GreetingPeer"] || titles["DirectPeer"] || titles["PasserBy"] || titles["OneOffFeedback"] || titles["PhaseLead"] {
		t.Fatalf("unexpected people after ingest: %+v", titles)
	}

	// DM greeting compress: low-signal greeting note must NOT create GreetingPeer!
	dmGreetObj, _ := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(events[0]))
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: dmGreetObj.ID, InputHash: dmGreetObj.InputHash}, dmGreetObj, json.RawMessage(`{
		"summary":"简单寒暄问候","one_line":"问候","importance":"P3","relevance":10,"tags":[],"projects":[],
		"people":[{"name":"GreetingPeer","note":"私聊问候打招呼"}],
		"points":[]
	}`)); err != nil {
		t.Fatal(err)
	}

	// DM concrete responsibility compress: MUST create DirectPeer!
	dmCollabObj, _ := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(events[1]))
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: dmCollabObj.ID, InputHash: dmCollabObj.InputHash}, dmCollabObj, json.RawMessage(`{
		"summary":"对齐核心发布清单","one_line":"发布对接","importance":"P1","relevance":85,"tags":[],"projects":[],
		"people":[{"name":"DirectPeer","note":"负责对接核心发布清单"}],
		"points":[]
	}`)); err != nil {
		t.Fatal(err)
	}

	// Group compress emits:
	// - PhaseLead with concrete role -> MUST create profile!
	// - PasserBy ("同步了一次排期") & OneOffFeedback ("反馈了一个小问题") -> MUST NOT create profile!
	// - GhostOwner (mentioned but never spoke in chat) -> MUST NOT fabricate/guess identity!
	// - LegacyUser with low-signal note -> MUST keep existing profile and NOT overwrite real note!
	grpObj, _ := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(events[2]))
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: grpObj.ID, InputHash: grpObj.InputHash}, grpObj, json.RawMessage(`{
		"summary":"## 进展\nPhaseLead 牵头四期交付，GhostOwner 负责本周压测",
		"one_line":"四期分工",
		"importance":"P1",
		"relevance":80,
		"tags":[],
		"projects":[{"name":"四期交付","kind":"short","aliases":[],"update":"PhaseLead 牵头四期交付，GhostOwner 负责本周压测","my_role":""}],
		"people":[
			{"name":"PhaseLead","note":"牵头四期交付"},
			{"name":"PasserBy","note":"同步了一次排期"},
			{"name":"OneOffFeedback","note":"反馈了一个小问题"},
			{"name":"GhostOwner","note":"负责本周压测"},
			{"name":"LegacyUser","note":"群成员"}
		],
		"points":[{"topic":"压测分工","path":[],"kind":"fact","text":"GhostOwner 负责本周压测","why":"","when":"2026-12-23"}]
	}`)); err != nil {
		t.Fatal(err)
	}

	peopleAfter, _ := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	titlesAfter := map[string]bool{}
	for _, p := range peopleAfter {
		titlesAfter[p.Title] = true
	}
	if !titlesAfter["DirectPeer"] || !titlesAfter["LegacyUser"] || !titlesAfter["PhaseLead"] ||
		titlesAfter["GreetingPeer"] || titlesAfter["PasserBy"] || titlesAfter["OneOffFeedback"] || titlesAfter["GhostOwner"] {
		t.Fatalf("unexpected people after compress: %+v", titlesAfter)
	}
	// Non-speaking mentioned owner evidence must remain in points/pending even though no fake person profile was created.
	var ghostPend int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE text LIKE '%GhostOwner%'`).Scan(&ghostPend)
	if ghostPend != 1 {
		t.Fatalf("expected mentioned non-speaking owner preserved in points, got %d", ghostPend)
	}
	legacyMeta, err := loadKBEntityMeta(sp.kb.db, legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if legacyMeta.Note != "历史档案负责人" {
		t.Fatalf("low-signal note must not clobber existing person note, got %q", legacyMeta.Note)
	}
}

func TestKBLegacyExtractToggleInFlightNoDropNoDoubleProcess(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	// 1. Settings persistence: omitted LegacyExtract preserves existing value.
	legacyOn := true
	saved, _, _, err := sp.kb.saveSettingsUpdate(true, &kbSettingsUpdate{
		Enabled: true, Version: sp.kb.currentSettings().Version, AutoFade: true, LegacyExtract: &legacyOn,
	}, nil, nil)
	if err != nil || !saved.LegacyExtract {
		t.Fatalf("enable legacy_extract: saved=%+v err=%v", saved, err)
	}
	saved2, _, _, err := sp.kb.saveSettingsUpdate(true, &kbSettingsUpdate{
		Enabled: true, Version: saved.Version, AutoFade: true,
	}, nil, nil)
	if err != nil || !saved2.LegacyExtract {
		t.Fatalf("omitted legacy_extract must preserve true: saved=%+v err=%v", saved2, err)
	}

	// 2. Switching legacy -> single-pass while a legacy compress job is IN-FLIGHT:
	// must defer without committing so next tick runs single-pass (no dropped points).
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	ev1 := kbEvent{Source: "ext:larkx", Ref: "sw-1", ChatName: "Switch1", MsgID: "1", ChatKind: "dm", At: base, Text: "important fact alpha"}
	if err := in.enqueue(ev1); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + time.Second) }

	callNum := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		callNum++
		if callNum == 1 {
			// Flip mode from legacy -> single-pass WHILE legacy compress is in-flight!
			sp.kb.mu.Lock()
			sp.kb.settings.LegacyExtract = false
			sp.kb.mu.Unlock()
			return json.RawMessage(`{"summary":"legacy summary without points","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
		}
		// Second attempt runs in single-pass mode and extracts inline points!
		return json.RawMessage(`{"summary":"single pass summary","one_line":"s","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],"points":[{"topic":"切换测试","path":[],"kind":"fact","text":"切换期间事实不丢失","why":"","when":"2026-12-24"}]}`), nil
	})
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	// First run deferred because mode flipped mid-flight; run next tick!
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if callNum != 2 {
		t.Fatalf("expected deferred legacy compress to re-run once in single-pass mode, got calls=%d", callNum)
	}
	var pts int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points`).Scan(&pts)
	if pts != 1 {
		t.Fatalf("expected 1 point preserved across legacy->single-pass switch, got %d", pts)
	}

	// 3. Switching single-pass -> legacy while a single-pass compress is IN-FLIGHT:
	// commits summary + points AND marks distill_mark=output_hash so legacy mode does NOT double-extract!
	ev2 := kbEvent{Source: "ext:larkx", Ref: "sw-2", ChatName: "Switch2", MsgID: "1", ChatKind: "dm", At: base, Text: "important fact beta"}
	if err := in.enqueue(ev2); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	sp.kb.clock = func() time.Time { return base.Add(2*kbCompressQuietWindow + time.Second) }

	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane == kbLaneTopic {
			t.Fatal("legacy mode must NOT double-extract a batch already completed by single-pass compress")
		}
		// Flip single-pass -> legacy WHILE single-pass compress is in-flight!
		sp.kb.mu.Lock()
		sp.kb.settings.LegacyExtract = true
		sp.kb.mu.Unlock()
		return json.RawMessage(`{"summary":"single pass beta","one_line":"b","importance":"P1","relevance":80,"tags":[],"projects":[{"name":"切换项目","kind":"short","aliases":[],"update":"首条进展","my_role":""}],"people":[],"points":[{"topic":"切换测试二","path":[],"kind":"fact","text":"单次抽取完成后切回旧模式不重复抽","why":"","when":"2026-12-24"}]}`), nil
	})
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	// Now running in legacy mode — advance past cooldown and scheduleGeneration: ZERO kbLaneTopic jobs!
	sp.kb.clock = func() time.Time { return base.Add(24 * time.Hour) }
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	var dupTopicJobs int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneTopic).Scan(&dupTopicJobs)
	if dupTopicJobs != 0 {
		t.Fatalf("expected 0 duplicate legacy kbLaneTopic jobs after single-pass->legacy switch, got %d", dupTopicJobs)
	}
}

func TestKBDedupPreservesOperatorsDecimalsAndWhy(t *testing.T) {
	// 1. Direct matcher counterexamples: comparators and decimal points must never collapse.
	if exact, sim := kbPointTextMatch("延迟≥50ms报警", "延迟≤50ms报警"); exact || sim > 0 {
		t.Fatalf("≥50ms vs ≤50ms must not match, got exact=%v sim=%v", exact, sim)
	}
	if exact, sim := kbPointTextMatch("延迟1.5秒", "延迟15秒"); exact || sim > 0 {
		t.Fatalf("1.5秒 vs 15秒 must not match, got exact=%v sim=%v", exact, sim)
	}
	if kbPointWhyEquivalent("压测环境原因", "线上环境原因") {
		t.Fatal("distinct why values must not be treated as equivalent")
	}
	if kbPointWhyEquivalent("新增根因说明", "") {
		t.Fatal("new non-empty why against empty existing why must route to merge")
	}

	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	day1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	day2 := day1.Add(24 * time.Hour)
	sp.kb.clock = func() time.Time { return day1 }

	ev1 := kbEvent{Source: "ext:larkx", Ref: "dd-1", ChatName: "Day1", MsgID: "1", ChatKind: "dm", At: day1, Text: "d1"}
	ev2 := kbEvent{Source: "ext:larkx", Ref: "dd-2", ChatName: "Day2", MsgID: "1", ChatKind: "dm", At: day2, Text: "d2"}
	for _, ev := range []kbEvent{ev1, ev2} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c1, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(ev1))
	c2, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(ev2))

	// 2. In-batch counterexample: ≥50ms vs ≤50ms, 1.5秒 vs 15秒, and same text with distinct why
	// MUST ALL be preserved in kb_topic_pending (none silently dropped in-batch).
	respInBatch := json.RawMessage(`{
		"summary":"d1","one_line":"d1","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
		"points":[
			{"topic":"告警规则","path":[],"kind":"fact","text":"延迟≥50ms报警","why":"线上SLA阈值","when":"2026-12-20"},
			{"topic":"告警规则","path":[],"kind":"fact","text":"延迟≤50ms报警","why":"低延迟异常检测","when":"2026-12-20"},
			{"topic":"延迟指标","path":[],"kind":"fact","text":"延迟1.5秒","why":"单次调用","when":"2026-12-20"},
			{"topic":"延迟指标","path":[],"kind":"fact","text":"延迟15秒","why":"全链路总耗时","when":"2026-12-20"},
			{"topic":"权限控制","path":[],"kind":"decision","text":"默认需要复核","why":"安全合规要求","when":"2026-12-20"},
			{"topic":"权限控制","path":[],"kind":"decision","text":"默认需要复核","why":"财务审计要求","when":"2026-12-20"}
		]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: c1.ID, InputHash: c1.InputHash}, c1, respInBatch); err != nil {
		t.Fatal(err)
	}
	var inBatchPending int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&inBatchPending)
	if inBatchPending != 6 {
		t.Fatalf("in-batch distinct facts (≥/≤, 1.5/15, distinct why) must all enter pending, got %d", inBatchPending)
	}

	// 3. In-flight counterexample: c2 sends same text with a 3rd distinct why while c1 is still pending.
	sp.kb.clock = func() time.Time { return day2 }
	respInFlight := json.RawMessage(`{
		"summary":"d2-inflight","one_line":"d2","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
		"points":[
			{"topic":"权限控制","path":[],"kind":"decision","text":"默认需要复核","why":"法务审批要求","when":"2026-12-21"}
		]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: c2.ID, InputHash: c2.InputHash}, c2, respInFlight); err != nil {
		t.Fatal(err)
	}
	var permPending int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE text='默认需要复核'`).Scan(&permPending)
	if permPending != 3 {
		t.Fatalf("in-flight distinct why must not be dropped, got pending=%d", permPending)
	}

	// 4. Cross-day counterexample against stored kb_topic_points:
	// Store Day 1 points directly, then send Day 2 counterexamples (≤50ms, 15秒, different why)
	// and 1 exact+same-why match.
	seedKBNode(t, sp, "auto-topic-xday", kbKindTopic, "跨天对照")
	xTopic, _ := (&kbObjectStore{db: sp.db}).get("auto-topic-xday")
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := saveKBTopicPointsTx(ctx, tx, xTopic, []kbStoredTopicPoint{
		{ID: "p1", Kind: "fact", Text: "告警阈值≥50ms", Why: "生产环境", When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: c1.ID, Day: "2026-12-20"}}, CreatedAt: day1.Unix()},
		{ID: "p2", Kind: "fact", Text: "超时配置1.5秒", Why: "读接口", When: "2026-12-20", Sources: []kbMapSourceRef{{Kind: kbKindChat, ID: c1.ID, Day: "2026-12-20"}}, CreatedAt: day1.Unix()},
	}, "", day1.Unix()); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	tx2, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.fileTopicPointListTx(ctx, tx2, c2, []kbTopicPoint{
		{Topic: "跨天对照", KBPoint: KBPoint{Kind: "fact", Text: "告警阈值≤50ms", Why: "生产环境", When: "2026-12-21"}},
		{Topic: "跨天对照", KBPoint: KBPoint{Kind: "fact", Text: "超时配置15秒", Why: "读接口", When: "2026-12-21"}},
		{Topic: "跨天对照", KBPoint: KBPoint{Kind: "fact", Text: "告警阈值≥50ms", Why: "灰度和压测环境原因不同", When: "2026-12-21"}},
		{Topic: "跨天对照", KBPoint: KBPoint{Kind: "fact", Text: "超时配置1.5秒", Why: "读接口", When: "2026-12-21"}},
	}, "2026-12-21", false, false); err != nil {
		tx2.Rollback()
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}

	// Only p2 ("超时配置1.5秒", identical why) should have direct-attached c2;
	// p1 must keep only c1, and the 3 distinct items must be in kb_topic_pending!
	xPts, _ := loadKBTopicPoints(sp.db, xTopic.ID)
	if len(xPts) != 2 || len(xPts[0].Sources) != 1 || len(xPts[1].Sources) != 2 {
		t.Fatalf("unexpected cross-day point sources: p1=%+v p2=%+v", xPts[0].Sources, xPts[1].Sources)
	}
	var xPend int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id=?`, xTopic.ID).Scan(&xPend)
	if xPend != 3 {
		t.Fatalf("expected 3 distinct cross-day points queued for topic_merge, got %d", xPend)
	}
}

func TestKBNoSilentPointDropsSplitAndIdempotentPartialRetry(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()

	// 1. Validate 100 / 160 / 161-compound / 161-unbreakable / >8 / bad-date / missing-points vs [].
	makeRunes := func(n int) string { return strings.Repeat("甲", n) }
	rep100 := kbValidateAndExpandTopicPoints([]kbTopicPoint{
		{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: makeRunes(100), When: "2026-12-20"}},
		{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: makeRunes(160), When: "2026-12-20"}},
	})
	if len(rep100.Accepted) != 2 || rep100.RejectedCount != 0 {
		t.Fatalf("100 and 160 rune points must be accepted: %+v", rep100)
	}

	// 161-rune compound point splits cleanly on clause boundary into 2 valid points.
	compound161 := makeRunes(90) + "；" + makeRunes(70) // 161 runes total
	repSplit := kbValidateAndExpandTopicPoints([]kbTopicPoint{
		{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: compound161, When: "2026-12-20"}},
	})
	if len(repSplit.Accepted) != 2 || repSplit.RejectedCount != 0 {
		t.Fatalf("161-rune compound point must split into 2 accepted points: %+v", repSplit)
	}

	// 161-rune unbreakable point is rejected (not silently dropped).
	unbreakable161 := makeRunes(161)
	repLong := kbValidateAndExpandTopicPoints([]kbTopicPoint{
		{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: unbreakable161, When: "2026-12-20"}},
	})
	if len(repLong.Accepted) != 0 || repLong.RejectedCount != 1 || repLong.Reasons["text_too_long"] != 1 {
		t.Fatalf("161-rune unbreakable point must record text_too_long rejection: %+v", repLong)
	}

	// Over-limit (>8 points) records over_limit rejections instead of silently truncating.
	tenPts := make([]kbTopicPoint, 10)
	for i := range tenPts {
		tenPts[i] = kbTopicPoint{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: fmt.Sprintf("条目%d", i+1)}}
	}
	repOver := kbValidateAndExpandTopicPoints(tenPts)
	if len(repOver.Accepted) != kbTopicPointLimit || repOver.RejectedCount != 2 || repOver.Reasons["over_limit"] != 2 {
		t.Fatalf(">8 points must record over_limit=2: %+v", repOver)
	}

	// Bad date is recorded as invalid_date.
	repDate := kbValidateAndExpandTopicPoints([]kbTopicPoint{
		{Topic: "边界测试", KBPoint: KBPoint{Kind: "fact", Text: "坏日期测试", When: "2026-13-99"}},
	})
	if repDate.RejectedCount != 1 || repDate.Reasons["invalid_date"] != 1 {
		t.Fatalf("bad date must record invalid_date: %+v", repDate)
	}

	// Missing "points" field vs explicit "points": [] in single-pass mode.
	if _, _, err := parseKBCompressResult(json.RawMessage(`{"summary":"s","one_line":"o","importance":"P2","relevance":50}`), true); err == nil {
		t.Fatal("missing points field in single-pass mode must return error")
	}
	if _, repEmpty, err := parseKBCompressResult(json.RawMessage(`{"summary":"s","one_line":"o","importance":"P2","relevance":50,"points":[]}`), true); err != nil || len(repEmpty.Accepted) != 0 || repEmpty.RejectedCount != 0 {
		t.Fatalf("explicit empty points array must succeed: rep=%+v err=%v", repEmpty, err)
	}

	// 2. Partial failure commits accepted points idempotently, logs anonymous rejection
	// (ZERO raw text), keeps cursor unadvanced, and retries cleanly without duplicating accepted items.
	base := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }
	ev := kbEvent{Source: "ext:larkx", Ref: "partial-chat", ChatName: "Partial", MsgID: "1", ChatKind: "dm", At: base, Text: "partial test"}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chatID := kbObjectIDFor(ev)
	sp.kb.clock = func() time.Time { return base.Add(kbCompressQuietWindow + time.Second) }

	const secretBody = "SENSITIVE_BODY_NEVER_IN_REJECTION_LOG_7731"
	attempt := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		attempt++
		if attempt == 1 {
			return json.RawMessage(`{
				"summary":"s1","one_line":"o1","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
				"points":[
					{"topic":"重试测试","path":[],"kind":"fact","text":"合法知识点一","why":"","when":"2026-12-22"},
					{"topic":"重试测试","path":[],"kind":"fact","text":"` + secretBody + `","why":"","when":"2026-99-99"}
				]
			}`), nil
		}
		return json.RawMessage(`{
			"summary":"s2","one_line":"o2","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[],
			"points":[
				{"topic":"重试测试","path":[],"kind":"fact","text":"合法知识点一","why":"","when":"2026-12-22"},
				{"topic":"重试测试","path":[],"kind":"fact","text":"修复后的知识点二","why":"","when":"2026-12-22"}
			]
		}`), nil
	})
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}

	// After attempt 1: accepted point 1 persisted, rejection logged anonymously (zero raw text),
	// cursor NOT advanced, job still pending for retry!
	var pendingAfter1, rejAcc, rejCnt int
	var rejReasons, rejBatch string
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&pendingAfter1)
	if pendingAfter1 != 1 {
		t.Fatalf("expected 1 accepted point persisted on partial failure, got %d", pendingAfter1)
	}
	if err := sp.db.QueryRow(`SELECT batch_hash, accepted_count, rejected_count, reasons_json FROM kb_point_rejections WHERE object_id=?`, chatID).
		Scan(&rejBatch, &rejAcc, &rejCnt, &rejReasons); err != nil {
		t.Fatalf("expected anonymous rejection record: %v", err)
	}
	if rejBatch == "" || rejAcc != 1 || rejCnt != 1 || !strings.Contains(rejReasons, "invalid_date") || strings.Contains(rejReasons, secretBody) {
		t.Fatalf("unexpected rejection record: batch=%q acc=%d rej=%d reasons=%s", rejBatch, rejAcc, rejCnt, rejReasons)
	}
	meta1, _ := loadKBEntityMeta(sp.db, chatID)
	if meta1.CoveredEventID != "" {
		t.Fatalf("cursor must not advance on partial rejection, got %q", meta1.CoveredEventID)
	}

	// Clear backoff and run attempt 2: point 1 is NOT duplicated, point 2 is added, job completes!
	if _, err := sp.db.Exec(`UPDATE kb_jobs SET next_run_at=0 WHERE object_id=?`, chatID); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var pendingAfter2 int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&pendingAfter2)
	if pendingAfter2 != 2 {
		t.Fatalf("idempotent retry must yield exactly 2 unique pending points (no dup of point 1), got %d", pendingAfter2)
	}
	var jobStatus string
	sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=? AND lane='compress' ORDER BY rowid DESC LIMIT 1`, chatID).Scan(&jobStatus)
	if jobStatus != kbJobDone {
		t.Fatalf("expected compress job done after retry, got %q", jobStatus)
	}

	// 3. topic_merge failed op validation must preserve failed candidate row in kb_topic_pending.
	var topicID string
	sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='topic' AND title='重试测试'`).Scan(&topicID)
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane != kbLaneTopicMerge {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		// c1 valid, c2 invalid (>160 runes text)
		return json.RawMessage(`{
			"note":"重试测试主题",
			"ops":[
				{"op":"add","from":["c1"],"path":[],"kind":"fact","text":"合法知识点一","why":""},
				{"op":"add","from":["c2"],"path":[],"kind":"fact","text":"` + unbreakable161 + `","why":""}
			]
		}`), nil
	})
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var mergedPts, remainingPend int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE topic_id=?`, topicID).Scan(&mergedPts)
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending WHERE topic_id=?`, topicID).Scan(&remainingPend)
	if mergedPts != 1 || remainingPend != 1 {
		t.Fatalf("partial merge failure must commit c1 and retain failed c2 pending: pts=%d pending=%d", mergedPts, remainingPend)
	}
}

func TestKBModeSwitchTwoChunkBacklogLogAndRetryingJob(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()
	in := sp.kb.ingest
	ctx := context.Background()
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return base }

	// --- Case 1: 2-chunk overlong message starts in legacy, switches to single-pass before chunk 2 ---
	sp.kb.settings.LegacyExtract = true
	chunkBody := strings.Repeat("CHUNK1_FACT_ALPHA_0123456789\n", 1000) + "CHUNK2_TAIL_BETA_9876"
	evChunk := kbEvent{
		Source: "wb:notes", Ref: "two-chunk", ChatName: "TwoChunk", MsgID: "1",
		IsDoc: true, DocSignals: map[string]bool{kbRuleAuthored: true}, At: base, Text: chunkBody,
	}
	if err := in.enqueue(evChunk); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	docID := kbObjectIDFor(evChunk)

	compressCalls := 0
	topicCalls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		switch req.Lane {
		case kbLaneCompress:
			compressCalls++
			if compressCalls == 1 {
				// Chunk 1 ran in legacy mode; switch to single-pass BEFORE chunk 2!
				return json.RawMessage(`{"summary":"chunk1 legacy summary","one_line":"c1","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
			}
			// Chunk 2 must stay pinned in legacy mode (no "points" required) so chunk 1 isn't lost!
			return json.RawMessage(`{"summary":"chunk1+chunk2 full legacy summary","one_line":"c12","importance":"P1","relevance":80,"tags":[],"projects":[],"people":[]}`), nil
		case kbLaneTopic:
			topicCalls++
			return json.RawMessage(`{"points":[{"topic":"分片切换","path":[],"kind":"fact","text":"两片合并后的完整事实","why":"","when":"2026-12-24"}]}`), nil
		}
		return json.RawMessage(`{"note":"n","ops":[]}`), nil
	})

	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Flip legacy -> single-pass between chunk 1 and chunk 2!
	sp.kb.mu.Lock()
	sp.kb.settings.LegacyExtract = false
	sp.kb.mu.Unlock()

	// Run chunk 2 (pinned to legacy -> sets legacy_needs_distill), then scheduleGeneration drains kbLaneTopic ONCE.
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	// Extra tick must schedule ZERO additional kbLaneTopic calls.
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if compressCalls != 2 || topicCalls != 1 {
		t.Fatalf("2-chunk legacy->single-pass switch: compress=%d topic=%d, want 2/1", compressCalls, topicCalls)
	}
	var chunkPts int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_points WHERE text='两片合并后的完整事实'`).Scan(&chunkPts)
	if chunkPts != 1 {
		t.Fatalf("expected 1 extracted fact from 2-chunk switch, got %d", chunkPts)
	}

	// --- Case 2: Backlog legacy project log + new single-pass log + migrated row, toggle back to legacy ---
	seedKBNode(t, sp, "s0", kbKindChat, "Old")
	seedKBNode(t, sp, "s1", kbKindChat, "LegacyChat")
	seedKBNode(t, sp, "s2", kbKindChat, "SPChat")
	seedAutoProject(t, sp, "auto-project-mixlog", "MixLogProj", kbEntityMeta{ProjectStatus: "active"})
	// Row 1: migrated historical baseline (distilled=2) -> must NOT backfill!
	if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,distilled,created_at)
		VALUES('auto-project-mixlog','s0','Old','h0','MIGRATED_HISTORY_DO_NOT_BACKFILL',?,?)`, kbProjectLogDistilledMigrated, base.Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	// Row 2: legacy backlog row (distilled=0) -> MUST be distilled once!
	if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,distilled,created_at)
		VALUES('auto-project-mixlog','s1','LegacyChat','h1','LEGACY_BACKLOG_ROW_MUST_EXTRACT',?,?)`, kbProjectLogDistilledPending, base.Add(-2*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	// Row 3: single-pass appended row (distilled=1) -> must NOT be re-distilled when toggling back to legacy!
	if _, err := sp.db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,distilled,created_at)
		VALUES('auto-project-mixlog','s2','SPChat','h2','SINGLE_PASS_ALREADY_EXTRACTED_ROW',?,?)`, kbProjectLogDistilledDone, base.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	// Switch back to legacy mode and schedule project topic distill!
	sp.kb.mu.Lock()
	sp.kb.settings.LegacyExtract = true
	sp.kb.mu.Unlock()

	var projDistillPrompt string
	projDistillCalls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		if req.Lane == kbLaneTopic && strings.Contains(req.User, "MixLogProj") {
			projDistillCalls++
			projDistillPrompt = req.User
			return json.RawMessage(`{"points":[{"topic":"混合日志","path":[],"kind":"fact","text":"积压日志提取一次","why":"","when":"2026-12-24"}]}`), nil
		}
		return json.RawMessage(`{"points":[]}`), nil
	})
	if err := in.scheduleProjectTopicDistill(); err != nil {
		t.Fatal(err)
	}
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if projDistillCalls != 1 {
		t.Fatalf("expected exactly 1 project distill call, got %d", projDistillCalls)
	}
	if !strings.Contains(projDistillPrompt, "LEGACY_BACKLOG_ROW_MUST_EXTRACT") {
		t.Fatalf("project distill missed legacy backlog row:\n%s", projDistillPrompt)
	}
	if strings.Contains(projDistillPrompt, "SINGLE_PASS_ALREADY_EXTRACTED_ROW") || strings.Contains(projDistillPrompt, "MIGRATED_HISTORY_DO_NOT_BACKFILL") {
		t.Fatalf("project distill leaked single-pass or migrated row:\n%s", projDistillPrompt)
	}

	// --- Case 3: Queued/retrying legacy kbLaneTopic job across round-trip toggle ---
	// Enqueue a stale retrying kbLaneTopic job for docID (whose distill_mark == output_hash already!).
	var docObj *kbObject
	docObj, _ = (&kbObjectStore{db: sp.db}).get(docID)
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,attempt,next_run_at,lease_until,input_hash,last_error,created_at,updated_at)
		VALUES('retrying-topic-job','topic',?,'retry-dedupe','pending',1,0,0,?,'transient',?,?)`,
		docID, docObj.InputHash, base.Unix(), base.Unix()); err != nil {
		t.Fatal(err)
	}
	retryModelCalls := 0
	sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		retryModelCalls++
		return json.RawMessage(`{"points":[]}`), nil
	})
	if err := in.runDueJobs(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if retryModelCalls != 0 {
		t.Fatalf("already-covered retrying kbLaneTopic job must skip with 0 model calls, got %d", retryModelCalls)
	}
	var retrySt string
	sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE job_id='retrying-topic-job'`).Scan(&retrySt)
	if retrySt != kbJobSkipped {
		t.Fatalf("expected covered retrying job skipped, got %q", retrySt)
	}
}
