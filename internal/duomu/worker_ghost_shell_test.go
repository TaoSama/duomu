package duomu

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateHidesOnlyRunningWorkerShells(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	// 1. Failed worker whose pane/workspace is still recorded.
	failedPane := f.add("wFail", "worker-failed", "", "", "/tmp/demo-repo")
	f.panes[failedPane].status = "unknown"
	sp.st.Workers["worker-failed"] = &Worker{
		Name: "worker-failed", Kind: "agy", Status: "failed", Ended: true,
		PaneID: failedPane, WorkspaceID: "wFail", Cwd: "/tmp/demo-repo",
	}

	// 2. Pre-upgrade failed worker whose workspace.create hit EOF after herdr created it (no recorded IDs),
	// including when worker Cwd (logical path) differs from herdr shell Cwd (resolved symlink path).
	orphanPane := f.add("wOrphan", "worker-orphan", "", "", "/data/home/demo/demo-repo")
	f.panes[orphanPane].status = "unknown"
	sp.st.Workers["worker-orphan"] = &Worker{
		Name: "worker-orphan", Kind: "agy", Status: "failed", Ended: true,
		Note: "herdr workspace.create: EOF", Cwd: "/home/demo/demo-repo",
	}

	// 2b. Config-failed worker without recorded IDs must NOT hide a user terminal reusing the name.
	sp.st.Workers["config-failed"] = &Worker{
		Name: "config-failed", Kind: "agy", Status: "failed", Ended: true,
		Note: "unknown alias", Cwd: "/tmp/demo-repo",
	}
	userAfterConfigFail := f.add("wUserCfg", "config-failed", "", "", "/tmp/demo-repo")
	f.panes[userAfterConfigFail].status = "unknown"

	// 2c. Worker whose orphan cleanup already completed must NOT hide a later user terminal reusing the name.
	sp.st.Workers["cleanup-done"] = &Worker{
		Name: "cleanup-done", Kind: "agy", Status: "failed", Ended: true,
		Note: "workspace.create: EOF", ShellCleanup: shellCleanupDone, Cwd: "/tmp/demo-repo",
	}
	userAfterCleanupDone := f.add("wUserDone", "cleanup-done", "", "", "/tmp/demo-repo")
	f.panes[userAfterCleanupDone].status = "unknown"

	// 3. Unpublished launch waiting for cleanup (WorkspaceID only).
	pendingPane := f.add("wPending", "worker-pending", "", "", "/tmp/demo-repo")
	f.panes[pendingPane].status = "unknown"
	sp.st.Workers["worker-pending"] = &Worker{
		Name: "worker-pending", Kind: "claude", Status: "failed", Ended: true,
		WorkspaceID: "wPending", Cwd: "/tmp/demo-repo",
	}

	// 4. Stopped worker whose workspace was already closed; a later user terminal
	// sharing the same label must stay visible.
	sp.st.Workers["demo-repo"] = &Worker{
		Name: "demo-repo", Kind: "claude", Status: "gone", Ended: true, Stopped: true,
		Cwd: "/tmp/demo-repo",
	}
	userReusedLabelPane := f.add("wUserSame", "demo-repo", "", "", "/tmp/demo-repo")
	f.panes[userReusedLabelPane].status = "unknown"

	// 5. Ordinary user-opened terminal.
	userShellPane := f.add("wUser", "my-shell", "", "", "/tmp/demo-repo")
	f.panes[userShellPane].status = "unknown"

	// 5b. A running worker whose agent has not appeared yet (pane recorded).
	livePane := f.add("wLive", "worker-live", "", "", "/tmp/demo-repo")
	f.panes[livePane].status = "unknown"
	sp.st.Workers["worker-live"] = &Worker{
		Name: "worker-live", Kind: "claude", Status: "starting", PaneID: livePane, WorkspaceID: "wLive",
	}

	// 5c. A launch whose workspace.create has not returned its IDs yet.
	launchingPane := f.add("wLaunching", "worker-launching", "", "", "/tmp/demo-repo")
	f.panes[launchingPane].status = "unknown"
	sp.st.Workers["worker-launching"] = &Worker{
		Name: "worker-launching", Kind: "claude", Status: "starting", launching: true,
	}

	// 6. Router shell pane (must remain untagged as a worker shell and keep public title).
	routerShellPane := f.add("wRouterShell", routerLabel, "", "", sp.routerCwd(""))
	f.panes[routerShellPane].status = "unknown"

	st := sp.s.state(context.Background())
	if !st.OK {
		t.Fatalf("state error: %s", st.Error)
	}
	byPane := map[string]AgentView{}
	for _, sh := range st.Shells {
		byPane[sh.PaneID] = sh
	}

	// Ended workers' leftover shells are shown so a leak is never hidden;
	// Collie closes them through finishLaunchCleanup instead.
	wantWorkerShell := map[string]bool{
		failedPane:           false,
		orphanPane:           false,
		userAfterConfigFail:  false,
		userAfterCleanupDone: false,
		pendingPane:          false,
		livePane:             true,
		launchingPane:        true,
		userReusedLabelPane:  false,
		userShellPane:        false,
		routerShellPane:      false,
	}
	for paneID, want := range wantWorkerShell {
		sh, ok := byPane[paneID]
		if !ok {
			t.Fatalf("shell pane %s missing from state.Shells", paneID)
		}
		if sh.WorkerShell != want {
			t.Errorf("pane %s (%s): WorkerShell = %v, want %v", paneID, sh.WorkspaceLabel, sh.WorkerShell, want)
		}
	}
	if byPane[routerShellPane].Title != "Duomu" {
		t.Errorf("router shell Title = %q, want Duomu", byPane[routerShellPane].Title)
	}
}

func TestSpawnRetryFailureCleansUpEmptyShell(t *testing.T) {
	t.Run("immediate cleanup closes half-typed shell after send_text EOF", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		alias, ok := parseLauncher("cc-test", "claude")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
		f.onCreate = func(p *fakePane) {
			p.status = "unknown"
			p.screen = "➜  demo-repo git:(main) ✗ cc-test"
			p.shellPID = 100
			p.foregroundPID = 100
		}
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "pane.send_text" {
				return io.EOF
			}
			return nil
		})

		aliasName := alias.Name
		w, started, err := sp.Spawn(SpawnSpec{
			Name:  "retry-send-eof",
			Kind:  "claude",
			Cwd:   sp.s.home,
			Task:  "short task",
			Alias: &aliasName,
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		select {
		case err := <-started:
			if err == nil {
				t.Fatal("expected retry launch error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not settle")
		}

		sp.mu.Lock()
		gotStatus, gotEnded, gotPane, gotWS, gotPending := w.Status, w.Ended, w.PaneID, w.WorkspaceID, w.launchCleanupPending()
		sp.mu.Unlock()
		if gotStatus != "failed" || !gotEnded || gotPane != "" || gotWS != "" || gotPending {
			t.Fatalf("worker = status:%q ended:%v pane:%q ws:%q pending:%v", gotStatus, gotEnded, gotPane, gotWS, gotPending)
		}
		if f.count("pane.close") != 1 || len(f.panes) != 0 {
			t.Fatalf("expected empty shell pane closed: closes=%d panes=%v", f.count("pane.close"), f.panes)
		}
	})

	t.Run("unreachable machine defers retry failure cleanup until reconnect", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		alias, ok := parseLauncher("cc-test", "claude")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
		var disconnected atomic.Bool
		f.onCreate = func(p *fakePane) {
			p.status = "unknown"
			p.screen = "➜  demo-repo git:(main) ✗"
			p.shellPID = 100
			p.foregroundPID = 100
		}
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "pane.send_text" {
				disconnected.Store(true)
				return io.EOF
			}
			if disconnected.Load() && (method == "agent.get" || method == "pane.read") {
				return io.EOF
			}
			return nil
		})

		aliasName := alias.Name
		w, started, err := sp.Spawn(SpawnSpec{
			Name:  "retry-defer",
			Kind:  "claude",
			Cwd:   sp.s.home,
			Task:  "short task",
			Alias: &aliasName,
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		select {
		case err := <-started:
			if err == nil {
				t.Fatal("expected retry launch error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not settle")
		}

		sp.mu.Lock()
		pending := w.launchCleanupPending()
		paneID, wsID, cleanupState := w.PaneID, w.WorkspaceID, w.ShellCleanup
		sp.mu.Unlock()
		if !pending || paneID == "" || wsID == "" || cleanupState != shellCleanupPending {
			t.Fatalf("expected deferred cleanup keeping PaneID and WorkspaceID: pending=%v pane=%q ws=%q cleanup=%q",
				pending, paneID, wsID, cleanupState)
		}

		// Reconnect: until cleanup closes it, the ended worker's residual shell
		// stays visible instead of being hidden as a worker shell.
		disconnected.Store(false)
		st := sp.s.state(context.Background())
		if len(st.Shells) != 1 || st.Shells[0].WorkerShell {
			t.Fatalf("expected residual shell visible while pending: %+v", st.Shells)
		}

		// Reconnect tick cleans up the deferred empty workspace through closeFailedLaunchShell.
		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		sp.mu.Lock()
		stillPending, finalPane, finalWS, finalCleanup := w.launchCleanupPending(), w.PaneID, w.WorkspaceID, w.ShellCleanup
		sp.mu.Unlock()
		if stillPending || finalPane != "" || finalWS != "" || finalCleanup != shellCleanupDone || len(f.panes) != 0 {
			t.Fatalf("expected deferred workspace closed on reconnect: pending=%v pane=%q ws=%q cleanup=%q panes=%v",
				stillPending, finalPane, finalWS, finalCleanup, f.panes)
		}
	})

	t.Run("deferred retry failure keeps busy pane on reconnect", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		alias, ok := parseLauncher("cc-test", "claude")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
		var disconnected atomic.Bool
		f.onCreate = func(p *fakePane) {
			p.status = "unknown"
			p.screen = "➜  demo-repo git:(main) ✗"
			p.shellPID = 100
			p.foregroundPID = 100
		}
		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, _ map[string]any) error {
			if method == "pane.send_text" {
				disconnected.Store(true)
				return io.EOF
			}
			if disconnected.Load() && (method == "agent.get" || method == "pane.read") {
				return io.EOF
			}
			return nil
		})

		aliasName := alias.Name
		w, started, err := sp.Spawn(SpawnSpec{
			Name:  "retry-defer-busy",
			Kind:  "claude",
			Cwd:   sp.s.home,
			Task:  "short task",
			Alias: &aliasName,
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		select {
		case err := <-started:
			if err == nil {
				t.Fatal("expected retry launch error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not settle")
		}

		// Simulate a person or command using the pane by the time the machine reconnects.
		sp.mu.Lock()
		createdPaneID := w.PaneID
		sp.mu.Unlock()
		if createdPaneID == "" {
			t.Fatal("expected PaneID preserved while deferred")
		}
		disconnected.Store(false)
		f.mu.Lock()
		f.panes[createdPaneID].foregroundPID = 200
		f.mu.Unlock()

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		sp.mu.Lock()
		stillPending, keptPane, keptWS, finalCleanup := w.launchCleanupPending(), w.PaneID, w.WorkspaceID, w.ShellCleanup
		sp.mu.Unlock()
		if f.count("pane.close") != 0 || f.panes[createdPaneID] == nil {
			t.Fatalf("busy pane must be preserved on reconnect: closes=%d panes=%v", f.count("pane.close"), f.panes)
		}
		if stillPending || keptPane == "" || keptWS == "" || finalCleanup != shellCleanupDone {
			t.Fatalf("expected busy pane IDs kept and cleanup finalized: pending=%v pane=%q ws=%q cleanup=%q",
				stillPending, keptPane, keptWS, finalCleanup)
		}
	})

	t.Run("deferred retry failure keeps pane when agent started during network jitter", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pID := f.add("wJitter", "retry-jitter-agent", "agy", "retry-jitter-agent", sp.s.home)
		f.panes[pID].status = "idle"
		f.panes[pID].shellPID = 100
		f.panes[pID].foregroundPID = 200
		w := &Worker{
			Name: "retry-jitter-agent", Kind: "agy", Status: "failed", Ended: true,
			PaneID: pID, WorkspaceID: "wJitter", ShellCleanup: shellCleanupPending, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		if f.count("pane.close") != 0 || f.panes[pID] == nil || w.PaneID != pID || w.WorkspaceID != "wJitter" || w.ShellCleanup != shellCleanupDone {
			t.Fatalf("live agent pane must be kept on reconnect: closes=%d pane=%v w=%+v",
				f.count("pane.close"), f.panes[pID] != nil, w)
		}
	})
}

func TestSpawnWorkspaceCreateEOFCleansUpOrphanOnReconnect(t *testing.T) {
	t.Run("orphan empty workspace closed on reconnect while user terminal stays", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		userPane := f.add("wUser", "user-shell", "", "", sp.s.home)
		f.panes[userPane].status = "unknown"
		f.panes[userPane].screen = "➜  demo-repo"
		f.panes[userPane].shellPID = 100
		f.panes[userPane].foregroundPID = 100

		baseDial := sp.s.herdr.local.conn.dial
		sp.s.herdr.local.conn.dial = interceptHerdrDial(baseDial, func(method string, params map[string]any) error {
			if method == "workspace.create" {
				// Simulate herdr creating the workspace right before the tunnel drops with EOF.
				label, _ := params["label"].(string)
				cwd, _ := params["cwd"].(string)
				f.mu.Lock()
				pID := f.add("wOrphan", label, "", "", cwd)
				f.panes[pID].status = "unknown"
				f.panes[pID].screen = "➜  demo-repo git:(main) ✗"
				f.panes[pID].shellPID = 200
				f.panes[pID].foregroundPID = 200
				f.mu.Unlock()
				return io.EOF
			}
			return nil
		})

		w, started, err := sp.Spawn(SpawnSpec{
			Name: "worker-create-eof",
			Kind: "claude",
			Cwd:  sp.s.home,
			Task: "short task",
		})
		if err != nil {
			t.Fatalf("Spawn: %v", err)
		}
		select {
		case err := <-started:
			if err == nil {
				t.Fatal("expected EOF error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("spawn did not settle")
		}
		sp.s.herdr.local.conn.dial = baseDial

		sp.mu.Lock()
		gotPending, gotCleanup, gotPane, gotWS := w.launchCleanupPending(), w.ShellCleanup, w.PaneID, w.WorkspaceID
		sp.mu.Unlock()
		if !gotPending || gotCleanup != shellCleanupPending || gotPane != "" || gotWS != "" {
			t.Fatalf("worker = pending:%v cleanup:%q pane:%q ws:%q", gotPending, gotCleanup, gotPane, gotWS)
		}

		// Before reconnect cleanup runs, the orphan is shown, not hidden.
		st := sp.s.state(context.Background())
		byPane := map[string]AgentView{}
		for _, sh := range st.Shells {
			byPane[sh.PaneID] = sh
		}
		if byPane["wOrphan:p1"].WorkerShell || byPane[userPane].WorkerShell {
			t.Fatalf("unexpected WorkerShell tags before cleanup: orphan=%+v user=%+v", byPane["wOrphan:p1"], byPane[userPane])
		}

		// Reconnect cleanup closes the orphan workspace and leaves the user terminal alone.
		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		sp.mu.Lock()
		stillPending, finalCleanup := w.launchCleanupPending(), w.ShellCleanup
		sp.mu.Unlock()
		if stillPending || finalCleanup != shellCleanupDone {
			t.Fatalf("cleanup state not finalized: pending=%v cleanup=%q", stillPending, finalCleanup)
		}
		if f.panes["wOrphan:p1"] != nil || f.panes[userPane] == nil {
			t.Fatalf("expected wOrphan closed and userPane kept: panes=%v", f.panes)
		}
	})

	t.Run("orphan workspace with user command is preserved and flag cleared", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pID := f.add("wBusy", "worker-busy", "", "", sp.s.home)
		f.panes[pID].status = "unknown"
		f.panes[pID].screen = "➜  demo-repo sleep 100"
		f.panes[pID].shellPID = 200
		f.panes[pID].foregroundPID = 201
		w := &Worker{
			Name: "worker-busy", Kind: "claude", Status: "failed", Ended: true,
			ShellCleanup: shellCleanupPending, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		if f.panes[pID] == nil || f.count("pane.close") != 0 || w.ShellCleanup != shellCleanupDone {
			t.Fatalf("busy orphan workspace must be kept and cleanup finalized: pane=%v closes=%d cleanup=%q",
				f.panes[pID] != nil, f.count("pane.close"), w.ShellCleanup)
		}
	})

	t.Run("EOF without workspace created clears flag on first answered tick", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		w := &Worker{
			Name: "worker-no-ws", Kind: "claude", Status: "failed", Ended: true,
			ShellCleanup: shellCleanupPending, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		if w.ShellCleanup != shellCleanupDone || w.launchCleanupPending() {
			t.Fatalf("expected cleanup finalized when no matching workspace exists: %+v", w)
		}
	})

	t.Run("stop clears pending orphan cleanup so name is not locked on offline node", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		w := &Worker{
			Name: "worker-offline-orphan", Kind: "claude", Machine: "offline-box",
			Status: "failed", Ended: true, Thread: mainThread,
			ShellCleanup: shellCleanupPending, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w
		if !w.launchCleanupPending() {
			t.Fatal("expected launchCleanupPending before stop")
		}
		if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
			t.Fatalf("stopWorker failed: %v", err)
		}
		if !w.Stopped || w.ShellCleanup != shellCleanupDone || w.launchCleanupPending() {
			t.Fatalf("expected stop to unlock pending orphan cleanup: %+v", w)
		}
	})
}

// exitedAgentScreen is what a pane shows after its agent CLI exited: the
// launch command stays above the restored prompt.
const exitedAgentScreen = "➜  demo-repo git:(main) ✗ claude --dangerously-skip-permissions --allowedTools 'Bash(collie:*)'\n" +
	"➜  demo-repo git:(main) ✗ "

func failedWorkerShell(t *testing.T, f *fakeHerdr, sp *Super, name, screen string) *Worker {
	t.Helper()
	w := &Worker{
		Name: name, Kind: "claude", Status: "failed", Ended: true, Machine: "",
		Thread: mainThread, WorkspaceID: "w" + name, CreatedAt: time.Now(),
	}
	w.PaneID = f.add(w.WorkspaceID, w.Name, "", "", sp.s.home)
	p := f.panes[w.PaneID]
	p.status, p.revision, p.screen = "unknown", 1, screen
	p.shellPID, p.foregroundPID = 100, 100
	sp.st.Workers[w.Name] = w
	return w
}

func TestStopWorkerReclaimsFailedEmptyShell(t *testing.T) {
	for _, screen := range []string{"➜  demo-repo git:(main) ✗", exitedAgentScreen} {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		w := failedWorkerShell(t, f, sp, "failed-job", screen)
		pane := w.PaneID
		if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
			t.Fatalf("stopWorker on empty failed shell %q: %v", screen, err)
		}
		if !w.Stopped || w.PaneID != "" || w.WorkspaceID != "" || f.panes[pane] != nil {
			t.Fatalf("expected failed shell stopped and closed: w=%+v panes=%v", w, f.panes)
		}
	}
}

func TestStopWorkerKeepsShellWithUnsentInput(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "failed-job", exitedAgentScreen+"git push")
	pane := w.PaneID
	err := sp.s.stopWorker(context.Background(), w.Name)
	if !isWorkerPaneInUse(err) || f.panes[pane] == nil {
		t.Fatalf("stop must keep a shell with typed input: err=%v pane kept=%v", err, f.panes[pane] != nil)
	}
}

// A worker whose CLI exited before its first report, or whose launch failed
// for a non-transport reason, is closed by the next tick instead of leaving
// its shell running forever.
func TestLaunchCleanupClosesFailedWorkerShell(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "exited-job", exitedAgentScreen)
	pane := w.PaneID
	if !w.cleanupDue() {
		t.Fatalf("failed worker holding a pane must be pending cleanup: %+v", w)
	}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || w.PaneID != "" || w.WorkspaceID != "" || w.cleanupDue() {
		t.Fatalf("expected failed shell closed: w=%+v panes=%v", w, f.panes)
	}
}

func TestLaunchCleanupKeepsBusyFailedWorkerShellOnce(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "busy-job", exitedAgentScreen)
	pane := w.PaneID
	f.panes[pane].foregroundPID = 200 // something still runs in the shell
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] == nil || w.PaneID != pane || w.ShellCleanup != shellCleanupDone || w.cleanupDue() {
		t.Fatalf("expected busy pane kept once and no retry: w=%+v", w)
	}
	// The kept shell is visible, not hidden as a worker shell.
	for _, sh := range sp.s.state(context.Background()).Shells {
		if sh.PaneID == pane && sh.WorkerShell {
			t.Fatalf("kept failed worker shell must stay visible: %+v", sh)
		}
	}
}

// herdr reuses workspace IDs after a restart: a failed worker's stale pane ID
// can point at a human's terminal that has run commands and sits at a prompt.
// Only a workspace still labeled with the worker's name and holding one pane
// is the worker's.
func TestLeftoverCleanupNeverClosesReusedHumanTerminal(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "old-job", "")
	pane := w.PaneID
	f.ws[w.WorkspaceID] = "human-work-terminal"
	f.panes[pane].screen = "➜  repo echo 'my important human terminal work'\nmy important human terminal work\n➜  repo "

	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] == nil {
		t.Fatal("reused human terminal was closed by leftover cleanup")
	}
	if w.ShellCleanup != shellCleanupDone || w.cleanupDue() {
		t.Fatalf("expected one attempt kept as done: %+v", w)
	}
	if err := sp.s.stopWorker(context.Background(), w.Name); !isWorkerPaneInUse(err) || f.panes[pane] == nil {
		t.Fatalf("explicit stop must keep a reused human terminal: err=%v", err)
	}
}

// A transient herdr error is retried on the next tick; only a pane proven in
// use is given up on.
func TestLeftoverCleanupRetriesTransientErrors(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "flaky-job", exitedAgentScreen)
	pane := w.PaneID
	f.processInfoError = &HerdrError{Code: "timeout", Message: "pane.process_info: i/o timeout"}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] == nil || w.ShellCleanup != "" || !w.cleanupDue() {
		t.Fatalf("transient error must keep cleanup pending: %+v", w)
	}
	f.processInfoError = nil
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || w.PaneID != "" || w.cleanupDue() {
		t.Fatalf("expected leftover closed on the next tick: %+v", w)
	}
}

// A worker that reported and then lost its CLI (/exit, crash, OOM) ends as
// gone with its shell still open. That shell is closed; a gone worker whose
// pane is no longer listed keeps its pane ID for a herdr restore.
func TestLeftoverCleanupClosesGoneWorkerShell(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := failedWorkerShell(t, f, sp, "reported-job", exitedAgentScreen)
	w.Status, w.ReportAt = "gone", time.Now()
	pane := w.PaneID
	stale := &Worker{Name: "stale-job", Kind: "claude", Status: "gone", Ended: true, PaneID: "wGone:p1", WorkspaceID: "wGone"}
	sp.st.Workers[stale.Name] = stale

	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || w.PaneID != "" || w.cleanupDue() {
		t.Fatalf("expected gone worker's shell closed: %+v", w)
	}
	if stale.PaneID != "wGone:p1" || stale.ShellCleanup != shellCleanupDone || stale.cleanupDue() {
		t.Fatalf("absent pane: keep ID for restore and stop checking: %+v", stale)
	}
}

// A gone worker whose agent is listed again is left to the tick to revive.
func TestLeftoverCleanupSkipsGoneWorkerWithAgent(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "back-job", Kind: "claude", Status: "gone", Ended: true, WorkspaceID: "wBack", CreatedAt: time.Now()}
	w.PaneID = f.add(w.WorkspaceID, w.Name, w.Name, "claude", sp.s.home)
	sp.st.Workers[w.Name] = w
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[w.PaneID] == nil || w.ShellCleanup != "" {
		t.Fatalf("a listed agent must not be closed or marked: %+v", w)
	}
}

// A launch that failed on a login page left an agent that never got its
// name; it sits in the worker's own workspace and is closed.
func TestLeftoverCleanupClosesUnnamedLoginAgent(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{Name: "login-job", Kind: "claude", Status: "failed", Ended: true, WorkspaceID: "wLogin", CreatedAt: time.Now()}
	w.PaneID = f.add(w.WorkspaceID, w.Name, "", "claude", sp.s.home)
	f.panes[w.PaneID].screen = "Not logged in · Please run /login"
	sp.st.Workers[w.Name] = w
	pane := w.PaneID
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || w.PaneID != "" {
		t.Fatalf("expected unnamed login agent closed: %+v", w)
	}
}

// A SIGKILLed agent leaves its last frame (a spinner mid-turn) above the
// shell's prompt; the screen still looks busy, the process table does not.
const killedAgentScreen = "● Sleeping for 300 seconds in background\n" +
	"✻ Envisioning… (5s · ↓ 298 tokens · thinking)\n" +
	"────────────────────────────────────────\n" +
	"❯ [1]    28517 killed     claude --dangerously-skip-permissions\n" +
	"➜  demo-repo "

func killedWorkerPane(t *testing.T, f *fakeHerdr, sp *Super, name string) *Worker {
	t.Helper()
	w := &Worker{
		Name: name, Kind: "claude", Status: "working", Machine: "",
		Thread: mainThread, WorkspaceID: "w" + name, CreatedAt: time.Now().Add(-time.Hour),
	}
	w.PaneID = f.add(w.WorkspaceID, w.Name, "", "", sp.s.home)
	p := f.panes[w.PaneID]
	p.status, p.revision, p.screen = "unknown", 1, killedAgentScreen
	p.shellPID, p.fgGroup, p.foregroundPID, p.foregroundName = 100, 100, 100, "zsh"
	sp.st.Workers[w.Name] = w
	return w
}

func TestKilledAgentFrozenFrameFailsAndIsReclaimed(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := killedWorkerPane(t, f, sp, "killed-job")
	pane := w.PaneID
	now := time.Now()
	if !sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: pane, since: now.Add(-time.Minute)}, now) {
		t.Fatalf("a bare shell under a frozen agent frame must fail the worker: %+v", w)
	}
	if w.Status != "failed" || !w.Ended || !w.cleanupDue() {
		t.Fatalf("expected failed worker pending cleanup: %+v", w)
	}
	sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
	if f.panes[pane] != nil || w.PaneID != "" || w.WorkspaceID != "" {
		t.Fatalf("expected the killed worker's shell closed: w=%+v panes=%v", w, f.panes)
	}
}

func TestLivenessKeepsAgentInForegroundDespiteMissingBinding(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := killedWorkerPane(t, f, sp, "busy-job")
	p := f.panes[w.PaneID]
	p.fgGroup, p.foregroundPID, p.foregroundName = 200, 200, "claude"
	now := time.Now()
	if sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: w.PaneID, since: now.Add(-time.Minute)}, now) {
		t.Fatalf("an agent still in the foreground must not fail: %+v", w)
	}
	if w.Status != "working" || w.Ended || f.panes[w.PaneID] == nil {
		t.Fatalf("expected the worker kept alive: %+v", w)
	}
}

func TestLivenessKeepsShellRunningAChildWithoutJobControl(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := killedWorkerPane(t, f, sp, "nojc-job")
	f.panes[w.PaneID].groupChildPID = 300 // same group as the shell
	now := time.Now()
	if sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: w.PaneID, since: now.Add(-time.Minute)}, now) {
		t.Fatalf("a shell waiting on a child is not a bare shell: %+v", w)
	}
}
