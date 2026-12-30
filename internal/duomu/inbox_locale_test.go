package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxHistoryProjectsLocaleAndSyncsSourceState(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capInboxRecent, capLarkInbox)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	now := time.Now().Truncate(time.Second)
	conv, _, err := h.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "seed", At: now.Add(-2 * time.Second), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.update(conv.ID, func(c *InboxConv) { c.On = true }); !ok {
		t.Fatal("could not enable inbox history")
	}
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: conv.Chat, ID: "10", Text: "erase-this-unique-text", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(manifest, incomingMsg{Chat: conv.Chat, ID: "11", Text: "Before edit", At: now.Add(-time.Second), Live: true}); err != nil {
		t.Fatal(err)
	}
	if got := requestInboxSearchProbe(t, sp.s, "erase-this-unique-text"); !strings.Contains(got, conv.ID) {
		t.Fatalf("search did not index original message: %s", got)
	}
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var req struct {
			Lang string `json:"lang"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		title := map[string]string{"": "Source update", "zh": "示例卡片", "en": "Example card"}[req.Lang]
		recall := map[string]string{"": inboxRecallText, "zh": inboxRecallText, "en": "Recalled a message"}[req.Lang]
		edit := map[string]string{"": "Source edit", "zh": "已编辑", "en": "Edited text"}[req.Lang]
		msgs := []extproto.Message{
			{ChatID: conv.Chat, ID: "11", At: now.Add(-time.Second).Format(time.RFC3339), Updated: true,
				Text: edit, View: &extproto.MessageView{Kind: "post", Title: edit}},
			{ChatID: conv.Chat, ID: "10", At: now.Format(time.RFC3339), Text: recall, Preview: recall,
				View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "post", Title: "erase-this-unique-text"}}},
			{ChatID: conv.Chat, ID: "12", At: now.Add(time.Second).Format(time.RFC3339),
				Text: title, Preview: title, View: &extproto.MessageView{Kind: "card", Title: title},
				LarkMessage: extproto.LarkMessage{ThreadID: "17", RootID: "8"}},
		}
		if method == extproto.MInboxLarkAction {
			return extproto.InboxLarkActionResult{Messages: msgs}, nil
		}
		return extproto.InboxRecentResult{Messages: msgs, History: &extproto.InboxHistory{Next: "m:2"}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	for _, row := range []struct{ lang, title string }{{"zh", "示例卡片"}, {"en", "Example card"}, {"zh", "示例卡片"}} {
		for _, before := range []string{"", "&before=m%3A10"} {
			rec := httptest.NewRecorder()
			path := "/api/inbox/conv?id=" + url.QueryEscape(conv.ID) + "&lang=" + row.lang + before
			sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), row.title) {
				t.Errorf("history %s %s: %d %s", row.lang, before, rec.Code, rec.Body.String())
			}
		}
		rec := httptest.NewRecorder()
		body := `{"id":"` + conv.ID + `","action":"topic","thread_id":"17","lang":"` + row.lang + `"}`
		sp.s.inboxLarkAction(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-action", strings.NewReader(body)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), row.title) {
			t.Errorf("topic %s: %d %s", row.lang, rec.Code, rec.Body.String())
		}
	}
	waitSourceReads(t, h)
	if got, _ := h.store.conv(conv.ID); got.Preview != "Source update" ||
		!got.LastAt.Equal(now.Add(time.Second)) || got.LatestTopic == nil || got.LatestTopic.ThreadID != "17" {
		t.Errorf("shared conversation did not catch up in source locale: %+v", got)
	}
	// A stale edit response cannot restore the recalled content.
	h.store.updateMsgView(conv.ID, "10", "erase-this-unique-text", &extproto.MessageView{Kind: "post"})
	msgs := h.store.msgs(conv.ID, time.Time{})
	if len(msgs) != 2 || msgs[0].ID != "11" || msgs[0].Text != "Source edit" || msgs[0].View == nil || msgs[0].View.Title != "Source edit" ||
		msgs[1].ID != "10" || msgs[1].Text != inboxRecallText || msgs[1].View == nil || msgs[1].View.Original != nil {
		t.Errorf("stored messages after localized history: %+v", msgs)
	}
	if got := requestInboxSearchProbe(t, sp.s, "erase-this-unique-text"); got != `{"matches":[]}` {
		t.Errorf("search still exposes recalled content: %s", got)
	}
	rec := httptest.NewRecorder()
	sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+url.QueryEscape(conv.ID)+"&lang=fr", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported locale: HTTP %d", rec.Code)
	}
}
