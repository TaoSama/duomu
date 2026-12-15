package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxForwardedEntriesSignAvatarsAndKeepStoredContent(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const (
		chat      = "123"
		authorID  = "1000000000000000002"
		avatar    = "https://sf3-cn.feishucdn.com/author.png"
		sourceURL = "javascript:alert(1)"
	)
	var view extproto.MessageView
	if err := json.Unmarshal([]byte(`{
		"kind":"forward","title":"周日返程","subtitle":"滑雪群",
		"forward":{"type":"topic","count":2,"entries":[
			{"sender":"`+authorID+`","sender_name":"小林","sender_avatar":"`+avatar+`","text":"首条\n正文","view":{"kind":"post","nodes":[
				{"kind":"group","children":[{"kind":"image","key":"img_v3_forward"},{"kind":"button","action":"action_1"}]}
			]}},
			{"sender":"`+authorID+`","sender_avatar":"`+sourceURL+`","text":"下一条"}
		]}
	}`), &view); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Truncate(time.Second)
	man := fakeManifest(larkxID, "receive")
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: chat, ID: "setup", At: at, Live: true, Text: "建会话"})
	if err != nil {
		t.Fatal(err)
	}
	h.store.update(c.ID, func(c *InboxConv) { c.On = true })
	src := InboxMsg{ID: "forwarded", Conv: c.ID, At: at.Add(time.Second), Text: "[合并转发]", View: &view}
	if added, err := putInboxMsg(h.store.db, src); err != nil || !added {
		t.Fatalf("persist forward: added=%v err=%v", added, err)
	}

	assertView := func(v *extproto.MessageView) {
		t.Helper()
		if v == nil || v.Kind != "forward" || v.Title != "周日返程" || v.Subtitle != "滑雪群" {
			t.Fatalf("forward view: %+v", v)
		}
		f := v.Forward
		if f == nil || f.Type != "topic" || f.Count != 2 || len(f.Entries) != 2 {
			t.Fatalf("forward details: %+v", f)
		}
		if got := f.Entries[0]; got.SenderName != "小林" || got.Text != "首条\n正文" || got.SenderAvatar != sp.s.senderAvatarPath(c.ID, avatar) {
			t.Fatalf("first entry: %+v", got)
		}
		if got := f.Entries[1]; got.SenderName != "" || got.Text != "下一条" || got.SenderAvatar != "" {
			t.Fatalf("second entry: %+v", got)
		}
		nodes := f.Entries[0].View.Nodes[0].Children
		image, err := url.Parse(nodes[0].URL)
		if err != nil || image.Path != "/api/inbox/media" || image.Query().Get("message") != src.ID ||
			image.Query().Get("sig") != sp.s.inboxMediaSig(c.ID, src.ID, "img_v3_forward", "image") || nodes[0].Key != "" {
			t.Fatalf("forwarded image: %+v", nodes[0])
		}
		if nodes[1].Sig != "" {
			t.Fatalf("forwarded button should be read-only: %+v", nodes[1])
		}
	}
	for range 2 {
		live := src
		sp.s.inboxMediaURLs(c.ID, &live)
		assertView(live.View)
		rec := httptest.NewRecorder()
		sp.s.inboxConv(rec, httptest.NewRequest("GET", "/api/inbox/conv?id="+c.ID, nil))
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), authorID) || strings.Contains(rec.Body.String(), sourceURL) {
			t.Fatalf("unexpected detail response: %d %s", rec.Code, rec.Body.String())
		}
		var detail struct{ Msgs []InboxMsg }
		if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.Msgs) != 1 || detail.Msgs[0].ID != src.ID {
			t.Fatalf("stored messages: %+v", detail.Msgs)
		}
		assertView(detail.Msgs[0].View)
	}
	if view.Forward.Entries[0].SenderAvatar != avatar || view.Forward.Entries[1].SenderAvatar != sourceURL {
		t.Fatalf("source avatars were changed: %+v", view.Forward.Entries)
	}
	if node := view.Forward.Entries[0].View.Nodes[0].Children[0]; node.Key != "img_v3_forward" || node.URL != "" {
		t.Fatalf("source image was changed: %+v", node)
	}
}
