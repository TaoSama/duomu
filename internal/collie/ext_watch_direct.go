package collie

import (
	"context"
	"strings"
)

func directFilterCandidates(ev IngressEvent) []string {
	body := strings.TrimSpace(firstNonEmpty(ev.Text, ev.Preview))
	candidates := make([]string, 0, 2)
	if body != "" {
		candidates = append(candidates, body)
		if stripped := strings.TrimSpace(leadingAtMentionRe.ReplaceAllString(body, "")); stripped != "" && stripped != body {
			candidates = append(candidates, stripped)
		}
	}
	return candidates
}

func watchFilterSkipSummary(mode string) string {
	switch mode {
	case watchFilterModeExact:
		return "未命中完全匹配规则，已跳过（0 模型消耗）"
	case watchFilterModeRegex:
		return "未命中正则规则，已跳过（0 模型消耗）"
	case watchFilterModeReactionCount:
		return "未命中表情计数规则，已跳过（0 模型消耗）"
	default:
		return "小模型判定为噪音，已跳过（0 大模型消耗）"
	}
}

// compileExactFilterSet normalizes literal candidates once per stored rule.
// The resulting map is read-only and safe to share across rule clones.
func compileExactFilterSet(sem map[string]any) map[string]struct{} {
	cfg := parseWatchSemanticConfig(sem)
	if cfg.filterMode() != watchFilterModeExact || cfg.FilterExact == "" {
		return nil
	}
	wanted := make(map[string]struct{})
	for _, candidate := range strings.Split(cfg.FilterExact, "\n") {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			wanted[candidate] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	return wanted
}

// evalExactWatchFilter compares the message with cached literal candidates.
// Both the message and candidates are trimmed; a group-leading mention is also
// tried without the mention so the same rule works in direct and group chats.
func evalExactWatchFilter(_ context.Context, r ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
	wanted := r.compiledExactWants
	if wanted == nil {
		wanted = compileExactFilterSet(r.Semantic)
	}
	for _, candidate := range directFilterCandidates(ev) {
		if _, ok := wanted[candidate]; ok {
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "完全匹配命中"}, nil
		}
	}
	return IngressSemanticResult{Verdict: watchActionIgnore, Summary: watchFilterSkipSummary(watchFilterModeExact)}, nil
}
