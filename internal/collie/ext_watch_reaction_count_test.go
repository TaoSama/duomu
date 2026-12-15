package collie

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func reactionCountRuleSpec(triggerKey string, minCount int, reactors []string, scopes, chats []string) watchCreateSpec {
	sem := map[string]any{
		"filter_mode":          watchFilterModeReactionCount,
		"reaction_trigger_key": triggerKey,
		"reaction_min_count":   minCount,
		"exec_mode":            watchExecModeReaction,
		"reaction_key":         triggerKey,
		"reply_mode":           watchReplyModeAuto,
	}
	if len(reactors) > 0 {
		sem["reaction_reactors"] = reactors
	}
	return watchCreateSpec{
		Kind:     watchKindRule,
		Name:     "Follow Likes",
		Enabled:  boolPtr(true),
		Action:   watchActionSemantic,
		Filter:   WatchFilter{Channel: larkxID, Scopes: scopes, Chats: chats},
		Semantic: sem,
	}
}

func TestWatchReactionCountValidationAndReadiness(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	rule, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, []string{" Alice ", "Bob", "Alice"}, []string{watchScopeDM, watchScopeGroup}, []string{"Team Group"}))
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseWatchSemanticConfig(rule.Semantic)
	if cfg.filterMode() != watchFilterModeReactionCount || !cfg.isDirectFilter() || !directFilterReady(cfg) {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if cfg.ReactionTriggerKey != "THUMBSUP" || cfg.ReactionMinCount != 3 {
		t.Fatalf("unexpected trigger config: %+v", cfg)
	}
	if len(cfg.ReactionReactors) != 2 || cfg.ReactionReactors[0] != "Alice" || cfg.ReactionReactors[1] != "Bob" {
		t.Fatalf("reactors not normalized: %+v", cfg.ReactionReactors)
	}
	if ready := sp.semanticReadiness(); ready[rule.ID] != "" {
		t.Fatalf("reaction_count rule must be ready without small model, got %q", ready[rule.ID])
	}

	// Reject invalid configurations.
	badCases := []struct {
		name string
		spec watchCreateSpec
	}{
		{"missing key", reactionCountRuleSpec("", 3, nil, []string{watchScopeDM}, nil)},
		{"invalid key", reactionCountRuleSpec("bad key", 3, nil, []string{watchScopeDM}, nil)},
		{"zero count", reactionCountRuleSpec("THUMBSUP", 0, nil, []string{watchScopeDM}, nil)},
		{"non-larkx channel", func() watchCreateSpec {
			s := reactionCountRuleSpec("THUMBSUP", 3, nil, []string{watchScopeDM}, nil)
			s.Filter.Channel = "fake"
			return s
		}()},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := sp.addWatch(tc.spec); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestExtWatchReactionCountTriggerDedupAndWhitelist(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, true, false)
	allowlist := []string{"Alice", "Bob", "Carol", "u_dave"}
	rule, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, allowlist, []string{watchScopeDM, watchScopeGroup}, []string{"Team Group"}))
	if err != nil {
		t.Fatal(err)
	}
	run := h.runs[larkxID]

	// New message alone must not trigger a reaction_count rule.
	if _, _, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
		Chat: "g_team", ChatName: "Team Group", ChatKind: watchScopeGroup,
		ID: "m_100", Sender: "u_pm", SenderName: "PM", Text: "Release notes", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 0 {
		t.Fatalf("message ingress must not fire reaction_count rule: %+v", got)
	}

	sendReact := func(chatID, chatName, chatKind, msgID, key string, count int, mine, owner bool, reactors []extproto.ReactionActor) {
		t.Helper()
		err := h.receivedReaction(context.Background(), run, extproto.ReactionEvent{
			ChatID: chatID, Chat: chatName, ChatKind: chatKind,
			MessageID: msgID, Sender: "u_pm", SenderName: "PM", MessageOwner: owner,
			Preview: "Release notes", At: time.Now().UTC().Format(time.RFC3339),
			Key: key, Count: count, Mine: mine, Reactors: reactors,
		})
		if err != nil {
			t.Fatal(err)
		}
		sp.semanticWg.Wait()
	}

	// 2 allowlisted + 1 outsider = 3 total, only 2 matching -> must NOT trigger or claim hit.
	sendReact("g_team", "Team Group", watchScopeGroup, "m_100", "THUMBSUP", 3, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_out", Name: "Outsider"},
	})
	if got := calls(); len(got) != 0 {
		t.Fatalf("below allowlist threshold must not react: %+v", got)
	}

	// Duplicate reactor entry must not be double-counted.
	sendReact("g_team", "Team Group", watchScopeGroup, "m_100", "THUMBSUP", 3, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
	})
	if got := calls(); len(got) != 0 {
		t.Fatalf("duplicate reactor must not reach threshold: %+v", got)
	}

	// 3rd allowlisted person (matched by ID u_dave) -> triggers and reacts ONCE.
	sendReact("g_team", "Team Group", watchScopeGroup, "m_100", "THUMBSUP", 4, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_out", Name: "Outsider"},
		{ID: "u_dave", Name: "Dave"},
	})
	got := calls()
	if len(got) != 1 || got[0].ChatID != "g_team" || got[0].MessageID != "m_100" || got[0].Key != "THUMBSUP" {
		t.Fatalf("expected 1 THUMBSUP reaction on m_100, got %+v", got)
	}
	waitFor(t, "reaction count hit recorded as auto reply", func() bool {
		stats, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
		return err == nil && stats[rule.ID].Matched == 1 && stats[rule.ID].AutoReplied == 1
	})

	// 4th allowlisted person arrives -> dedup skips, still only 1 reaction.
	sendReact("g_team", "Team Group", watchScopeGroup, "m_100", "THUMBSUP", 5, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
		{ID: "u_dave", Name: "Dave"},
		{ID: "u_out", Name: "Outsider"},
	})
	if got := calls(); len(got) != 1 {
		t.Fatalf("subsequent reactions must not duplicate, got %+v", got)
	}

	// Owner already reacted manually (mine=true) -> must skip without calling Feishu.
	sendReact("g_team", "Team Group", watchScopeGroup, "m_101", "THUMBSUP", 4, true, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
		{ID: "u_me", Name: "Me"},
	})
	if got := calls(); len(got) != 1 {
		t.Fatalf("already-liked message must not react again: %+v", got)
	}
	hits, err := sp.listWatchHits(rule.ID, watchVerdictSkip, "all", 10)
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Summary, "已点过") {
		t.Fatalf("expected skip ledger for mine=true, got %+v err=%v", hits, err)
	}

	// Unlisted group -> ignored.
	sendReact("g_other", "Other Group", watchScopeGroup, "m_102", "THUMBSUP", 3, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
	})
	if got := calls(); len(got) != 1 {
		t.Fatalf("unlisted group must not trigger: %+v", got)
	}

	// Owner's own message -> skipped by default (IncludeSelf=false).
	sendReact("g_team", "Team Group", watchScopeGroup, "m_103", "THUMBSUP", 3, false, true, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
	})
	if got := calls(); len(got) != 1 {
		t.Fatalf("self-authored message must not trigger by default: %+v", got)
	}

	// DM scope works even when conversation was not previously stored in hub.
	sendReact("dm_new", "Alice", watchScopeDM, "m_104", "THUMBSUP", 3, false, false, []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
	})
	if got := calls(); len(got) != 2 || got[1].ChatID != "dm_new" || got[1].MessageID != "m_104" {
		t.Fatalf("expected DM reaction on m_104, got %+v", got)
	}
}

func TestExtWatchReactionCountDedupsAcrossRules(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, true, false)
	// Existing message-based rule reacts with THUMBSUP on "shipped".
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Exact Like", Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"Team Group"}},
		Semantic: map[string]any{
			"filter_mode": watchFilterModeExact, "filter_exact": "shipped",
			"exec_mode": watchExecModeReaction, "reaction_key": "THUMBSUP", "reply_mode": watchReplyModeAuto,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, nil, []string{watchScopeGroup}, []string{"Team Group"})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
		Chat: "g_team", ChatName: "Team Group", ChatKind: watchScopeGroup,
		ID: "m_200", Sender: "u_1", SenderName: "Alice", Text: "shipped", At: time.Now(), Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 1 {
		t.Fatalf("expected first rule to react once, got %+v", got)
	}

	// Reaction-count rule also matches m_200 -> shared reaction claim prevents second Feishu call.
	if err := h.receivedReaction(context.Background(), h.runs[larkxID], extproto.ReactionEvent{
		ChatID: "g_team", Chat: "Team Group", ChatKind: watchScopeGroup,
		MessageID: "m_200", Sender: "u_1", SenderName: "Alice", Preview: "shipped",
		At: time.Now().UTC().Format(time.RFC3339), Key: "THUMBSUP", Count: 3, Mine: false,
		Reactors: []extproto.ReactionActor{{ID: "u_1", Name: "Alice"}, {ID: "u_2", Name: "Bob"}, {ID: "u_3", Name: "Carol"}},
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 1 {
		t.Fatalf("cross-rule dedup failed, got %+v", got)
	}
}

func TestExtWatchReactionThresholdsPushedInChannelSettings(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capWorking)
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	settingsCh := make(chan extproto.ChannelSettings, 8)
	local := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSettings {
			var s extproto.ChannelSettings
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, err
			}
			settingsCh <- s
		}
		return struct{}{}, nil
	}, nil)
	go local.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	rule, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, nil, []string{watchScopeDM}, nil))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-settingsCh:
		if s.WatchReactions["THUMBSUP"] != 3 {
			t.Fatalf("watch_reactions after add = %+v", s.WatchReactions)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for channel.settings after addWatch")
	}

	off := false
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-settingsCh:
		if len(s.WatchReactions) != 0 {
			t.Fatalf("watch_reactions after disable = %+v, want empty", s.WatchReactions)
		}
		if s.WatchReactionScope != nil {
			t.Fatalf("watch_reaction_scope after disable = %+v, want nil", s.WatchReactionScope)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for channel.settings after disable")
	}
}

func TestExtWatchReactionCountRespectsIgnoreRulesAndMessageCreatedAt(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, true, false)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Explicit ignore rule suppresses reactions in Blocked Group.
	if _, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "Ignore Blocked Group", Enabled: boolPtr(true), Action: watchActionIgnore,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"Blocked Group"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, nil, []string{watchScopeGroup}, []string{"Blocked Group", "Team Group"})); err != nil {
		t.Fatal(err)
	}

	reactors := []extproto.ReactionActor{
		{ID: "u_1", Name: "Alice"},
		{ID: "u_2", Name: "Bob"},
		{ID: "u_3", Name: "Carol"},
	}

	// 1. Blocked Group is suppressed by ignore rule.
	if err := h.receivedReaction(context.Background(), h.runs[larkxID], extproto.ReactionEvent{
		ChatID: "g_blocked", Chat: "Blocked Group", ChatKind: watchScopeGroup,
		MessageID: "m_blk", Sender: "u_pm", SenderName: "PM", Preview: "ignore me",
		MessageAt: now.Add(time.Minute).Format(time.RFC3339),
		At:        now.Add(2 * time.Minute).Format(time.RFC3339),
		Key:       "THUMBSUP", Count: 3, Mine: false, Reactors: reactors,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 0 {
		t.Fatalf("expected ignore rule to suppress reaction, got %+v", got)
	}

	// 2. Message created BEFORE rule.CreatedAt does not trigger retroactively.
	if err := h.receivedReaction(context.Background(), h.runs[larkxID], extproto.ReactionEvent{
		ChatID: "g_team", Chat: "Team Group", ChatKind: watchScopeGroup,
		MessageID: "m_old", Sender: "u_pm", SenderName: "PM", Preview: "old msg",
		MessageAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
		At:        now.Add(2 * time.Minute).Format(time.RFC3339),
		Key:       "THUMBSUP", Count: 3, Mine: false, Reactors: reactors,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 0 {
		t.Fatalf("expected pre-rule message not to trigger, got %+v", got)
	}

	// 3. Message created AFTER rule.CreatedAt still triggers when liked 2 hours later.
	now = now.Add(2 * time.Hour)
	if err := h.receivedReaction(context.Background(), h.runs[larkxID], extproto.ReactionEvent{
		ChatID: "g_team", Chat: "Team Group", ChatKind: watchScopeGroup,
		MessageID: "m_late_like", Sender: "u_pm", SenderName: "PM", Preview: "fresh msg liked later",
		MessageAt: now.Add(-90 * time.Minute).Format(time.RFC3339),
		At:        now.Format(time.RFC3339),
		Key:       "THUMBSUP", Count: 3, Mine: false, Reactors: reactors,
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 1 || got[0].MessageID != "m_late_like" {
		t.Fatalf("expected post-rule message liked later to trigger once, got %+v", got)
	}
}

func TestExtWatchReactionCountLinkedTimerDeadlineAndScope(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, true, false)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Active rule with DM + explicit chat -> verify conservative scope union.
	rule, _, err := sp.addWatch(reactionCountRuleSpec("THUMBSUP", 3, nil, []string{watchScopeDM, watchScopeGroup}, []string{"Team Group"}))
	if err != nil {
		t.Fatal(err)
	}
	thresholds, scope := sp.watchReactionSettings(larkxID)
	if thresholds["THUMBSUP"] != 3 || scope == nil || !scope.DM || scope.AllGroups || len(scope.Chats) != 1 || scope.Chats[0] != "Team Group" {
		t.Fatalf("unexpected watchReactionSettings: thresholds=%+v scope=%+v", thresholds, scope)
	}

	// Attach a linked timer whose NextRun is already past -> rule becomes ineligible.
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, &Timer{
		ID:            "tm_link",
		Enabled:       true,
		NextRun:       now.Add(-time.Minute),
		LinkedWatchID: rule.ID,
	})
	for _, w := range sp.watches {
		if w.ID == rule.ID {
			w.LinkedTimerID = "tm_link"
		}
	}
	sp.mu.Unlock()

	if thresholds, scope := sp.watchReactionSettings(larkxID); len(thresholds) != 0 || scope != nil {
		t.Fatalf("expected expired linked timer to clear watchReactionSettings, got %+v %+v", thresholds, scope)
	}
	if err := h.receivedReaction(context.Background(), h.runs[larkxID], extproto.ReactionEvent{
		ChatID: "g_team", Chat: "Team Group", ChatKind: watchScopeGroup,
		MessageID: "m_expired_timer", Sender: "u_pm", SenderName: "PM", Preview: "late",
		MessageAt: now.Format(time.RFC3339),
		At:        now.Format(time.RFC3339),
		Key:       "THUMBSUP", Count: 3, Mine: false,
		Reactors: []extproto.ReactionActor{{ID: "u_1", Name: "Alice"}, {ID: "u_2", Name: "Bob"}, {ID: "u_3", Name: "Carol"}},
	}); err != nil {
		t.Fatal(err)
	}
	sp.semanticWg.Wait()
	if got := calls(); len(got) != 0 {
		t.Fatalf("expected past linked timer to block reaction rule, got %+v", got)
	}
}

func TestExtWatchReactionCountTotalAndAllowlistThreshold(t *testing.T) {
	sp, h, calls := newReactionRuleHub(t, true, false)

	// Validation: reject malformed, > total, or without allowlist.
	invalidSpecs := []struct {
		name string
		mod  func(*watchCreateSpec)
	}{
		{"zero reactor min", func(s *watchCreateSpec) { s.Semantic["reaction_reactor_min_count"] = 0 }},
		{"negative reactor min", func(s *watchCreateSpec) { s.Semantic["reaction_reactor_min_count"] = -1 }},
		{"fractional reactor min", func(s *watchCreateSpec) { s.Semantic["reaction_reactor_min_count"] = 1.5 }},
		{"string reactor min", func(s *watchCreateSpec) { s.Semantic["reaction_reactor_min_count"] = "1" }},
		{"exceeds total", func(s *watchCreateSpec) {
			s.Semantic["reaction_min_count"] = 2
			s.Semantic["reaction_reactor_min_count"] = 3
		}},
		{"without allowlist", func(s *watchCreateSpec) {
			delete(s.Semantic, "reaction_reactors")
			s.Semantic["reaction_reactor_min_count"] = 1
		}},
	}
	for _, tc := range invalidSpecs {
		t.Run(tc.name, func(t *testing.T) {
			spec := reactionCountRuleSpec("THUMBSUP", 2, []string{"Alice", "Bob"}, []string{watchScopeDM, watchScopeAllGroups}, nil)
			tc.mod(&spec)
			if _, _, err := sp.addWatch(spec); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	// Valid rule: total >= 2 AND at least 1 reactor in allowlist.
	spec := reactionCountRuleSpec("THUMBSUP", 2, []string{"Alice", "Bob"}, []string{watchScopeDM, watchScopeAllGroups}, nil)
	spec.Semantic["reaction_reactor_min_count"] = 1
	rule, _, err := sp.addWatch(spec)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parseWatchSemanticConfig(rule.Semantic)
	if cfg.ReactionMinCount != 2 || cfg.ReactionReactorMinCount != 1 || cfg.effectiveReactionReactorMinCount() != 1 || !directFilterReady(cfg) {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	thresholds, scope := sp.watchReactionSettings(larkxID)
	if thresholds["THUMBSUP"] != 2 || scope == nil || !scope.DM || !scope.AllGroups || scope.IncludeTopicGroups {
		t.Fatalf("unexpected watchReactionSettings: thresholds=%+v scope=%+v", thresholds, scope)
	}

	run := h.runs[larkxID]
	send := func(msgID string, count int, mine bool, reactors []extproto.ReactionActor) {
		t.Helper()
		if err := h.receivedReaction(context.Background(), run, extproto.ReactionEvent{
			ChatID: "g_any", Chat: "Any Group", ChatKind: watchScopeGroup,
			MessageID: msgID, Sender: "u_pm", SenderName: "PM", Preview: "update",
			At:  time.Now().UTC().Format(time.RFC3339),
			Key: "THUMBSUP", Count: count, Mine: mine, Reactors: reactors,
		}); err != nil {
			t.Fatal(err)
		}
		sp.semanticWg.Wait()
	}

	// 1. 1 allowlist reactor alone (total=1 < 2) -> must NOT trigger.
	send("m_only_one_list", 1, false, []extproto.ReactionActor{{ID: "u_a", Name: "Alice"}})
	if got := calls(); len(got) != 0 {
		t.Fatalf("1 allowlist reactor alone must not trigger: %+v", got)
	}

	// 2. 2 outsiders (total=2, list=0 < 1) -> must NOT trigger.
	send("m_two_outsiders", 2, false, []extproto.ReactionActor{
		{ID: "u_x", Name: "Outsider1"},
		{ID: "u_y", Name: "Outsider2"},
	})
	if got := calls(); len(got) != 0 {
		t.Fatalf("2 outsiders must not trigger: %+v", got)
	}

	// 3. Same message later gets 3rd like from allowlist member -> MUST trigger once!
	send("m_two_outsiders", 3, false, []extproto.ReactionActor{
		{ID: "u_x", Name: "Outsider1"},
		{ID: "u_y", Name: "Outsider2"},
		{ID: "u_a", Name: "Alice"},
	})
	if got := calls(); len(got) != 1 || got[0].MessageID != "m_two_outsiders" {
		t.Fatalf("expected trigger once allowlist member joined, got %+v", got)
	}

	// 4. 1 allowlist + 1 outsider (total=2, list=1) -> MUST trigger once, and 3rd like dedups.
	send("m_one_plus_one", 2, false, []extproto.ReactionActor{
		{ID: "u_b", Name: "Bob"},
		{ID: "u_x", Name: "Outsider1"},
	})
	send("m_one_plus_one", 3, false, []extproto.ReactionActor{
		{ID: "u_b", Name: "Bob"},
		{ID: "u_x", Name: "Outsider1"},
		{ID: "u_a", Name: "Alice"},
	})
	if got := calls(); len(got) != 2 || got[1].MessageID != "m_one_plus_one" {
		t.Fatalf("expected 1 allowlist + 1 outsider to trigger once and dedup, got %+v", got)
	}
	hits, err := sp.listWatchHits(rule.ID, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	foundSummary := false
	for _, h := range hits {
		if strings.Contains(h.MsgKey, "m_one_plus_one") && strings.Contains(h.Summary, "共 2 人（含名单 1 人：Bob") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatalf("expected summary showing total and allowlist count, got %+v", hits)
	}

	// 5. Already reacted by self (mine=true) -> skipped.
	send("m_self_reacted", 2, true, []extproto.ReactionActor{
		{ID: "u_a", Name: "Alice"},
		{ID: "u_me", Name: "Me"},
	})
	if got := calls(); len(got) != 2 {
		t.Fatalf("mine=true must skip reaction, got %+v", got)
	}
}
