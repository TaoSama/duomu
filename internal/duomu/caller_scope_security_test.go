package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtActionScopeHardeningMatrix(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp, h, f, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MActionsDo:
			return extproto.ActionResult{Text: "ok"}, nil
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
	d, err := h.newDraft("larkx:chat_example_priv", "Duomu")
	if err != nil {
		t.Fatal(err)
	}
	h.completeDraft(d.ID, "私密草稿正文", "")

	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const (
		mainWorkerPane  = "main-wk:p1"
		ownerWorkerPane = "owner-wk:p1"
		restConvPane    = "rest-conv:p1"
		restTopicPane   = "rest-topic:p1"
		restTGTopicPane = "rest-tg-topic:p1"
		allowedConvPane = "allowed-conv:p1"
		endedExtPane    = "ended-ext:p1"
		docWorkerPane   = "doc-wk:p1"
	)

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_main", Source: "chat", Thread: mainThread, At: now, Status: "delivered",
			Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerPane}}},
		{ID: "t_owner", Source: larkSource, Thread: "ext:larkx:chat_example_priv", At: now, Status: "delivered",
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
	sp.st.Workers["main-wk"] = &Worker{Name: "main-wk", PaneID: mainWorkerPane, Thread: mainThread}
	sp.st.Workers["owner-wk"] = &Worker{Name: "owner-wk", PaneID: ownerWorkerPane, Thread: "ext:larkx:chat_example_priv", Conv: "larkx:chat_example_priv", ConvTrigger: "t_owner"}
	sp.st.Workers["rest-conv"] = &Worker{Name: "rest-conv", PaneID: restConvPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_rest_conv", Restricted: true}
	sp.st.Workers["rest-topic"] = &Worker{Name: "rest-topic", PaneID: restTopicPane, Thread: "ext:larkx:chat_example_pub#root_1", Conv: "larkx:chat_example_pub#root_1", ConvTrigger: "t_rest_topic", Restricted: true}
	sp.st.Workers["rest-tg-topic"] = &Worker{Name: "rest-tg-topic", PaneID: restTGTopicPane, Thread: "ext:larkx:chat_example_tg#root_1", Conv: "larkx:chat_example_tg#root_1", ConvTrigger: "t_rest_tg", Restricted: true}
	sp.st.Workers["allowed-conv"] = &Worker{Name: "allowed-conv", PaneID: allowedConvPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_allowed"}
	sp.st.Workers["ended-ext"] = &Worker{Name: "ended-ext", PaneID: endedExtPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_rest_conv", Restricted: true, Ended: true}
	sp.st.Workers["doc-wk"] = &Worker{Name: "doc-wk", PaneID: docWorkerPane, Thread: "ext:larkx:doc_example_1", Conv: "larkx:doc_example_1", ConvTrigger: "t_doc", Restricted: true}
	sp.mu.Unlock()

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

	// 1. Restricted conv-wide worker: cross-chat & directory/search/draft reads -> 403; own-chat reads -> 200.
	for _, headerOnly := range []bool{false, true} {
		for _, tc := range []expectation{
			{"list_chats", map[string]any{}, http.StatusForbidden},
			{"search_messages", map[string]any{"query": "secret"}, http.StatusForbidden},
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
			{"read_message", map[string]any{"chat": "chat_example_pub", "message_id": "1"}, http.StatusOK},
			{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "1"}, http.StatusOK},
			{"get_chat", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
			{"list_chat_members", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
			{"get_personal_tone", map[string]any{}, http.StatusOK},
		} {
			rec := doAction("", restConvPane, headerOnly, tc.action, tc.args)
			if rec.Code != tc.want {
				t.Errorf("rest-conv (headerOnly=%v) %s %v = %d %s, want %d", headerOnly, tc.action, tc.args, rec.Code, rec.Body, tc.want)
			}
		}
	}

	// 2. Normal-group topic-locked restricted worker: cannot read_messages main stream or other topic; own topic allowed.
	for _, tc := range []expectation{
		{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusForbidden},
		{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "root_2"}, http.StatusForbidden},
		{"read_topic", map[string]any{"chat": "chat_example_pub", "message_id": "root_1"}, http.StatusOK},
	} {
		rec := doAction("", restTopicPane, false, tc.action, tc.args)
		if rec.Code != tc.want {
			t.Errorf("rest-topic %s %v = %d %s, want %d", tc.action, tc.args, rec.Code, rec.Body, tc.want)
		}
	}

	// 3. Topic-group topic worker: can read same-group timeline (chat_example_tg), cannot read other chats.
	if rec := doAction("", restTGTopicPane, false, "read_messages", map[string]any{"chat": "chat_example_tg"}); rec.Code != http.StatusOK {
		t.Errorf("rest-tg-topic own read_messages = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := doAction("", restTGTopicPane, false, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
		t.Errorf("rest-tg-topic cross read_messages = %d %s, want 403", rec.Code, rec.Body)
	}

	// 4. Allowed non-owner worker (mode=allowed): still blocked from cross-chat reads & list_chats/search/get_draft.
	for _, tc := range []expectation{
		{"list_chats", map[string]any{}, http.StatusForbidden},
		{"search_messages", map[string]any{"query": "secret"}, http.StatusForbidden},
		{"get_draft", map[string]any{"id": d.ID}, http.StatusForbidden},
		{"read_messages", map[string]any{"chat": "chat_example_priv"}, http.StatusForbidden},
		{"read_messages", map[string]any{"chat": "chat_example_pub"}, http.StatusOK},
	} {
		rec := doAction("", allowedConvPane, false, tc.action, tc.args)
		if rec.Code != tc.want {
			t.Errorf("allowed-conv %s = %d %s, want %d", tc.action, rec.Code, rec.Body, tc.want)
		}
	}

	// 5. Doc worker: allowed own doc, refused other doc & chat reads.
	if rec := doAction("", docWorkerPane, false, "read_doc_comments", map[string]any{"account": "acc1", "token": "doc_tok_1", "feed_id": "feed_1"}); rec.Code != http.StatusOK {
		t.Errorf("doc-wk own doc = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := doAction("", docWorkerPane, false, "read_doc_comments", map[string]any{"account": "acc1", "token": "other_doc", "feed_id": "feed_2"}); rec.Code != http.StatusForbidden {
		t.Errorf("doc-wk other doc = %d %s, want 403", rec.Code, rec.Body)
	}

	// 6. Router serving a restricted Feishu turn: blocked from cross-chat reads, allowed own chat.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_rest_conv"}}
	sp.mu.Unlock()
	if rec := doAction("", routerPane, false, "list_chats", map[string]any{}); rec.Code != http.StatusForbidden {
		t.Errorf("restricted Router list_chats = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction("", routerPane, false, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
		t.Errorf("restricted Router cross-chat read_messages = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction("", routerPane, false, "read_messages", map[string]any{"chat": "chat_example_pub"}); rec.Code != http.StatusOK {
		t.Errorf("restricted Router own-chat read_messages = %d %s, want 200", rec.Code, rec.Body)
	}

	// 7. Legitimate callers: human, main-chat Router, ordinary main-chat worker, and owner Feishu worker all allowed.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_main"}}
	sp.mu.Unlock()
	for _, pane := range []string{"", routerPane, mainWorkerPane, ownerWorkerPane} {
		for _, tc := range []expectation{
			{"list_chats", map[string]any{}, http.StatusOK},
			{"search_messages", map[string]any{"query": "hello"}, http.StatusOK},
			{"get_draft", map[string]any{"id": d.ID}, http.StatusOK},
			{"read_messages", map[string]any{"chat": "chat_example_priv"}, http.StatusOK},
		} {
			rec := doAction("", pane, false, tc.action, tc.args)
			if rec.Code != tc.want {
				t.Errorf("trusted pane=%q %s = %d %s, want %d", pane, tc.action, rec.Code, rec.Body, tc.want)
			}
		}
	}

	// 8. Ended external worker and unbound machine token without pane blocked from inbox/chat reads.
	if rec := doAction("", endedExtPane, false, "read_messages", map[string]any{"chat": "chat_example_pub"}); rec.Code != http.StatusForbidden {
		t.Errorf("ended-ext read_messages = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction(machineTok, "", false, "list_chats", map[string]any{}); rec.Code != http.StatusForbidden {
		t.Errorf("unbound machine list_chats = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction(machineTok, "", false, "read_messages", map[string]any{"chat": "chat_example_priv"}); rec.Code != http.StatusForbidden {
		t.Errorf("unbound machine read_messages = %d %s, want 403", rec.Code, rec.Body)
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
		mainWorkerPane     = "main-wk:p1"
		ownerWorkerPane    = "owner-wk:p1"
		restWorkerPane     = "rest-wk:p1"
		dispatchedRestPane = "disp-rest:p1"
		endedExtWorkerPane = "ended-wk:p1"
	)

	sp.mu.Lock()
	sp.st.Triggers = []*Trigger{
		{ID: "t_main", Source: "chat", Thread: mainThread, Text: "主聊私人消息", At: now, Status: "delivered",
			Deliveries: map[string]deliveryAttempt{routerName: {Pane: routerPane}}},
		{ID: "t_priv", Source: larkSource, Thread: "ext:larkx:chat_example_priv", Text: "私人飞书会话内容", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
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
	sp.st.Threads["ext:larkx:chat_example_priv"] = &Thread{ID: "ext:larkx:chat_example_priv", Triggers: []string{"t_priv"}, Subscribers: []string{"owner-wk"}}

	sp.st.Workers["main-wk"] = &Worker{Name: "main-wk", PaneID: mainWorkerPane, Thread: mainThread}
	sp.st.Workers["owner-wk"] = &Worker{Name: "owner-wk", PaneID: ownerWorkerPane, Thread: "ext:larkx:chat_example_priv", Conv: "larkx:chat_example_priv", ConvTrigger: "t_priv"}
	sp.st.Workers["rest-wk"] = &Worker{Name: "rest-wk", PaneID: restWorkerPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_pub_own", Restricted: true}
	sp.st.Workers["disp-rest"] = &Worker{Name: "disp-rest", PaneID: dispatchedRestPane, Thread: mainThread, LarkRequestTrigger: "t_pub_own", Restricted: true}
	sp.st.Workers["ended-wk"] = &Worker{Name: "ended-wk", PaneID: endedExtWorkerPane, Thread: "ext:larkx:chat_example_pub", Conv: "larkx:chat_example_pub", ConvTrigger: "t_pub_own", Restricted: true, Ended: true}
	sp.mu.Unlock()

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

	// 1. Restricted external worker: can show own trigger & same-epoch non-owner sibling in same thread;
	//    blocked from owner trigger in same thread, old-epoch trigger, other conv, main chat, thread listing, worker detail, unknown ID.
	checkShow("rest-wk", "", restWorkerPane, "t_pub_own", http.StatusOK)
	checkShow("rest-wk", "", restWorkerPane, "t_pub_sibling", http.StatusOK)
	checkShow("rest-wk", "", restWorkerPane, "t_pub_owner", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "t_pub_old_epoch", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "t_priv", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "t_main", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "ext:larkx:chat_example_pub", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, mainThread, http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "main-wk", http.StatusForbidden)
	checkShow("rest-wk", "", restWorkerPane, "t999999", http.StatusForbidden)

	// 2. Dispatched restricted worker on chat:main: can show its anchored Feishu request & its own brief,
	//    blocked from unrelated chat:main triggers and other conversations.
	checkShow("disp-rest", "", dispatchedRestPane, "t_pub_own", http.StatusOK)
	checkShow("disp-rest", "", dispatchedRestPane, "t_disp_brief", http.StatusOK)
	checkShow("disp-rest", "", dispatchedRestPane, "t_main", http.StatusForbidden)
	checkShow("disp-rest", "", dispatchedRestPane, "t_priv", http.StatusForbidden)
	checkShow("disp-rest", "", dispatchedRestPane, mainThread, http.StatusForbidden)

	// 3. Router serving a restricted Feishu turn: can show turn trigger, blocked from private triggers & main chat.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_pub_own"}}
	sp.mu.Unlock()
	checkShow("router-restricted", "", routerPane, "t_pub_own", http.StatusOK)
	checkShow("router-restricted", "", routerPane, "t_priv", http.StatusForbidden)
	checkShow("router-restricted", "", routerPane, "t_main", http.StatusForbidden)
	checkShow("router-restricted", "", routerPane, "main-wk", http.StatusForbidden)

	// 4. Owner Feishu dedicated worker: can show own conv trigger/thread/self, blocked from chat:main & other convs.
	checkShow("owner-wk", "", ownerWorkerPane, "t_priv", http.StatusOK)
	checkShow("owner-wk", "", ownerWorkerPane, "ext:larkx:chat_example_priv", http.StatusOK)
	checkShow("owner-wk", "", ownerWorkerPane, "owner-wk", http.StatusOK)
	checkShow("owner-wk", "", ownerWorkerPane, "t_main", http.StatusForbidden)
	checkShow("owner-wk", "", ownerWorkerPane, "t_pub_own", http.StatusForbidden)

	// 5. Legitimate main-chat callers (human, main-chat Router, ordinary main-chat worker, owner-Feishu Router): full access.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_main"}}
	sp.mu.Unlock()
	for _, tc := range []struct{ label, pane string }{
		{"human", ""},
		{"router-main", routerPane},
		{"main-wk", mainWorkerPane},
	} {
		checkShow(tc.label, "", tc.pane, "t_main", http.StatusOK)
		checkShow(tc.label, "", tc.pane, "t_priv", http.StatusOK)
		checkShow(tc.label, "", tc.pane, mainThread, http.StatusOK)
		checkShow(tc.label, "", tc.pane, "main-wk", http.StatusOK)
		checkShow(tc.label, "", tc.pane, "t999999", http.StatusNotFound)
	}
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_priv"}}
	sp.mu.Unlock()
	checkShow("router-owner-lark", "", routerPane, "t_priv", http.StatusOK)
	checkShow("router-owner-lark", "", routerPane, "t_main", http.StatusOK)

	// 6. Ended external worker and unbound machine token without pane -> 403.
	checkShow("ended-wk", "", endedExtWorkerPane, "t_pub_own", http.StatusForbidden)
	checkShow("unbound-machine", machineTok, "", "t_main", http.StatusForbidden)
	checkShow("unbound-machine", machineTok, "", "t_priv", http.StatusForbidden)
}
