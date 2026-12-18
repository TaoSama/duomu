package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestKBPortraitsUseSenderHandleAndConversation(t *testing.T) {
	sp, h, conv := kbSourcesEnv(t)
	src := "ext:" + larkxID
	at := time.Now()
	const doc = "https://team.feishu.cn/docx/ReleaseRunbook"
	event := kbEvent{Source: src, Ref: conv, MsgID: "11", Sender: "同名", SenderID: "101",
		SenderAvatar: "https://img.example.com/first.png", ChatKind: "dm", At: at, Text: "复盘",
		Topic: "10", ReplyQuote: &extproto.LarkReplyQuote{MessageID: "10", SenderName: "值班", Summary: "检查错误率"},
		View: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{
			{Kind: "link-card", Text: "复盘", URL: doc},
			{Kind: "image", Key: "img_v3_archive"},
			{Kind: "button", Action: "card:1", Sig: "must-not-copy"},
		}},
	}
	other := kbEvent{Source: src, Ref: conv, MsgID: "12", Sender: "同名", SenderID: "102",
		ChatKind: "dm", At: at.Add(time.Second), Text: "另一人"}
	h.store.addMsg(InboxMsg{ID: "newer-than-archive", Conv: conv, Sender: "102", Avatar: "https://img.example.com/second.png", At: at.Add(time.Minute)})
	for _, ev := range []kbEvent{event, other} {
		if err := sp.kb.ingest.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	chats, err := (&kbObjectStore{db: sp.db}).list([]string{kbKindChat}, 10)
	if err != nil || len(chats) != 1 {
		t.Fatalf("chat archives: %v, %v", chats, err)
	}
	obj := &chats[0]
	targets := []kbPortraitTarget{{obj.ID, kbKindChat}}
	for _, id := range []string{event.SenderID, other.SenderID} {
		hash, err := sp.kb.store.hashHandle(src, id)
		if err != nil {
			t.Fatal(err)
		}
		targets = append(targets, kbPortraitTarget{"auto-person-" + hash, kbKindPerson})
	}
	// Compression writes the archive ID rather than the upstream conversation ID.
	if _, err := sp.db.Exec("UPDATE kb_provenance SET ref=? WHERE object_id=?", obj.ID, targets[1].id); err != nil {
		t.Fatal(err)
	}
	portraits, err := sp.s.loadKBPortraits(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	if got := portraits[obj.ID].Kind; got != "dm" {
		t.Fatalf("conversation kind = %q", got)
	}
	for i, want := range []string{event.SenderAvatar, "https://img.example.com/second.png"} {
		path, err := url.Parse(portraits[targets[i+1].id].Avatar)
		if err != nil || path.Query().Get("u") != want {
			t.Fatalf("identity %d avatar = %v, %v, want %s", i, path, err, want)
		}
	}
	views, err := sp.s.kbSourceViews(obj)
	if err != nil || len(views) != 2 {
		t.Fatalf("views = %+v, %v", views, err)
	}
	row := views[0]
	if row.Msg.ReplyQuote == nil || row.Msg.ReplyQuote.MessageID != "10" || row.Msg.Avatar == "" || !strings.HasSuffix(row.Href, "/10") {
		t.Fatalf("aged message lost its context: %+v", row)
	}
	if !strings.HasPrefix(row.Msg.View.Nodes[1].URL, "/api/inbox/media?") || row.Msg.View.Nodes[2].Sig != "" {
		t.Fatalf("expected media-only credentials: %+v", row.Msg.View.Nodes)
	}
	ref, _ := parseLarkArtifact(doc)
	req := larkArtifactReadRequest{Conv: conv, MessageID: "11", URL: doc, ArchiveProof: row.ReaderLinks[ref.canonical]}
	if _, err := sp.s.resolveLarkArtifactSource(context.Background(), req); err != nil {
		t.Fatalf("read archived Feishu link: %v", err)
	}
	req.MessageID = "12"
	if _, err := sp.s.resolveLarkArtifactSource(context.Background(), req); err == nil {
		t.Fatal("archive proof was accepted for another message")
	}
}

func TestKBArchivedMediaServesCacheWhileConnectorOffline(t *testing.T) {
	sp, h, convID := kbSourcesEnv(t)
	c, _ := h.store.conv(convID)
	dir := sp.s.inboxMediaCacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const mid, key = "11", "img_v3_archive"
	content := []byte("cached image")
	path := filepath.Join(dir, inboxMediaCacheKey(convID, mid, inboxMediaCacheResource("image", key)))
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	file, _, _, status, message := sp.s.inboxMediaOpen(context.Background(), c, nil, mid, key, "image")
	if status != http.StatusOK || file == nil {
		t.Fatalf("cached read while offline = %d %s", status, message)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	file, _, _, status, _ = sp.s.inboxMediaOpen(context.Background(), c, nil, mid, "img_v3_uncached", "image")
	if status != http.StatusServiceUnavailable || file != nil {
		t.Fatalf("uncached read while offline = %d %v", status, file)
	}
}

func TestKBPortraitSourcesPreferRecentConversations(t *testing.T) {
	sp, _, _ := kbSourcesEnv(t)
	const id = "person-by-recency"
	if _, err := sp.db.Exec("INSERT INTO kb_objects (object_id,kind,path,title,updated_at) VALUES(?,?,?,?,unixepoch())", id, kbKindPerson, "people/person-by-recency", "成员"); err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{"larkx:a", "larkx:b", "larkx:c", "larkx:d", "larkx:z"} {
		if _, err := sp.db.Exec(`INSERT INTO kb_provenance (object_id,source,ref,locator,first_seen_at,last_seen_at)
			VALUES(?,?,?,?,?,?)`, id, "ext:"+larkxID, ref, "sender:person", 1, i+1); err != nil {
			t.Fatal(err)
		}
	}
	got, err := kbPortraitSources(context.Background(), sp.db, []any{id})
	if err != nil || len(got) != 4 || got[0].ref != "larkx:z" || got[3].ref != "larkx:b" {
		t.Fatalf("recent sources = %+v, %v", got, err)
	}
}

func TestKBExtractedDocumentKeepsIconAndReadsOwnedSource(t *testing.T) {
	sp, h, _ := kbSourcesEnv(t)
	src := "ext:" + larkxID
	now := time.Now()
	chat, _, err := h.fileIncoming(fakeManifest(larkxID, "receive"), incomingMsg{
		Chat: "docs-team", ChatName: "文档协作群", ChatKind: "group", Avatar: "https://img.example.com/group.png",
		ID: "seed-group", At: now, Live: true, Text: "seed",
	})
	if err != nil || sp.s.convView(chat).Avatar == "" {
		t.Fatalf("fixture group avatar: %+v, %v", chat, err)
	}
	const doc = "https://team.feishu.cn/docx/ReleaseRunbook"
	const base = "https://team.feishu.cn/base/ReleaseChecklist"
	ev := kbEvent{Source: src, Ref: chat.ID, MsgID: "share-1", ChatKind: "group", Mentioned: true, At: now,
		Text: "文档和检查表", View: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{
			{Kind: "link-card", URL: doc, Text: "发布说明"},
			{Kind: "link-card", URL: base, Text: "检查清单"},
		}}}
	if err := sp.kb.ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	docID, baseID := kbItemObjectID(doc), kbItemObjectID(base)
	portraits, err := sp.s.loadKBPortraits(context.Background(), []kbPortraitTarget{{docID, kbKindDoc}, {baseID, kbKindDoc}})
	if err != nil {
		t.Fatal(err)
	}
	if portraits[docID] != (kbPortrait{DocType: "docx"}) || portraits[baseID] != (kbPortrait{DocType: "bitable"}) {
		t.Fatalf("document portraits = %+v", portraits)
	}

	type documentDetail struct {
		Partial        bool                    `json:"partial"`
		DocumentSource *kbDocumentReaderSource `json:"document_source"`
		Provenance     []kbSourceView          `json:"provenance"`
	}
	detail := func(id string) documentDetail {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/kb/entries/"+id, nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		sp.s.kbEntryDetail(rec, req)
		var out documentDetail
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
		}
		return out
	}
	got := detail(docID)
	source := got.DocumentSource
	if got.Partial || source == nil || source.Conv != chat.ID || source.MessageID != ev.MsgID || source.Links[doc] == "" {
		t.Fatalf("document reader source = %+v", source)
	}
	if len(got.Provenance) != 1 || !strings.HasPrefix(got.Provenance[0].Locator, "url:") || got.Provenance[0].Msg != nil {
		t.Fatalf("document provenance should remain URL-level: %+v", got.Provenance)
	}
	req := larkArtifactReadRequest{Conv: source.Conv, MessageID: source.MessageID, URL: doc, ArchiveProof: source.Links[doc]}
	if _, err := sp.s.resolveLarkArtifactSource(context.Background(), req); err != nil {
		t.Fatalf("read from the archive after inbox eviction: %v", err)
	}
	req.URL = "https://team.feishu.cn/docx/AnotherDocument"
	if _, err := sp.s.resolveLarkArtifactSource(context.Background(), req); err == nil {
		t.Fatal("the proof authorized a different document")
	}
	if detail(baseID).DocumentSource != nil {
		t.Fatal("Base should keep its browser link without an in-app read proof")
	}
	// Fail one optional source query at a time while base provenance stays available.
	for _, part := range []string{"portraits", "document_source"} {
		t.Run(part, func(t *testing.T) {
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var lookups []kbSourceLookup
				if !decode(w, r, &lookups) {
					return
				}
				for _, lookup := range lookups {
					if part == "portraits" && lookup.Portrait || part == "document_source" && lookup.Locator == ev.MsgID && !lookup.Portrait {
						http.NotFound(w, r)
						return
					}
				}
				rows, err := sp.s.describeKBSourceViews(lookups)
				if err != nil {
					t.Error(err)
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				writeJSON(w, http.StatusOK, rows)
			}))
			defer hub.Close()
			grant := "fixture"
			sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL}}
			sources.grant.Store(&grant)
			sp.s.kbRemoteSources = sources
			defer func() { sp.s.kbRemoteSources = nil }()
			got := detail(docID)
			if !got.Partial || len(got.Provenance) != 1 || (got.DocumentSource == nil) != (part == "document_source") {
				t.Fatalf("partial document detail: %+v", got)
			}
		})
	}
	chats, err := (&kbObjectStore{db: sp.db}).list([]string{kbKindChat}, 10)
	if err != nil || len(chats) != 1 {
		t.Fatalf("chat archives = %+v, %v", chats, err)
	}
	if err := (&kbCorrect{db: sp.db}).excludeLink(docID, chats[0].ID, kbDerivedLinkRelation, "user", ""); err != nil {
		t.Fatal(err)
	}
	if detail(docID).DocumentSource != nil {
		t.Fatal("excluded source still issued a proof")
	}
}

func TestKBDetailReportsPartialTopic(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	if _, err := sp.db.Exec("INSERT INTO kb_objects (object_id,kind,path,title,updated_at) VALUES('topic-fixture',?,'topics/fixture','Topic',unixepoch())", kbKindTopic); err != nil {
		t.Fatal(err)
	}
	check := func(wantPartial bool) {
		t.Helper()
		rec := call(http.MethodGet, "/api/kb/entries/topic-fixture", nil)
		var out struct {
			Partial bool        `json:"partial"`
			Topic   *kbMapTopic `json:"topic"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK ||
			out.Partial != wantPartial || (out.Topic == nil) != wantPartial {
			t.Fatalf("detail (partial=%v): %d %s, %v", wantPartial, rec.Code, rec.Body, err)
		}
	}
	check(false)
	if _, err := sp.db.Exec("ALTER TABLE kb_topic_points RENAME COLUMN sources_json TO unavailable_sources"); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestKBDetailCanceledPortraitIsPartialWithoutErrorLog(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	if _, err := sp.db.Exec("INSERT INTO kb_objects (object_id,kind,path,title,updated_at) VALUES('person-fixture',?,'people/fixture','Person',unixepoch())", kbKindPerson); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/kb/entries/person-fixture", nil)
	req.SetPathValue("id", "person-fixture")
	rec := httptest.NewRecorder()
	sp.s.kbEntryDetail(rec, req)
	log.SetOutput(previous)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"partial":true`) || strings.Contains(logs.String(), "knowledge-base: portraits:") {
		t.Fatalf("canceled portrait: %d %s, logs: %s", rec.Code, rec.Body, &logs)
	}
}
