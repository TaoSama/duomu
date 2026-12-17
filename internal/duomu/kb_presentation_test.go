package duomu

import (
	"context"
	"net/http"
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
