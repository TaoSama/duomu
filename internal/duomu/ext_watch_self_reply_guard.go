package duomu

import (
	"net/url"
	"strings"
	"time"
)

func (sp *Super) pruneTriggerAgainstStoreLocked(q singleRowQuerier, t *Trigger, conv string) (Trigger, []string, bool) {
	return pruneTriggerItems(t, func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool {
		return sp.isWatchMsgSelfRepliedLocked(q, conv, chatKind, msgID, rootID, topic, msgAt)
	})
}

func (sp *Super) cancelSelfRepliedWatchTriggersLocked(list []*Trigger) bool {
	if sp == nil || sp.db == nil || len(list) == 0 {
		return false
	}
	type change struct {
		orig      *Trigger
		cp        Trigger
		staleKeys []string
	}
	var changes []change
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
		cp, staleKeys, changed := sp.pruneTriggerAgainstStoreLocked(sp.db, t, conv)
		if changed {
			changes = append(changes, change{orig: t, cp: cp, staleKeys: staleKeys})
		}
	}
	if len(changes) == 0 {
		return false
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	for _, ch := range changes {
		if err := writeTrigger(tx, &ch.cp); err != nil {
			return false
		}
		if err := markWatchHitsSelfRepliedTx(tx, ch.cp.WatchRuleID, ch.staleKeys...); err != nil {
			return false
		}
	}
	if err := tx.Commit(); err != nil {
		return false
	}
	for _, ch := range changes {
		applyTriggerCopy(ch.orig, ch.cp)
	}
	sp.changed()
	return true
}

// recheckWatchDeliveryBeforePrompt closes the slow-path window between
// journaling Deliveries and submitting the prompt to herdr (e.g. while copying
// remote attachments). If any watch trigger in list became stale, it settles
// cancelled triggers cleanly and returns any remaining items to the queue so
// the next tick dispatches a fresh prompt with accurate anchors.
func (sp *Super) recheckWatchDeliveryBeforePrompt(target string, list []*Trigger) bool {
	if sp == nil || len(list) == 0 {
		return true
	}
	hasWatch := false
	for _, t := range list {
		if t != nil && t.Source == watchSource {
			hasWatch = true
			break
		}
	}
	if !hasWatch {
		return true
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	type change struct {
		orig      *Trigger
		cp        Trigger
		staleKeys []string
	}
	var changes []*change
	var untouched []*Trigger
	for _, t := range list {
		if t == nil || t.Source != watchSource || t.WatchOriginThread == "" {
			untouched = append(untouched, t)
			continue
		}
		if t.WatchRuleID != "" {
			if _, rule := sp.watchByIDLocked(t.WatchRuleID); rule != nil && rule.IncludeSelf {
				untouched = append(untouched, t)
				continue
			}
		}
		_, conv, ok := channelOf(t.WatchOriginThread)
		if !ok {
			untouched = append(untouched, t)
			continue
		}
		cp, staleKeys, changed := sp.pruneTriggerAgainstStoreLocked(sp.db, t, conv)
		if !changed {
			untouched = append(untouched, t)
			continue
		}
		if cp.Deliveries != nil {
			del := make(map[string]deliveryAttempt, len(cp.Deliveries))
			for k, v := range cp.Deliveries {
				if k != target {
					del[k] = v
				}
			}
			if len(del) == 0 {
				cp.Deliveries = nil
			} else {
				cp.Deliveries = del
			}
		}
		changes = append(changes, &change{orig: t, cp: cp, staleKeys: staleKeys})
	}
	if len(changes) == 0 {
		return true
	}
	if sp.db != nil {
		tx, err := sp.db.Begin()
		if err == nil {
			ok := true
			for _, ch := range changes {
				if err := writeTrigger(tx, &ch.cp); err != nil {
					ok = false
					break
				}
				if err := markWatchHitsSelfRepliedTx(tx, ch.cp.WatchRuleID, ch.staleKeys...); err != nil {
					ok = false
					break
				}
			}
			if ok && tx.Commit() == nil {
				for _, ch := range changes {
					applyTriggerCopy(ch.orig, ch.cp)
				}
			} else {
				_ = tx.Rollback()
				return true
			}
		}
	} else {
		for _, ch := range changes {
			applyTriggerCopy(ch.orig, ch.cp)
		}
	}
	if len(untouched) > 0 {
		sp.finishDeliveryLocked(target, untouched, true, "")
	} else {
		sp.changed()
	}
	return false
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
// the draft entry: if the human has already manually replied to the targeted
// source message/scope, refuse the stale draft.
func (sp *Super) checkDraftSelfRepliedLocked(reID string, reminder *inboxReminder) error {
	if sp == nil || reminder == nil || strings.TrimSpace(reminder.Draft) == "" {
		return nil
	}
	if reminder.WatchRuleID != "" {
		if _, rule := sp.watchByIDLocked(reminder.WatchRuleID); rule != nil && rule.IncludeSelf {
			return nil
		}
	}
	var conv, chatKind, msgID, rootID, topic string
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
			chatKind = watchTriggerChatKind(t)
			if t.WatchOriginThread != "" {
				if _, c, ok := channelOf(t.WatchOriginThread); ok {
					conv = c
				}
			}
			if reminder.WatchMsgKey != "" && len(t.WatchBatchMsgs) > 0 {
				if m, ok := t.watchBatchMessage(reminder.WatchMsgKey); ok {
					msgID = m.MsgID
					rootID = m.RootID
					topic = firstNonEmpty(m.Topic, topicOf(m.Thread))
					msgAt = m.At
				} else if t.WatchBatchID != "" {
					if sp.watchMsgKeyCancelledSelfRepliedLocked(firstNonEmpty(reminder.WatchRuleID, t.WatchRuleID), reminder.WatchMsgKey) {
						return errWatchSelfReplied
					}
				}
			}
			if msgAt.IsZero() {
				msgID = t.WatchOriginMsgID
				rootID = t.WatchOriginRootID
				topic = firstNonEmpty(t.WatchOriginTopic, topicOf(t.WatchOriginThread))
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
		if topic != "" {
			chatKind = chatGroup
		}
	}
	if msgID == "" && reminder.WatchMsgKey != "" {
		if idx := strings.LastIndex(reminder.WatchMsgKey, ":"); idx >= 0 && idx+1 < len(reminder.WatchMsgKey) {
			msgID = reminder.WatchMsgKey[idx+1:]
		}
	}
	if msgAt.IsZero() {
		return nil
	}
	if !sp.isWatchMsgSelfRepliedLocked(sp.db, conv, chatKind, msgID, rootID, topic, msgAt) {
		return nil
	}
	if sp.db != nil {
		ruleID := reminder.WatchRuleID
		var keys []string
		if reminder.WatchMsgKey != "" {
			keys = append(keys, reminder.WatchMsgKey)
		} else if trig != nil {
			keys = append(keys, watchTriggerHitKeys(trig)...)
		}
		if ruleID == "" && trig != nil {
			ruleID = trig.WatchRuleID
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

func (sp *Super) watchMsgKeyCancelledSelfRepliedLocked(ruleID, msgKey string) bool {
	if sp == nil || sp.db == nil || ruleID == "" || msgKey == "" {
		return false
	}
	var rk string
	if err := sp.db.QueryRow(`SELECT reply_kind FROM ext_watch_hits WHERE rule_id = ? AND msg_key = ?`, ruleID, msgKey).Scan(&rk); err == nil {
		return rk == watchReplyCancelledSelfReplied
	}
	return false
}
