package duomu

import (
	"context"
	"testing"
	"time"
)

// relaunchEligibleWorker builds an idle native worker that passes every bypass
// self-heal guard, on its own pane/workspace in the fake herdr.
func relaunchEligibleWorker(t *testing.T, sp *Super, f *fakeHerdr, name, pane, ws string) *Worker {
	t.Helper()
	w := &Worker{
		Name: name, Kind: "claude", Thread: mainThread, Status: "idle",
		PaneID: pane, WorkspaceID: ws, Cwd: "/repo", Session: "sess-1",
	}
	sp.st.Workers[name] = w
	return w
}

// TestBypassRelaunchPausesGoneDetection verifies that while a lossless bypass
// relaunch is closing the old workspace and re-launching (which can outlast the
// ~4.5s gone debounce), repeated ticks must never mark the worker gone.
func TestBypassRelaunchPausesGoneDetection(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	oldPane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[oldPane].status = "idle"
	w := relaunchEligibleWorker(t, sp, f, "worker", oldPane, "w1")
	// A slow resume: the old workspace is closed immediately, the agent takes
	// long enough for several ticks to run before it comes back.
	f.startDelay = 300 * time.Millisecond
	sp.bypassRelaunchAt[w.Name] = time.Time{}

	done := make(chan bool, 1)
	go func() { done <- sp.relaunchWorkerWithBypass(context.Background(), w.Name, oldPane, "claude", "sess-1") }()

	// Wait until the relaunch has claimed the worker and torn down its old pane.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		running := sp.bypassRelaunching[w.Name]
		sp.mu.Unlock()
		if running {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// The worker is absent from every live snapshot while its pane is rebuilt.
	// Run well past the three-tick gone threshold; tickWorkersLocked and every
	// shared-state read take sp.mu because the relaunch goroutine is live.
	settled := map[string]*Worker{w.Name: w}
	base := time.Now()
	sp.mu.Lock()
	for i := 0; i < 5; i++ {
		sp.tickWorkersLocked(base.Add(time.Duration(i)*2*time.Second), false, settled, nil, nil, nil, nil)
	}
	endedDuringRelaunch, statusDuringRelaunch := w.Ended, w.Status
	sp.mu.Unlock()
	if endedDuringRelaunch || statusDuringRelaunch == "gone" {
		t.Fatalf("a worker inside a bypass relaunch must be exempt from gone detection, got Ended=%v status=%q", endedDuringRelaunch, statusDuringRelaunch)
	}

	if !<-done {
		t.Fatal("the relaunch should succeed once the slow agent start returns")
	}
	sp.mu.Lock()
	finalStatus, finalPane, finalEnded, relaunchClear := w.Status, w.PaneID, w.Ended, !sp.bypassRelaunching[w.Name]
	sp.mu.Unlock()
	if finalEnded || finalStatus != "idle" || finalPane == oldPane || finalPane == "" {
		t.Fatalf("worker should rebound to the new pane as idle, got status=%q pane=%q Ended=%v", finalStatus, finalPane, finalEnded)
	}
	if !relaunchClear {
		t.Fatal("the relaunch flag must be cleared after completion")
	}
}

// TestBypassRelaunchGenerationSwapClosesOrphan verifies the tail generation
// guard: if a same-name replacement (or another pane rebind) happens while the
// relaunch is in flight, its freshly created workspace is closed instead of
// being leaked or overwriting the new generation.
func TestBypassRelaunchGenerationSwapClosesOrphan(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	oldPane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[oldPane].status = "idle"
	w := relaunchEligibleWorker(t, sp, f, "worker", oldPane, "w1")
	sp.bypassRelaunchAt[w.Name] = time.Time{}

	// Swap in a new same-name generation strictly while the relaunch is blocked
	// inside agent.start, so the relaunch tail is guaranteed to observe it.
	// sp.mu and the fake's lock are distinct, so taking sp.mu here cannot
	// deadlock against the agent.start handler.
	f.onStart = func() {
		sp.mu.Lock()
		next := *w
		next.PaneID = "other:pane"
		next.WorkspaceID = "other-ws"
		sp.st.Workers[w.Name] = &next
		sp.mu.Unlock()
	}

	if sp.relaunchWorkerWithBypass(context.Background(), w.Name, oldPane, "claude", "sess-1") {
		t.Fatal("a relaunch whose worker generation changed must report failure")
	}

	cur := sp.st.Workers[w.Name]
	if cur.PaneID != "other:pane" || cur.WorkspaceID != "other-ws" {
		t.Fatalf("the newer generation must keep its own pane/ws, got pane=%q ws=%q", cur.PaneID, cur.WorkspaceID)
	}
	f.mu.Lock()
	for id := range f.ws {
		if id == "other-ws" {
			continue
		}
		// w1 was closed at relaunch start; the replacement wN* must be closed by
		// the generation guard, so no workspace should remain.
		t.Fatalf("unexpected surviving workspace %s after a generation-swapped relaunch", id)
	}
	f.mu.Unlock()
}

// TestStopDrainEndedWorkerStillPersistsStop verifies that a worker which exits
// on its own during the (non-force) drain still gets the full stop cleanup and
// persisted Stopped state, rather than an early nil return that leaves it
// resurrectable when herdr restores the pane.
func TestStopDrainEndedWorkerStillPersistsStop(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[pane].status = "idle"
	now := time.Now()
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle",
		PaneID: pane, WorkspaceID: "w1", Cwd: "/repo", ReportAt: now.Add(-2 * time.Second), CreatedAt: now}
	sp.st.Workers[w.Name] = w
	th := sp.threadLocked(mainThread)
	th.Subscribers = append(th.Subscribers, w.Name)

	// The worker exits on its own while the drain is waiting for the idle settle.
	go func() {
		time.Sleep(50 * time.Millisecond)
		sp.mu.Lock()
		if cur := sp.st.Workers[w.Name]; cur == w {
			cur.markEnded(time.Now())
			cur.Status = "gone"
		}
		sp.mu.Unlock()
	}()

	if err := sp.s.stopWorkerForce(context.Background(), w.Name, false); err != nil {
		t.Fatalf("stop after a drain-time self-exit must succeed, got %v", err)
	}
	cur := sp.st.Workers[w.Name]
	if !cur.Stopped {
		t.Fatal("a worker that ended during drain must still be marked Stopped and persisted")
	}
	if cur.PaneID != "" || cur.WorkspaceID != "" {
		t.Fatalf("pane/workspace must be cleared, got pane=%q ws=%q", cur.PaneID, cur.WorkspaceID)
	}
	if contains(th.Subscribers, w.Name) {
		t.Fatal("the stopped worker must be unsubscribed from its thread")
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
