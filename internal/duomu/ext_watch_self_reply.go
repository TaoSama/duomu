package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	watchBatchCancelSelfReplied    = "self_replied"
	watchReplyCancelledSelfReplied = "cancelled_self_replied"
	watchSelfRepliedReason         = "本人已回复"

	// watchReplyClaimPrefix keys the ext_watch_hits row that claims a message
	// for a single v7 reply/draft semantic rule, preventing duplicate triggers
	// when multiple semantic reply rules match the same incoming message.
	watchReplyClaimPrefix = "reply:"
)

var errWatchSelfReplied = errors.New("本人已回复该会话，过时草稿已作废")

func selfReplyScopeKey(convID, topic string) string {
	if topic == "" {
		return convID
	}
	return convID + extTopicSep + topic
}

func (sp *Super) recordSelfReplyLocked(convID, topic string, at time.Time) {
	if sp == nil || convID == "" || at.IsZero() {
		return
	}
	if sp.selfReplyAt == nil {
		sp.selfReplyAt = map[string]time.Time{}
	}
	key := selfReplyScopeKey(convID, topic)
	if at.After(sp.selfReplyAt[key]) {
		sp.selfReplyAt[key] = at
	}
}

// selfReplyAtQueryLocked returns the latest manual self-reply timestamp for
// convID/topic by checking both the in-memory cache and SQLite (ext_convs and
// ext_msgs) without taking extStore.mu, keeping lock order deadlock-free.
func (sp *Super) selfReplyAtQueryLocked(q singleRowQuerier, convID, topic string) time.Time {
	if convID == "" {
		return time.Time{}
	}
	var best time.Time
	if sp != nil && sp.selfReplyAt != nil {
		best = sp.selfReplyAt[selfReplyScopeKey(convID, topic)]
	}
	if q == nil {
		return best
	}
	var raw string
	if err := q.QueryRow(`SELECT data FROM ext_convs WHERE id = ?`, convID).Scan(&raw); err == nil && raw != "" {
		var c InboxConv
		if json.Unmarshal([]byte(raw), &c) == nil {
			if at := c.selfReplyAt(topic); at.After(best) {
				best = at
			}
		}
	}
	var msgAtMS sql.NullInt64
	if topic == "" {
		if err := q.QueryRow(`SELECT MAX(at) FROM ext_msgs
			WHERE conv = ? AND json_extract(data, '$.mine') = 1
			  AND COALESCE(json_extract(data, '$.bot'), 0) = 0
			  AND COALESCE(json_extract(data, '$.ref'), '') = ''
			  AND COALESCE(json_extract(data, '$.thread_id'), '') = ''
			  AND COALESCE(json_extract(data, '$.root_id'), '') = ''`, convID).Scan(&msgAtMS); err == nil && msgAtMS.Valid && msgAtMS.Int64 > 0 {
			if at := time.UnixMilli(msgAtMS.Int64); at.After(best) {
				best = at
			}
		}
	} else {
		if err := q.QueryRow(`SELECT MAX(at) FROM ext_msgs
			WHERE conv = ? AND json_extract(data, '$.mine') = 1
			  AND COALESCE(json_extract(data, '$.bot'), 0) = 0
			  AND COALESCE(json_extract(data, '$.ref'), '') = ''
			  AND (json_extract(data, '$.thread_id') = ? OR json_extract(data, '$.root_id') = ?)`, convID, topic, topic).Scan(&msgAtMS); err == nil && msgAtMS.Valid && msgAtMS.Int64 > 0 {
			if at := time.UnixMilli(msgAtMS.Int64); at.After(best) {
				best = at
			}
		}
	}
	return best
}

func (sp *Super) selfRepliedAfterLocked(q singleRowQuerier, convID, topic string, msgAt time.Time) bool {
	if convID == "" || msgAt.IsZero() {
		return false
	}
	replyAt := sp.selfReplyAtQueryLocked(q, convID, topic)
	return !replyAt.IsZero() && !replyAt.Before(msgAt)
}

type selfReplyCancelResult struct {
	convID           string
	topic            string
	at               time.Time
	cancelledTrigs   []*Trigger
	cancelledCopies  []Trigger
	cancelledBatches int
}

func watchBatchMatchesSelfReply(b *watchBatchRecord, latest IngressEvent, ev IngressEvent) bool {
	if b == nil || b.ConvID != ev.ConvID || b.Rule.IncludeSelf {
		return false
	}
	if ev.Topic != "" {
		return latest.Topic == ev.Topic || latest.Thread == ev.Thread
	}
	return latest.Topic == ""
}

func watchTriggerMatchesSelfReply(t *Trigger, ev IngressEvent) bool {
	if t == nil || t.Source != watchSource || t.Status != "queued" || len(t.Deliveries) > 0 {
		return false
	}
	if t.WatchOriginThread == "" {
		return false
	}
	_, conv, ok := channelOf(t.WatchOriginThread)
	if !ok || conv != ev.ConvID {
		return false
	}
	tTopic := topicOf(t.WatchOriginThread)
	if ev.Topic != "" {
		return tTopic == ev.Topic
	}
	return tTopic == ""
}

func watchTriggerHitKeys(t *Trigger) []string {
	var keys []string
	for _, item := range t.WatchBatchMsgs {
		if item.MsgKey != "" && !slices.Contains(keys, item.MsgKey) {
			keys = append(keys, item.MsgKey)
		}
	}
	if t.WatchMsgKey != "" && !slices.Contains(keys, t.WatchMsgKey) {
		keys = append(keys, t.WatchMsgKey)
	}
	return keys
}

func markWatchHitsSelfRepliedTx(tx *sql.Tx, ruleID string, msgKeys ...string) error {
	if ruleID == "" || len(msgKeys) == 0 {
		return nil
	}
	args := make([]any, 0, len(msgKeys)+3)
	args = append(args, watchReplyCancelledSelfReplied, watchSelfRepliedReason, ruleID)
	for _, k := range msgKeys {
		args = append(args, k)
	}
	_, err := tx.Exec(`UPDATE ext_watch_hits SET reply_kind = ?, summary = ?
		WHERE rule_id = ? AND verdict = 'hit' AND reply_kind = '' AND msg_key IN (?`+strings.Repeat(",?", len(msgKeys)-1)+`)`, args...)
	return err
}

// cancelStaleWatchesForSelfReplyTx cancels collecting watch batches and queued
// watch triggers in the same conversation/topic whose messages arrived at or
// before the human's manual reply. Caller applies res after tx.Commit().
func (sp *Super) cancelStaleWatchesForSelfReplyTx(tx *sql.Tx, ev IngressEvent, now time.Time) (*selfReplyCancelResult, error) {
	if sp == nil || ev.ConvID == "" || ev.At.IsZero() {
		return nil, nil
	}
	res := &selfReplyCancelResult{convID: ev.ConvID, topic: ev.Topic, at: ev.At}

	rows, err := tx.Query(`SELECT `+watchBatchColumns+` FROM ext_watch_batches
		WHERE status = ? AND conv_id = ?`, watchBatchStatusCollecting, ev.ConvID)
	if err != nil {
		return nil, err
	}
	var batches []*watchBatchRecord
	for rows.Next() {
		b, err := scanWatchBatch(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, b := range batches {
		items, err := loadWatchBatchItemsTx(tx, b.ID)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			continue
		}
		latest := items[len(items)-1].Event
		if !watchBatchMatchesSelfReply(b, latest, ev) {
			continue
		}
		if latest.At.After(ev.At) {
			continue
		}
		if err := finishWatchBatchTx(tx, b.ID, watchBatchStatusCancelled, "", watchBatchCancelSelfReplied, now); err != nil {
			return nil, err
		}
		keys := make([]string, len(items))
		for i, item := range items {
			keys[i] = item.MsgKey
		}
		if err := markWatchHitsSelfRepliedTx(tx, b.RuleID, keys...); err != nil {
			return nil, err
		}
		res.cancelledBatches++
	}

	for _, t := range sp.st.Triggers {
		if !watchTriggerMatchesSelfReply(t, ev) {
			continue
		}
		if t.WatchRuleID != "" {
			if _, rule := sp.watchByIDLocked(t.WatchRuleID); rule != nil && rule.IncludeSelf {
				continue
			}
		}
		if t.watchLatestMsgAt().After(ev.At) {
			continue
		}
		cp := *t
		cp.Status = "ignored"
		cp.Action = "ignore"
		cp.Targets = nil
		cp.PromptNote = watchSelfRepliedReason
		if err := writeTrigger(tx, &cp); err != nil {
			return nil, err
		}
		if err := markWatchHitsSelfRepliedTx(tx, cp.WatchRuleID, watchTriggerHitKeys(&cp)...); err != nil {
			return nil, err
		}
		res.cancelledTrigs = append(res.cancelledTrigs, t)
		res.cancelledCopies = append(res.cancelledCopies, cp)
	}
	return res, nil
}

func (sp *Super) applySelfReplyCancelLocked(res *selfReplyCancelResult) {
	if sp == nil || res == nil {
		return
	}
	sp.recordSelfReplyLocked(res.convID, res.topic, res.at)
	if len(res.cancelledTrigs) == 0 && res.cancelledBatches == 0 {
		return
	}
	for i, orig := range res.cancelledTrigs {
		cp := res.cancelledCopies[i]
		orig.Status = cp.Status
		orig.Action = cp.Action
		orig.Targets = cp.Targets
		orig.PromptNote = cp.PromptNote
	}
	sp.changed()
}

// cancelStaleWatchesForInboxSend records a manual send from Duomu's own inbox
// UI and cancels stale collecting/queued watches for that conversation.
func (sp *Super) cancelStaleWatchesForInboxSend(c InboxConv, at time.Time) {
	if sp == nil || sp.db == nil || c.ID == "" || c.Kind == chatSelf || at.IsZero() {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	tx, err := sp.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	var raw string
	if err := tx.QueryRow(`SELECT data FROM ext_convs WHERE id = ?`, c.ID).Scan(&raw); err == nil && raw != "" {
		var persisted InboxConv
		if json.Unmarshal([]byte(raw), &persisted) == nil {
			persisted.recordSelfReply("", at)
			if err := putInboxConv(tx, &persisted); err != nil {
				return
			}
		}
	}
	ev := IngressEvent{Channel: c.Ext, ConvID: c.ID, Chat: c.Chat, ChatKind: c.Kind, Thread: c.thread(), At: at, Live: true, FromYou: true}
	res, err := sp.cancelStaleWatchesForSelfReplyTx(tx, ev, now)
	if err != nil {
		return
	}
	if err := tx.Commit(); err != nil {
		return
	}
	sp.applySelfReplyCancelLocked(res)
}

func (sp *Super) cancelSelfRepliedWatchTriggersLocked(list []*Trigger) bool {
	if sp == nil || sp.db == nil || len(list) == 0 {
		return false
	}
	var stale []*Trigger
	for _, t := range list {
		if t == nil || t.Source != watchSource || t.Status != "queued" || t.WatchOriginThread == "" {
			continue
		}
		if t.WatchRuleID != "" {
			if _, rule := sp.watchByIDLocked(t.WatchRuleID); rule != nil && rule.IncludeSelf {
				continue
			}
		}
		_, conv, ok := channelOf(t.WatchOriginThread)
		if !ok {
			continue
		}
		if sp.selfRepliedAfterLocked(sp.db, conv, topicOf(t.WatchOriginThread), t.watchLatestMsgAt()) {
			stale = append(stale, t)
		}
	}
	if len(stale) == 0 {
		return false
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	copies := make([]Trigger, len(stale))
	for i, t := range stale {
		cp := *t
		cp.Status = "ignored"
		cp.Action = "ignore"
		cp.Targets = nil
		cp.PromptNote = watchSelfRepliedReason
		if err := writeTrigger(tx, &cp); err != nil {
			return false
		}
		if err := markWatchHitsSelfRepliedTx(tx, cp.WatchRuleID, watchTriggerHitKeys(&cp)...); err != nil {
			return false
		}
		copies[i] = cp
	}
	if err := tx.Commit(); err != nil {
		return false
	}
	for i, t := range stale {
		t.Status = copies[i].Status
		t.Action = copies[i].Action
		t.Targets = copies[i].Targets
		t.PromptNote = copies[i].PromptNote
	}
	sp.changed()
	return true
}

func parseInboxHrefTarget(href string) (convID, topic string, ok bool) {
	match := inboxLinkPattern.FindStringSubmatch(strings.TrimSpace(href))
	if match == nil {
		return "", "", false
	}
	ext := match[1]
	if ext != larkxID && ext != larkBotID {
		return "", "", false
	}
	id, err := url.PathUnescape(match[2])
	if err != nil || id == "" {
		return "", "", false
	}
	if match[3] != "" {
		topic, err = url.PathUnescape(match[3])
		if err != nil {
			return "", "", false
		}
	}
	return ext + ":" + id, topic, true
}

// checkDraftSelfRepliedLocked guards --draft submission right before writing
// the draft entry: if the human has already manually replied in the same
// conversation/topic at or after the source message, refuse the stale draft.
func (sp *Super) checkDraftSelfRepliedLocked(reID string, reminder *inboxReminder) error {
	if sp == nil || reminder == nil || strings.TrimSpace(reminder.Draft) == "" {
		return nil
	}
	if reminder.WatchRuleID != "" {
		if _, rule := sp.watchByIDLocked(reminder.WatchRuleID); rule != nil && rule.IncludeSelf {
			return nil
		}
	}
	var conv, topic string
	var msgAt time.Time
	var trig *Trigger
	if id := strings.TrimPrefix(strings.TrimSpace(reID), "#"); id != "" {
		if t, err := sp.deliveryTriggerLocked(id); err == nil && t != nil {
			trig = t
			if t.WatchRuleID != "" {
				if _, rule := sp.watchByIDLocked(t.WatchRuleID); rule != nil && rule.IncludeSelf {
					return nil
				}
			}
			if t.WatchOriginThread != "" {
				if _, c, ok := channelOf(t.WatchOriginThread); ok {
					conv, topic = c, topicOf(t.WatchOriginThread)
				}
			}
			if reminder.WatchMsgKey != "" {
				if m, ok := t.watchBatchMessage(reminder.WatchMsgKey); ok && !m.At.IsZero() {
					msgAt = m.At
				}
			}
			if msgAt.IsZero() {
				msgAt = t.watchLatestMsgAt()
			}
		}
	}
	if conv == "" {
		c, tp, ok := parseInboxHrefTarget(reminder.Href)
		if !ok {
			return nil
		}
		conv, topic = c, tp
	}
	if msgAt.IsZero() {
		return nil
	}
	if !sp.selfRepliedAfterLocked(sp.db, conv, topic, msgAt) {
		return nil
	}
	if sp.db != nil {
		ruleID := reminder.WatchRuleID
		var keys []string
		if reminder.WatchMsgKey != "" {
			keys = append(keys, reminder.WatchMsgKey)
		}
		if trig != nil {
			if ruleID == "" {
				ruleID = trig.WatchRuleID
			}
			for _, k := range watchTriggerHitKeys(trig) {
				if !slices.Contains(keys, k) {
					keys = append(keys, k)
				}
			}
		}
		if ruleID != "" && len(keys) > 0 {
			if tx, err := sp.db.Begin(); err == nil {
				if err := markWatchHitsSelfRepliedTx(tx, ruleID, keys...); err == nil {
					_ = tx.Commit()
				} else {
					_ = tx.Rollback()
				}
			}
		}
	}
	return errWatchSelfReplied
}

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
	if cfg.filterMode() != watchFilterModeLLM {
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

// watchReplyRulePriorityScore ranks specific scenario rules above broad
// fallback rules so cross-rule deduplication deterministically picks the most
// specific rule without hard-coding rule names or IDs.
func watchReplyRulePriorityScore(r *ExtWatchRule) int {
	if r == nil {
		return 0
	}
	cfg := parseWatchSemanticConfig(r.Semantic)
	score := 0
	switch cfg.filterMode() {
	case watchFilterModeExact:
		score += 300
	case watchFilterModeRegex:
		score += 200
	}
	if cfg.isFixedReply() {
		score += 120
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
	if watchReplyRuleLooksGeneric(r, cfg) {
		score -= 80
	}
	detailRunes := utf8.RuneCountInString(cfg.FilterPrompt) + utf8.RuneCountInString(cfg.LLMPrompt)
	score += min(detailRunes, 2000) / 40
	return score
}

func compareWatchReplyRules(a, b *ExtWatchRule) int {
	sa, sb := watchReplyRulePriorityScore(a), watchReplyRulePriorityScore(b)
	if sa != sb {
		if sa > sb {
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
