package duomu

import (
	"fmt"
	"slices"
)

var kbKnownChatRules = []string{
	kbRuleMentions, kbRuleMine, kbRuleDM, kbRuleGroup, kbRuleBot,
	kbRuleOfficial, kbRuleMuted, kbRuleTopicGroup, kbRuleCollapsed, kbRuleDone,
}

var kbKnownDocRules = []string{
	kbRuleMentions, kbRuleCommentMentions, kbRuleAuthored, kbRuleViewed,
}

var kbKnownOverrideModes = []string{"skip", "personal", "keep"}

// validateKBRules enforces the structural contract: known rule names, every
// layered rule appearing exactly once, bounded context/retention and the
// attachment-days cap. Collection semantics themselves are applied later by
// the selection engine; this only rejects documents that can never be valid.
func validateKBRules(r kbRules) error {
	seenChat := map[string]bool{}
	for _, layer := range r.ChatLayers {
		if len(layer) == 0 {
			return fmt.Errorf("聊天规则层不能为空")
		}
		for _, name := range layer {
			if !slices.Contains(kbKnownChatRules, name) {
				return fmt.Errorf("未知聊天规则 %q", name)
			}
			if seenChat[name] {
				return fmt.Errorf("聊天规则 %q 在层级中重复", name)
			}
			seenChat[name] = true
		}
	}
	for _, name := range kbKnownChatRules {
		if !seenChat[name] {
			return fmt.Errorf("聊天规则 %q 必须出现在层级中", name)
		}
	}

	seenDoc := map[string]bool{}
	for _, layer := range r.DocLayers {
		if len(layer) == 0 {
			return fmt.Errorf("文档规则层不能为空")
		}
		for _, name := range layer {
			if !slices.Contains(kbKnownDocRules, name) {
				return fmt.Errorf("未知文档规则 %q", name)
			}
			if seenDoc[name] {
				return fmt.Errorf("文档规则 %q 在层级中重复", name)
			}
			seenDoc[name] = true
		}
	}
	for _, name := range kbKnownDocRules {
		if !seenDoc[name] {
			return fmt.Errorf("文档规则 %q 必须出现在层级中", name)
		}
	}

	if r.ChatRules[kbRuleMine].Context < 0 || r.ChatRules[kbRuleMine].Context > kbMineContextMax {
		return fmt.Errorf("mine 规则上下文窗口须为 0 至 %d", kbMineContextMax)
	}
	for name, rule := range r.ChatRules {
		if !slices.Contains(kbKnownChatRules, name) {
			return fmt.Errorf("未知聊天规则配置 %q", name)
		}
		if rule.Context != 0 && name != kbRuleMine {
			return fmt.Errorf("context 仅 mine 规则可配置")
		}
		if rule.IncludeAll && name != kbRuleMentions {
			return fmt.Errorf("include_all 仅 mentions 规则可配置")
		}
		if rule.Days < 0 || rule.Days > kbRetentionDaysMax {
			return fmt.Errorf("规则天数须为 0 至 %d", kbRetentionDaysMax)
		}
	}
	for name := range r.DocRules {
		if !slices.Contains(kbKnownDocRules, name) {
			return fmt.Errorf("未知文档规则配置 %q", name)
		}
		if rule := r.DocRules[name]; rule.Days < 0 || rule.Days > kbRetentionDaysMax {
			return fmt.Errorf("文档规则天数须为 0 至 %d", kbRetentionDaysMax)
		}
	}
	if r.Retention.TextDays < 1 || r.Retention.TextDays > kbRetentionDaysMax {
		return fmt.Errorf("文本保留天数须为 1 至 %d", kbRetentionDaysMax)
	}
	if r.Retention.AttachmentDays < 1 || r.Retention.AttachmentDays > r.Retention.TextDays {
		return fmt.Errorf("附件保留天数不能超过文本保留天数")
	}
	for i, ov := range r.Overrides {
		if ov.Source == "" || ov.Ref == "" {
			return fmt.Errorf("第 %d 条单项覆盖缺少来源标识", i+1)
		}
		if !slices.Contains(kbKnownOverrideModes, ov.Mode) {
			return fmt.Errorf("第 %d 条单项覆盖模式不合法", i+1)
		}
		if ov.Days < 0 || ov.Days > kbRetentionDaysMax {
			return fmt.Errorf("第 %d 条单项覆盖天数须为 0 至 %d", i+1, kbRetentionDaysMax)
		}
	}
	return nil
}
