package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtActionScopedGetDraft(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	sp, h, f, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return extproto.InboxRecentResult{}, nil
		}
		return extproto.ActionResult{Text: "ok"}, nil
	})
	sp.nowFn = func() time.Time { return now }

	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 1, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_other", Ext: larkxID, Chat: "chat_other", Name: "另一公开群", Kind: chatGroup,
		On: true, Anyone: true, LarkPublicEpoch: 1, LastAt: now,
	})
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_priv", Ext: larkxID, Chat: "chat_priv", Name: "私人会话", Kind: "dm",
		On: true, LastAt: now,
	})

	// Human UI draft in chat_pub (continuation == nil): must remain unreadable by external workers.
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

	startAndSettle := func(token, chat, text string) inboxDraft {
		t.Helper()
		rec := doAction(token, larkActionDraftMessage, map[string]any{"chat": chat})
		d := decodeDraftAction(t, rec)
		fillRouterDraft(t, sp, d.ID, text, http.StatusOK)
		return d
	}

	// 1. Each scoped worker creates and settles its own draft and can read it back with get_draft.
	dRestConv := startAndSettle(tokRestConv, "chat_pub", "公开群草稿")
	dRestTopic := startAndSettle(tokRestTopic, "chat_pub", "话题一草稿")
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

	// 2. Even after ConvTrigger clears when the inbox-draft-result continuation arrives, the worker still reads its own draft.
	sp.mu.Lock()
	wRestConv.ConvTrigger = ""
	sp.mu.Unlock()
	if got := decodeDraftAction(t, doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID})); got.Draft != "公开群草稿" {
		t.Errorf("rest-conv after ConvTrigger clear got %+v", got)
	}
	sp.mu.Lock()
	wRestConv.ConvTrigger = "t_rest_pub"
	sp.mu.Unlock()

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

	// 4. Restricted Router turn can draft_message, receive its inbox-draft-result continuation, and read its own draft;
	//    a different restricted Router turn (even in the same chat) gets 403.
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

	// 5. Public epoch rotation revokes access to previously drafted content for non-owner workers.
	putLarkActionConv(t, sp, h, InboxConv{
		ID: "larkx:chat_pub", Ext: larkxID, Chat: "chat_pub", Name: "公开群", Kind: chatGroup,
		On: true, Anyone: true, AllowDangerous: true, LarkGrant: 2, LarkPublicEpoch: 2, LastAt: now,
	})
	if rec := doAction(tokRestConv, larkActionGetDraft, map[string]any{"id": dRestConv.ID}); rec.Code != http.StatusForbidden {
		t.Errorf("rest-conv after public epoch rotation got %d %s, want 403", rec.Code, rec.Body)
	}

	// 6. Ended worker cannot read its own draft.
	sp.mu.Lock()
	wOther.Ended = true
	sp.mu.Unlock()
	if rec := doAction(tokOther, larkActionGetDraft, map[string]any{"id": dOther.ID}); rec.Code != http.StatusForbidden {
		t.Errorf("ended worker get_draft got %d %s, want 403", rec.Code, rec.Body)
	}
}
