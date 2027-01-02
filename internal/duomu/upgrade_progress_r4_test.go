package duomu

import (
	"fmt"
	"testing"
	"time"
)

// TestUpgradeProgress_R4_HubFirstSlowNodeReconnectKeepsTotal covers R4 P2-2:
// when the primary Hub upgrades and restarts first while all 7 remote nodes
// take 40s (> 15s reconnect grace, < 90s boot hold) to reconnect, Total must
// stay 8 and must NOT falsely settle as "1/1 done". Once the 7 nodes reconnect
// at 40s, the wave continues cleanly; any node still missing past 90s is then
// demoted to skipped so remaining online machines complete immediately.
func TestUpgradeProgress_R4_HubFirstSlowNodeReconnectKeepsTotal(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, _ := newUpgradeProgressTestServer(t, oldVer)

	// Bring node-b online and add 3 more online nodes so we have Hub + 7 online nodes = 8.
	nodeIDs := []string{"node-a", "node-b", "node-c", "node-d", "node-e", "node-f", "node-g"}
	srv.herdr.mu.Lock()
	srv.herdr.remote["node-b"] = &Machine{ID: "node-b", Name: "node-b", Online: true, Version: oldVer, epoch: 1, snap: &listSnap{}}
	for _, id := range []string{"node-e", "node-f", "node-g"} {
		tok := hashToken("tok-" + id)
		srv.auths.devices[tok] = &Device{ID: id, Name: id, Kind: "machine", Hash: tok}
		srv.herdr.remote[id] = &Machine{ID: id, Name: id, Online: true, Version: oldVer, epoch: 1, snap: &listSnap{}}
	}
	srv.herdr.mu.Unlock()
	for _, id := range []string{"node-b", "node-e", "node-f", "node-g"} {
		srv.currentSuper().nodeConnected(id, id, 1, clock.Now().Add(-time.Minute))
	}

	// Primary Hub upgrades first -> 0/8 running.
	srv.beginMachineUpgrade("", newVer)
	srv.markMachineUpgradeRestarting("", newVer)
	if s0 := srv.upgradeSnapshot(); s0 == nil || s0.Total != 8 || s0.Done != 0 || !s0.Running {
		t.Fatalf("before Hub restart: snap=%+v, want 0/8 running", s0)
	}

	// Hub execs onto newVer; all 7 remote nodes start detached on fresh Hub boot.
	clock.Advance(4 * time.Second)
	version = newVer
	bootTime := clock.Now()
	sched := &fakeExpirySched{}
	freshHerdr := newHerdr("", "hub-primary", t.TempDir())
	freshHerdr.local.Version = newVer
	freshSup := &Super{db: srv.currentSuper().db, st: &State{}, nowFn: clock.Now}
	freshSrv := withTestSuper(&Server{herdr: freshHerdr, auths: srv.auths, bootAt: bootTime}, freshSup)
	freshSup.s = freshSrv
	freshSrv.connExpiry.afterFunc = sched.AfterFunc
	freshSrv.ha = newHAManager(freshSrv, srv.currentSuper().db, t.TempDir(), HAOptions{})

	// Check at +10s (inside 15s grace), +20s and +39s (past 15s grace, inside 90s boot hold):
	// Total MUST stay 8 and must NEVER falsely report "1/1 done".
	for _, dt := range []time.Duration{10 * time.Second, 10 * time.Second, 19 * time.Second} {
		clock.Advance(dt)
		snap := freshSrv.upgradeSnapshot()
		if snap == nil || snap.AllDone || !snap.Running || !snap.BetweenSteps || snap.Total != 8 || snap.Done != 1 || snap.Skipped != 0 {
			t.Fatalf("at boot+%v before nodes reconnect: snap=%+v, want 1/8 running between_steps", clock.Now().Sub(bootTime), snap)
		}
	}

	// At boot+40s, all 7 nodes reconnect on oldVer -> still 1/8 waiting, ready to continue.
	clock.Advance(time.Second)
	freshHerdr.mu.Lock()
	for _, id := range nodeIDs {
		freshHerdr.remote[id] = &Machine{ID: id, Name: id, Online: true, Version: oldVer, epoch: 2, snap: &listSnap{}}
	}
	freshHerdr.mu.Unlock()
	for _, id := range nodeIDs {
		freshSup.nodeConnected(id, id, 2, clock.Now())
	}
	freshSrv.onMachineUpgradeReconcile("")

	at40 := freshSrv.upgradeSnapshot()
	if at40 == nil || at40.AllDone || !at40.Running || at40.Total != 8 || at40.Done != 1 {
		t.Fatalf("at boot+40s after all 7 nodes reconnected: snap=%+v, want 1/8 running", at40)
	}

	// Past 90s boot hold: take node-g offline and upgrade the other 6 -> 7/7 allDone + 1 skipped.
	clock.Advance(60 * time.Second) // boot+100s (> 90s hold)
	freshHerdr.mu.Lock()
	freshHerdr.remote["node-g"].Online = false
	freshHerdr.mu.Unlock()
	freshSup.nodeDisconnected("node-g", 2, clock.Now())
	clock.Advance(nodeReconnectGrace + time.Second)

	for _, id := range nodeIDs[:6] {
		freshSrv.beginMachineUpgrade(id, newVer)
		freshSrv.markMachineUpgradeRestarting(id, newVer)
		freshHerdr.mu.Lock()
		freshHerdr.remote[id].Version = newVer
		freshHerdr.remote[id].epoch++
		freshHerdr.mu.Unlock()
		freshSrv.onMachineUpgradeReconcile(id)
	}
	finalSnap := freshSrv.upgradeSnapshot()
	if finalSnap == nil || !finalSnap.AllDone || finalSnap.Running || finalSnap.Done != 7 || finalSnap.Total != 7 || finalSnap.Skipped != 1 {
		t.Fatalf("after 6 nodes upgraded and node-g offline past 90s hold: snap=%+v, want 7/7 allDone skipped=1", finalSnap)
	}
	_ = fmt.Sprintf("verified %d/%d", finalSnap.Done, finalSnap.Total)
}
