package collie

import (
	"context"
	"testing"
	"time"
)

func TestWatchBatchSchedulerFlushesPersistedDeadlineWithoutTick(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	policy := &WatchWakePolicy{Batch: WatchBatchPolicy{
		Mode: watchBatchModeQuiet, Quiet: "1s", MaxWait: "2s",
	}}
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{WakePolicy: policy}); err != nil {
		t.Fatal(err)
	}
	finishWatchBatchTestEvent(t, sp, rule.ID, watchBatchTestEvent("oc_scheduler", 1, time.Now()))

	// The event's wake is already queued. Drain it so this exercise proves that
	// scheduler startup reconstructs the timer from SQLite.
	select {
	case <-sp.watchBatchWakeCh:
	default:
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.runWatchBatchScheduler(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(watchRuleTriggers(sp, rule.ID)) == 1 {
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("scheduler did not stop")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	t.Fatal("persisted batch was not flushed by the deadline scheduler")
}
