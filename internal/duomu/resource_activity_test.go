package duomu

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

type guardDriver struct {
	sp     *Super
	m      Machine
	cur    time.Time
	sample HostResourceSample
	ok     bool
}

func newGuardDriver(t *testing.T, now time.Time) *guardDriver {
	t.Helper()
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	d := &guardDriver{
		sp: sp, m: Machine{ID: "", Name: "hub", Local: true, Online: true, Cores: 16},
		cur: now, ok: true,
		sample: HostResourceSample{TotalBytes: 64 * guardGiB, AvailableBytes: 40 * guardGiB, Cores: 16},
	}
	sp.nowFn = func() time.Time { return d.cur }
	sp.resGuard.readHostFn = func() (HostResourceSample, bool) { return d.sample, d.ok }
	return d
}

func (d *guardDriver) run(at time.Time) {
	d.cur = at
	d.sample.SampledAt = at
	d.sample.SampleAgeMs = 0
	d.sp.runMachineResourceGuard(context.Background(), d.m, nil, map[string]bool{"": true}, at)
}

func memSample(availGiB float64) HostResourceSample {
	return HostResourceSample{
		TotalBytes: 64 * guardGiB, AvailableBytes: uint64(availGiB * float64(guardGiB)),
		Cores: 16, HasLoad: true, Load1: 2,
	}
}

func activityKindSet(t *testing.T, sp *Super) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, r := range activityRows(t, sp.db) {
		out[r.Kind]++
	}
	return out
}

// The full normal -> warning -> critical -> normal cycle must only write
// activity logs: no main-chat entries and no Router triggers. The spawn
// circuit breaker trips immediately on confirmed critical, independent of the
// 90s status-bar surface delay.
func TestResourceGuardCycleLogsOnlyAndBreakerImmediate(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	d := newGuardDriver(t, base)
	sp := d.sp

	// Two fresh normal samples stay quiet.
	d.sample = memSample(40)
	d.run(base)
	d.run(base.Add(15 * time.Second))
	if kinds := activityKindSet(t, sp); len(kinds) != 0 {
		t.Fatalf("normal samples must not log, got %v", kinds)
	}

	// Two warning samples confirm warning and log res_warn.
	d.sample = memSample(8)
	d.run(base.Add(30 * time.Second))
	d.run(base.Add(45 * time.Second))
	if kinds := activityKindSet(t, sp); kinds["res_warn"] != 1 {
		t.Fatalf("after warning kinds=%v, want res_warn=1", kinds)
	}

	// Critical needs its own confirmation after the warning escalation.
	d.sample = memSample(2)
	d.run(base.Add(60 * time.Second))
	d.run(base.Add(75 * time.Second))
	kinds := activityKindSet(t, sp)
	if kinds["res_crit"] != 1 {
		t.Fatalf("after critical kinds=%v, want res_crit=1", kinds)
	}

	// Breaker is immediate once critical is confirmed, even though the 90s
	// surface delay has not elapsed.
	if err := sp.checkMachineResourcesForSpawn(&Machine{ID: "", Name: "hub", Local: true}); err == nil {
		t.Fatal("critical state must refuse spawn immediately")
	} else if spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("spawn status = %d, want 503: %v", spawnErrorStatus(err), err)
	}

	// Stay critical through poll cadence; no duplicate alert logs within cooldown.
	for i := 1; i <= 5; i++ {
		d.run(base.Add(time.Duration(75+15*i) * time.Second)) // t=90..150
	}
	kinds = activityKindSet(t, sp)
	if kinds["res_crit"] != 1 || kinds["res_warn"] != 1 {
		t.Fatalf("cooldown must not duplicate logs: %v", kinds)
	}

	// Two fresh normal samples recover and write exactly one res_ok.
	d.sample = memSample(40)
	d.run(base.Add(165 * time.Second))
	d.run(base.Add(180 * time.Second))
	kinds = activityKindSet(t, sp)
	if kinds["res_ok"] != 1 {
		t.Fatalf("recovery kinds=%v, want res_ok=1", kinds)
	}

	// Recovery clears the active alert view and the breaker.
	if views := sp.resourceAlertViews(d.cur); len(views) != 0 {
		t.Fatalf("alert views after recovery = %+v, want empty", views)
	}
	if err := sp.checkMachineResourcesForSpawn(&Machine{ID: "", Name: "hub", Local: true}); err != nil {
		t.Fatalf("fresh normal recovery must reopen spawn: %v", err)
	}

	// The old main-chat/Router side effects are gone.
	sp.mu.Lock()
	entries, triggers := len(sp.st.Entries), len(sp.st.Triggers)
	sp.mu.Unlock()
	if entries != 0 || triggers != 0 {
		t.Fatalf("guard cycle created entries=%d triggers=%d, want 0/0", entries, triggers)
	}

	// res_ok summary reports the fresh healthy reading and recovery action.
	rows := activityRows(t, sp.db)
	var okRow *ActivityLog
	for i := range rows {
		if rows[i].Kind == "res_ok" {
			okRow = &rows[i]
		}
	}
	if okRow == nil || !strings.Contains(okRow.Summary, "资源恢复正常") || !strings.Contains(okRow.Summary, "已恢复新派活") {
		t.Fatalf("res_ok row wrong: %+v", okRow)
	}
}

// The critical status bar appears only after a wall-clock 90s surface delay;
// with 15s guard polling the actual surface lands at the first poll >= 90s.
// The push fires exactly once for the first visibility.
func TestResourceGuardCriticalSurface90sAndSinglePush(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	d := newGuardDriver(t, base)
	sp := d.sp
	ps := withPush(t, sp)

	d.sample = memSample(2)
	d.run(base)
	d.run(base.Add(15 * time.Second)) // critical confirmed at t=15
	if views := sp.resourceAlertViews(d.cur); len(views) != 0 {
		t.Fatalf("critical before 90s must not surface: %+v", views)
	}

	// Polls at 30..90s: at t=90 the elapsed since criticalSince(t=15) is 75s.
	for _, sec := range []int{30, 45, 60, 75, 90} {
		d.run(base.Add(time.Duration(sec) * time.Second))
		if len(sp.resourceAlertViews(d.cur)) != 0 {
			t.Fatalf("surfaced too early at t=%ds (criticalSince=15s)", sec)
		}
	}
	// t=105 -> 90s elapsed -> surface.
	d.run(base.Add(105 * time.Second))
	views := sp.resourceAlertViews(d.cur)
	if len(views) != 1 || views[0].Severity != "danger" || views[0].Machine != "hub" {
		t.Fatalf("surface view wrong at t=105: %+v", views)
	}

	sp.sendNotificationsNow()
	pushes := ps.waitPush(1)
	if !strings.Contains(pushes[0].Body, "资源危险") || pushes[0].Hash != "#/auto/events/logs?cat=alert" {
		t.Fatalf("alert push payload wrong: %+v", pushes[0])
	}

	// Further critical polls must not surface or push a second time.
	for _, sec := range []int{120, 135, 150} {
		d.run(base.Add(time.Duration(sec) * time.Second))
	}
	sp.mu.Lock()
	buf := len(sp.notifyBuf)
	sp.mu.Unlock()
	if buf != 0 {
		t.Fatalf("already-visible alert must not queue another notice, buf=%d", buf)
	}
	if extra := ps.take(); len(extra) != 0 {
		t.Fatalf("second visibility produced extra pushes: %+v", extra)
	}
}

func TestResourceAlertExpiresWithStaleSample(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	d := newGuardDriver(t, base)
	sp := d.sp
	d.sample = memSample(2)
	d.run(base)
	d.run(base.Add(15 * time.Second))
	for _, sec := range []int{30, 45, 60, 75, 90} {
		d.run(base.Add(time.Duration(sec) * time.Second))
	}
	d.run(base.Add(105 * time.Second))
	if views := sp.resourceAlertViews(d.cur); len(views) != 1 {
		t.Fatalf("confirmed critical should be visible before expiry: %+v", views)
	}
	if sp.expireResourceAlerts(base.Add(159 * time.Second)) {
		t.Fatal("sample within stale TTL must stay active")
	}
	if views := sp.resourceAlertViews(base.Add(159 * time.Second)); len(views) != 1 {
		t.Fatalf("fresh critical view disappeared too early: %+v", views)
	}

	staleAt := base.Add(166 * time.Second)
	if views := sp.resourceAlertViews(staleAt); len(views) != 0 {
		t.Fatalf("stale critical sample must not claim active spawn blocking: %+v", views)
	}
	if !sp.expireResourceAlerts(staleAt) {
		t.Fatal("visible stale alert must expire proactively")
	}
	sp.resGuard.mu.Lock()
	valid := sp.resGuard.machines[""].valid
	sp.resGuard.mu.Unlock()
	if valid {
		t.Fatal("expired alert must invalidate its sample")
	}
	if sp.expireResourceAlerts(staleAt) {
		t.Fatal("expiry notification must be idempotent")
	}
}

// Stale expiry must not be reported as a recovery, and re-entering critical
// after an expiry must not manufacture a fake recovery/new-incident pair. The
// breaker still fails open on stale data (covered elsewhere) and re-trips on
// two fresh critical samples.
func TestResourceGuardStaleExpiryDoesNotFakeRecovery(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	t.Run("fetch failure beyond TTL then critical reentry", func(t *testing.T) {
		d := newGuardDriver(t, base)
		sp := d.sp
		d.sample = memSample(2)
		d.run(base)
		d.run(base.Add(15 * time.Second)) // critical confirmed
		sp.resGuard.mu.Lock()
		originalIncident := sp.resGuard.machines[""].incidentID
		sp.resGuard.mu.Unlock()
		if originalIncident == "" {
			t.Fatal("expected an incident id after confirmed critical")
		}

		// Fetch fails long enough for the state to expire/fail-open.
		d.ok = false
		d.run(base.Add(200 * time.Second))
		if err := sp.checkMachineResourcesForSpawn(&d.m); err != nil {
			t.Fatalf("expired/failed state must fail open: %v", err)
		}

		// Fresh critical data returns; the first post-expiry sample is only
		// pending confirmation and must NOT be logged as a normal recovery.
		d.ok = true
		d.sample = memSample(2)
		d.run(base.Add(215 * time.Second))
		if kinds := activityKindSet(t, sp); kinds["res_ok"] != 0 {
			t.Errorf("stale expiry + pending reentry faked a recovery: %v", kinds)
		}

		// Second fresh critical sample re-confirms and trips the breaker again.
		d.run(base.Add(230 * time.Second))
		if err := sp.checkMachineResourcesForSpawn(&d.m); err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
			t.Fatalf("re-confirmed critical must trip breaker, got %v", err)
		}
		kinds := activityKindSet(t, sp)
		if kinds["res_ok"] != 0 {
			t.Errorf("no genuine normal recovery happened, yet res_ok was logged: %v", kinds)
		}
		// A stale gap is not a recovery, so the same incident must survive
		// re-entry rather than being closed and recreated.
		sp.resGuard.mu.Lock()
		reentryIncident := sp.resGuard.machines[""].incidentID
		sp.resGuard.mu.Unlock()
		if reentryIncident != originalIncident {
			t.Fatalf("stale expiry/reentry created a new incident %q (original %q)", reentryIncident, originalIncident)
		}
	})

	t.Run("stale-age sample after gap", func(t *testing.T) {
		d := newGuardDriver(t, base)
		sp := d.sp
		d.sample = memSample(2)
		d.run(base)
		d.run(base.Add(15 * time.Second))

		// A successful fetch whose sample age exceeds the stale TTL is expired.
		// Call the guard directly: d.run would rewrite the sample timestamps.
		d.sample = HostResourceSample{
			TotalBytes: 64 * guardGiB, AvailableBytes: 2 * guardGiB, Cores: 16,
			SampledAt: base.Add(80 * time.Second), SampleAgeMs: 120_000,
		}
		d.cur = base.Add(200 * time.Second)
		sp.runMachineResourceGuard(context.Background(), d.m, nil, map[string]bool{"": true}, d.cur)
		if kinds := activityKindSet(t, sp); kinds["res_ok"] != 0 {
			t.Fatalf("stale-age sample must not write res_ok: %v", kinds)
		}
	})
}

// Worker RSS breaches are log-only: an activity row is written (cooldown
// folded), but no chat entry or Router trigger is created and the worker is
// never killed.
func TestWorkerRSSAlertIsLogOnly(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	pane := fh.add("ws-rss", "w-rss", "w-rss", "claude", sp.s.home)
	fh.mu.Lock()
	fh.panes[pane].status = "working"
	fh.panes[pane].shellPID = 4242
	fh.mu.Unlock()
	sp.mu.Lock()
	sp.st.Workers["w-rss"] = &Worker{
		Name: "w-rss", Kind: "claude", Thread: mainThread, Cwd: sp.s.home,
		Status: "working", PaneID: pane, WorkspaceID: "ws-rss", CreatedAt: now.Add(-10 * time.Minute),
	}
	sp.mu.Unlock()

	sp.resGuard.readHostFn = func() (HostResourceSample, bool) {
		return HostResourceSample{TotalBytes: 8 * guardGiB, AvailableBytes: 6 * guardGiB, Cores: 8}, true
	}
	sp.resGuard.readTreeRSSFn = func([]int) map[int]uint64 { return map[int]uint64{4242: 6 * guardGiB} }
	sp.resGuard.rssNormalInt = -1
	sp.resGuard.goosOverride = "darwin"

	m := Machine{ID: "", Name: "hub", Local: true, Online: true, Cores: 8}
	for i := range 3 {
		sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now.Add(time.Duration(i)*20*time.Second))
	}

	rows := activityRows(t, sp.db)
	var rss int
	for _, r := range rows {
		if r.Kind == "worker_rss" {
			rss++
			if !strings.Contains(r.Summary, "w-rss") || !strings.Contains(r.Summary, "内存占用过高") {
				t.Fatalf("rss summary wrong: %q", r.Summary)
			}
		}
	}
	if rss != 1 {
		t.Fatalf("worker_rss rows = %d, want 1 (cooldown), all=%v", rss, activityKindSet(t, sp))
	}
	sp.mu.Lock()
	entries, triggers := len(sp.st.Entries), len(sp.st.Triggers)
	w := sp.st.Workers["w-rss"]
	ended := w.Ended || w.Stopped
	sp.mu.Unlock()
	if entries != 0 || triggers != 0 {
		t.Fatalf("RSS alert must stay log-only: entries=%d triggers=%d", entries, triggers)
	}
	if ended {
		t.Fatal("RSS alert must not stop the worker")
	}
	fh.mu.Lock()
	alive := fh.panes[pane] != nil
	fh.mu.Unlock()
	if !alive {
		t.Fatal("RSS alert must not close the pane")
	}
}
