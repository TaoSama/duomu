package duomu

import (
	"context"
	"testing"
	"time"
)

func unknownReceiptReconcileFixture(t *testing.T) (*fakeHerdr, *Super) {
	t.Helper()
	f, sp, _ := simAgent(t)
	now := time.Now()
	tr := &Trigger{
		ID: "t1", Source: "chat", Thread: mainThread, Text: "check", At: now,
		Status: "failed",
		Receipt: &deliveryReceipt{
			TriggerID: "t1", EntryID: "e1", State: "unknown", Target: "worker-1",
			PaneID: "wA:p1", Started: &now, Finished: &now,
		},
	}
	sp.st.Triggers = append(sp.st.Triggers, tr)
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: "e1", Role: "user", Thread: mainThread, Text: "check", At: now, TriggerID: "t1"})
	sp.receiptEventMarks = map[string]promptEventCursor{"t1": {Generation: "g1", Offset: 7}}
	return f, sp
}

func receiptReconcileLive() map[string]liveAgent {
	return map[string]liveAgent{"worker-1": {Pane: "wA:p1", Kind: "claude"}}
}

// Back-to-back ticks while a reconcile is still reading must not launch a
// second reconcile goroutine.
func TestStartReceiptReconcileSingleFlight(t *testing.T) {
	f, sp := unknownReceiptReconcileFixture(t)
	f.readEntered = make(chan struct{}, 4)
	f.readGate = make(chan struct{})
	live := receiptReconcileLive()
	sp.receiptReconcileAt = time.Time{}

	sp.startReceiptReconcile(t.Context(), time.Now(), live, nil)
	reads := 0
	select {
	case <-f.readEntered:
		reads++
	case <-time.After(2 * time.Second):
		t.Fatal("first reconcile never reached its pane read")
	}
	// The first reconcile is blocked in the evidence read. Simulate the 10s
	// reconcile window elapsing while it is still stuck (a slow node read): a
	// back-to-back tick then reaches the launch condition again and must be
	// rejected by the single-flight flag rather than overlapping.
	sp.mu.Lock()
	sp.receiptReconcileAt = time.Time{}
	sp.mu.Unlock()
	sp.startReceiptReconcile(t.Context(), time.Now(), live, nil)

	// Release the blocked read. On the old code path the second reconcile is
	// already queued on the fake's serial lock and reaches its own pane read
	// as soon as the first one returns; on the fixed path it was never
	// launched, so no second read can arrive within the bounded wait.
	close(f.readGate)
	select {
	case <-f.readEntered:
		t.Fatal("a second reconcile goroutine overlapped the in-flight one")
	case <-time.After(500 * time.Millisecond):
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		busy := sp.unknownReceiptReconciling
		sp.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	sp.mu.Lock()
	busy := sp.unknownReceiptReconciling
	sp.mu.Unlock()
	if busy {
		t.Fatal("reconcile did not release the single-flight flag")
	}
	if reads != 1 {
		t.Fatalf("expected exactly one reconcile pane read, got %d", reads)
	}
}

// The evidence reader works on a detached snapshot of the receipt marks map,
// so locked map mutations from another tick cannot race with it. Run with
// -race to be meaningful.
func TestReconcileUnknownReceiptsDetachesMarksForEvidenceRead(t *testing.T) {
	f, sp := unknownReceiptReconcileFixture(t)
	f.readEntered = make(chan struct{}, 4)
	f.readGate = make(chan struct{})
	live := receiptReconcileLive()

	done := make(chan struct{})
	go func() {
		sp.reconcileUnknownReceipts(context.Background(), time.Now(), live)
		close(done)
	}()
	select {
	case <-f.readEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("reconcile never reached its pane read")
	}

	stop := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			sp.mu.Lock()
			sp.receiptEventMarks["concurrent"] = promptEventCursor{Generation: "g2", Offset: int64(i)}
			delete(sp.receiptEventMarks, "t1")
			sp.mu.Unlock()
			i++
		}
	}()
	// Let the writer start hammering before the evidence read reaches the map.
	time.Sleep(10 * time.Millisecond)
	close(f.readGate)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reconcile did not finish")
	}
	close(stop)
	<-writerDone
}
