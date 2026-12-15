package collie

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

// A recalled message's original, kept by the extension, reaches the page
// but never the hub's store.
func TestInboxRecalledOriginalStaysOutOfStore(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()

	const chat, recalled = "123", "撤回了一条消息"
	at := time.Now().Truncate(time.Second)
	original := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{
		{Kind: "text", Text: "原消息"}, {Kind: "image", Key: "img_v3_original"},
		{Kind: "button", Text: "同意", Action: "approve", Options: []extproto.MessageOption{{Action: "pick"}}}}}
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		return extproto.InboxRecentResult{Messages: []extproto.Message{{ID: "1", ChatID: chat, At: at.Format(time.RFC3339),
			Text: recalled, Preview: recalled, SenderName: "小林",
			View: &extproto.MessageView{Kind: "recalled", Nodes: []extproto.MessageNode{{Kind: "text", Text: recalled}}, Original: original}}}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	c, _, err := h.fileIncoming(m, incomingMsg{Chat: chat, ID: "1", At: at, Live: true, Text: "原消息", SenderName: "小林"})
	if err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.update(c.ID, func(c *InboxConv) { c.On = true })
	h.store.addMsg(InboxMsg{ID: "1", Conv: c.ID, At: at, Text: "原消息", SenderName: "小林"})

	msgs := sp.s.inboxRecent(t.Context(), &c, h.store.msgs(c.ID, time.Time{}), nil).msgs
	if len(msgs) != 1 || msgs[0].Text != recalled || msgs[0].View.Original == nil {
		t.Fatalf("history = %+v", msgs)
	}
	sp.s.inboxMessageURLs(c.ID, &msgs[0])
	if image := msgs[0].View.Original.Nodes[1]; !strings.HasPrefix(image.URL, "/api/inbox/media?") || image.Key != "" {
		t.Fatalf("original image not served through the hub: %+v", image)
	}
	if button := msgs[0].View.Original.Nodes[2]; button.Sig != "" || button.Options[0].Sig != "" {
		t.Fatalf("a recalled original must not carry live actions: %+v", button)
	}
	calendar := InboxMsg{ID: "2", View: &extproto.MessageView{Kind: "recalled",
		Original: &extproto.MessageView{Kind: "calendar", Action: "rsvp"}}}
	sp.s.inboxMessageURLs(c.ID, &calendar)
	if calendar.View.Original.Sig != "" {
		t.Fatalf("a recalled event must not be answerable: %+v", calendar.View.Original)
	}
	stored := h.store.msgs(c.ID, time.Time{})
	if len(stored) != 1 || stored[0].Text != recalled || stored[0].View == nil || stored[0].View.Kind != "recalled" || stored[0].View.Original != nil {
		t.Fatalf("stored = %+v", stored)
	}
	var raw string
	if err := h.store.db.QueryRow(`SELECT data FROM ext_msgs WHERE conv = ?`, c.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "原消息") || strings.Contains(raw, "img_v3_original") {
		t.Fatalf("the hub stored the recalled original: %s", raw)
	}
}
