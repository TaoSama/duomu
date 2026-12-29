package duomu

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestUpgradeProgress_R1_SequentialRoundWithGapsAndStandby covers P1-1 and Warm Standby:
// upgrading nodes sequentially via API with 1-3m gaps between nodes plus a 14m
// standby/Router wait keeps Running=true & BetweenSteps=true throughout every
// gap (never exposing Update All), shows warm standby status without counting it
// in Total, and finishes cleanly at 4/4 when Hub upgrades last (and expires cleanly
// if abandoned past 20m).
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

		// 1-3 minute gap between sequential node upgrades (real deploy cadence).
		clock.Advance(time.Duration(idx+1) * time.Minute)
		gapSnap := srv.upgradeSnapshot()
		if gapSnap == nil || !gapSnap.Running || !gapSnap.BetweenSteps || gapSnap.Total != 4 || gapSnap.Done != idx+1 {
			t.Fatalf("gap after %s (%dm): snap=%+v, want running=true between_steps=true %d/4", id, idx+1, gapSnap, idx+1)
		}
	}

	// Simulate warm standby restarting & returning on newVer during a 14m standby/Router wait.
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

	// 14m wait (standby + Router idle) must STILL keep the round open at 3/4!
	clock.Advance(14 * time.Minute)
	wait14 := srv.upgradeSnapshot()
	if wait14 == nil || !wait14.Running || !wait14.BetweenSteps || wait14.Done != 3 || wait14.Total != 4 {
		t.Fatalf("after 14m gap: snap=%+v, want open 3/4 running=true", wait14)
	}

	// Hub upgrades last -> 4/4 allDone!
	srv.beginMachineUpgrade("", newVer)
	srv.markMachineUpgradeRestarting("", newVer)
	version = newVer
	srv.onMachineUpgradeReconcile("")
	doneSnap := srv.upgradeSnapshot()
	if doneSnap == nil || !doneSnap.AllDone || doneSnap.Running || doneSnap.Done != 4 || doneSnap.Total != 4 {
		t.Fatalf("after Hub last: snap=%+v, want 4/4 allDone", doneSnap)
	}

	// Abandoned gap past 20m auto-clears cleanly.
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
		t.Fatalf("abandoned wave after 20m gap = %+v, want nil", gone)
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

	// P2-2: Overlapping target versions preserve in-flight machine's requested target.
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
	if itA := findSnapItem(srv2.upgradeSnapshot(), "node-a"); itA == nil || itA.Status != upgradeStatusDone {
		t.Fatalf("node-a returned on its requested %s during overlapping %s wave: %+v, want done", newVer, newVer2, itA)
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
