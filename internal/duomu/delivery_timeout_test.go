package duomu

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type cancelOnNthErrContext struct {
	context.Context
	cancel   context.CancelFunc
	cancelAt int32
	calls    atomic.Int32
}

func (c *cancelOnNthErrContext) Err() error {
	if c.calls.Add(1) == c.cancelAt {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRetryBaselineCaptureTimeoutUsesEmptyBaseline(t *testing.T) {
	sp := &Super{deliveryBaselineTimeout: 20 * time.Millisecond}
	list := []*Trigger{{ID: "t1"}}
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	capture := func(context.Context, string, []*Trigger) []*deliveryBaseline {
		close(started)
		<-release
		close(finished)
		return []*deliveryBaseline{{ScreenOK: true, LogOK: true}}
	}
	out := sp.captureRetryBaselinesWith(context.Background(), "pane-timeout", list, capture)
	if len(out) != 1 || out[0].ScreenOK || out[0].LogOK || out[0].Nonce == "" {
		t.Fatalf("timeout baseline = %+v, want empty baseline with nonce", out)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("baseline capture did not start")
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("blocked baseline capture did not finish")
	}
	deadline := time.Now().Add(time.Second)
	for {
		if sp.tryStartBaselineRead("retry:pane-timeout") {
			sp.finishBaselineRead("retry:pane-timeout")
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("late baseline capture left its in-flight marker behind")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRetryBaselineCaptureDeduplicatesInFlightRead(t *testing.T) {
	sp := &Super{}
	const key = "retry:pane-duplicate"
	if !sp.tryStartBaselineRead(key) {
		t.Fatal("failed to mark baseline read in flight")
	}
	defer sp.finishBaselineRead(key)
	called := false
	out := sp.captureRetryBaselinesWith(context.Background(), "pane-duplicate", []*Trigger{{ID: "t1"}}, func(context.Context, string, []*Trigger) []*deliveryBaseline {
		called = true
		return nil
	})
	if called {
		t.Fatal("duplicate baseline read invoked disk capture")
	}
	if len(out) != 1 || out[0].ScreenOK || out[0].LogOK {
		t.Fatalf("duplicate baseline = %+v, want empty fallback", out)
	}
}

func TestDeliveryPromptContextSurvivesParentDeadline(t *testing.T) {
	sp := &Super{deliveryPromptTimeout: 2 * time.Second}
	parent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	pctx, pcancel := sp.deliveryPromptContext(parent)
	defer pcancel()
	if pctx.Err() != nil {
		t.Fatalf("prompt context inherited expired deadline: %v", pctx.Err())
	}
	deadline, ok := pctx.Deadline()
	if !ok || time.Until(deadline) < time.Second {
		t.Fatalf("prompt deadline = %v (ok=%v), want independent budget", deadline, ok)
	}
}

func TestDeliveryPromptContextHonorsExplicitCancellation(t *testing.T) {
	sp := &Super{}
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	pctx, pcancel := sp.deliveryPromptContext(parent)
	defer pcancel()
	if !errors.Is(pctx.Err(), context.Canceled) {
		t.Fatalf("prompt context error = %v, want canceled", pctx.Err())
	}
}

func TestDeliveryPromptContextPreservesLongerParentDeadline(t *testing.T) {
	sp := &Super{deliveryPromptTimeout: 10 * time.Millisecond}
	parent, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pctx, pcancel := sp.deliveryPromptContext(parent)
	if pctx != parent {
		t.Fatal("longer parent deadline was replaced by the shorter fallback budget")
	}
	pcancel()
	if parent.Err() != nil {
		t.Fatalf("prompt cleanup canceled the parent: %v", parent.Err())
	}
}

func TestDeliveryPromptContextDoesNotSwallowCancellationRace(t *testing.T) {
	sp := &Super{deliveryPromptTimeout: time.Second}
	parent, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	raceCtx := &cancelOnNthErrContext{Context: parent, cancel: cancel, cancelAt: 2}
	pctx, pcancel := sp.deliveryPromptContext(raceCtx)
	defer pcancel()
	if !errors.Is(pctx.Err(), context.Canceled) {
		t.Fatalf("prompt context error = %v, want cancellation observed during setup", pctx.Err())
	}
}

func TestDeliveryPromptTimeoutKeepsDeliveryJournal(t *testing.T) {
	f, sp, _ := simAgent(t)
	const target = "worker-1"
	const pane = "wA:p1"
	sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
	trigger := sp.Ingest("timer", mainThread, "timer", "wait for timeout", "", target, "")
	sp.deliveryPromptTimeout = 20 * time.Millisecond
	gate := make(chan struct{})
	f.readGate = gate
	sp.deliverWithoutCompact(context.Background(), target, []*Trigger{trigger})
	close(gate)
	attempt, ok := trigger.Deliveries[target]
	if !ok || attempt.Pane != pane || trigger.Status != "queued" {
		t.Fatalf("in-memory delivery journal after prompt timeout = %+v status=%q", trigger.Deliveries, trigger.Status)
	}
	saved, err := triggerByID(sp.db, trigger.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil {
		t.Fatal("persisted trigger disappeared after prompt timeout")
	}
	if attempt, ok := saved.Deliveries[target]; !ok || attempt.Pane != pane || saved.Status != "queued" {
		t.Fatalf("persisted delivery journal after prompt timeout = %+v status=%q", saved.Deliveries, saved.Status)
	}
}

func TestBaselineWarningPrunesExpiredPanes(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp := &Super{
		nowFn: func() time.Time { return now },
		baselineWarnAt: map[string]time.Time{
			"old":    now.Add(-defaultDeliveryBaselineWarnInterval),
			"future": now.Add(time.Second),
			"fresh":  now.Add(-time.Second),
		},
	}
	sp.warnDeliveryBaselineTimeout("fresh", "pane", time.Second, "test")
	if len(sp.baselineWarnAt) != 1 || !sp.baselineWarnAt["fresh"].Equal(now.Add(-time.Second)) {
		t.Fatalf("baseline warning cache = %+v, want only fresh pane", sp.baselineWarnAt)
	}
}
