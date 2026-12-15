package collie

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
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

// watchReactionSettings returns the minimum count per emoji key and a
// conservative chat-scope union for active reaction-count rules on channel,
// or (nil, nil) when none are active.
func (sp *Super) watchReactionSettings(channel string) (map[string]int, *extproto.ReactionWatchScope) {
	if sp == nil {
		return nil, nil
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	now := sp.now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var thresholds map[string]int
	var scope *extproto.ReactionWatchScope
	for _, r := range sp.watches {
		if r.Action != watchActionSemantic {
			continue
		}
		deadline, ok := sp.watchRuleDeadlineLocked(r)
		if !ok || (!deadline.IsZero() && !now.Before(deadline)) {
			continue
		}
		if r.Filter.Channel != "" && !strings.EqualFold(r.Filter.Channel, channel) {
			continue
		}
		cfg := parseWatchSemanticConfig(r.Semantic)
		if !cfg.isReactionCountFilter() || !directFilterReady(cfg) {
			continue
		}
		if thresholds == nil {
			thresholds = map[string]int{}
			scope = &extproto.ReactionWatchScope{}
		}
		if prev, exists := thresholds[cfg.ReactionTriggerKey]; !exists || cfg.ReactionMinCount < prev {
			thresholds[cfg.ReactionTriggerKey] = cfg.ReactionMinCount
		}
		mergeReactionWatchScope(scope, r.Filter)
	}
	if scope != nil && scope.AllGroups {
		scope.Chats = nil
	}
	return thresholds, scope
}

func mergeReactionWatchScope(dst *extproto.ReactionWatchScope, f WatchFilter) {
	if f.IncludeMuted {
		dst.IncludeMuted = true
	}
	if len(f.Scopes) > 0 {
		for _, sc := range f.Scopes {
			switch sc {
			case watchScopeDM:
				dst.DM = true
			case watchScopeAllGroups:
				dst.AllGroups = true
				if f.IncludeTopicGroups {
					dst.IncludeTopicGroups = true
				}
			case watchScopeGroup:
				// Explicit group watches allow folded and topic groups too.
				dst.IncludeFolded = true
				dst.IncludeTopicGroups = true
				if f.Thread != "" || len(f.Chats) == 0 {
					dst.AllGroups = true
				} else {
					for _, c := range f.Chats {
						if !slices.Contains(dst.Chats, c) {
							dst.Chats = append(dst.Chats, c)
						}
					}
				}
			}
		}
		return
	}
	switch f.Scope {
	case "", watchScopeAll:
		dst.DM = true
		dst.IncludeFolded = true
		dst.IncludeTopicGroups = true
		if len(f.Chats) == 0 {
			dst.AllGroups = true
		} else {
			for _, c := range f.Chats {
				if !slices.Contains(dst.Chats, c) {
					dst.Chats = append(dst.Chats, c)
				}
			}
		}
	case watchScopeDM:
		dst.DM = true
	case watchScopeGroup:
		dst.IncludeFolded = true
		dst.IncludeTopicGroups = true
		if len(f.Chats) == 0 {
			dst.AllGroups = true
		} else {
			for _, c := range f.Chats {
				if !slices.Contains(dst.Chats, c) {
					dst.Chats = append(dst.Chats, c)
				}
			}
		}
	case watchScopeAllGroups:
		dst.AllGroups = true
		if f.IncludeTopicGroups {
			dst.IncludeTopicGroups = true
		}
	}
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
	// Freshness uses the reaction arrival time (ev.At) so reactions added hours
	// after a message still fire; rule CreatedAt uses the message creation time
	// (MessageAt, falling back to ev.At) so pre-rule messages do not fire retroactively.
	if !ev.Live || ev.MsgID == "" || now.Sub(ev.At) > extFresh {
		return
	}
	createdRef := parseAt(react.MessageAt)
	if createdRef.IsZero() {
		createdRef = ev.At
	}
	var cands []reactionRuleCandidate
	sp.mu.Lock()
	// Explicit ignore rules take precedence over reaction-count rules, matching
	// the message ingress path in evalIngressInTxLocked.
	for _, r := range sp.watches {
		if r.Action != watchActionIgnore {
			continue
		}
		if sp.watchRuleEligibleLocked(r, ev, now, ev.At, false) {
			sp.mu.Unlock()
			return
		}
	}
	defaultReaction := sp.st.Settings.workingReaction()
	for _, r := range sp.watches {
		if r.Action != watchActionSemantic {
			continue
		}
		cfg := parseWatchSemanticConfig(r.Semantic)
		if !cfg.isReactionCountFilter() || !directFilterReady(cfg) {
			continue
		}
		if cfg.ReactionTriggerKey != react.Key {
			continue
		}
		if !sp.watchRuleEligibleLocked(r, ev, now, createdRef, false) {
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
