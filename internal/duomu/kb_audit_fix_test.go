package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

	// Item ⑧: only the real human ("Chen Mo") is recorded as a person, bots are excluded.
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
	wantDay := now.Local().Format("2006-01-02")
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if !strings.Contains(line, "["+wantDay) {
			t.Fatalf("archived chat line missing timestamp: %q", line)
		}
	}

	// Item ⑦: generic "知识库" label was rejected and resolved to concrete title "Q4 Release Runbook".
	var docTitle string
	if err := sp.kb.db.QueryRow(`SELECT title FROM kb_objects WHERE kind=?`, kbKindDoc).Scan(&docTitle); err != nil {
		t.Fatal(err)
	}
	if docTitle != "Q4 Release Runbook" {
		t.Fatalf("expected resolved doc title Q4 Release Runbook, got %q", docTitle)
	}

	// Item ⑥: search snippets strip Markdown and internal paths/IDs.
	raw := "## 目标\n- **核心进展**（projects/auto-project-abc123）来自 [ext-larkx-larkx-123456] 和（chats/ext-larkx-999，group）"
	snip := kbSnippet(raw, "核心进展")
	if strings.Contains(snip, "projects/") || strings.Contains(snip, "ext-larkx") || strings.Contains(snip, "**") || strings.Contains(snip, "##") {
		t.Fatalf("kbSnippet leaked internal id or markdown: %q", snip)
	}
	if !strings.Contains(snip, "核心进展") {
		t.Fatalf("kbSnippet dropped real content: %q", snip)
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

	// Bot person should be purged; human person should live at people/<id>/summary.md with legacy file removed.
	if _, err := objects.get(botID); err == nil {
		t.Fatalf("expected bot person %s purged", botID)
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
