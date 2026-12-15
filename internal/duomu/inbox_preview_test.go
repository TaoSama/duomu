package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxConversationPreviewProjectsBoundedLocalText(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	const id = "fake:preview"
	now := time.Now()
	if _, _, err := host.fileIncoming(host.manifest("fake"), incomingMsg{Chat: "preview", ID: "initial", At: now}); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		host.store.addMsg(InboxMsg{ID: fmt.Sprintf("local-%d", i), Conv: id, At: now.Add(time.Duration(i) * time.Second),
			Text: fmt.Sprintf("message %02d %s", i, strings.Repeat("你", 150)), Sender: "private sender", Avatar: "private avatar"})
	}
	load := func(enabled bool) []inboxPreviewMessage {
		t.Helper()
		if _, ok := host.store.update(id, func(c *InboxConv) { c.On = enabled }); !ok {
			t.Fatal("missing test conversation")
		}
		w := httptest.NewRecorder()
		sp.s.inboxConv(w, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+id+"&preview=1", nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("preview response status = %d, cache policy = %q", w.Code, w.Header().Get("Cache-Control"))
		}
		var got struct {
			Conv  convView              `json:"conv"`
			Msgs  []inboxPreviewMessage `json:"msgs"`
			Local bool                  `json:"local_preview"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !got.Local || got.Conv.ID != id || got.Msgs == nil {
			t.Fatalf("missing conversation metadata or local messages")
		}
		if strings.Contains(w.Body.String(), "private sender") || strings.Contains(w.Body.String(), "private avatar") {
			t.Fatal("preview contains message sender data")
		}
		return got.Msgs
	}
	msgs := load(true)
	if len(msgs) != inboxPreviewMessages || !strings.HasPrefix(msgs[0].Text, "message 04 ") ||
		!strings.HasPrefix(msgs[len(msgs)-1].Text, "message 11 ") || len(msgs[0].Text) > inboxPreviewText+len(" …") {
		t.Fatalf("preview window or projection incorrect: %d messages", len(msgs))
	}
	host.store.addMsg(InboxMsg{ID: "recalled", Conv: id, At: now.Add(time.Hour), Text: "revoked original",
		View: &extproto.MessageView{Kind: "recalled"}})
	host.store.addMsg(InboxMsg{ID: "topic", Conv: id, At: now.Add(time.Hour), Text: "other topic body",
		LarkMessage: extproto.LarkMessage{ThreadID: "other-topic"}})
	msgs = load(true)
	if len(msgs) != inboxPreviewMessages-2 {
		t.Fatalf("excluded wrong preview rows: %d", len(msgs))
	}
	for _, msg := range msgs {
		if strings.Contains(msg.Text, "original") || strings.Contains(msg.Text, "other topic") {
			t.Fatalf("preview includes a topic or recalled message: %q", msg.Text)
		}
	}
	if msgs := load(false); len(msgs) != 0 {
		t.Fatalf("disabled conversation returned %d retained messages", len(msgs))
	}
}
