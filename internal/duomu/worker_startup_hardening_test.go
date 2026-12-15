package duomu

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSpawnEarlyPaneBindingVisibleBeforeStartReturns(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	alias := "collie-test-claude"
	sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: alias, Kind: "claude"}}}, nil)

	typed := make(chan struct{})
	typedOnce := sync.OnceFunc(func() { close(typed) })
	var createdPane *fakePane
	f.onCreate = func(p *fakePane) {
		p.screen = "$"
		createdPane = p
		p.onKeys = func(keys []string) {
			if slices.Equal(keys, []string{"enter"}) && strings.HasPrefix(p.box, alias+" ") {
				typedOnce()
			}
		}
	}

	w, started, err := sp.Spawn(SpawnSpec{
		Name:  "early-w",
		Kind:  "claude",
		Cwd:   sp.s.home,
		Task:  "check early binding",
		Alias: &alias,
	})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-typed:
	case <-time.After(5 * time.Second):
		t.Fatal("launch did not type alias command")
	}

	sp.mu.Lock()
	gotPane, gotWS, gotStatus := w.PaneID, w.WorkspaceID, w.Status
	sp.mu.Unlock()
	if gotPane != "wN1:p1" || gotWS != "wN1" || gotStatus != "starting" {
		t.Fatalf("early binding missing during launch: pane=%q ws=%q status=%q", gotPane, gotWS, gotStatus)
	}
	view := sp.s.superState(t.Context())
	foundSnap := false
	for _, sw := range view.Workers {
		if sw.Name == "early-w" && sw.PaneID == "wN1:p1" && sw.WorkspaceID == "wN1" && sw.Status == "starting" {
			foundSnap = true
		}
	}
	if !foundSnap {
		t.Fatalf("snapshot missing early-bound starting worker: %+v", view.Workers)
	}
	saved, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if sw := saved.Workers["early-w"]; sw == nil || sw.PaneID != "wN1:p1" || sw.WorkspaceID != "wN1" {
		t.Fatalf("SQLite missing early-bound pane/workspace: %+v", sw)
	}

	f.mu.Lock()
	createdPane.kind = "claude"
	createdPane.status = "idle"
	f.mu.Unlock()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("spawn failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("spawn did not finish after agent became ready")
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if w.Status != "idle" || w.PaneID != "wN1:p1" || w.WorkspaceID != "wN1" {
		t.Fatalf("worker after launch = %+v", w)
	}
}

func TestStopWorkerAfterEarlyBindingCancelsLaunchAndCleansPane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	alias := "collie-test-claude"
	sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{{Name: alias, Kind: "claude"}}}, nil)

	typed := make(chan struct{})
	typedOnce := sync.OnceFunc(func() { close(typed) })
	f.onCreate = func(p *fakePane) {
		p.status = "unknown"
		p.shellPID = 4242
		p.screen = "$"
		p.onKeys = func(keys []string) {
			if slices.Equal(keys, []string{"enter"}) && strings.HasPrefix(p.box, alias+" ") {
				typedOnce()
			}
		}
	}

	w, started, err := sp.Spawn(SpawnSpec{
		Name:  "stop-early",
		Kind:  "claude",
		Cwd:   sp.s.home,
		Task:  "will be stopped mid-launch",
		Alias: &alias,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-typed:
	case <-time.After(5 * time.Second):
		t.Fatal("launch did not reach alias polling")
	}

	if err := sp.s.stopWorker(t.Context(), w.Name); err != nil {
		t.Fatalf("stopWorker during early-bound launch failed: %v", err)
	}
	select {
	case err := <-started:
		if err == nil {
			t.Fatal("stopped launch unexpectedly reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stopped launch did not cancel promptly")
	}

	sp.mu.Lock()
	stopped, ended, pane, ws, launching := w.Stopped, w.Ended, w.PaneID, w.WorkspaceID, w.launching
	sp.mu.Unlock()
	if !stopped || !ended || pane != "" || ws != "" || launching || f.count("pane.close") != 1 {
		t.Fatalf("early-bound stop did not clean up: stopped=%v ended=%v pane=%q ws=%q launching=%v closes=%d",
			stopped, ended, pane, ws, launching, f.count("pane.close"))
	}

	f.mu.Lock()
	f.onCreate = func(p *fakePane) {
		p.screen = workerIdleScreen("claude")
	}
	f.mu.Unlock()
	noAlias := ""
	next, started2, err := sp.Spawn(SpawnSpec{
		Name:  "stop-early",
		Kind:  "claude",
		Cwd:   sp.s.home,
		Task:  "second launch",
		Alias: &noAlias,
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started2:
		if err != nil {
			t.Fatalf("replacement spawn failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement spawn timed out")
	}
	if next == w || next.Name != "stop-early" || next.Stopped || next.PaneID == "" {
		t.Fatalf("replacement worker invalid: %+v", next)
	}
}

func TestRecoverStartingOrphanCases(t *testing.T) {
	t.Run("rebinds surviving unnamed pane by PaneID and adopts idle", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("w1", "orphan-1", "", "claude", sp.s.home)
		f.panes[pane].status = "idle"
		f.panes[pane].screen = workerIdleScreen("claude")

		w := &Worker{
			Name: "orphan-1", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
			Status: "starting", PaneID: pane, WorkspaceID: "w1", CreatedAt: time.Now().Add(-20 * time.Second),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "brief", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.recoverStartingWorkers(t.Context())
		if w.Status != "idle" || w.Ended || w.PaneID != pane || w.WorkspaceID != "w1" {
			t.Fatalf("orphan did not recover to idle: %+v", w)
		}
		if tr.Receipt.State != "" {
			t.Fatalf("launching receipt state was not cleared: %+v", tr.Receipt)
		}
		if f.panes[pane].name != "orphan-1" {
			t.Fatalf("surviving pane was not renamed: got %q", f.panes[pane].name)
		}
		if sp.hasStartingRecoveryPending() {
			t.Fatal("recovery pending flag did not clear")
		}
	})

	t.Run("rebinds non-main worker by workspace label without stealing active worker", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		otherPane := f.add("w-other", "orphan-lbl", "active-other", "claude", sp.s.home)
		sp.st.Workers["active-other"] = &Worker{
			Name: "active-other", Kind: "claude", Thread: "sub:1", Status: "working",
			PaneID: otherPane, WorkspaceID: "w-other", CreatedAt: time.Now().Add(-time.Minute),
		}
		realPane := f.add("w-real", "orphan-lbl", "", "claude", sp.s.home)
		f.panes[realPane].status = "working"

		w := &Worker{
			Name: "orphan-lbl", Kind: "claude", Thread: "sub:2", Cwd: sp.s.home,
			Status: "starting", CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		sp.startingRecoveryPending = true

		sp.recoverStartingWorkers(t.Context())
		if w.PaneID != realPane || w.WorkspaceID != "w-real" || w.Status != "working" {
			t.Fatalf("label recovery picked wrong pane or status: %+v", w)
		}
	})

	t.Run("recovers blocked dialog pane and surfaces decision", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("w-dlg", "orphan-dlg", "", "claude", sp.s.home)
		f.panes[pane].status = "unknown"
		f.panes[pane].detection = "Allow this command?\n❯ 1. Yes\n  2. No\nEnter to confirm · Esc to cancel"
		f.panes[pane].screen = f.panes[pane].detection

		w := &Worker{
			Name: "orphan-dlg", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
			Status: "starting", PaneID: pane, WorkspaceID: "w-dlg", AskPermissions: true,
			CreatedAt: time.Now().Add(-30 * time.Second),
		}
		sp.st.Workers[w.Name] = w
		sp.startingRecoveryPending = true

		sp.recoverStartingWorkers(t.Context())
		if w.Status != "blocked" || w.Ended {
			t.Fatalf("blocked dialog orphan status = %+v", w)
		}
		if heard := workerTriggers(sp, w.Name); len(heard) == 0 || !strings.Contains(heard[0], "BLOCKED") {
			t.Fatalf("expected BLOCKED decision trigger for router, got %q", heard)
		}
	})

	t.Run("fails lost bound pane and notifies router", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		f.ws["w-gone"] = "orphan-lost"

		w := &Worker{
			Name: "orphan-lost", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
			Status: "starting", PaneID: "w-gone:p1", WorkspaceID: "w-gone",
			CreatedAt: time.Now().Add(-30 * time.Second),
		}
		sp.st.Workers[w.Name] = w
		tr := sp.Ingest("system", mainThread, routerName, "brief", "", w.Name, w.Name)
		tr.Receipt = &deliveryReceipt{Target: w.Name, State: "launching"}
		sp.startingRecoveryPending = true

		sp.recoverStartingWorkers(t.Context())
		if !w.Ended || w.Status != "failed" {
			t.Fatalf("lost orphan did not converge to failed: %+v", w)
		}
		if tr.Status != "failed" || tr.Receipt.State != "failed" {
			t.Fatalf("lost orphan receipt not failed: %+v %+v", tr, tr.Receipt)
		}
		if heard := workerTriggers(sp, w.Name); len(heard) == 0 || !strings.Contains(heard[0], "failed to start") {
			t.Fatalf("router not notified of lost starting orphan: %q", heard)
		}
		if f.ws["w-gone"] != "" {
			t.Fatalf("empty matched workspace was not closed: %v", f.ws)
		}
	})

	t.Run("defers recovery when remote node is offline and recovers on reconnect", func(t *testing.T) {
		local := newFakeHerdr(t)
		remote := newFakeHerdr(t)
		sp := newRouterTestSuper(t, local)
		sp.st.Settings.Paused = true
		node := &Machine{ID: "remote-a", Name: "remote-a", Online: false, conn: &herdrConn{dial: remote.dial}}
		sp.s.herdr.attach(node)

		localPane := remote.add("wR1", "remote-orphan", "", "claude", "/remote")
		remote.panes[localPane].status = "idle"
		paneID, wsID := join(localPane, node.ID), join("wR1", node.ID)

		w := &Worker{
			Name: "remote-orphan", Kind: "claude", Machine: node.ID, Thread: mainThread, Cwd: "/remote",
			Status: "starting", PaneID: paneID, WorkspaceID: wsID, CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.st.Workers[w.Name] = w
		sp.startingRecoveryPending = true

		sp.recoverStartingWorkers(t.Context())
		if w.Ended || w.Status != "starting" || !sp.hasStartingRecoveryPending() {
			t.Fatalf("offline remote orphan should remain pending: worker=%+v pending=%v", w, sp.hasStartingRecoveryPending())
		}

		sp.s.herdr.mu.Lock()
		node.Online = true
		sp.s.herdr.mu.Unlock()
		sp.tick(t.Context())
		sp.waitStartingRecovery(t.Context())
		sp.mu.Lock()
		ended, status := w.Ended, w.Status
		sp.mu.Unlock()
		if ended || status != "idle" || sp.hasStartingRecoveryPending() {
			t.Fatalf("remote orphan did not recover on reconnect: ended=%v status=%q pending=%v", ended, status, sp.hasStartingRecoveryPending())
		}
	})
}

func TestFixStatusDetectsDialogWhileStartingOrUnknown(t *testing.T) {
	for _, rawStatus := range []string{"starting", "unknown"} {
		t.Run(rawStatus, func(t *testing.T) {
			f := newFakeHerdr(t)
			h := newHerdr("", "hub", t.TempDir())
			h.local.conn = &herdrConn{dial: f.dial}
			pane := f.add("w1", "w1", "w1", "claude", "/")
			f.panes[pane].status = rawStatus
			f.panes[pane].detection = "Do you trust this folder?\n❯ 1. Yes, I trust this folder\n  2. No\nEnter to confirm · Esc to cancel"

			p, err := h.Pane(t.Context(), pane)
			if err != nil {
				t.Fatal(err)
			}
			if p.AgentStatus != "blocked" {
				t.Fatalf("Pane().AgentStatus = %q, want blocked for raw status %q", p.AgentStatus, rawStatus)
			}
		})
	}
}

func workerTriggers(sp *Super, name string) []string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var out []string
	for _, t := range sp.st.Triggers {
		if t.Source == "worker" && t.From == name {
			out = append(out, t.Text)
		}
	}
	return out
}
