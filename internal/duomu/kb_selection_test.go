package duomu

import "testing"

func TestKBSelectionLayerSemantics(t *testing.T) {
	sel := newKBSelection(defaultKBRules())

	// A direct message matches the dm layer (enabled) and is stored.
	dm := sel.Evaluate(kbEvent{ChatKind: "dm"})
	if !dm.Store || dm.Rule != "dm" {
		t.Fatalf("dm decision = %+v, want stored via dm", dm)
	}

	// A group chat is blocked by its default-off layer without falling through.
	group := sel.Evaluate(kbEvent{ChatKind: "group"})
	if group.Store {
		t.Fatalf("group must be blocked by its default-off layer, got %+v", group)
	}

	// A mention lands in the first layer; with mentions enabled it is stored.
	mention := sel.Evaluate(kbEvent{ChatKind: "group", Mentioned: true})
	if !mention.Store {
		t.Fatalf("mentioned group message should be stored, got %+v", mention)
	}

	// Turning every rule in the mentions+mine layer off blocks at that layer.
	rules := defaultKBRules()
	rules.ChatRules[kbRuleMentions] = kbChatRule{Enabled: false}
	rules.ChatRules[kbRuleMine] = kbChatRule{Enabled: false, Context: kbMineContextDefault}
	blocked := newKBSelection(rules).Evaluate(kbEvent{ChatKind: "group", Mentioned: true, Mine: true})
	if blocked.Store {
		t.Fatalf("all-off first layer must block without falling through, got %+v", blocked)
	}
}

func TestKBSelectionOverrideWins(t *testing.T) {
	rules := defaultKBRules()
	rules.Overrides = []kbOverride{{Source: "ext:larkx", Ref: "conv-secret", Mode: "skip"}}
	sel := newKBSelection(rules)
	got := sel.Evaluate(kbEvent{Source: "ext:larkx", Ref: "conv-secret", ChatKind: "dm", Mentioned: true})
	if got.Read || got.Store {
		t.Fatalf("skip override must win over every layer, got %+v", got)
	}
}

func TestKBSelectionDocNoImplicitExpiry(t *testing.T) {
	sel := newKBSelection(defaultKBRules())
	got := sel.EvaluateDoc(kbEvent{Source: "x", Ref: "d1", IsDoc: true, DocSignals: map[string]bool{kbRuleAuthored: true}})
	if !got.Store || got.Days != 0 {
		t.Fatalf("docs default to retention, got %+v", got)
	}
}

func TestKBSelectionAttachmentCapped(t *testing.T) {
	rules := defaultKBRules()
	rules.Retention.TextDays = 10
	rules.Retention.AttachmentDays = 30
	sel := newKBSelection(rules)
	if got := sel.attachmentDays(10); got != 10 {
		t.Fatalf("attachment days must cap at text days, got %d", got)
	}
}

// TestKBSelectionDocDisabledLayerBlocks locks P1-13: signals are collected as
// facts first, so a matching layer whose rules are all switched off must block
// the document instead of falling through to a lower layer.
func TestKBSelectionDocDisabledLayerBlocks(t *testing.T) {
	rules := defaultKBRules()
	rules.DocRules[kbRuleMentions] = kbDocRule{Enabled: false}
	rules.DocRules[kbRuleCommentMentions] = kbDocRule{Enabled: false}
	sel := newKBSelection(rules)
	got := sel.EvaluateDoc(kbEvent{
		Source: "x", Ref: "d2", IsDoc: true,
		DocSignals: map[string]bool{kbRuleMentions: true, kbRuleAuthored: true},
	})
	if got.Store {
		t.Fatalf("an all-off first doc layer must block without falling through, got %+v", got)
	}
}

func TestKBSelectionCollapsedFactReachesRule(t *testing.T) {
	rules := defaultKBRules()
	rules.ChatRules[kbRuleCollapsed] = kbChatRule{Enabled: true}
	sel := newKBSelection(rules)
	got := sel.Evaluate(kbEvent{ChatKind: "group", Collapsed: true})
	if !got.Store || got.Rule != "collapsed" {
		t.Fatalf("collapsed fact must drive its collection rule, got %+v", got)
	}
}

// TestKBSelectionNearMineDrivesMineRule locks the context-window fact: no
// production adapter currently computes a sliding window, so NearMine stays
// false on the hot path, but an adapter that does provide it must be treated
// exactly like an own message by the mine layer.
func TestKBSelectionNearMineDrivesMineRule(t *testing.T) {
	sel := newKBSelection(defaultKBRules())
	got := sel.Evaluate(kbEvent{ChatKind: "group", NearMine: true})
	if !got.Store || got.Rule != "mine" {
		t.Fatalf("a message inside the mine window must match the mine rule, got %+v", got)
	}
}

func TestKBSelectionTopicGroupUsesConversationMode(t *testing.T) {
	rules := defaultKBRules()
	rules.ChatRules[kbRuleGroup] = kbChatRule{Enabled: true, Days: 12}
	sel := newKBSelection(rules)
	m := fakeManifest(larkxID, "receive")
	markedTopicGroup := true
	for _, tc := range []struct {
		name string
		in   incomingMsg
		want kbDecision
	}{
		{
			name: "topic reply in regular group",
			in:   incomingMsg{Chat: "regular", ChatKind: chatGroup, Topic: "thread", RootID: "root"},
			want: kbDecision{Rule: kbRuleGroup, Read: true, Store: true, Days: 12},
		},
		{
			name: "topic group without a thread id",
			in:   incomingMsg{Chat: "topics", ChatKind: chatGroup, TopicGroup: &markedTopicGroup},
			want: kbDecision{Rule: kbRuleTopicGroup + ":off"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conv := inboxConversation(m, tc.in, nil, "")
			ingress := buildIngressEvent(conv, tc.in, tc.in.Topic, false, true, false, nil)
			ev := kbIngressEvent(ingress, false)
			if got := sel.Evaluate(ev); got != tc.want {
				t.Fatalf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}

	rules.ChatRules[kbRuleTopicGroup] = kbChatRule{Enabled: true}
	topic := kbEvent{ChatKind: chatGroup, TopicGroup: true, Collapsed: true}
	if got := sel.Evaluate(topic); got != (kbDecision{Rule: kbRuleTopicGroup, Read: true, Store: true}) {
		t.Fatalf("topic rule should win before folded, got %+v", got)
	}
	topic.Muted = true
	if got := sel.Evaluate(topic); got != (kbDecision{Rule: kbRuleMuted + ":off"}) {
		t.Fatalf("muted rule should win before topic group, got %+v", got)
	}
}
