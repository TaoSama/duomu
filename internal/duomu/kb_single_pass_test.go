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

	// Seed an existing topic so compress receives it in # Existing topics.
	seedKBNode(t, sp, "auto-topic-cache", kbKindTopic, "构建缓存")
	if err := saveKBEntityMetaTx(sp.db, kbEntityMeta{ObjectID: "auto-topic-cache", Note: "缓存机制与调优"}); err != nil {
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

	// Both distinct facts (20400000 and 4.2 实测关闭) must enter kb_topic_pending (NOT blocked!).
	var pendingCnt int
	sp.db.QueryRow(`SELECT count(*) FROM kb_topic_pending`).Scan(&pendingCnt)
	if pendingCnt != 2 {
		t.Fatalf("distinct facts (different version / different status) must remain pending for merge, got pending=%d", pendingCnt)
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
	// After quiet window elapses, merge jobs schedule cleanly.
	sp.kb.clock = func() time.Time { return day2.Add(kbTopicMergeSingleQuiet + time.Second) }
	if err := in.scheduleTopicMerges(); err != nil {
		t.Fatal(err)
	}
	var mergeJobsAfterQuiet int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneTopicMerge).Scan(&mergeJobsAfterQuiet)
	if mergeJobsAfterQuiet != 2 {
		t.Fatalf("expected 2 merge jobs after quiet window, got %d", mergeJobsAfterQuiet)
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
		{Source: "ext:larkx", Ref: "dm-collab", ChatName: "DirectPeer", MsgID: "1", Sender: "DirectPeer", SenderID: "u_dm", ChatKind: "dm", At: now, Text: "和你对齐下方案"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "2", Sender: "Me", SenderID: "u_me", Mine: true, ChatKind: "group", At: now, Text: "启动任务"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "3", Sender: "PasserBy", SenderID: "u_passer", ChatKind: "group", NearMine: true, At: now.Add(time.Minute), Text: "+1 收到"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "4", Sender: "PhaseLead", SenderID: "u_lead", ChatKind: "group", NearMine: true, At: now.Add(2 * time.Minute), Text: "我来牵头四期交付"},
		{Source: "ext:larkx", Ref: "grp-1", ChatName: "大群", MsgID: "5", Sender: "LegacyUser", SenderID: "u_legacy", ChatKind: "group", NearMine: true, At: now.Add(3 * time.Minute), Text: "收到"},
	}
	for _, ev := range events {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 20); err != nil {
		t.Fatal(err)
	}

	// On ingest: DirectPeer (DM) created, LegacyUser (existing) kept & updated, PasserBy & PhaseLead NOT created yet.
	people, err := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]bool{}
	for _, p := range people {
		titles[p.Title] = true
	}
	if !titles["DirectPeer"] || !titles["LegacyUser"] || titles["PasserBy"] || titles["PhaseLead"] {
		t.Fatalf("unexpected people after ingest: %+v", titles)
	}

	// Group compress emits:
	// - PhaseLead with concrete role -> MUST create profile!
	// - PasserBy with generic note "群成员" -> MUST NOT create profile!
	// - LegacyUser with generic note "群成员" -> MUST keep existing profile and NOT overwrite real note!
	grpObj, _ := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(events[1]))
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, ObjectID: grpObj.ID, InputHash: grpObj.InputHash}, grpObj, json.RawMessage(`{
		"summary":"## 进展\nPhaseLead 牵头四期交付",
		"one_line":"四期分工",
		"importance":"P1",
		"relevance":80,
		"tags":[],
		"projects":[{"name":"四期交付","kind":"short","aliases":[],"update":"PhaseLead 牵头四期交付","my_role":""}],
		"people":[
			{"name":"PhaseLead","note":"牵头四期交付"},
			{"name":"PasserBy","note":"群成员"},
			{"name":"LegacyUser","note":"群成员"}
		],
		"points":[]
	}`)); err != nil {
		t.Fatal(err)
	}

	peopleAfter, _ := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	titlesAfter := map[string]bool{}
	for _, p := range peopleAfter {
		titlesAfter[p.Title] = true
	}
	if !titlesAfter["DirectPeer"] || !titlesAfter["LegacyUser"] || !titlesAfter["PhaseLead"] || titlesAfter["PasserBy"] {
		t.Fatalf("unexpected people after compress: %+v", titlesAfter)
	}
	legacyMeta, err := loadKBEntityMeta(sp.kb.db, legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if legacyMeta.Note != "历史档案负责人" {
		t.Fatalf("generic note must not clobber existing person note, got %q", legacyMeta.Note)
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
