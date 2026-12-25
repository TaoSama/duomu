package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxLarkProfileSourcesAndProjection(t *testing.T) {
	s := &Server{token: "synthetic"}
	_, h, _ := newExtTestHubOn(t, s)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)
	manifest.Permissions.Network = []string{"example.invalid"}
	pipe, connector := net.Pipe()
	t.Cleanup(func() {
		for _, conn := range []net.Conn{pipe, connector} {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	requests := make(chan map[string]any, 4)
	host := extproto.NewPeer(pipe, pipe, "h", nil, nil)
	peer := extproto.NewPeer(connector, connector, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxLarkAction {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		requests <- fields
		return json.RawMessage(`{"profile":{
			"name":"示例甲","avatar":"https://example.invalid/avatar.png","cover":"http://example.invalid/cover.png",
			"leader":{"id":"42","name":"示例乙"},"dm_id":"11",
			"signature_parts":[{"text":"读 "},{"text":"接口规范","url":"https://example.invalid/spec"}]
		}}`), nil
	}, nil)
	go host.Serve(t.Context())
	go peer.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: host, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	h.store.mu.Lock()
	h.store.convs["larkx:11"] = &InboxConv{ID: "larkx:11", Ext: larkxID, Chat: "11", Kind: "dm"}
	h.store.convs["larkx:12"] = &InboxConv{ID: "larkx:12", Ext: larkxID, Chat: "12", Kind: "group"}
	h.store.convs["larkx:13"] = &InboxConv{ID: "larkx:13", Ext: larkxID, Chat: "13", Kind: "dm", Tags: []string{"bot"}}
	h.store.mu.Unlock()

	post := func(body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.inboxLarkAction(w, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-action", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("status %d, want %d (%s)", w.Code, want, w.Body)
		}
		return w
	}
	for _, body := range []string{
		`{"action":"get_user_profile","id":"larkx:11","message_id":"21"}`,
		`{"action":"get_user_profile","id":"larkx:12"}`,
		`{"action":"get_user_profile","id":"larkx:12","message_id":"21","leaders":["bad"]}`,
		`{"action":"get_user_profile","id":"larkx:13"}`,
		`{"action":"get_user_profile","id":"larkx:11","lang":"fr"}`,
	} {
		post(body, http.StatusBadRequest)
	}
	if len(requests) != 0 {
		t.Fatal("invalid source reached the connector")
	}

	group := post(`{"action":"get_user_profile","id":"larkx:12","chat_id":"99","message_id":"21","leaders":["42"],"lang":"zh"}`, http.StatusOK)
	req := <-requests
	leaders, ok := req["leaders"].([]any)
	if !ok || req["chat_id"] != "12" || req["message_id"] != "21" || req["lang"] != "zh" ||
		len(leaders) != 1 || leaders[0] != "42" {
		t.Fatalf("source rewritten incorrectly: %+v", req)
	}
	var reply extproto.InboxLarkActionResult
	if err := json.Unmarshal(group.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	p := reply.Profile
	if group.Header().Get("Cache-Control") != "no-store" || p == nil || p.DMID != "larkx:11" ||
		p.Cover != "" || !strings.HasPrefix(p.Avatar, "/api/inbox/avatar?") {
		t.Fatalf("profile projection: %+v", p)
	}
	if !strings.Contains(group.Body.String(), `"signature_parts":[{"text":"读 "},{"text":"接口规范","url":"https://example.invalid/spec"}]`) {
		t.Fatal("ordered signature parts missing from profile response")
	}
	dm := post(`{"action":"get_user_profile","id":"larkx:11"}`, http.StatusOK)
	if req := <-requests; req["lang"] != nil {
		t.Fatalf("legacy request unexpectedly set a language: %+v", req)
	}
	post(`{"action":"get_user_profile","id":"larkx:11","lang":"en"}`, http.StatusOK)
	if req := <-requests; req["lang"] != "en" {
		t.Fatalf("English request lost its language: %+v", req)
	}
	if strings.Contains(dm.Body.String(), "dm_id") {
		t.Fatal("profile linked back to the current conversation")
	}
}

func TestInboxProfileSenderPersistsAndMerges(t *testing.T) {
	s := &Server{token: "synthetic"}
	_, h, _ := newExtTestHubOn(t, s)
	c := InboxConv{ID: "larkx:12", Ext: larkxID, Chat: "12", Kind: "group"}
	now := h.store.convs // ensure store initialized
	_ = now

	liveHuman := InboxMsg{
		ID: "201", Conv: c.ID, Sender: "41", SenderName: "示例甲",
		Text: "群里第一条", LarkMessage: extproto.LarkMessage{ProfileSender: true},
	}
	liveBot := InboxMsg{
		ID: "202", Conv: c.ID, Sender: "42", SenderName: "发布机器人",
		Text: "自动通知",
	}
	for _, m := range []InboxMsg{liveHuman, liveBot} {
		if added, err := putInboxMsg(h.store.db, m); err != nil || !added {
			t.Fatalf("putInboxMsg(%s): added=%v err=%v", m.ID, added, err)
		}
	}
	stored, err := h.store.readMsgs(c.ID, liveHuman.At.Add(-1))
	if err != nil {
		t.Fatalf("readMsgs: %v", err)
	}
	if len(stored) != 2 || !stored[0].ProfileSender || stored[1].ProfileSender {
		t.Fatalf("stored ProfileSender flags: %+v", stored)
	}

	// Recalled history message clears ProfileSender on merge; verified sender keeps it.
	merged := mergeInboxRecent(c, stored, []extproto.Message{
		{ID: "201", ChatID: "12", Sender: "41", SenderName: "示例甲", Text: "撤回了一条消息",
			View: &extproto.MessageView{Kind: "recalled"}},
		{ID: "203", ChatID: "12", Sender: "43", SenderName: "示例乙", Text: "群里新消息",
			At: "2026-12-25T06:00:00Z", LarkMessage: extproto.LarkMessage{ProfileSender: true}},
	}, nil, "")
	byID := map[string]InboxMsg{}
	for _, m := range merged {
		byID[m.ID] = m
	}
	if byID["201"].ProfileSender {
		t.Fatal("recalled message kept ProfileSender=true after merge")
	}
	if byID["202"].ProfileSender {
		t.Fatal("bot message unexpectedly marked ProfileSender=true")
	}
	if !byID["203"].ProfileSender {
		t.Fatal("verified group sender lost ProfileSender=true on merge")
	}

	// Real-time recall update via fileIncoming immediately replaces stored plain text with recalled view
	// and clears ProfileSender=false before any history backfill runs.
	m := fakeManifest(larkxID, "receive")
	conv, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "14", ChatKind: "dm", ChatName: "李四", ID: "301", Sender: "41", SenderName: "李四",
		Text: "普通文本", Live: true,
		LarkMessage: extproto.LarkMessage{ProfileSender: true},
	})
	if err != nil {
		t.Fatalf("seed dm: %v", err)
	}
	if _, ok := h.store.update(conv.ID, func(c *InboxConv) { c.On = true }); !ok {
		t.Fatal("enable conv")
	}
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "14", ChatKind: "dm", ChatName: "李四", ID: "302", Sender: "41", SenderName: "李四",
		Text: "待撤回文本", Live: true,
		LarkMessage: extproto.LarkMessage{ProfileSender: true},
	}); err != nil {
		t.Fatalf("fileIncoming live msg: %v", err)
	}
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "14", ChatKind: "dm", ChatName: "李四", ID: "302", Sender: "41", SenderName: "李四",
		Text: inboxRecallText, Updated: true, Live: true,
		View: &extproto.MessageView{Kind: "recalled", Nodes: []extproto.MessageNode{{Kind: "text", Text: inboxRecallText}}},
	}); err != nil {
		t.Fatalf("fileIncoming live recall: %v", err)
	}
	dmStored := h.store.msgs(conv.ID, liveHuman.At.Add(-1))
	var recalled *InboxMsg
	for i := range dmStored {
		if dmStored[i].ID == "302" {
			recalled = &dmStored[i]
		}
	}
	if recalled == nil || recalled.View == nil || recalled.View.Kind != "recalled" ||
		recalled.Text != inboxRecallText || recalled.ProfileSender {
		t.Fatalf("live recall did not immediately clear ProfileSender and set recalled view: %+v", recalled)
	}
}
