package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResourceGuardRemoteClockSkewDoesNotExpireFreshSample(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	hubNow := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return hubNow }

	// Remote node clock lags Hub by 90s (> 60s staleTTL); each fresh sample is 4s old on the node.
	var mu sync.Mutex
	curSample := HostResourceSample{
		TotalBytes:     64 * guardGiB,
		AvailableBytes: 1 * guardGiB,
		Cores:          16,
		SampledAt:      hubNow.Add(-94 * time.Second),
		SampleAgeMs:    4000,
	}
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := curSample
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(nodeResourcesResponse{HostResourceSample: s})
	}))
	defer remoteAPI.Close()

	node := &Machine{
		ID: "skew-node", Name: "skew-node", OS: "linux/amd64", Cores: 16, Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	// Poll 1: fresh danger sample on 90s-slow node must stay valid (not expired) and pending confirmation.
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"skew-node": true}, hubNow)
	snap := sp.machineCapacitySnapshot([]Machine{*node})["skew-node"]
	if !snap.SampleValid || snap.GuardLevel != "ok" {
		t.Fatalf("after poll 1: sample_valid=%v guard=%s, want true/ok", snap.SampleValid, snap.GuardLevel)
	}

	// Poll 2 (10s later) with identical SampledAt: must dedup and NOT double-confirm or extend fetchedAt.
	hubNow = hubNow.Add(10 * time.Second)
	mu.Lock()
	curSample.SampleAgeMs = 14000
	mu.Unlock()
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"skew-node": true}, hubNow)
	snap = sp.machineCapacitySnapshot([]Machine{*node})["skew-node"]
	if !snap.SampleValid || snap.GuardLevel != "ok" {
		t.Fatalf("duplicate sample on skewed node should not confirm: sample_valid=%v guard=%s", snap.SampleValid, snap.GuardLevel)
	}

	// Poll 3 (15s after poll 1) with newer node SampledAt: must confirm Critical and trip 503 breaker.
	hubNow = hubNow.Add(5 * time.Second)
	mu.Lock()
	curSample.SampledAt = curSample.SampledAt.Add(15 * time.Second)
	curSample.SampleAgeMs = 4000
	mu.Unlock()
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"skew-node": true}, hubNow)

	snap = sp.machineCapacitySnapshot([]Machine{*node})["skew-node"]
	if !snap.SampleValid || snap.GuardLevel != "critical" {
		t.Fatalf("after 2nd fresh sample on skewed node: sample_valid=%v guard=%s, want true/critical", snap.SampleValid, snap.GuardLevel)
	}
	err := sp.checkMachineResourcesForSpawn(node)
	if err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("spawn check on skewed critical node = (%v, status=%d), want 503", err, spawnErrorStatus(err))
	}

	// Verify node-side readHostResourcesAt computes SampleAgeMs from sysmon sample age.
	sm := &sysMonitor{
		sysinfo: sysInfo{Cores: 16},
		ring: []sysSample{{
			T:        time.Now().Add(-7 * time.Second).Unix(),
			MemTotal: 64 * guardGiB,
			MemUsed:  63 * guardGiB,
		}},
	}
	got, ok := readHostResourcesAt("linux", defaultProcRoot, 16, sm)
	if !ok {
		t.Fatal("readHostResourcesAt with fresh sysmon sample failed")
	}
	if got.SampleAgeMs < 5000 || got.SampleAgeMs > 12000 {
		t.Fatalf("SampleAgeMs = %d, want roughly 7000ms", got.SampleAgeMs)
	}
}

func TestResourceGuardOfflineGapResetsStaleConfirmation(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }

	critSample := func(at time.Time) HostResourceSample {
		return HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: 1 * guardGiB,
			Cores:          16,
			SampledAt:      at,
			SampleAgeMs:    2000,
		}
	}

	// 1. Record 1 danger sample before going offline.
	sp.resGuard.mu.Lock()
	st := sp.resGuard.entryLocked("offline-node")
	_, lvl, changed := st.recordSample(critSample(now), now, "", guardStaleTTL)
	sp.resGuard.mu.Unlock()
	if lvl != guardLevelNormal || changed {
		t.Fatalf("first sample before offline: lvl=%v changed=%v", lvl, changed)
	}

	// 2. Simulate 120s offline gap (no sampling, no failure callback), then reconnect with 1 danger sample.
	now = now.Add(120 * time.Second)
	sp.resGuard.mu.Lock()
	_, lvl, changed = st.recordSample(critSample(now), now, "", guardStaleTTL)
	sp.resGuard.mu.Unlock()
	if lvl != guardLevelNormal || changed {
		t.Fatalf("P1 regression: first sample after 120s offline gap inherited stale streak: lvl=%v changed=%v", lvl, changed)
	}
	node := &Machine{ID: "offline-node", Name: "offline-node", Online: true}
	if err := sp.checkMachineResourcesForSpawn(node); err != nil {
		t.Fatalf("first sample after offline gap must not trip 503: %v", err)
	}

	// 3. A second consecutive fresh danger sample after reconnect DOES confirm Critical and trip 503.
	now = now.Add(15 * time.Second)
	sp.resGuard.mu.Lock()
	_, lvl, changed = st.recordSample(critSample(now), now, "", guardStaleTTL)
	sp.resGuard.mu.Unlock()
	if lvl != guardLevelCritical || !changed {
		t.Fatalf("second fresh sample after reconnect: lvl=%v changed=%v, want critical/true", lvl, changed)
	}
	if err := sp.checkMachineResourcesForSpawn(node); err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("second fresh sample after reconnect should trip 503, got err=%v", err)
	}

	// 4. Another 120s offline gap after confirmed Critical also clears stale Critical on reconnect.
	now = now.Add(120 * time.Second)
	sp.resGuard.mu.Lock()
	_, lvl, changed = st.recordSample(critSample(now), now, "", guardStaleTTL)
	sp.resGuard.mu.Unlock()
	if lvl != guardLevelNormal || changed {
		t.Fatalf("first sample after 120s offline from confirmed critical: lvl=%v changed=%v, want ok/false", lvl, changed)
	}
}

// TestResourceGuardEventWordingActivityLogs verifies warning/critical
// transitions are recorded as activity logs with the resource wording and no
// longer enqueue Router triggers or main-chat entries.
func TestResourceGuardEventWordingActivityLogs(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	sp.resGuard.goosOverride = "darwin"

	avail := 8 * guardGiB // Warning on 64 GiB (< 9.6 GiB)
	var seq int
	sp.resGuard.readHostFn = func() (HostResourceSample, bool) {
		seq++
		return HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: avail,
			Cores:          16,
			SampledAt:      now.Add(time.Duration(seq) * time.Second),
		}, true
	}

	m := Machine{ID: "", Name: "hub", Local: true, Online: true, Cores: 16}
	// Two Warning samples produce one res_warn activity log.
	sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now)
	now = now.Add(15 * time.Second)
	sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now)

	// Two Critical samples produce one res_crit activity log.
	avail = 2 * guardGiB
	now = now.Add(15 * time.Second)
	sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now)
	now = now.Add(15 * time.Second)
	sp.runMachineResourceGuard(context.Background(), m, nil, map[string]bool{"": true}, now)

	rows := activityRows(t, sp.db)
	var warnMsg, critMsg string
	var warnN, critN int
	for _, r := range rows {
		switch r.Kind {
		case "res_warn":
			warnN++
			warnMsg = r.Summary
		case "res_crit":
			critN++
			critMsg = r.Summary
		}
	}
	if warnN != 1 || critN != 1 {
		t.Fatalf("activity logs warn=%d crit=%d, want 1/1: %+v", warnN, critN, rows)
	}
	if !strings.Contains(warnMsg, "资源预警") || !strings.Contains(warnMsg, "可用内存") {
		t.Fatalf("warning wording should carry prefix and reading: %q", warnMsg)
	}
	if !strings.Contains(critMsg, "资源危险（已自动暂停新派活）") {
		t.Fatalf("critical wording missing pause prefix: %q", critMsg)
	}

	sp.mu.Lock()
	var resourceTriggers int
	for _, tr := range sp.st.Triggers {
		if tr.Ref == resourceGuardRef {
			resourceTriggers++
		}
	}
	entries := len(sp.st.Entries)
	allTriggers := len(sp.st.Triggers)
	sp.mu.Unlock()
	if resourceTriggers != 0 || allTriggers != 0 || entries != 0 {
		t.Fatalf("guard must not create entries/router triggers: entries=%d triggers=%d resourceRef=%d",
			entries, allTriggers, resourceTriggers)
	}
}

func TestResourceGuardDelayedTickUsesReceiveTimeForFreshness(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	var clockMu sync.Mutex
	hubNow := base
	sp.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return hubNow
	}
	setHubNow := func(at time.Time) {
		clockMu.Lock()
		hubNow = at
		clockMu.Unlock()
	}

	var mu sync.Mutex
	var poll int
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		poll++
		p := poll
		mu.Unlock()
		// Poll 2 is scheduled from tick t=15s, but response arrives at Hub t=40s.
		var recv time.Time
		if p == 1 {
			recv = base
		} else {
			recv = base.Add(40 * time.Second)
			setHubNow(recv)
		}
		// Remote node clock lags Hub by 90s; sample age on node is 4s.
		s := HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: 1 * guardGiB,
			Cores:          16,
			SampledAt:      recv.Add(-94 * time.Second),
			SampleAgeMs:    4000,
		}
		_ = json.NewEncoder(w).Encode(nodeResourcesResponse{HostResourceSample: s})
	}))
	defer remoteAPI.Close()

	node := &Machine{
		ID: "delay-fresh-node", Name: "delay-fresh-node", OS: "linux/amd64", Cores: 16, Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	// Poll 1 at tick=0s, recv=0s.
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"delay-fresh-node": true}, base)

	// Poll 2 at tick=15s, recv=40s (4s old sample -> effective sample time t=36s).
	setHubNow(base.Add(15 * time.Second))
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"delay-fresh-node": true}, base.Add(15*time.Second))

	// Check at t=72s: actual sample age is 72-36=36s <= 60s -> must still be critical & block spawn with 503.
	setHubNow(base.Add(72 * time.Second))
	snap := sp.machineCapacitySnapshot([]Machine{*node})["delay-fresh-node"]
	if !snap.SampleValid || snap.GuardLevel != "critical" {
		t.Fatalf("at t=72s (age 36s): sample_valid=%v guard=%s, want true/critical", snap.SampleValid, snap.GuardLevel)
	}
	if err := sp.checkMachineResourcesForSpawn(node); err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("at t=72s (age 36s): spawn check = (%v, status=%d), want 503", err, spawnErrorStatus(err))
	}

	// Check at t=97s: actual sample age is 97-36=61s > 60s -> must fail-open.
	setHubNow(base.Add(97 * time.Second))
	if err := sp.checkMachineResourcesForSpawn(node); err != nil {
		t.Fatalf("at t=97s (age 61s): expected fail-open nil, got %v", err)
	}
}

func TestResourceGuardDelayedTickExpiresStaleConfirmationAtReceiveTime(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	var clockMu sync.Mutex
	hubNow := base
	sp.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return hubNow
	}
	setHubNow := func(at time.Time) {
		clockMu.Lock()
		hubNow = at
		clockMu.Unlock()
	}

	var mu sync.Mutex
	var poll int
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		poll++
		p := poll
		mu.Unlock()
		var recv time.Time
		switch p {
		case 1:
			recv = base
		case 2:
			// Scheduled from tick t=55s, but Hub actually receives at t=72s (> 60s since poll 1).
			recv = base.Add(72 * time.Second)
			setHubNow(recv)
		default:
			recv = base.Add(87 * time.Second)
			setHubNow(recv)
		}
		s := HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: 1 * guardGiB,
			Cores:          16,
			SampledAt:      recv,
			SampleAgeMs:    0,
		}
		_ = json.NewEncoder(w).Encode(nodeResourcesResponse{HostResourceSample: s})
	}))
	defer remoteAPI.Close()

	node := &Machine{
		ID: "delay-stale-node", Name: "delay-stale-node", OS: "linux/amd64", Cores: 16, Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	// Poll 1 at tick=0s, recv=0s: first danger sample -> guard=ok.
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"delay-stale-node": true}, base)

	// Poll 2 at tick=55s, recv=72s: prior confirmation is 72s old (> 60s), so must reset and NOT trip 503.
	setHubNow(base.Add(55 * time.Second))
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"delay-stale-node": true}, base.Add(55*time.Second))

	snap := sp.machineCapacitySnapshot([]Machine{*node})["delay-stale-node"]
	if !snap.SampleValid || snap.GuardLevel != "ok" {
		t.Fatalf("at t=72s after stale confirmation: sample_valid=%v guard=%s, want true/ok", snap.SampleValid, snap.GuardLevel)
	}
	if err := sp.checkMachineResourcesForSpawn(node); err != nil {
		t.Fatalf("at t=72s after stale confirmation: must allow spawn, got %v", err)
	}

	// Poll 3 at tick=87s, recv=87s (15s after poll 2): second consecutive fresh danger sample confirms critical -> 503.
	setHubNow(base.Add(87 * time.Second))
	sp.runMachineResourceGuard(context.Background(), *node, nil, map[string]bool{"delay-stale-node": true}, base.Add(87*time.Second))
	snap = sp.machineCapacitySnapshot([]Machine{*node})["delay-stale-node"]
	if !snap.SampleValid || snap.GuardLevel != "critical" {
		t.Fatalf("at t=87s after 2nd fresh sample: sample_valid=%v guard=%s, want true/critical", snap.SampleValid, snap.GuardLevel)
	}
	if err := sp.checkMachineResourcesForSpawn(node); err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("at t=87s after 2nd fresh sample: spawn check = (%v, status=%d), want 503", err, spawnErrorStatus(err))
	}
}

func TestResourceGuardSlowTickDoesNotDelayNextPollInterval(t *testing.T) {
	fh := newFakeHerdr(t)
	sp := newRouterTestSuper(t, fh)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	var clockMu sync.Mutex
	hubNow := base
	sp.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return hubNow
	}
	setHubNow := func(at time.Time) {
		clockMu.Lock()
		hubNow = at
		clockMu.Unlock()
	}

	// Avoid hitting local /proc when maybeRunResourceGuard also visits hub.
	sp.resGuard.readHostFn = func() (HostResourceSample, bool) {
		return HostResourceSample{TotalBytes: 64 * guardGiB, AvailableBytes: 40 * guardGiB, Cores: 16}, true
	}

	var okMu sync.Mutex
	var okPolls int
	okAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okMu.Lock()
		okPolls++
		p := okPolls
		okMu.Unlock()
		recv := base.Add(7 * time.Second)
		if p >= 2 {
			recv = base.Add(15 * time.Second)
		}
		setHubNow(recv)
		s := HostResourceSample{
			TotalBytes:     64 * guardGiB,
			AvailableBytes: 1 * guardGiB,
			Cores:          16,
			SampledAt:      recv,
			SampleAgeMs:    0,
		}
		_ = json.NewEncoder(w).Encode(nodeResourcesResponse{HostResourceSample: s})
	}))
	defer okAPI.Close()

	var failMu sync.Mutex
	var failPolls int
	failAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failMu.Lock()
		failPolls++
		p := failPolls
		failMu.Unlock()
		if p == 1 {
			setHubNow(base.Add(7 * time.Second))
		} else {
			setHubNow(base.Add(15 * time.Second))
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failAPI.Close()

	okNode := &Machine{
		ID: "cadence-ok-node", Name: "cadence-ok-node", OS: "linux/amd64", Cores: 16, Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(okAPI.URL, "http://")}},
	}
	failNode := &Machine{
		ID: "cadence-fail-node", Name: "cadence-fail-node", OS: "linux/amd64", Cores: 16, Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(failAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(okNode)
	sp.s.herdr.attach(failNode)

	waitIdle := func(machineID string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			sp.resGuard.mu.Lock()
			st := sp.resGuard.machines[machineID]
			done := st != nil && !st.refreshing && !st.lastAttemptAt.IsZero()
			sp.resGuard.mu.Unlock()
			if done {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for machine %s guard refresh", machineID)
	}

	// Tick 1 at t=0s, delayed 6s before scheduling and received at t=7s.
	setHubNow(base.Add(6 * time.Second))
	sp.maybeRunResourceGuard(context.Background(), nil, map[string]bool{"": true, "cadence-ok-node": true, "cadence-fail-node": true}, base)
	waitIdle("")
	waitIdle("cadence-ok-node")
	waitIdle("cadence-fail-node")

	// Tick 2 at t=15s: MUST trigger immediately at t=15s (not delayed to t=22s) on both success & failure paths.
	setHubNow(base.Add(15 * time.Second))
	sp.maybeRunResourceGuard(context.Background(), nil, map[string]bool{"": true, "cadence-ok-node": true, "cadence-fail-node": true}, base.Add(15*time.Second))
	waitIdle("")
	waitIdle("cadence-ok-node")
	waitIdle("cadence-fail-node")

	okMu.Lock()
	gotOKPolls := okPolls
	okMu.Unlock()
	if gotOKPolls != 2 {
		t.Fatalf("success-path polls at t=15s = %d, want 2 (poll must not be delayed to t=22s)", gotOKPolls)
	}
	if err := sp.checkMachineResourcesForSpawn(okNode); err == nil || spawnErrorStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("at t=15s after 2nd consecutive danger sample: spawn check = (%v, status=%d), want 503", err, spawnErrorStatus(err))
	}

	failMu.Lock()
	gotFailPolls := failPolls
	failMu.Unlock()
	if gotFailPolls != 2 {
		t.Fatalf("failure-path polls at t=15s = %d, want 2 (retry must not be delayed to t=22s)", gotFailPolls)
	}
}
