package duomu

import "time"

const (
	reconnectSeenGrace    = 30 * time.Second
	reconnectVerifyWindow = 10 * time.Second
)

func (sp *seenPanes) recordReconnectLocked(machine string, epoch uint64, now time.Time) {
	if epoch == 0 || sp.baselineEpoch[machine] == 0 || epoch <= sp.baselineEpoch[machine] {
		return
	}
	if sp.reconnectEpoch[machine] < epoch {
		sp.reconnectEpoch[machine] = epoch
		sp.reconnectAt[machine] = now
	}
}

// sameClearedSeenSeq reports whether a pane that transiently left "done"
// (for example, a dialog or status check glitch while CompletionSeq stayed
// unchanged) returned to "done" with the exact same monotonic CompletionSeq
// that was already acknowledged as seen.
func sameClearedSeenSeq(e *seenPaneState, round seenRound) bool {
	if e == nil || e.Done || !round.HasAgent || round.CompletionSeq == 0 || e.lastSeenSeq != round.CompletionSeq {
		return false
	}
	if !e.SeenAt.IsZero() && round.ActivityAt.After(e.SeenAt) {
		return false
	}
	return true
}

// isReconnectSeenReplayLocked reports whether a done observation during a
// machine's reconnect baseline or grace window is a replay of an already-seen
// round rather than new work. Pending titles temporarily preserve the read
// state. A completed lookup must provide transcript activity to keep it read.
func (sp *seenPanes) isReconnectSeenReplayLocked(machine string, e *seenPaneState, round seenRound, now time.Time, isBaseline bool) bool {
	if e == nil || !e.Done || !e.Seen || e.SeenAt.IsZero() {
		return false
	}
	reconnAt := sp.reconnectAt[machine]
	if reconnAt.IsZero() || reconnAt.Before(e.SeenAt) {
		return false
	}
	if !isBaseline && now.Sub(reconnAt) > reconnectSeenGrace {
		return false
	}
	if round.ActivityPending {
		return now.Sub(reconnAt) < reconnectVerifyWindow
	}
	return !round.ActivityAt.IsZero() && !round.ActivityAt.After(e.SeenAt)
}

// verifyReconnectSuppressedLocked re-evaluates a reconnect-suppressed seen
// round as fresh activity arrives. It returns true for new activity, or
// when the initial lookup times out or finishes without transcript activity.
func (sp *seenPanes) verifyReconnectSuppressedLocked(machine string, e *seenPaneState, round seenRound, now time.Time) bool {
	if e == nil || !e.Seen || e.reconnectSuppressedAt.IsZero() {
		return false
	}
	if e.reconnectWaitingTitles {
		if round.ActivityPending {
			return now.Sub(sp.reconnectAt[machine]) >= reconnectVerifyWindow
		}
		if round.ActivityAt.IsZero() || round.ActivityAt.After(e.SeenAt) {
			return true
		}
		e.reconnectWaitingTitles = false
		e.reconnectSuppressedAt = time.Time{}
		return false
	}
	if round.ActivityAt.IsZero() {
		return false
	}
	if round.ActivityAt.After(e.SeenAt) {
		return true
	}
	if !round.ActivityFetchedAt.IsZero() {
		if round.ActivityFetchedAt.After(e.reconnectSuppressedAt) {
			e.reconnectSuppressedAt = time.Time{}
		}
	} else if now.Sub(e.reconnectSuppressedAt) > reconnectVerifyWindow {
		e.reconnectSuppressedAt = time.Time{}
	}
	return false
}
