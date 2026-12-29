package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestKBAlignB4IngestPersonBidirectionalLinksAndModelFreeSummary(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	const aliceRaw = "ou_secret_alice_01"
	const bobRaw = "ou_secret_bob_02"
	const selfRaw = "ou_secret_self_00"
	const botRaw = "cli_bot_001"

	events := []kbEvent{
		{Source: "ext:larkx", Ref: "dm-alice", ChatName: "Alice", MsgID: "m1", Sender: "Alice", SenderID: aliceRaw, ChatKind: "dm", At: now, Text: "Let us finalize Billing Core rollout."},
		{Source: "ext:larkx", Ref: "grp-core", ChatName: "Core Team", MsgID: "m2", Sender: "Me", SenderID: selfRaw, Mine: true, ChatKind: "group", At: now, Text: "Starting Billing Core review."},
		{Source: "ext:larkx", Ref: "grp-core", ChatName: "Core Team", MsgID: "m3", Sender: "Alice", SenderID: aliceRaw, ChatKind: "group", NearMine: true, At: now.Add(time.Minute), Text: "I will verify the ledger."},
		{Source: "ext:larkx", Ref: "grp-core", ChatName: "Core Team", MsgID: "m4", Sender: "Bob", SenderID: bobRaw, ChatKind: "group", NearMine: true, At: now.Add(2 * time.Minute), Text: "I own the migration script."},
		{Source: "ext:larkx", Ref: "bot-alert", ChatName: "Alert Bot", MsgID: "m5", Sender: "AlertBot", SenderID: botRaw, ChatKind: "bot", At: now, Text: "Deployment ok."},
	}
	for _, ev := range events {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 20); err != nil {
		t.Fatal(err)
	}

	// Only DM counterpart (Alice) is created deterministically on raw ingest;
	// group-only sender Bob waits for compress to identify a clear role/responsibility.
	people, err := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 1 || people[0].Title != "Alice" {
		t.Fatalf("expected only DM person Alice on ingest, got %d: %+v", len(people), people)
	}
	alice := people[0]
	if strings.Contains(alice.ID, aliceRaw) {
		t.Fatalf("raw SenderID leaked into person object_id: %s", alice.ID)
	}
	handlesRaw, err := sp.kb.store.readText(kbPersonHandlesPath(alice.ID))
	if err != nil {
		t.Fatalf("expected handles.json for %s: %v", alice.ID, err)
	}
	if strings.Contains(string(handlesRaw), aliceRaw) {
		t.Fatalf("raw SenderID leaked into handles.json: %s", handlesRaw)
	}

	// Verify bidirectional person <-> chat links exist for Alice.
	dmID := kbObjectIDFor(events[0])
	grpID := kbObjectIDFor(events[1])
	for _, pair := range [][3]string{
		{alice.ID, dmID, kbDerivedLinkRelation},
		{dmID, alice.ID, kbLinkParticipates},
		{alice.ID, grpID, kbDerivedLinkRelation},
		{grpID, alice.ID, kbLinkParticipates},
	} {
		var c int
		if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND state='active'`,
			pair[0], pair[1], pair[2]).Scan(&c); err != nil || c != 1 {
			t.Fatalf("expected link %v, count=%d err=%v", pair, c, err)
		}
	}

	// Run compress on group chat (creates project Billing Core, notes Bob) and DM chat (P0, 95, DM summary).
	grpObj, err := (&kbObjectStore{db: sp.kb.db}).get(grpID)
	if err != nil {
		t.Fatal(err)
	}
	dmObj, err := (&kbObjectStore{db: sp.kb.db}).get(dmID)
	if err != nil {
		t.Fatal(err)
	}
	grpCompress := json.RawMessage(`{
		"summary":"# Core Team\n\nGroup progress details.",
		"one_line":"GROUP_ONE_LINE_MUST_NOT_APPEAR_ON_PERSON",
		"importance":"P0",
		"relevance":70,
		"tags":["Billing"],
		"projects":[{"name":"Billing Core","kind":"long","update":"Kickoff ledger & migration","aliases":["BillCore"],"my_role":"Owner"}],
		"people":[{"name":"Bob","note":"负责数据迁移脚本"}]
	}`)
	if err := in.applyLaneResult(kbJob{ID: "j-grp", Lane: kbLaneCompress, ObjectID: grpObj.ID, InputHash: grpObj.InputHash}, grpObj, grpCompress); err != nil {
		t.Fatalf("apply group compress: %v", err)
	}
	dmCompress := json.RawMessage(`{
		"summary":"# Alice\n\nAligned on Friday rollout checklist.",
		"one_line":"Aligned rollout checklist",
		"importance":"P0",
		"relevance":95,
		"tags":["Core","Rollout"],
		"projects":[],
		"people":[{"name":"Alice","note":"主导发布核对"}]
	}`)
	if err := in.applyLaneResult(kbJob{ID: "j-dm", Lane: kbLaneCompress, ObjectID: dmObj.ID, InputHash: dmObj.InputHash}, dmObj, dmCompress); err != nil {
		t.Fatalf("apply dm compress: %v", err)
	}

	// After group compress identifies Bob's clear responsibility, Bob must now
	// exist with hashed handle and bidirectional group links.
	peopleAfter, err := (&kbObjectStore{db: sp.kb.db}).list([]string{kbKindPerson}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(peopleAfter) != 2 {
		t.Fatalf("expected 2 people (Alice, Bob) after group compress, got %d: %+v", len(peopleAfter), peopleAfter)
	}
	var bob kbObject
	for _, p := range peopleAfter {
		if p.Title == "Bob" {
			bob = p
		}
	}
	if bob.ID == "" || strings.Contains(bob.ID, bobRaw) {
		t.Fatalf("unexpected Bob person object: %+v", bob)
	}
	bobHandlesRaw, err := sp.kb.store.readText(kbPersonHandlesPath(bob.ID))
	if err != nil || strings.Contains(string(bobHandlesRaw), bobRaw) {
		t.Fatalf("bob handles.json err=%v raw=%q", err, bobHandlesRaw)
	}
	for _, pair := range [][3]string{
		{bob.ID, grpID, kbDerivedLinkRelation},
		{grpID, bob.ID, kbLinkParticipates},
	} {
		var c int
		if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND state='active'`,
			pair[0], pair[1], pair[2]).Scan(&c); err != nil || c != 1 {
			t.Fatalf("expected bob link %v, count=%d err=%v", pair, c, err)
		}
	}

	// Verify bidirectional person <-> project (member) links for both Alice and Bob.
	var projID string
	if err := sp.kb.db.QueryRow(`SELECT object_id FROM kb_objects WHERE kind='project' AND title='Billing Core'`).Scan(&projID); err != nil {
		t.Fatalf("expected Billing Core project: %v", err)
	}
	for _, pid := range []string{alice.ID, bob.ID} {
		for _, pair := range [][2]string{{pid, projID}, {projID, pid}} {
			var c int
			if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND state='active'`,
				pair[0], pair[1], kbLinkMember).Scan(&c); err != nil || c != 1 {
				t.Fatalf("expected member link %v, count=%d err=%v", pair, c, err)
			}
		}
	}

	// Verify DM vs group score sync.
	aliceMeta, err := loadKBEntityMeta(sp.kb.db, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if aliceMeta.Importance != "P0" || aliceMeta.Relevance != 95 {
		t.Fatalf("alice meta = (%s, %d), want (P0, 95)", aliceMeta.Importance, aliceMeta.Relevance)
	}
	bobMeta, err := loadKBEntityMeta(sp.kb.db, bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Group P0 caps to P1 for group-derived person importance.
	if bobMeta.Importance != "P1" || bobMeta.Relevance != 70 || bobMeta.Note != "负责数据迁移脚本" {
		t.Fatalf("bob meta = (%s, %d, %q), want (P1, 70, 负责数据迁移脚本)", bobMeta.Importance, bobMeta.Relevance, bobMeta.Note)
	}

	// Verify model-free Alice summary.md assembly at summaryPathFor(alice).
	aliceSumRaw, err := sp.kb.store.readText(summaryPathFor(&alice))
	if err != nil {
		t.Fatalf("read alice summary: %v", err)
	}
	aliceSum := string(aliceSumRaw)
	if strings.Contains(aliceSum, "projects/") || strings.Contains(aliceSum, "chats/") {
		t.Fatalf("person summary must not leak internal paths:\n%s", aliceSum)
	}
	for _, want := range []string{
		"# Alice",
		"主导发布核对",
		"重要级 P0 · 与我相关性 95",
		"## 项目",
		"Billing Core",
		"## 会话",
		"Aligned rollout checklist",
		"## 和我的私聊",
		"Aligned on Friday rollout checklist.",
	} {
		if !strings.Contains(aliceSum, want) {
			t.Fatalf("alice summary missing %q:\n%s", want, aliceSum)
		}
	}
	if strings.Contains(aliceSum, "GROUP_ONE_LINE_MUST_NOT_APPEAR_ON_PERSON") {
		t.Fatalf("group one_line must be omitted from person summary:\n%s", aliceSum)
	}
	// Verify FTS indexing for person.
	var docCount int
	if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM search_docs WHERE doc_id=?`, "kb:person:"+alice.ID).Scan(&docCount); err != nil || docCount != 1 {
		t.Fatalf("expected FTS search_docs row for person, count=%d err=%v", docCount, err)
	}
}

func TestKBAlignB5FeishuItemsExtractionTaggingProjectLinkAndBackoff(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	// Seed a known project with an alias.
	seedAutoProject(t, sp, "auto-project-pay", "Payments Revamp", kbEntityMeta{
		Aliases: []string{"PayV2"},
		OneLine: "Payments architecture upgrade",
	})

	// Ingest larkx messages containing doc links, minutes link, card view link, duplicate URL and non-Feishu URL.
	ev1 := kbEvent{
		Source:   "ext:larkx",
		Ref:      "pay-room",
		ChatName: "Payments Sync",
		MsgID:    "m1",
		Sender:   "Carol",
		SenderID: "ou_carol_1",
		ChatKind: "group",
		Mine:     true,
		At:       now,
		Text:     "请看 [支付方案评审](https://team.feishu.cn/docx/DocTok123?from=chat#block1) 和妙记 https://team.larkoffice.com/minutes/MinTok456?from=share 以及外部 https://example.com/docx/Ignored999",
		View: &extproto.MessageView{
			Kind:  "card",
			Title: "分享文档",
			Nodes: []extproto.MessageNode{
				{Kind: "link", Text: "架构白皮书", URL: "https://team.feishu.cn/wiki/WikiTok789?tab=2"},
			},
		},
	}
	// Duplicate URL without title should keep the better existing title.
	ev2 := kbEvent{
		Source:   "ext:larkx",
		Ref:      "pay-room",
		ChatName: "Payments Sync",
		MsgID:    "m2",
		Sender:   "Carol",
		SenderID: "ou_carol_1",
		ChatKind: "group",
		Mine:     true,
		At:       now.Add(time.Minute),
		Text:     "再次同步 https://team.feishu.cn/docx/DocTok123?utm_source=x",
	}
	for _, ev := range []kbEvent{ev1, ev2} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}

	docID := kbItemObjectID("https://team.feishu.cn/docx/DocTok123")
	minID := kbItemObjectID("https://team.larkoffice.com/minutes/MinTok456")
	wikiID := kbItemObjectID("https://team.feishu.cn/wiki/WikiTok789")

	var itemCount int
	if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_items`).Scan(&itemCount); err != nil || itemCount != 3 {
		t.Fatalf("kb_items count = %d (err=%v), want 3", itemCount, err)
	}
	var docTitle string
	if err := sp.kb.db.QueryRow(`SELECT title FROM kb_objects WHERE object_id=?`, docID).Scan(&docTitle); err != nil || docTitle != "支付方案评审" {
		t.Fatalf("doc title = %q (err=%v), want 支付方案评审", docTitle, err)
	}
	var minKind string
	if err := sp.kb.db.QueryRow(`SELECT item_kind FROM kb_items WHERE object_id=?`, minID).Scan(&minKind); err != nil || minKind != "meetings" {
		t.Fatalf("minutes item_kind = %q (err=%v), want meetings", minKind, err)
	}

	// First tagging run: model tags docID (matching project by alias "PayV2") and minID (unknown project -> must not invent), omits wikiID!
	calls := 0
	sp.kb.executor = &kbB3FuncExecutor{fn: func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		calls++
		if req.Lane != kbLaneItems {
			t.Fatalf("unexpected lane %q", req.Lane)
		}
		if calls == 1 {
			return json.RawMessage(`{"items":[
				{"id":"docs/` + docID + `","importance":"P1","relevance":88,"tags":["支付","评审"],"project":"PayV2","note":"支付方案定稿"},
				{"id":"meetings/` + minID + `","importance":"P2","relevance":60,"tags":["周会"],"project":"Imaginary Project","note":"周会纪要"}
			]}`), nil
		}
		return json.RawMessage(`{"items":[
			{"id":"docs/` + wikiID + `","importance":"P1","relevance":82,"tags":["架构"],"project":"Payments Revamp","note":"架构白皮书"}
		]}`), nil
	}}

	tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick)
	if err != nil {
		t.Fatalf("tagDueItems run 1: %v", err)
	}
	if tagged != 2 {
		t.Fatalf("tagged = %d, want 2", tagged)
	}

	// Verify docID linked bidirectionally to auto-project-pay and derived_from for Sources UI.
	for _, pair := range [][3]string{
		{"auto-project-pay", docID, kbLinkItem},
		{docID, "auto-project-pay", kbLinkItem},
		{"auto-project-pay", docID, kbDerivedLinkRelation},
	} {
		var c int
		if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_links WHERE from_id=? AND to_id=? AND relation=? AND state='active'`,
			pair[0], pair[1], pair[2]).Scan(&c); err != nil || c != 1 {
			t.Fatalf("expected item-project link %v, count=%d err=%v", pair, c, err)
		}
	}
	// Verify NO new project was invented for "Imaginary Project".
	var projCount int
	if err := sp.kb.db.QueryRow(`SELECT COUNT(*) FROM kb_objects WHERE kind='project'`).Scan(&projCount); err != nil || projCount != 1 {
		t.Fatalf("project count = %d (err=%v), want 1 (must not invent project)", projCount, err)
	}
	// Verify doc summary.md renders tags and linked project.
	sumRaw, err := sp.kb.store.readText(kbItemSummaryPath(docID))
	if err != nil {
		t.Fatalf("read doc summary: %v", err)
	}
	if !strings.Contains(string(sumRaw), "支付方案定稿") || !strings.Contains(string(sumRaw), "Payments Revamp") {
		t.Fatalf("unexpected doc summary:\n%s", string(sumRaw))
	}

	// Verify omitted wikiID was NOT marked tagged and backed off by 10m.
	var wikiTaggedAt, wikiNextAt int64
	var wikiAttempts int
	if err := sp.kb.db.QueryRow(`SELECT tagged_at, tag_attempts, next_tag_at FROM kb_items WHERE object_id=?`, wikiID).
		Scan(&wikiTaggedAt, &wikiAttempts, &wikiNextAt); err != nil {
		t.Fatal(err)
	}
	if wikiTaggedAt != 0 || wikiAttempts != 1 || wikiNextAt != now.Add(kbItemsRetryBase).Unix() {
		t.Fatalf("omitted item state = (tagged=%d, attempts=%d, next=%d), want (0, 1, %d)",
			wikiTaggedAt, wikiAttempts, wikiNextAt, now.Add(kbItemsRetryBase).Unix())
	}

	// 5 minutes later: still in backoff -> 0 calls.
	now = now.Add(5 * time.Minute)
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 0 || calls != 1 {
		t.Fatalf("during backoff: tagged=%d calls=%d err=%v, want 0/1/nil", tagged, calls, err)
	}

	// 6 minutes later (total 11m): backoff expired -> retries wikiID and tags it!
	now = now.Add(6 * time.Minute)
	if tagged, err := sp.kb.tagDueItems(ctx, kbItemsMaxCallsPerTick); err != nil || tagged != 1 || calls != 2 {
		t.Fatalf("after backoff: tagged=%d calls=%d err=%v, want 1/2/nil", tagged, calls, err)
	}
}

func TestKBAlignB4B5BackfillAndForgetSourceCleanup(t *testing.T) {
	sp := kbB3TestSuper(t)
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.Local)
	sp.kb.clock = func() time.Time { return now }
	in := sp.kb.ingest
	ctx := context.Background()

	ev := kbEvent{
		Source:   "ext:larkx",
		Ref:      "cleanup-room",
		ChatName: "Cleanup Room",
		MsgID:    "m1",
		Sender:   "Dave",
		SenderID: "ou_dave_secret_77",
		ChatKind: "dm",
		At:       now,
		Text:     "共享文档 [测试文档](https://team.feishu.cn/docx/CleanDoc1)",
	}
	if err := in.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}

	// Backfill should be completely idempotent.
	if _, err := in.backfillPeopleFromStoredOutbox(); err != nil {
		t.Fatalf("backfillPeople: %v", err)
	}
	if _, err := in.backfillItemsFromStoredOutbox(); err != nil {
		t.Fatalf("backfillItems: %v", err)
	}

	// Forget ext:larkx: chat, person, doc item, kb_items, and pipeline links must all be purged.
	if _, err := sp.kb.forgetSource("ext:larkx"); err != nil {
		t.Fatalf("forgetSource: %v", err)
	}
	for _, q := range []struct {
		name string
		sql  string
	}{
		{"objects", `SELECT COUNT(*) FROM kb_objects WHERE kind IN ('chat','person','doc')`},
		{"items", `SELECT COUNT(*) FROM kb_items`},
		{"links", `SELECT COUNT(*) FROM kb_links`},
	} {
		var c int
		if err := sp.kb.db.QueryRow(q.sql).Scan(&c); err != nil || c != 0 {
			t.Fatalf("after forgetSource %s count = %d (err=%v), want 0", q.name, c, err)
		}
	}
}
