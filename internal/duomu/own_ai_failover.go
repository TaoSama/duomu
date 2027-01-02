package duomu

import (
	"slices"
	"time"
)

// ownAIRest is how long a channel rests after a spent rate limit, which names
// no reset time.
const ownAIRest = 5 * time.Minute

// isOwnAIRequest reports whether t is the owner's own /ai in Feishu, a chat or
// a document. Only these move off a rate limit at once and avoid resting
// channels: dispatches, bots and other people's requests do neither.
func isOwnAIRequest(c InboxConv, t *Trigger) bool {
	return t != nil && servesOwner(c, t) && !t.LarkRequest.OtherTrigger
}

// ownAITurn reports whether w was answering the owner's own /ai, and whether a
// backup that is not resting could take it over.
func (sp *Super) ownAITurn(w *Worker, request *Trigger) (own, fresh bool) {
	_, convID, _ := channelOf(w.Thread)
	c, ok := sp.extHost().store.conv(convID)
	if !ok || !isOwnAIRequest(c, request) {
		return false, false
	}
	failed := workerTargetRef(w)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	_, fresh = sp.pickBackupForRequestLocked(c, request, failed, appendTriedChannel(request.ConvTriedChannels, failed), nil, true, sp.now())
	return true, fresh
}

// restOwnAIChannel keeps the owner's next /ai requests off a rate-limited
// channel for a while. It stays apart from the dispatch cooldowns, which
// default dispatches read too, and a restart may forget it.
func (sp *Super) restOwnAIChannel(target routerTargetRef) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.dispatchFailoverConfiguredLocked() {
		return
	}
	ensureMap(&sp.ownAIRests)
	sp.ownAIRests[target.key()] = sp.now().Add(ownAIRest)
}

func (sp *Super) ownAIRestingLocked(target routerTargetRef, now time.Time) bool {
	return sp.ownAIRests[normalizedConvTarget(target).key()].After(now)
}

// pickBackupForRequestLocked is pickDedicatedFallbackTargetForConvLocked with
// an order of its own for the owner's /ai: a rested backup with room, then a
// rested one on a full computer, then, unless freshOnly, a resting one. A short
// rate limit may have passed by then; no channel at all is a sure failure.
func (sp *Super) pickBackupForRequestLocked(c InboxConv, t *Trigger, failed routerTargetRef, tried []string, restrictMachine *string, freshOnly bool, now time.Time) (convChannelTarget, bool) {
	if !isOwnAIRequest(c, t) || !sp.dispatchFailoverConfiguredLocked() {
		return sp.pickDedicatedFallbackTargetForConvLocked(failed, tried, restrictMachine, now)
	}
	resting := slices.Clone(tried)
	var full []string
	for _, slot := range sp.st.Settings.DispatchFailover.Chain {
		target := normalizedConvTarget(slot.target())
		if sp.ownAIRestingLocked(target, now) {
			resting = append(resting, target.key())
		} else if sp.machineFullLocked(target.Machine) {
			full = append(full, target.key())
		}
	}
	skips := [][]string{slices.Concat(resting, full), resting}
	if !freshOnly {
		skips = append(skips, tried)
	}
	for _, skip := range skips {
		if picked, ok := sp.pickDispatchFallbackTargetLocked(failed, skip, restrictMachine, now); ok {
			return picked, true
		}
	}
	return convChannelTarget{}, false
}

func (sp *Super) machineFullLocked(machine string) bool {
	if sp.s == nil || sp.s.herdr == nil {
		return false
	}
	m, err := sp.s.herdr.machine(machine)
	return err == nil && sp.checkMachineCapacityLocked(*m, sp.cachedAllMachineCores()) != nil
}
