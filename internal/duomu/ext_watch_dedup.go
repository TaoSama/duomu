package duomu

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// isWatchReplySemanticRule reports whether r is a v7 semantic reply/draft rule
// (as opposed to a reaction rule or legacy semantic watch) that participates
// in cross-rule single-claim deduplication.
func isWatchReplySemanticRule(r *ExtWatchRule) bool {
	if r == nil {
		return false
	}
	return watchBatchEligible(r.Kind, r.Action, r.Filter, r.Semantic)
}

var watchGenericFallbackTokens = []string{
	"兜底", "通用", "其他问题", "任何问题", "问我问题", "找我要东西",
	"fallback", "catch-all", "catch all", "general",
}

func watchReplyRuleLooksGeneric(r *ExtWatchRule, cfg WatchSemanticConfig) bool {
	if r == nil || cfg.filterMode() != watchFilterModeLLM {
		return false
	}
	haystack := strings.ToLower(r.Name + "\n" + cfg.FilterPrompt)
	for _, tok := range watchGenericFallbackTokens {
		if strings.Contains(haystack, tok) {
			return true
		}
	}
	return false
}

// watchReplyRuleFilterSpecificity scores only how narrow a rule's matching
// criteria are (filter mode, explicit chat/thread/topic/sender/keyword bounds,
// scope width, and filter prompt detail). Execution mode (fixed vs LLM reply)
// is intentionally excluded so a broad fixed-reply fallback can never preempt
// a narrower scenario rule.
func watchReplyRuleFilterSpecificity(r *ExtWatchRule, cfg WatchSemanticConfig) int {
	if r == nil {
		return 0
	}
	score := 0
	switch cfg.filterMode() {
	case watchFilterModeExact:
		score += 300
	case watchFilterModeRegex:
		score += 200
	}
	f := r.Filter
	if strings.TrimSpace(f.Thread) != "" {
		score += 200
	}
	if len(f.Chats) > 0 {
		score += 150
	}
	if strings.TrimSpace(f.Topic) != "" {
		score += 100
	}
	if len(f.Senders) > 0 {
		score += 100
	}
	if len(f.Keywords) > 0 || strings.TrimSpace(f.Regex) != "" {
		score += 100
	}
	if f.AtMe {
		score += 50
	}
	scopes := normalizeWatchScopes(f.Scopes)
	if len(scopes) == 0 && f.Scope != "" {
		scopes = normalizeWatchScopes([]string{f.Scope})
	}
	hasAllGroups := slices.Contains(scopes, watchScopeAllGroups)
	switch {
	case len(scopes) == 1 && scopes[0] == watchScopeGroup:
		score += 80
	case len(scopes) == 1 && scopes[0] == watchScopeDM:
		score += 60
	case len(scopes) > 1 && !hasAllGroups:
		score += 30
	case len(scopes) > 1 && hasAllGroups:
		score -= 20
	}
	filterRunes := utf8.RuneCountInString(cfg.FilterPrompt)
	score += min(filterRunes, 1000) / 50
	return score
}

// compareWatchReplyRules orders v7 semantic reply rules for cross-rule
// single-claim deduplication:
//  1. Explicit generic/fallback rules always form the lowest priority group.
//  2. Within a group, narrower filter specificity wins regardless of execution mode.
//  3. Equal specificity breaks ties by creation time, then ID.
func compareWatchReplyRules(a, b *ExtWatchRule) int {
	cfgA, cfgB := parseWatchSemanticConfig(a.Semantic), parseWatchSemanticConfig(b.Semantic)
	genA, genB := watchReplyRuleLooksGeneric(a, cfgA), watchReplyRuleLooksGeneric(b, cfgB)
	if genA != genB {
		if !genA {
			return -1
		}
		return 1
	}
	specA, specB := watchReplyRuleFilterSpecificity(a, cfgA), watchReplyRuleFilterSpecificity(b, cfgB)
	if specA != specB {
		if specA > specB {
			return -1
		}
		return 1
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func watchRuleDisplayName(r ExtWatchRule) string {
	if name := strings.TrimSpace(r.Name); name != "" {
		return name
	}
	return r.ID
}

func watchReplyDedupSummary(winner ExtWatchRule) string {
	if name := watchRuleDisplayName(winner); name != "" {
		return fmt.Sprintf("已由更高优先级规则「%s」处理", name)
	}
	return "已由其他消息回复规则处理"
}
