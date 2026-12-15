package collie

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/TaoSama/collie/internal/extproto"
)

// larkRuleReactionKey is the hub-only larkx switch (collie-extension.json,
// x-collie-only) that lets message rules react to a matched message with an
// emoji. It defaults to off, so no rule adds a reaction until it is enabled.
const larkRuleReactionKey = "rule_reaction"

// watchReactionClaimPrefix keys the ext_watch_hits row that claims one emoji
// on one message across all rules.
const watchReactionClaimPrefix = "reaction:"

// A reaction refused with these never reached Feishu, so its claim is let go
// and another rule or a redelivery may add the emoji.
var (
	errReactConvMissing = errors.New("找不到这个会话")
	errReactExtDown     = errors.New("飞书扩展暂不可用")
)

// watchReaction is a committed rule hit whose emoji reaction is sent after
// every lock is released.
type watchReaction struct {
	ruleID string
	key    string
	ev     IngressEvent
}

// watchReactionThresholds returns the minimum count per emoji key watched by
// active reaction-count rules on channel, or nil when none are active.
func (sp *Super) watchReactionThresholds(channel string) map[string]int {
	if sp == nil {
		return nil
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	now := sp.now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var out map[string]int
	for _, r := range sp.watches {
		if !r.Enabled || r.Action != watchActionSemantic {
			continue
		}
		if !r.ExpiresAt.IsZero() && !now.Before(r.ExpiresAt) {
			continue
		}
		if r.Filter.Channel != "" && !strings.EqualFold(r.Filter.Channel, channel) {
			continue
		}
		cfg := parseWatchSemanticConfig(r.Semantic)
		if !cfg.isReactionCountFilter() || !directFilterReady(cfg) {
			continue
		}
		if out == nil {
			out = map[string]int{}
		}
		if prev, ok := out[cfg.ReactionTriggerKey]; !ok || cfg.ReactionMinCount < prev {
			out[cfg.ReactionTriggerKey] = cfg.ReactionMinCount
		}
	}
	return out
}

func (sp *Super) notifyWatchSettingsChanged() {
	if sp == nil || sp.s == nil || sp.s.ext == nil {
		return
	}
	sp.s.ext.pushSettings()
}

func watchRuleUsesReactionCount(r *ExtWatchRule) bool {
	return r != nil && r.Action == watchActionSemantic && parseWatchSemanticConfig(r.Semantic).isReactionCountFilter()
}

// matchReactionCount counts distinct reactors on react that satisfy cfg.
// When cfg.ReactionReactors is empty, react.Count (or distinct listed reactors,
// whichever is larger) is used directly.
func matchReactionCount(cfg WatchSemanticConfig, react extproto.ReactionEvent) (int, []string) {
	seen := make(map[string]struct{}, len(react.Reactors))
	var unique []extproto.ReactionActor
	for _, a := range react.Reactors {
		id := strings.TrimSpace(a.ID)
		name := strings.TrimSpace(a.Name)
		if id == "" && name == "" {
			continue
		}
		dedupKey := "id:" + id
		if id == "" {
			dedupKey = "name:" + strings.ToLower(name)
		}
		if _, dup := seen[dedupKey]; dup {
			continue
		}
		seen[dedupKey] = struct{}{}
		unique = append(unique, extproto.ReactionActor{ID: id, Name: name})
	}
	if len(cfg.ReactionReactors) == 0 {
		count := react.Count
		if len(unique) > count {
			count = len(unique)
		}
		names := make([]string, 0, min(len(unique), 5))
		for _, a := range unique {
			if len(names) >= 5 {
				break
			}
			if a.Name != "" {
				names = append(names, a.Name)
			} else if a.ID != "" {
				names = append(names, a.ID)
			}
		}
		return count, names
	}
	var names []string
	count := 0
	for _, a := range unique {
		matched := false
		for _, want := range cfg.ReactionReactors {
			if (a.ID != "" && want == a.ID) || (a.Name != "" && strings.EqualFold(want, a.Name)) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		count++
		if len(names) < 5 {
			if a.Name != "" {
				names = append(names, a.Name)
			} else {
				names = append(names, a.ID)
			}
		}
	}
	return count, names
}

func formatReactionMatchSummary(key string, count int, names []string) string {
	if len(names) == 0 {
		return fmt.Sprintf("表情 %s 达 %d 人命中（0 模型消耗）", key, count)
	}
	label := strings.Join(names, "、")
	if count > len(names) {
		label += " 等"
	}
	return fmt.Sprintf("表情 %s 达 %d 人命中（%s，0 模型消耗）", key, count, label)
}

type reactionRuleCandidate struct {
	rule      ExtWatchRule
	result    IngressSemanticResult
}

// dispatchReactionEvent evaluates active reaction-count rules asynchronously so
// the extension stream returns immediately.
func (sp *Super) dispatchReactionEvent(ev IngressEvent, react extproto.ReactionEvent) {
	if sp == nil || ev.MsgID == "" || react.Key == "" || react.Count <= 0 {
		return
	}
	sp.semanticWg.Add(1)
	go func() {
		defer sp.semanticWg.Done()
		sp.evalReactionEvent(ev, react)
	}()
}

func (sp *Super) evalReactionEvent(ev IngressEvent, react extproto.ReactionEvent) {
	now := sp.now()
	if ev.At.IsZero() {
		ev.At = now
	}
	if !ev.Live || ev.MsgID == "" || now.Sub(ev.At) > extFresh {
		return
	}
	var cands []reactionRuleCandidate
	sp.mu.Lock()
	defaultReaction := sp.st.Settings.workingReaction()
	for _, r := range sp.watches {
		if !r.Enabled || r.Action != watchActionSemantic {
			continue
		}
		if !r.ExpiresAt.IsZero() && (!ev.At.Before(r.ExpiresAt) || !now.Before(r.ExpiresAt)) {
			continue
		}
		if !r.CreatedAt.IsZero() && ev.At.Before(r.CreatedAt.Add(-watchCreatedSkew)) {
			continue
		}
		if ev.Ours || (ev.FromYou && !r.IncludeSelf) {
			continue
		}
		cfg := parseWatchSemanticConfig(r.Semantic)
		if !cfg.isReactionCountFilter() || !directFilterReady(cfg) {
			continue
		}
		if cfg.ReactionTriggerKey != react.Key {
			continue
		}
		if !watchRuleAllowed(ev, r) {
			continue
		}
		if !r.Filter.matches(ev, r.compiledRe) {
			continue
		}
		matchedCount, names := matchReactionCount(cfg, react)
		if matchedCount < cfg.ReactionMinCount {
			continue
		}
		if react.Mine && cfg.isReaction() {
			targetKey := cfg.ReactionKey
			if targetKey == "" {
				targetKey = defaultReaction
			}
			if targetKey == react.Key {
				cands = append(cands, reactionRuleCandidate{
					rule:   *r.clone(),
					result: IngressSemanticResult{Verdict: watchActionIgnore, Summary: "本人已点过该表情，跳过"},
				})
				continue
			}
		}
		cands = append(cands, reactionRuleCandidate{
			rule:   *r.clone(),
			result: IngressSemanticResult{Verdict: watchActionWake, Summary: formatReactionMatchSummary(react.Key, matchedCount, names)},
		})
	}
	sp.mu.Unlock()
	for _, c := range cands {
		sp.finishSemanticDecision(c.rule, ev, c.result, nil)
	}
}

// sendWatchReaction adds the rule's emoji to the matched Feishu message
// through the same connector action as the inbox reaction button, then
// records the outcome in the hit ledger.
func (sp *Super) sendWatchReaction(r watchReaction) {
	err := sp.s.reactLarkMessage(r.ev.ConvID, r.ev.MsgID, r.key)
	if err != nil {
		log.Printf("watch %s: reaction for %s: %v", r.ruleID, r.ev.MsgKey, err)
		sp.recordWatchReplyFailed(r.ruleID, r.ev.MsgKey, watchReactionFailurePrefix, err.Error())
		if errors.Is(err, errReactConvMissing) || errors.Is(err, errReactExtDown) {
			if _, err := sp.db.Exec(`DELETE FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`,
				watchReactionClaimPrefix+r.key, r.ev.MsgKey); err != nil {
				log.Printf("watch %s: release reaction claim for %s: %v", r.ruleID, r.ev.MsgKey, err)
			}
		}
		return
	}
	if _, err := sp.recordWatchReplySent(r.ruleID, r.ev.MsgKey, watchReplyKindAuto); err != nil {
		log.Printf("watch %s: record reaction for %s: %v", r.ruleID, r.ev.MsgKey, err)
	}
}

func (s *Server) reactLarkMessage(convID, messageID, key string) error {
	c, ok := s.ext.store.conv(convID)
	if !ok {
		return errReactConvMissing
	}
	run := s.larkInboxRun(c)
	if run == nil {
		return errReactExtDown
	}
	active := true
	ctx, cancel := context.WithTimeout(context.Background(), inboxActionWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	return run.call(ctx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
		ChatID: c.Chat, Action: "reaction", MessageID: messageID, Key: key, Active: &active,
	}, &res)
}
