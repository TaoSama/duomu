package duomu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func regexRuleSpec(pattern string) watchCreateSpec {
	return watchCreateSpec{
		Kind: "rule", Name: "Regex Filter", Enabled: boolPtr(true), Action: "semantic",
		Filter: WatchFilter{Channel: "larkx", Scopes: []string{"group"}, Chats: []string{"oc_duty"}},
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": pattern,
			"llm_prompt": "read guide.md and draft reply", "reply_mode": "approval",
		},
	}
}

func TestWatchRegexSemanticConfigParseAndSanitize(t *testing.T) {
	if got := (WatchSemanticConfig{}).filterMode(); got != watchFilterModeLLM {
		t.Fatalf("empty filter mode = %q, want llm", got)
	}
	cfg := parseWatchSemanticConfig(map[string]any{
		"filter_mode": " REGEX ", "filter_pattern": " ^/help ", "filter_prompt": "prompt",
	})
	if cfg.FilterMode != watchFilterModeRegex || cfg.FilterPattern != "^/help" {
		t.Fatalf("regex config not parsed/trimmed: %+v", cfg)
	}
	if !cfg.isDirectFilter() || !directFilterReady(cfg) {
		t.Fatalf("regex config should be a ready direct filter: %+v", cfg)
	}
	if directFilterReady(parseWatchSemanticConfig(map[string]any{"filter_mode": "regex"})) {
		t.Fatal("empty pattern must not be ready")
	}
	if directFilterReady(parseWatchSemanticConfig(map[string]any{"filter_mode": "regex", "filter_pattern": "["})) {
		t.Fatal("invalid pattern must not be ready")
	}
	if parseWatchSemanticConfig(map[string]any{"filter_mode": "weird"}).isDirectFilter() {
		t.Fatal("unknown filter mode must fall back to llm")
	}

	sanitized := sanitizeWatchSemanticMap(map[string]any{
		"filter_mode": "regex", "filter_pattern": "^/help", "filter_prompt": "ignored",
	})
	if sanitized["filter_mode"] != watchFilterModeRegex || sanitized["filter_pattern"] != "^/help" {
		t.Fatalf("regex fields not preserved by sanitize: %+v", sanitized)
	}
	llmMap := sanitizeWatchSemanticMap(map[string]any{"filter_prompt": "p"})
	if _, ok := llmMap["filter_mode"]; ok {
		t.Fatalf("llm rules must not carry filter_mode: %+v", llmMap)
	}
}

func TestWatchRegexValidationRejectsBadPayloadAtSave(t *testing.T) {
	sp, _, _ := newExtTestHub(t)

	if _, _, err := sp.addWatch(regexRuleSpec("")); err == nil || !strings.Contains(err.Error(), "正则表达式不能为空") {
		t.Fatalf("empty pattern error = %v", err)
	}
	if _, _, err := sp.addWatch(regexRuleSpec("^a(b")); err == nil || !strings.Contains(err.Error(), "正则表达式无效") {
		t.Fatalf("invalid pattern error = %v", err)
	}

	// A regex rule needs neither a filter prompt nor a small-model provider.
	rule, _, err := sp.addWatch(regexRuleSpec(`^/(help|ping)(\s|$)`))
	if err != nil {
		t.Fatalf("valid regex rule rejected without model provider: %v", err)
	}
	if got := parseWatchSemanticConfig(rule.Semantic).filterMode(); got != watchFilterModeRegex {
		t.Fatalf("stored filter mode = %q", got)
	}
}

func TestEvalDirectWatchFilterVerdicts(t *testing.T) {
	rule := ExtWatchRule{Semantic: map[string]any{"filter_mode": "regex", "filter_pattern": `^/help\b`}}
	hit, err := evalDirectWatchFilter(context.Background(), rule, IngressEvent{Text: "/help please"})
	if err != nil || hit.Verdict != watchActionWake {
		t.Fatalf("regex hit verdict=%q err=%v", hit.Verdict, err)
	}
	skip, err := evalDirectWatchFilter(context.Background(), rule, IngressEvent{Text: "no command here"})
	if err != nil || skip.Verdict != watchActionIgnore {
		t.Fatalf("regex skip verdict=%q err=%v", skip.Verdict, err)
	}
	// A leading @-mention is stripped before matching, mirroring group messages.
	stripped, err := evalDirectWatchFilter(context.Background(), rule, IngressEvent{Text: "@我 /help now"})
	if err != nil || stripped.Verdict != watchActionWake {
		t.Fatalf("leading-@ match verdict=%q err=%v", stripped.Verdict, err)
	}
	if _, err := evalDirectWatchFilter(context.Background(),
		ExtWatchRule{Semantic: map[string]any{"filter_mode": "regex", "filter_pattern": "["}},
		IngressEvent{Text: "x"}); err == nil {
		t.Fatal("invalid pattern must return an error, not panic")
	}
	if _, err := evalDirectWatchFilter(context.Background(),
		ExtWatchRule{Semantic: map[string]any{"filter_mode": "exact", "filter_exact": "DeviceId"}},
		IngressEvent{Text: "unrelated"}); err == nil {
		t.Fatal("regex hook must reject an exact rule instead of compiling an empty pattern")
	}
}

func TestExtWatchRegexRuleRunsWithoutModelProvider(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	larkM := fakeManifest("larkx", "archive")
	authorizeLarkGroupForTest(t, h, "oc_duty", "Duty Group")

	// No small-model extension or provider is configured on purpose.
	rule, _, err := sp.addWatch(regexRuleSpec(`^/(help|ping)(\s|$)`))
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	hook := sp.resolveSemanticHookLocked(rule)
	runnable := sp.canRunSemanticRuleLocked(rule)
	sp.mu.Unlock()
	if hook == nil {
		t.Fatal("regex rule must resolve a local hook without any model provider")
	}
	if !runnable {
		t.Fatal("regex rule should be runnable without a model provider")
	}

	inConv := func(chat, msgID, text string) {
		if _, _, err := h.fileIncoming(larkM, incomingMsg{
			Chat: chat, ChatName: "Duty Group", ChatKind: "group",
			ID: msgID, Sender: "u_other", SenderName: "Bob", Text: text, At: time.Now(), Live: true,
		}); err != nil {
			t.Fatalf("fileIncoming %s: %v", msgID, err)
		}
	}

	inConv("oc_duty", "m_skip", "ordinary chatter")
	inConv("oc_duty", "m_hit", "/ping now please")
	inConv("oc_duty", "m_strip", "@我 /help 看下这个")
	sp.semanticWg.Wait()

	perRule, _, err := sp.watchStatsByWindow([]string{rule.ID}, "all")
	if err != nil {
		t.Fatal(err)
	}
	st := perRule[rule.ID]
	if st.Matched != 2 || st.Consumed != 3 {
		t.Fatalf("regex stats = %+v, want 2 hits out of 3 consumed", st)
	}

	sp.mu.Lock()
	var watchTriggers []*Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == watchSource && tr.WatchRuleID == rule.ID {
			watchTriggers = append(watchTriggers, tr)
		}
	}
	sp.mu.Unlock()
	if len(watchTriggers) != 2 {
		t.Fatalf("want 2 regex wake triggers, got %+v", watchTriggers)
	}
	keys := map[string]bool{}
	for _, tr := range watchTriggers {
		keys[tr.WatchMsgKey] = true
	}
	if !keys["larkx:oc_duty:m_hit"] || !keys["larkx:oc_duty:m_strip"] {
		t.Fatalf("unexpected trigger keys: %+v", keys)
	}

	hits, err := sp.listWatchHits(rule.ID, "hit", "all", 20)
	if err != nil || len(hits) != 2 {
		t.Fatalf("hit ledger = %+v err=%v", hits, err)
	}
}

func TestWatchRegexCompiledMatcherIsCachedOnRule(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule, _, err := sp.addWatch(regexRuleSpec(`^/help\b`))
	if err != nil {
		t.Fatal(err)
	}
	if rule.compiledDirectRe == nil {
		t.Fatal("addWatch must cache the compiled direct regex matcher")
	}
	sp.mu.Lock()
	idx, stored := sp.watchByIDLocked(rule.ID)
	cached := stored != nil && stored.compiledDirectRe == rule.compiledDirectRe
	sp.mu.Unlock()
	if idx < 0 || !cached {
		t.Fatal("stored rule must share the cached matcher")
	}

	updated, found, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: map[string]any{
			"filter_mode": "regex", "filter_pattern": `^/ping\b`,
			"llm_prompt": "h", "reply_mode": "approval",
		},
	})
	if err != nil || !found {
		t.Fatalf("updateWatch: found=%v err=%v", found, err)
	}
	if updated.compiledDirectRe == nil || updated.compiledDirectRe == rule.compiledDirectRe {
		t.Fatal("updating the pattern must rebuild the cached matcher")
	}
	llm, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{
		Semantic: map[string]any{"filter_prompt": "p", "llm_prompt": "h", "reply_mode": "approval"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if llm.compiledDirectRe != nil {
		t.Fatal("an LLM rule must not carry a direct regex matcher")
	}
}

// TestWatchRegexGateReadinessUsesCachedMatcher locks R2 P2-1: the per-message
// readiness gate reads the rule's compiled matcher instead of recompiling the
// pattern on every inbound message. A valid pattern with a nil cache is not
// runnable; populating the cache flips readiness without touching any provider.
func TestWatchRegexGateReadinessUsesCachedMatcher(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule, _, err := sp.addWatch(regexRuleSpec(`^/go\b`))
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	if rule.compiledDirectRe == nil || !sp.canRunSemanticRuleLocked(rule) {
		sp.mu.Unlock()
		t.Fatal("a stored regex rule must be runnable from its cached matcher")
	}

	// A direct-filter rule carrying a valid pattern but no cached matcher must
	// read as not-runnable: the gate must not silently recompile per message.
	raw := *rule
	raw.compiledDirectRe = nil
	if sp.canRunSemanticRuleLocked(&raw) {
		sp.mu.Unlock()
		t.Fatal("gate must depend on the cached matcher, not a fresh compile")
	}
	// Restoring the cache makes it runnable again, still with no model provider.
	raw.compiledDirectRe = compileDirectFilterRe(raw.Semantic)
	if raw.compiledDirectRe == nil || !sp.canRunSemanticRuleLocked(&raw) {
		sp.mu.Unlock()
		t.Fatal("readiness must follow the populated cache")
	}
	sp.mu.Unlock()
}
