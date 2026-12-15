package collie

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateMarksWorkerShellsAndKeepsUserTerminals(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)

	// 1. Failed worker whose pane/workspace is still recorded.
	failedPane := f.add("wFail", "worker-failed", "", "", "/tmp/demo-repo")
	f.panes[failedPane].status = "unknown"
	sp.st.Workers["worker-failed"] = &Worker{
		Name: "worker-failed", Kind: "agy", Status: "failed", Ended: true,
		PaneID: failedPane, WorkspaceID: "wFail", Cwd: "/tmp/demo-repo",
	}

	// 2. Failed worker whose workspace.create hit EOF after herdr created it (no recorded IDs).
	orphanPane := f.add("wOrphan", "worker-orphan", "", "", "/tmp/demo-repo")
	f.panes[orphanPane].status = "unknown"
	sp.st.Workers["worker-orphan"] = &Worker{
		Name: "worker-orphan", Kind: "agy", Status: "failed", Ended: true,
		Cwd: "/tmp/demo-repo",
	}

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

	wantWorkerShell := map[string]bool{
		failedPane:          true,
		orphanPane:          true,
		pendingPane:         true,
		userReusedLabelPane: false,
		userShellPane:       false,
		routerShellPane:     false,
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
	if byPane[routerShellPane].Title != "Collie" {
		t.Errorf("router shell Title = %q, want Collie", byPane[routerShellPane].Title)
	}
}

func TestSpawnRetryFailureCleansUpEmptyShell(t *testing.T) {
	t.Run("immediate cleanup closes half-typed shell after send_text EOF", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		alias, ok := parseLauncher("agy-test", "agy")
		if !ok {
			t.Fatal("parseLauncher failed")
		}
		sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
		f.onCreate = func(p *fakePane) {
			p.status = "unknown"
			p.screen = "➜  demo-repo git:(main) ✗ agy-test"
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
			Kind:  "agy",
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
		alias, ok := parseLauncher("agy-test", "agy")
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
			Kind:  "agy",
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
		paneID, wsID := w.PaneID, w.WorkspaceID
		sp.mu.Unlock()
		if !pending || paneID != "" || wsID == "" {
			t.Fatalf("expected deferred cleanup pending: pending=%v pane=%q ws=%q", pending, paneID, wsID)
		}

		// Reconnect: state() still marks the residual shell as a worker shell before cleanup runs.
		disconnected.Store(false)
		st := sp.s.state(context.Background())
		if len(st.Shells) != 1 || !st.Shells[0].WorkerShell {
			t.Fatalf("expected residual shell tagged WorkerShell while pending: %+v", st.Shells)
		}

		// Reconnect tick cleans up the deferred workspace.
		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		sp.mu.Lock()
		stillPending, finalWS := w.launchCleanupPending(), w.WorkspaceID
		sp.mu.Unlock()
		if stillPending || finalWS != "" || len(f.panes) != 0 {
			t.Fatalf("expected deferred workspace closed on reconnect: pending=%v ws=%q panes=%v", stillPending, finalWS, f.panes)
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
		gotPending, gotOrphan, gotPane, gotWS := w.launchCleanupPending(), w.OrphanWorkspaceCleanup, w.PaneID, w.WorkspaceID
		sp.mu.Unlock()
		if !gotPending || !gotOrphan || gotPane != "" || gotWS != "" {
			t.Fatalf("worker = pending:%v orphan:%v pane:%q ws:%q", gotPending, gotOrphan, gotPane, gotWS)
		}

		// Before reconnect cleanup runs, state() already hides the orphan via WorkerShell.
		st := sp.s.state(context.Background())
		byPane := map[string]AgentView{}
		for _, sh := range st.Shells {
			byPane[sh.PaneID] = sh
		}
		if !byPane["wOrphan:p1"].WorkerShell || byPane[userPane].WorkerShell {
			t.Fatalf("unexpected WorkerShell tags before cleanup: orphan=%+v user=%+v", byPane["wOrphan:p1"], byPane[userPane])
		}

		// Reconnect cleanup closes the orphan workspace and leaves the user terminal alone.
		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		sp.mu.Lock()
		stillPending, stillOrphan := w.launchCleanupPending(), w.OrphanWorkspaceCleanup
		sp.mu.Unlock()
		if stillPending || stillOrphan {
			t.Fatalf("cleanup flag not cleared: pending=%v orphan=%v", stillPending, stillOrphan)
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
			OrphanWorkspaceCleanup: true, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		if f.panes[pID] == nil || f.count("pane.close") != 0 || w.OrphanWorkspaceCleanup {
			t.Fatalf("busy orphan workspace must be kept and flag cleared: pane=%v closes=%d orphan=%v",
				f.panes[pID] != nil, f.count("pane.close"), w.OrphanWorkspaceCleanup)
		}
	})

	t.Run("EOF without workspace created clears flag on first answered tick", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		w := &Worker{
			Name: "worker-no-ws", Kind: "claude", Status: "failed", Ended: true,
			OrphanWorkspaceCleanup: true, CreatedAt: time.Now(),
		}
		sp.st.Workers[w.Name] = w

		sp.finishLaunchCleanup(context.Background(), map[string]bool{"": true})
		if w.OrphanWorkspaceCleanup || w.launchCleanupPending() {
			t.Fatalf("expected flag cleared when no matching workspace exists: %+v", w)
		}
	})
}

func TestStopWorkerReclaimsFailedEmptyShell(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w := &Worker{
		Name: "failed-job", Kind: "agy", Status: "failed", Ended: true,
		Thread: mainThread, WorkspaceID: "wFailed", CreatedAt: time.Now(),
	}
	w.PaneID = f.add(w.WorkspaceID, w.Name, "", "", sp.s.home)
	p := f.panes[w.PaneID]
	p.status, p.revision, p.screen = "unknown", 1, "➜  demo-repo git:(main) ✗"
	p.shellPID, p.foregroundPID = 100, 100
	sp.st.Workers[w.Name] = w

	if err := sp.s.stopWorker(context.Background(), w.Name); err != nil {
		t.Fatalf("stopWorker failed on empty failed shell: %v", err)
	}
	if !w.Stopped || w.PaneID != "" || w.WorkspaceID != "" || f.panes["wFailed:p1"] != nil {
		t.Fatalf("expected failed shell stopped and closed: w=%+v panes=%v", w, f.panes)
	}
}
