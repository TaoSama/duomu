package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestKBAuditFix_PaginationCountsMetaTimelineAndTypedLinks(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	db := sp.kb.db
	store := &kbObjectStore{db: db}

	// Seed 45 projects + 1 chat + 1 doc + 1 person + 1 trashed topic to test
	// pagination past the legacy 40 cap, true counts, metadata, timeline, and typed links.
	for i := 1; i <= 45; i++ {
		id := fmt.Sprintf("auto-project-%02d", i)
		title := fmt.Sprintf("Project %02d", i)
		if i == 45 {
			title = "Needle Launch Plan"
		}
		if err := store.upsert(&kbObject{
			ID: id, Kind: kbKindProject, Path: "projects/" + id + "/summary.md",
			Title: title, Status: kbObjectActive, UpdatedAt: now.Unix() - int64(46-i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	projID := "auto-project-45"
	meta := kbEntityMeta{
		ObjectID: projID, OneLine: "Ship the redesigned archive", Goal: "Improve search and clarity",
		MyRole: "Owner", ProjectKind: "short", ProjectStatus: "active",
		Importance: "P0", Relevance: 92, Tags: []string{"frontend", "kb"},
		Keywords: []string{"archive", "timeline"}, UpdatedAt: now.Unix(),
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Linked chat, doc, person, and a trashed topic (must be hidden).
	for _, o := range []*kbObject{
		{ID: "chat-a", Kind: kbKindChat, Path: "chats/ext-larkx/c1/messages.md", Title: "Release Sync", Status: kbObjectActive, UpdatedAt: now.Unix()},
		{ID: "doc-a", Kind: kbKindDoc, Path: "docs/doc-a/summary.md", Title: "Architecture Spec", Status: kbObjectActive, UpdatedAt: now.Unix()},
		{ID: "person-a", Kind: kbKindPerson, Path: "people/person-a.md", Title: "Lin Xiao", Status: kbObjectActive, UpdatedAt: now.Unix()},
		{ID: "topic-trash", Kind: kbKindTopic, Path: "topics/topic-trash/profile.md", Title: "Deleted Topic", Status: kbObjectTrashed, UpdatedAt: now.Unix()},
	} {
		if err := store.upsert(o); err != nil {
			t.Fatal(err)
		}
	}
	c := &kbCorrect{db: db}
	_ = c.upsertLink(projID, "chat-a", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, "chat sync")
	_ = c.upsertLink("doc-a", projID, kbLinkItem, kbLinkActive, kbWriterPipeline, "spec")
	_ = c.upsertLink("person-a", projID, kbLinkParticipates, kbLinkActive, kbWriterPipeline, "")
	_ = c.upsertLink(projID, "person-a", kbLinkMember, kbLinkActive, kbWriterPipeline, "")
	_ = c.upsertLink(projID, "topic-trash", kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, "")

	if _, err := db.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES(?,?,?,'h1','Milestone one done',?),(?,?,?,'h2','Milestone two shipped',?)`,
		projID, "chat-a", "Release Sync", now.Unix()-3600,
		projID, "chat-a", "Release Sync", now.Unix()); err != nil {
		t.Fatal(err)
	}

	// 1. Overview counts reflect all visible objects, not capped at 40.
	ovRes := call(http.MethodGet, "/api/kb/overview", nil)
	if ovRes.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", ovRes.Code, ovRes.Body)
	}
	var ov struct {
		Counts map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(ovRes.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Counts["project"] != 45 || ov.Counts["all"] != 48 {
		t.Fatalf("unexpected counts: %+v", ov.Counts)
	}

	// 2. Entries pagination fetches all 45 projects across two pages and enriches metadata.
	p1Res := call(http.MethodGet, "/api/kb/entries?kind=project&limit=30&offset=0", nil)
	var p1 struct {
		Entries []kbEntryView  `json:"entries"`
		Total   int            `json:"total"`
		HasMore bool           `json:"has_more"`
		Counts  map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(p1Res.Body.Bytes(), &p1); err != nil {
		t.Fatal(err)
	}
	if len(p1.Entries) != 30 || p1.Total != 45 || !p1.HasMore || p1.Counts["project"] != 45 {
		t.Fatalf("page1 unexpected: len=%d total=%d hasMore=%v counts=%+v", len(p1.Entries), p1.Total, p1.HasMore, p1.Counts)
	}
	if p1.Entries[0].ID != projID || p1.Entries[0].Importance != "P0" || p1.Entries[0].OneLine != "Ship the redesigned archive" {
		t.Fatalf("page1 top entry missing enriched meta: %+v", p1.Entries[0])
	}
	p2Res := call(http.MethodGet, "/api/kb/entries?kind=project&limit=30&offset=30", nil)
	var p2 struct {
		Entries []kbEntryView `json:"entries"`
		Total   int           `json:"total"`
		HasMore bool          `json:"has_more"`
	}
	if err := json.Unmarshal(p2Res.Body.Bytes(), &p2); err != nil {
		t.Fatal(err)
	}
	if len(p2.Entries) != 15 || p2.Total != 45 || p2.HasMore {
		t.Fatalf("page2 unexpected: len=%d total=%d hasMore=%v", len(p2.Entries), p2.Total, p2.HasMore)
	}

	// 3. Detail returns meta + typed links (outgoing + incoming, deduped, trashed excluded).
	detRes := call(http.MethodGet, "/api/kb/entries/"+projID, nil)
	var det struct {
		Meta  kbEntityMetaView `json:"meta"`
		Links []kbLinkView     `json:"links"`
	}
	if err := json.Unmarshal(detRes.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	if det.Meta.Goal != "Improve search and clarity" || det.Meta.MyRole != "Owner" {
		t.Fatalf("detail meta missing: %+v", det.Meta)
	}
	gotKinds := map[string]string{}
	for _, l := range det.Links {
		gotKinds[l.TargetID] = l.Kind
	}
	if len(det.Links) != 3 || gotKinds["chat-a"] != kbKindChat || gotKinds["doc-a"] != kbKindDoc || gotKinds["person-a"] != kbKindPerson {
		t.Fatalf("expected 3 typed deduped links (chat/doc/person), got %+v", det.Links)
	}

	// 4. Project timeline endpoint returns entries newest-first.
	tlRes := call(http.MethodGet, "/api/kb/entries/"+projID+"/timeline", nil)
	if tlRes.Code != http.StatusOK {
		t.Fatalf("timeline status=%d body=%s", tlRes.Code, tlRes.Body)
	}
	var tl struct {
		Entries []kbProjectLogView `json:"entries"`
	}
	if err := json.Unmarshal(tlRes.Body.Bytes(), &tl); err != nil {
		t.Fatal(err)
	}
	if len(tl.Entries) != 2 || tl.Entries[0].EntryText != "Milestone two shipped" || tl.Entries[0].SourceName != "Release Sync" {
		t.Fatalf("unexpected timeline: %+v", tl.Entries)
	}
}

func TestKBAuditFix_TimestampsBotsDocTitlesAndSanitizedSnippets(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 15, 30, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	sp.kb.resolveDocTitle = func(_ context.Context, rawURL string) (string, error) {
		if strings.Contains(rawURL, "WikiTok123") {
			return "Q4 Release Runbook", nil
		}
		return "", nil
	}
	in := sp.kb.ingest
	ctx := context.Background()

	no := false
	yes := true
	// Ingest: 1 human message with generic link card + 1 bot message (HumanSender=false) + 1 bot-named message + 1 zero-At message.
	events := []kbEvent{
		{
			Source: "ext:larkx", Ref: "conv-1", ChatName: "Core Engineering", MsgID: "m1",
			Sender: "Chen Mo", SenderID: "u_human", HumanSender: &yes, ChatKind: "group", NearMine: true,
			At: now, Text: "See doc https://team.feishu.cn/wiki/WikiTok123",
			View: &extproto.MessageView{
				Kind: "post",
				Nodes: []extproto.MessageNode{
					{Kind: "link", Text: "知识库", URL: "https://team.feishu.cn/wiki/WikiTok123"},
				},
			},
		},
		{
			Source: "ext:larkx", Ref: "conv-1", ChatName: "Core Engineering", MsgID: "m2",
			Sender: "Release Notifier", SenderID: "u_bot_flag", HumanSender: &no, ChatKind: "group", NearMine: true,
			At: now.Add(time.Minute), Text: "Build #42 green",
		},
		{
			Source: "ext:larkx", Ref: "conv-1", ChatName: "Core Engineering", MsgID: "m3",
			Sender: "巡检小助手", SenderID: "u_bot_name", ChatKind: "group", NearMine: true,
			At: now.Add(2 * time.Minute), Text: "Daily check ok",
		},
		{
			Source: "ext:larkx", Ref: "conv-1", ChatName: "Core Engineering", MsgID: "m4",
			Sender: "Chen Mo", SenderID: "u_human", HumanSender: &yes, ChatKind: "group", NearMine: true,
			Text: "Follow-up without send time",
		},
	}
	for _, ev := range events {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(ctx, 10); err != nil {
		t.Fatal(err)
	}

	// Item ⑧: compress qualifies only the real human ("Chen Mo") with a clear role; bots are excluded.
	chatObj, err := (&kbObjectStore{db: sp.kb.db}).get(kbObjectIDFor(events[0]))
	if err != nil {
		t.Fatal(err)
	}
	if err := in.applyLaneResult(kbJob{ID: "j-audit", Lane: kbLaneCompress, ObjectID: chatObj.ID, InputHash: chatObj.InputHash}, chatObj, json.RawMessage(`{
		"summary":"## 进展\n跟进发布问题",
		"one_line":"跟进发布",
		"importance":"P1",
		"relevance":75,
		"tags":[],
		"projects":[],
		"people":[
			{"name":"Chen Mo","note":"负责核心工程跟进"},
			{"name":"巡检小助手","note":"自动巡检"}
		],
		"points":[]
	}`)); err != nil {
		t.Fatal(err)
	}
	rows, err := sp.kb.db.Query(`SELECT object_id, title FROM kb_objects WHERE kind=?`, kbKindPerson)
	if err != nil {
		t.Fatal(err)
	}
	var people []struct{ id, title string }
	for rows.Next() {
		var p struct{ id, title string }
		if err := rows.Scan(&p.id, &p.title); err != nil {
			t.Fatal(err)
		}
		people = append(people, p)
	}
	rows.Close()
	if len(people) != 1 || people[0].title != "Chen Mo" {
		t.Fatalf("expected only Chen Mo in people, got %+v", people)
	}

	// Item ②: person summary is served cleanly by GET /api/kb/entries/{id}/summary with no internal paths.
	sumRes := call(http.MethodGet, "/api/kb/entries/"+people[0].id+"/summary", nil)
	if sumRes.Code != http.StatusOK || !strings.Contains(sumRes.Body.String(), "Chen Mo") {
		t.Fatalf("person summary endpoint failed: code=%d body=%s", sumRes.Code, sumRes.Body)
	}
	if strings.Contains(sumRes.Body.String(), "chats/") || strings.Contains(sumRes.Body.String(), "projects/") {
		t.Fatalf("person summary leaked internal path: %s", sumRes.Body)
	}

	// Item ⑤: messages.md carries timestamps on every line, including the zero-At fallback.
	chatID := kbObjectIDFor(events[0])
	_, content, err := in.renderObjectFileForObject(chatID)
	if err != nil {
		t.Fatal(err)
	}
	followUp := events[len(events)-1]
	var receivedAt int64
	if err := sp.kb.db.QueryRow("SELECT created_at FROM kb_outbox WHERE event_id=?",
		followUp.Source+":"+followUp.Ref+":"+followUp.MsgID).Scan(&receivedAt); err != nil {
		t.Fatal(err)
	}
	wantFallback := fmt.Sprintf("- [%s] %s: %s", time.Unix(receivedAt, 0).Local().Format("2006-01-02 15:04"),
		followUp.Sender, followUp.Text)
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if !slices.Contains(lines, wantFallback) {
		t.Fatalf("archived follow-up missing its received timestamp: want %q", wantFallback)
	}
	wantDay := now.Local().Format("2006-01-02")
	for _, line := range lines {
		if line != wantFallback && !strings.Contains(line, "["+wantDay) {
			t.Fatalf("archived chat line missing timestamp: %q", line)
		}
	}

	// Item ⑦ + P1③: ingest does NOT synchronously block on resolveDocTitle;
	// the item initially carries its fallback title until async background
	// resolveItemTitlesIfDue resolves it to "Q4 Release Runbook".
	var docTitle string
	if err := sp.kb.db.QueryRow(`SELECT title FROM kb_objects WHERE kind=?`, kbKindDoc).Scan(&docTitle); err != nil {
		t.Fatal(err)
	}
	if !kbIsGenericFeishuTitle(docTitle) {
		t.Fatalf("ingest must not block on synchronous doc title resolution, got %q", docTitle)
	}
	resolved, err := sp.kb.resolveItemTitlesIfDue(ctx, now)
	if err != nil || resolved != 1 {
		t.Fatalf("resolveItemTitlesIfDue = (%d, %v), want (1, nil)", resolved, err)
	}
	if err := sp.kb.db.QueryRow(`SELECT title FROM kb_objects WHERE kind=?`, kbKindDoc).Scan(&docTitle); err != nil {
		t.Fatal(err)
	}
	if docTitle != "Q4 Release Runbook" {
		t.Fatalf("expected resolved doc title Q4 Release Runbook, got %q", docTitle)
	}

	// Item ⑥ + P2-5: search snippets strip Markdown and KB internal paths/IDs,
	// while preserving ordinary paths in user prose like (docs/readme.md).
	raw := "## 目标\n- **核心进展**（projects/auto-project-abc123）参考 (docs/readme.md) 来自 [ext-larkx-larkx-123456] 和（chats/ext-larkx-999，group）"
	snip := kbSnippet(raw, "核心进展")
	if strings.Contains(snip, "projects/") || strings.Contains(snip, "ext-larkx") || strings.Contains(snip, "**") || strings.Contains(snip, "##") {
		t.Fatalf("kbSnippet leaked internal id or markdown: %q", snip)
	}
	if !strings.Contains(snip, "核心进展") || !strings.Contains(snip, "(docs/readme.md)") {
		t.Fatalf("kbSnippet dropped real content or normal prose path: %q", snip)
	}

	// Verify larkAPIReadAllowed accepts non-docx Drive types safely.
	for _, dt := range []string{"docx", "doc", "sheet", "bitable", "mindnote", "slides", "file"} {
		args := []string{"api", "POST", "/open-apis/drive/v1/metas/batch_query",
			"--data", fmt.Sprintf(`{"request_docs":[{"doc_token":"Tok123456","doc_type":"%s"}],"with_url":false}`, dt),
			"--as", "user", "--format", "json"}
		if !larkAPIReadAllowed(args) {
			t.Fatalf("expected doc_type %q allowed in batch_query", dt)
		}
	}
	badArgs := []string{"api", "POST", "/open-apis/drive/v1/metas/batch_query",
		"--data", `{"request_docs":[{"doc_token":"Tok123456","doc_type":"invalid"}],"with_url":false}`,
		"--as", "user", "--format", "json"}
	if larkAPIReadAllowed(badArgs) {
		t.Fatalf("unexpected doc_type allowed")
	}
}

func TestKBAuditRepairV1OnceAndChatKindLookup(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 14, 20, 0, 0, time.Local).Unix()
	objects := &kbObjectStore{db: sp.kb.db}

	// Seed a chat via real outbox + ingest, then overwrite messages.md with a legacy untimestamped line.
	ev := kbEvent{
		Source: "ext:larkx", Ref: "chat-repair-1", MsgID: "msg-1",
		ChatName: "Release Sync", ChatKind: "group", NearMine: true, Sender: "Alice", SenderID: "u-alice",
		Text: "Ship build v1.2", At: time.Date(2026, 12, 16, 14, 20, 0, 0, time.UTC),
	}
	if err := sp.kb.ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	chatID := kbObjectIDFor(ev)
	chatObj, err := objects.get(chatID)
	if err != nil {
		t.Fatalf("expected ingested chat %s: %v", chatID, err)
	}
	if err := sp.kb.store.writeText(chatObj.Path, "- Alice: Ship build v1.2\n"); err != nil {
		t.Fatal(err)
	}

	// Seed a human person with legacy flat file and a bot person that should be purged.
	humanID := "auto-person-human1"
	if err := objects.upsert(&kbObject{
		ID: humanID, Kind: kbKindPerson, Path: "people/" + humanID + ".md",
		Title: "Alice", Private: true, LastSeenAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText("people/"+humanID+".md", "# Alice\n\nLegacy flat summary\n"); err != nil {
		t.Fatal(err)
	}
	botID := "auto-person-bot1"
	if err := objects.upsert(&kbObject{
		ID: botID, Kind: kbKindPerson, Path: "people/" + botID + ".md",
		Title: "CI 告警机器人", Private: true, LastSeenAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Reset repair marker so repairAuditV1Once executes cleanly.
	_, _ = sp.kb.db.Exec(`DELETE FROM kv WHERE k=?`, kbRepairAuditV1Key)
	if err := sp.kb.repairAuditV1Once(); err != nil {
		t.Fatalf("repairAuditV1Once: %v", err)
	}

	// Bot person should be soft-deleted (trashed, recoverable via restore) with
	// meta.note='非人物' and no ghost search_fts rows; human person should live at
	// people/<id>/summary.md with legacy flat file removed.
	botObj, err := objects.get(botID)
	if err != nil {
		t.Fatalf("expected bot person %s soft-deleted (still in db for restore), got err=%v", botID, err)
	}
	if botObj.Status != kbObjectTrashed {
		t.Fatalf("expected bot person status=trashed, got %q", botObj.Status)
	}
	botMeta, err := loadKBEntityMeta(sp.kb.db, botID)
	if err != nil || botMeta.Note != "非人物" {
		t.Fatalf("expected bot meta note '非人物', got (%+v, %v)", botMeta, err)
	}
	var ghostDocs int
	_ = sp.kb.db.QueryRow(`SELECT count(*) FROM search_docs WHERE doc_id=?`, "kb:person:"+botID).Scan(&ghostDocs)
	if ghostDocs != 0 {
		t.Fatalf("expected 0 search_docs for trashed bot, got %d", ghostDocs)
	}
	if err := sp.kb.correct().restore(botID); err != nil {
		t.Fatalf("expected trashed bot person to be recoverable via restore: %v", err)
	}
	if restoredMeta, err := loadKBEntityMeta(sp.kb.db, botID); err != nil || restoredMeta.Note != "" {
		t.Fatalf("expected restored bot note cleared from '非人物', got (%+v, %v)", restoredMeta, err)
	}
	if data, err := sp.kb.store.readText("people/" + botID + "/summary.md"); err != nil || !strings.Contains(string(data), "CI 告警机器人") {
		t.Fatalf("expected restored person summary rebuilt on disk, got err=%v data=%q", err, string(data))
	}
	if hits, err := sp.kb.kbSearch(context.Background(), "告警机器人", kbKindPerson, 10, false); err != nil || len(hits) == 0 || hits[0].ID != botID {
		t.Fatalf("expected restored person searchable via kbSearch, got hits=%+v err=%v", hits, err)
	}
	if data, err := sp.kb.store.readText("people/" + humanID + "/summary.md"); err != nil || !strings.Contains(string(data), "Alice") {
		t.Fatalf("expected canonical person summary at people/%s/summary.md, got err=%v data=%q", humanID, err, string(data))
	}
	if _, err := sp.kb.store.readText("people/" + humanID + ".md"); err == nil {
		t.Fatalf("expected legacy flat person file removed")
	}

	// messages.md should be rebuilt with [YYYY-MM-DD HH:MM] timestamp prefix.
	rebuilt, err := sp.kb.store.readText(chatObj.Path)
	if err != nil {
		t.Fatalf("read rebuilt messages.md: %v", err)
	}
	if !strings.Contains(string(rebuilt), "[2026-12-16 ") || !strings.Contains(string(rebuilt), "Ship build v1.2") {
		t.Fatalf("expected timestamped rebuilt messages.md, got %q", string(rebuilt))
	}

	// kbLookupChatKinds should resolve chat_kind via kb_provenance.
	kinds, err := kbLookupChatKinds(sp.kb.db, []any{chatID})
	if err != nil {
		t.Fatalf("kbLookupChatKinds: %v", err)
	}
	if kinds[chatID] != "group" {
		t.Fatalf("expected chat_kind group, got %q", kinds[chatID])
	}
}

func TestKBR1ReviewFixes_SoftDeleteGuardsWikiParserBackoffAndOrdering(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	db := sp.kb.db
	objects := &kbObjectStore{db: db}

	// P0: purgeNonHumanPeople skips pinned, user-noted, and user-linked people.
	pinnedBot := "auto-person-pinned-bot"
	notedBot := "auto-person-noted-bot"
	linkedBot := "auto-person-linked-bot"
	plainBot := "auto-person-plain-bot"
	for _, tc := range []struct {
		id    string
		title string
	}{
		{pinnedBot, "巡检助手"},
		{notedBot, "告警机器人"},
		{linkedBot, "值班小助手"},
		{plainBot, "通知机器人"},
	} {
		if err := objects.upsert(&kbObject{
			ID: tc.id, Kind: kbKindPerson, Path: "people/" + tc.id + "/summary.md",
			Title: tc.title, Private: true, UpdatedAt: now.Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE kb_objects SET pinned=1 WHERE object_id=?`, pinnedBot); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.appendNote(notedBot, "Important manual note"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,?,?,?,?,?,?)`,
		linkedBot, "auto-project-x", "member", "active", "user", "manual", now.Unix()); err != nil {
		t.Fatal(err)
	}
	// Seed FTS row for plainBot so we verify search_fts is cleaned alongside search_docs.
	if err := upsertSearchDoc(db, searchDoc{
		DocID: "kb:person:" + plainBot, Kind: searchKindKB, Title: "通知机器人", Body: "uniqueBotTokenXYZ", TS: now.Unix(),
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	trashed, err := sp.kb.ingest.purgeNonHumanPeople()
	if err != nil || trashed != 1 {
		t.Fatalf("purgeNonHumanPeople = (%d, %v), want (1, nil)", trashed, err)
	}
	for _, keptID := range []string{pinnedBot, notedBot, linkedBot} {
		o, err := objects.get(keptID)
		if err != nil || o.Status != kbObjectActive {
			t.Fatalf("expected protected person %s kept active, got (%+v, %v)", keptID, o, err)
		}
	}
	if o, err := objects.get(plainBot); err != nil || o.Status != kbObjectTrashed {
		t.Fatalf("expected plainBot trashed, got (%+v, %v)", o, err)
	}
	var ftsHits int
	if err := db.QueryRow(`SELECT count(*) FROM search_fts WHERE search_fts MATCH 'uniqueBotTokenXYZ'`).Scan(&ftsHits); err != nil || ftsHits != 0 {
		t.Fatalf("expected 0 search_fts ghost hits after bot soft-delete, got %d (err=%v)", ftsHits, err)
	}

	// P1①: wiki JSON parser reads actual lark-cli `data.title` shape (and fallbacks).
	wikiActual := []byte(`{"code":0,"data":{"node_token":"WikiTok1","obj_type":"docx","title":"Q4 Architecture Spec"}}`)
	if got := kbParseLarkDocTitleJSON("wiki", wikiActual); got != "Q4 Architecture Spec" {
		t.Fatalf("wiki data.title parse = %q, want Q4 Architecture Spec", got)
	}
	driveActual := []byte(`{"code":0,"data":{"metas":[{"doc_token":"DocTok1","title":"智能纪要：12-11 | 模型周会"}]}}`)
	if got := kbParseLarkDocTitleJSON("docx", driveActual); got != "智能纪要：12-11 | 模型周会" {
		t.Fatalf("drive metas title parse = %q, want concrete meeting title", got)
	}
	for _, generic := range []string{"知识库", "智能纪要", "会议纪要", "文字记录", "前往确认"} {
		if !kbIsGenericFeishuTitle(generic) {
			t.Fatalf("expected %q to be classified as generic", generic)
		}
	}
	if kbIsGenericFeishuTitle("智能纪要：12-11 | 模型周会") {
		t.Fatalf("concrete meeting title must not be classified as generic")
	}

	// P1③: failed title resolution backs off and does not retry before next_at.
	seedKBNode(t, sp, "c1", kbKindChat, "Sync")
	failDocID := "auto-item-backoff1"
	if err := objects.upsert(&kbObject{
		ID: failDocID, Kind: kbKindDoc, Path: "docs/items/" + failDocID + ".md",
		Title: "智能纪要", Private: true, UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id,where_name,item_at,content_hash,tagged_at)
		VALUES(?,?,?,?,?,?,?,?,0)`, failDocID, "docs", "https://team.feishu.cn/docx/FailTok123", "ext:larkx", "c1", "Sync", now.Unix(), "h1"); err != nil {
		t.Fatal(err)
	}
	seedKBLink(t, sp, failDocID, "c1", kbDerivedLinkRelation)
	calls := 0
	sp.kb.resolveDocTitle = func(_ context.Context, _ string) (string, error) {
		calls++
		return "", fmt.Errorf("970005 permission denied")
	}
	if _, err := sp.kb.ingest.resolveGenericItemTitles(context.Background(), 3, 10); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 attempt, got %d", calls)
	}
	// Immediate second run must skip failDocID due to backoff.
	if _, err := sp.kb.ingest.resolveGenericItemTitles(context.Background(), 3, 10); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("expected backoff to skip retry, got %d calls", calls)
	}
	// Advance clock past 5m backoff -> retries once.
	now = now.Add(6 * time.Minute)
	if _, err := sp.kb.ingest.resolveGenericItemTitles(context.Background(), 3, 10); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected retry after backoff window, got %d calls", calls)
	}

	// P1⑤ + P2-4: listVisiblePage preserves updated_at DESC (no pinned-first jump)
	// and escapes LIKE wildcards '%' and '_'.
	pOldPinned := "auto-project-old-pinned"
	pNewUnpinned := "auto-project-new-unpinned"
	if err := objects.upsert(&kbObject{
		ID: pOldPinned, Kind: kbKindProject, Path: "projects/" + pOldPinned + "/summary.md",
		Title: "100% Rollout", UpdatedAt: now.Unix() - 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE kb_objects SET pinned=1 WHERE object_id=?`, pOldPinned); err != nil {
		t.Fatal(err)
	}
	if err := objects.upsert(&kbObject{
		ID: pNewUnpinned, Kind: kbKindProject, Path: "projects/" + pNewUnpinned + "/summary.md",
		Title: "1000 Users", UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	page, _, _, err := objects.listVisiblePage([]string{kbKindProject}, "", 0, 10)
	if err != nil || len(page) < 2 {
		t.Fatalf("listVisiblePage failed: len=%d err=%v", len(page), err)
	}
	if page[0].ID != pNewUnpinned {
		t.Fatalf("expected updated_at DESC ordering (newer unpinned first), got %s before %s", page[0].ID, pNewUnpinned)
	}
	pctPage, pctTotal, _, err := objects.listVisiblePage([]string{kbKindProject}, "100%", 0, 10)
	if err != nil || pctTotal != 1 || pctPage[0].ID != pOldPinned {
		t.Fatalf("expected LIKE escape for '100%%', got total=%d entries=%+v err=%v", pctTotal, pctPage, err)
	}

	// P2-6: detailedLinks preserves distinct relations to the same target.
	if _, err := db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,?,?,?,?,?,?),(?,?,?,?,?,?,?)`,
		pNewUnpinned, pOldPinned, "depends", "active", "auto", "e1", now.Unix(),
		pNewUnpinned, pOldPinned, "related", "active", "auto", "e2", now.Unix()); err != nil {
		t.Fatal(err)
	}
	dLinks, err := (&kbCorrect{db: db}).detailedLinks(pNewUnpinned)
	if err != nil || len(dLinks) != 2 {
		t.Fatalf("expected 2 distinct-relation links preserved, got %d (err=%v)", len(dLinks), err)
	}

	// P1④: repairAuditV1Once must NOT write completion marker when a step fails.
	_, _ = db.Exec(`DELETE FROM kv WHERE k=?`, kbRepairAuditV1Key)
	// Drop kb_items temporarily via closed/corrupt path? Simpler: create a conflicting directory at a summary file path.
	badPerson := "auto-person-bad-write"
	if err := objects.upsert(&kbObject{
		ID: badPerson, Kind: kbKindPerson, Path: "people/" + badPerson + "/summary.md",
		Title: "Broken Path", Private: true, UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.store.mkdir("people/" + badPerson + "/summary.md"); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.repairAuditV1Once(); err == nil {
		t.Fatalf("expected repairAuditV1Once to return error when summary write fails")
	}
	if done, _ := kbKVString(db, kbRepairAuditV1Key); done != "" {
		t.Fatalf("repairAuditV1Once must not mark completion on error, got %q", done)
	}
}

func TestKBR2ReviewFixes_RestoreRebuildsPersonAsyncResolverAndErrors(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	sp.kb.clock = func() time.Time { return now }
	ctx := context.Background()
	db := sp.kb.db
	objects := &kbObjectStore{db: db}

	// P1-1: purge -> repair (deletes legacy flat file) -> HTTP restore must:
	//  - restore status=active and clear auto-purge note '非人物'
	//  - rebuild people/<id>/summary.md with linked project/chat
	//  - rebuild search_docs & search_fts so kbSearch finds the person
	//  - listVisiblePage does not display '非人物'
	projID := "auto-project-r2-restore"
	if err := objects.upsert(&kbObject{
		ID: projID, Kind: kbKindProject, Path: "projects/" + projID + "/summary.md",
		Title: "Release Pipeline", UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	botID := "auto-person-r2-restore-bot"
	if err := objects.upsert(&kbObject{
		ID: botID, Kind: kbKindPerson, Path: "people/" + botID + ".md",
		Title: "构建播报助手", Private: true, UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.store.writeText("people/"+botID+".md", "# 构建播报助手\n\nLegacy summary\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at) VALUES(?,?,?,?,?,?,?)`,
		projID, botID, kbLinkMember, kbLinkActive, "auto", "e1", now.Unix()); err != nil {
		t.Fatal(err)
	}
	// Also seed a human with a real note who gets manually trashed and restored:
	// real notes must NOT be cleared on restore.
	humanID := "auto-person-r2-human"
	if err := objects.upsert(&kbObject{
		ID: humanID, Kind: kbKindPerson, Path: "people/" + humanID + "/summary.md",
		Title: "Lin Mei", Private: true, UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO kb_entity_meta(object_id, note, updated_at) VALUES(?, '核心架构师', ?)`, humanID, now.Unix()); err != nil {
		t.Fatal(err)
	}

	_, _ = db.Exec(`DELETE FROM kv WHERE k=?`, kbRepairAuditV1Key)
	if err := sp.kb.repairAuditV1Once(); err != nil {
		t.Fatalf("repairAuditV1Once: %v", err)
	}
	// Confirm bot is trashed, legacy file deleted, not searchable.
	if _, err := sp.kb.store.readText("people/" + botID + ".md"); err == nil {
		t.Fatalf("expected legacy flat file removed during repair")
	}
	if hits, err := sp.kb.kbSearch(ctx, "构建播报助手", kbKindPerson, 10, false); err != nil || len(hits) != 0 {
		t.Fatalf("expected trashed bot unsearchable, got hits=%+v err=%v", hits, err)
	}

	// Restore via HTTP endpoint (production s.kbCorrect().restore path).
	res := call("POST", "/api/kb/trash/restore", map[string]any{"object_id": botID})
	if res.Code != http.StatusOK {
		t.Fatalf("POST /api/kb/trash/restore status=%d body=%s", res.Code, res.Body.String())
	}
	obj, err := objects.get(botID)
	if err != nil || obj.Status != kbObjectActive || obj.DeletedAt != 0 {
		t.Fatalf("expected active restored person, got (%+v, %v)", obj, err)
	}
	meta, err := loadKBEntityMeta(db, botID)
	if err != nil || meta.Note != "" {
		t.Fatalf("expected '非人物' cleared after restore, got (%+v, %v)", meta, err)
	}
	sumBytes, err := sp.kb.store.readText("people/" + botID + "/summary.md")
	if err != nil || !strings.Contains(string(sumBytes), "构建播报助手") || !strings.Contains(string(sumBytes), "Release Pipeline") {
		t.Fatalf("expected regenerated person summary with linked project, got err=%v body=%q", err, string(sumBytes))
	}
	var searchCount int
	if err := db.QueryRow(`SELECT count(*) FROM search_docs WHERE doc_id=?`, "kb:person:"+botID).Scan(&searchCount); err != nil || searchCount != 1 {
		t.Fatalf("expected 1 search_docs row after restore, got %d (err=%v)", searchCount, err)
	}
	hits, err := sp.kb.kbSearch(ctx, "构建播报助手", kbKindPerson, 10, false)
	if err != nil || len(hits) == 0 || hits[0].ID != botID {
		t.Fatalf("expected kbSearch hit after restore, got hits=%+v err=%v", hits, err)
	}
	page, _, _, err := objects.listVisiblePage([]string{kbKindPerson}, "构建播报助手", 0, 10)
	if err != nil || len(page) != 1 || page[0].Note == "非人物" {
		t.Fatalf("expected restored person in list without '非人物' note, got (%+v, %v)", page, err)
	}

	// Manual trash + restore preserves a real non-auto note.
	if err := sp.kb.correct().moveToTrash(humanID); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.correct().restore(humanID); err != nil {
		t.Fatal(err)
	}
	humanMeta, err := loadKBEntityMeta(db, humanID)
	if err != nil || humanMeta.Note != "核心架构师" {
		t.Fatalf("expected real note preserved on restore, got (%+v, %v)", humanMeta, err)
	}

	// Bare &kbCorrect{db: db}.restore fallback (without engine) also clears note
	// and restores searchability.
	if _, err := sp.kb.ingest.purgeNonHumanPeople(); err != nil {
		t.Fatal(err)
	}
	if err := (&kbCorrect{db: db}).restore(botID); err != nil {
		t.Fatal(err)
	}
	if bareMeta, err := loadKBEntityMeta(db, botID); err != nil || bareMeta.Note != "" {
		t.Fatalf("bare restore must clear '非人物', got (%+v, %v)", bareMeta, err)
	}
	if bareHits, err := sp.kb.kbSearch(ctx, "构建播报助手", kbKindPerson, 10, false); err != nil || len(bareHits) == 0 || bareHits[0].ID != botID {
		t.Fatalf("bare restore must restore searchability, got hits=%+v err=%v", bareHits, err)
	}

	// P2-2: corrupt retry KV returns error instead of silently resetting backoff.
	if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES(?, '{bad-json') ON CONFLICT(k) DO UPDATE SET v=excluded.v`, kbItemTitleRetryKey); err != nil {
		t.Fatal(err)
	}
	sp.kb.resolveDocTitle = func(_ context.Context, _ string) (string, error) { return "Title", nil }
	if _, err := sp.kb.ingest.resolveGenericItemTitles(ctx, 3, 10); err == nil {
		t.Fatalf("expected corrupt retry JSON to return error instead of silently clearing backoff")
	}
	_, _ = db.Exec(`DELETE FROM kv WHERE k=?`, kbItemTitleRetryKey)

	// P2-2: unreadable note file (directory collision) makes purgeNonHumanPeople
	// return an error instead of assuming no note and trashing the person.
	errBotID := "auto-person-r2-note-err"
	if err := objects.upsert(&kbObject{
		ID: errBotID, Kind: kbKindPerson, Path: "people/" + errBotID + "/summary.md",
		Title: "值班机器人", Private: true, UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.store.mkdir(kbNotePath(errBotID)); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.kb.ingest.purgeNonHumanPeople(); err == nil {
		t.Fatalf("expected purgeNonHumanPeople to return error when readNote fails")
	}
	if o, err := objects.get(errBotID); err != nil || o.Status != kbObjectActive {
		t.Fatalf("person with unreadable note must NOT be trashed, got (%+v, %v)", o, err)
	}

	// Remote KB owner runtime wires resolveDocTitle when sources is set.
	owner := &kbOwnerRuntime{root: t.TempDir(), sources: &kbRemoteSources{}}
	if err := owner.createStage(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if err := writeKBOwnerRecord(owner.stagePath(), kbOwnerRecord{Epoch: 1, Frozen: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.activate(t.Context(), kbOwnerConfig{Epoch: 1, Settings: kbSettings{Enabled: true}, Rules: defaultKBRules()}, true); err != nil {
		t.Fatal(err)
	}
	defer func() {
		owner.mu.Lock()
		defer owner.mu.Unlock()
		_ = owner.closeLocked()
	}()
	if owner.engine == nil || owner.engine.resolveDocTitle == nil {
		t.Fatalf("expected remote kbOwnerRuntime to wire resolveDocTitle")
	}
}

// Switching the engine off has to end its pass and the title resolver, which
// starts when resolveDocTitle is configured.
func TestKBStopEndsBackgroundWork(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	sp.kb.resolveDocTitle = func(context.Context, string) (string, error) { return "Title", nil }
	startKBEngine(t, sp)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		sp.kb.stop()
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		sp.kb.mu.Lock()
		sp.kb.cancel() // or the cleanup waits forever as well
		sp.kb.mu.Unlock()
		t.Fatal("the background work is still running after stop")
	}
	if sp.kbOn() {
		t.Fatal("the engine is still on after stop")
	}
}
