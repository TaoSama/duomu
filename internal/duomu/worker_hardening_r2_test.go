package duomu

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSameCleanPathResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(real, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if !sameCleanPath(filepath.Join(link, "repo"), repo) {
		t.Fatal("paths joined through a symlink and the real directory must compare equal")
	}
	if sameCleanPath(filepath.Join(real, "a"), filepath.Join(real, "b")) {
		t.Fatal("distinct directories must not compare equal")
	}
	if sameCleanPath("", real) {
		t.Fatal("empty paths never match")
	}
	// Remote paths do not exist locally: the Clean fallback stays in effect.
	if !sameCleanPath("/srv/repo/./work", "/srv/repo/work") {
		t.Fatal("Clean-equivalent remote paths must still match")
	}
}

func TestResolveAgentNameTakenTransientErrorKeepsWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", t.TempDir())
	// Every list answer stays empty while the node is restarting (a count
	// larger than the number of list probes this resolution makes), and the
	// fallback point lookups time out rather than proving the pane gone.
	f.hidden = 20
	f.paneGetError = &HerdrError{Code: "timeout", Message: "node unreachable"}
	f.readError = f.paneGetError
	sp := newRouterTestSuper(t, f)
	he := &HerdrError{Code: "agent_name_taken", Message: "candidates: pane_id=" + pane + ", workspace_id=w1, status=Unknown"}

	// resume:true is the exact shape that used to misread an inconclusive read
	// as a rebound live pane: it must still bail without binding or closing.
	_, _, rebound, retry := sp.s.resolveAgentNameTaken(context.Background(), "", "claude", "worker", "/repo", "w1:p9", "w1:ws9",
		startAgentAnchor{sessionID: "sess-1", resume: true}, he)
	if rebound || retry {
		t.Fatalf("a transient lookup error must never close a workspace or retry, got rebound=%v retry=%v", rebound, retry)
	}
	if f.count("workspace.close") != 0 {
		t.Fatalf("no workspace may be closed on an inconclusive lookup, got %d close calls", f.count("workspace.close"))
	}

	// Once the node is back, a conclusive not-found point lookup still releases
	// the stale workspace.
	f.hidden = 0
	delete(f.panes, pane)
	f.paneGetError = &HerdrError{Code: "pane_not_found", Message: "no such pane"}
	f.readError = f.paneGetError
	_, _, _, retry = sp.s.resolveAgentNameTaken(context.Background(), "", "claude", "worker", "/repo", "w1:p9", "w1:ws9",
		startAgentAnchor{sessionID: "sess-1", resume: true}, he)
	if !retry || f.count("workspace.close") != 1 {
		t.Fatalf("a not-found point lookup must release the stale workspace, retry=%v closes=%d", retry, f.count("workspace.close"))
	}
}

func TestClearWorkerHardeningStateOnRespawn(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	w := &Worker{Name: "worker", PaneID: "w1:p1"}
	sp.st.Workers[w.Name] = w
	sp.workerMissed[w.Name] = 2
	sp.workerMissingSince[w.Name] = time.Now()
	sp.workerSeenLive[w.Name] = true
	sp.workerNeedsBypassRelaunch[w.Name] = true
	sp.bypassRelaunching[w.Name] = true
	sp.bypassRelaunchAt[w.Name] = time.Now()
	sp.bypassRelaunchAttempts[w.Name] = bypassRelaunchMaxAttempts
	sp.bypassVerified[w.PaneID] = bypassVerifyStamp{epoch: 9, procPID: 41, verifiedAt: time.Now()}

	sp.clearWorkerHardeningStateLocked(w.Name)

	for name, m := range map[string]any{
		"workerMissed":              sp.workerMissed[w.Name],
		"workerNeedsBypassRelaunch": sp.workerNeedsBypassRelaunch[w.Name],
		"bypassRelaunching":         sp.bypassRelaunching[w.Name],
		"bypassRelaunchAttempts":    sp.bypassRelaunchAttempts[w.Name],
	} {
		if m != nil && m != false && m != 0 {
			t.Fatalf("%s must be cleared for a re-dispatched worker, got %v", name, m)
		}
	}
	if _, ok := sp.bypassVerified[w.PaneID]; ok {
		t.Fatal("the old pane's bypass verification must not survive a re-dispatch")
	}
	if _, ok := sp.workerMissingSince[w.Name]; ok {
		t.Fatal("workerMissingSince must be cleared for a re-dispatched worker")
	}
}

func TestSpawnNameTakenRetryAgentNotReadyBlocks(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	cwd := t.TempDir()
	stale := f.add("wOld", "old", "job", "claude", cwd)
	f.panes[stale].kind = ""
	f.panes[stale].status = "unknown"
	f.panes[stale].screen = "user@host:/repo$ "
	// The retry start (the second workspace.create) parks on a dialog:
	// agent_not_ready is a blocked launch, not a failure.
	creates := 0
	f.onCreate = func(*fakePane) {
		creates++
		if creates == 2 {
			f.startError = &HerdrError{Code: "agent_not_ready", Message: "agent is showing a dialog"}
		}
	}

	w, err := spawnTest(t, sp, "job")
	if err != nil {
		t.Fatalf("the blocked retry must not fail the spawn: %v", err)
	}
	if w.Status != "blocked" {
		t.Fatalf("worker status = %q, want blocked", w.Status)
	}
	if f.count("agent.start") < 2 {
		t.Fatalf("expected the name_taken retry to start again, got %d agent.start calls", f.count("agent.start"))
	}
	for _, msg := range errorEntries(sp) {
		if msg != "" {
			t.Fatalf("a blocked retry must not record a launch failure: %q", msg)
		}
	}
}

func TestStopDrainGenerationMismatchIsIdempotent(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[pane].status = "idle"
	now := time.Now()
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle",
		PaneID: pane, WorkspaceID: "w1", Cwd: "/repo", ReportAt: now.Add(-2 * time.Second), CreatedAt: now}
	sp.st.Workers[w.Name] = w

	// Replace the generation while the drain is waiting on the idle settle.
	go func() {
		time.Sleep(50 * time.Millisecond)
		sp.mu.Lock()
		next := *w
		next.CreatedAt = now.Add(time.Minute)
		sp.st.Workers[w.Name] = &next
		sp.mu.Unlock()
	}()

	if err := sp.s.stopWorkerForce(context.Background(), w.Name, false); err != nil {
		t.Fatalf("a same-name replacement during drain must resolve idempotently, got %v", err)
	}
	cur := sp.st.Workers[w.Name]
	if cur.CreatedAt.Equal(w.CreatedAt) || cur.Stopped {
		t.Fatalf("the newer generation must be left untouched, got %+v", cur)
	}
}

func TestStopWorkerTerminalStates(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	base := func() *Worker {
		return &Worker{Name: "worker", Kind: "claude", Thread: mainThread, PaneID: pane, WorkspaceID: "w1", Cwd: "/repo"}
	}

	stopping := base()
	stopping.stopping = true
	sp.st.Workers["worker"] = stopping
	if err := sp.s.stopWorkerForce(context.Background(), "worker", true); err != errWorkerStopping {
		t.Fatalf("an in-flight stop must report errWorkerStopping, got %v", err)
	}

	for _, state := range []string{"stopped", "ended"} {
		wk := base()
		if state == "stopped" {
			wk.Stopped = true
		} else {
			wk.Ended = true
		}
		sp.st.Workers["worker"] = wk
		if err := sp.s.stopWorkerForce(context.Background(), "worker", true); err != nil {
			t.Fatalf("an already-%s worker must settle idempotently, got %v", state, err)
		}
	}
}

func TestCliStopTimeoutOutlastsDrainWindow(t *testing.T) {
	if cliStopTimeout <= defaultStopDrainTimings.maxWait {
		t.Fatalf("CLI stop timeout %s must exceed the %s drain window", cliStopTimeout, defaultStopDrainTimings.maxWait)
	}
}

func TestBypassReconcileSingleFlight(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	// A reconciliation already in flight must not start a second one.
	sp.bypassReconcileRunning = true
	sp.reconcileWorkerBypassFlags(context.Background(), nil)
	if !sp.bypassReconcileRunning {
		t.Fatal("the single-flight guard must leave an in-flight reconciliation untouched")
	}

	sp.bypassReconcileRunning = false
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	p := f.panes[pane]
	p.status = "idle"
	p.foregroundPID = 7
	p.foregroundName = "claude"
	p.foregroundArgv = []string{"claude", "--dangerously-skip-permissions", "--resume", "sess-1"}
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane, WorkspaceID: "w1", Cwd: "/repo", Session: "sess-1"}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "idle", Kind: "claude", Session: "sess-1"}}

	sp.reconcileWorkerBypassFlags(context.Background(), live)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		running := sp.bypassReconcileRunning
		_, verified := sp.bypassVerified[pane]
		sp.mu.Unlock()
		if !running && verified {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the detached reconciliation did not record a verification stamp")
}
