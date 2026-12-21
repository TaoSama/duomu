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

func TestInboxHistoryProjectsLocaleWithoutChangingSharedPreview(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capInboxRecent, capLarkInbox)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	now := time.Now().Truncate(time.Second)
	conv, _, err := h.fileIncoming(manifest, incomingMsg{Chat: "123", ID: "10", Text: "Source preview", At: now, Live: true})
	if err != nil {
		t.Fatal(err)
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
		msgs := []extproto.Message{{ChatID: conv.Chat, ID: "12", At: now.Add(time.Second).Format(time.RFC3339),
			Text: title, Preview: title, View: &extproto.MessageView{Kind: "card", Title: title}}}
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
	if got, _ := h.store.conv(conv.ID); got.Preview != conv.Preview {
		t.Errorf("localized view changed the shared preview: %q → %q", conv.Preview, got.Preview)
	}
	rec := httptest.NewRecorder()
	sp.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+url.QueryEscape(conv.ID)+"&lang=fr", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported locale: HTTP %d", rec.Code)
	}
}
