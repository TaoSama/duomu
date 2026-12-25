package duomu

import (
	"context"
	"log"
	"time"
)

const watchBatchSchedulerRetry = 5 * time.Second

// watchBatchWake asks the independent scheduler to recompute its timer after
// a batch is created, sealed, cancelled, or deleted.
func (sp *Super) watchBatchWake() {
	if sp == nil || sp.watchBatchWakeCh == nil {
		return
	}
	select {
	case sp.watchBatchWakeCh <- struct{}{}:
	default:
	}
}

func (sp *Super) nextWatchBatchWait() (time.Duration, bool) {
	var dueMS int64
	err := sp.db.QueryRow(`SELECT COALESCE(MIN(due_at),0) FROM ext_watch_batches
		WHERE status=?`, watchBatchStatusCollecting).Scan(&dueMS)
	if err != nil {
		log.Printf("watch batch next deadline: %v", err)
		return watchBatchSchedulerRetry, true
	}
	if dueMS == 0 {
		return 0, false
	}
	wait := time.UnixMilli(dueMS).Sub(sp.now())
	if wait < 0 {
		wait = 0
	}
	return wait, true
}

// runWatchBatchScheduler owns deadline timers independently of the main Super
// tick, whose other work can be slow. Flush transactions still take sp.mu and
// serialize with all other state changes.
func (sp *Super) runWatchBatchScheduler(ctx context.Context) {
	if sp == nil || sp.db == nil {
		return
	}
	var timer *time.Timer
	var timerC <-chan time.Time

	arm := func(wait time.Duration) {
		if timer == nil {
			timer = time.NewTimer(wait)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(wait)
		}
		timerC = timer.C
	}
	reset := func() {
		if wait, ok := sp.nextWatchBatchWait(); ok {
			arm(wait)
			return
		}
		timerC = nil
		if timer != nil && !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	reset()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sp.watchBatchWakeCh:
			reset()
		case <-timerC:
			timerC = nil
			if _, err := sp.flushDueWatchBatchesContext(ctx, sp.now()); err != nil {
				log.Printf("flush watch batches: %v", err)
				arm(watchBatchSchedulerRetry)
			} else {
				reset()
			}
		}
	}
}
