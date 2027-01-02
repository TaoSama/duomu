package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestKBAlignA1ReplacesStaleLaneContributionsAndProtectsUserData(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a1-chat", MsgID: "m1", ChatKind: "group", Mine: true, Text: "Old project Alpha and NoteProj and PinnedProj discussion"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: sp.db}).list([]string{kbKindChat}, 10)
	if err != nil || len(objs) != 1 {
		t.Fatalf("chat setup: %d %v", len(objs), err)
	}
	source := &objs[0]

	// Seed generation 1: three projects + one topic from source.
	gen1Projects, _ := json.Marshal([]kbProjectCandidate{
		{Name: "Alpha Stale", Kind: "short", Evidence: "Alpha update", Summary: "## 目标\nAlpha", FromCompress: true},
		{Name: "Noted Project", Kind: "short", Evidence: "Noted update", Summary: "## 目标\nNoted", FromCompress: true},
		{Name: "Pinned Project", Kind: "short", Evidence: "Pinned update", Summary: "## 目标\nPinned", FromCompress: true},
	})
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: source.InputHash}, source, gen1Projects); err != nil {
		t.Fatal(err)
	}
	gen1Topics := json.RawMessage(`{"points":[{"topic":"CrossLaneTopic","path":[],"kind":"fact","text":"Keep topic across project replace"}]}`)
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, InputHash: source.InputHash}, source, gen1Topics); err != nil {
		t.Fatal(err)
	}

	// Exercise orphan cleanup with a legacy project that has no timeline row.
	if _, err := sp.db.Exec(`DELETE FROM kb_project_log WHERE project_id=(SELECT object_id FROM kb_objects WHERE title='Alpha Stale')`); err != nil {
		t.Fatal(err)
	}

	// Add a manual note to Noted Project and pin Pinned Project.
	var notedID, pinnedID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='project' AND title='Noted Project'`).Scan(&notedID); err != nil {
		t.Fatal(err)
	}
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='project' AND title='Pinned Project'`).Scan(&pinnedID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.appendNote(notedID, "- user manual note\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`UPDATE kb_objects SET pinned=1 WHERE object_id=?`, pinnedID); err != nil {
		t.Fatal(err)
	}
	// Mark an excluded link to verify A1 never deletes user exclusions.
	if err := (&kbCorrect{db: sp.db}).excludeLink(notedID, source.ID, kbDerivedLinkRelation, kbWriterUser, "manual"); err != nil {
		t.Fatal(err)
	}

	// Generation 2: new message arrives, input_hash changes; project lane now only emits "Beta Fresh".
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a1-chat", MsgID: "m2", ChatKind: "group", Mine: true, Text: "Now focusing only on Beta Fresh"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	source, err = (&kbObjectStore{db: sp.db}).get(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	gen2Projects, _ := json.Marshal([]kbProjectCandidate{
		{Name: "Beta Fresh", Kind: "short", Evidence: "Beta update", Summary: "## 目标\nBeta", FromCompress: true},
	})
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: source.InputHash}, source, gen2Projects); err != nil {
		t.Fatal(err)
	}

	// Alpha Stale had no note/pin -> auto-deleted.
	var count int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE title='Alpha Stale'`).Scan(&count)
	if count != 0 {
		t.Fatalf("stale auto project was not cleaned up: count=%d", count)
	}
	// Noted Project and Pinned Project must survive.
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id IN (?,?)`, notedID, pinnedID).Scan(&count)
	if count != 2 {
		t.Fatalf("noted/pinned project lost during replacement: count=%d", count)
	}
	// User exclusion link must survive.
	var linkState string
	if err := sp.db.QueryRow(`SELECT state FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
		notedID, source.ID, kbDerivedLinkRelation).Scan(&linkState); err != nil || linkState != kbLinkExcluded {
		t.Fatalf("excluded link was altered: state=%q err=%v", linkState, err)
	}
	// Topic lane contribution must be untouched by project lane replacement.
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic' AND title='CrossLaneTopic'`).Scan(&count)
	if count != 1 {
		t.Fatalf("project replacement touched topic lane: count=%d", count)
	}
}

func TestKBAlignA2CompressDebounceQuietAndBatchThreshold(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	baseTime := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	now := baseTime
	sp.kb.clock = func() time.Time { return now }

	// Single chat message should NOT immediately enqueue a compress job.
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "quiet-chat", MsgID: "m1", ChatKind: "group", Mine: true, Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	var jobs int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneCompress).Scan(&jobs)
	if jobs != 0 {
		t.Fatalf("chat compress should be debounced before quiet window, got %d jobs", jobs)
	}

	// Advancing past kbCompressQuietWindow schedules the compress job.
	now = baseTime.Add(kbCompressQuietWindow + time.Second)
	if err := in.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=?`, kbLaneCompress).Scan(&jobs)
	if jobs != 1 {
		t.Fatalf("expected 1 compress job after quiet window, got %d", jobs)
	}

	// Accumulating kbCompressBatchThreshold messages in a busy chat triggers immediately.
	for i := 1; i <= kbCompressBatchThreshold; i++ {
		if err := in.enqueue(kbEvent{
			Source: "ext:larkx", Ref: "busy-chat", MsgID: fmt.Sprintf("b%d", i),
			ChatKind: "group", Mine: true, Text: fmt.Sprintf("msg %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var busyJobs int
	sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE lane=? AND object_id=?`,
		kbLaneCompress, kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "busy-chat"})).Scan(&busyJobs)
	if busyJobs != 1 {
		t.Fatalf("expected immediate compress job at batch threshold %d, got %d", kbCompressBatchThreshold, busyJobs)
	}
}

func TestKBAlignA3TopicFullCatalogAndUnifiedNormalization(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	// Seed two chats: chat 1 creates topic "GUI 自动化".
	for _, ref := range []string{"c1", "c2"} {
		if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: ref, MsgID: "1", ChatKind: "dm", Text: "topic material " + ref}); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c1, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "c1"}))
	c2, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "c2"}))
	if err := sp.kb.store.writeText(summaryPathFor(c1), "summary c1"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(c2), "summary c2"); err != nil {
		t.Fatal(err)
	}

	raw1 := json.RawMessage(`{"points":[{"topic":"GUI 自动化","path":[],"kind":"practice","text":"使用无障碍树定位元素"}]}`)
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, InputHash: c1.InputHash}, c1, raw1); err != nil {
		t.Fatal(err)
	}

	// Chat 2 has never contributed to any topic yet, but renderTopic must see full-DB topics!
	_, userPrompt, _, err := in.renderTopic(c2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(userPrompt, "GUI 自动化") {
		t.Fatalf("renderTopic omitted global topic from another chat:\n%s", userPrompt)
	}

	// Chat 2 outputs spacing + fullwidth variant "ＧＵＩ自动化" -> must fold into the SAME topic node.
	raw2 := json.RawMessage(`{"points":[{"topic":"ＧＵＩ自动化","path":[],"kind":"pitfall","text":"避免固定坐标点击"}]}`)
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneTopic, InputHash: c2.InputHash}, c2, raw2); err != nil {
		t.Fatal(err)
	}
	var topicCount int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='topic'`).Scan(&topicCount)
	if topicCount != 1 {
		t.Fatalf("NFKC/space variant created duplicate topic: count=%d", topicCount)
	}

	// Verify Markdown link normalization parity with dup_origin.py.
	if kbNormName("P+N1 [16.0.0.1](http://16.0.0.1)") != kbNormName("P+N1 16.0.0.1") {
		t.Fatalf("markdown link normalization mismatch: %q vs %q",
			kbNormName("P+N1 [16.0.0.1](http://16.0.0.1)"), kbNormName("P+N1 16.0.0.1"))
	}
}

func TestKBAlignA4CompressContextAndAliasMatching(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	// Create existing auto project "Cache Migration" with alias "BuildCacheV2" and one_line.
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a4-c1", MsgID: "m1", ChatKind: "group", Mine: true, Text: "Initial chat about caching"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c1, err := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "a4-c1"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(c1), "## 这是什么\n旧摘要内容"); err != nil {
		t.Fatal(err)
	}

	// Compress returns a project whose name is NOT a verbatim substring of body, plus aliases and my_role.
	compressRaw := json.RawMessage(`{
		"summary":"## 进展\n推进构建缓存迁移",
		"one_line":"推进缓存迁移",
		"importance":"P1",
		"relevance":85,
		"tags":["cache","build"],
		"projects":[{"name":"Cache Migration","kind":"short","aliases":["BuildCacheV2"],"update":"完成了缓存迁移方案评审","my_role":"owner"}],
		"people":[],
		"points":[]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, InputHash: c1.InputHash}, c1, compressRaw); err != nil {
		t.Fatal(err)
	}
	fake := &kbFakeExecutor{replies: []json.RawMessage{
		json.RawMessage(`{"summary":"## 目标\n完成构建缓存迁移"}`),
	}}
	sp.kb.executor = fake
	projRaw, err := in.generateProjects(ctx, c1)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("expected 1 rewrite call (no discover), got %d", len(fake.calls))
	}
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: c1.InputHash}, c1, projRaw); err != nil {
		t.Fatal(err)
	}

	// Verify compress input for a second chat sees KnownProjects + previous summary + tags.
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a4-c2", MsgID: "m1", ChatKind: "group", Mine: true, Text: "BuildCacheV2 rolled out to staging"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	c2, err := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "a4-c2"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText(summaryPathFor(c2), "## 这是什么\n之前的压缩上下文"); err != nil {
		t.Fatal(err)
	}
	_, userPrompt, _, _, _, err := in.renderLane(kbLaneCompress, c2, in.engine.singlePassExtract())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(userPrompt, "Cache Migration") || !strings.Contains(userPrompt, "BuildCacheV2") || !strings.Contains(userPrompt, "之前的压缩上下文") {
		t.Fatalf("compress input missing known project/alias/old summary:\n%s", userPrompt)
	}

	// Chat 2 mentions the alias "BuildCacheV2" -> must match existing "Cache Migration", NOT create a 2nd project!
	compressRaw2 := json.RawMessage(`{
		"summary":"## 进展\nBuildCacheV2 上线预发",
		"one_line":"预发上线",
		"importance":"P1",
		"relevance":80,
		"tags":["cache"],
		"projects":[{"name":"BuildCacheV2","kind":"short","aliases":[],"update":"已上线预发环境","my_role":""}],
		"people":[],
		"points":[]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, InputHash: c2.InputHash}, c2, compressRaw2); err != nil {
		t.Fatal(err)
	}
	fake.replies = []json.RawMessage{json.RawMessage(`{"summary":"## 目标\nBuildCacheV2 预发验证"}`)}
	projRaw2, err := in.generateProjects(ctx, c2)
	if err != nil {
		t.Fatal(err)
	}
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: c2.InputHash}, c2, projRaw2); err != nil {
		t.Fatal(err)
	}
	var projCount int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='project'`).Scan(&projCount)
	if projCount != 1 {
		t.Fatalf("alias match should reuse existing project, got %d projects", projCount)
	}
}

func TestKBAlignA5PeopleHashedHandleAndForgetCleanup(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	const rawSenderID = "ou_secret_sender_identifier_999"
	if err := in.enqueue(kbEvent{
		Source: "ext:larkx", Ref: "a5-chat", MsgID: "m1",
		Sender: "Alice", SenderID: rawSenderID, ChatKind: "dm",
		Text: "Let's finalize the release checklist tomorrow.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	chat, _ := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "a5-chat"}))

	compressRaw := json.RawMessage(`{
		"summary":"## 进展\n确认发布清单",
		"one_line":"确认发布清单",
		"importance":"P1",
		"relevance":80,
		"tags":["release"],
		"projects":[],
		"people":[{"name":"Alice","note":"发布负责人，与我对接上线清单"}],
		"points":[]
	}`)
	if err := in.applyLaneResult(kbJob{Lane: kbLaneCompress, InputHash: chat.InputHash}, chat, compressRaw); err != nil {
		t.Fatal(err)
	}

	var personID, title string
	if err := sp.db.QueryRow(`SELECT object_id, title FROM kb_objects WHERE kind='person'`).Scan(&personID, &title); err != nil {
		t.Fatalf("expected person object: %v", err)
	}
	if title != "Alice" || strings.Contains(personID, rawSenderID) {
		t.Fatalf("unexpected person id/title: id=%q title=%q", personID, title)
	}
	handlesRaw, err := sp.kb.store.readText(kbPersonHandlesPath(personID))
	if err != nil {
		t.Fatalf("read handles.json: %v", err)
	}
	if strings.Contains(string(handlesRaw), rawSenderID) {
		t.Fatalf("raw SenderID leaked into handles.json: %s", handlesRaw)
	}

	// Forgetting ext:larkx cleans up the derived person and its handles.json.
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatal(err)
	}
	var count int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE kind='person'`).Scan(&count)
	if count != 0 {
		t.Fatalf("person survived forgetSource: count=%d", count)
	}
}

func TestKBAlignA7PruneStaleNodesAndRollback(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	in := sp.kb.ingest
	ctx := context.Background()

	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a7-chat", MsgID: "m1", ChatKind: "group", Mine: true, Text: "v1"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	src, err := (&kbObjectStore{db: sp.db}).get(kbObjectIDFor(kbEvent{Source: "ext:larkx", Ref: "a7-chat"}))
	if err != nil {
		t.Fatal(err)
	}

	// Create 2 projects (one plain stale, one with manual note) and 1 topic under old input_hash.
	gen1, _ := json.Marshal([]kbProjectCandidate{
		{Name: "StaleOnlyProj", Kind: "short", Evidence: "old", Summary: "## 目标\nold", FromCompress: true},
		{Name: "NotedStaleProj", Kind: "short", Evidence: "old", Summary: "## 目标\nold", FromCompress: true},
	})
	if err := in.applyGenerated(ctx, kbJob{Lane: kbLaneProject, InputHash: src.InputHash}, src, gen1); err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.storeGeneratedWithID(ctx, tx, src, kbKindTopic, "", "StaleTopic", "# StaleTopic\n\n- 【事实】old point\n", "", []KBPoint{{Kind: "fact", Text: "old point"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var notedID string
	if err := sp.db.QueryRow(`SELECT object_id FROM kb_objects WHERE title='NotedStaleProj'`).Scan(&notedID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.appendNote(notedID, "- keep me\n"); err != nil {
		t.Fatal(err)
	}

	// The stale-project rollback fixture represents an unanchored legacy node.
	if _, err := sp.db.Exec(`DELETE FROM kb_project_log WHERE project_id=(SELECT object_id FROM kb_objects WHERE title='StaleOnlyProj')`); err != nil {
		t.Fatal(err)
	}

	// Advance source to a newer input_hash. Without a superseding generation,
	// pruning must preserve the sole latest generation (P2-1).
	if err := in.enqueue(kbEvent{Source: "ext:larkx", Ref: "a7-chat", MsgID: "m2", ChatKind: "group", Mine: true, Text: "v2"}); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`DELETE FROM kv WHERE k=?`, kbPruneStaleV1Key); err != nil {
		t.Fatal(err)
	}
	soleRep, err := sp.kb.pruneStaleGenerationNodes()
	if err != nil || !soleRep.Skipped {
		t.Fatalf("sole latest generation must be preserved before replacement: %+v err=%v", soleRep, err)
	}

	// Now seed superseding v2 generation rows directly (simulating legacy
	// multi-generation accumulation where old rows were left behind).
	srcV2, err := (&kbObjectStore{db: sp.db}).get(src.ID)
	if err != nil {
		t.Fatal(err)
	}
	tx2, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.storeGeneratedWithID(ctx, tx2, srcV2, kbKindProject, "", "FreshV2Proj", "## 目标\nv2", "v2", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := in.storeGeneratedWithID(ctx, tx2, srcV2, kbKindTopic, "", "FreshV2Topic", "# FreshV2Topic\n\n- 【事实】v2 point\n", "", []KBPoint{{Kind: "fact", Text: "v2 point"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}

	rep, err := sp.kb.pruneStaleGenerationNodes()
	if err != nil {
		t.Fatal(err)
	}
	if rep.OpPath == "" || rep.StaleRows != 3 || rep.RemovedNodes[kbKindProject] != 1 || rep.RemovedNodes[kbKindTopic] != 1 {
		t.Fatalf("unexpected prune report: %+v", rep)
	}
	// NotedStaleProj and FreshV2* must NOT be deleted!
	var count int
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE object_id=?`, notedID).Scan(&count)
	if count != 1 {
		t.Fatalf("noted project deleted by prune: count=%d", count)
	}
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE title IN ('StaleOnlyProj','StaleTopic')`).Scan(&count)
	if count != 0 {
		t.Fatalf("stale nodes were not removed: count=%d", count)
	}

	// Rollback must restore everything atomically.
	if err := sp.kb.rollbackPruneStaleNodes(rep.OpPath); err != nil {
		t.Fatal(err)
	}
	sp.db.QueryRow(`SELECT count(*) FROM kb_objects WHERE title IN ('StaleOnlyProj','StaleTopic','NotedStaleProj','FreshV2Proj','FreshV2Topic')`).Scan(&count)
	if count != 5 {
		t.Fatalf("rollback failed to restore nodes: count=%d", count)
	}
	sp.db.QueryRow(`SELECT count(*) FROM kb_generated`).Scan(&count)
	if count != 5 {
		t.Fatalf("rollback failed to restore kb_generated: count=%d", count)
	}
}
