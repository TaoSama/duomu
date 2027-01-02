package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newUpgradeProgressTestServer(t *testing.T, hubVer string) (*Server, *fixedConnClock, *fakeExpirySched, map[string]*Machine) {
	t.Helper()
	srv, clock, sched, _, _ := newConnStateTestServer(t)
	origVer := version
	version = hubVer
	t.Cleanup(func() { version = origVer })

	latestRel.Lock()
	origLatestTag, origLatestChecked := latestRel.tag, latestRel.checked
	latestRel.tag = ""
	latestRel.checked = time.Time{}
	latestRel.Unlock()
	t.Cleanup(func() {
		latestRel.Lock()
		latestRel.tag, latestRel.checked = origLatestTag, origLatestChecked
		latestRel.Unlock()
	})

	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	srv.currentSuper().db = db
	srv.ha = newHAManager(srv, db, t.TempDir(), HAOptions{})

	// Add two more online nodes (total: Hub + node-a + node-c + node-d online + node-b offline in auths).
	hC, hD := hashToken("node-c-tok"), hashToken("node-d-tok")
	srv.auths.devices[hC] = &Device{ID: "node-c", Name: "node-beta", Kind: "machine", Hash: hC}
	srv.auths.devices[hD] = &Device{ID: "node-d", Name: "node-gamma", Kind: "machine", Hash: hD}

	srv.herdr.mu.Lock()
	srv.herdr.local.Name = "hub-primary"
	srv.herdr.local.Version = hubVer
	srv.herdr.remote["node-a"].Version = hubVer
	srv.herdr.remote["node-a"].Name = "node-alpha"
	mC := &Machine{ID: "node-c", Name: "node-beta", Online: true, Version: hubVer, epoch: 1, snap: &listSnap{}}
	mD := &Machine{ID: "node-d", Name: "node-gamma", Online: true, Version: hubVer, epoch: 1, snap: &listSnap{}}
	srv.herdr.remote["node-c"] = mC
	srv.herdr.remote["node-d"] = mD
	machines := map[string]*Machine{
		"node-a": srv.herdr.remote["node-a"],
		"node-c": mC,
		"node-d": mD,
	}
	srv.herdr.mu.Unlock()
	srv.currentSuper().nodeConnected("node-c", "node-beta", 1, clock.Now().Add(-time.Minute))
	srv.currentSuper().nodeConnected("node-d", "node-gamma", 1, clock.Now().Add(-time.Minute))

	return srv, clock, sched, machines
}

func findSnapItem(snap *FleetUpgradeSnapshot, id string) *MachineUpgradeItem {
	if snap == nil {
		return nil
	}
	for i := range snap.Items {
		if snap.Items[i].ID == id {
			return &snap.Items[i]
		}
	}
	return nil
}

func TestUpgradeProgress_ScriptPerMachineFlowAndDenominator(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, machines := newUpgradeProgressTestServer(t, oldVer)

	// Fake node HTTP servers: node-a blocks in download until released; node-c fails once then succeeds.
	inDownloadA := make(chan struct{})
	releaseDownloadA := make(chan struct{})
	var failC atomic.Bool
	failC.Store(true)

	nodeASrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inDownloadA)
		<-releaseDownloadA
		writeJSON(w, 200, map[string]any{"ok": true, "from": oldVer, "version": newVer})
	}))
	defer nodeASrv.Close()
	nodeCSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failC.Load() {
			writeJSON(w, 502, map[string]any{"error": "checksum mismatch"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "from": oldVer, "version": newVer})
	}))
	defer nodeCSrv.Close()
	nodeDSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "from": oldVer, "version": newVer})
	}))
	defer nodeDSrv.Close()

	machines["node-a"].client = &http.Client{Transport: httpForwardTransport(nodeASrv.URL)}
	machines["node-c"].client = &http.Client{Transport: httpForwardTransport(nodeCSrv.URL)}
	machines["node-d"].client = &http.Client{Transport: httpForwardTransport(nodeDSrv.URL)}

	// 1) Trigger ONLY node-a via POST /api/update?machine=node-a&tag=newVer (script path, never Update All).
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/update?machine=node-a&tag="+newVer, nil)
		srv.forward(rec, req, "node-a", "/api/update", nil, nil)
		if rec.Code != 200 {
			t.Errorf("node-a update code = %d, body=%s", rec.Code, rec.Body.String())
		}
	}()
	<-inDownloadA

	// While node-a is downloading: Total = 4 (Hub + node-a + node-c + node-d online outdated; node-b offline skipped).
	snap := srv.upgradeSnapshot()
	if snap == nil || !snap.Running || snap.Done != 0 || snap.Total != 4 || snap.Skipped != 1 {
		t.Fatalf("during node-a download: snap = %+v, want running 0/4 skipped=1", snap)
	}
	if got := findSnapItem(snap, "node-a").Status; got != upgradeStatusDownloading {
		t.Fatalf("node-a status = %q, want downloading", got)
	}
	if got := findSnapItem(snap, "node-c").Status; got != upgradeStatusWaiting {
		t.Fatalf("node-c status = %q, want waiting", got)
	}
	if got := findSnapItem(snap, "node-b").Status; got != upgradeStatusSkipped {
		t.Fatalf("node-b status = %q, want skipped", got)
	}

	// Verify /api/version and ha.Status() serve the exact same upgrade snapshot.
	verRec := httptest.NewRecorder()
	srv.getVersion(verRec, httptest.NewRequest(http.MethodGet, "/api/version", nil))
	var verBody struct {
		Upgrade *FleetUpgradeSnapshot `json:"upgrade"`
	}
	if err := json.Unmarshal(verRec.Body.Bytes(), &verBody); err != nil {
		t.Fatalf("decode /api/version: %v", err)
	}
	if verBody.Upgrade == nil || verBody.Upgrade.Total != 4 || findSnapItem(verBody.Upgrade, "node-a").Status != upgradeStatusDownloading {
		t.Fatalf("/api/version upgrade mismatch: %+v", verBody.Upgrade)
	}

	// 2) Release node-a download -> transitions immediately to restarting (yellow, not offline).
	close(releaseDownloadA)
	wg.Wait()
	snap = srv.upgradeSnapshot()
	if got := findSnapItem(snap, "node-a").Status; got != upgradeStatusRestarting {
		t.Fatalf("after node-a 200: status = %q, want restarting", got)
	}
	if cs := srv.machineConnStatus("node-a", false, clock.Now()); cs.State != connStateRestarting {
		t.Fatalf("node-a conn_state during disconnect = %q, want restarting", cs.State)
	}

	// 3) node-a reconnects on newVer -> immediately done (1/4).
	clock.Advance(3 * time.Second)
	srv.herdr.mu.Lock()
	machines["node-a"].Online = true
	machines["node-a"].Version = newVer
	machines["node-a"].epoch = 2
	srv.herdr.mu.Unlock()
	srv.currentSuper().nodeConnected("node-a", "node-alpha", 2, clock.Now())
	srv.onMachineUpgradeReconcile("node-a")
	snap = srv.upgradeSnapshot()
	if snap.Done != 1 || snap.Total != 4 || findSnapItem(snap, "node-a").Status != upgradeStatusDone {
		t.Fatalf("after node-a reconnect: snap = %+v", snap)
	}

	// 4) node-c fails with 502 checksum mismatch -> explicit failed + reason.
	recC := httptest.NewRecorder()
	srv.forward(recC, httptest.NewRequest(http.MethodPost, "/api/update?machine=node-c&tag="+newVer, nil), "node-c", "/api/update", nil, nil)
	snap = srv.upgradeSnapshot()
	itC := findSnapItem(snap, "node-c")
	if itC == nil || itC.Status != upgradeStatusFailed || itC.Error != "checksum mismatch" || snap.Failed != 1 {
		t.Fatalf("after node-c 502: item=%+v snap=%+v", itC, snap)
	}

	// 5) Retry node-c -> succeeds and reconnects on newVer -> 2/4, 0 failed.
	failC.Store(false)
	recCRetry := httptest.NewRecorder()
	srv.forward(recCRetry, httptest.NewRequest(http.MethodPost, "/api/update?machine=node-c&tag="+newVer, nil), "node-c", "/api/update", nil, nil)
	srv.herdr.mu.Lock()
	machines["node-c"].Version = newVer
	machines["node-c"].epoch = 2
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-c")
	snap = srv.upgradeSnapshot()
	if snap.Done != 2 || snap.Failed != 0 || findSnapItem(snap, "node-c").Status != upgradeStatusDone {
		t.Fatalf("after node-c retry: snap=%+v", snap)
	}

	// 6) node-d and Hub finish -> 4/4 all_done=true.
	recD := httptest.NewRecorder()
	srv.forward(recD, httptest.NewRequest(http.MethodPost, "/api/update?machine=node-d&tag="+newVer, nil), "node-d", "/api/update", nil, nil)
	srv.herdr.mu.Lock()
	machines["node-d"].Version = newVer
	machines["node-d"].epoch = 2
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-d")

	version = newVer
	srv.onMachineUpgradeReconcile("")
	snap = srv.upgradeSnapshot()
	if snap == nil || !snap.AllDone || snap.Running || snap.Done != 4 || snap.Total != 4 {
		t.Fatalf("after all 4 done: snap=%+v", snap)
	}

	// 7) Dismiss clears finished wave across all clients.
	disRec := httptest.NewRecorder()
	srv.dismissUpgradeProgress(disRec, httptest.NewRequest(http.MethodPost, "/api/update/dismiss", nil))
	if disRec.Code != 200 {
		t.Fatalf("dismiss status = %d: %s", disRec.Code, disRec.Body.String())
	}
	if got := srv.upgradeSnapshot(); got != nil {
		t.Fatalf("after dismiss: snap = %+v, want nil", got)
	}
}

func TestUpgradeProgress_HubRestartRecoveryFromSQLite(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, _ := newUpgradeProgressTestServer(t, oldVer)

	// Simulate Hub selfUpdate downloading -> restarting (persists to SQLite kv).
	dir := t.TempDir()
	exe := filepath.Join(dir, "duomu")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho duomu "+oldVer+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	newScript := "#!/bin/sh\necho duomu " + newVer + "\n"
	sum := sha256.Sum256([]byte(newScript))
	asset := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	var relSrv *httptest.Server
	relSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/" + newVer + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
		case "/releases/download/" + newVer + "/" + asset:
			_, _ = w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	defer relSrv.Close()

	origURL, origExe, origExec := releaseRepoURL, executablePath, execUpdated
	releaseRepoURL = relSrv.URL
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(string) {}
	t.Cleanup(func() {
		releaseRepoURL, executablePath, execUpdated = origURL, origExe, origExec
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	rec := httptest.NewRecorder()
	srv.selfUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update?tag="+newVer, nil))
	if rec.Code != 200 {
		t.Fatalf("selfUpdate = %d: %s", rec.Code, rec.Body.String())
	}
	beforeRestart := srv.upgradeSnapshot()
	if beforeRestart == nil || !beforeRestart.Running || findSnapItem(beforeRestart, "").Status != upgradeStatusRestarting {
		t.Fatalf("before Hub restart: snap=%+v", beforeRestart)
	}

	// Case A: New Hub process boots on SAME SQLite DB running newVer -> Hub immediately "done", NOT stuck in running!
	version = newVer
	clock.Advance(4 * time.Second)
	srvNew := withTestSuper(&Server{herdr: srv.herdr, auths: srv.auths}, srv.currentSuper())
	afterOK := srvNew.upgradeSnapshot()
	if afterOK == nil || !afterOK.Running || !afterOK.BetweenSteps || afterOK.Done != 1 || afterOK.Total != 4 {
		t.Fatalf("after Hub booted on newVer (3 nodes waiting): snap=%+v, want done=1/4 running=true between_steps=true", afterOK)
	}
	if got := findSnapItem(afterOK, "").Status; got != upgradeStatusDone {
		t.Fatalf("Hub status after reboot on newVer = %q, want done", got)
	}

	// Case B: Suppose Hub rebooted STILL running oldVer -> Hub becomes "failed" (version_unchanged), never stuck!
	savePersistedUpgradeState(srv.supDB(), &persistedUpgradeState{
		TargetVersion: newVer,
		StartedAt:     clock.Now(),
		UpdatedAt:     clock.Now(),
		Items: []MachineUpgradeItem{
			{ID: "", Name: "hub-primary", Local: true, Phase: 1, FromVersion: oldVer, Version: oldVer, Status: upgradeStatusRestarting, Deadline: clock.Now().Add(hubRestartClientGrace)},
			{ID: "node-a", Name: "node-alpha", Local: false, Phase: 2, FromVersion: oldVer, Version: oldVer, Status: upgradeStatusDownloading, UpdatedAt: clock.Now()},
		},
	})
	version = oldVer
	srvRolledBack := withTestSuper(&Server{herdr: srv.herdr, auths: srv.auths}, srv.currentSuper())
	afterFail := srvRolledBack.upgradeSnapshot()
	if afterFail == nil || afterFail.Running || afterFail.Failed != 2 {
		t.Fatalf("after Hub reboot on oldVer: snap=%+v, want running=false failed=2", afterFail)
	}
	if it := findSnapItem(afterFail, ""); it.Status != upgradeStatusFailed || it.ErrorCode != upgradeErrVersionUnchanged {
		t.Fatalf("Hub item after unchanged reboot = %+v", it)
	}
	if it := findSnapItem(afterFail, "node-a"); it.Status != upgradeStatusFailed || it.ErrorCode != upgradeErrHubRestarted {
		t.Fatalf("in-flight downloading node after Hub reboot = %+v", it)
	}
}

func TestUpgradeProgress_RestartTimeoutOldVersionReconnectAndRace(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, machines := newUpgradeProgressTestServer(t, oldVer)

	// 1) Node restarting past 90s grace transitions cleanly to failed (timeout).
	srv.beginMachineUpgrade("node-a", newVer)
	srv.markMachineUpgradeRestarting("node-a", newVer)
	srv.herdr.mu.Lock()
	machines["node-a"].Online = false
	srv.herdr.mu.Unlock()

	clock.Advance(nodeUpgradeGrace - time.Second)
	if got := findSnapItem(srv.upgradeSnapshot(), "node-a").Status; got != upgradeStatusRestarting {
		t.Fatalf("at 89s node-a status = %q, want restarting", got)
	}
	clock.Advance(time.Second)
	itA := findSnapItem(srv.upgradeSnapshot(), "node-a")
	if itA.Status != upgradeStatusFailed || itA.ErrorCode != upgradeErrTimeout {
		t.Fatalf("at 90s node-a item = %+v, want failed/timeout", itA)
	}

	// 2) Node reconnects on newer tunnel epoch STILL running old version -> failed (version_unchanged).
	srv.beginMachineUpgrade("node-c", newVer)
	srv.markMachineUpgradeRestarting("node-c", newVer)
	srv.herdr.mu.Lock()
	machines["node-c"].epoch = 2
	machines["node-c"].Version = oldVer
	machines["node-c"].Online = true
	srv.herdr.mu.Unlock()
	srv.onMachineUpgradeReconcile("node-c")
	itC := findSnapItem(srv.upgradeSnapshot(), "node-c")
	if itC.Status != upgradeStatusFailed || itC.ErrorCode != upgradeErrVersionUnchanged {
		t.Fatalf("node-c reconnected on oldVer: item = %+v, want failed/version_unchanged", itC)
	}

	// 3) Concurrent reads/writes under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if idx%2 == 0 {
					_ = srv.upgradeSnapshot()
				} else {
					srv.onMachineUpgradeReconcile("node-a")
				}
			}
		}(i)
	}
	wg.Wait()
}

// TestHubRestartBootGraceKeepsTotalStable verifies that right after Hub
// restarts, remote nodes trickle back in over ~6s, yet SSE state.machines,
// /api/ha/status, and /api/version keep the full fleet total stable (showing
// not-yet-reconnected nodes as reconnecting, keeping pre-existing skipped
// offline nodes offline, and expiring missing nodes to offline at 15s).
func TestHubRestartBootGraceKeepsTotalStable(t *testing.T) {
	const oldVer = "v2026.1229.17"
	const newVer = "v2026.1229.18"
	srv, clock, _, _ := newUpgradeProgressTestServer(t, oldVer)

	// Record an active upgrade wave where Hub upgraded and node-b was already offline (skipped).
	srv.beginMachineUpgrade("", newVer)
	srv.markMachineUpgradeRestarting("", newVer)

	// Simulate fresh Hub process after syscall.Exec: SAME SQLite DB & auths,
	// but herdr.remote starts completely empty while nodes reconnect one by one.
	version = newVer
	clock.Advance(3 * time.Second)
	bootTime := clock.Now()
	sched := &fakeExpirySched{}
	freshHerdr := newHerdr("", "hub-primary", t.TempDir())
	freshHerdr.local.Version = newVer
	freshSup := &Super{db: srv.currentSuper().db, st: &State{}, nowFn: clock.Now}
	freshSrv := withTestSuper(&Server{herdr: freshHerdr, auths: srv.auths, bootAt: bootTime}, freshSup)
	freshSup.s = freshSrv
	freshSrv.connExpiry.afterFunc = sched.AfterFunc
	freshSrv.ha = newHAManager(freshSrv, srv.currentSuper().db, t.TempDir(), HAOptions{})

	// t+1s after Hub reboot: 0 remote nodes attached yet, but total MUST stay 5!
	clock.Advance(time.Second)
	snap := freshSrv.upgradeSnapshot()
	if snap == nil || snap.Done != 1 || snap.Total != 4 || !snap.Running || !snap.BetweenSteps {
		t.Fatalf("post-boot upgradeSnapshot = %+v, want done=1 total=4 running=true between_steps=true", snap)
	}
	ms := freshSrv.stateMachines(clock.Now())
	if len(ms) != 5 {
		t.Fatalf("post-boot stateMachines count = %d, want 5 (never shrinks to 1): %+v", len(ms), ms)
	}
	byID := map[string]Machine{}
	for _, m := range ms {
		id := m.ID
		if m.Local {
			id = ""
		}
		byID[id] = m
	}
	if byID[""].ConnState != connStateOnline {
		t.Fatalf("primary conn_state = %q, want online", byID[""].ConnState)
	}
	for _, id := range []string{"node-a", "node-c", "node-d"} {
		if byID[id].ConnState != connStateReconnecting {
			t.Fatalf("%s at t+1s conn_state = %q, want reconnecting", id, byID[id].ConnState)
		}
	}
	if byID["node-b"].ConnState != connStateOffline {
		t.Fatalf("pre-offline node-b conn_state = %q, want offline (not falsely reconnecting)", byID["node-b"].ConnState)
	}

	// /api/ha/status and /api/version must agree on the exact same 5-machine total & states.
	haSt := freshSrv.ha.Status()
	if len(haSt.Machines) != 4 {
		t.Fatalf("ha.Status remote machines = %d, want 4", len(haSt.Machines))
	}
	rec := httptest.NewRecorder()
	freshSrv.getVersion(rec, httptest.NewRequest(http.MethodGet, "/api/version", nil))
	var verResp struct {
		Machines []versionMachine `json:"machines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &verResp); err != nil {
		t.Fatalf("decode /api/version: %v", err)
	}
	if len(verResp.Machines) != 5 {
		t.Fatalf("/api/version machines = %d, want 5", len(verResp.Machines))
	}

	// t+3s: node-a reconnects -> total stays 5, node-a flips online, node-c/d stay reconnecting.
	clock.Advance(2 * time.Second)
	freshHerdr.attach(&Machine{ID: "node-a", Name: "node-alpha", Online: true, Version: oldVer})
	freshSup.nodeConnected("node-a", "node-alpha", 1, clock.Now())
	ms2 := freshSrv.stateMachines(clock.Now())
	if len(ms2) != 5 {
		t.Fatalf("after node-a reconnect, stateMachines = %d, want 5", len(ms2))
	}
	for _, m := range ms2 {
		if m.ID == "node-a" && m.ConnState != connStateOnline {
			t.Fatalf("node-a after reconnect = %q, want online", m.ConnState)
		}
		if (m.ID == "node-c" || m.ID == "node-d") && m.ConnState != connStateReconnecting {
			t.Fatalf("%s before expiry = %q, want reconnecting", m.ID, m.ConnState)
		}
	}

	// t+15s: boot grace expires -> remaining unattached nodes flip to offline
	// in /api/ha/status and stop being padded into stateMachines (P2-5).
	clock.Advance(nodeReconnectGrace)
	if len(sched.fires) == 0 {
		t.Fatal("expected __hub_boot__ expiry timer to be scheduled")
	}
	sched.FireLast()
	ms3 := freshSrv.stateMachines(clock.Now())
	if len(ms3) != 2 {
		t.Fatalf("after boot grace expiry, stateMachines = %d, want 2 (hub + reconnected node-a): %+v", len(ms3), ms3)
	}
	haSt3 := freshSrv.ha.Status()
	for _, m := range haSt3.Machines {
		if (m.ID == "node-c" || m.ID == "node-d") && m.ConnState != connStateOffline {
			t.Fatalf("%s after 15s boot grace in ha.Status = %q, want offline", m.ID, m.ConnState)
		}
	}
}
