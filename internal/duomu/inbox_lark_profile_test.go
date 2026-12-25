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

func TestInboxRecentMergeKeepsStoredRecallOverStaleHistory(t *testing.T) {
	c := InboxConv{ID: "larkx:12", Ext: larkxID, Chat: "12", Kind: "group"}
	recalledView := &extproto.MessageView{
		Kind:  "recalled",
		Nodes: []extproto.MessageNode{{Kind: "text", Text: inboxRecallText}},
	}
	baseStored := func() []InboxMsg {
		return []InboxMsg{{
			ID: "501", Conv: c.ID, Sender: "41", SenderName: "示例甲",
			Text: inboxRecallText, View: recalledView,
			LarkMessage: extproto.LarkMessage{ThreadID: "91", RootID: "90"},
		}}
	}

	cases := []struct {
		name   string
		recent []extproto.Message
	}{
		{
			name: "stale_history_updated_false_with_view",
			recent: []extproto.Message{{
				ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
				Text: "撤回前原文", Updated: false,
				View:        &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "撤回前原文"}}},
				LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
			}},
		},
		{
			name: "stale_history_updated_true_with_view",
			recent: []extproto.Message{{
				ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
				Text: "编辑后的原文", Updated: true,
				View:        &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "编辑后的原文"}}},
				LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
			}},
		},
		{
			name: "stale_history_updated_true_plain_text",
			recent: []extproto.Message{{
				ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
				Text: "编辑后的纯文本", Updated: true,
				LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
			}},
		},
		{
			name: "interleaved_updated_false_and_true",
			recent: []extproto.Message{
				{
					ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
					Text: "旧历史非编辑", Updated: false,
					View:        &extproto.MessageView{Kind: "text", Nodes: []extproto.MessageNode{{Kind: "text", Text: "旧历史非编辑"}}},
					LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
				},
				{
					ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
					Text: "旧历史已编辑", Updated: true,
					View:        &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "旧历史已编辑"}}},
					LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			merged := mergeInboxRecent(c, baseStored(), tc.recent, nil, "")
			if len(merged) != 1 {
				t.Fatalf("len(merged) = %d, want 1", len(merged))
			}
			got := merged[0]
			if got.View == nil || got.View.Kind != "recalled" {
				t.Fatalf("View = %+v, want recalled", got.View)
			}
			if got.Text != inboxRecallText {
				t.Fatalf("Text = %q, want %q", got.Text, inboxRecallText)
			}
			if got.ProfileSender || got.CanRecall || got.CanUrgent {
				t.Fatalf("flags restored after recall merge: profile=%v recall=%v urgent=%v",
					got.ProfileSender, got.CanRecall, got.CanUrgent)
			}
			if got.ThreadID != "91" || got.RootID != "90" {
				t.Fatalf("topic relation lost: thread=%q root=%q", got.ThreadID, got.RootID)
			}
		})
	}

	// Merging a localized/enriched recalled entry into a stored recalled tombstone still updates
	// the recalled view while keeping ProfileSender=false.
	t.Run("recalled_history_updates_recalled_tombstone", func(t *testing.T) {
		orig := &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "原消息"}}}
		merged := mergeInboxRecent(c, baseStored(), []extproto.Message{{
			ID: "501", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
			Text: "recalled a message",
			View: &extproto.MessageView{
				Kind: "recalled", Nodes: []extproto.MessageNode{{Kind: "text", Text: "recalled a message"}}, Original: orig,
			},
			LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
		}}, nil, "")
		if len(merged) != 1 {
			t.Fatalf("len(merged) = %d, want 1", len(merged))
		}
		got := merged[0]
		if got.View == nil || got.View.Kind != "recalled" || got.View.Original == nil || got.Text != "recalled a message" {
			t.Fatalf("recalled history did not enrich tombstone: %+v", got)
		}
		if got.ProfileSender || got.CanRecall || got.CanUrgent {
			t.Fatalf("recalled enrichment left live flags: %+v", got.LarkMessage)
		}
	})

	// When an un-recalled stored message receives a recall followed by stale non-recalled copies
	// in the same recent batch, the recall wins regardless of Updated=false/true.
	t.Run("recall_then_stale_in_same_batch", func(t *testing.T) {
		stored := []InboxMsg{{
			ID: "502", Conv: c.ID, Sender: "41", SenderName: "示例甲",
			Text: "原始文本", LarkMessage: extproto.LarkMessage{ProfileSender: true},
		}}
		merged := mergeInboxRecent(c, stored, []extproto.Message{
			{
				ID: "502", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
				Text: inboxRecallText, View: recalledView,
			},
			{
				ID: "502", ChatID: c.Chat, Sender: "41", SenderName: "示例甲",
				Text: "过期旧文本", Updated: true,
				View:        &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: "过期旧文本"}}},
				LarkMessage: extproto.LarkMessage{ProfileSender: true, CanRecall: true, CanUrgent: true},
			},
		}, nil, "")
		if len(merged) != 1 || merged[0].View == nil || merged[0].View.Kind != "recalled" ||
			merged[0].Text != inboxRecallText || merged[0].ProfileSender {
			t.Fatalf("same-batch stale copy overwrote recall: %+v", merged)
		}
	})
}
