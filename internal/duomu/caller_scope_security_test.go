package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

func issueWorkerTokenForTest(t *testing.T, sp *Super, w *Worker) string {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	tok, err := sp.issueWorkerCallerTokenLocked(w)
	if err != nil {
		t.Fatalf("issueWorkerCallerTokenLocked(%s): %v", w.Name, err)
	}
	return tok
}

func issueRouterTokenForTest(t *testing.T, sp *Super) string {
	t.Helper()
	return launchRouterTokenForTest(t, sp, sp.routerOn())
}

func launchRouterTokenForTest(t *testing.T, sp *Super, machine string) string {
	t.Helper()
	return bindRouterTokenForTest(t, sp, machine, liveAgent{Pane: join("router-pane", machine), WorkspaceID: join("router-workspace", machine), Kind: "codex"})
}

func bindRouterTokenForTest(t *testing.T, sp *Super, machine string, a liveAgent) string {
	t.Helper()
	sp.mu.Lock()
	id, tok, err := sp.issueRouterCallerTokenWithIDLocked(machine)
	if a.Session == "" {
		a.Session = id
	}
	launch := sp.routerLaunchLocked()
	launch.Machine = machine
	if err == nil {
		err = sp.commitRouterCallerLaunchLocked(&launch, id, a.Pane, a.WorkspaceID)
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	confirmRouterForTest(sp, a)
	return tok
}

func confirmRouterForTest(sp *Super, a liveAgent) {
	id := sp.routerCacheIdentity()
	sp.recordRouterLive(id, map[string]liveAgent{routerName: a}, map[string]bool{id.machine: true}, map[string]time.Time{id.machine: time.Now()})
}

func TestExtActionScopeHardeningMatrix(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp, h, f, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MActionsDo:
			var req extproto.ActionsDo
			_ = json.Unmarshal(raw, &req)
			switch req.Name {
			case "read_topic":
				mid, _ := req.Args["message_id"].(string)
				tid, _ := req.Args["thread_id"].(string)
				switch {
				case mid == "root_1" || tid == "th_1":
					item, _ := json.Marshal(map[string]any{
						"messages": []map[string]any{
							{"id": "root_1", "root_id": "root_1", "thread_id": "th_1", "text": "话题一根帖"},
							{"id": "m_t1_1", "root_id": "root_1", "thread_id": "th_1", "text": "话题一回复"},
						},
					})
					return extproto.ActionResult{Text: "ok", Items: []json.RawMessage{item}}, nil
				case mid == "root_2" || tid == "th_2":
					item, _ := json.Marshal(map[string]any{
						"messages": []map[string]any{
							{"id": "root_2", "root_id": "root_2", "thread_id": "th_2", "text": "话题二机密根帖"},
						},
					})
					return extproto.ActionResult{Text: "ok", Items: []json.RawMessage{item}}, nil
				}
			case "read_message":
				mid, _ := req.Args["message_id"].(string)
				switch mid {
				case "m_t1_1", "root_1":
					item, _ := json.Marshal(map[string]any{"id": mid, "root_id": "root_1", "thread_id": "th_1", "text": "话题一消息"})
					return extproto.ActionResult{Text: "话题一消息", Items: []json.RawMessage{item}}, nil
				case "m_t2_live":
					item, _ := json.Marshal(map[string]any{"id": mid, "root_id": "root_2", "thread_id": "th_2", "text": "话题二机密正文"})
					return extproto.ActionResult{Text: "话题二机密正文", Items: []json.RawMessage{item}}, nil
				case "m_main_chat":
					item, _ := json.Marshal(map[string]any{"id": mid, "text": "普通群主时间线消息"})
					return extproto.ActionResult{Text: "普通群主时间线消息", Items: []json.RawMessage{item}}, nil
				}
			}
			return extproto.ActionResult{Text: "ok"}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			_ = json.Unmarshal(raw, &req)
			if req.Action == "read_message" {
				switch req.MessageID {
				case "m_t1_1", "root_1":
					return extproto.InboxLarkActionResult{Messages: []extproto.Message{
						{ID: req.MessageID, ChatID: req.ChatID, Text: "话题一消息", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_1"}},
					}}, nil
				case "m_t2_live":
					return extproto.InboxLarkActionResult{Messages: []extproto.Message{
						{ID: req.MessageID, ChatID: req.ChatID, Text: "话题二机密正文", LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_2"}},
					}}, nil
				case "m_main_chat":
					return extproto.InboxLarkActionResult{Messages: []extproto.Message{
						{ID: req.MessageID, ChatID: req.ChatID, Text: "普通群主时间线消息"},
					}}, nil
				}
			}
		case extproto.MInboxRecent:
			return extproto.InboxRecentResult{}, nil
		}
		return extproto.ActionResult{Text: "ok"}, nil
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_pub", Ext: larkxID, Chat: "chat_example_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_tg", Ext: larkxID, Chat: "chat_example_tg", Name: "公开话题群", Kind: chatGroup,
		TopicGroup: true, On: true, Anyone: true, LarkPublicEpoch: 1, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_priv", Ext: larkxID, Chat: "chat_example_priv", Name: "私人会话", Kind: "dm",
		On: true, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:doc_example_1", Ext: larkxID, Chat: "doc_example_1", Name: "公开文档", Kind: "doc",
		Doc: &extproto.LarkDocSource{Account: "acc1", Token: "doc_tok_1", FeedID: "feed_1"},
		On:  true, Anyone: true, LarkPublicEpoch: 1, LastAt: now,
	})
	// Cache root_1 <-> th_1 mapping locally; leave th_2 and m_t2_live uncached to prove live post/pre-checks work!
	if _, err := putInboxMsg(sp.db, InboxMsg{
		ID: "root_1", Conv: "larkx:chat_example_pub", At: now.Add(-10 * time.Minute),
		SenderName: "同事甲", Text: "话题一根帖", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := putInboxMsg(sp.db, InboxMsg{
		ID: "m_t2_cached", Conv: "larkx:chat_example_pub", At: now.Add(-8 * time.Minute),
		SenderName: "同事乙", Text: "话题二本地缓存消息", LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_2"},
	}); err != nil {
		t.Fatal(err)
	}

	d, err := h.newDraft("larkx:chat_example_priv", "Duomu")
	if err != nil {
		t.Fatal(err)
	}
	h.completeDraft(d.ID, "私密草稿正文", "")

	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const (
		mainWorkerPane       = "main-wk:p1"
		ownerWorkerPane      = "owner-wk:p1"
		ownerTopicWorkerPane = "owner-topic-wk:p1"
		restConvPane         = "rest-conv:p1"
		restTopicPane        = "rest-topic:p1"
		restTGTopicPane      = "rest-tg-topic:p1"
		allowedConvPane      = "allowed-conv:p1"
		endedExtPane         = "ended-ext:p1"
		docWorkerPane        = "doc-wk:p1"
	)

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_main", Source: "chat", Thread: mainThread, At: now, Status: "delivered",
			Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerPane}}},
		{ID: "t_owner", Source: larkSource, Thread: "ext:larkx:chat_example_priv", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_owner_topic1", Source: larkSource, Thread: "ext:larkx:chat_example_pub#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_rest_conv", Source: larkSource, Thread: "ext:larkx:chat_example_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_rest_topic", Source: larkSource, Thread: "ext:larkx:chat_example_pub#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_rest_tg", Source: larkSource, Thread: "ext:larkx:chat_example_tg#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_allowed", Source: larkSource, Thread: "ext:larkx:chat_example_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, Grant: 2, PublicEpoch: 1}},
		{ID: "t_doc", Source: larkSource, Thread: "ext:larkx:doc_example_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
	}
	wMain := &Worker{Name: "main-wk", PaneID: mainWorkerPane, Thread: mainThread, InstanceID: uuid.NewString()}
	wOwner := &Worker{Name: "owner-wk", PaneID: ownerWorkerPane, Thread: "ext:larkx:chat_example_priv", Conv: "larkx:chat_example_priv", ConvTrigger: "t_owner", InstanceID: uuid.NewString()}
	wOwnerTopic := &Worker{Name: "owner-topic-wk", PaneID: ownerTopicWorkerPane, Thread: "ext:larkx:chat_example_pub#root_1", Conv: "larkx:chat_example_pub#root_1", ConvTrigger: "t_owner_topic1", InstanceID: uuid.NewString()}
	wRestConv := &Worker{Name: "rest-conv", PaneID: restConvPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_rest_conv", Restricted: true, InstanceID: uuid.NewString()}
	wRestTopic := &Worker{Name: "rest-topic", PaneID: restTopicPane, Thread: "ext:larkx:chat_example_pub#root_1", Conv: "larkx:chat_example_pub#root_1", ConvTrigger: "t_rest_topic", Restricted: true, InstanceID: uuid.NewString()}
	wRestTGTopic := &Worker{Name: "rest-tg-topic", PaneID: restTGTopicPane, Thread: "ext:larkx:chat_example_tg#root_1", Conv: "larkx:chat_example_tg#root_1", ConvTrigger: "t_rest_tg", Restricted: true, InstanceID: uuid.NewString()}
	wAllowed := &Worker{Name: "allowed-conv", PaneID: allowedConvPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_allowed", InstanceID: uuid.NewString()}
	wEnded := &Worker{Name: "ended-ext", PaneID: endedExtPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_rest_conv", Restricted: true, Ended: true, InstanceID: uuid.NewString()}
	wDoc := &Worker{Name: "doc-wk", PaneID: docWorkerPane, Thread: "ext:larkx:doc_example_1", Conv: "larkx:doc_example_1", ConvTrigger: "t_doc", Restricted: true, InstanceID: uuid.NewString()}
	for _, w := range []*Worker{wMain, wOwner, wOwnerTopic, wRestConv, wRestTopic, wRestTGTopic, wAllowed, wEnded, wDoc} {
		sp.st.Workers[w.Name] = w
	}
	sp.mu.Unlock()

	tokRouter := issueRouterTokenForTest(t, sp)
	tokMain := issueWorkerTokenForTest(t, sp, wMain)
	tokOwner := issueWorkerTokenForTest(t, sp, wOwner)
	tokOwnerTopic := issueWorkerTokenForTest(t, sp, wOwnerTopic)
	tokRestConv := issueWorkerTokenForTest(t, sp, wRestConv)
	tokRestTopic := issueWorkerTokenForTest(t, sp, wRestTopic)
	tokRestTG := issueWorkerTokenForTest(t, sp, wRestTGTopic)
	tokAllowed := issueWorkerTokenForTest(t, sp, wAllowed)
	tokEnded := issueWorkerTokenForTest(t, sp, wEnded)
	tokDoc := issueWorkerTokenForTest(t, sp, wDoc)

	code, _ := sp.s.auths.newCode("machine")
	_, machineTok, err := sp.s.auths.redeem(code, "machine", "node-1", "linux")
	if err != nil {
		t.Fatal(err)
	}

	doAction := func(token, pane string, useHeaderOnly bool, action string, args map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"action": action, "args": args})
		path := "/api/super/ext/larkx/do"
		if pane != "" && !useHeaderOnly {
			path += "?pane=" + pane
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(payload)))
		if token == "" {
			token = sp.s.token
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if pane != "" && useHeaderOnly {
			req.Header.Set(watchPaneHeader, pane)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	type expectation struct {
		action string
		args   map[string]any
		want   int
	}

	// 1. Restricted conv-wide worker using its bound wct.* credential: even with empty or spoofed pane,
	//    cross-chat & directory/search/draft reads -> 403; own-chat reads -> 200.
	for _, pane := range []string{"", routerPane, mainWorkerPane, restConvPane} {
		for _, tc := range []expectation{
			{"list_chats", map[string]any{}, http.StatusForbidden},
			{"search_messages", map[string]any{"query": "secret"}, http.StatusForbidden},
			{"search_users", map[string]any{"query": "colleague"}, http.StatusForbidden},
			{"add_chat_members", map[string]any{"chat": "chat_example_pub", "users": "1001"}, http.StatusBadRequest},
			{"add_chat_members", map[string]any{"chat": "chat_example_priv", "users": "1001"}, http.StatusBadRequest},
			{"get_draft", map[string]any{"id": d.ID}, http.StatusForbidden},
			{"read_messages", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
			{"read_message", map[string]any{"chat": "chat_example_priv", "message_id": "1"}, http.StatusForbidden},
			{"read_topic", map[string]any{"chat": "chat_example_priv", "message_id": "1"}, http.StatusForbidden},
			{"get_chat", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
			{"list_chat_members", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
			{"message_readers", map[string]any{"chat": "chat_example_priv", "message_id": "1"}, http.StatusForbidden},
			{"draft_message", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
			{"read_doc_comments", map[string]any{"account": "acc1", "token": "doc_tok_1", "feed_id": "feed_1"}, http.StatusForbidden},
			{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "m_t1_1"}, http.StatusOK},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "root_1"}, http.StatusOK},
			{"get_chat", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
			{"list_chat_members", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
			{"get_personal_tone", map[string]any{}, http.StatusOK},
		} {
			rec := doAction(tokRestConv, pane, true, tc.action, tc.args)
			if rec.Code != tc.want {
				t.Errorf("rest-conv (pane=%q) %s %v = %d %s, want %d", pane, tc.action, tc.args, rec.Code, rec.Body, tc.want)
			}
		}
	}

	// 2. Normal-group topic-locked restricted worker AND owner-triggered topic worker (P0-3):
	//    BOTH enforce unified topic boundaries across read_messages, read_topic (root & native thread_id),
	//    read_message (cached & uncached live), and message_readers (cached & uncached live).
	for _, actor := range []struct {
		label, tok string
		owner      bool
	}{
		{"rest-topic", tokRestTopic, false},
		{"owner-topic-wk", tokOwnerTopic, true},
	} {
		cases := []expectation{
			{"list_chats", map[string]any{}, http.StatusForbidden},
			{"search_messages", map[string]any{"query": "secret"}, http.StatusForbidden},
			{"get_draft", map[string]any{"id": d.ID}, http.StatusForbidden},
			{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusForbidden},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "root_2"}, http.StatusForbidden},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "thread_id": "th_2"}, http.StatusForbidden},
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "m_t2_cached"}, http.StatusForbidden},
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "m_t2_live"}, http.StatusForbidden},
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "m_main_chat"}, http.StatusForbidden},
			{"message_readers", map[string]any{"chat": "chat_example_pub", "message_id": "m_t2_cached"}, http.StatusForbidden},
			{"message_readers", map[string]any{"chat": "chat_example_pub", "message_id": "m_t2_live"}, http.StatusForbidden},
			{"message_readers", map[string]any{"chat": "chat_example_pub", "message_id": "m_main_chat"}, http.StatusForbidden},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "root_1"}, http.StatusOK},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "thread_id": "th_1"}, http.StatusOK},
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "m_t1_1"}, http.StatusOK},
			{"message_readers", map[string]any{"chat": "chat_example_pub", "message_id": "m_t1_1"}, http.StatusOK},
		}
		if actor.owner {
			cases = append(cases,
				expectation{"search_users", map[string]any{"query": "colleague"}, http.StatusOK},
				expectation{"add_chat_members", map[string]any{"chat": "chat_example_pub", "users": "1001"}, http.StatusOK},
				expectation{"add_chat_members", map[string]any{"chat": "chat_example_priv", "users": "1001"}, http.StatusForbidden},
			)
		} else {
			cases = append(cases,
				expectation{"search_users", map[string]any{"query": "colleague"}, http.StatusForbidden},
				expectation{"add_chat_members", map[string]any{"chat": "chat_example_pub", "users": "1001"}, http.StatusBadRequest},
				expectation{"add_chat_members", map[string]any{"chat": "chat_example_priv", "users": "1001"}, http.StatusBadRequest},
			)
		}
		for _, tc := range cases {
			rec := doAction(actor.tok, "", false, tc.action, tc.args)
			if rec.Code != tc.want {
				t.Errorf("%s %s %v = %d %s, want %d", actor.label, tc.action, tc.args, rec.Code, rec.Body, tc.want)
			}
		}
	}

	// 3. Topic-group topic worker: preserves authorized same-group timeline (read_messages on chat_example_tg),
	//    blocks cross-chat reads and cross-topic read_topic/read_message/message_readers.
	if rec := doAction(tokRestTG, "", false, "read_messages", map[string]any{"chat": "chat_example_tg"}); rec.Code != http.StatusOK {
		t.Errorf("rest-tg-topic own read_messages = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := doAction(tokRestTG, "", false, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
		t.Errorf("rest-tg-topic cross read_messages = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction(tokRestTG, "", false, "read_topic", map[string]any{"chat": "chat_example_tg", "thread_id": "th_2"}); rec.Code != http.StatusForbidden {
		t.Errorf("rest-tg-topic cross-topic read_topic = %d %s, want 403", rec.Code, rec.Body)
	}

	// 4. Allowed non-owner worker (mode=allowed): still blocked from cross-chat reads & list_chats/search/get_draft.
	for _, tc := range []expectation{
		{"list_chats", map[string]any{}, http.StatusForbidden},
		{"search_messages", map[string]any{"query": "secret"}, http.StatusForbidden},
		{"get_draft", map[string]any{"id": d.ID}, http.StatusForbidden},
		{"read_messages", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
		{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
	} {
		rec := doAction(tokAllowed, "", false, tc.action, tc.args)
		if rec.Code != tc.want {
			t.Errorf("allowed-conv %s = %d %s, want %d", tc.action, rec.Code, rec.Body, tc.want)
		}
	}

	// 5. Owner conv-wide external worker: scoped to own conv (chat_example_priv), blocked from list_chats/cross-conv.
	if rec := doAction(tokOwner, "", false, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusOK {
		t.Errorf("owner-wk own conv read_messages = %d %s, want 200", rec.Code, rec.Body)
	}
	for _, tc := range []expectation{
		{"list_chats", map[string]any{}, http.StatusForbidden},
		{"search_messages", map[string]any{"query": "hello"}, http.StatusForbidden},
		{"get_draft", map[string]any{"id": d.ID}, http.StatusForbidden},
		{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusForbidden},
	} {
		rec := doAction(tokOwner, "", false, tc.action, tc.args)
		if rec.Code != tc.want {
			t.Errorf("owner-wk %s = %d %s, want %d", tc.action, rec.Code, rec.Body, tc.want)
		}
	}

	// 6. Doc worker: allowed own doc, refused other doc & chat reads.
	if rec := doAction(tokDoc, "", false, "read_doc_comments", map[string]any{"account": "acc1", "token": "doc_tok_1", "feed_id": "feed_1"}); rec.Code != http.StatusOK {
		t.Errorf("doc-wk own doc = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := doAction(tokDoc, "", false, "read_doc_comments", map[string]any{"account": "acc1", "token": "other_doc", "feed_id": "feed_2"}); rec.Code != http.StatusForbidden {
		t.Errorf("doc-wk other doc = %d %s, want 403", rec.Code, rec.Body)
	}

	// 7. Router serving a restricted Feishu turn using bound rct.* token: even with empty/forged pane,
	//    blocked from cross-chat reads, allowed own chat.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_rest_conv"}}
	sp.mu.Unlock()
	for _, spoofPane := range []string{"", mainWorkerPane, routerPane} {
		if rec := doAction(tokRouter, spoofPane, true, "list_chats", map[string]any{}); rec.Code != http.StatusForbidden {
			t.Errorf("restricted Router (pane=%q) list_chats = %d %s, want 403", spoofPane, rec.Code, rec.Body)
		}
		if rec := doAction(tokRouter, spoofPane, true, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
			t.Errorf("restricted Router (pane=%q) cross-chat read_messages = %d %s, want 403", spoofPane, rec.Code, rec.Body)
		}
		if rec := doAction(tokRouter, spoofPane, true, "read_messages", map[string]any{"chat": "chat_example_pub"}); rec.Code != http.StatusOK {
			t.Errorf("restricted Router (pane=%q) own-chat read_messages = %d %s, want 200", spoofPane, rec.Code, rec.Body)
		}
	}

	// 8. Legitimate owner callers: local operator (master token), main-chat Router (rct.*),
	//    owner-Feishu Router (rct.*), and ordinary main-chat worker (wct.*) all allowed.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_main"}}
	sp.mu.Unlock()
	for _, caller := range []struct{ label, tok, pane string }{
		{"human-master", sp.s.token, ""},
		{"router-main", tokRouter, ""},
		{"main-wk", tokMain, ""},
	} {
		for _, tc := range []expectation{
			{"list_chats", map[string]any{}, http.StatusOK},
			{"search_messages", map[string]any{"query": "hello"}, http.StatusOK},
			{"get_draft", map[string]any{"id": d.ID}, http.StatusOK},
			{"read_messages", map[string]any{"chat": "chat_example_priv"}, http.StatusOK},
		} {
			rec := doAction(caller.tok, caller.pane, false, tc.action, tc.args)
			if rec.Code != tc.want {
				t.Errorf("trusted %s %s = %d %s, want %d", caller.label, tc.action, rec.Code, rec.Body, tc.want)
			}
		}
	}
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_owner"}}
	sp.mu.Unlock()
	if rec := doAction(tokRouter, "", false, "list_chats", map[string]any{}); rec.Code != http.StatusOK {
		t.Errorf("owner-Feishu Router list_chats = %d %s, want 200", rec.Code, rec.Body)
	}

	// 9. Ended worker bound token, unbound/unknown-pane paired machine token -> 403; tampered bound token -> 401.
	if rec := doAction(tokEnded, "", false, "read_messages", map[string]any{"chat": "chat_example_pub"}); rec.Code != http.StatusForbidden {
		t.Errorf("ended-ext bound token read_messages = %d %s, want 403", rec.Code, rec.Body)
	}
	for _, machinePane := range []string{"", "unknown:p99"} {
		if rec := doAction(machineTok, machinePane, true, "list_chats", map[string]any{}); rec.Code != http.StatusForbidden {
			t.Errorf("machine (pane=%q) list_chats = %d %s, want 403", machinePane, rec.Code, rec.Body)
		}
		if rec := doAction(machineTok, machinePane, true, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
			t.Errorf("machine (pane=%q) read_messages = %d %s, want 403", machinePane, rec.Code, rec.Body)
		}
	}
	if rec := doAction(tokRestConv+"tampered", "", false, "read_messages", map[string]any{"chat": "chat_example_pub"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("tampered wct.* token = %d %s, want 401", rec.Code, rec.Body)
	}
}

func TestSuperShowScopeHardeningMatrix(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp, h, f, _, call := newContextAPITestEnv(t, nil)
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_pub", Ext: larkxID, Chat: "chat_example_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 2, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_priv", Ext: larkxID, Chat: "chat_example_priv", Name: "私人会话", Kind: "dm",
		On: true, LastAt: now,
	})

	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const (
		mainWorkerPane       = "main-wk:p1"
		ownerWorkerPane      = "owner-wk:p1"
		ownerTopicWorkerPane = "owner-topic-wk:p1"
		restWorkerPane       = "rest-wk:p1"
		dispatchedRestPane   = "disp-rest:p1"
		endedExtWorkerPane   = "ended-wk:p1"
	)

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_main", Source: "chat", Thread: mainThread, Text: "主聊私人消息", At: now, Status: "delivered",
			Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerPane}}},
		{ID: "t_priv", Source: larkSource, Thread: "ext:larkx:chat_example_priv", Text: "私人飞书会话内容", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
		{ID: "t_owner_t1", Source: larkSource, Thread: "ext:larkx:chat_example_pub#root_1", Text: "公开群话题一本人的请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner, PublicEpoch: 2}},
		{ID: "t_owner_t2", Source: larkSource, Thread: "ext:larkx:chat_example_pub#root_2", Text: "公开群话题二本人的其他请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner, PublicEpoch: 2}},
		{ID: "t_pub_own", Source: larkSource, Thread: "ext:larkx:chat_example_pub", Text: "公开群当前请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 2},
			Deliveries:  map[string]deliveryAttempt{"rest-wk": {Pane: restWorkerPane}}},
		{ID: "t_pub_sibling", Source: larkSource, Thread: "ext:larkx:chat_example_pub", Text: "公开群同线程普通请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 2}},
		{ID: "t_pub_owner", Source: larkSource, Thread: "ext:larkx:chat_example_pub", Text: "公开群里的本人机密请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner, PublicEpoch: 2}},
		{ID: "t_pub_old_epoch", Source: larkSource, Thread: "ext:larkx:chat_example_pub", Text: "上一公开周期历史请求", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_disp_brief", Source: "system", Thread: mainThread, Text: "派给受限worker的任务说明", At: now, Status: "delivered",
			LarkRequestTrigger: "t_pub_own",
			Deliveries:         map[string]deliveryAttempt{"disp-rest": {Pane: dispatchedRestPane}}},
	}
	sp.st.Threads[mainThread] = &Thread{ID: mainThread, Triggers: []string{"t_main"}}
	sp.st.Threads["ext:larkx:chat_example_pub"] = &Thread{ID: "ext:larkx:chat_example_pub", Triggers: []string{"t_pub_own", "t_pub_sibling", "t_pub_owner", "t_pub_old_epoch"}, Subscribers: []string{"rest-wk"}}
	sp.st.Threads["ext:larkx:chat_example_pub#root_1"] = &Thread{ID: "ext:larkx:chat_example_pub#root_1", Triggers: []string{"t_owner_t1"}, Subscribers: []string{"owner-topic-wk"}}
	sp.st.Threads["ext:larkx:chat_example_pub#root_2"] = &Thread{ID: "ext:larkx:chat_example_pub#root_2", Triggers: []string{"t_owner_t2"}}
	sp.st.Threads["ext:larkx:chat_example_priv"] = &Thread{ID: "ext:larkx:chat_example_priv", Triggers: []string{"t_priv"}, Subscribers: []string{"owner-wk"}}

	wMain := &Worker{Name: "main-wk", PaneID: mainWorkerPane, Thread: mainThread, InstanceID: uuid.NewString()}
	wOwner := &Worker{Name: "owner-wk", PaneID: ownerWorkerPane, Thread: "ext:larkx:chat_example_priv", Conv: "larkx:chat_example_priv", ConvTrigger: "t_priv", InstanceID: uuid.NewString()}
	wOwnerTopic := &Worker{Name: "owner-topic-wk", PaneID: ownerTopicWorkerPane, Thread: "ext:larkx:chat_example_pub#root_1", Conv: "larkx:chat_example_pub#root_1", ConvTrigger: "t_owner_t1", InstanceID: uuid.NewString()}
	wRest := &Worker{Name: "rest-wk", PaneID: restWorkerPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_pub_own", Restricted: true, InstanceID: uuid.NewString()}
	wDisp := &Worker{Name: "disp-rest", PaneID: dispatchedRestPane, Thread: mainThread, LarkRequestTrigger: "t_pub_own", Restricted: true, InstanceID: uuid.NewString()}
	wEnded := &Worker{Name: "ended-wk", PaneID: endedExtWorkerPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_pub_own", Restricted: true, Ended: true, InstanceID: uuid.NewString()}
	for _, w := range []*Worker{wMain, wOwner, wOwnerTopic, wRest, wDisp, wEnded} {
		sp.st.Workers[w.Name] = w
	}
	sp.mu.Unlock()

	tokRouter := issueRouterTokenForTest(t, sp)
	tokMain := issueWorkerTokenForTest(t, sp, wMain)
	tokOwner := issueWorkerTokenForTest(t, sp, wOwner)
	tokOwnerTopic := issueWorkerTokenForTest(t, sp, wOwnerTopic)
	tokRest := issueWorkerTokenForTest(t, sp, wRest)
	tokDisp := issueWorkerTokenForTest(t, sp, wDisp)
	tokEnded := issueWorkerTokenForTest(t, sp, wEnded)

	code, _ := sp.s.auths.newCode("machine")
	_, machineTok, err := sp.s.auths.redeem(code, "machine", "node-2", "linux")
	if err != nil {
		t.Fatal(err)
	}

	checkShow := func(label, token, pane, target string, wantCode int) {
		t.Helper()
		rec := call(http.MethodGet, "/api/super/show/"+target, token, pane)
		if rec.Code != wantCode {
			t.Errorf("%s show(%s) = %d %q, want %d", label, target, rec.Code, rec.Body.String(), wantCode)
		}
	}

	// 1. Restricted external worker with bound wct.* token (including empty/forged pane):
	//    can show own trigger & same-epoch non-owner sibling; blocked from owner trigger, old epoch, other conv, main chat, thread listing, worker detail.
	for _, spoofPane := range []string{"", routerPane, mainWorkerPane} {
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_pub_own", http.StatusOK)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_pub_sibling", http.StatusOK)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_pub_owner", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_pub_old_epoch", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_priv", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t_main", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "ext:larkx:chat_example_pub", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, mainThread, http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "main-wk", http.StatusForbidden)
		checkShow("rest-wk("+spoofPane+")", tokRest, spoofPane, "t999999", http.StatusForbidden)
	}

	// 2. Dispatched restricted worker on chat:main: bound wct.* token stays locked even if pane is omitted/forged.
	checkShow("disp-rest", tokDisp, "", "t_pub_own", http.StatusOK)
	checkShow("disp-rest", tokDisp, mainWorkerPane, "t_disp_brief", http.StatusOK)
	checkShow("disp-rest", tokDisp, "", "t_main", http.StatusForbidden)
	checkShow("disp-rest", tokDisp, routerPane, "t_priv", http.StatusForbidden)
	checkShow("disp-rest", tokDisp, "", mainThread, http.StatusForbidden)

	// 3. Router serving a restricted Feishu turn with bound rct.* token (even with empty/forged pane).
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_pub_own"}}
	sp.mu.Unlock()
	checkShow("router-restricted", tokRouter, "", "t_pub_own", http.StatusOK)
	checkShow("router-restricted", tokRouter, mainWorkerPane, "t_priv", http.StatusForbidden)
	checkShow("router-restricted", tokRouter, "", "t_main", http.StatusForbidden)
	checkShow("router-restricted", tokRouter, "", "main-wk", http.StatusForbidden)

	// 4. Owner-triggered topic worker (P0-3): allowed own topic trigger/thread, BLOCKED from other topic trigger in same parent group!
	checkShow("owner-topic-wk", tokOwnerTopic, "", "t_owner_t1", http.StatusOK)
	checkShow("owner-topic-wk", tokOwnerTopic, "", "ext:larkx:chat_example_pub#root_1", http.StatusOK)
	checkShow("owner-topic-wk", tokOwnerTopic, "", "t_owner_t2", http.StatusForbidden)
	checkShow("owner-topic-wk", tokOwnerTopic, "", "t_pub_own", http.StatusForbidden)
	checkShow("owner-topic-wk", tokOwnerTopic, "", "t_main", http.StatusForbidden)

	// 5. Owner conv-wide Feishu dedicated worker: allowed own conv trigger/thread/self, blocked from chat:main & other convs.
	checkShow("owner-wk", tokOwner, "", "t_priv", http.StatusOK)
	checkShow("owner-wk", tokOwner, "", "ext:larkx:chat_example_priv", http.StatusOK)
	checkShow("owner-wk", tokOwner, "", "owner-wk", http.StatusOK)
	checkShow("owner-wk", tokOwner, "", "t_main", http.StatusForbidden)
	checkShow("owner-wk", tokOwner, "", "t_pub_own", http.StatusForbidden)

	// 6. Legitimate main-chat callers (human master token, main-chat Router rct.*, ordinary main-chat worker wct.*, owner-Feishu Router rct.*).
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_main"}}
	sp.mu.Unlock()
	for _, tc := range []struct{ label, tok, pane string }{
		{"human", sp.s.token, ""},
		{"router-main", tokRouter, ""},
		{"main-wk", tokMain, ""},
	} {
		checkShow(tc.label, tc.tok, tc.pane, "t_main", http.StatusOK)
		checkShow(tc.label, tc.tok, tc.pane, "t_priv", http.StatusOK)
		checkShow(tc.label, tc.tok, tc.pane, mainThread, http.StatusOK)
		checkShow(tc.label, tc.tok, tc.pane, "main-wk", http.StatusOK)
		checkShow(tc.label, tc.tok, tc.pane, "t999999", http.StatusNotFound)
	}
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_priv"}}
	sp.mu.Unlock()
	checkShow("router-owner-lark", tokRouter, "", "t_priv", http.StatusOK)
	checkShow("router-owner-lark", tokRouter, "", "t_main", http.StatusOK)

	// 7. Ended external worker bound token and unbound/unknown-pane paired machine token -> 403.
	checkShow("ended-wk", tokEnded, "", "t_pub_own", http.StatusForbidden)
	checkShow("ended-wk-forged-pane", tokEnded, mainWorkerPane, "t_main", http.StatusForbidden)
	checkShow("unbound-machine", machineTok, "", "t_main", http.StatusForbidden)
	checkShow("unknown-pane-machine", machineTok, "unknown:p99", "t_priv", http.StatusForbidden)
}

func TestBoundWorkerProcessEnvAndReportV2Isolation(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp, h, _, mux, _ := newContextAPITestEnv(t, nil)
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_example_pub", Ext: larkxID, Chat: "chat_example_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 1, LastAt: now,
	})
	wExt := &Worker{
		Name: "ext-iso", PaneID: "ext-iso:p1", Thread: "ext:larkx:chat_example_pub",
		Conv: "larkx:chat_example_pub", Restricted: true, InstanceID: uuid.NewString(), CreatedAt: now,
	}
	wOther := &Worker{
		Name: "other-wk", PaneID: "other-wk:p1", Thread: mainThread,
		InstanceID: uuid.NewString(), CreatedAt: now,
	}
	sp.mu.Lock()
	sp.st.Workers[wExt.Name] = wExt
	sp.st.Workers[wOther.Name] = wOther
	sp.mu.Unlock()

	env, err := sp.workerProcessEnv(wExt, true)
	if err != nil {
		t.Fatalf("workerProcessEnv(ext): %v", err)
	}
	tok := env[callerTokenEnv]
	if !strings.HasPrefix(tok, workerCallerTokenPrefix+wExt.InstanceID+".") {
		t.Fatalf("unexpected DUOMU_CALLER_TOKEN = %q", tok)
	}
	if env[hubURLEnv] == "" {
		t.Fatal("expected DUOMU_HUB_URL to be populated for local worker")
	}
	if env["DUOMU_HOME"] == sp.dir || env["DUOMU_HOME"] == "" {
		t.Fatalf("restricted external worker must receive isolated DUOMU_HOME, got %q (hub dir %q)", env["DUOMU_HOME"], sp.dir)
	}
	if _, statErr := os.Stat(filepath.Join(env["DUOMU_HOME"], "token")); !os.IsNotExist(statErr) {
		t.Fatalf("isolated worker DUOMU_HOME must not contain master token file, statErr=%v", statErr)
	}

	// Verify cliTarget() prefers DUOMU_CALLER_TOKEN + DUOMU_HUB_URL without reading master token.
	t.Setenv("DUOMU_HOME", env["DUOMU_HOME"])
	t.Setenv("COLLIE_HOME", env["COLLIE_HOME"])
	t.Setenv(callerTokenEnv, tok)
	t.Setenv(hubURLEnv, env[hubURLEnv])
	gotBase, gotTok, err := cliTarget()
	if err != nil {
		t.Fatalf("cliTarget with DUOMU_CALLER_TOKEN: %v", err)
	}
	if gotTok != tok || gotBase != env[hubURLEnv] {
		t.Fatalf("cliTarget = (%q, %q), want (%q, %q)", gotBase, gotTok, env[hubURLEnv], tok)
	}

	// Verify superseded worker generation revokes old bound credential (fail-closed -> 403).
	sp.mu.Lock()
	sp.st.Workers[wExt.Name] = &Worker{
		Name: wExt.Name, PaneID: "ext-iso:p2", Thread: wExt.Thread, Conv: wExt.Conv,
		Restricted: true, InstanceID: uuid.NewString(), CreatedAt: now.Add(time.Second),
	}
	sp.mu.Unlock()
	req := httptest.NewRequest(http.MethodGet, "/api/super/context?conv=larkx:chat_example_pub", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("superseded worker token context = %d %s, want 403", rec.Code, rec.Body)
	}

	// Verify superReportV2 accepts matching worker wct.* token and rejects cross-instance wct.* token.
	otherEnv, err := sp.workerProcessEnv(wOther, true)
	if err != nil {
		t.Fatalf("workerProcessEnv(other): %v", err)
	}
	reportID := uuid.Must(uuid.NewV7()).String()
	body, _ := json.Marshal(map[string]string{
		"instance_id": wOther.InstanceID,
		"report_id":   reportID,
		"worker":      wOther.Name,
		"text":        "milestone done",
	})
	badRep := httptest.NewRequest(http.MethodPost, "/api/super/report/v2", strings.NewReader(string(body)))
	badRep.Header.Set("Authorization", "Bearer "+tok) // wExt's token trying to report as wOther
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badRep)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("cross-instance report/v2 = %d %s, want 403", badRec.Code, badRec.Body)
	}

	okRep := httptest.NewRequest(http.MethodPost, "/api/super/report/v2", strings.NewReader(string(body)))
	okRep.Header.Set("Authorization", "Bearer "+otherEnv[callerTokenEnv])
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okRep)
	if okRec.Code != http.StatusOK {
		t.Fatalf("matching bound token report/v2 = %d %s, want 200", okRec.Code, okRec.Body)
	}
}
