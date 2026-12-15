package duomu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMachineWorkerLimitResolution(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.resGuard.numCPUFn = func() int { return 16 }
	var envLimit string
	sp.resGuard.getenvFn = func(k string) string {
		if k == maxWorkersPerNodeEnv {
			return envLimit
		}
		return ""
	}

	remote32 := Machine{ID: "worker-box", Name: "worker-box", Cores: 32, Online: true}
	localHub := Machine{ID: "", Name: "hub", Local: true, Cores: 0, Online: true}

	// Default = 2 × node CPU cores (e.g. 32C node -> 64; local hub falls back to runtime.NumCPU()).
	sp.mu.Lock()
	lim, custom := sp.machineWorkerLimitLocked(remote32, 0)
	if lim != 64 || custom {
		t.Fatalf("remote default limit = (%d, %v), want (64, false)", lim, custom)
	}
	lim, custom = sp.machineWorkerLimitLocked(localHub, 0)
	if lim != 32 || custom {
		t.Fatalf("local default limit = (%d, %v), want (32, false)", lim, custom)
	}
	// Cached sample cores used when Machine.Cores is 0.
	lim, custom = sp.machineWorkerLimitLocked(Machine{ID: "node-a"}, 24)
	if lim != 48 || custom {
		t.Fatalf("cached cores limit = (%d, %v), want (48, false)", lim, custom)
	}
	lim, custom = sp.machineWorkerLimitLocked(Machine{ID: "node-unknown"}, 0)
	if lim != 0 || custom {
		t.Fatalf("unknown cores limit = (%d, %v), want (0, false)", lim, custom)
	}

	// Env override beats cores.
	envLimit = "12"
	lim, custom = sp.machineWorkerLimitLocked(remote32, 0)
	if lim != 12 || !custom {
		t.Fatalf("env override limit = (%d, %v), want (12, true)", lim, custom)
	}

	// Settings.MaxWorkersPerNode beats env and may exceed the automatic limit.
	sp.st.Settings.MaxWorkersPerNode = 100
	lim, custom = sp.machineWorkerLimitLocked(remote32, 0)
	if lim != 100 || !custom {
		t.Fatalf("global setting limit = (%d, %v), want (100, true)", lim, custom)
	}

	// Per-machine override beats global setting (and "hub" alias works for local hub).
	sp.st.Settings.MachineMaxWorkers = map[string]int{"worker-box": 6, "hub": 4}
	lim, custom = sp.machineWorkerLimitLocked(remote32, 0)
	if lim != 6 || !custom {
		t.Fatalf("per-machine override = (%d, %v), want (6, true)", lim, custom)
	}
	lim, custom = sp.machineWorkerLimitLocked(localHub, 0)
	if lim != 4 || !custom {
		t.Fatalf("hub alias override = (%d, %v), want (4, true)", lim, custom)
	}
	sp.mu.Unlock()
}

func TestConcurrencyLimitRejectsSpawnWithHintsAnd429(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	sp.s.herdr.local.Cores = 32

	// Attach a second online machine with spare capacity.
	spare := &Machine{ID: "spare-node", Name: "spare-node", Cores: 16, Online: true, conn: &herdrConn{dial: newFakeHerdr(t).dial}}
	sp.s.herdr.attach(spare)

	sp.mu.Lock()
	sp.st.Settings.MachineMaxWorkers = map[string]int{"hub": 2}
	sp.st.Workers["w-old"] = &Worker{
		Name: "w-old", Kind: "claude", Thread: mainThread, Status: "idle",
		CreatedAt: now.Add(-40 * time.Minute),
	}
	sp.st.Workers["w-busy"] = &Worker{
		Name: "w-busy", Kind: "claude", Thread: mainThread, Status: "working",
		CreatedAt: now.Add(-5 * time.Minute),
	}
	// Ended worker must not consume concurrency slot.
	sp.st.Workers["w-ended"] = &Worker{
		Name: "w-ended", Kind: "claude", Thread: mainThread, Status: "done",
		Ended: true, CreatedAt: now.Add(-2 * time.Hour),
	}
	sp.mu.Unlock()

	_, _, err := sp.Spawn(SpawnSpec{
		Name: "w-third", Kind: "claude", Cwd: sp.s.home, Task: "test overflow", By: "collie",
	})
	if err == nil {
		t.Fatal("expected concurrency limit error, got nil")
	}
	var le *workerLaunchError
	if !errors.As(err, &le) || le.Category != "capacity" {
		t.Fatalf("category = %v, want capacity (err=%v)", le, err)
	}
	msg := err.Error()
	for _, want := range []string{"2/2", "w-old", "spare-node: 0/32"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q missing %q", msg, want)
		}
	}

	// HTTP API maps worker-limit capacity errors to 429 Too Many Requests.
	req := httptest.NewRequest(http.MethodPost, "/api/super/spawn", strings.NewReader(
		`{"name":"w-http","kind":"claude","cwd":"`+sp.s.home+`","task":"overflow","by":"collie"}`,
	))
	rec := httptest.NewRecorder()
	sp.s.superSpawn(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("HTTP status = %d, want 429: %s", rec.Code, rec.Body.String())
	}

	// List output shows workers=2/2 and guard status.
	sp.resGuard.mu.Lock()
	st := sp.resGuard.entryLocked("")
	st.valid = true
	st.fetchedAt = now
	st.sample = HostResourceSample{
		TotalBytes:     64 * guardGiB,
		AvailableBytes: 40 * guardGiB,
		Load1:          2.5,
		HasLoad:        true,
		Cores:          32,
	}
	sp.resGuard.mu.Unlock()

	listOut := sp.List()
	for _, want := range []string{"workers=2/2", "guard=ok", "load=2.50/32"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("List() missing %q:\n%s", want, listOut)
		}
	}
}

func TestResourceGuardWatermarksAndHysteresis(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	total := 64 * guardGiB

	// 1. Threshold calculation check on 64 GiB host:
	// WarnEnter = max(15%=9.6GiB, 4GiB) = 9.6GiB, CritEnter = max(8%=5.12GiB, 2GiB) = 5.12GiB.
	th, ok := calcMemThresholds(total, "")
	if !ok {
		t.Fatal("calcMemThresholds failed")
	}
	if th.WarnEnter != pctBytes(total, 15.0) || th.CritEnter != pctBytes(total, 8.0) {
		t.Fatalf("unexpected 64G thresholds: %+v", th)
	}
	if th.WarnExit <= th.WarnEnter || th.CritExit <= th.CritEnter || th.CritExit > th.WarnEnter {
		t.Fatalf("invalid hysteresis bands: %+v", th)
	}

	// Small host (16 GiB): Warn floor = 2 GiB (15% = 2.4 GiB > 2 GiB).
	th16, ok := calcMemThresholds(16*guardGiB, "")
	if !ok || th16.WarnEnter < 2*guardGiB || th16.CritEnter >= th16.WarnEnter {
		t.Fatalf("unexpected 16G thresholds: %+v", th16)
	}

	// 2. State machine: 2-sample confirmation, hysteresis, Normal->Warn->Crit shortcut, load trigger, stale fail-open.
	var st machineResourceState
	mkSample := func(availGiB float64, load1 float64, psiFull float64) HostResourceSample {
		return HostResourceSample{
			TotalBytes:     total,
			AvailableBytes: uint64(availGiB * float64(guardGiB)),
			Load1:          load1,
			HasLoad:        true,
			Cores:          32,
			PSIFullAvg10:   psiFull,
		}
	}

	// Single warning sample does NOT flip yet (needs 2 consecutive samples).
	_, lvl, changed := st.recordSample(mkSample(8.0, 2.0, 0), now, "", guardStaleTTL)
	if lvl != guardLevelNormal || changed {
		t.Fatalf("first warn sample flipped early: lvl=%v changed=%v", lvl, changed)
	}
	// Second warning sample confirms Warning.
	prev, lvl, changed := st.recordSample(mkSample(8.0, 2.0, 0), now.Add(15*time.Second), "", guardStaleTTL)
	if prev != guardLevelNormal || lvl != guardLevelWarning || !changed {
		t.Fatalf("second warn sample: prev=%v lvl=%v changed=%v", prev, lvl, changed)
	}

	// Hysteresis: 17% free (10.9 GiB) is above WarnEnter (9.6 GiB) but below WarnExit (19%=12.16 GiB) -> stays Warning!
	for i := 0; i < 3; i++ {
		_, lvl, changed = st.recordSample(mkSample(10.9, 2.0, 0), now.Add(time.Duration(30+15*i)*time.Second), "", guardStaleTTL)
		if lvl != guardLevelWarning || changed {
			t.Fatalf("hysteresis failed at 10.9GiB: lvl=%v changed=%v", lvl, changed)
		}
	}

	// PSI full >= 15 triggers Critical after 2 samples even if memory free is 10.9 GiB.
	_, lvl, _ = st.recordSample(mkSample(10.9, 2.0, 18.0), now.Add(90*time.Second), "", guardStaleTTL)
	if lvl != guardLevelWarning {
		t.Fatalf("first PSI crit sample should stay warning, got %v", lvl)
	}
	prev, lvl, changed = st.recordSample(mkSample(10.9, 2.0, 18.0), now.Add(105*time.Second), "", guardStaleTTL)
	if prev != guardLevelWarning || lvl != guardLevelCritical || !changed {
		t.Fatalf("second PSI crit sample: prev=%v lvl=%v changed=%v", prev, lvl, changed)
	}

	// Recovery to Normal requires 2 samples above WarnExit & PSI < 10.
	_, lvl, _ = st.recordSample(mkSample(20.0, 2.0, 1.0), now.Add(120*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical {
		t.Fatalf("first normal sample should still be critical, got %v", lvl)
	}
	_, lvl, changed = st.recordSample(mkSample(20.0, 2.0, 1.0), now.Add(135*time.Second), "", guardStaleTTL)
	if lvl != guardLevelNormal || !changed {
		t.Fatalf("second normal sample: lvl=%v changed=%v", lvl, changed)
	}

	// Normal -> Warn(1) -> Crit(2) shortcut immediately promotes to Warning while keeping Critical pending.
	_, lvl, changed = st.recordSample(mkSample(8.0, 2.0, 0), now.Add(150*time.Second), "", guardStaleTTL)
	if lvl != guardLevelNormal || changed {
		t.Fatalf("expected pending warn, got %v/%v", lvl, changed)
	}
	_, lvl, changed = st.recordSample(mkSample(3.0, 2.0, 0), now.Add(165*time.Second), "", guardStaleTTL)
	if lvl != guardLevelWarning || !changed {
		t.Fatalf("expected immediate promotion to warning on escalation, got %v/%v", lvl, changed)
	}
	_, lvl, changed = st.recordSample(mkSample(3.0, 2.0, 0), now.Add(180*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical || !changed {
		t.Fatalf("expected critical on next sample, got %v/%v", lvl, changed)
	}

	// Stale failure resets to Normal (fail-open).
	st.recordSampleFailure(now.Add(180*time.Second+guardStaleTTL+time.Second), guardStaleTTL)
	if st.valid || st.level != guardLevelNormal {
		t.Fatalf("stale failure did not fail-open: valid=%v level=%v", st.valid, st.level)
	}

	// Load-only trigger: 32 cores -> Warn > 48 (exit < 32), Crit > 96 (exit < 64).
	_, lvl, _ = st.recordSample(mkSample(40.0, 100.0, 0), now.Add(300*time.Second), "", guardStaleTTL)
	_, lvl, changed = st.recordSample(mkSample(40.0, 100.0, 0), now.Add(315*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical || !changed {
		t.Fatalf("load crit failed: lvl=%v changed=%v", lvl, changed)
	}
	// Load drops to 70 (>= 2.0*32=64) -> stays Critical due to hysteresis.
	_, lvl, _ = st.recordSample(mkSample(40.0, 70.0, 0), now.Add(330*time.Second), "", guardStaleTTL)
	_, lvl, _ = st.recordSample(mkSample(40.0, 70.0, 0), now.Add(345*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical {
		t.Fatalf("load crit hysteresis failed at 70/32C: lvl=%v", lvl)
	}
}

func TestResourceGuardCriticalCircuitBreakerAndPushAlert(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	ps := withPush(t, sp)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// Seed Critical state on hub.
	sample := HostResourceSample{
		TotalBytes:     64 * guardGiB,
		AvailableBytes: 3 * guardGiB,
		Load1:          12.0,
		HasLoad:        true,
		Cores:          32,
	}
	sp.resGuard.readHostFn = func() (HostResourceSample, bool) { return sample, true }
	sp.resGuard.mu.Lock()
	st := sp.resGuard.entryLocked("")
	st.recordSample(sample, now.Add(-15*time.Second), "", guardStaleTTL)
	st.recordSample(sample, now, "", guardStaleTTL)
	st.alertVisible = true
	sp.resGuard.mu.Unlock()

	// Spawn is circuit-broken with 503 Service Unavailable.
	req := httptest.NewRequest(http.MethodPost, "/api/super/spawn", strings.NewReader(
		`{"name":"w-blocked","kind":"claude","cwd":"`+sp.s.home+`","task":"blocked","by":"collie"}`,
	))
	rec := httptest.NewRecorder()
	sp.s.superSpawn(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("HTTP status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "resource critical") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}

	// Verify resource alert pushes through Web Push and deep-links to the
	// activity log alert view (resource alerts no longer create chat entries).
	sp.resourceAlertBecameVisible(
		"节点资源预警：hub\n可用内存 3.0 GiB / 64.0 GiB",
		"guard:hub", false,
	)
	sp.sendNotifications()
	pushes := ps.waitPush(1)
	if !strings.Contains(pushes[0].Body, "节点资源预警") || pushes[0].Hash != "#/auto/events/logs?cat=alert" {
		t.Fatalf("unexpected push payload: %+v", pushes[0])
	}

	// Stale sample fails open (allows spawn to proceed past resource guard).
	sp.nowFn = func() time.Time { return now.Add(guardStaleTTL + 5*time.Second) }
	if err := sp.checkMachineResourcesForSpawn(&Machine{ID: "", Name: "hub", Local: true}); err != nil {
		t.Fatalf("stale resource guard did not fail-open: %v", err)
	}
}

func TestResourceGuardHighRSSAlertsWithoutClosingDraftWorker(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	// 8 GiB total, 6 GiB available (host healthy), working worker with uncommitted draft and NO Session.
	pane := fh.add("ws-draft", "w-draft", "w-draft", "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].status = "working"
	fh.panes[pane].shellPID = 4242
	fh.panes[pane].screen = "❯ uncommitted user draft here"
	fh.mu.Unlock()

	sp.mu.Lock()
	sp.st.Workers["w-draft"] = &Worker{
		Name: "w-draft", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "working", CreatedBy: "collie", Session: "",
		PaneID: pane, WorkspaceID: "ws-draft", CreatedAt: now.Add(-10 * time.Minute),
	}
	sp.mu.Unlock()

	sp.resGuard.readHostFn = func() (HostResourceSample, bool) {
		return HostResourceSample{
			TotalBytes:     8 * guardGiB,
			AvailableBytes: 6 * guardGiB,
			Load1:          1.0,
			HasLoad:        true,
			Cores:          8,
		}, true
	}
	sp.resGuard.readTreeRSSFn = func(pids []int) map[int]uint64 {
		return map[int]uint64{4242: 6 * guardGiB}
	}
	sp.resGuard.rssNormalInt = -1
	sp.resGuard.goosOverride = "darwin" // isolate from local /proc

	m := Machine{ID: "", Name: "hub", Local: true, Online: true, Cores: 8}
	// Run 3 consecutive guard cycles with 6 GiB RSS (> 50% of 8 GiB).
	for i := 0; i < 3; i++ {
		sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now.Add(time.Duration(i)*20*time.Second))
	}

	// Worker pane MUST remain alive and active (no forced kill!), while human alert was emitted.
	fh.mu.Lock()
	alive := fh.panes[pane] != nil
	fh.mu.Unlock()
	if !alive {
		t.Fatal("P0 regression: healthy host closed working draft worker pane on high RSS")
	}
	sp.mu.Lock()
	w := sp.st.Workers["w-draft"]
	if w.Ended || w.Stopped || w.PaneID != pane {
		t.Fatalf("worker state unexpectedly modified: %+v", w)
	}
	entries, triggers := len(sp.st.Entries), len(sp.st.Triggers)
	sp.mu.Unlock()
	if entries != 0 || triggers != 0 {
		t.Fatalf("RSS alert must stay log-only, entries=%d triggers=%d", entries, triggers)
	}
	if !activityContains(t, sp.db, "内存占用过高") {
		t.Fatalf("expected soft RSS activity log, got: %v", activityRows(t, sp.db))
	}
}

func TestConcurrencyLimitPrecheckAvoidsDirectoryCreation(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	sp.st.Settings.MachineMaxWorkers = map[string]int{"hub": 1}
	sp.st.Workers["w1"] = &Worker{
		Name: "w1", Kind: "claude", Thread: mainThread, Status: "working", CreatedAt: now,
	}
	sp.mu.Unlock()

	newDir := filepath.Join(sp.s.home, "must-not-be-created-when-full")
	_, _, err := sp.Spawn(SpawnSpec{
		Name: "w2", Kind: "claude", Cwd: newDir, Task: "overflow", By: "collie",
	})
	if err == nil {
		t.Fatal("expected capacity rejection")
	}
	if _, statErr := os.Stat(newDir); !os.IsNotExist(statErr) {
		t.Fatalf("P1 regression: directory %s was created despite capacity rejection (statErr=%v)", newDir, statErr)
	}
}

func TestResourceGuardIndependentMemAndLoadConfirmation(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var st machineResourceState
	mk := func(availGiB float64, load1 float64) HostResourceSample {
		return HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: uint64(availGiB * float64(guardGiB)),
			Load1:          load1,
			HasLoad:        true,
			Cores:          8,
		}
	}
	// Two 8 GiB samples confirm memory Warning.
	st.recordSample(mk(8, 2), now, "", guardStaleTTL)
	_, lvl, _ := st.recordSample(mk(8, 2), now.Add(15*time.Second), "", guardStaleTTL)
	if lvl != guardLevelWarning {
		t.Fatalf("expected mem warning, got %v", lvl)
	}
	// Memory recovers to 32 GiB; load1 spikes once to 13 (>1.5*8=12) then drops to 10 (<12, inside exit hysteresis 8..12).
	// Load never had 2 consecutive >12 samples, so it must NOT confirm load Warning, and overall level must recover to Normal!
	st.recordSample(mk(32, 13), now.Add(30*time.Second), "", guardStaleTTL)
	_, lvl, _ = st.recordSample(mk(32, 10), now.Add(45*time.Second), "", guardStaleTTL)
	if lvl != guardLevelNormal {
		t.Fatalf("P1 regression: single load spike latched warning after mem recovery: level=%v memDim=%+v loadDim=%+v",
			lvl, st.memDim, st.loadDim)
	}
}

func TestResourceGuardDuplicateSampleDoesNotDoubleConfirm(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var st machineResourceState
	sampledAt := now.Add(-5 * time.Second)
	dup := HostResourceSample{
		TotalBytes:     64 * guardGiB,
		AvailableBytes: 2 * guardGiB,
		Cores:          16,
		SampledAt:      sampledAt,
		SampleAgeMs:    (5 * time.Second).Milliseconds(),
	}
	// Feeding the same cached snapshot 15s apart must NOT satisfy 2-sample confirmation.
	_, lvl, changed := st.recordSample(dup, now, "", guardStaleTTL)
	if lvl != guardLevelNormal || changed {
		t.Fatalf("first sample flipped early: lvl=%v changed=%v", lvl, changed)
	}
	_, lvl, changed = st.recordSample(dup, now.Add(15*time.Second), "", guardStaleTTL)
	if lvl != guardLevelNormal || changed {
		t.Fatalf("P1 regression: duplicate cached sample confirmed critical: lvl=%v changed=%v", lvl, changed)
	}
	if !st.fetchedAt.Equal(sampledAt) {
		t.Fatalf("fetchedAt = %v, want real sample timestamp %v", st.fetchedAt, sampledAt)
	}
	// A genuinely newer sample DOES confirm Critical.
	fresh := dup
	fresh.SampledAt = now.Add(20 * time.Second)
	fresh.SampleAgeMs = (5 * time.Second).Milliseconds()
	_, lvl, changed = st.recordSample(fresh, now.Add(25*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical || !changed {
		t.Fatalf("fresh second sample should confirm critical: lvl=%v changed=%v", lvl, changed)
	}
}
