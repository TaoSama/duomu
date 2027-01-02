package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestUpgradeProgress_R1_SequentialRoundWithGapsAndStandby covers P1-1 and Warm Standby:
// upgrading nodes sequentially via API using tonight's real cadence (~1m inter-node
// gaps and ~1.5m Router queue-drain wait) keeps Running=true & BetweenSteps=true
// throughout every gap (never exposing Update All), shows warm standby status without
// counting it in Total, finishes cleanly at 4/4 when Hub upgrades last, and auto-ends
// cleanly after upgradeWaveGapTTL (3m) if abandoned.
func TestUpgradeProgress_R1_SequentialRoundWithGapsAndStandby(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, ms := newUpgradeProgressTestServer(t, oldVer)

	// Configure a warm standby VPS (must be visible in Items with Standby=true,
	// NEVER counted in Total).
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys = []WarmStandby{{
		ID:        "ws-standby-1",
		Name:      "standby-vps",
		URL:       "https://standby.example.com",
		Reachable: true,
		Version:   oldVer,
	}}
	srv.ha.cfg.ActiveWarmID = "ws-standby-1"
	srv.ha.mu.Unlock()

	gaps := []time.Duration{45 * time.Second, 60 * time.Second, 90 * time.Second}
	for idx, id := range []string{"node-a", "node-c", "node-d"} {
		srv.beginMachineUpgrade(id, newVer)
		dlSnap := srv.upgradeSnapshot()
		if dlSnap == nil || !dlSnap.Running || dlSnap.BetweenSteps || dlSnap.Total != 4 || dlSnap.Done != idx {
			t.Fatalf("step %d downloading %s: snap=%+v", idx, id, dlSnap)
		}
		if ws := findSnapItem(dlSnap, "ws-standby-1"); ws == nil || !ws.Standby {
			t.Fatalf("warm standby missing or not marked standby: %+v", ws)
		}

		srv.markMachineUpgradeRestarting(id, newVer)
		srv.herdr.mu.Lock()
		ms[id].Version = newVer
		ms[id].Online = true
		ms[id].epoch++
		srv.herdr.mu.Unlock()
		srv.onMachineUpgradeReconcile(id)

		// Tonight's real deploy cadence: ~1m inter-node gap, ~1.5m max queue wait.
		clock.Advance(gaps[idx])
		gapSnap := srv.upgradeSnapshot()
		if gapSnap == nil || !gapSnap.Running || !gapSnap.BetweenSteps || gapSnap.Total != 4 || gapSnap.Done != idx+1 {
			t.Fatalf("gap after %s (%v): snap=%+v, want running=true between_steps=true %d/4", id, gaps[idx], gapSnap, idx+1)
		}
	}

	// Simulate warm standby restarting & returning on newVer during the gap.
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys[0].Reachable = false
	srv.ha.mu.Unlock()
	srv.onMachineUpgradeReconcile("ws-standby-1")
	if ws := findSnapItem(srv.upgradeSnapshot(), "ws-standby-1"); ws == nil || ws.Status != upgradeStatusRestarting {
		t.Fatalf("standby offline during wave = %+v, want restarting", ws)
	}
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys[0].Reachable = true
	srv.ha.cfg.WarmStandbys[0].Version = newVer
	srv.ha.mu.Unlock()
	srv.onMachineUpgradeReconcile("ws-standby-1")
	if ws := findSnapItem(srv.upgradeSnapshot(), "ws-standby-1"); ws == nil || ws.Status != upgradeStatusDone {
		t.Fatalf("standby back on newVer = %+v, want done", ws)
	}

	// Hub upgrades last (still inside 3m gap from node-d) -> 4/4 allDone!
	srv.beginMachineUpgrade("", newVer)
	srv.markMachineUpgradeRestarting("", newVer)
	version = newVer
	srv.onMachineUpgradeReconcile("")
	doneSnap := srv.upgradeSnapshot()
	if doneSnap == nil || !doneSnap.AllDone || doneSnap.Running || doneSnap.Done != 4 || doneSnap.Total != 4 {
		t.Fatalf("after Hub last: snap=%+v, want 4/4 allDone", doneSnap)
	}

	// Abandoned gap past upgradeWaveGapTTL (3m) auto-clears cleanly.
	version = oldVer
	srv.herdr.mu.Lock()
	ms["node-a"].Version = oldVer
	ms["node-c"].Version = oldVer
	srv.herdr.mu.Unlock()
	srv.beginMachineUpgrade("node-a", newVer)
	srv.markMachineUpgradeRestarting("node-a", newVer)
	srv.herdr.mu.Lock()
	ms["node-a"].Version = newVer
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-a")
	clock.Advance(upgradeWaveGapTTL)
	if gone := srv.upgradeSnapshot(); gone != nil {
		t.Fatalf("abandoned wave after %v gap = %+v, want nil", upgradeWaveGapTTL, gone)
	}
}

// TestUpgradeProgress_R1_NoTagStaleLatest covers P1-5: calling POST /api/update
// without tag (or stale tag == oldVer) while Hub's cached latest is still oldVer
// must stay downloading -> restarting (never immediately allDone on oldVer), and
// adopt the real target version once the node returns 200 OK {version: newVer}.
func TestUpgradeProgress_R1_NoTagStaleLatest(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, _, _, ms := newUpgradeProgressTestServer(t, oldVer)

	latestRel.Lock()
	prevTag, prevChecked := latestRel.tag, latestRel.checked
	latestRel.tag = oldVer
	latestRel.checked = time.Now()
	latestRel.Unlock()
	t.Cleanup(func() {
		latestRel.Lock()
		latestRel.tag, latestRel.checked = prevTag, prevChecked
		latestRel.Unlock()
	})

	started, release := make(chan struct{}), make(chan struct{})
	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		writeJSON(w, 200, map[string]any{"ok": true, "from": oldVer, "version": newVer})
	}))
	defer nodeSrv.Close()
	ms["node-a"].client = &http.Client{Transport: httpForwardTransport(nodeSrv.URL)}

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.forward(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/update?machine=node-a", nil), "node-a", "/api/update", nil, nil)
	}()
	<-started

	dlSnap := srv.upgradeSnapshot()
	if dlSnap == nil || !dlSnap.Running || dlSnap.AllDone || dlSnap.Done != 0 {
		t.Fatalf("while node-a downloading with stale latest: snap=%+v, want running=true allDone=false done=0", dlSnap)
	}
	if it := findSnapItem(dlSnap, "node-a"); it == nil || it.Status != upgradeStatusDownloading {
		t.Fatalf("node-a downloading item = %+v", it)
	}

	close(release)
	<-done
	rstSnap := srv.upgradeSnapshot()
	if rstSnap == nil || rstSnap.TargetVersion != newVer || !rstSnap.Running || rstSnap.AllDone || rstSnap.Total != 4 {
		t.Fatalf("after node-a returned %s: snap=%+v, want target=%s running=true total=4", newVer, rstSnap, newVer)
	}
	if it := findSnapItem(rstSnap, "node-a"); it == nil || it.Status != upgradeStatusRestarting {
		t.Fatalf("node-a restarting item = %+v", it)
	}
}

// TestUpgradeProgress_R1_P2_EdgeCases covers P2-1 (promoted standby reset + stale
// DB discard), P2-2 (overlapping targets), P2-3 (duplicate POST during restart),
// P2-4 (reconnecting node promoted from skipped to waiting), and standby role skip.
func TestUpgradeProgress_R1_P2_EdgeCases(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	const newVer2 = "v2026.1229.19"

	// P2-1: Promoted standby resets tracker & discards 3-day-old persisted wave.
	srv1, clock1, _, _ := newUpgradeProgressTestServer(t, oldVer)
	_ = srv1.upgradeSnapshot() // marks loaded=true
	savePersistedUpgradeState(srv1.supDB(), &persistedUpgradeState{
		TargetVersion: newVer,
		StartedAt:     clock1.Now(),
		UpdatedAt:     clock1.Now(),
		Items: []MachineUpgradeItem{
			{ID: "", Name: "old-primary", Local: true, Phase: 1, FromVersion: oldVer, Status: upgradeStatusWaiting},
			{ID: "node-a", Name: "node-alpha", Phase: 2, FromVersion: oldVer, Status: upgradeStatusDone, UpdatedAt: clock1.Now()},
		},
	})
	srv1.resetUpgradeTracker()
	if snap := srv1.upgradeSnapshot(); snap == nil || snap.Done != 1 {
		t.Fatalf("after resetUpgradeTracker on fresh replicated wave: snap=%+v", snap)
	}
	clock1.Advance(72 * time.Hour)
	srv1.resetUpgradeTracker()
	if stale := srv1.upgradeSnapshot(); stale != nil {
		t.Fatalf("3-day-old persisted wave must be discarded on load, got %+v", stale)
	}

	// P2-2 / R2 P2-1: Overlapping target versions: when node-a finishes its
	// requested .18 while wave moved to .19, it must NOT falsely fail with
	// version_unchanged and must re-queue as waiting for .19 instead of counting done.
	srv2, _, _, ms2 := newUpgradeProgressTestServer(t, oldVer)
	srv2.beginMachineUpgrade("node-a", newVer)
	srv2.beginMachineUpgrade("node-c", newVer2)
	srv2.markMachineUpgradeRestarting("node-a", newVer)
	srv2.herdr.mu.Lock()
	ms2["node-a"].Version = newVer
	ms2["node-a"].Online = true
	ms2["node-a"].epoch = 2
	srv2.herdr.mu.Unlock()
	srv2.onMachineUpgradeReconcile("node-a")
	if itA := findSnapItem(srv2.upgradeSnapshot(), "node-a"); itA == nil || itA.Status != upgradeStatusWaiting || itA.TargetVersion != newVer2 {
		t.Fatalf("node-a returned on %s during %s wave: %+v, want waiting for %s", newVer, newVer2, itA, newVer2)
	}

	// P2-3: Duplicate POST while node is restarting returns 503 without flipping to failed.
	srv3, _, _, ms3 := newUpgradeProgressTestServer(t, oldVer)
	srv3.beginMachineUpgrade("node-a", newVer)
	srv3.markMachineUpgradeRestarting("node-a", newVer)
	srv3.herdr.mu.Lock()
	ms3["node-a"].Online = false
	srv3.herdr.mu.Unlock()
	rec := httptest.NewRecorder()
	srv3.forward(rec, httptest.NewRequest(http.MethodPost, "/api/update?machine=node-a&tag="+newVer, nil), "node-a", "/api/update", nil, nil)
	if rec.Code != 503 {
		t.Fatalf("dup POST during restart status = %d, want 503", rec.Code)
	}
	if itA := findSnapItem(srv3.upgradeSnapshot(), "node-a"); itA == nil || itA.Status != upgradeStatusRestarting {
		t.Fatalf("dup POST during restart corrupted status: %+v, want restarting", itA)
	}

	// P2-4: Node temporarily offline at wave start promotes from skipped -> waiting on reconnect.
	srv4, _, _, ms4 := newUpgradeProgressTestServer(t, oldVer)
	srv4.herdr.mu.Lock()
	ms4["node-c"].Online = false
	srv4.herdr.mu.Unlock()
	srv4.beginMachineUpgrade("node-a", newVer)
	if itC := findSnapItem(srv4.upgradeSnapshot(), "node-c"); itC == nil || itC.Status != upgradeStatusSkipped {
		t.Fatalf("node-c offline at start = %+v, want skipped", itC)
	}
	srv4.herdr.mu.Lock()
	ms4["node-c"].Online = true
	srv4.herdr.mu.Unlock()
	srv4.onMachineUpgradeReconcile("node-c")
	if itC := findSnapItem(srv4.upgradeSnapshot(), "node-c"); itC == nil || itC.Status != upgradeStatusWaiting {
		t.Fatalf("node-c back online on oldVer = %+v, want promoted to waiting", itC)
	}

	// Standby role skips recording upgrade progress into standby's own DB.
	srv5, _, _, _ := newUpgradeProgressTestServer(t, oldVer)
	srv5.ha.mu.Lock()
	srv5.ha.role = "standby"
	srv5.ha.mu.Unlock()
	srv5.beginMachineUpgrade("", newVer)
	if snap := srv5.upgradeSnapshot(); snap != nil {
		t.Fatalf("standby role must not record upgrade wave, got %+v", snap)
	}
}

// TestUpgradeProgress_R2_StandbyDropAndHardMaxTTL covers R2 P1-1:
//  1. An unreachable warm standby transitions waiting -> restarting ONCE, settles
//     to skipped at 90s without refreshing wave.UpdatedAt, and never loops; the
//     abandoned wave ends at upgradeWaveGapTTL (3m), not stuck for hours.
//  2. Fixed hard cap upgradeWaveMaxTTL (30m from immutable StartedAt) terminates
//     even continuously active/retrying waves.
func TestUpgradeProgress_R2_StandbyDropAndHardMaxTTL(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, ms := newUpgradeProgressTestServer(t, oldVer)
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys = []WarmStandby{{
		ID: "ws-1", Name: "standby-vps", URL: "https://standby.example.com", Reachable: true, Version: oldVer,
	}}
	srv.ha.cfg.ActiveWarmID = "ws-1"
	srv.ha.mu.Unlock()

	srv.beginMachineUpgrade("node-a", newVer)
	srv.markMachineUpgradeRestarting("node-a", newVer)
	srv.herdr.mu.Lock()
	ms["node-a"].Version = newVer
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-a")

	// Standby drops unreachable while other machines remain waiting.
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys[0].Reachable = false
	srv.ha.mu.Unlock()
	clock.Advance(30 * time.Second)
	s1 := srv.upgradeSnapshot()
	if ws := findSnapItem(s1, "ws-1"); ws == nil || ws.Status != upgradeStatusRestarting {
		t.Fatalf("standby at +30s = %+v, want restarting", ws)
	}
	// After 90s standby grace, standby settles to skipped (never loops back to waiting/restarting).
	clock.Advance(nodeUpgradeGrace)
	s2 := srv.upgradeSnapshot()
	if ws := findSnapItem(s2, "ws-1"); ws == nil || ws.Status != upgradeStatusSkipped {
		t.Fatalf("standby after 90s grace = %+v, want skipped", ws)
	}
	// At +3m from last working-machine progress (node-a done), wave auto-ends cleanly.
	clock.Advance(upgradeWaveGapTTL - 30*time.Second - nodeUpgradeGrace)
	if s3 := srv.upgradeSnapshot(); s3 != nil {
		t.Fatalf("wave with unreachable standby must end at %v gap, got %+v", upgradeWaveGapTTL, s3)
	}

	// Hard max duration from immutable StartedAt terminates even with repeated activity.
	srv2, clock2, _, _ := newUpgradeProgressTestServer(t, oldVer)
	srv2.beginMachineUpgrade("node-a", newVer)
	for i := 0; i < 12; i++ {
		clock2.Advance(2 * time.Minute)
		srv2.failMachineUpgrade("node-a", "err", "retryable")
		srv2.beginMachineUpgrade("node-a", newVer)
	}
	// Total elapsed = 24m (< 30m) -> still active.
	if active := srv2.upgradeSnapshot(); active == nil || !active.Running {
		t.Fatalf("at 24m (< 30m hard cap) expected active wave, got %+v", active)
	}
	// Advance past 30m from StartedAt -> MUST end unconditionally.
	clock2.Advance(6 * time.Minute)
	if expired := srv2.upgradeSnapshot(); expired != nil {
		t.Fatalf("past %v hard cap from StartedAt must clear wave, got %+v", upgradeWaveMaxTTL, expired)
	}
}

// TestUpgradeProgress_R2_CompletedWaveDoesNotReopenOnOfflineReturn covers R2 P1-2 & P2-2:
// once all online working machines + Hub reach target, the wave is sealed (and warm
// standby clears its idle "waiting" label). When an offline laptop later reconnects
// on the old version, the wave must NOT reopen into "upgrading n/total"; it clears so
// UI immediately returns to normal "update available / Update all".
func TestUpgradeProgress_R2_CompletedWaveDoesNotReopenOnOfflineReturn(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, ms := newUpgradeProgressTestServer(t, oldVer)
	srv.ha.mu.Lock()
	srv.ha.cfg.WarmStandbys = []WarmStandby{{
		ID: "ws-1", Name: "standby-vps", URL: "https://standby.example.com", Reachable: true, Version: oldVer,
	}}
	srv.ha.cfg.ActiveWarmID = "ws-1"
	srv.ha.mu.Unlock()

	// node-d is a sleeping laptop (offline at wave start -> skipped).
	srv.herdr.mu.Lock()
	ms["node-d"].Online = false
	srv.herdr.mu.Unlock()

	for _, id := range []string{"", "node-a", "node-c"} {
		srv.beginMachineUpgrade(id, newVer)
		srv.markMachineUpgradeRestarting(id, newVer)
		if id == "" {
			version = newVer
		} else {
			srv.herdr.mu.Lock()
			ms[id].Version = newVer
			srv.herdr.mu.Unlock()
		}
		srv.onMachineUpgradeReconcile(id)
	}

	doneSnap := srv.upgradeSnapshot()
	if doneSnap == nil || !doneSnap.AllDone || doneSnap.Running || doneSnap.Done != 3 || doneSnap.Total != 3 || doneSnap.Skipped != 2 {
		t.Fatalf("after 3/3 done: snap=%+v, want allDone=true 3/3 skipped=2", doneSnap)
	}
	// P2-2: Warm standby must no longer linger in "waiting" once wave is AllDone.
	if ws := findSnapItem(doneSnap, "ws-1"); ws == nil || ws.Status == upgradeStatusWaiting {
		t.Fatalf("warm standby after AllDone = %+v, must not stay waiting", ws)
	}

	// 5 minutes later, sleeping laptop wakes up still running oldVer.
	clock.Advance(5 * time.Minute)
	srv.herdr.mu.Lock()
	ms["node-d"].Online = true
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-d")

	afterReturn := srv.upgradeSnapshot()
	if afterReturn != nil {
		t.Fatalf("offline laptop returning on oldVer after completion must not reopen wave, got %+v", afterReturn)
	}
}

// TestUpgradeProgress_R2_IdleGapAndTargetBump covers R2 P1-3 (3m idle gap auto-end
// without slowing active downloads) and R2 P2-1 (target bump resets old done items
// so counts never go backward).
func TestUpgradeProgress_R2_IdleGapAndTargetBump(t *testing.T) {
	const v17 = "v2026.1229.17"
	const v18 = "v2026.1229.18"
	const v19 = "v2026.1229.19"

	// Part A: Slow active download (>3m) is NOT prematurely ended by the 3m gap TTL.
	srv, clock, _, ms := newUpgradeProgressTestServer(t, v17)
	srv.beginMachineUpgrade("node-a", v18)
	clock.Advance(4 * time.Minute)
	if dl := srv.upgradeSnapshot(); dl == nil || !dl.Running || dl.BetweenSteps {
		t.Fatalf("active slow download at 4m must remain running, got %+v", dl)
	}

	// Complete node-a and node-c to v18 -> 2/4, gap open at +1m30s, then bump target to v19 (P2-1).
	for _, id := range []string{"node-a", "node-c"} {
		srv.beginMachineUpgrade(id, v18)
		srv.markMachineUpgradeRestarting(id, v18)
		srv.herdr.mu.Lock()
		ms[id].Version = v18
		srv.herdr.mu.Unlock()
		srv.onMachineUpgradeReconcile(id)
	}
	clock.Advance(90 * time.Second)
	mid := srv.upgradeSnapshot()
	if mid == nil || !mid.Running || !mid.BetweenSteps || mid.Done != 2 || mid.Total != 4 {
		t.Fatalf("at 90s gap (within 3m): snap=%+v, want running between_steps 2/4", mid)
	}

	// Start upgrading node-a to v19 -> previously-done v18 items reset to waiting (Done=0/4, no 3/4 -> 2/4 jump).
	srv.beginMachineUpgrade("node-a", v19)
	bumped := srv.upgradeSnapshot()
	if bumped == nil || bumped.TargetVersion != v19 || bumped.Done != 0 || bumped.Total != 4 {
		t.Fatalf("after target bump to %s: snap=%+v, want done=0 total=4", v19, bumped)
	}
	if itC := findSnapItem(bumped, "node-c"); itC == nil || itC.Status != upgradeStatusWaiting || itC.TargetVersion != v19 {
		t.Fatalf("node-c after target bump = %+v, want waiting for %s", itC, v19)
	}

	// Complete node-a to v19, then abandon -> auto-ends cleanly at 3m gap (no extra Dismiss button needed).
	srv.markMachineUpgradeRestarting("node-a", v19)
	srv.herdr.mu.Lock()
	ms["node-a"].Version = v19
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-a")
	clock.Advance(upgradeWaveGapTTL - time.Second)
	if still := srv.upgradeSnapshot(); still == nil || !still.Running || !still.BetweenSteps || still.Done != 1 {
		t.Fatalf("just before 3m gap expiry: snap=%+v, want running between_steps 1/4", still)
	}
	clock.Advance(time.Second)
	if ended := srv.upgradeSnapshot(); ended != nil {
		t.Fatalf("at 3m idle gap expiry: snap=%+v, want nil (auto-ended)", ended)
	}
}

// TestUpgradeProgress_R3_FollowupP2 covers the two selected R3 P2 items:
//  1. Bumping to a higher target mid-wave resets StartedAt so the 30m hard cap
//     does not cut off an active download started at t=27m30s.
//  2. A waiting working machine that goes truly offline before its turn settles
//     to skipped so the remaining online machines complete immediately (without
//     hanging 3m), while a node in Hub boot-grace reconnecting stays waiting.
func TestUpgradeProgress_R3_FollowupP2(t *testing.T) {
	const v17, v18, v19 = "v2026.1229.17", "v2026.1229.18", "v2026.1229.19"

	// P2-1: Bumping to a higher target at 27m30s restarts the 30m hard cap.
	srv, clock, _, _ := newUpgradeProgressTestServer(t, v17)
	srv.beginMachineUpgrade("node-a", v18)
	for i := 0; i < 11; i++ {
		clock.Advance(2*time.Minute + 30*time.Second)
		srv.failMachineUpgrade("node-a", "err", "retry")
		srv.beginMachineUpgrade("node-a", v18)
	}
	// Now at t=27m30s; bump to v19 -> StartedAt resets to now.
	srv.beginMachineUpgrade("node-a", v19)
	clock.Advance(3 * time.Minute) // t=30m30s (past old 30m cap, only 3m into v19)
	if snap := srv.upgradeSnapshot(); snap == nil || !snap.Running || snap.TargetVersion != v19 {
		t.Fatalf("at t=30m30s after v19 bump at 27m30s: snap=%+v, want running v19", snap)
	}
	// Advance to 30m past the v19 bump -> hard cap now triggers.
	clock.Advance(27 * time.Minute)
	if gone := srv.upgradeSnapshot(); gone != nil {
		t.Fatalf("30m after v19 bump must clear wave, got %+v", gone)
	}

	// P2-4: Waiting node goes offline before its turn -> skipped & immediate AllDone.
	srv2, clock2, _, ms2 := newUpgradeProgressTestServer(t, v17)
	srv2.beginMachineUpgrade("", v18)
	srv2.markMachineUpgradeRestarting("", v18)
	version = v18
	srv2.onMachineUpgradeReconcile("")

	// During 15s reconnect grace after unexpected drop, node-d is reconnecting -> stays waiting.
	srv2.herdr.mu.Lock()
	ms2["node-d"].Online = false
	srv2.herdr.mu.Unlock()
	srv2.currentSuper().nodeDisconnected("node-d", 1, clock2.Now())
	if snap := srv2.upgradeSnapshot(); findSnapItem(snap, "node-d").Status != upgradeStatusWaiting {
		t.Fatalf("node-d during reconnect grace = %+v, want waiting", findSnapItem(snap, "node-d"))
	}

	// Past reconnect grace, node-d is truly offline -> demoted to skipped; finishing a & c completes immediately.
	clock2.Advance(nodeReconnectGrace + time.Second)
	for _, id := range []string{"node-a", "node-c"} {
		srv2.beginMachineUpgrade(id, v18)
		srv2.markMachineUpgradeRestarting(id, v18)
		srv2.herdr.mu.Lock()
		ms2[id].Version = v18
		srv2.herdr.mu.Unlock()
		srv2.onMachineUpgradeReconcile(id)
	}
	done := srv2.upgradeSnapshot()
	if done == nil || !done.AllDone || done.Running || done.Done != 3 || done.Total != 3 || done.Skipped != 2 {
		t.Fatalf("after online machines finished with offline node-d: snap=%+v, want allDone 3/3 skipped=2", done)
	}
}

func TestUpgradeProgress_CompletedWaveClearsOnNewerReleaseOrNewOutdatedNode(t *testing.T) {
	const v17 = "v2026.1229.17"
	const v18 = "v2026.1229.18"
	const v19 = "v2026.1229.19"

	// Part A: Within 15m of completion, a newer release (v19) is discovered -> completed wave clears immediately.
	srv, clock, _, ms := newUpgradeProgressTestServer(t, v17)
	latestRel.Lock()
	origTag, origChecked := latestRel.tag, latestRel.checked
	latestRel.tag = v18
	latestRel.checked = time.Now()
	latestRel.Unlock()
	t.Cleanup(func() {
		latestRel.Lock()
		latestRel.tag, latestRel.checked = origTag, origChecked
		latestRel.Unlock()
	})

	for _, id := range []string{"", "node-a", "node-c", "node-d"} {
		srv.beginMachineUpgrade(id, v18)
		srv.markMachineUpgradeRestarting(id, v18)
		if id == "" {
			version = v18
		} else {
			srv.herdr.mu.Lock()
			ms[id].Version = v18
			srv.herdr.mu.Unlock()
		}
		srv.onMachineUpgradeReconcile(id)
	}
	if snap := srv.upgradeSnapshot(); snap == nil || !snap.AllDone {
		t.Fatalf("baseline after v18 rollout = %+v, want allDone", snap)
	}

	clock.Advance(3 * time.Minute)
	latestRel.Lock()
	latestRel.tag = v19
	latestRel.checked = time.Now()
	latestRel.Unlock()

	if snap := srv.upgradeSnapshot(); snap != nil {
		t.Fatalf("completed wave must clear immediately when newer release %s appears, got %+v", v19, snap)
	}

	// Part B: Within 15m of completion, a newly connected outdated machine joins -> completed wave clears immediately.
	srv2, clock2, _, ms2 := newUpgradeProgressTestServer(t, v17)
	latestRel.Lock()
	latestRel.tag = v18
	latestRel.Unlock()

	for _, id := range []string{"", "node-a", "node-c", "node-d"} {
		srv2.beginMachineUpgrade(id, v18)
		srv2.markMachineUpgradeRestarting(id, v18)
		if id == "" {
			version = v18
		} else {
			srv2.herdr.mu.Lock()
			ms2[id].Version = v18
			srv2.herdr.mu.Unlock()
		}
		srv2.onMachineUpgradeReconcile(id)
	}
	if snap := srv2.upgradeSnapshot(); snap == nil || !snap.AllDone {
		t.Fatalf("baseline part B = %+v, want allDone", snap)
	}

	clock2.Advance(2 * time.Minute)
	srv2.herdr.mu.Lock()
	srv2.herdr.remote["node-late"] = &Machine{ID: "node-late", Name: "node-late", Online: true, Version: v17, epoch: 1, snap: &listSnap{}}
	srv2.herdr.mu.Unlock()
	srv2.onMachineUpgradeReconcile("node-late")

	if snap := srv2.upgradeSnapshot(); snap != nil {
		t.Fatalf("completed wave must clear when an outdated machine joins online, got %+v", snap)
	}
}

// Review #5 & #6: Upgrade snapshot persists and exposes the initiating run ID so
// refreshed browsers only resume their own run; /api/version exposes ha_role
// when the hub is standby/fenced so clients abort waits promptly.
func TestUpgradeProgress_SnapshotRunIDAndStandbyVersionRole(t *testing.T) {
	const oldVer = "v2026.1230.1"
	const newVer = "v2026.1230.2"
	srv, _, db, _ := newUpgradeProgressTestServer(t, oldVer)

	// Exercise Hub's selfUpdate path up to beginMachineUpgrade by using a failing download with ?run=web-run-42.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer ts.Close()
	origURL := releaseRepoURL
	releaseRepoURL = ts.URL
	t.Cleanup(func() { releaseRepoURL = origURL })

	rec := httptest.NewRecorder()
	srv.selfUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update?run=web-run-42&tag="+newVer, nil))

	snap := srv.upgradeSnapshot()
	if snap == nil {
		t.Fatalf("expected active snapshot after selfUpdate")
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["run"] != "web-run-42" {
		t.Fatalf("snapshot json run = %v, want web-run-42 (json=%s)", m["run"], string(b))
	}

	// Reload from persisted DB (simulating Hub restart) -> run ID must survive.
	srv.resetUpgradeTracker()
	_ = db
	snap2 := srv.upgradeSnapshot()
	if snap2 == nil {
		t.Fatalf("expected persisted snapshot after reset")
	}
	b2, _ := json.Marshal(snap2)
	var m2 map[string]any
	_ = json.Unmarshal(b2, &m2)
	if m2["run"] != "web-run-42" {
		t.Fatalf("reloaded snapshot json run = %v, want web-run-42", m2["run"])
	}

	// Part B: When Hub role is standby or fenced, GET /api/version reports ha_role.
	for _, role := range []string{"standby", "fenced"} {
		srv.ha.mu.Lock()
		srv.ha.role = role
		srv.ha.mu.Unlock()
		vRec := httptest.NewRecorder()
		srv.getVersion(vRec, httptest.NewRequest(http.MethodGet, "/api/version", nil))
		if vRec.Code != 200 {
			t.Fatalf("getVersion (%s) code = %d", role, vRec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(vRec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["ha_role"] != role {
			t.Fatalf("getVersion (%s) ha_role = %v, want %q", role, body["ha_role"], role)
		}
	}
}
