package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/google/uuid"
)

func TestLarkActionManifestContract(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)
	actions := m.Contributes.Connector.Actions
	if len(actions) != 34 {
		t.Fatalf("larkx action count = %d, want 34", len(actions))
	}
	openWorld := map[string]bool{
		"send_message": true, "send_images": true, "send_files": true, "edit_message": true, "recall_message": true,
		"react_message": true, "forward_message": true, "forward_topic": true, "urgent_message": true, "card_action": true,
		"calendar_rsvp": true, "reply_doc_comment": true, "set_doc_comment_status": true, "add_chat_members": true,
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
	for _, name := range []string{"send_message", "send_images", "send_files", "download_media", "edit_message", "recall_message", "react_message",
		"forward_message", "forward_topic", "urgent_message", "subscribe_topic", "mark_read", "card_action", "calendar_rsvp",
		"reply_doc_comment", "set_doc_comment_status", "mark_doc_read", "add_chat_members"} {
		if a := m.action(name); a == nil || a.Readonly {
			t.Errorf("%s must be a write action", name)
		}
	}
	for _, name := range []string{"list_chat_members", "search_users"} {
		if a := m.action(name); a == nil || !a.Readonly {
			t.Errorf("%s must be a readonly action", name)
		}
	}
	if a := m.action("search_users"); a == nil || !a.Untrusted {
		t.Error("search_users must mark returned user metadata as untrusted")
	}
	if a := m.action("add_chat_members"); a == nil || a.Destructive == nil || *a.Destructive || a.TimeoutS != 45 {
		t.Errorf("add_chat_members contract mismatch: %+v", a)
	}
	for _, name := range []string{"edit_message", "recall_message", "download_media"} {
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
	m := loadBuiltinLarkxManifest(t, h)
	// Not through configure, which would install and start the real extension.
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.runs[larkxID] = &extRun{h: h, man: m, proc: extProcState{State: extStarting}}
	h.mu.Unlock()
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
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true} // configure would start the real one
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

func TestLarkActionFooterCallerPermissions(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	m := loadBuiltinLarkxManifest(t, h)
	const chat, thread = "31", "ext:larkx:31"
	putLarkActionConv(t, sp, h, InboxConv{ID: "larkx:31", Ext: larkxID, Chat: chat, Kind: chatGroup,
		On: true, Anyone: true, Handler: handlerCollie, LarkPublicEpoch: 1})

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	calls := make(chan extproto.ActionsDo, 32)
	hubPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	extPeer := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MActionsDo {
			t.Errorf("unexpected extension request %q", method)
		}
		var call extproto.ActionsDo
		if err := json.Unmarshal(raw, &call); err != nil {
			return nil, err
		}
		calls <- call
		return extproto.ActionResult{Text: "ok"}, nil
	}, nil)
	go hubPeer.Serve(t.Context())
	go extPeer.Serve(t.Context())

	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.runs[larkxID] = &extRun{h: h, man: m, peer: hubPeer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	var list bytes.Buffer
	if err := cliExtList(&list); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list.String(), "edit_message [writes, destructive, reaches others]") ||
		strings.Count(list.String(), "--arg ai_footer=<boolean>") != 5 {
		t.Fatalf("unexpected CLI action list:\n%s", &list)
	}

	router := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const worker, dispatched = "restricted:p1", "dispatched:p1"
	trigger := &Trigger{ID: "t1", Source: larkSource, Thread: thread, Status: "delivered",
		LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}}
	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{trigger}
	sp.routerTurn = &routerTurn{Pane: router, Triggers: []string{trigger.ID}}
	sp.st.Workers["restricted"] = &Worker{Name: "restricted", PaneID: worker, Thread: thread, ConvTrigger: trigger.ID}
	sp.st.Workers["dispatched"] = &Worker{Name: "dispatched", PaneID: dispatched, Thread: mainThread, LarkRequestTrigger: trigger.ID}
	delivery, deliverable := sp.larkDeliveryLocked(trigger)
	sp.mu.Unlock()
	if !deliverable || delivery.mode != larkRestricted {
		t.Fatalf("test requires a deliverable restricted request, got %+v (deliverable %t)", delivery, deliverable)
	}

	for _, action := range []struct {
		name string
		args []string
	}{
		{"edit_message", []string{"chat=31", "message_id=90", "text=edited"}},
		{"send_message", []string{"chat=31", "text=hello"}},
		{"send_images", []string{"chat=31", "paths=/mock/image.png"}},
		{"send_files", []string{"chat=31", "paths=/mock/file.zip"}},
		{"reply_doc_comment", []string{"account=feishu:12", "token=T", "feed_id=1", "comment=c", "text=reply"}},
	} {
		t.Run(action.name, func(t *testing.T) {
			base := []string{"do", larkxID, action.name}
			for _, arg := range action.args {
				base = append(base, "--arg", arg)
			}
			for _, pane := range []string{router, worker, dispatched} {
				t.Setenv("HERDR_PANE_ID", pane)
				for _, call := range [][]string{base, append(base, "--arg", "ai_footer=false")} {
					if err := cliExt(call); err == nil || !strings.Contains(err.Error(), "外部会话") {
						t.Fatalf("restricted pane %q: %v", pane, err)
					}
				}
			}
			select {
			case call := <-calls:
				t.Fatalf("restricted action reached the extension: %+v", call)
			default:
			}

			t.Setenv("HERDR_PANE_ID", "")
			if err := cliExt(append(base, "--arg", "ai_footer=false")); err != nil {
				t.Fatal(err)
			}
			select {
			case call := <-calls:
				if call.Name != action.name || call.Args["ai_footer"] != false || call.RequestID == "" {
					t.Fatalf("unexpected authorized action: %+v", call)
				}
			default:
				t.Fatal("authorized action did not reach the extension")
			}
		})
	}

	t.Run("owner Feishu turn", func(t *testing.T) {
		sp.mu.Lock()
		trigger.LarkRequest = &larkRequest{Actor: larkOwner}
		sp.mu.Unlock()
		t.Setenv("HERDR_PANE_ID", router)
		if err := cliExt([]string{"do", larkxID, "edit_message", "--arg", "chat=31", "--arg",
			"message_id=90", "--arg", "text=edited", "--arg", "ai_footer=false"}); err != nil {
			t.Fatal(err)
		}
		select {
		case call := <-calls:
			if call.Name != "edit_message" || call.Args["ai_footer"] != false {
				t.Fatalf("unexpected owner action: %+v", call)
			}
		default:
			t.Fatal("owner action did not reach the extension")
		}
	})
}

func TestLarkSearchUsersAndAddChatMembersPermissions(t *testing.T) {
	sp, h, _ := newExtActionCLITest(t)
	m := loadBuiltinLarkxManifest(t, h)
	now := time.Now()

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_own", Ext: larkxID, Chat: "chat_own", Kind: chatGroup,
		On: true, Handler: handlerAgent, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_other", Ext: larkxID, Chat: "chat_other", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1,
		Handler: handlerAgent, LastAt: now,
	})

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	calls := make(chan extproto.ActionsDo, 32)
	hubPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	extPeer := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var call extproto.ActionsDo
		if err := json.Unmarshal(raw, &call); err != nil {
			return nil, err
		}
		calls <- call
		return extproto.ActionResult{Text: "ok"}, nil
	}, nil)
	go hubPeer.Serve(t.Context())
	go extPeer.Serve(t.Context())

	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.runs[larkxID] = &extRun{h: h, man: m, peer: hubPeer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	sp.s.extRoutes(mux)

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_owner", Source: larkSource, Thread: "ext:larkx:chat_own", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_aiq", Source: larkSource, Thread: "ext:larkx:chat_other", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true}},
		{ID: "t_allowed", Source: larkSource, Thread: "ext:larkx:chat_other", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, Grant: 2, PublicEpoch: 1}},
	}
	wOwner := &Worker{Name: "owner-wk", PaneID: "owner-wk:p1", Thread: "ext:larkx:chat_own", Conv: "larkx:chat_own", ConvTrigger: "t_owner", InstanceID: uuid.NewString()}
	wAiq := &Worker{Name: "aiq-wk", PaneID: "aiq-wk:p1", Thread: "ext:larkx:chat_other", Conv: "larkx:chat_other", ConvTrigger: "t_aiq", Restricted: true, InstanceID: uuid.NewString()}
	wAllowed := &Worker{Name: "allowed-wk", PaneID: "allowed-wk:p1", Thread: "ext:larkx:chat_other", Conv: "larkx:chat_other", ConvTrigger: "t_allowed", InstanceID: uuid.NewString()}
	for _, w := range []*Worker{wOwner, wAiq, wAllowed} {
		sp.st.Workers[w.Name] = w
	}
	sp.mu.Unlock()

	tokRouter := issueRouterTokenForTest(t, sp)
	tokOwner := issueWorkerTokenForTest(t, sp, wOwner)
	tokAiq := issueWorkerTokenForTest(t, sp, wAiq)
	tokAllowed := issueWorkerTokenForTest(t, sp, wAllowed)

	doAction := func(tok, action string, args map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"action": action, "args": args})
		req := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do", strings.NewReader(string(payload)))
		if tok == "" {
			tok = sp.s.token
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	drainCall := func() *extproto.ActionsDo {
		select {
		case c := <-calls:
			return &c
		default:
			return nil
		}
	}

	// 1. Owner (master & dedicated owner worker): search_users and same-chat add_chat_members succeed;
	//    owner worker stays scoped to its own chat for add_chat_members.
	if rec := doAction("", "search_users", map[string]any{"query": "张三"}); rec.Code != http.StatusOK || drainCall() == nil {
		t.Fatalf("master search_users failed: %d %s", rec.Code, rec.Body)
	}
	if rec := doAction("", "add_chat_members", map[string]any{"chat": "chat_other", "users": "1001"}); rec.Code != http.StatusOK || drainCall() == nil {
		t.Fatalf("master add_chat_members failed: %d %s", rec.Code, rec.Body)
	}
	if rec := doAction(tokOwner, "search_users", map[string]any{"query": "李四"}); rec.Code != http.StatusOK || drainCall() == nil {
		t.Fatalf("owner-wk search_users failed: %d %s", rec.Code, rec.Body)
	}
	if rec := doAction(tokOwner, "add_chat_members", map[string]any{"chat": "chat_own", "users": "1002"}); rec.Code != http.StatusOK || drainCall() == nil {
		t.Fatalf("owner-wk own-chat add_chat_members failed: %d %s", rec.Code, rec.Body)
	}
	if rec := doAction(tokOwner, "add_chat_members", map[string]any{"chat": "chat_other", "users": "1002"}); rec.Code != http.StatusForbidden || drainCall() != nil {
		t.Fatalf("owner-wk cross-chat add_chat_members = %d %s, want 403", rec.Code, rec.Body)
	}

	// 2. Non-owner /aiq & allowed workers and /aiq Router: search_users 403, add_chat_members rejected with 0 calls.
	for _, tc := range []struct {
		label, tok string
	}{
		{"aiq-wk", tokAiq},
		{"allowed-wk", tokAllowed},
	} {
		if rec := doAction(tc.tok, "search_users", map[string]any{"query": "全员"}); rec.Code != http.StatusForbidden {
			t.Fatalf("%s search_users = %d %s, want 403", tc.label, rec.Code, rec.Body)
		}
		if rec := doAction(tc.tok, "add_chat_members", map[string]any{"chat": "chat_other", "users": "1003"}); rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
			t.Fatalf("%s add_chat_members = %d %s, want 400 or 403", tc.label, rec.Code, rec.Body)
		}
		if c := drainCall(); c != nil {
			t.Fatalf("%s leaked call to extension: %+v", tc.label, c)
		}
	}
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: "router:p1", Triggers: []string{"t_aiq"}}
	sp.mu.Unlock()
	if rec := doAction(tokRouter, "search_users", map[string]any{"query": "同事"}); rec.Code != http.StatusForbidden {
		t.Fatalf("router(/aiq) search_users = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction(tokRouter, "add_chat_members", map[string]any{"chat": "chat_other", "users": "1004"}); rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
		t.Fatalf("router(/aiq) add_chat_members = %d %s, want 400 or 403", rec.Code, rec.Body)
	}
	if c := drainCall(); c != nil {
		t.Fatalf("router(/aiq) leaked call to extension: %+v", c)
	}

	// 3. NoWrites=true blocks add_chat_members while search_users (readonly) still works.
	h.mu.Lock()
	s := h.sets[larkxID]
	s.NoWrites = true
	h.sets[larkxID] = s
	h.mu.Unlock()
	if rec := doAction(tokOwner, "add_chat_members", map[string]any{"chat": "chat_own", "users": "1005"}); rec.Code != http.StatusBadRequest || drainCall() != nil {
		t.Fatalf("owner-wk add_chat_members with NoWrites = %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := doAction(tokOwner, "search_users", map[string]any{"query": "只读"}); rec.Code != http.StatusOK || drainCall() == nil {
		t.Fatalf("owner-wk search_users with NoWrites = %d %s, want 200", rec.Code, rec.Body)
	}
}
