package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestWatchRuleSemanticMatchIgnoresConversationSwitch(t *testing.T) {
	tests := []struct {
		name      string
		chatKind  string
		replyMode string
		scopes    []string
		fromYou   bool
		want      bool
	}{
		{
			name:      "dm approval matches in a closed conversation",
			chatKind:  watchScopeDM,
			replyMode: watchReplyModeApproval,
			scopes:    []string{watchScopeDM},
			want:      true,
		},
		{
			name:      "dm auto matches in a closed conversation",
			chatKind:  watchScopeDM,
			replyMode: watchReplyModeAuto,
			scopes:    []string{watchScopeDM},
			want:      true,
		},
		{
			name:      "group approval matches without per-conversation handling",
			chatKind:  chatGroup,
			replyMode: watchReplyModeApproval,
			scopes:    []string{watchScopeDM, watchScopeGroup},
			want:      true,
		},
		{
			name:      "group auto matches without per-conversation handling",
			chatKind:  chatGroup,
			replyMode: watchReplyModeAuto,
			scopes:    []string{watchScopeDM, watchScopeGroup},
			want:      true,
		},
		{
			name:      "doc approval matches at the rule layer",
			chatKind:  watchScopeDoc,
			replyMode: watchReplyModeApproval,
			scopes:    []string{watchScopeDoc},
			want:      true,
		},
		{
			name:      "self chat matches dm rule scope",
			chatKind:  chatSelf,
			replyMode: watchReplyModeApproval,
			scopes:    []string{watchScopeDM},
			fromYou:   true,
			want:      true,
		},
		{
			name:      "dm event must match dm rule scope",
			chatKind:  watchScopeDM,
			replyMode: watchReplyModeApproval,
			scopes:    []string{watchScopeGroup},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rule := &ExtWatchRule{
				Action: watchActionSemantic,
				Filter: WatchFilter{
					Channel: larkxID,
					Scopes:  tc.scopes,
					Chats:   []string{"chat"},
				},
				Semantic: map[string]any{
					"filter_prompt": "match",
					"reply_mode":    tc.replyMode,
				},
			}
			ev := IngressEvent{
				Channel:  larkxID,
				Chat:     "chat",
				ChatKind: tc.chatKind,
				FromYou:  tc.fromYou,
			}
			got := watchRuleAllowed(ev, rule) && rule.Filter.matches(ev, nil)
			if got != tc.want {
				t.Fatalf("semantic match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWatchFilterDMScopeMatchesSelf(t *testing.T) {
	tests := []struct {
		name     string
		scope    string
		scopes   []string
		chatKind string
		want     bool
	}{
		{
			name:     "array dm matches direct message",
			scopes:   []string{watchScopeDM},
			chatKind: watchScopeDM,
			want:     true,
		},
		{
			name:     "array dm matches self chat",
			scopes:   []string{watchScopeDM},
			chatKind: chatSelf,
			want:     true,
		},
		{
			name:     "single dm matches direct message",
			scope:    watchScopeDM,
			chatKind: watchScopeDM,
			want:     true,
		},
		{
			name:     "single dm matches self chat",
			scope:    watchScopeDM,
			chatKind: chatSelf,
			want:     true,
		},
		{
			name:     "array group still matches selected group",
			scopes:   []string{watchScopeGroup},
			chatKind: chatGroup,
			want:     true,
		},
		{
			name:     "single group still matches group",
			scope:    watchScopeGroup,
			chatKind: chatGroup,
			want:     true,
		},
		{
			name:     "array group still rejects self chat",
			scopes:   []string{watchScopeGroup},
			chatKind: chatSelf,
		},
		{
			name:     "single group still rejects self chat",
			scope:    watchScopeGroup,
			chatKind: chatSelf,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			filter := WatchFilter{
				Scope:  tc.scope,
				Scopes: tc.scopes,
				Chats:  []string{"chat"},
			}
			ev := IngressEvent{Chat: "chat", ChatKind: tc.chatKind}
			if got := filter.matches(ev, nil); got != tc.want {
				t.Fatalf("matches() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExtWatchLarkDMApprovalDraftFlow(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	providerID := addTestSmallModelProvider(t, h)
	manifest := fakeManifest(larkxID, "archive")

	var calls atomic.Int32
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 20}, nil
	})
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "DM approval",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": providerID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "draft a reply",
			"reply_mode": watchReplyModeApproval, "include_ai_footer": false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	const messageText = "想确认周五的行程安排"
	conv, legacy, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "new-peer", ChatName: "New Peer", ChatKind: watchScopeDM,
		ID: "message-1", Sender: "sender-1", SenderName: "Peer",
		Text: messageText, At: time.Now(), Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacy != nil {
		t.Fatalf("closed DM created a legacy trigger: %+v", legacy)
	}
	if conv.On || conv.Anyone || conv.AllowDangerous {
		t.Fatalf("test requires an unopened restricted DM: %+v", conv)
	}
	sp.semanticWg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("semantic calls = %d, want 1", calls.Load())
	}

	sp.mu.Lock()
	var trig *Trigger
	for _, candidate := range sp.st.Triggers {
		if candidate.WatchRuleID == rule.ID {
			trig = candidate
			break
		}
	}
	var delivery larkDelivery
	deliveryOK := false
	if trig != nil {
		delivery, deliveryOK = sp.larkDeliveryLocked(trig)
	}
	sp.mu.Unlock()
	if trig == nil {
		t.Fatal("semantic match did not create a watch trigger")
	}
	if trig.Thread != mainThread || trig.Source != watchSource || trig.WatchReplyMode != watchReplyModeApproval {
		t.Fatalf("unexpected watch trigger: %+v", trig)
	}
	if trig.WatchOriginSource != larkSource || trig.WatchOriginThread != "ext:larkx:new-peer" ||
		trig.LarkRequest == nil || trig.LarkRequest.Actor != larkMember || trig.LarkRequest.Grant != 0 {
		t.Fatalf("unexpected origin or elevated grant: %+v req=%+v", trig, trig.LarkRequest)
	}
	if !deliveryOK || delivery.mode != larkRestricted || delivery.actor != larkMember || delivery.grant != 0 {
		t.Fatalf("delivery = %+v, ok=%v; want restricted member without a grant", delivery, deliveryOK)
	}
	const href = "#/inbox/larkx/new-peer"
	for _, fragment := range []string{messageText, "inbox: " + href, "--draft", "严禁直接外发"} {
		if !strings.Contains(trig.Text, fragment) {
			t.Errorf("trigger text is missing %q:\n%s", fragment, trig.Text)
		}
	}

	if _, err := h.sendOut(trig.WatchOriginThread, "must not auto-send", extproto.KindAnswer, runInfo{}, trig.ID); err == nil || !strings.Contains(err.Error(), "人工审批") {
		t.Fatalf("approval trigger direct send error = %v", err)
	}
	if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
		t.Fatalf("direct send created outbox items: %+v", outs)
	}

	payload, err := json.Marshal(map[string]any{
		"thread": mainThread,
		"text":   "草稿已准备好，请确认。",
		"re":     trig.ID,
		"inbox":  href,
		"draft":  "周五的安排没有问题。",
	})
	if err != nil {
		t.Fatal(err)
	}
	replyRec := httptest.NewRecorder()
	sp.s.superReply(replyRec, httptest.NewRequest(http.MethodPost, "/api/super/reply", bytes.NewReader(payload)))
	if replyRec.Code != http.StatusOK {
		t.Fatalf("draft reply status = %d, body = %s", replyRec.Code, replyRec.Body)
	}
	var replyBody struct {
		Entry string `json:"entry"`
	}
	if err := json.Unmarshal(replyRec.Body.Bytes(), &replyBody); err != nil || replyBody.Entry == "" {
		t.Fatalf("draft reply response = %+v, err=%v", replyBody, err)
	}

	sp.mu.Lock()
	entry, _ := sp.entryLocked(replyBody.Entry)
	var reminder inboxReminder
	hasReminder := entry != nil && entry.InboxReminder != nil
	if hasReminder {
		reminder = *entry.InboxReminder
	}
	sp.mu.Unlock()
	if !hasReminder || entry.Thread != mainThread {
		t.Fatalf("draft entry or reminder missing: entry=%+v", entry)
	}
	if reminder.Href != href || reminder.Draft != "周五的安排没有问题。" ||
		reminder.WatchRuleID != rule.ID || reminder.WatchMsgKey != trig.WatchMsgKey || !reminder.WatchNoAIFooter {
		t.Fatalf("incomplete draft reminder: %+v", reminder)
	}

	draftRec := httptest.NewRecorder()
	sp.s.inboxReminderDraft(draftRec, httptest.NewRequest(http.MethodGet, "/api/inbox/reminder?id="+replyBody.Entry, nil))
	var fetched inboxReminder
	if draftRec.Code != http.StatusOK || json.Unmarshal(draftRec.Body.Bytes(), &fetched) != nil || fetched != reminder {
		t.Fatalf("fetch draft status=%d reminder=%+v body=%s", draftRec.Code, fetched, draftRec.Body)
	}
	if outs := h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
		t.Fatalf("draft submission must not auto-send: %+v", outs)
	}
}

func TestWatchRuleSemanticExcludesBotAndMutedByDefault(t *testing.T) {
	tests := []struct {
		name         string
		action       string
		chatKind     string
		chatMuted    bool
		chatTags     []string
		includeBot   bool
		includeMuted bool
		want         bool
	}{
		{
			name:     "semantic excludes bot tagged dm by default",
			action:   watchActionSemantic,
			chatKind: watchScopeDM,
			chatTags: []string{"bot"},
			want:     false,
		},
		{
			name:       "semantic allows bot tagged dm when opted in",
			action:     watchActionSemantic,
			chatKind:   watchScopeDM,
			chatTags:   []string{"bot"},
			includeBot: true,
			want:       true,
		},
		{
			name:      "semantic excludes muted dm by default",
			action:    watchActionSemantic,
			chatKind:  watchScopeDM,
			chatMuted: true,
			want:      false,
		},
		{
			name:         "semantic allows muted dm when opted in",
			action:       watchActionSemantic,
			chatKind:     watchScopeDM,
			chatMuted:    true,
			includeMuted: true,
			want:         true,
		},
		{
			name:      "semantic excludes muted group by default",
			action:    watchActionSemantic,
			chatKind:  chatGroup,
			chatMuted: true,
			want:      false,
		},
		{
			name:         "semantic allows muted group when opted in",
			action:       watchActionSemantic,
			chatKind:     chatGroup,
			chatMuted:    true,
			includeMuted: true,
			want:         true,
		},
		{
			name:       "semantic excludes bot+muted unless both opted in",
			action:     watchActionSemantic,
			chatKind:   watchScopeDM,
			chatTags:   []string{"bot"},
			chatMuted:  true,
			includeBot: true,
			want:       false,
		},
		{
			name:     "semantic allows normal human dm",
			action:   watchActionSemantic,
			chatKind: watchScopeDM,
			want:     true,
		},
		{
			name:      "deterministic wake watch still matches bot and muted chats",
			action:    watchActionWake,
			chatKind:  watchScopeDM,
			chatTags:  []string{"bot"},
			chatMuted: true,
			want:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scopes := []string{watchScopeDM, watchScopeGroup}
			rule := &ExtWatchRule{
				Action: tc.action,
				Filter: WatchFilter{
					Channel:      larkxID,
					Scopes:       scopes,
					Chats:        []string{"chat-1"},
					IncludeBot:   tc.includeBot,
					IncludeMuted: tc.includeMuted,
				},
				Semantic: map[string]any{
					"filter_prompt": "match",
					"reply_mode":    watchReplyModeApproval,
				},
			}
			ev := IngressEvent{
				Channel:   larkxID,
				Chat:      "chat-1",
				ChatKind:  tc.chatKind,
				ChatMuted: tc.chatMuted,
				ChatTags:  tc.chatTags,
			}
			got := watchRuleAllowed(ev, rule) && rule.Filter.matches(ev, nil)
			if got != tc.want {
				t.Fatalf("match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExtWatchSemanticIngressSkipsBotAndMuted(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	providerID := addTestSmallModelProvider(t, h)
	manifest := fakeManifest(larkxID, "archive")

	var seen []string
	var mu atomic.Int32
	seenCh := make(chan string, 16)
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		mu.Add(1)
		seenCh <- ev.Chat + ":" + ev.MsgID
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "skip", LatencyMs: 5}, nil
	})

	// Pre-populate cached bot/muted conversations (and authorize muted group so only muted gates it).
	seedConvs := []*InboxConv{
		{
			ID:     convID(larkxID, "grp-muted"),
			Ext:    larkxID,
			Chat:   "grp-muted",
			Name:   "Muted Group",
			Kind:   chatGroup,
			Muted:  true,
			On:     true,
			Anyone: true,
		},
		{
			ID:   convID(larkxID, "dm-bot-cached"),
			Ext:  larkxID,
			Chat: "dm-bot-cached",
			Name: "Cached Bot",
			Kind: watchScopeDM,
			Tags: []string{"bot"},
		},
		{
			ID:    convID(larkxID, "dm-muted-cached"),
			Ext:   larkxID,
			Chat:  "dm-muted-cached",
			Name:  "Cached Muted DM",
			Kind:  watchScopeDM,
			Muted: true,
		},
	}
	h.store.mu.Lock()
	for _, sc := range seedConvs {
		h.store.convs[sc.ID] = sc
		h.store.putConvLocked(sc)
	}
	h.store.mu.Unlock()

	_, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Default exclude bot and muted",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter: WatchFilter{
			Channel: larkxID,
			Scopes:  []string{watchScopeDM, watchScopeGroup},
			Chats:   []string{"grp-muted"},
		},
		Semantic: map[string]any{
			"provider_id": providerID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "draft",
			"reply_mode": watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	mutedTrue := true
	mutedFalse := false
	msgs := []incomingMsg{
		// Bot DM explicitly tagged on incoming event -> skipped.
		{Chat: "dm-bot", ChatName: "Alert Bot", ChatKind: watchScopeDM, Tags: []string{"bot"}, ID: "m-bot-1", Sender: "bot-1", Text: "alert", At: now, Live: true},
		// Bot DM relying on persisted InboxConv.Tags (Tags nil on incoming) -> skipped.
		{Chat: "dm-bot-cached", ChatName: "Cached Bot", ChatKind: watchScopeDM, ID: "m-bot-2", Sender: "bot-2", Text: "ping", At: now, Live: true},
		// Muted DM explicitly marked on incoming event -> skipped.
		{Chat: "dm-muted", ChatName: "Muted Peer", ChatKind: watchScopeDM, Muted: &mutedTrue, ID: "m-muted-1", Sender: "u-1", Text: "hello", At: now, Live: true},
		// Muted DM relying on persisted InboxConv.Muted (Muted nil on incoming) -> skipped.
		{Chat: "dm-muted-cached", ChatName: "Cached Muted DM", ChatKind: watchScopeDM, ID: "m-muted-2", Sender: "u-2", Text: "hello", At: now, Live: true},
		// Muted group -> skipped.
		{Chat: "grp-muted", ChatName: "Muted Group", ChatKind: chatGroup, ID: "m-grp-1", Sender: "u-3", Text: "hi group", At: now, Live: true},
		// Normal human DM -> evaluated by small model!
		{Chat: "dm-human", ChatName: "Human Peer", ChatKind: watchScopeDM, Muted: &mutedFalse, Tags: []string{}, ID: "m-human-1", Sender: "u-4", Text: "周末去滑雪吗", At: now, Live: true},
	}
	for _, msg := range msgs {
		if _, _, err := h.fileIncoming(manifest, msg); err != nil {
			t.Fatalf("fileIncoming %s: %v", msg.ID, err)
		}
	}
	sp.semanticWg.Wait()
	close(seenCh)
	for item := range seenCh {
		seen = append(seen, item)
	}
	if len(seen) != 1 || seen[0] != "dm-human:m-human-1" {
		t.Fatalf("semantic evaluated = %v, want only [dm-human:m-human-1]", seen)
	}
}
