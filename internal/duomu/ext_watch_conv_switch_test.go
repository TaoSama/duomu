package duomu

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// The per-conversation /ai switch only gates legacy /ai requests. With it
// off, message rules still evaluate and fire, directed /aiq requests still
// wake the agent, while bare /ai requests stay closed.
func TestRulesAndOtherTriggerBypassClosedConversationSwitch(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	manifest := fakeManifest(larkxID, "archive")

	var calls atomic.Int32
	sp.SetIngressSemanticHook(func(_ context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		calls.Add(1)
		if (ev.MsgID == "rule-msg-approval" && rule.Name != "Approval Rule") ||
			(ev.MsgID == "rule-msg-auto" && rule.Name != "Auto Rule") {
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "other rule"}, nil
		}
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched", LatencyMs: 20}, nil
	})

	approvalRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Approval Rule",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_g"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "handle", "reply_mode": watchReplyModeApproval,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	autoRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Auto Rule",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"oc_g"}},
		Semantic: map[string]any{
			"provider_id": pid, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "handle", "reply_mode": watchReplyModeAuto,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wakeRule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindWatch,
		Name:    "Keyword Wake",
		Enabled: boolPtr(true),
		Action:  watchActionWake,
		Filter:  WatchFilter{Channel: larkxID, Chats: []string{"oc_g"}, Keywords: []string{"紧急"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.mu.Unlock()

	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "seed", Sender: "ou_owner", Owner: true, Text: "背景消息", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	conv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "rule-msg-approval", Sender: "ou_peer", SenderName: "Peer", Text: "请帮我看下这个问题", At: time.Now(), Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "rule-msg-auto", Sender: "ou_peer", SenderName: "Peer", Text: "也帮我看下自动回复", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if conv.On || conv.Anyone {
		t.Fatalf("test requires the conversation /ai switch to stay off: %+v", conv)
	}
	sp.semanticWg.Wait()
	if calls.Load() < 2 {
		t.Fatalf("semantic rules evaluated %d times in a closed conversation, want >= 2", calls.Load())
	}

	ruleTriggers := map[string]*Trigger{}
	for _, tr := range extTriggers(sp, watchSource) {
		if tr.WatchRuleID != "" {
			ruleTriggers[tr.WatchRuleID] = tr
		}
	}
	for _, id := range []string{approvalRule.ID, autoRule.ID} {
		trig := ruleTriggers[id]
		if trig == nil {
			t.Fatalf("rule %s did not fire in a closed conversation", id)
		}
		sp.mu.Lock()
		deliv, ok := sp.larkDeliveryLocked(trig)
		sp.mu.Unlock()
		if !ok || deliv.mode != larkRestricted || deliv.actor != larkMember {
			t.Fatalf("rule %s delivery = %+v, %t; want restricted member", id, deliv, ok)
		}
		if replyOK, err := h.larkxReplyAllowed(&OutboxItem{Trigger: trig.ID}); err != nil || !replyOK {
			t.Fatalf("rule %s queued reply = %t, %v; want allowed", id, replyOK, err)
		}
	}

	// Deterministic keyword wake rules are independent of the switch too.
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "wake-msg", Sender: "ou_peer", SenderName: "Peer", Text: "有紧急事项需要处理", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if _, ok := findWatchTrigger(sp, wakeRule.ID); !ok {
		t.Fatal("deterministic wake rule did not fire in a closed conversation")
	}

	// Directed /aiq still wakes in the closed group and in a closed DM.
	groupAIQ := incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "aiq-group", Sender: "ou_peer", SenderName: "Peer", Text: "@我 /aiq 定向问题", At: time.Now(), Live: true,
		Mentions: []extproto.MessageMention{directedTestMention(t, "@我 /aiq 定向问题", mentionTargetSelf, "@我")},
	}
	if _, _, err := h.fileIncoming(manifest, groupAIQ); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "dm_1", ChatName: "Peer DM", ChatKind: "dm",
		ID: "aiq-dm", Sender: "ou_peer", SenderName: "Peer", Text: "/aiq 私聊问题", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	legacy := extTriggers(sp, larkSource)
	var otherWakes int
	for _, tr := range legacy {
		if tr.LarkRequest != nil && tr.LarkRequest.OtherTrigger {
			otherWakes++
		}
	}
	if otherWakes != 2 {
		t.Fatalf("directed /aiq triggers = %d, want 2: %+v", otherWakes, legacy)
	}

	// Bare /ai remains gated by the off switch in both the group and a DM.
	before := len(extTriggers(sp, larkSource))
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "oc_g", ChatName: "Closed Group", ChatKind: chatGroup,
		ID: "ai-group", Sender: "ou_peer", SenderName: "Peer", Text: "@我 /ai 普通问题", At: time.Now(), Live: true,
		Mentions: []extproto.MessageMention{directedTestMention(t, "@我 /ai 普通问题", mentionTargetSelf, "@我")},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "dm_2", ChatName: "Other DM", ChatKind: "dm",
		ID: "ai-dm", Sender: "ou_peer", SenderName: "Peer", Text: "/ai 私聊普通问题", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	if got := len(extTriggers(sp, larkSource)); got != before {
		t.Fatalf("bare /ai created %d new legacy triggers with the switch off, want 0", got-before)
	}
}

func findWatchTrigger(sp *Super, ruleID string) (*Trigger, bool) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, tr := range sp.st.Triggers {
		if tr.Source == watchSource && tr.Ref == ruleID {
			return tr, true
		}
	}
	return nil, false
}
