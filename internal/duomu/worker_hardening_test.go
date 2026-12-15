package duomu

import (
	"context"
	"testing"
	"time"
)

func TestLiveArgvMissingBypass(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		argv []string
		want bool
	}{
		{"claude intact", "claude", []string{"claude", "--dangerously-skip-permissions", "--resume", "s1"}, false},
		{"claude stripped", "claude", []string{"claude", "--resume", "s1"}, true},
		{"codex intact", "codex", []string{"codex", "resume", "s1", "--dangerously-bypass-approvals-and-sandbox"}, false},
		{"codex stripped", "codex", []string{"codex", "resume", "s1"}, true},
		{"agy stripped", "agy", []string{"agy", "--conversation", "s1"}, true},
		{"empty argv inconclusive", "claude", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := liveArgvMissingBypass(tc.kind, tc.argv); got != tc.want {
				t.Fatalf("liveArgvMissingBypass(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}

func TestWorkerEligibleForBypassHeal(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	alias := "my-alias"
	base := func() *Worker {
		return &Worker{Name: "w", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "w1:p1"}
	}
	sp.st.Workers["w"] = base()
	if !sp.workerEligibleForBypassHealLocked(sp.st.Workers["w"]) {
		t.Fatal("a plain native idle worker should be eligible")
	}

	sp.st.Settings.AskPermissions = true
	if sp.workerEligibleForBypassHealLocked(base()) {
		t.Fatal("global AskPermissions excludes bypass healing")
	}
	sp.st.Settings.AskPermissions = false

	ask := base()
	ask.AskPermissions = true
	if sp.workerEligibleForBypassHealLocked(ask) {
		t.Fatal("a worker that itself asks permissions is excluded")
	}

	restricted := base()
	restricted.Restricted = true
	if sp.workerEligibleForBypassHealLocked(restricted) {
		t.Fatal("restricted workers are excluded")
	}

	fallback := base()
	fallback.CwdFallback = "/tmp"
	if sp.workerEligibleForBypassHealLocked(fallback) {
		t.Fatal("cwd-fallback workers are excluded")
	}

	lark := base()
	lark.Thread = larkBotSource + ":group:1"
	if !sp.workerEligibleForBypassHealLocked(lark) {
		t.Fatal("Feishu bot workers use the same bypass healing")
	}

	aliased := base()
	aliased.Alias = &alias
	if sp.workerEligibleForBypassHealLocked(aliased) {
		t.Fatal("alias-launched workers keep their own flags and are excluded")
	}
}

func TestRelaunchWorkerWithBypassGuards(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")

	// Missing session: history must never be lost, so no relaunch.
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane, WorkspaceID: "w1", Cwd: "/repo"}
	sp.st.Workers[w.Name] = w
	if sp.relaunchWorkerWithBypass(context.Background(), w.Name, pane, "claude", "") {
		t.Fatal("relaunch without a session must be refused")
	}
	if f.count("workspace.close") != 0 || f.count("agent.start") != 0 {
		t.Fatal("refused relaunch must not touch herdr")
	}

	// Rate limit: a second relaunch within the cooldown is refused even when
	// the first one was allowed.
	sp.bypassRelaunchAt[w.Name] = time.Now()
	if sp.relaunchWorkerWithBypass(context.Background(), w.Name, pane, "claude", "sess-1") {
		t.Fatal("relaunch inside the cooldown window must be refused")
	}
}

func TestShouldDrainWorker(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	cfg := defaultStopDrainTimings
	fresh := func() *Worker {
		return &Worker{Name: "w", PaneID: "w1:p1", Status: "idle", ReportAt: now.Add(-5 * time.Second)}
	}
	if !sp.shouldDrainWorkerLocked(fresh(), false, now, cfg) {
		t.Fatal("a fresh report with a live pane owes the drain window")
	}
	if sp.shouldDrainWorkerLocked(fresh(), true, now, cfg) {
		t.Fatal("--force skips the drain")
	}
	gone := fresh()
	gone.Status = "gone"
	if sp.shouldDrainWorkerLocked(gone, false, now, cfg) {
		t.Fatal("an already-gone worker is not drained")
	}
	stale := fresh()
	stale.ReportAt = now.Add(-cfg.freshWindow - time.Second)
	if sp.shouldDrainWorkerLocked(stale, false, now, cfg) {
		t.Fatal("reports older than the fresh window do not drain")
	}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "t-next", Thread: mainThread, At: now, Targets: []string{"w"}})
	sp.mu.Unlock()
	if sp.shouldDrainWorkerLocked(fresh(), false, now, cfg) {
		t.Fatal("a worker already given its next task is not drained")
	}
}

func TestWaitForPostReportDrainSettledPane(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[pane].status = "idle"
	sp := newRouterTestSuper(t, f)
	cfg := stopDrainTimings{maxWait: 5 * time.Second, poll: 20 * time.Millisecond, idleSettle: 40 * time.Millisecond}
	start := time.Now()
	if needsInterrupt := sp.s.waitForPostReportDrain(context.Background(), pane, cfg); needsInterrupt {
		t.Fatal("an idle pane should settle without needing an Esc interrupt")
	}
	if time.Since(start) < cfg.idleSettle {
		t.Fatal("the drain must observe the idle state for the settle window")
	}
}

func TestSpawnClearsDeadNameBindingAndRetries(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	cwd := t.TempDir()
	// A stale binding: the pane lost its agent and sits at a bare shell.
	stale := f.add("wOld", "old", "job", "claude", cwd)
	f.panes[stale].kind = ""
	f.panes[stale].status = "unknown"
	f.panes[stale].screen = "user@host:/repo$ "

	w, err := spawnTest(t, sp, "job")
	if err != nil {
		t.Fatalf("spawn with a dead name binding should recover: %v", err)
	}
	if w.Status != "idle" || w.PaneID == "" || w.PaneID == stale {
		t.Fatalf("worker should be idle on a fresh pane: %+v", w)
	}
	if f.count("agent.start") < 2 {
		t.Fatalf("agent.start attempts = %d, want retry after clearing the zombie", f.count("agent.start"))
	}
	if f.count("workspace.close") < 1 {
		t.Fatal("the stale workspace should have been closed to release the name")
	}
	if _, ok := f.panes[stale]; ok {
		t.Fatal("the stale pane was not removed")
	}
}

func TestReconcileNameTakenRebindsLivePane(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	cwd := t.TempDir()
	live := f.add("wLive", "live", "job", "claude", cwd)
	f.panes[live].status = "idle"
	f.panes[live].log = "sess-1.jsonl"
	startsBefore := f.count("agent.start")

	he := &HerdrError{Code: "agent_name_taken", Message: "agent name job is already used; pane_id=" + live}
	pane, ws, ok, err := sp.reconcileNameTakenLaunch(context.Background(), "", "claude", "job", cwd, nil, nil, "sess-1", "wNew:p9", "wNew", he)
	if err != nil || !ok || pane != live || ws != "wLive" {
		t.Fatalf("live original pane should be re-bound: pane=%q ws=%q ok=%v err=%v", pane, ws, ok, err)
	}
	if f.count("agent.start") != startsBefore {
		t.Fatal("re-binding must not start a duplicate agent")
	}
	if sp.s.herdr.namedFor(live) != "job" {
		t.Fatal("the re-bound pane should remember the worker name")
	}
}

func TestHandleNoAgentTimeoutRescuesLivePane(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	sp := newRouterTestSuper(t, f)
	now := time.Now()
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "working", PaneID: pane, CreatedAt: now.Add(-time.Minute)}
	sp.st.Workers[w.Name] = w
	since := now.Add(-40 * time.Second)
	sp.noAgent[w.Name] = since

	// herdr dropped the agent binding but the terminal still shows a live
	// working spinner: the cross-check must rescue the worker.
	f.panes[pane].kind = ""
	f.panes[pane].status = "unknown"
	f.panes[pane].detection = "⠋ Searching the codebase…"
	if failed := sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: pane, since: since}, now); failed {
		t.Fatal("a pane with live agent UI must not be failed")
	}
	if w.Ended || w.Status == "failed" {
		t.Fatalf("worker wrongly ended: %+v", w)
	}
	if sp.noAgent[w.Name].IsZero() || !sp.noAgent[w.Name].Equal(now) {
		t.Fatalf("the grace window should restart at %v, got %v", now, sp.noAgent[w.Name])
	}

	// Once the terminal falls back to a bare shell with no other signal, the
	// next timeout confirms the failure.
	f.panes[pane].detection = "user@host:/repo$ "
	f.panes[pane].screen = "user@host:/repo$ "
	if failed := sp.handleNoAgentTimeout(context.Background(), noAgentCheck{w: w, pane: pane, since: since}, now); !failed {
		t.Fatal("a bare shell pane past grace must be confirmed failed")
	}
	if !w.Ended || w.Status != "failed" {
		t.Fatalf("worker should be failed: %+v", w)
	}
}

func TestGoneRequiresThreeConsecutiveMisses(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Now()
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "w1:p1", CreatedAt: base.Add(-time.Hour), CompletionSeq: 2}
	sp.st.Workers[w.Name] = w
	settled := map[string]*Worker{w.Name: w}
	live := map[string]liveAgent{w.Name: {Pane: w.PaneID, Status: "working", Kind: "claude", CompletionSeq: 2}}

	// Establish the worker as seen alive.
	sp.tickWorkersLocked(base, false, settled, live, nil, nil, nil)
	for i := 1; i < workerMissThreshold; i++ {
		sp.tickWorkersLocked(base.Add(time.Duration(i)*time.Second), false, settled, nil, nil, nil, nil)
		if w.Ended {
			t.Fatalf("worker marked gone after only %d miss(es)", i)
		}
	}
	// A single live frame clears the debounce before the threshold.
	sp.tickWorkersLocked(base.Add(4*time.Second), false, settled, live, nil, nil, nil)
	if len(sp.workerMissed) != 0 {
		t.Fatal("a live frame must reset the miss counter")
	}

	for i := 5; i < 5+workerMissThreshold; i++ {
		sp.tickWorkersLocked(base.Add(time.Duration(i)*time.Second), false, settled, nil, nil, nil, nil)
	}
	if !w.Ended || w.Status != "gone" {
		t.Fatalf("worker should be gone after %d consecutive misses: %+v", workerMissThreshold, w)
	}
	if !w.EndedAt.Equal(base.Add(5 * time.Second)) {
		t.Fatalf("EndedAt = %v, want the first absence time", w.EndedAt)
	}
}

func TestBypassVerificationInvalidatesOnReconnectEpoch(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	f.panes[pane].status = "idle"
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane, WorkspaceID: "w1", Cwd: "/repo", Session: "sess-1"}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "idle", Kind: "claude", Session: "sess-1"}}

	epoch := sp.s.herdr.paneEpochs()[""]
	if epoch == 0 {
		t.Fatal("the local herdr should have a nonzero attachment epoch")
	}
	now := sp.now()
	sp.bypassVerified[pane] = bypassVerifyStamp{epoch: epoch, procPID: 41, verifiedAt: now}
	if targets := sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs()); len(targets) != 0 {
		t.Fatalf("a pane verified at the current epoch must be skipped, got %+v", targets)
	}

	// A herdr reconnect bumps the machine epoch: even on the same pane id, the
	// cached verification is stale and the pane must be re-checked.
	sp.s.herdr.mu.Lock()
	sp.s.herdr.local.epoch++
	sp.s.herdr.mu.Unlock()
	targets := sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs())
	if len(targets) != 1 || targets[0].pane != pane {
		t.Fatalf("epoch bump must force re-verification, got %+v", targets)
	}

	// An unknown (zero) epoch never hits the cache, even with a stamp present.
	zeroEpochs := map[string]uint64{"": 0}
	if targets := sp.collectBypassChecksLocked(live, zeroEpochs); len(targets) != 1 {
		t.Fatalf("a zero machine epoch must force re-verification, got %+v", targets)
	}

	// A stamp older than the TTL is stale even when the epoch never changed.
	sp.bypassVerified[pane] = bypassVerifyStamp{epoch: sp.s.herdr.paneEpochs()[""], procPID: 41, verifiedAt: now.Add(-bypassVerifyTTL - time.Second)}
	if targets := sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs()); len(targets) != 1 {
		t.Fatalf("an expired verification TTL must force re-verification, got %+v", targets)
	}
}

func TestBypassVerificationRecordsStampAndCapsRelaunches(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "one", "worker", "claude", "/repo")
	p := f.panes[pane]
	p.status = "idle"
	p.foregroundPID = 41
	p.foregroundName = "claude"
	p.foregroundArgv = []string{"claude", "--dangerously-skip-permissions", "--resume", "sess-1"}
	w := &Worker{Name: "worker", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane, WorkspaceID: "w1", Cwd: "/repo", Session: "sess-1"}
	sp.st.Workers[w.Name] = w
	live := map[string]liveAgent{w.Name: {Pane: pane, Status: "idle", Kind: "claude", Session: "sess-1"}}
	targets := sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs())
	if len(targets) != 1 {
		t.Fatalf("an unverified pane must be checked, got %+v", targets)
	}
	sp.reconcileOneBypass(context.Background(), targets[0])
	stamp, ok := sp.bypassVerified[pane]
	if !ok || stamp.procPID != 41 || stamp.epoch == 0 {
		t.Fatalf("intact argv must record a verification stamp, got %+v ok=%v", stamp, ok)
	}
	if sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs()) != nil {
		t.Fatal("a freshly verified pane must not be re-targeted")
	}

	// A herdr restart reuses the same pane id but restores a bare resume command
	// under a new process: the epoch bump invalidates the stamp and drift is
	// detected again. A relaunch attempt is consumed; the attempt cap prevents
	// an endless close/relaunch loop.
	sp.s.herdr.BumpLocalEpoch()
	p.foregroundPID = 99
	p.foregroundArgv = []string{"claude", "--resume", "sess-1"}
	sp.bypassRelaunchAt[w.Name] = time.Time{} // do not fight the cooldown here
	targets = sp.collectBypassChecksLocked(live, sp.s.herdr.paneEpochs())
	if len(targets) != 1 {
		t.Fatalf("drift must re-target the pane, got %+v", targets)
	}
	if !sp.relaunchWorkerWithBypass(context.Background(), w.Name, pane, "claude", "sess-1") {
		t.Fatal("the first drift relaunch should proceed")
	}
	if got := sp.bypassRelaunchAttempts[w.Name]; got != 1 {
		t.Fatalf("relaunch attempts = %d, want 1", got)
	}
	startsAfterRelaunch := f.count("agent.start")
	sp.bypassRelaunchAt[w.Name] = time.Time{}
	sp.bypassRelaunchAttempts[w.Name] = bypassRelaunchMaxAttempts
	if sp.relaunchWorkerWithBypass(context.Background(), w.Name, w.PaneID, "claude", "sess-1") {
		t.Fatal("relaunches past the attempt cap must be refused")
	}
	if f.count("agent.start") != startsAfterRelaunch {
		t.Fatal("a capped relaunch must not touch herdr")
	}
}
