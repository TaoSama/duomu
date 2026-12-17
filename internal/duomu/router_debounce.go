package duomu

import (
	"slices"
	"strings"
	"time"
)

const (
	// Dual-track & typing-aware router coalescing windows:
	// - Option picks and isolated batches (handoff / Workbench / Feishu / drafts): 0ms immediate
	// - Web human chat: 1s quiet window, auto-extended while typing/uploading (cap 7s)
	// - External channel human chat: 1.8s quiet window (cap 4.5s)
	// - Non-human events (worker / timer / webhook / system): 3.5s quiet window (cap 6s)
	routerDebounceBackground       = 3500 * time.Millisecond
	routerDebounceBackgroundMax    = 6 * time.Second
	routerDebounceExternalHuman    = 1800 * time.Millisecond
	routerDebounceExternalHumanMax = 4500 * time.Millisecond
	routerDebounceWebHuman         = 1000 * time.Millisecond
	routerDebounceWebHumanMax      = 7 * time.Second
	routerTypingTTL                = 2200 * time.Millisecond
)

type routerDeliveryTrack int

const (
	routerTrackImmediate routerDeliveryTrack = iota
	routerTrackWebHuman
	routerTrackExternalHuman
	routerTrackBackground
)

func routerTriggerTrack(t *Trigger) routerDeliveryTrack {
	if t == nil {
		return routerTrackBackground
	}
	if t.Immediate || isRouterHandoff(t) || isLarkSource(t.Source) || t.Source == wbAskSource || t.Source == inboxDraftSource {
		return routerTrackImmediate
	}
	if t.Source != "chat" {
		return routerTrackBackground
	}
	if strings.HasPrefix(t.Text, "[The human picked option \"") {
		return routerTrackImmediate
	}
	if t.From != "" && t.From != "you" && t.From != "human" {
		return routerTrackExternalHuman
	}
	return routerTrackWebHuman
}

// routerDeliveryWait returns how long the Router should hold a queued batch to
// coalesce bursts before waking up, or 0 when ready to deliver immediately.
func routerDeliveryWait(list []*Trigger, typingUntil, now time.Time) time.Duration {
	if len(list) == 0 {
		return 0
	}
	var (
		hasWeb, hasExt, hasBg bool
		webFirst, webLast     time.Time
		extFirst, extLast     time.Time
		bgFirst, bgLast       time.Time
	)
	updateBounds := func(ts time.Time, has *bool, first, last *time.Time) {
		if ts.IsZero() {
			return
		}
		if !*has {
			*has = true
			*first, *last = ts, ts
			return
		}
		if ts.Before(*first) {
			*first = ts
		}
		if ts.After(*last) {
			*last = ts
		}
	}
	for _, t := range list {
		if t == nil {
			continue
		}
		switch routerTriggerTrack(t) {
		case routerTrackImmediate:
			return 0
		case routerTrackWebHuman:
			updateBounds(t.At, &hasWeb, &webFirst, &webLast)
		case routerTrackExternalHuman:
			updateBounds(t.At, &hasExt, &extFirst, &extLast)
		default:
			updateBounds(t.At, &hasBg, &bgFirst, &bgLast)
		}
	}
	windowWait := func(first, last time.Time, quiet, maxWait time.Duration, activeUntil time.Time) time.Duration {
		capAt := first.Add(maxWait)
		if !now.Before(capAt) {
			return 0
		}
		due := last.Add(quiet)
		if !activeUntil.IsZero() && activeUntil.After(due) {
			due = activeUntil
		}
		if due.After(capAt) {
			due = capAt
		}
		if !now.Before(due) {
			return 0
		}
		return due.Sub(now)
	}
	if hasWeb || hasExt {
		best := time.Duration(-1)
		if hasWeb {
			best = windowWait(webFirst, webLast, routerDebounceWebHuman, routerDebounceWebHumanMax, typingUntil)
		}
		if hasExt {
			w := windowWait(extFirst, extLast, routerDebounceExternalHuman, routerDebounceExternalHumanMax, time.Time{})
			if best < 0 || w < best {
				best = w
			}
		}
		if best < 0 {
			return 0
		}
		return best
	}
	if hasBg {
		return windowWait(bgFirst, bgLast, routerDebounceBackground, routerDebounceBackgroundMax, time.Time{})
	}
	return 0
}

// routerDebounceRemaining selects the next Router batch and computes any
// remaining coalescing delay under a single lock so concurrent receipt updates
// cannot race with deliveryBatch.
func (sp *Super) routerDebounceRemaining(list []*Trigger, now time.Time) time.Duration {
	if sp == nil || len(list) == 0 {
		return 0
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.routerDebounceDisabled {
		return 0
	}
	sorted := slices.Clone(list)
	slices.SortStableFunc(sorted, func(a, b *Trigger) int { return a.At.Compare(b.At) })
	batch, retrying := sp.pendingRejectedDeliveryLocked(routerName, sorted)
	if retrying {
		return 0
	}
	batch, _ = sp.routerDeliveryBatchLocked(batch, false)
	return routerDeliveryWait(batch, sp.webTypingUntilLocked(now), now)
}

func (sp *Super) wakeRouterLoop() {
	if sp == nil || sp.routerWakeCh == nil {
		return
	}
	select {
	case sp.routerWakeCh <- struct{}{}:
	default:
	}
}

func (sp *Super) scheduleRouterDebounceWakeLocked(wait time.Duration, now time.Time) {
	if sp == nil || sp.routerWakeCh == nil || sp.routerDebounceDisabled {
		return
	}
	if wait <= 0 {
		sp.wakeRouterLoop()
		return
	}
	due := now.Add(wait)
	if sp.routerDebounceTimer != nil && !sp.routerDebounceDueAt.IsZero() && !due.Before(sp.routerDebounceDueAt) {
		return
	}
	if sp.routerDebounceTimer != nil {
		sp.routerDebounceTimer.Stop()
	}
	sp.routerDebounceDueAt = due
	sp.routerDebounceTimer = time.AfterFunc(wait, sp.wakeRouterLoop)
}

func (sp *Super) stopRouterDebounceTimer() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	if sp.routerDebounceTimer != nil {
		sp.routerDebounceTimer.Stop()
		sp.routerDebounceTimer = nil
	}
	sp.routerDebounceDueAt = time.Time{}
	sp.mu.Unlock()
}

func (sp *Super) hasQueuedWebHumanLocked() bool {
	if sp == nil || sp.st == nil {
		return false
	}
	for _, t := range sp.st.Triggers {
		if t != nil && t.Status == "queued" && routerTriggerTrack(t) == routerTrackWebHuman {
			return true
		}
	}
	return false
}

const (
	defaultTypingClient = "default"
	maxTypingClients    = 64
)

func normalizeTypingClient(id string) string {
	id = clip(strings.TrimSpace(id), 80)
	if id == "" {
		return defaultTypingClient
	}
	return id
}

// webTypingUntilLocked prunes expired client signals and returns the latest
// active typing/uploading deadline across all connected browser tabs.
func (sp *Super) webTypingUntilLocked(now time.Time) time.Time {
	var latest time.Time
	for id, until := range sp.webTyping {
		if !now.Before(until) {
			delete(sp.webTyping, id)
			continue
		}
		if until.After(latest) {
			latest = until
		}
	}
	return latest
}

func (sp *Super) clearWebTypingClientLocked(clientID string, now time.Time) {
	if len(sp.webTyping) == 0 {
		return
	}
	delete(sp.webTyping, normalizeTypingClient(clientID))
	for id, until := range sp.webTyping {
		if !now.Before(until) {
			delete(sp.webTyping, id)
		}
	}
}

// SetWebTyping updates the default client's active typing/uploading signal.
func (sp *Super) SetWebTyping(active bool) {
	sp.setWebTypingClientAt(defaultTypingClient, active, sp.now())
}

// SetWebTypingFor updates an independent client/tab's typing/uploading signal
// used to extend the Web human coalescing window (up to routerDebounceWebHumanMax).
// Clearing the last active client while a Web human message is queued wakes
// the router loop immediately; clearing one tab never cancels another tab's
// active upload or typing heartbeat.
func (sp *Super) SetWebTypingFor(clientID string, active bool) {
	sp.setWebTypingClientAt(clientID, active, sp.now())
}

func (sp *Super) setWebTypingClientAt(clientID string, active bool, now time.Time) {
	if sp == nil {
		return
	}
	key := normalizeTypingClient(clientID)
	sp.mu.Lock()
	wasActive := !sp.webTypingUntilLocked(now).IsZero()
	if active {
		if sp.webTyping == nil {
			sp.webTyping = map[string]time.Time{}
		}
		if _, exists := sp.webTyping[key]; !exists && len(sp.webTyping) >= maxTypingClients {
			var oldestKey string
			var oldestAt time.Time
			for k, u := range sp.webTyping {
				if oldestKey == "" || u.Before(oldestAt) {
					oldestKey, oldestAt = k, u
				}
			}
			if oldestKey != "" {
				delete(sp.webTyping, oldestKey)
			}
		}
		sp.webTyping[key] = now.Add(routerTypingTTL)
		sp.mu.Unlock()
		return
	}
	delete(sp.webTyping, key)
	latest := sp.webTypingUntilLocked(now)
	stillActive := !latest.IsZero()
	hasQueued := sp.hasQueuedWebHumanLocked()
	if stillActive && hasQueued {
		if rem := latest.Sub(now); rem > 0 {
			sp.scheduleRouterDebounceWakeLocked(rem, now)
		}
	}
	shouldWake := wasActive && !stillActive && hasQueued
	sp.mu.Unlock()
	if shouldWake {
		sp.wakeRouterLoop()
	}
}
