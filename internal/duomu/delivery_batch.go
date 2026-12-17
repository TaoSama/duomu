package duomu

import (
	"slices"
	"strings"
)

const maxDeliveryBatch = 20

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

// After an external turn, give ordinary work a turn even if more external
// events are older. Keep FIFO within each group and retain the existing
// priority for human chat, handoffs and the reserved set of retry IDs.
func (sp *Super) routerDeliveryBatchLocked(list []*Trigger, retrying bool) ([]*Trigger, bool) {
	batch, tracked := deliveryBatch(list, routerName)
	if retrying || !sp.routerPreferOrdinary || len(batch) == 0 || !externalDelivery(batch[0]) {
		return batch, tracked
	}
	for i, t := range list {
		if t.HoldForHuman || externalDelivery(t) {
			continue
		}
		// Only background work gets this slot. A legacy chat trigger
		// without a receipt keeps its existing queue position.
		if t.Source != "chat" && !isolatedDelivery(t, routerName) {
			return selectDeliveryBatch(list[i:], routerName, true)
		}
		break
	}
	return batch, tracked
}
