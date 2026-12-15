package duomu

import (
	"context"
	"time"
)

const (
	startingRecoveryListWait  = tickListWait
	startingRecoveryOpWait    = 5 * time.Second
	startingRecoveryRetryBase = 2 * time.Second
	startingRecoveryRetryMax  = 30 * time.Second
)

type startingRecoveryState struct {
	running     bool
	failures    int
	retryAt     time.Time
	retryEpoch  uint64
	topologyGen uint64
	done        chan struct{}
}

func startingRecoveryRetryDelay(failures int) time.Duration {
	if failures <= 1 {
		return startingRecoveryRetryBase
	}
	return min(startingRecoveryRetryBase<<min(failures-1, 4), startingRecoveryRetryMax)
}

func (sp *Super) noteRecoveryTopologyChange() {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	sp.startingRecovery.topologyGen++
	wake := sp.startingRecoveryPending
	if wake {
		sp.startingRecovery.retryAt = time.Time{}
		sp.startingRecovery.failures = 0
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
	if wake {
		sp.wakeRouterLoop()
	}
}

// startStartingRecovery launches at most one background startup-recovery pass
// when orphan starting workers are pending and retry backoff has elapsed,
// keeping regular ticks and healthy subscribers off the blocking probe path.
func (sp *Super) startStartingRecovery(ctx context.Context) {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || sp.st == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	now := sp.now()
	curEpoch := machineEpoch.Load()
	sp.mu.Lock()
	if !sp.startingRecoveryPending || sp.startingRecovery.running {
		sp.mu.Unlock()
		return
	}
	if !sp.startingRecovery.retryAt.IsZero() && sp.startingRecovery.retryEpoch == curEpoch && now.Before(sp.startingRecovery.retryAt) {
		sp.mu.Unlock()
		return
	}
	if sp.startingRecovery.retryEpoch != curEpoch {
		sp.startingRecovery.retryAt = time.Time{}
		sp.startingRecovery.failures = 0
	}
	done := make(chan struct{})
	runGen := sp.startingRecovery.topologyGen
	sp.startingRecovery.running = true
	sp.startingRecovery.done = done
	sp.mu.Unlock()

	go func() {
		defer close(done)
		changed := sp.recoverStartingWorkers(ctx)
		finishAt := sp.now()
		endEpoch := machineEpoch.Load()
		sp.mu.Lock()
		sp.startingRecovery.running = false
		if sp.startingRecovery.done == done {
			sp.startingRecovery.done = nil
		}
		topologyChanged := sp.startingRecovery.topologyGen != runGen || endEpoch != curEpoch
		stillPending := sp.startingRecoveryPending
		if !stillPending || topologyChanged {
			sp.startingRecovery.failures = 0
			sp.startingRecovery.retryAt = time.Time{}
			sp.startingRecovery.retryEpoch = endEpoch
		} else if ctx.Err() == nil {
			if changed {
				sp.startingRecovery.failures = 1
			} else {
				sp.startingRecovery.failures++
			}
			sp.startingRecovery.retryAt = finishAt.Add(startingRecoveryRetryDelay(sp.startingRecovery.failures))
			sp.startingRecovery.retryEpoch = endEpoch
		}
		sp.mu.Unlock()
		if changed || (stillPending && topologyChanged && ctx.Err() == nil) {
			sp.wakeRouterLoop()
		}
	}()
}

func (sp *Super) waitStartingRecovery(ctx context.Context) {
	if sp == nil {
		return
	}
	sp.mu.Lock()
	done := sp.startingRecovery.done
	sp.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}
