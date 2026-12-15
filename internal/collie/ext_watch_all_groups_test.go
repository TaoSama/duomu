package collie

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestWatchRuleAllGroupsValidation(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	providerID := addTestSmallModelProvider(t, h)
	baseSemantic := func() map[string]any {
		return map[string]any{
			"provider_id":   providerID,
			"model":         "m1",
			"filter_prompt": "match updates",
			"llm_prompt":    "draft reply",
			"reply_mode":    watchReplyModeApproval,
		}
	}

	// All groups alone succeeds without chats and clears include_muted.
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:   watchKindRule,
		Name:   "All groups rule",
		Action: watchActionSemantic,
		Filter: WatchFilter{
			Channel:      larkxID,
			Scopes:       []string{watchScopeAllGroups},
			IncludeMuted: true,
		},
		Semantic: baseSemantic(),
	})
	if err != nil {
		t.Fatalf("addWatch all_groups failed: %v", err)
	}
	if !slices.Equal(rule.Filter.Scopes, []string{watchScopeAllGroups}) {
		t.Fatalf("scopes = %v, want [all_groups]", rule.Filter.Scopes)
	}
	if rule.Filter.IncludeMuted {
		t.Fatal("all_groups-only rule must clear include_muted")
	}
	if rule.Filter.IncludeTopicGroups {
		t.Fatal("include_topic_groups must default to false")
	}

	// DM + all_groups clears stale chats, keeps senders and include_topic_groups.
	dmAll, _, err := sp.addWatch(watchCreateSpec{
		Kind:   watchKindRule,
		Name:   "DM plus all groups",
		Action: watchActionSemantic,
		Filter: WatchFilter{
			Channel:            larkxID,
			Scopes:             []string{watchScopeDM, watchScopeAllGroups},
			Chats:              []string{"stale-group"},
			Senders:            []string{"Alice", "Bob"},
			IncludeMuted:       true,
			IncludeTopicGroups: true,
		},
		Semantic: baseSemantic(),
	})
	if err != nil {
		t.Fatalf("addWatch dm+all_groups failed: %v", err)
	}
	if len(dmAll.Filter.Chats) != 0 {
		t.Fatalf("stale chats were not cleared: %v", dmAll.Filter.Chats)
	}
	if !slices.Equal(dmAll.Filter.Senders, []string{"Alice", "Bob"}) {
		t.Fatalf("senders = %v, want [Alice Bob]", dmAll.Filter.Senders)
	}
	if !dmAll.Filter.IncludeMuted || !dmAll.Filter.IncludeTopicGroups {
		t.Fatalf("expected include_muted and include_topic_groups preserved: %+v", dmAll.Filter)
	}

	// Single legacy Scope="all_groups" migrates into Scopes=["all_groups"].
	migrated, _, err := sp.addWatch(watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Single scope all_groups",
		Action:   watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID, Scope: watchScopeAllGroups},
		Semantic: baseSemantic(),
	})
	if err != nil {
		t.Fatalf("single scope all_groups failed: %v", err)
	}
	if migrated.Filter.Scope != "" || !slices.Equal(migrated.Filter.Scopes, []string{watchScopeAllGroups}) {
		t.Fatalf("migrated filter = %+v", migrated.Filter)
	}

	// Non-semantic filters with Scope="all_groups" also clear Chats uniformly in normalizeWatchFilter.
	normSingle, _, err := normalizeWatchFilter(WatchFilter{
		Channel: larkxID,
		Scope:   watchScopeAllGroups,
		Chats:   []string{"oc_stale"},
	})
	if err != nil {
		t.Fatalf("normalizeWatchFilter single all_groups failed: %v", err)
	}
	if len(normSingle.Chats) != 0 {
		t.Fatalf("expected Chats cleared for Scope=all_groups, got %v", normSingle.Chats)
	}

	// Switching from all_groups back to dm clears include_topic_groups.
	updated, found, err := sp.updateWatch(dmAll.ID, watchUpdateSpec{
		Filter: &WatchFilter{
			Channel:            larkxID,
			Scopes:             []string{watchScopeDM},
			IncludeTopicGroups: true,
		},
	})
	if !found || err != nil {
		t.Fatalf("updateWatch to dm: found=%v err=%v", found, err)
	}
	if updated.Filter.IncludeTopicGroups {
		t.Fatal("include_topic_groups must be cleared when all_groups is removed")
	}

	// Conflicting group + all_groups is rejected.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:   watchKindRule,
		Name:   "Conflicting group scopes",
		Action: watchActionSemantic,
		Filter: WatchFilter{
			Channel: larkxID,
			Scopes:  []string{watchScopeGroup, watchScopeAllGroups},
			Chats:   []string{"oc_1"},
		},
		Semantic: baseSemantic(),
	}); err == nil {
		t.Fatal("expected error when both group and all_groups are selected")
	}

	// Existing validation: group without chats and empty scopes still fail.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Empty group chats",
		Action:   watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}},
		Semantic: baseSemantic(),
	}); err == nil {
		t.Fatal("expected error for group scope with empty chats")
	}
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Empty scopes",
		Action:   watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID},
		Semantic: baseSemantic(),
	}); err == nil {
		t.Fatal("expected error for empty scopes")
	}
}

func TestWatchRuleAllGroupsMatchingMatrix(t *testing.T) {
	tests := []struct {
		name               string
		scopes             []string
		chats              []string
		includeMuted       bool
		includeTopicGroups bool
		ev                 IngressEvent
		want               bool
	}{
		{
			name:   "all_groups matches normal group",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_normal", ChatKind: chatGroup},
			want:   true,
		},
		{
			name:   "all_groups matches thread reply inside ordinary group",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_normal", ChatKind: chatGroup, Topic: "m_root", RootID: "m_root"},
			want:   true,
		},
		{
			name:   "all_groups excludes muted group",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_muted", ChatKind: chatGroup, ChatMuted: true},
			want:   false,
		},
		{
			name:         "dm+all_groups still excludes muted group even when include_muted is set for dm",
			scopes:       []string{watchScopeDM, watchScopeAllGroups},
			includeMuted: true,
			ev:           IngressEvent{Channel: larkxID, Chat: "g_muted", ChatKind: chatGroup, ChatMuted: true},
			want:         false,
		},
		{
			name:         "dm+all_groups allows muted dm when include_muted is set",
			scopes:       []string{watchScopeDM, watchScopeAllGroups},
			includeMuted: true,
			ev:           IngressEvent{Channel: larkxID, Chat: "dm_muted", ChatKind: watchScopeDM, ChatMuted: true},
			want:         true,
		},
		{
			name:   "all_groups excludes folded group even if not muted",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_folded", ChatKind: chatGroup, ChatFolded: true},
			want:   false,
		},
		{
			name:   "all_groups excludes topic group by default",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_topic", ChatKind: chatGroup, ChatTopicGroup: true},
			want:   false,
		},
		{
			name:               "all_groups matches topic group when opted in",
			scopes:             []string{watchScopeAllGroups},
			includeTopicGroups: true,
			ev:                 IngressEvent{Channel: larkxID, Chat: "g_topic", ChatKind: chatGroup, ChatTopicGroup: true},
			want:               true,
		},
		{
			name:               "all_groups still excludes muted topic group when opted in",
			scopes:             []string{watchScopeAllGroups},
			includeTopicGroups: true,
			ev:                 IngressEvent{Channel: larkxID, Chat: "g_topic_muted", ChatKind: chatGroup, ChatTopicGroup: true, ChatMuted: true},
			want:               false,
		},
		{
			name:               "all_groups still excludes folded topic group when opted in",
			scopes:             []string{watchScopeAllGroups},
			includeTopicGroups: true,
			ev:                 IngressEvent{Channel: larkxID, Chat: "g_topic_folded", ChatKind: chatGroup, ChatTopicGroup: true, ChatFolded: true},
			want:               false,
		},
		{
			name:   "all_groups does not match dm",
			scopes: []string{watchScopeAllGroups},
			ev:     IngressEvent{Channel: larkxID, Chat: "dm_1", ChatKind: watchScopeDM},
			want:   false,
		},
		{
			name:   "existing explicit group rule keeps matching explicitly picked topic group",
			scopes: []string{watchScopeGroup},
			chats:  []string{"g_topic"},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_topic", ChatKind: chatGroup, ChatTopicGroup: true},
			want:   true,
		},
		{
			name:   "existing explicit group rule keeps matching explicitly picked folded unmuted group",
			scopes: []string{watchScopeGroup},
			chats:  []string{"g_folded"},
			ev:     IngressEvent{Channel: larkxID, Chat: "g_folded", ChatKind: chatGroup, ChatFolded: true},
			want:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rule := &ExtWatchRule{
				Action: watchActionSemantic,
				Filter: WatchFilter{
					Channel:            larkxID,
					Scopes:             tc.scopes,
					Chats:              tc.chats,
					IncludeMuted:       tc.includeMuted,
					IncludeTopicGroups: tc.includeTopicGroups,
				},
				Semantic: map[string]any{
					"filter_prompt": "match",
					"reply_mode":    watchReplyModeApproval,
				},
			}
			got := watchRuleAllowed(tc.ev, rule) && rule.Filter.matches(tc.ev, nil)
			if got != tc.want {
				t.Fatalf("match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWatchRuleAllGroupsIngressIgnoreAndAppReadRefresh(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	providerID := addTestSmallModelProvider(t, h)
	manifest := fakeManifest(larkxID, "archive")
	run := &extRun{man: manifest}

	var mu sync.Mutex
	var seen []string
	sp.SetIngressSemanticHook(func(_ context.Context, r ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
		mu.Lock()
		seen = append(seen, r.Name+":"+ev.Chat+":"+ev.MsgID)
		mu.Unlock()
		return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "checked", LatencyMs: 5}, nil
	})

	// Explicit ignore rule on a blacklisted group must always win over all_groups.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:   watchKindWatch,
		Name:   "Blocked external group",
		Action: watchActionIgnore,
		Filter: WatchFilter{Channel: larkxID, Chats: []string{"g_banned"}},
	}); err != nil {
		t.Fatalf("add ignore rule: %v", err)
	}

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "default",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeAllGroups}},
		Semantic: map[string]any{
			"provider_id": providerID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "draft",
			"reply_mode": watchReplyModeApproval,
		},
	}); err != nil {
		t.Fatalf("add default all_groups rule: %v", err)
	}

	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "with_topics",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter: WatchFilter{
			Channel:            larkxID,
			Scopes:             []string{watchScopeAllGroups},
			IncludeTopicGroups: true,
		},
		Semantic: map[string]any{
			"provider_id": providerID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "draft",
			"reply_mode": watchReplyModeApproval,
		},
	}); err != nil {
		t.Fatalf("add topic-inclusive all_groups rule: %v", err)
	}

	now := time.Now().Format(time.RFC3339)
	tTrue := true
	tFalse := false
	deliver := func(m extproto.Message) {
		t.Helper()
		m.At = now
		m.Sender = "u_colleague"
		m.SenderName = "Colleague"
		m.Text = "release summary"
		if err := h.received(context.Background(), run, m); err != nil {
			t.Fatalf("received %s: %v", m.ID, err)
		}
	}

	deliver(extproto.Message{ID: "m_norm", ChatID: "g_norm", Chat: "Normal Group", ChatKind: chatGroup, Muted: &tFalse, Folded: &tFalse, TopicGroup: &tFalse})
	deliver(extproto.Message{ID: "m_muted", ChatID: "g_muted", Chat: "Muted Group", ChatKind: chatGroup, Muted: &tTrue, Folded: &tFalse, TopicGroup: &tFalse})
	deliver(extproto.Message{ID: "m_folded", ChatID: "g_folded", Chat: "Folded Group", ChatKind: chatGroup, Muted: &tFalse, Folded: &tTrue, TopicGroup: &tFalse})
	deliver(extproto.Message{ID: "m_topic", ChatID: "g_topic", Chat: "Topic Group", ChatKind: chatGroup, Muted: &tFalse, Folded: &tFalse, TopicGroup: &tTrue})
	deliver(extproto.Message{ID: "m_banned", ChatID: "g_banned", Chat: "Banned Group", ChatKind: chatGroup, Muted: &tFalse, Folded: &tFalse, TopicGroup: &tFalse})
	sp.semanticWg.Wait()

	mu.Lock()
	gotFirst := slices.Clone(seen)
	seen = nil
	mu.Unlock()
	slices.Sort(gotFirst)
	wantFirst := []string{
		"default:g_norm:m_norm",
		"with_topics:g_norm:m_norm",
		"with_topics:g_topic:m_topic",
	}
	if !slices.Equal(gotFirst, wantFirst) {
		t.Fatalf("first wave seen = %v, want %v", gotFirst, wantFirst)
	}

	// Periodic appRead flips g_norm -> folded, g_muted -> unmuted, g_topic -> folded.
	h.store.appRead(larkxID, map[string]extproto.ChatRead{
		"g_norm":  {Folded: &tTrue},
		"g_muted": {Muted: &tFalse},
		"g_topic": {Folded: &tTrue},
	})
	deliver(extproto.Message{ID: "m_norm_2", ChatID: "g_norm", Chat: "Normal Group", ChatKind: chatGroup})
	deliver(extproto.Message{ID: "m_muted_2", ChatID: "g_muted", Chat: "Muted Group", ChatKind: chatGroup})
	deliver(extproto.Message{ID: "m_topic_2", ChatID: "g_topic", Chat: "Topic Group", ChatKind: chatGroup})
	sp.semanticWg.Wait()

	mu.Lock()
	gotSecond := slices.Clone(seen)
	mu.Unlock()
	slices.Sort(gotSecond)
	wantSecond := []string{
		"default:g_muted:m_muted_2",
		"with_topics:g_muted:m_muted_2",
	}
	if !slices.Equal(gotSecond, wantSecond) {
		t.Fatalf("after appRead refresh seen = %v, want %v", gotSecond, wantSecond)
	}
}
