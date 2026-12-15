package duomu

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkActionManifestContract(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)
	actions := m.Contributes.Connector.Actions
	if len(actions) != 29 {
		t.Fatalf("larkx action count = %d, want 29", len(actions))
	}
	openWorld := map[string]bool{
		"send_message": true, "send_images": true, "send_files": true, "recall_message": true,
		"react_message": true, "forward_message": true, "forward_topic": true, "card_action": true,
		"calendar_rsvp": true, "reply_doc_comment": true, "set_doc_comment_status": true,
	}
	slow := map[string]bool{"draft_message": true, "send_images": true, "send_files": true, "draft_doc_reply": true}
	seen := map[string]bool{}
	for _, a := range actions {
		if seen[a.Name] {
			t.Errorf("duplicate action %q", a.Name)
		}
		seen[a.Name] = true
		if a.Description == "" {
			t.Errorf("%s has no description", a.Name)
		}
		for _, required := range a.Required {
			if _, ok := a.Params[required]; !ok {
				t.Errorf("%s requires undeclared param %q", a.Name, required)
			}
		}
		if a.OpenWorld != openWorld[a.Name] {
			t.Errorf("%s open_world = %v, want %v", a.Name, a.OpenWorld, openWorld[a.Name])
		}
		if a.Slow != slow[a.Name] {
			t.Errorf("%s slow = %v, want %v", a.Name, a.Slow, slow[a.Name])
		}
		if !a.Readonly && a.Name != "card_action" && a.Destructive == nil {
			t.Errorf("%s must declare destructive explicitly", a.Name)
		}
	}
	for _, name := range []string{"send_message", "send_images", "send_files", "download_media", "recall_message", "react_message",
		"forward_message", "forward_topic", "subscribe_topic", "mark_read", "card_action", "calendar_rsvp",
		"reply_doc_comment", "set_doc_comment_status", "mark_doc_read"} {
		if a := m.action(name); a == nil || a.Readonly {
			t.Errorf("%s must be a write action", name)
		}
	}
	for _, name := range []string{"recall_message", "download_media"} {
		if a := m.action(name); a == nil || a.Destructive == nil || !*a.Destructive {
			t.Errorf("%s must be destructive", name)
		}
	}
	if a := m.action("get_draft"); a == nil || !a.Untrusted {
		t.Error("get_draft must mark AI draft content as untrusted")
	}
	if a := m.action("card_action"); a == nil || a.Destructive != nil {
		t.Error("card_action must remain possibly destructive")
	}
	if a := m.action("send_files"); a == nil || a.TimeoutS != 600 {
		t.Error("send_files must allow the existing ten-minute upload budget")
	}
}

func putLarkActionConv(t *testing.T, sp *Super, h *extHost, c InboxConv) {
	t.Helper()
	if err := putInboxConv(sp.db, &c); err != nil {
		t.Fatal(err)
	}
	h.store.mu.Lock()
	h.store.convs[c.ID] = &c
	h.store.mu.Unlock()
}

func TestLarkInboxActionsListAndSearchWithoutRun(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	loadBuiltinLarkxManifest(t, h)
	if _, err := h.configure(larkxID, func(s *ExtSetting) { s.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:c_self", Ext: larkxID, Chat: "c_self", Name: "和自己", Kind: "self", On: true, LastAt: now})
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:c_group", Ext: larkxID, Chat: "c_group", Name: "项目群", Kind: "group", LastAt: now})
	putLarkActionConv(t, sp, h, InboxConv{ID: "wechat:c_other", Ext: "wechat", Chat: "c_other", Name: "其他扩展", Kind: "group", On: true, LastAt: now})
	for _, m := range []InboxMsg{
		{ID: "m1", Conv: "larkx:c_self", At: now, Text: "自聊里的 Collie 验收关键词"},
		{ID: "m2", Conv: "larkx:c_group", At: now, Text: "未开放会话的验收关键词"},
		{ID: "out:r1", Conv: "larkx:c_group", At: now, Text: "已发出的验收关键词", Ref: "r1"},
		{ID: "m4", Conv: "wechat:c_other", At: now, Text: "其他扩展的验收关键词"},
	} {
		if _, err := putInboxMsg(sp.db, m); err != nil {
			t.Fatal(err)
		}
	}

	out, err := h.doAs(t.Context(), larkxID, larkActionListChats, map[string]any{"query": "自己"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "c_self") || strings.Contains(out.Text, "c_group") {
		t.Fatalf("list_chats filtered result = %s", out.Text)
	}
	out, err = h.doAs(t.Context(), larkxID, larkActionSearchMessages, map[string]any{"query": "验收关键词"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "自聊里的") || !strings.Contains(out.Text, "已发出的") || strings.Contains(out.Text, "未开放会话的") || strings.Contains(out.Text, "其他扩展") {
		t.Fatalf("search_messages visibility/extension mismatch = %s", out.Text)
	}
	if !strings.Contains(out.Text, `"chat":"c_self"`) {
		t.Fatalf("search_messages must return the raw Feishu chat for follow-up actions = %s", out.Text)
	}
	out, err = h.doAs(t.Context(), larkxID, larkActionSearchMessages, map[string]any{"query": "COLLIE"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "自聊里的") {
		t.Fatalf("search_messages should match ASCII case-insensitively = %s", out.Text)
	}
	out, err = h.doAs(t.Context(), larkxID, larkActionSearchMessages, map[string]any{"query": "验收关键词", "limit": 1.0}, true)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Messages []json.RawMessage `json:"messages"`
		Count    int               `json:"count"`
	}
	if err := json.Unmarshal([]byte(out.Text), &page); err != nil {
		t.Fatal(err)
	}
	if page.Count != 1 || len(page.Messages) != 1 {
		t.Fatalf("search_messages limit = %s", out.Text)
	}
	if _, err := h.doAs(t.Context(), larkxID, larkActionDraftMessage, map[string]any{"chat": "c_self"}, false); err == nil || !strings.Contains(err.Error(), "没在运行") {
		t.Fatalf("draft_message without a running extension must refuse, got %v", err)
	}
}

func TestLarkDraftActionCompletesWithoutSending(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)
	if _, err := h.configure(larkxID, func(s *ExtSetting) { s.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:c_self", Ext: larkxID, Chat: "c_self", Name: "和自己", Kind: "self", On: true, Handler: handlerCollie})

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			t.Errorf("unexpected request %s", method)
		}
		return extproto.InboxRecentResult{}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	type answer struct {
		out *actionOut
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := h.doAs(t.Context(), larkxID, larkActionDraftMessage, map[string]any{"chat": "c_self", "hint": "简短确认"}, false)
		done <- answer{out, err}
	}()
	var id string
	deadline := time.Now().Add(5 * time.Second)
	for id == "" && time.Now().Before(deadline) {
		h.draftMu.Lock()
		for candidate := range h.drafts {
			id = candidate
		}
		h.draftMu.Unlock()
		if id == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if id == "" {
		t.Fatal("draft action did not create a draft")
	}
	if !h.completeDraft(id, "收到，我来处理。", "") {
		t.Fatal("could not complete draft")
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if !strings.Contains(got.out.Text, "收到，我来处理。") {
			t.Fatalf("draft action result = %s", got.out.Text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("draft action did not return")
	}
	if outs := h.store.outs("conv = ?", "larkx:c_self"); len(outs) != 0 {
		t.Fatalf("draft action must not send, got %d outbox items", len(outs))
	}
	out, err := h.doAs(t.Context(), larkxID, larkActionGetDraft, map[string]any{"id": id}, true)
	if err != nil || !strings.Contains(out.Text, "收到，我来处理。") {
		t.Fatalf("get_draft = %+v, %v", out, err)
	}
}
