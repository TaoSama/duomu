package duomu

import (
	"slices"
	"strings"
	"time"
)

const (
	maxDeliveryBatch = 20

	// watchDMApprovalPriorityBoost lifts direct-message approval watches ahead
	// of fresh background worker bursts without letting them starve aged work.
	watchDMApprovalPriorityBoost = 45 * time.Second
	// routerExternalAgingSLA is the wait time after which an aged external
	// event is no longer displaced by newly arrived ordinary background work.
	routerExternalAgingSLA = 30 * time.Second
	// routerMaxConsecutiveExternal caps back-to-back external turns whenever
	// ordinary background work is waiting, guaranteeing workers never starve.
	routerMaxConsecutiveExternal = 2
)

// Give external events, private Workbench questions, and dedicated drafts
// their own turns. Keep other receipt-backed prompts on their own retry policy.
func deliveryBatch(list []*Trigger, target string) ([]*Trigger, bool) {
	return selectDeliveryBatch(list, target, false)
}

func selectDeliveryBatch(list []*Trigger, target string, skippedExternal bool) ([]*Trigger, bool) {
	for _, t := range list {
		if routerHandoffDelivery(t, target) {
			return []*Trigger{t}, true
		}
	}
	hasHuman := target == routerName && slices.ContainsFunc(list, func(t *Trigger) bool {
		return t.Source == "chat" && !externalDelivery(t) && tracksDelivery(t, target)
	})
	if hasHuman {
		// Keep human chat and held notices in arrival order. When notices are
		// present, one human turn reserves a slot and releases at most one full
		// batch; other human turns and overflow remain queued for the next tick.
		hasHeld := slices.ContainsFunc(list, func(t *Trigger) bool { return t.HoldForHuman && !isolatedDelivery(t, target) })
		chatLimit := maxDeliveryBatch
		if hasHeld {
			chatLimit = 1
		}
		chats := map[*Trigger]bool{}
		for _, t := range list {
			if t.Source != "chat" || isolatedDelivery(t, target) || hasHeld && !tracksDelivery(t, target) {
				continue
			}
			if len(chats) < chatLimit {
				chats[t] = true
			}
		}
		heldLimit := maxDeliveryBatch - len(chats)
		chat, held := make([]*Trigger, 0, maxDeliveryBatch), 0
		tracked := false
		for _, t := range list {
			if chats[t] {
				chat = append(chat, t)
			} else if t.HoldForHuman && held < heldLimit && !isolatedDelivery(t, target) {
				chat = append(chat, t)
				held++
			} else {
				continue
			}
			tracked = tracked || tracksDelivery(t, target)
		}
		return chat, tracked
	}
	// Held notices only travel with human chat. Skip them without changing
	// the caller's queue snapshot.
	for len(list) > 0 && target == routerName && list[0].HoldForHuman {
		list = list[1:]
	}
	if len(list) == 0 {
		return nil, false
	}
	first := list[0]
	tracked := tracksDelivery(first, target)
	if first.Source == wbAskSource && target != routerName {
		return nil, false
	}
	if watchCoalesceable(first, target) {
		return coalesceWatchBatch(list, 0), tracked
	}
	if isolatedDelivery(first, target) {
		return list[:1:1], tracked
	}
	batch := make([]*Trigger, 0, min(len(list), maxDeliveryBatch))
	hasChat := false
	for _, t := range list {
		if target == routerName {
			if t.HoldForHuman {
				continue
			}
			if externalDelivery(t) && !hasChat {
				skippedExternal = true
				continue
			}
		}
		// Legacy chat keeps its queue position relative to external events.
		if (skippedExternal && t.Source == "chat") || isolatedDelivery(t, target) || tracksDelivery(t, target) != tracked {
			break
		}
		batch = append(batch, t)
		hasChat = hasChat || t.Source == "chat"
		if len(batch) == maxDeliveryBatch {
			break
		}
	}
	return batch, tracked
}

func externalDelivery(t *Trigger) bool {
	return strings.HasPrefix(t.Source, extThreadPrefix) || t.WatchOriginSource != ""
}

func isolatedDelivery(t *Trigger, target string) bool {
	return externalDelivery(t) || t.Source == wbAskSource || t.Source == inboxDraftResultSource ||
		(t.Source == inboxDraftSource && (target != routerName || t.DraftAuthScope != nil)) || workerInitialBrief(t, target)
}

func watchCoalesceable(t *Trigger, target string) bool {
	return target == routerName && t != nil && t.Source == watchSource &&
		t.WatchOriginSource != "" && t.WatchOriginThread != "" &&
		t.WatchRuleID != "" && t.WatchReplyMode != "" &&
		t.DraftRequest == nil && !tracksDelivery(t, target)
}

func sameLarkActor(a, b *Trigger) bool {
	if a.LarkRequest == nil && b.LarkRequest == nil {
		return true
	}
	if a.LarkRequest == nil || b.LarkRequest == nil {
		return false
	}
	return a.LarkRequest.Actor == b.LarkRequest.Actor &&
		a.LarkRequest.Grant == b.LarkRequest.Grant &&
		a.LarkRequest.PublicEpoch == b.LarkRequest.PublicEpoch &&
		a.LarkRequest.OtherTrigger == b.LarkRequest.OtherTrigger &&
		(!a.LarkRequest.OtherTrigger || a.LarkRequest.Sender == b.LarkRequest.Sender) &&
		(a.LarkRequest.Doc == nil) == (b.LarkRequest.Doc == nil)
}

func sameWatchDeliveryGroup(a, b *Trigger) bool {
	if a == nil || b == nil {
		return false
	}
	// Never mix triggers that already belong to different persisted delivery
	// groups (or mix a persisted group with an ungrouped fresh trigger).
	if (a.WatchDeliveryGroup != "" || b.WatchDeliveryGroup != "") && a.WatchDeliveryGroup != b.WatchDeliveryGroup {
		return false
	}
	return a.Source == watchSource && b.Source == watchSource &&
		a.Thread == b.Thread &&
		a.WatchOriginSource == b.WatchOriginSource &&
		a.WatchOriginThread == b.WatchOriginThread &&
		a.WatchRuleID == b.WatchRuleID &&
		a.WatchReplyMode == b.WatchReplyMode &&
		a.WatchNoAIFooter == b.WatchNoAIFooter &&
		sameLarkActor(a, b)
}

func isCoalescedWatchList(list []*Trigger) bool {
	if len(list) <= 1 {
		return false
	}
	for i := 1; i < len(list); i++ {
		if !sameWatchDeliveryGroup(list[0], list[i]) {
			return false
		}
	}
	return true
}

func sortCoalescedWatchList(list []*Trigger) {
	slices.SortStableFunc(list, func(a, b *Trigger) int {
		atA, atB := a.watchLatestMsgAt(), b.watchLatestMsgAt()
		if !atA.Equal(atB) {
			return atA.Compare(atB)
		}
		if !a.At.Equal(b.At) {
			return a.At.Compare(b.At)
		}
		return strings.Compare(a.ID, b.ID)
	})
}

func coalesceWatchBatch(list []*Trigger, start int) []*Trigger {
	anchor := list[start]
	anchorPendingMedia := len(anchor.LarkMediaRefs) > 0
	batch := make([]*Trigger, 0, min(len(list)-start, maxDeliveryBatch))
	for i := start; i < len(list) && len(batch) < maxDeliveryBatch; i++ {
		t := list[i]
		if !watchCoalesceable(t, routerName) || !sameWatchDeliveryGroup(anchor, t) {
			continue
		}
		// Never pull a trigger with pending media downloads into a ready batch
		// (that would stall an already deliverable turn behind a slow fetch).
		if i != start && !anchorPendingMedia && len(t.LarkMediaRefs) > 0 {
			continue
		}
		batch = append(batch, t)
	}
	if len(batch) > 1 {
		sortCoalescedWatchList(batch)
	}
	return batch
}

func (sp *Super) watchDMApprovalDeliveryLocked(t *Trigger) bool {
	if t == nil || t.Source != watchSource || t.WatchReplyMode != watchReplyModeApproval {
		return false
	}
	if t.WatchOriginChatKind != "" {
		return t.WatchOriginChatKind == watchScopeDM
	}
	if sp != nil && sp.s != nil && sp.extHost() != nil && sp.extHost().store != nil && t.WatchOriginThread != "" {
		if _, conv, ok := channelOf(t.WatchOriginThread); ok {
			if c, found := sp.extHost().store.conv(conv); found {
				return c.Kind == watchScopeDM
			}
		}
	}
	return false
}

func triggerWaitAge(now, at time.Time) time.Duration {
	if now.IsZero() || at.IsZero() || at.After(now) {
		return 0
	}
	return now.Sub(at)
}

func (sp *Super) externalEffectiveAgeLocked(t *Trigger, now time.Time) (wait, effective time.Duration, dmApproval bool) {
	wait = triggerWaitAge(now, t.At)
	effective = wait
	if sp.watchDMApprovalDeliveryLocked(t) {
		dmApproval = true
		effective += watchDMApprovalPriorityBoost
	}
	return wait, effective, dmApproval
}

// trimRouterBatchByProjectScopeLocked splits a Router batch only where strict
// project isolation, conflicted scope bindings, or differing effective standing
// instructions require separate turns. Non-strict triggers across different
// topics, directories, and unscoped events stay batched up to maxDeliveryBatch.
func (sp *Super) trimRouterBatchByProjectScopeLocked(batch []*Trigger) []*Trigger {
	if sp == nil || len(batch) <= 1 || isCoalescedWatchList(batch) {
		return batch
	}
	anchor := sp.triggerEffectiveScopeLocked(batch[0], nil)
	out := make([]*Trigger, 0, len(batch))
	out = append(out, batch[0])
	for _, t := range batch[1:] {
		cur := sp.triggerEffectiveScopeLocked(t, nil)
		if !routerBatchScopesCompatible(anchor, cur) {
			break
		}
		out = append(out, t)
	}
	return out
}

// routerDeliveryBatchLocked schedules Router deliveries with wait-time aging
// and DM-approval prioritization while capping consecutive external turns so
// internal worker reports cannot starve. Human chat, handoffs, and retry IDs
// keep their existing priority.
func (sp *Super) routerDeliveryBatchLocked(list []*Trigger, retrying bool) ([]*Trigger, bool) {
	batch, tracked := sp.selectRouterDeliveryBatchLocked(list, retrying)
	if retrying || len(batch) <= 1 {
		return batch, tracked
	}
	trimmed := sp.trimRouterBatchByProjectScopeLocked(batch)
	if len(trimmed) == len(batch) {
		return batch, tracked
	}
	trimmedTracked := false
	for _, t := range trimmed {
		if tracksDelivery(t, routerName) {
			trimmedTracked = true
			break
		}
	}
	return trimmed, trimmedTracked
}

func (sp *Super) selectRouterDeliveryBatchLocked(list []*Trigger, retrying bool) ([]*Trigger, bool) {
	batch, tracked := deliveryBatch(list, routerName)
	if retrying || len(batch) == 0 || tracked || routerHandoffDelivery(batch[0], routerName) {
		return batch, tracked
	}
	queue, priority := sp.routerPriorityQueueLocked(list, false)
	if priority {
		return queue, false
	}
	if len(queue) != len(list) {
		// The priority batches have used their allowance. Only ordinary
		// candidates may participate in this round, including in coalescing.
		list = queue
		batch, tracked = deliveryBatch(list, routerName)
	}
	if len(batch) == 0 || routerBatchBoundary(batch[0]) {
		return batch, tracked
	}
	first := batch[0]

	// Scan up to the first hard scheduling boundary (legacy untracked chat,
	// non-external isolated delivery, or receipt-tracked item). Neither
	// ordinary nor external candidates may cross that boundary.
	now := sp.now()
	boundary := len(list)
	ordIdx := -1
	bestReadyExtIdx := -1
	var bestReadyWait, bestReadyEff time.Duration
	bestReadyDM := false
	bestPendingExtIdx := -1
	var bestPendingEff time.Duration
	for i, t := range list {
		if t.HoldForHuman {
			continue
		}
		if routerBatchBoundary(t) {
			boundary = i
			break
		}
		if externalDelivery(t) {
			wait, eff, dmApproval := sp.externalEffectiveAgeLocked(t, now)
			if len(t.LarkMediaRefs) > 0 {
				if bestPendingExtIdx < 0 || eff > bestPendingEff {
					bestPendingExtIdx = i
					bestPendingEff = eff
				}
				continue
			}
			if bestReadyExtIdx < 0 || eff > bestReadyEff {
				bestReadyExtIdx = i
				bestReadyWait = wait
				bestReadyEff = eff
				bestReadyDM = dmApproval
			}
			continue
		}
		if ordIdx < 0 {
			ordIdx = i
		}
	}
	eligible := list[:boundary]

	pickExternal := func(idx int) ([]*Trigger, bool) {
		t := eligible[idx]
		if watchCoalesceable(t, routerName) {
			return coalesceWatchBatch(eligible, idx), tracksDelivery(t, routerName)
		}
		return eligible[idx : idx+1 : idx+1], tracksDelivery(t, routerName)
	}

	// If no external candidate is immediately deliverable (only pending-media
	// watches exist), let ready ordinary work run instead of stalling behind
	// an attachment download.
	if bestReadyExtIdx < 0 {
		if ordIdx >= 0 {
			return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
		}
		if bestPendingExtIdx >= 0 {
			return pickExternal(bestPendingExtIdx)
		}
		return batch, tracked
	}
	if ordIdx < 0 {
		if externalDelivery(first) {
			return pickExternal(bestReadyExtIdx)
		}
		return batch, tracked
	}

	// Hard anti-starvation guard: after routerMaxConsecutiveExternal turns of
	// external work, always yield one turn to queued ordinary background work.
	if sp.routerConsecutiveExternal >= routerMaxConsecutiveExternal {
		return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
	}

	ordWait := triggerWaitAge(now, eligible[ordIdx].At)
	urgentExternal := (bestReadyDM || bestReadyWait >= routerExternalAgingSLA) && bestReadyEff > ordWait
	if sp.routerConsecutiveExternal > 0 {
		if urgentExternal {
			return pickExternal(bestReadyExtIdx)
		}
		return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
	}
	if bestReadyExtIdx < ordIdx || urgentExternal {
		return pickExternal(bestReadyExtIdx)
	}
	return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
}
