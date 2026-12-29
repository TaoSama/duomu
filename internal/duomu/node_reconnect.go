package duomu

import (
	"errors"
	"time"
)

var errHubFenced = errors.New("hub answered 503 ha_fenced")

type nodeReconnectBackoff struct {
	delay             time.Duration
	consecutiveFenced int
}

func (b *nodeReconnectBackoff) next(err error, candidates int) time.Duration {
	const maxDelay = 32 * time.Second
	// Skip a standby at a safe pace. Count a full round of fenced
	// candidates as one failure so an unavailable cluster backs off too.
	if errors.Is(err, errHubFenced) {
		b.consecutiveFenced++
		if b.consecutiveFenced < candidates {
			return time.Second
		}
	}
	b.consecutiveFenced = 0
	delay := max(time.Second, b.delay)
	b.delay = min(2*delay, maxDelay)
	return delay
}
