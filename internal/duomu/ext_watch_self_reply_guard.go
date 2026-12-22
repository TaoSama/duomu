package duomu

import (
	"log"
	"net/url"
	"strings"
	"time"
)

type watchDraftBadRequestError string

func (e watchDraftBadRequestError) Error() string { return string(e) }

func inboxHrefForThread(thread string) string {
	var b strings.Builder
	writeInboxHref(&b, thread)
	line := strings.TrimSpace(b.String())
	if !strings.HasPrefix(line, "inbox: ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(line, "inbox: "))
}

func (sp *Super) pruneTriggerAgainstStoreLocked(q singleRowQuerier, t *Trigger, rule *ExtWatchRule, conv string) (Trigger, []string, bool) {
	return pruneTriggerItems(t, rule, func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool {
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
		var rule *ExtWatchRule
		if t.WatchRuleID != "" {
			if _, r := sp.watchByIDLocked(t.WatchRuleID); r != nil {
				if r.IncludeSelf {
					continue
				}
				rule = r
			}
		}
		_, conv, ok := channelOf(t.WatchOriginThread)
		if !ok {
			continue
		}
		cp, staleKeys, changed := sp.pruneTriggerAgainstStoreLocked(sp.db, t, rule, conv)
		if changed {
			changes = append(changes, change{orig: t, cp: cp, staleKeys: staleKeys})
		}
	}
	if len(changes) == 0 {
		return false
	}
	tx, err := sp.db.Begin()
	if err != nil {
		log.Printf("watch pre-delivery self-reply cancel begin failed: %v", err)
		return true
	}
	defer tx.Rollback()
	for _, ch := range changes {
		if err := writeTrigger(tx, &ch.cp); err != nil {
			log.Printf("watch pre-delivery self-reply cancel write trigger %s failed: %v", ch.cp.ID, err)
			return true
		}
		if err := markWatchHitsSelfRepliedTx(tx, ch.cp.WatchRuleID, ch.staleKeys...); err != nil {
			log.Printf("watch pre-delivery self-reply cancel mark hits %s failed: %v", ch.cp.ID, err)
			return true
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("watch pre-delivery self-reply cancel commit failed: %v", err)
		return true
	}
	for _, ch := range changes {
		applyTriggerCopy(ch.orig, ch.cp)
	}
	sp.changed()
	return true
}

// recheckWatchDeliveryBeforePrompt closes the slow-path window between
// journaling Deliveries and submitting the prompt to herdr (e.g. while copying
// remote attachments). Once any watch trigger in list is confirmed stale, it
// NEVER allows the prompt to proceed: on persistence failure it logs the error
// and settles the whole attempt via unified unreached-retry rollback so the
// next tick re-checks and persists the cancellation cleanly.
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
		var rule *ExtWatchRule
		if t.WatchRuleID != "" {
			if _, r := sp.watchByIDLocked(t.WatchRuleID); r != nil {
				if r.IncludeSelf {
					untouched = append(untouched, t)
					continue
				}
				rule = r
			}
		}
		_, conv, ok := channelOf(t.WatchOriginThread)
		if !ok {
			untouched = append(untouched, t)
			continue
		}
		cp, staleKeys, changed := sp.pruneTriggerAgainstStoreLocked(sp.db, t, rule, conv)
		if !changed {
			untouched = append(untouched, t)
			continue
		}
		attempt := cp.Deliveries[target]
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
		if attempt.NewWatchDeliveryGroup {
			cp.WatchDeliveryGroup = ""
		}
		changes = append(changes, &change{orig: t, cp: cp, staleKeys: staleKeys})
	}
	if len(changes) == 0 {
		return true
	}
	if sp.db != nil {
		persistErr := func() error {
			tx, err := sp.db.Begin()
			if err != nil {
				return err
			}
			defer tx.Rollback()
			for _, ch := range changes {
				if err := writeTrigger(tx, &ch.cp); err != nil {
					return err
				}
				if err := markWatchHitsSelfRepliedTx(tx, ch.cp.WatchRuleID, ch.staleKeys...); err != nil {
					return err
				}
			}
			return tx.Commit()
		}()
		if persistErr != nil {
			log.Printf("watch pre-prompt recheck persist failed for %s: %v", target, persistErr)
			sp.finishDeliveryUnreachedLocked(target, list)
			return false
		}
	}
	for _, ch := range changes {
		applyTriggerCopy(ch.orig, ch.cp)
		ch.orig.WatchDeliveryGroup = ch.cp.WatchDeliveryGroup
	}
	if len(untouched) > 0 {
		sp.finishDeliveryUnreachedLocked(target, untouched)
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

// resolveWatchDraftReminderLocked resolves and validates the delivery anchor
// and selected source member trigger under sp.mu so HTTP draft submission and
// expiry/dedup guards share one atomic lock scope.
func (sp *Super) resolveWatchDraftReminderLocked(reID string, reminder *inboxReminder) (anchorTrig, selectedTrig *Trigger, err error) {
	if sp == nil || reminder == nil {
		return nil, nil, nil
	}
	ref := strings.TrimPrefix(strings.TrimSpace(reID), "#")
	explicitKey := strings.TrimSpace(reminder.WatchMsgKey)
	if ref == "" {
		return nil, nil, nil
	}
	t, err := sp.deliveryTriggerLocked(ref)
	if err != nil {
		return nil, nil, err
	}
	anchorTrig = t
	if t != nil && t.WatchRuleID != "" && t.WatchMsgKey != "" {
		selectedTrig = t
		if explicitKey != "" && !t.watchBatchHasMsgKey(explicitKey) && t.WatchMsgKey != explicitKey {
			found := sp.findWatchGroupMemberForMsgKeyLocked(t.WatchDeliveryGroup, explicitKey)
			if found == nil {
				if (t.WatchBatchID != "" || t.WatchDeliveryGroup != "") &&
					sp.watchMsgKeyCancelledSelfRepliedLocked(t.WatchRuleID, explicitKey) {
					return anchorTrig, nil, errWatchSelfReplied
				}
				return anchorTrig, nil, watchDraftBadRequestError("msg-key 不属于该批次事件")
			}
			selectedTrig = found
		}
		if selectedTrig.WatchBatchID != "" && len(selectedTrig.WatchBatchMsgs) > 0 {
			anchorKey := explicitKey
			if anchorKey == "" {
				anchorKey = selectedTrig.WatchMsgKey
			}
			anchor, ok := selectedTrig.watchBatchMessage(anchorKey)
			if !ok {
				if sp.watchMsgKeyCancelledSelfRepliedLocked(selectedTrig.WatchRuleID, anchorKey) {
					return anchorTrig, selectedTrig, errWatchSelfReplied
				}
				return anchorTrig, selectedTrig, watchDraftBadRequestError("inbox 与所选批量消息的来源不匹配")
			}
			if strings.HasPrefix(anchor.InboxHref, inboxLinkPrefix) &&
				anchor.InboxHref != reminder.Href && !sameInboxTarget(anchor.InboxHref, reminder.Href) {
				return anchorTrig, selectedTrig, watchDraftBadRequestError("inbox 与所选批量消息的来源不匹配")
			}
		} else if selectedTrig.WatchOriginThread != "" {
			if expectedHref := inboxHrefForThread(selectedTrig.WatchOriginThread); expectedHref != "" &&
				expectedHref != reminder.Href && !sameInboxTarget(expectedHref, reminder.Href) {
				return anchorTrig, selectedTrig, watchDraftBadRequestError("inbox 与所选批量消息的来源不匹配")
			}
		}
		reminder.WatchRuleID = selectedTrig.WatchRuleID
		reminder.WatchMsgKey = firstNonEmpty(explicitKey, selectedTrig.WatchMsgKey)
		reminder.WatchNoAIFooter = selectedTrig.WatchNoAIFooter
		reminder.WatchBatchID = selectedTrig.WatchBatchID
		reminder.WatchDeliveryGroup = firstNonEmpty(t.WatchDeliveryGroup, selectedTrig.WatchDeliveryGroup)
		return anchorTrig, selectedTrig, nil
	}
	if explicitKey != "" && reminder.WatchRuleID == "" {
		return anchorTrig, nil, watchDraftBadRequestError("msg-key 不属于该批次事件")
	}
	return anchorTrig, selectedTrig, nil
}

func (sp *Super) findWatchGroupMemberForMsgKeyLocked(groupID, msgKey string) *Trigger {
	if sp == nil || groupID == "" || msgKey == "" {
		return nil
	}
	for _, m := range sp.st.Triggers {
		if m != nil && m.WatchDeliveryGroup == groupID && (m.watchBatchHasMsgKey(msgKey) || m.WatchMsgKey == msgKey) {
			return m
		}
	}
	if sp.db == nil {
		return nil
	}
	members, err := sp.watchDeliveryGroupTriggersLocked(sp.db, groupID)
	if err != nil {
		return nil
	}
	for _, m := range members {
		if m != nil && (m.watchBatchHasMsgKey(msgKey) || m.WatchMsgKey == msgKey) {
			return m
		}
	}
	return nil
}

// checkDraftSelfRepliedLocked guards --draft submission right before writing
// the draft entry: it always evaluates the selected source member trigger (not
// just the coalesced turn's latest anchor) against authoritative self-reply
// watermarks and refuses stale drafts.
func (sp *Super) checkDraftSelfRepliedLocked(reID string, anchorTrig, selectedTrig *Trigger, reminder *inboxReminder) error {
	if sp == nil || reminder == nil || strings.TrimSpace(reminder.Draft) == "" {
		return nil
	}
	if reminder.WatchRuleID != "" {
		if _, rule := sp.watchByIDLocked(reminder.WatchRuleID); rule != nil && rule.IncludeSelf {
			return nil
		}
	}
	srcTrig := selectedTrig
	if srcTrig == nil {
		srcTrig = anchorTrig
	}
	if srcTrig == nil {
		if id := strings.TrimPrefix(strings.TrimSpace(reID), "#"); id != "" {
			if t, err := sp.deliveryTriggerLocked(id); err == nil && t != nil {
				srcTrig = t
			}
		}
	}
	// If the caller supplied a coalesced group's anchor trigger alongside
	// another member's WatchMsgKey, resolve that member so we inspect its own
	// timestamp and topic rather than the anchor's newer source message.
	if srcTrig != nil && reminder.WatchMsgKey != "" &&
		!srcTrig.watchBatchHasMsgKey(reminder.WatchMsgKey) && srcTrig.WatchMsgKey != reminder.WatchMsgKey &&
		srcTrig.WatchDeliveryGroup != "" {
		if found := sp.findWatchGroupMemberForMsgKeyLocked(srcTrig.WatchDeliveryGroup, reminder.WatchMsgKey); found != nil {
			srcTrig = found
		}
	}
	var conv, chatKind, msgID, rootID, topic string
	var msgAt time.Time
	if srcTrig != nil {
		if srcTrig.WatchRuleID != "" {
			if _, rule := sp.watchByIDLocked(srcTrig.WatchRuleID); rule != nil && rule.IncludeSelf {
				return nil
			}
		}
		chatKind = watchTriggerChatKind(srcTrig)
		if srcTrig.WatchOriginThread != "" {
			if _, c, ok := channelOf(srcTrig.WatchOriginThread); ok {
				conv = c
			}
		}
		if reminder.WatchMsgKey != "" && len(srcTrig.WatchBatchMsgs) > 0 {
			if m, ok := srcTrig.watchBatchMessage(reminder.WatchMsgKey); ok {
				msgID = m.MsgID
				rootID = m.RootID
				topic = firstNonEmpty(m.Topic, topicOf(m.Thread))
				msgAt = m.At
			} else if srcTrig.WatchBatchID != "" {
				if sp.watchMsgKeyCancelledSelfRepliedLocked(firstNonEmpty(reminder.WatchRuleID, srcTrig.WatchRuleID), reminder.WatchMsgKey) {
					return errWatchSelfReplied
				}
			}
		}
		if msgAt.IsZero() {
			msgID = srcTrig.WatchOriginMsgID
			rootID = srcTrig.WatchOriginRootID
			topic = firstNonEmpty(srcTrig.WatchOriginTopic, topicOf(srcTrig.WatchOriginThread))
			msgAt = srcTrig.watchLatestMsgAt()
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
		} else if srcTrig != nil {
			keys = append(keys, watchTriggerHitKeys(srcTrig)...)
		}
		if ruleID == "" && srcTrig != nil {
			ruleID = srcTrig.WatchRuleID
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
