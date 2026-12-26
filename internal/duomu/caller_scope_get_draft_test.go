package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtActionScopedGetDraft(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	openedAt := now.Add(-10 * time.Minute)

	var liveMu sync.Mutex
	var liveMethods []string
	sp, h, f, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		liveMu.Lock()
		liveMethods = append(liveMethods, method)
		liveMu.Unlock()
		switch method {
		case extproto.MInboxRecent:
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "m_pre_open", ChatID: "chat_pub", SenderName: "Alice", Text: "SECRET_PRE_OPEN_HISTORY", At: openedAt.Add(-time.Hour).Format(time.RFC3339)},
					{ID: "m_topic1_pre", ChatID: "chat_pub", SenderName: "Alice", Text: "SECRET_TOPIC1_PRE_OPEN", At: openedAt.Add(-30 * time.Minute).Format(time.RFC3339),
						LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
					{ID: "m_topic1_post", ChatID: "chat_pub", SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute).Format(time.RFC3339),
						LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
					{ID: "m_topic2_post", ChatID: "chat_pub", SenderName: "Carol", Text: "SECRET_OTHER_TOPIC_MSG", At: openedAt.Add(2 * time.Minute).Format(time.RFC3339),
						LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_root_2"}},
					{ID: "m_main_post", ChatID: "chat_pub", SenderName: "Dave", Text: "VISIBLE_MAIN_CHAT_POST_OPEN", At: openedAt.Add(3 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			_ = json.Unmarshal(raw, &req)
			if req.Action == "topic" && (req.MessageID == "root_1" || req.ThreadID == "th_root_1") {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "m_topic1_pre", ChatID: "chat_pub", SenderName: "Alice", Text: "SECRET_TOPIC1_PRE_OPEN", At: openedAt.Add(-30 * time.Minute).Format(time.RFC3339),
							LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
						{ID: "m_topic1_post", ChatID: "chat_pub", SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute).Format(time.RFC3339),
							LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
					},
				}, nil
			}
			return extproto.InboxLarkActionResult{}, nil
		default:
			return extproto.ActionResult{Text: "ok"}, nil
		}
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_other", Ext: larkxID, Chat: "chat_other", Name: "另一公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_priv", Ext: larkxID, Chat: "chat_priv", Name: "私人会话", Kind: "dm",
		On: true, LastAt: now,
	})

	// Seed matching local messages so both live and local-merge paths are exercised.
	for _, m := range []InboxMsg{
		{ID: "m_pre_open", Conv: "larkx:chat_pub", SenderName: "Alice", Text: "SECRET_PRE_OPEN_HISTORY", At: openedAt.Add(-time.Hour)},
		{ID: "m_topic1_pre", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}, SenderName: "Alice", Text: "SECRET_TOPIC1_PRE_OPEN", At: openedAt.Add(-30 * time.Minute)},
		{ID: "m_topic1_post", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}, SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute)},
		{ID: "m_topic2_post", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_root_2"}, SenderName: "Carol", Text: "SECRET_OTHER_TOPIC_MSG", At: openedAt.Add(2 * time.Minute)},
		{ID: "m_main_post", Conv: "larkx:chat_pub", SenderName: "Dave", Text: "VISIBLE_MAIN_CHAT_POST_OPEN", At: openedAt.Add(3 * time.Minute)},
	} {
		h.store.addMsg(m)
	}

	// Human UI draft in chat_pub (continuation == nil, authScope == nil): unreadable by external workers.
	uiPubDraft, err := h.newDraft("larkx:chat_pub", "Duomu")
	if err != nil {
		t.Fatal(err)
	}
	h.completeDraft(uiPubDraft.ID, "人类 UI 草稿正文", "")

	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	sp.mu.Lock()
	sp.threadLocked("ext:larkx:chat_pub")
	sp.threadLocked("ext:larkx:chat_pub#root_1")
	sp.threadLocked("ext:larkx:chat_other")
	sp.threadLocked("ext:larkx:chat_priv")
	sp.st.Triggers = []*Trigger{
		{ID: "t_rest_pub", Source: larkSource, Thread: "ext:larkx:chat_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_rest_pub2", Source: larkSource, Thread: "ext:larkx:chat_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_rest_pub_ep2", Source: larkSource, Thread: "ext:larkx:chat_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 2}},
		{ID: "t_rest_topic1", Source: larkSource, Thread: "ext:larkx:chat_pub#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_allowed_pub", Source: larkSource, Thread: "ext:larkx:chat_pub", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, Grant: 2, PublicEpoch: 1}},
		{ID: "t_rest_other", Source: larkSource, Thread: "ext:larkx:chat_other", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
		{ID: "t_owner_priv", Source: larkSource, Thread: "ext:larkx:chat_priv", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkOwner}},
	}
	wRestConv := &Worker{Name: "rest-conv", PaneID: "rest-conv:p1", Thread: "ext:larkx:chat_pub", Conv: "larkx:chat_pub", ConvTrigger: "t_rest_pub", Restricted: true, InstanceID: uuid.NewString()}
	wRestTopic := &Worker{Name: "rest-topic", PaneID: "rest-topic:p1", Thread: "ext:larkx:chat_pub#root_1", Conv: "larkx:chat_pub#root_1", ConvTrigger: "t_rest_topic1", Restricted: true, InstanceID: uuid.NewString()}
	wAllowed := &Worker{Name: "allowed-conv", PaneID: "allowed-conv:p1", Thread: "ext:larkx:chat_pub", Conv: "larkx:chat_pub", ConvTrigger: "t_allowed_pub", InstanceID: uuid.NewString()}
	wOther := &Worker{Name: "rest-other", PaneID: "rest-other:p1", Thread: "ext:larkx:chat_other", Conv: "larkx:chat_other", ConvTrigger: "t_rest_other", Restricted: true, InstanceID: uuid.NewString()}
	wOwner := &Worker{Name: "owner-priv", PaneID: "owner-priv:p1", Thread: "ext:larkx:chat_priv", Conv: "larkx:chat_priv", ConvTrigger: "t_owner_priv", InstanceID: uuid.NewString()}
	for _, w := range []*Worker{wRestConv, wRestTopic, wAllowed, wOther, wOwner} {
		sp.st.Workers[w.Name] = w
	}
	sp.mu.Unlock()

	tokRestConv := issueWorkerTokenForTest(t, sp, wRestConv)
	tokRestTopic := issueWorkerTokenForTest(t, sp, wRestTopic)
	tokAllowed := issueWorkerTokenForTest(t, sp, wAllowed)
	tokOther := issueWorkerTokenForTest(t, sp, wOther)
	tokOwner := issueWorkerTokenForTest(t, sp, wOwner)

	doAction := func(token, action string, args map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"action": action, "args": args})
		req := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	draftPromptFor := func(draftID string) string {
		t.Helper()
		d, err := h.lookupDraft(draftID)
		if err != nil || d == nil || d.triggerID == "" {
			t.Fatalf("lookupDraft(%s) = %+v, %v", draftID, d, err)
		}
		sp.mu.Lock()
		tr, err := sp.deliveryTriggerLocked(d.triggerID)
		sp.mu.Unlock()
		if err != nil || tr == nil {
			t.Fatalf("deliveryTriggerLocked(%s) = %+v, %v", d.triggerID, tr, err)
		}
		return tr.Text
	}

	startAndSettle := func(token, chat, text string) inboxDraft {
		t.Helper()
		rec := doAction(token, larkActionDraftMessage, map[string]any{"chat": chat})
		d := decodeDraftAction(t, rec)
		fillRouterDraft(t, sp, d.ID, text, http.StatusOK)
		return d
	}

	// 1. Verify draft generation context strictly enforces LarkPublicOpenedAt and topic boundaries.
	liveMu.Lock()
	liveMethods = nil
	liveMu.Unlock()
	dRestTopic := startAndSettle(tokRestTopic, "chat_pub", "话题一草稿")
	topicPrompt := draftPromptFor(dRestTopic.ID)
	if !strings.Contains(topicPrompt, "VISIBLE_TOPIC1_POST_OPEN") {
		t.Fatalf("topic draft prompt missing in-scope post-open topic message:\n%s", topicPrompt)
	}
	for _, forbidden := range []string{"SECRET_PRE_OPEN_HISTORY", "SECRET_TOPIC1_PRE_OPEN", "SECRET_OTHER_TOPIC_MSG", "VISIBLE_MAIN_CHAT_POST_OPEN"} {
		if strings.Contains(topicPrompt, forbidden) {
			t.Fatalf("topic draft prompt leaked out-of-scope message %q:\n%s", forbidden, topicPrompt)
		}
	}
	liveMu.Lock()
	sawRecentForTopic := false
	for _, m := range liveMethods {
		if m == extproto.MInboxRecent {
			sawRecentForTopic = true
		}
	}
	liveMu.Unlock()
	if sawRecentForTopic {
		t.Fatalf("topic-locked draft_message must not fetch whole-chat MInboxRecent, saw %v", liveMethods)
	}

	dRestConv := startAndSettle(tokRestConv, "chat_pub", "公开群草稿")
	convPrompt := draftPromptFor(dRestConv.ID)
	if !strings.Contains(convPrompt, "VISIBLE_MAIN_CHAT_POST_OPEN") {
		t.Fatalf("public-group draft prompt missing post-open message:\n%s", convPrompt)
	}
	for _, forbidden := range []string{"SECRET_PRE_OPEN_HISTORY", "SECRET_TOPIC1_PRE_OPEN"} {
		if strings.Contains(convPrompt, forbidden) {
			t.Fatalf("public-group draft prompt leaked pre-open message %q:\n%s", forbidden, convPrompt)
		}
	}

	dAllowed := startAndSettle(tokAllowed, "chat_pub", "白名单会话草稿")
	dOther := startAndSettle(tokOther, "chat_other", "另一群草稿")
	dOwner := startAndSettle(tokOwner, "chat_priv", "主人私聊草稿")

	for _, tc := range []struct {
		label, tok, id, wantText string
	}{
		{"rest-conv", tokRestConv, dRestConv.ID, "公开群草稿"},
		{"rest-topic", tokRestTopic, dRestTopic.ID, "话题一草稿"},
		{"allowed-conv", tokAllowed, dAllowed.ID, "白名单会话草稿"},
		{"rest-other", tokOther, dOther.ID, "另一群草稿"},
		{"owner-priv", tokOwner, dOwner.ID, "主人私聊草稿"},
	} {
		got := decodeDraftAction(t, doAction(tc.tok, larkActionGetDraft, map[string]any{"id": tc.id}))
		if got.Status != "done" || got.Draft != tc.wantText {
			t.Errorf("%s get_draft(%s) = %+v, want done %q", tc.label, tc.id, got, tc.wantText)
		}
	}

	// 2. Historical/legacy scoped draft without persisted authScope provenance MUST be rejected (403).
	legacyDraft, err := h.queueActionDraft("larkx:chat_pub", "Duomu", routerName, "legacy prompt",
		&draftContinuation{Target: wRestConv.Name, Thread: wRestConv.Thread, Request: &draftRequestAnchor{ID: "t_rest_pub", Source: larkSource}},
		nil, "")
	if err != nil {
		t.Fatal(err)
	}
	fillRouterDraft(t, sp, legacyDraft.ID, "无来源证明的旧草稿", http.StatusOK)
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": legacyDraft.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("legacy draft without authScope got %d %s, want 403", rec.Code, rec.Body)
	}

	// 2b. Topic-locked caller must be rejected from reading a draft whose persisted authScope was whole-chat (TopicLocked=false).
	unscopedTopicDraft, err := h.queueActionDraft("larkx:chat_pub", "Duomu", routerName, "whole-chat prompt",
		&draftContinuation{Target: wRestTopic.Name, Thread: wRestTopic.Thread, Request: &draftRequestAnchor{ID: "t_rest_topic1", Source: larkSource}},
		&draftAuthScope{
			CallerTier:     uint8(callerTierScopedExt),
			WorkerInstance: wRestTopic.InstanceID,
			Conv:           "larkx:chat_pub",
			Thread:         wRestTopic.Thread,
			TopicLocked:    false,
			MinTime:        openedAt,
			HasPublicEpoch: true,
			PublicEpoch:    1,
		}, "")
	if err != nil {
		t.Fatal(err)
	}
	fillRouterDraft(t, sp, unscopedTopicDraft.ID, "整群生成的草稿", http.StatusOK)
	if rec := doAction(tokRestTopic, larkActionGetDraft, map[string]any{"id": unscopedTopicDraft.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("topic worker reading non-topic-locked draft got %d %s, want 403", rec.Code, rec.Body)
	}

	// 3. Cross-conversation, cross-topic, cross-worker, human UI draft, and nonexistent draft reads must all return 403.
	for _, tc := range []struct {
		label, tok, id string
	}{
		{"rest-conv reading other conv draft", tokRestConv, dOther.ID},
		{"rest-conv reading private owner draft", tokRestConv, dOwner.ID},
		{"rest-conv reading topic worker draft", tokRestConv, dRestTopic.ID},
		{"rest-conv reading sibling worker draft in same chat", tokRestConv, dAllowed.ID},
		{"rest-conv reading human UI draft in same chat", tokRestConv, uiPubDraft.ID},
		{"rest-conv reading nonexistent draft", tokRestConv, "d_does_not_exist"},
		{"rest-topic reading conv-wide draft", tokRestTopic, dRestConv.ID},
		{"allowed-conv reading rest-conv draft", tokAllowed, dRestConv.ID},
		{"owner-priv reading other chat draft", tokOwner, dRestConv.ID},
	} {
		rec := doAction(tc.tok, larkActionGetDraft, map[string]any{"id": tc.id})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want 403", tc.label, rec.Code, rec.Body)
		}
	}

	// 4. Receipt re-entry: after ConvTrigger clears when inbox-draft-result arrives, same instance
	//    can read its draft while authorization is unchanged, and owner worker can too.
	sp.mu.Lock()
	wRestConv.ConvTrigger = ""
	wOwner.ConvTrigger = ""
	sp.mu.Unlock()
	if got := decodeDraftAction(t, doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID})); got.Draft != "公开群草稿" {
		t.Errorf("rest-conv receipt re-entry got %+v", got)
	}
	if got := decodeDraftAction(t, doAction(tokOwner, larkActionGetDraft, map[string]any{"id": dOwner.ID})); got.Draft != "主人私聊草稿" {
		t.Errorf("owner-priv receipt re-entry got %+v", got)
	}

	// 5. Persisted epoch & public revocation enforcement EVEN WHILE ConvTrigger is cleared (no restore needed!):
	//    (a) Public revoked (Anyone=false) with same epoch -> 403.
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: false, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("rest-conv with cleared ConvTrigger after public revoke got %d %s, want 403", rec.Code, rec.Body)
	}

	//    (b) Public epoch rotated to 2 with ConvTrigger still cleared -> 403.
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 2, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("rest-conv with cleared ConvTrigger after epoch rotation got %d %s, want 403", rec.Code, rec.Body)
	}

	//    (c) Worker switched to a NEW epoch-2 turn (ConvTrigger -> t_rest_pub_ep2) cannot read old epoch-1 draft -> 403.
	sp.mu.Lock()
	wRestConv.ConvTrigger = "t_rest_pub_ep2"
	sp.mu.Unlock()
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("rest-conv on epoch-2 turn reading epoch-1 draft got %d %s, want 403", rec.Code, rec.Body)
	}

	//    (d) Advancing LarkPublicOpenedAt past draft MinTime revokes access even on same epoch -> 403.
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LarkPublicOpenedAt: now.Add(time.Minute), LastAt: now,
	})
	sp.mu.Lock()
	wRestConv.ConvTrigger = ""
	sp.mu.Unlock()
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("rest-conv after LarkPublicOpenedAt advanced got %d %s, want 403", rec.Code, rec.Body)
	}

	// Restore chat_pub to original epoch 1 + openedAt for Router & same-name restart tests.
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})

	// 6. Same-named worker restart (new InstanceID) MUST NOT read previous instance's draft (both restricted & owner workers).
	sp.mu.Lock()
	wRestConv.Ended = true
	wRestConvRestarted := &Worker{
		Name: "rest-conv", PaneID: "rest-conv:p2", Thread: "ext:larkx:chat_pub", Conv: "larkx:chat_pub",
		ConvTrigger: "t_rest_pub", Restricted: true, InstanceID: uuid.NewString(),
	}
	sp.st.Workers[wRestConvRestarted.Name] = wRestConvRestarted

	wOwner.Ended = true
	wOwnerRestarted := &Worker{
		Name: "owner-priv", PaneID: "owner-priv:p2", Thread: "ext:larkx:chat_priv", Conv: "larkx:chat_priv",
		ConvTrigger: "t_owner_priv", InstanceID: uuid.NewString(),
	}
	sp.st.Workers[wOwnerRestarted.Name] = wOwnerRestarted
	sp.mu.Unlock()

	tokRestConvRestarted := issueWorkerTokenForTest(t, sp, wRestConvRestarted)
	tokOwnerRestarted := issueWorkerTokenForTest(t, sp, wOwnerRestarted)
	if rec := doAction(tokRestConvRestarted, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("restarted same-name restricted worker got %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := doAction(tokOwnerRestarted, larkActionGetDraft, map[string]any{"id": dOwner.ID}); rec.Code != http.StatusForbidden {
		t.Fatalf("restarted same-name owner worker got %d %s, want 403", rec.Code, rec.Body)
	}

	// 7. Restricted Router turn can draft_message, receive its inbox-draft-result continuation, and read its own draft;
	//    unrelated turns or rotated public epoch return 403.
	tokRouter := issueRouterTokenForTest(t, sp)
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t_rest_pub"}}
	sp.mu.Unlock()
	dRouter := startAndSettle(tokRouter, "chat_pub", "Router 受限回合草稿")
	receipts := draftReceipts(t, sp, dRouter.ID)
	if len(receipts) != 1 {
		t.Fatalf("expected 1 continuation receipt for router draft, got %d", len(receipts))
	}
	tokRouter = issueRouterTokenForTest(t, sp)
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{receipts[0].ID}}
	sp.mu.Unlock()
	if got := decodeDraftAction(t, doAction(tokRouter, larkActionGetDraft, map[string]any{"id": dRouter.ID})); got.Draft != "Router 受限回合草稿" {
		t.Errorf("restricted Router continuation get_draft = %+v", got)
	}
	for _, otherTrig := range []string{"t_rest_pub2", "t_rest_other"} {
		sp.mu.Lock()
		sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{otherTrig}}
		sp.mu.Unlock()
		if rec := doAction(tokRouter, larkActionGetDraft, map[string]any{"id": dRouter.ID}); rec.Code != http.StatusForbidden {
			t.Errorf("restricted Router on unrelated turn %s got %d %s, want 403", otherTrig, rec.Code, rec.Body)
		}
	}
	// Rotate public epoch while Router holds the receipt trigger -> 403.
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{receipts[0].ID}}
	sp.mu.Unlock()
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 2, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	if rec := doAction(tokRouter, larkActionGetDraft, map[string]any{"id": dRouter.ID}); rec.Code != http.StatusForbidden {
		t.Errorf("restricted Router after public epoch rotation got %d %s, want 403", rec.Code, rec.Body)
	}

	// 8. Ended worker cannot read its own draft.
	sp.mu.Lock()
	wOther.Ended = true
	sp.mu.Unlock()
	if rec := doAction(tokOther, larkActionGetDraft, map[string]any{"id": dOther.ID}); rec.Code != http.StatusForbidden {
		t.Errorf("ended worker get_draft got %d %s, want 403", rec.Code, rec.Body)
	}
}

func TestScopedDraftRouterExecutionTurnEnforcesScope(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	openedAt := now.Add(-10 * time.Minute)
	sp, h, f, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "m_pre_open", ChatID: "chat_pub", SenderName: "Alice", Text: "SECRET_PRE_OPEN_HISTORY", At: openedAt.Add(-time.Hour).Format(time.RFC3339)},
					{ID: "m_topic1_post", ChatID: "chat_pub", SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute).Format(time.RFC3339),
						LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
					{ID: "m_topic2_post", ChatID: "chat_pub", SenderName: "Carol", Text: "SECRET_OTHER_TOPIC_MSG", At: openedAt.Add(2 * time.Minute).Format(time.RFC3339),
						LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_root_2"}},
				},
			}, nil
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			_ = json.Unmarshal(raw, &req)
			if req.Action == "topic" && (req.MessageID == "root_1" || req.ThreadID == "th_root_1") {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "m_topic1_pre", ChatID: "chat_pub", SenderName: "Alice", Text: "SECRET_TOPIC1_PRE_OPEN", At: openedAt.Add(-30 * time.Minute).Format(time.RFC3339),
							LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
						{ID: "m_topic1_post", ChatID: "chat_pub", SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute).Format(time.RFC3339),
							LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}},
					},
				}, nil
			}
			return extproto.InboxLarkActionResult{}, nil
		case extproto.MActionsDo:
			var do extproto.ActionsDo
			_ = json.Unmarshal(raw, &do)
			if do.Name == "read_topic" {
				rawMsg, _ := json.Marshal(map[string]any{
					"messages": []map[string]any{
						{"id": "m_topic1_pre", "root_id": "root_1", "thread_id": "th_root_1", "text": "SECRET_TOPIC1_PRE_OPEN", "at": openedAt.Add(-time.Minute).Format(time.RFC3339)},
						{"id": "m_topic1_post", "root_id": "root_1", "thread_id": "th_root_1", "text": "VISIBLE_TOPIC1_POST_OPEN", "at": openedAt.Add(time.Minute).Format(time.RFC3339)},
					},
				})
				return extproto.ActionResult{Text: "SECRET_TOPIC1_PRE_OPEN", Items: []json.RawMessage{rawMsg}}, nil
			}
			if do.Name == "read_message" {
				at, txt := openedAt.Add(-time.Minute), "SECRET_TOPIC1_PRE_OPEN"
				if do.Args["message_id"] == "m_topic1_post" {
					at, txt = openedAt.Add(time.Minute), "VISIBLE_TOPIC1_POST_OPEN"
				}
				rawMsg, err := json.Marshal(map[string]any{"id": do.Args["message_id"], "root_id": "root_1", "thread_id": "th_root_1", "text": txt, "at": at.Format(time.RFC3339)})
				if err != nil {
					return nil, err
				}
				return extproto.ActionResult{Text: "SECRET_TOPIC1_PRE_OPEN", Items: []json.RawMessage{rawMsg}}, nil
			}
			return extproto.ActionResult{Text: "ok"}, nil
		default:
			return extproto.ActionResult{Text: "ok"}, nil
		}
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_other", Ext: larkxID, Chat: "chat_other", Name: "另一公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 1, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_priv", Ext: larkxID, Chat: "chat_priv", Name: "私人会话", Kind: "dm",
		On: true, LastAt: now,
	})
	for _, m := range []InboxMsg{
		{ID: "m_pre_open", Conv: "larkx:chat_pub", SenderName: "Alice", Text: "SECRET_PRE_OPEN_HISTORY", At: openedAt.Add(-time.Hour)},
		{ID: "m_topic1_pre", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}, SenderName: "Alice", Text: "SECRET_TOPIC1_PRE_OPEN", At: openedAt.Add(-30 * time.Minute)},
		{ID: "m_topic1_post", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_1", ThreadID: "th_root_1"}, SenderName: "Bob", Text: "VISIBLE_TOPIC1_POST_OPEN", At: openedAt.Add(time.Minute)},
		{ID: "m_topic2_post", Conv: "larkx:chat_pub", LarkMessage: extproto.LarkMessage{RootID: "root_2", ThreadID: "th_root_2"}, SenderName: "Carol", Text: "SECRET_OTHER_TOPIC_MSG", At: openedAt.Add(2 * time.Minute)},
	} {
		h.store.addMsg(m)
	}

	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	sp.mu.Lock()
	sp.threadLocked("ext:larkx:chat_pub#root_1")
	sp.st.Triggers = []*Trigger{
		{ID: "t_rest_topic1", Source: larkSource, Thread: "ext:larkx:chat_pub#root_1", At: now, Status: "delivered",
			LarkRequest: &larkRequest{Actor: larkMember, PublicEpoch: 1}},
	}
	wRestTopic := &Worker{
		Name: "rest-topic", PaneID: "rest-topic:p1", Thread: "ext:larkx:chat_pub#root_1",
		Conv: "larkx:chat_pub#root_1", ConvTrigger: "t_rest_topic1", Restricted: true, InstanceID: uuid.NewString(),
	}
	sp.st.Workers[wRestTopic.Name] = wRestTopic
	sp.mu.Unlock()

	doAction := func(token, action string, args map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"action": action, "args": args})
		req := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do", strings.NewReader(string(payload)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	tokRestTopic := issueWorkerTokenForTest(t, sp, wRestTopic)
	d := decodeDraftAction(t, doAction(tokRestTopic, larkActionDraftMessage, map[string]any{"chat": "chat_pub"}))
	stored, err := h.lookupDraft(d.ID)
	if err != nil || stored == nil || stored.triggerID == "" {
		t.Fatalf("lookupDraft(%s) = %+v, %v", d.ID, stored, err)
	}
	sp.mu.Lock()
	draftTrig, err := sp.deliveryTriggerLocked(stored.triggerID)
	sp.mu.Unlock()
	if err != nil || draftTrig == nil {
		t.Fatalf("deliveryTriggerLocked(%s) = %+v, %v", stored.triggerID, draftTrig, err)
	}
	if draftTrig.Thread != draftThreadPrefix+d.ID || draftTrig.Source != inboxDraftSource {
		t.Fatalf("draft trigger thread/source = %q/%q, want %q/%q", draftTrig.Thread, draftTrig.Source, draftThreadPrefix+d.ID, inboxDraftSource)
	}
	if !isolatedDelivery(draftTrig, routerName) {
		t.Fatal("scoped inbox-draft trigger must be isolated from owner Router batches")
	}

	// Simulate Router actively executing ONLY this inbox-draft generation turn.
	tokRouter := issueRouterTokenForTest(t, sp)
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{draftTrig.ID}}
	routerExtWrite := sp.routerOnExternalLocked(true)
	routerScope := sp.routerCallerScopeLocked()
	deliv, allowed := sp.larkDeliveryLocked(draftTrig)
	sp.mu.Unlock()

	if !routerExtWrite || routerScope.Tier != callerTierScopedExt {
		t.Fatalf("Router drafting turn must run as callerTierScopedExt, got extWrite=%v tier=%v", routerExtWrite, routerScope.Tier)
	}
	if !allowed || deliv.mode != larkRestricted {
		t.Fatalf("larkDeliveryLocked(draftTrig) = (%+v, %v), want restricted/true", deliv, allowed)
	}

	// During the actual drafting turn, Router must be blocked from cross-chat, cross-topic, and whole-chat reads.
	for _, tc := range []struct {
		label, action string
		args          map[string]any
	}{
		{"list_chats", larkActionListChats, map[string]any{}},
		{"search_messages", larkActionSearchMessages, map[string]any{"query": "secret"}},
		{"other chat read_messages", "read_messages", map[string]any{"chat": "chat_other"}},
		{"private chat read_messages", "read_messages", map[string]any{"chat": "chat_priv"}},
		{"non-topic-group main timeline", "read_messages", map[string]any{"chat": "chat_pub"}},
		{"other topic read_topic", "read_topic", map[string]any{"chat": "chat_pub", "message_id": "root_2"}},
	} {
		if rec := doAction(tokRouter, tc.action, tc.args); rec.Code != http.StatusForbidden {
			t.Errorf("Router drafting turn %s got %d %s, want 403", tc.label, rec.Code, rec.Body)
		}
	}

	// In-scope topic read succeeds.
	if rec := doAction(tokRouter, "read_topic", map[string]any{"chat": "chat_pub", "message_id": "root_1"}); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "SECRET_TOPIC1_PRE_OPEN") || !strings.Contains(rec.Body.String(), "VISIBLE_TOPIC1_POST_OPEN") {
		t.Fatalf("Router drafting turn in-scope read_topic got %d %s, want 200", rec.Code, rec.Body)
	}

	for mid, want := range map[string]int{"m_topic1_pre": http.StatusForbidden, "m_topic1_post": http.StatusOK} {
		rec := doAction(tokRouter, "read_message", map[string]any{"chat": "chat_pub", "message_id": mid})
		if rec.Code != want || strings.Contains(rec.Body.String(), "SECRET_TOPIC1_PRE_OPEN") {
			t.Fatalf("read_message %s returned %d %s, want %d without pre-open text", mid, rec.Code, rec.Body, want)
		}
	}

	// Context API during drafting turn: out-of-scope chat/topic returns 403; --re <draftTrig.ID> returns only post-open topic_1.
	for _, path := range []string{
		"/api/super/context?conv=larkx:chat_other",
		"/api/super/context?conv=larkx:chat_pub&topic=root_2",
		"/api/super/context?conv=larkx:chat_pub&scope=chat",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+tokRouter)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("Router drafting turn GET %s got %d %s, want 403", path, rec.Code, rec.Body)
		}
	}
	reqCtx := httptest.NewRequest(http.MethodGet, "/api/super/context?re="+draftTrig.ID, nil)
	reqCtx.Header.Set("Authorization", "Bearer "+tokRouter)
	recCtx := httptest.NewRecorder()
	mux.ServeHTTP(recCtx, reqCtx)
	if recCtx.Code != http.StatusOK {
		t.Fatalf("Router drafting turn GET context --re %s got %d %s, want 200", draftTrig.ID, recCtx.Code, recCtx.Body)
	}
	ctxBody := recCtx.Body.String()
	if !strings.Contains(ctxBody, "VISIBLE_TOPIC1_POST_OPEN") {
		t.Fatalf("Router drafting context missing in-scope message: %s", ctxBody)
	}
	for _, secret := range []string{"SECRET_PRE_OPEN_HISTORY", "SECRET_TOPIC1_PRE_OPEN", "SECRET_OTHER_TOPIC_MSG"} {
		if strings.Contains(ctxBody, secret) {
			t.Fatalf("Router drafting context leaked %q: %s", secret, ctxBody)
		}
	}

	// Internal draft reply thread still works to settle the draft cleanly.
	fillRouterDraft(t, sp, d.ID, "受限代拟正文", http.StatusOK)
	if got := decodeDraftAction(t, doAction(tokRestTopic, larkActionGetDraft, map[string]any{"id": d.ID})); got.Draft != "受限代拟正文" {
		t.Fatalf("worker get_draft after restricted Router draft got %+v", got)
	}

	// Live pre-delivery revocation: rotating public epoch blocks pending draft trigger delivery AND Router in-turn reads.
	d2 := decodeDraftAction(t, doAction(tokRestTopic, larkActionDraftMessage, map[string]any{"chat": "chat_pub"}))
	stored2, _ := h.lookupDraft(d2.ID)
	sp.mu.Lock()
	draftTrig2, _ := sp.deliveryTriggerLocked(stored2.triggerID)
	sp.mu.Unlock()
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 2, LarkPublicOpenedAt: openedAt, LastAt: now,
	})
	sp.mu.Lock()
	_, allowedAfterRotate := sp.larkDeliveryLocked(draftTrig2)
	sp.mu.Unlock()
	if allowedAfterRotate {
		t.Fatal("larkDeliveryLocked must reject queued scoped inbox-draft trigger after public epoch rotation")
	}
	if rec := doAction(tokRouter, "read_topic", map[string]any{"chat": "chat_pub", "message_id": "root_1"}); rec.Code != http.StatusForbidden {
		t.Fatalf("Router drafting turn read_topic after epoch rotation got %d %s, want 403", rec.Code, rec.Body)
	}
}
