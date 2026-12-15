package duomu

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// slowBaselineDial serves just the NDJSON methods used by retry baseline
// capture, with independent delays so the screen and log branches can overlap
// instead of serializing behind one fake lock.
type slowBaselineDial struct {
	getDelay  time.Duration
	readDelay time.Duration
	logPath   string
	release   chan struct{}
	wg        sync.WaitGroup
	active    atomic.Int32
	peak      atomic.Int32
}

func (d *slowBaselineDial) dial(context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	d.wg.Add(1)
	go d.serve(server)
	return client, nil
}

func (d *slowBaselineDial) serve(conn net.Conn) {
	defer d.wg.Done()
	defer conn.Close()
	var req struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	n := d.active.Add(1)
	for {
		peak := d.peak.Load()
		if n <= peak || d.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	defer d.active.Add(-1)

	var delay time.Duration
	switch req.Method {
	case "agent.get":
		delay = d.getDelay
	case "pane.read":
		delay = d.readDelay
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-d.release:
			timer.Stop()
		}
	}

	var result any
	switch req.Method {
	case "agent.get":
		result = map[string]any{
			"type": "agent_info",
			"agent": map[string]any{
				"pane_id":           "slow:p1",
				"agent":             "claude",
				"agent_status":      "idle",
				"interactive_ready": true,
				"agent_session":     map[string]any{"kind": "path", "value": d.logPath},
			},
		}
	case "pane.read":
		result = map[string]any{"read": map[string]any{"text": "────\n❯\n────\n"}}
	default:
		_ = json.NewEncoder(conn).Encode(map[string]any{
			"id":    req.ID,
			"error": map[string]any{"code": "unexpected_method", "message": req.Method},
		})
		return
	}
	_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": result})
}

func (d *slowBaselineDial) waitHandlers(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() { d.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("slow baseline fake handlers leaked after release")
	}
}

func newSlowBaselineSuper(t *testing.T, dial *slowBaselineDial) *Super {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.s.herdr.local.conn.dial = dial.dial
	return sp
}

func TestSilent1210DeliveryDefaultBaselineBudgetIsTwoSeconds(t *testing.T) {
	if defaultDeliveryBaselineTimeout < 2*time.Second {
		t.Fatalf("default baseline budget = %v, want at least 2s", defaultDeliveryBaselineTimeout)
	}
}

func TestSilent1210DeliveryConcurrentBranchesFinishWithinBudget(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(logPath, []byte(`{"type":"user","message":{"role":"user","content":"[collie] 1 new event"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Delays are real timers (the dial has no release gate in this case).
	// agent.get is paid by both branches; under concurrency the two 350ms
	// gets overlap, so the screen chain is get(350)+read(100)=450ms with room
	// under its 1s cap. The old serial order pays the get twice and totals
	// >=800ms, past the former 750ms budget.
	dial := &slowBaselineDial{
		getDelay:  350 * time.Millisecond,
		readDelay: 100 * time.Millisecond,
		logPath:   logPath,
	}
	t.Cleanup(func() { dial.waitHandlers(t) })
	sp := newSlowBaselineSuper(t, dial)
	list := []*Trigger{{ID: "t1210c"}}

	start := time.Now()
	out := sp.captureRetryBaselines(context.Background(), "slow:p1", list)
	elapsed := time.Since(start)
	t.Logf("concurrent baseline capture took %v (peak concurrent RPCs=%d)", elapsed, dial.peak.Load())

	if len(out) != 1 {
		t.Fatalf("baselines len=%d, want 1", len(out))
	}
	b := out[0]
	if !b.ScreenOK {
		t.Fatalf("screen baseline missing: %+v", b)
	}
	if !b.canCheckLog() {
		t.Fatalf("log baseline not checkable: %+v", b)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("capture took %v, want it inside the 2s baseline budget", elapsed)
	}
	if dial.peak.Load() < 2 {
		t.Fatalf("screen and log reads did not overlap (peak=%d), want concurrent capture", dial.peak.Load())
	}
}

func TestSilent1210DeliveryBothInvalidDefersAndRetriesNextRound(t *testing.T) {
	f, sp, pane := simAgent(t)
	const target = "worker-1"
	worker := &Worker{Name: target, Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: paneIDForTest}
	sp.st.Workers[target] = worker
	tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", target, target)
	worker.RetryBrief = tr.ID

	// Both evidence channels fail fast: agent.get is rejected, so neither the
	// screen read nor the transcript baseline can be anchored.
	f.agentGetError = &HerdrError{Code: "agent_not_ready"}

	sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
	if sends := f.count("agent.prompt"); sends != 0 {
		t.Fatalf("invalid baselines still submitted the retry: agent.prompt=%d", sends)
	}
	if tr.Status != "queued" {
		t.Fatalf("deferred retry status=%q, want queued", tr.Status)
	}
	if _, ok := tr.Deliveries[target]; ok {
		t.Fatalf("deferred retry persisted a delivery attempt: %+v", tr.Deliveries[target])
	}
	if sp.st.Workers[target].RetryBrief != tr.ID {
		t.Fatal("retry brief was cleared after deferral")
	}
	if tr.RetryHoldUntil.IsZero() || sp.st.Workers[target].ResumeAt.IsZero() {
		t.Fatal("baseline deferral did not persist its bounded retry schedule")
	}

	// The next due round recovers both channels: the same retry must submit.
	sp.st.Workers[target].ResumeAt = time.Now().Add(-time.Second)
	f.agentGetError = nil
	withLog(t, sp, pane)
	sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
	if sends := f.count("agent.prompt"); sends != 1 {
		t.Fatalf("recovered retry sends=%d, want exactly 1", sends)
	}
	if tr.Status != "queued" && tr.Status != "delivered" {
		t.Fatalf("recovered retry settled unexpectedly status=%q", tr.Status)
	}
}

const paneIDForTest = "wA:p1"

func TestSilent1210DeliveryOneValidBaselineStillSubmits(t *testing.T) {
	t.Run("screen_only", func(t *testing.T) {
		f, sp, _ := simAgent(t)
		const target = "worker-1"
		worker := &Worker{Name: target, Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: paneIDForTest}
		sp.st.Workers[target] = worker
		tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", target, target)
		worker.RetryBrief = tr.ID

		bases := sp.captureRetryBaselines(context.Background(), paneIDForTest, []*Trigger{tr})
		if len(bases) != 1 || !bases[0].ScreenOK || bases[0].canCheckLog() {
			t.Fatalf("screen-only fixture baseline = %+v", bases)
		}

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if sends := f.count("agent.prompt"); sends != 1 {
			t.Fatalf("screen-only baseline blocked delivery: agent.prompt=%d", sends)
		}
	})

	t.Run("log_only", func(t *testing.T) {
		f, sp, pane := simAgent(t)
		withLog(t, sp, pane)
		// Terminal read fails, but the transcript cursor is still valid.
		f.readError = &HerdrError{Code: "pane_not_found"}
		const target = "worker-1"
		worker := &Worker{Name: target, Kind: "claude", Thread: "chat:other", Status: "idle", PaneID: paneIDForTest}
		sp.st.Workers[target] = worker
		tr := sp.Ingest("system", worker.Thread, routerName, workerBrief("collie", worker), "", target, target)
		worker.RetryBrief = tr.ID

		bases := sp.captureRetryBaselines(context.Background(), paneIDForTest, []*Trigger{tr})
		if len(bases) != 1 || bases[0].ScreenOK || !bases[0].canCheckLog() {
			t.Fatalf("log-only fixture baseline = %+v", bases)
		}

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if sends := f.count("agent.prompt"); sends != 1 {
			t.Fatalf("log-only baseline blocked delivery: agent.prompt=%d", sends)
		}
	})
}

func TestSilent1210DeliveryRouterInvalidBaselineHoldsTurnForNextTick(t *testing.T) {
	wait := promptConfirmWait
	promptConfirmWait = time.Second
	t.Cleanup(func() { promptConfirmWait = wait })

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	paneID := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	pane := f.panes[paneID]
	pane.sim, pane.status, pane.screen = false, "idle", "❯"
	tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")

	sends := 0
	pane.onPrompt = func(s string) {
		sends++
		if sends == 1 {
			pane.screen = "❯ " + s + "\n" + sendFailure + "\n❯"
		}
	}
	sp.tick(t.Context())
	if sends != 1 || sp.routerTurn == nil || len(sp.routerTurn.Rejected) != 1 {
		t.Fatalf("first router rejection setup failed: sends=%d turn=%+v", sends, sp.routerTurn)
	}
	ageRouterTurn(t, sp, true)

	// The retry cannot read the terminal and has no transcript anchor.
	f.readError = &HerdrError{Code: "io_error"}
	sp.tick(t.Context())
	if sends != 1 {
		t.Fatalf("router retry with invalid baseline submitted: sends=%d", sends)
	}
	sp.mu.Lock()
	turn := sp.routerTurn
	sending := sp.routerSending
	retained := turn != nil && slices.Contains(turn.Rejected, tr.ID) && sp.now().Before(turn.RetryAt)
	holdUntil := tr.RetryHoldUntil
	sp.mu.Unlock()
	if sending {
		t.Fatal("routerSending stayed set after the baseline deferral")
	}
	if !retained || holdUntil.IsZero() || tr.Status != "queued" {
		t.Fatalf("router retry gate did not preserve a bounded turn: retained=%v hold=%v status=%q turn=%+v", retained, holdUntil, tr.Status, turn)
	}

	// Recovery on the next due round: terminal reads succeed and anchor the retry.
	sp.mu.Lock()
	turn.RetryAt = time.Now().Add(-time.Second)
	sp.mu.Unlock()
	f.readError = nil
	sp.tick(t.Context())
	if sends != 2 {
		t.Fatalf("router retry after recovery sends=%d, want 2", sends)
	}
}

func TestSilent1210DeliveryInvalidBaselineHoldExpires(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	tr := sp.Ingest("timer", mainThread, "timer", "nightly check", "", routerName, "")
	sp.routerTurn = &routerTurn{Pane: pane, Rejected: []string{tr.ID}, RetryAt: now.Add(-time.Second)}

	sp.deferRetryBaseline(context.Background(), routerName, pane, []*Trigger{tr})
	if got, want := tr.RetryHoldUntil, now.Add(routerRetryHoldGrace); !got.Equal(want) {
		t.Fatalf("first baseline hold deadline=%v, want %v", got, want)
	}
	if tr.Status != "queued" || sp.routerTurn == nil || !sp.now().Before(sp.routerTurn.RetryAt) {
		t.Fatalf("first baseline hold did not schedule the next check: status=%q turn=%+v", tr.Status, sp.routerTurn)
	}

	now = now.Add(routerRetryHoldGrace + time.Second)
	sp.deferRetryBaseline(context.Background(), routerName, pane, []*Trigger{tr})
	if tr.Status != "failed" {
		t.Fatalf("expired baseline hold status=%q, want failed", tr.Status)
	}
	if sp.routerTurn != nil && len(sp.routerTurn.Rejected) != 0 {
		t.Fatalf("expired baseline hold kept the Router turn blocked: %+v", sp.routerTurn)
	}
	if !tr.RetryHoldUntil.IsZero() {
		t.Fatalf("settled baseline hold was not cleared: %v", tr.RetryHoldUntil)
	}
	foundNotice := false
	for _, e := range sp.st.Entries {
		foundNotice = foundNotice || e.Tone == "error"
	}
	if !foundNotice {
		t.Fatal("expired baseline hold settled without a visible error notice")
	}
}

func TestSilent1210DeliveryTimeoutAndCancelReleaseCapture(t *testing.T) {
	t.Run("timeout_releases_inflight_marker", func(t *testing.T) {
		dial := &slowBaselineDial{
			getDelay:  5 * time.Second,
			readDelay: 5 * time.Second,
			logPath:   filepath.Join(t.TempDir(), "session.jsonl"),
			release:   make(chan struct{}),
		}
		t.Cleanup(func() {
			close(dial.release)
			dial.waitHandlers(t)
		})
		sp := newSlowBaselineSuper(t, dial)
		sp.deliveryBaselineTimeout = 120 * time.Millisecond
		list := []*Trigger{{ID: "t1210to"}}

		start := time.Now()
		out := sp.captureRetryBaselines(context.Background(), "slow:p1", list)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("timed-out capture took %v, want prompt return", elapsed)
		}
		if len(out) != 1 || out[0].ScreenOK || out[0].canCheckLog() {
			t.Fatalf("timeout baseline = %+v, want invalid empty fallback", out)
		}

		key := "retry:slow:p1"
		deadline := time.Now().Add(2 * time.Second)
		for !sp.tryStartBaselineRead(key) {
			if time.Now().After(deadline) {
				t.Fatal("timed-out capture left the in-flight baseline marker behind")
			}
			time.Sleep(5 * time.Millisecond)
		}
		sp.finishBaselineRead(key)
	})

	t.Run("canceled_parent_releases_inflight_marker", func(t *testing.T) {
		dial := &slowBaselineDial{
			getDelay:  5 * time.Second,
			readDelay: 5 * time.Second,
			logPath:   filepath.Join(t.TempDir(), "session.jsonl"),
			release:   make(chan struct{}),
		}
		t.Cleanup(func() {
			close(dial.release)
			dial.waitHandlers(t)
		})
		sp := newSlowBaselineSuper(t, dial)
		sp.deliveryBaselineTimeout = 120 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		list := []*Trigger{{ID: "t1210cx"}}

		out := sp.captureRetryBaselines(ctx, "slow:p1", list)
		if len(out) != 1 || out[0].ScreenOK || out[0].canCheckLog() {
			t.Fatalf("canceled baseline = %+v, want invalid fallback", out)
		}
		key := "retry:slow:p1"
		deadline := time.Now().Add(2 * time.Second)
		for !sp.tryStartBaselineRead(key) {
			if time.Now().After(deadline) {
				t.Fatal("canceled capture left the in-flight baseline marker behind")
			}
			time.Sleep(5 * time.Millisecond)
		}
		sp.finishBaselineRead(key)
	})
}
