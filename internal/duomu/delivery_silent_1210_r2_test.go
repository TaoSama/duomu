package duomu

import (
	"context"
	"testing"
	"time"
)

// TestSilent1210DeliveryR2RetryHoldStartsFreshAfterNewAttempt reproduces a
// second Router 429 rejection after a recovered baseline deferral. The prior
// round's deadline must not expire the new round on its first transient read
// failure.
func TestSilent1210DeliveryR2RetryHoldStartsFreshAfterNewAttempt(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	clock := newRouterRetryClock()
	now := clock.Now()
	sp.nowFn = clock.Now
	tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
	sp.routerTurn = &routerTurn{
		Pane:      pane,
		StartedAt: now.Add(-time.Minute),
		LastAt:    now.Add(-time.Minute),
		Rejected:  []string{tr.ID},
		RetryAt:   now.Add(-time.Second),
		Retries:   1,
	}
	tr.RetryAt = now.Add(-time.Second)
	tr.RetryHoldUntil = now.Add(30 * time.Second)

	sp.mu.Lock()
	began := sp.beginDeliveryLocked(routerName, pane, []*Trigger{tr}, false)
	sp.mu.Unlock()
	if !began {
		t.Fatal("could not begin the recovered retry")
	}
	clearedAtSubmit := tr.RetryAt.IsZero() && tr.RetryHoldUntil.IsZero()

	sp.mu.Lock()
	sp.deliveryRejectedLocked(routerName, pane, []*Trigger{tr}, "Send Message Error\nFailed to start a conversation: 429 Too Many Requests")
	turn := sp.routerTurn
	sp.mu.Unlock()
	clearedAtRejection := tr.RetryAt.IsZero() && tr.RetryHoldUntil.IsZero()
	if turn == nil || turn.Retries != 2 || turn.RetryAt.IsZero() {
		t.Fatalf("second 429 rejection did not schedule its own retry: %+v", turn)
	}
	if !clearedAtSubmit || !clearedAtRejection {
		t.Errorf("stale baseline schedule survived: clearedAtSubmit=%v clearedAtRejection=%v retryAt=%v hold=%v",
			clearedAtSubmit, clearedAtRejection, tr.RetryAt, tr.RetryHoldUntil)
	}

	// The next retry starts after the old deadline. One baseline hiccup gets a
	// fresh grace period instead of immediately settling the trigger as failed.
	now = clock.Add(turn.RetryAt.Sub(clock.Now()))
	sp.deferRetryBaseline(context.Background(), routerName, pane, []*Trigger{tr})
	if tr.Status != "queued" {
		t.Fatalf("one hiccup in a new rejection round settled status=%q", tr.Status)
	}
	if got, want := tr.RetryHoldUntil, now.Add(routerRetryHoldGrace); !got.Equal(want) {
		t.Fatalf("new round hold=%v, want fresh deadline %v", got, want)
	}
}

func TestSilent1210DeliveryR2CanceledBaselineCaptureDoesNotSettle(t *testing.T) {
	dial := &slowBaselineDial{
		getDelay:  5 * time.Second,
		readDelay: 5 * time.Second,
		logPath:   t.TempDir() + "/session.jsonl",
		release:   make(chan struct{}),
	}
	t.Cleanup(func() {
		close(dial.release)
		dial.waitHandlers(t)
	})
	sp := newSlowBaselineSuper(t, dial)
	const target = "worker-1"
	worker := &Worker{Name: target, Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: "slow:p1"}
	sp.st.Workers[target] = worker
	tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", target, target)
	worker.RetryBrief = tr.ID
	tr.RetryHoldUntil = time.Now().Add(-time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(30*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	sp.deliverWithoutCompact(ctx, target, []*Trigger{tr})

	key := retryBaselineReadKey("slow:p1")
	deadline := time.Now().Add(2 * time.Second)
	for !sp.tryStartBaselineRead(key) {
		if time.Now().After(deadline) {
			t.Fatal("canceled capture left the in-flight baseline marker behind")
		}
		time.Sleep(5 * time.Millisecond)
	}
	sp.finishBaselineRead(key)

	if tr.Status != "queued" || worker.RetryBrief != tr.ID {
		t.Fatalf("shutdown cancellation settled retry: status=%q retryBrief=%q", tr.Status, worker.RetryBrief)
	}
	if _, ok := tr.Deliveries[target]; ok {
		t.Fatalf("shutdown cancellation created a delivery attempt: %+v", tr.Deliveries[target])
	}
}

func TestSilent1210DeliveryR2CanceledDeferDoesNotSettle(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	now := time.Now().UTC()
	sp.nowFn = func() time.Time { return now }
	tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
	tr.RetryHoldUntil = now.Add(-time.Second)
	oldRetryAt := now.Add(time.Minute)
	sp.routerTurn = &routerTurn{Pane: pane, Rejected: []string{tr.ID}, RetryAt: oldRetryAt}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	sp.deferRetryBaseline(ctx, routerName, pane, []*Trigger{tr})
	if tr.Status != "queued" || !tr.RetryHoldUntil.Equal(now.Add(-time.Second)) {
		t.Fatalf("cancellation at the persistence gate settled trigger: %+v", tr)
	}
	if !sp.routerTurn.RetryAt.Equal(oldRetryAt) {
		t.Fatalf("cancellation at the persistence gate changed RetryAt to %v", sp.routerTurn.RetryAt)
	}
}

func TestSilent1210DeliveryR2DeferRevalidatesWorkerState(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Worker, *Trigger)
	}{
		{name: "not_queued", mutate: func(_ *Worker, tr *Trigger) { tr.Status = "delivered" }},
		{name: "target_removed", mutate: func(_ *Worker, tr *Trigger) { tr.Targets = nil }},
		{name: "worker_stopped", mutate: func(w *Worker, _ *Trigger) { w.Stopped = true }},
		{name: "brief_replaced", mutate: func(w *Worker, _ *Trigger) { w.RetryBrief = "new-brief" }},
		{name: "new_attempt_started", mutate: func(w *Worker, tr *Trigger) {
			tr.Deliveries = map[string]deliveryAttempt{w.Name: {Pane: w.PaneID}}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			const target = "worker-1"
			worker := &Worker{Name: target, Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: paneIDForTest}
			sp.st.Workers[target] = worker
			tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", target, target)
			worker.RetryBrief = tr.ID
			now := time.Now().UTC()
			sp.nowFn = func() time.Time { return now }
			tr.RetryHoldUntil = now.Add(-time.Second)
			worker.ResumeAt = now.Add(-time.Second)
			tc.mutate(worker, tr)
			beforeStatus := tr.Status
			beforeHold := tr.RetryHoldUntil
			beforeResume := worker.ResumeAt
			beforeDeliveries := len(tr.Deliveries)

			sp.deferRetryBaseline(context.Background(), target, worker.PaneID, []*Trigger{tr})
			if tr.Status != beforeStatus || !tr.RetryHoldUntil.Equal(beforeHold) || len(tr.Deliveries) != beforeDeliveries {
				t.Fatalf("stale deferral mutated trigger: status=%q hold=%v deliveries=%+v", tr.Status, tr.RetryHoldUntil, tr.Deliveries)
			}
			if !worker.ResumeAt.Equal(beforeResume) {
				t.Fatalf("stale deferral changed worker ResumeAt from %v to %v", beforeResume, worker.ResumeAt)
			}
		})
	}
}

func TestSilent1210DeliveryR2DeferRevalidatesRouterTurn(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	now := time.Now().UTC()
	sp.nowFn = func() time.Time { return now }
	tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
	tr.RetryHoldUntil = now.Add(-time.Second)
	oldRetryAt := now.Add(time.Minute)
	sp.routerTurn = &routerTurn{Pane: pane, Rejected: []string{"different-trigger"}, RetryAt: oldRetryAt}

	sp.deferRetryBaseline(context.Background(), routerName, pane, []*Trigger{tr})
	if tr.Status != "queued" || !tr.RetryHoldUntil.Equal(now.Add(-time.Second)) {
		t.Fatalf("old Router capture mutated a trigger outside the current turn: %+v", tr)
	}
	if !sp.routerTurn.RetryAt.Equal(oldRetryAt) {
		t.Fatalf("old Router capture changed the replacement turn RetryAt to %v", sp.routerTurn.RetryAt)
	}
}
