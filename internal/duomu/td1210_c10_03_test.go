package duomu

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// td103Gate is a herdr dial wrapper that holds every agent.prompt request
// until release is closed, so a delivery can be observed mid-flight without
// holding the fake herdr's own mutex (the prompt and the recovery reads use
// independent connections, as they do against a real herdr).
type td103Gate struct {
	entered         chan struct{}
	release         chan struct{}
	once            sync.Once
	readEntered     chan struct{}
	readRelease     chan struct{}
	readEnteredOnce sync.Once
	readReleaseOnce sync.Once
}

func newTD103Gate() *td103Gate {
	return &td103Gate{entered: make(chan struct{}, 128), release: make(chan struct{})}
}

func (g *td103Gate) close() { g.once.Do(func() { close(g.release) }) }

func (g *td103Gate) blockReads() <-chan struct{} {
	g.readEntered = make(chan struct{})
	g.readRelease = make(chan struct{})
	return g.readEntered
}

func (g *td103Gate) releaseReads() {
	g.readReleaseOnce.Do(func() {
		if g.readRelease != nil {
			close(g.readRelease)
		}
	})
}

func (g *td103Gate) intercept(method string, _ map[string]any) bool {
	if method == "agent.prompt" {
		select {
		case g.entered <- struct{}{}:
		default:
		}
		<-g.release
	}
	if method == "pane.read" && g.readEntered != nil {
		g.readEnteredOnce.Do(func() { close(g.readEntered) })
		<-g.readRelease
	}
	return false
}

func td103WaitEntered(t *testing.T, g *td103Gate, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-g.entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for blocked prompt #%d/%d", i+1, n)
		}
	}
}

func td103WaitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func td103Live(targets ...string) map[string]liveAgent {
	live := map[string]liveAgent{}
	for _, target := range targets {
		live[target] = liveAgent{Pane: "wA:p1", Kind: "claude", Status: "idle"}
	}
	return live
}

func td103SeedStaleAttempt(t *testing.T, sp *Super, tr *Trigger) {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if tr.Deliveries == nil {
		tr.Deliveries = map[string]deliveryAttempt{}
	}
	tr.Deliveries["worker-1"] = deliveryAttempt{Pane: "wA:p1", At: time.Now().Add(-time.Minute)}
}

// A blocked ordinary (non-receipt) delivery owns a ReadBack-less attempt the
// whole time; recoverDeliveries must leave it untouched and skip its IO.
func TestTD1210C10_03RecoverSkipsBlockedOrdinaryDelivery(t *testing.T) {
	f, sp, _ := simAgent(t)
	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	sp.deliveryPromptTimeout = 60 * time.Second
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
	sp.mu.Unlock()
	tr := sp.Ingest("timer", mainThread, "timer", "ordinary blocked", "", "worker-1", "")

	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.deliverWithoutCompact(context.Background(), "worker-1", []*Trigger{tr})
	}()
	td103WaitEntered(t, gate, 1)

	live := td103Live("worker-1")
	readsBefore := f.count("pane.read")
	sp.mu.Lock()
	entriesBefore := len(sp.st.Entries)
	sp.mu.Unlock()
	sp.recoverDeliveries(context.Background(), nil, live)
	if got := f.count("pane.read"); got != readsBefore {
		t.Fatalf("recover read the pane %d extra times while delivery was in flight", got-readsBefore)
	}

	sp.mu.Lock()
	cur := sp.st.trigger(tr.ID)
	attempt := cur.Deliveries["worker-1"]
	delivering := sp.delivering["worker-1"]
	entries := len(sp.st.Entries)
	sp.mu.Unlock()
	if cur.Status != "queued" {
		t.Fatalf("status = %q while delivery in flight, want queued", cur.Status)
	}
	if attempt.Pane != "wA:p1" || attempt.ReadBack != nil {
		t.Fatalf("attempt mutated by recover: %+v", attempt)
	}
	if delivering != 1 {
		t.Fatalf("delivering count = %d, want 1", delivering)
	}
	if entries != entriesBefore {
		t.Fatalf("recover appended %d entries for an in-flight target", entries-entriesBefore)
	}

	gate.close()
	td103WaitDone(t, done, "ordinary delivery")

	sp.mu.Lock()
	cur = sp.st.trigger(tr.ID)
	_, hasAttempt := cur.Deliveries["worker-1"]
	delivering = sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "delivered" || hasAttempt {
		t.Fatalf("after release status=%q attempt=%v, want delivered with attempt removed", cur.Status, hasAttempt)
	}
	if delivering != 0 {
		t.Fatalf("delivering count after release = %d, want 0", delivering)
	}

	// Once the dispatch is gone, a genuinely stale ReadBack-less attempt is
	// recovered normally: the ordinary message is settled as interrupted.
	stale := sp.Ingest("timer", mainThread, "timer", "stale ordinary", "", "worker-1", "")
	td103SeedStaleAttempt(t, sp, stale)
	sp.recoverDeliveries(context.Background(), nil, live)
	sp.mu.Lock()
	staleCur := sp.st.trigger(stale.ID)
	sp.mu.Unlock()
	if staleCur.Status != "failed" {
		t.Fatalf("stale ordinary attempt status = %q, want failed after normal recovery", staleCur.Status)
	}
}

// A blocked tracked delivery must not be staged into the ReadBack grace window
// (which would hand it to the concurrent receipt reconciler) while its own
// prompt/read-back is still running.
func TestTD1210C10_03RecoverSkipsBlockedTrackedDelivery(t *testing.T) {
	f, sp, pane := simAgent(t)
	wait := promptConfirmWait
	promptConfirmWait = 2 * time.Second
	t.Cleanup(func() { promptConfirmWait = wait })
	pane.sim, pane.status, pane.screen = false, "idle", "❯"
	withLog(t, sp, pane)

	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	sp.deliveryPromptTimeout = 60 * time.Second

	e := sp.addEntryLocked("event", mainThread, "派出 worker-1", "worker-1", "spawn")
	tr := sp.Ingest("router", mainThread, routerName, "tracked blocked", "", "worker-1", "")
	trackReceipt(e, tr, "worker-1", "")
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
	sp.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.deliverWithoutCompact(context.Background(), "worker-1", []*Trigger{tr})
	}()
	td103WaitEntered(t, gate, 1)

	live := td103Live("worker-1")
	sp.recoverDeliveries(context.Background(), nil, live)
	// startReceiptReconcile is what spawns reconcilePendingReceipts once a
	// ReadBack record exists; with the attempt still unbacked it must not arm.
	sp.startReceiptReconcile(context.Background(), time.Now(), live, nil)

	sp.mu.Lock()
	cur := sp.st.trigger(tr.ID)
	attempt := cur.Deliveries["worker-1"]
	reconciling := sp.receiptReconciling
	delivering := sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "queued" {
		t.Fatalf("tracked status = %q while in flight, want queued", cur.Status)
	}
	if attempt.ReadBack != nil {
		t.Fatalf("recover hijacked the in-flight tracked attempt into ReadBack: %+v", attempt.ReadBack)
	}
	if reconciling {
		t.Fatal("receipt reconciler armed for an in-flight tracked delivery")
	}
	if delivering != 1 {
		t.Fatalf("delivering count = %d, want 1", delivering)
	}

	gate.close()
	td103WaitDone(t, done, "tracked delivery")

	sp.mu.Lock()
	cur = sp.st.trigger(tr.ID)
	_, hasAttempt := cur.Deliveries["worker-1"]
	confirmed := cur.Receipt != nil && cur.Receipt.Confirmed != nil
	delivering = sp.delivering["worker-1"]
	sp.mu.Unlock()
	if hasAttempt || !confirmed {
		t.Fatalf("tracked delivery did not confirm after release: hasAttempt=%v confirmed=%v receipt=%+v", hasAttempt, confirmed, cur.Receipt)
	}
	if delivering != 0 {
		t.Fatalf("delivering count after release = %d, want 0", delivering)
	}

	// Normal recovery for a genuinely stale tracked attempt still stages the
	// read-back grace instead of settling it failed outright.
	staleEntry := sp.addEntryLocked("event", mainThread, "派出 worker-1", "worker-1", "spawn")
	stale := sp.Ingest("router", mainThread, routerName, "stale tracked", "", "worker-1", "")
	trackReceipt(staleEntry, stale, "worker-1", "")
	td103SeedStaleAttempt(t, sp, stale)
	sp.recoverDeliveries(context.Background(), nil, live)
	sp.mu.Lock()
	staleCur := sp.st.trigger(stale.ID)
	rb := staleCur.Deliveries["worker-1"].ReadBack
	sp.mu.Unlock()
	if rb == nil {
		t.Fatal("stale tracked attempt was not staged for read-back recovery")
	}
}

// deliverQueuedWorkerNow is the detached handoff used by
// runWorkerAutoCompactFlow outside tick's sending.Wait; it goes through the
// same counted sink and must be protected as well.
func TestTD1210C10_03DetachedCompactHandoffCounted(t *testing.T) {
	f, sp, _ := simAgent(t)
	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	sp.deliveryPromptTimeout = 60 * time.Second
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = w
	sp.mu.Unlock()
	tr := sp.Ingest("system", mainThread, routerName, "compact handoff", "", "worker-1", "")

	job := &workerCompactJob{target: "worker-1", pane: "wA:p1", worker: w}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.deliverQueuedWorkerNow(context.Background(), job)
	}()
	td103WaitEntered(t, gate, 1)

	sp.recoverDeliveries(context.Background(), nil, td103Live("worker-1"))
	sp.mu.Lock()
	cur := sp.st.trigger(tr.ID)
	attempt := cur.Deliveries["worker-1"]
	delivering := sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "queued" || attempt.ReadBack != nil {
		t.Fatalf("detached handoff mutated by recover: status=%q attempt=%+v", cur.Status, attempt)
	}
	if delivering != 1 {
		t.Fatalf("delivering count = %d, want 1", delivering)
	}

	gate.close()
	td103WaitDone(t, done, "compact handoff delivery")
	sp.mu.Lock()
	cur = sp.st.trigger(tr.ID)
	_, hasAttempt := cur.Deliveries["worker-1"]
	delivering = sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "delivered" || hasAttempt || delivering != 0 {
		t.Fatalf("handoff after release: status=%q hasAttempt=%v delivering=%d", cur.Status, hasAttempt, delivering)
	}
}

// The full runWorkerAutoCompactFlow path, once tick's probe grace has
// detached it, hands the batch to deliverQueuedWorkerNow outside
// sending.Wait; the same counter must protect that dispatch.
func TestTD1210C10_03AutoCompactFlowDetachedHandoffCounted(t *testing.T) {
	f, sp, _ := simAgent(t)
	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	sp.deliveryPromptTimeout = 60 * time.Second
	w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", CreatedAt: time.Now()}
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = w
	st := &workerCompactState{pane: "wA:p1", createdAt: w.CreatedAt, active: true, done: make(chan struct{})}
	sp.workerCompacts = map[string]*workerCompactState{"worker-1": st}
	sp.mu.Unlock()
	// Below the 80% threshold: the flow takes the no-compact handoff branch.
	sp.workerUsageFn = func(context.Context, string, string, string, string) ctxUsage {
		return ctxUsage{Used: 10, Window: 100}
	}
	tr := sp.Ingest("system", mainThread, routerName, "flow handoff", "", "worker-1", "")

	flowCtx, flowCancel := context.WithCancel(context.Background())
	defer flowCancel()
	job := &workerCompactJob{
		target: "worker-1", pane: "wA:p1", workerKind: "claude",
		liveKind: "claude", liveStatus: "idle", session: "sess",
		worker: w, state: st, createdAt: w.CreatedAt,
		flowCtx: flowCtx, flowCancel: flowCancel,
		probeReady: make(chan bool, 1), detached: true,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.runWorkerAutoCompactFlow(job, true)
	}()
	td103WaitEntered(t, gate, 1)

	sp.recoverDeliveries(context.Background(), nil, td103Live("worker-1"))
	sp.mu.Lock()
	cur := sp.st.trigger(tr.ID)
	attempt := cur.Deliveries["worker-1"]
	delivering := sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "queued" || attempt.ReadBack != nil {
		t.Fatalf("compact flow handoff mutated by recover: status=%q attempt=%+v", cur.Status, attempt)
	}
	if delivering != 1 {
		t.Fatalf("delivering count = %d, want 1", delivering)
	}

	gate.close()
	td103WaitDone(t, done, "auto-compact flow")
	sp.mu.Lock()
	cur = sp.st.trigger(tr.ID)
	_, hasAttempt := cur.Deliveries["worker-1"]
	delivering = sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "delivered" || hasAttempt || delivering != 0 {
		t.Fatalf("compact flow after release: status=%q hasAttempt=%v delivering=%d", cur.Status, hasAttempt, delivering)
	}
}

// The counter nests for overlapping dispatches and releases on every exit.
func TestTD1210C10_03DeliveringCounterNesting(t *testing.T) {
	sp := &Super{}
	sp.mu.Lock()
	sp.beginDeliveryInFlightLocked("w")
	sp.beginDeliveryInFlightLocked("w")
	if n := sp.deliveryInFlightLocked("w"); n != 2 {
		sp.mu.Unlock()
		t.Fatalf("nested count = %d, want 2", n)
	}
	sp.mu.Unlock()

	sp.endDeliveryInFlight("w")
	sp.mu.Lock()
	if n := sp.deliveryInFlightLocked("w"); n != 1 {
		sp.mu.Unlock()
		t.Fatalf("count after one release = %d, want 1", n)
	}
	sp.mu.Unlock()

	sp.endDeliveryInFlight("w")
	sp.mu.Lock()
	if _, ok := sp.delivering["w"]; ok {
		sp.mu.Unlock()
		t.Fatal("counter entry not removed at zero")
	}
	sp.mu.Unlock()

	// A stray release must never drive the count negative.
	sp.endDeliveryInFlight("w")
	sp.mu.Lock()
	if n := sp.deliveryInFlightLocked("w"); n != 0 {
		sp.mu.Unlock()
		t.Fatalf("stray release left count = %d, want 0", n)
	}
	sp.mu.Unlock()
}

// Concurrent blocked dispatches, recover scans and counter churn must not race
// or let recover touch an in-flight target.
func TestTD1210C10_03ConcurrentRecoverAndDelivering(t *testing.T) {
	f, sp, _ := simAgent(t)
	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	sp.deliveryPromptTimeout = 60 * time.Second

	const targets = 4
	const perTarget = 2
	live := map[string]liveAgent{}
	var triggers []*Trigger
	var triggerTargets []string
	for i := 0; i < targets; i++ {
		name := fmt.Sprintf("worker-%d", i)
		pane := "wA:p1"
		if i > 0 {
			pane = f.add(fmt.Sprintf("w%d", i+1), "w", name, "claude", "/")
		}
		f.panes[pane].sim = true
		sp.mu.Lock()
		sp.st.Workers[name] = &Worker{Name: name, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		sp.mu.Unlock()
		live[name] = liveAgent{Pane: pane, Kind: "claude", Status: "idle"}
		for j := 0; j < perTarget; j++ {
			triggers = append(triggers, sp.Ingest("timer", mainThread, "timer", fmt.Sprintf("blocked %s %d", name, j), "", name, ""))
			triggerTargets = append(triggerTargets, name)
		}
	}

	var wg sync.WaitGroup
	done := make(chan struct{}, len(triggers))
	for _, tr := range triggers {
		target := tr.Targets[0]
		wg.Add(1)
		go func(target string, tr *Trigger) {
			defer wg.Done()
			defer func() { done <- struct{}{} }()
			sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		}(target, tr)
	}
	td103WaitEntered(t, gate, len(triggers))

	var churn sync.WaitGroup
	for g := 0; g < 4; g++ {
		churn.Add(1)
		go func(g int) {
			defer churn.Done()
			for i := 0; i < 300; i++ {
				name := fmt.Sprintf("worker-%d", (i+g)%targets)
				sp.mu.Lock()
				sp.beginDeliveryInFlightLocked(name)
				sp.mu.Unlock()
				sp.endDeliveryInFlight(name)
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				sp.recoverDeliveries(context.Background(), nil, live)
			}
		}()
	}
	churn.Wait()

	sp.mu.Lock()
	for i, tr := range triggers {
		cur := sp.st.trigger(tr.ID)
		attempt := cur.Deliveries[triggerTargets[i]]
		if cur.Status != "queued" || attempt.ReadBack != nil {
			sp.mu.Unlock()
			t.Fatalf("in-flight trigger %s mutated: status=%q attempt=%+v", tr.ID, cur.Status, attempt)
		}
	}
	for i := 0; i < targets; i++ {
		if n := sp.delivering[fmt.Sprintf("worker-%d", i)]; n != perTarget {
			sp.mu.Unlock()
			t.Fatalf("worker-%d count = %d, want %d", i, n, perTarget)
		}
	}
	sp.mu.Unlock()

	gate.close()
	for i := 0; i < len(triggers); i++ {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for concurrent deliveries")
		}
	}
	wg.Wait()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.delivering) != 0 {
		t.Fatalf("delivering map not empty after all deliveries: %+v", sp.delivering)
	}
	for _, tr := range triggers {
		cur := sp.st.trigger(tr.ID)
		if cur.Status != "delivered" || len(cur.Deliveries) != 0 {
			t.Fatalf("trigger %s after release: status=%q deliveries=%+v", tr.ID, cur.Status, cur.Deliveries)
		}
	}
}

func TestTD1210C10_03RecoverSkipsDeliveryStartedDuringRead(t *testing.T) {
	f, sp, _ := simAgent(t)
	gate := newTD103Gate()
	t.Cleanup(gate.close)
	wrapHerdrDial(sp, f, gate.intercept)
	readEntered := gate.blockReads()
	t.Cleanup(gate.releaseReads)
	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1"}
	sp.mu.Unlock()
	tr := sp.Ingest("timer", mainThread, "timer", "delivery starts during recovery", "", "worker-1", "")
	td103SeedStaleAttempt(t, sp, tr)

	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.recoverDeliveries(context.Background(), nil, td103Live("worker-1"))
	}()
	select {
	case <-readEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach the blocked terminal read")
	}

	// The original scan has completed. A new dispatch starts before recovery's
	// final state write, so the stale read must not settle its attempt.
	sp.mu.Lock()
	sp.beginDeliveryInFlightLocked("worker-1")
	sp.mu.Unlock()
	gate.releaseReads()
	td103WaitDone(t, done, "recovery with a newly started delivery")

	sp.mu.Lock()
	cur := sp.st.trigger(tr.ID)
	attempt := cur.Deliveries["worker-1"]
	delivering := sp.delivering["worker-1"]
	sp.mu.Unlock()
	if cur.Status != "queued" || attempt.ReadBack != nil || delivering != 1 {
		t.Fatalf("new dispatch overwritten by recovery: status=%q attempt=%+v delivering=%d", cur.Status, attempt, delivering)
	}

	sp.endDeliveryInFlight("worker-1")
	sp.recoverDeliveries(context.Background(), nil, td103Live("worker-1"))
	sp.mu.Lock()
	cur = sp.st.trigger(tr.ID)
	sp.mu.Unlock()
	if cur.Status != "failed" {
		t.Fatalf("stale attempt after dispatch released = %q, want failed", cur.Status)
	}
}
