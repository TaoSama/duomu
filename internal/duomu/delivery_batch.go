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
		(target != routerName && t.Source == inboxDraftSource) || workerInitialBrief(t, target)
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
		(a.LarkRequest.Doc == nil) == (b.LarkRequest.Doc == nil)
}

func sameWatchDeliveryGroup(a, b *Trigger) bool {
	if a == nil || b == nil {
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

func coalesceWatchBatch(list []*Trigger, start int) []*Trigger {
	anchor := list[start]
	batch := make([]*Trigger, 0, min(len(list)-start, maxDeliveryBatch))
	for i := start; i < len(list) && len(batch) < maxDeliveryBatch; i++ {
		t := list[i]
		if !watchCoalesceable(t, routerName) || !sameWatchDeliveryGroup(anchor, t) {
			continue
		}
		batch = append(batch, t)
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
	if sp != nil && sp.s != nil && sp.s.ext != nil && sp.s.ext.store != nil && t.WatchOriginThread != "" {
		if _, conv, ok := channelOf(t.WatchOriginThread); ok {
			if c, found := sp.s.ext.store.conv(conv); found {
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

// routerDeliveryBatchLocked schedules Router deliveries with wait-time aging
// and DM-approval prioritization while capping consecutive external turns so
// internal worker reports cannot starve. Human chat, handoffs, and retry IDs
// keep their existing priority.
func (sp *Super) routerDeliveryBatchLocked(list []*Trigger, retrying bool) ([]*Trigger, bool) {
	batch, tracked := deliveryBatch(list, routerName)
	if retrying || len(batch) == 0 || tracked {
		return batch, tracked
	}
	first := batch[0]
	if first.Source == "chat" || routerHandoffDelivery(first, routerName) ||
		(!externalDelivery(first) && isolatedDelivery(first, routerName)) {
		return batch, tracked
	}

	// Find the first eligible ordinary background trigger (stopping before any
	// legacy chat or non-external isolated boundary) and the highest-priority
	// external trigger by effective wait age (FIFO on ties).
	now := sp.now()
	ordIdx := -1
	ordBlocked := false
	bestExtIdx := -1
	var bestExtWait, bestExtEff time.Duration
	bestExtDMApproval := false
	for i, t := range list {
		if t.HoldForHuman {
			continue
		}
		if externalDelivery(t) {
			wait, eff, dmApproval := sp.externalEffectiveAgeLocked(t, now)
			if bestExtIdx < 0 || eff > bestExtEff {
				bestExtIdx = i
				bestExtWait = wait
				bestExtEff = eff
				bestExtDMApproval = dmApproval
			}
			continue
		}
		if !ordBlocked && ordIdx < 0 {
			if t.Source != "chat" && !isolatedDelivery(t, routerName) {
				ordIdx = i
			} else {
				ordBlocked = true
			}
		}
	}

	pickExternal := func(idx int) ([]*Trigger, bool) {
		t := list[idx]
		if watchCoalesceable(t, routerName) {
			return coalesceWatchBatch(list, idx), tracksDelivery(t, routerName)
		}
		return list[idx : idx+1 : idx+1], tracksDelivery(t, routerName)
	}

	if bestExtIdx < 0 {
		return batch, tracked
	}
	if ordIdx < 0 {
		if externalDelivery(first) {
			return pickExternal(bestExtIdx)
		}
		return batch, tracked
	}

	// Hard anti-starvation guard: after routerMaxConsecutiveExternal turns of
	// external work, always yield one turn to queued ordinary background work.
	if sp.routerConsecutiveExternal >= routerMaxConsecutiveExternal {
		return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
	}

	ordWait := triggerWaitAge(now, list[ordIdx].At)
	urgentExternal := (bestExtDMApproval || bestExtWait >= routerExternalAgingSLA) && bestExtEff > ordWait
	if sp.routerConsecutiveExternal > 0 {
		if urgentExternal {
			return pickExternal(bestExtIdx)
		}
		return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
	}
	if bestExtIdx < ordIdx || urgentExternal {
		return pickExternal(bestExtIdx)
	}
	return selectDeliveryBatch(list[ordIdx:], routerName, ordIdx > 0)
}
