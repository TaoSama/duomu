package duomu

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const (
	testHARecheck = "/api/ha/router/verify"
	recoveryTask  = "memory/tasks/queued.md"
	recoveryNote  = "memory/notes/keep.md"
)

// Reboot after an actual promotion so the installed inventory, DB and
// standby snapshot come from one generation.
func promotedRouterFixture(t *testing.T, extra ...string) (*testHAHub, *Super) {
	t.Helper()
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), recoveryTask, []byte("queued"))
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("before"))
	for _, path := range extra {
		writeTestFile(t, a.routerDir(), path, []byte("queued"))
	}
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	stopRouterDeletionWatch(b.routerDir())
	return r.standby, b
}

func restartTestRouter(t *testing.T, b *testHAHub) HARouterStatus {
	t.Helper()
	m := newHAManager(b.srv, b.ha.db, b.dir, b.ha.opts)
	m.nowFn = b.ha.nowFn
	b.ha, b.srv.ha = m, m
	if m.Role() != "primary" || !m.AcceptsBusinessWrites() {
		t.Fatalf("missing active lease: %+v", m.Status())
	}
	return m.Status().Router
}

func TestHARouterRecoveryAfterOfflineArchive(t *testing.T) {
	b, sp := promotedRouterFixture(t)
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.Rename(filepath.Join(sp.routerDir(), recoveryTask), filepath.Join(sp.routerDir(), done)); err != nil {
		t.Fatal(err)
	}
	if st := restartTestRouter(t, b); !st.ReadOnly {
		t.Fatalf("unexpected deletion authority: %+v", st)
	}
	post := func(name string, want int) map[string]any {
		t.Helper()
		code, res := b.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": name})
		if code != want {
			t.Fatalf("confirm %q: %d %+v, want %d", name, code, res, want)
		}
		return res
	}
	if res := post("", 409); res["archive"] != recoveryTask {
		t.Fatalf("missing repair path: %v", res)
	}
	post(recoveryNote, 409)
	writeTestFile(t, sp.routerDir(), done, []byte("different"))
	if res := post(recoveryTask, 409); res["archive"] != nil {
		t.Fatalf("offered unsafe archive: %+v", res)
	}
	if st := b.ha.Status().Router; !st.ReadOnly {
		t.Fatal("invalid archive unlocked router")
	}
	writeTestFile(t, sp.routerDir(), done, []byte("queued"))
	post(recoveryTask, 200)
	if st := b.ha.Status().Router; st.ReadOnly || !st.Verified || st.Error != "" {
		t.Fatalf("recheck: %+v", st)
	}
	stopRouterDeletionWatch(sp.routerDir())
	if st := restartTestRouter(t, b); st.ReadOnly || !st.Verified {
		t.Fatalf("restart: %+v", st)
	}
	treeFile(t, b.dir, done, []byte("queued"))
	if _, err := os.Stat(filepath.Join(sp.routerDir(), recoveryTask)); !os.IsNotExist(err) {
		t.Fatalf("source resurrected: %v", err)
	}
	mustSyncRouter(t, sp)
	treeFile(t, filepath.Dir(nodeRouterDir()), done, []byte("queued"))
	if _, err := os.Stat(filepath.Join(nodeRouterDir(), recoveryTask)); !os.IsNotExist(err) {
		t.Fatalf("node source resurrected: %v", err)
	}
}

func TestHARouterRecoveryManualRestore(t *testing.T) {
	b, sp := promotedRouterFixture(t)
	if err := os.Remove(filepath.Join(sp.routerDir(), recoveryNote)); err != nil {
		t.Fatal(err)
	}
	if st := restartTestRouter(t, b); !st.ReadOnly {
		t.Fatal("expected read-only")
	}
	if code, res := b.doJSON(t, "POST", testHARecheck, map[string]any{}); code != 409 || res["archive"] != nil {
		t.Fatalf("unsafe recheck: %d %v", code, res)
	}
	writeTestFile(t, sp.routerDir(), recoveryNote, []byte("recovered"))
	nodeToken := b.addWorkingMachine("verify-node", "verify-node", "linux/amd64", false, nil)
	if code, res := b.doJSONWithBearer(t, "POST", testHARecheck, nodeToken, map[string]any{}); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("node: %d %v", code, res)
	}
	if code, res := b.doJSON(t, "POST", testHARecheck, map[string]any{}); code != 200 {
		t.Fatalf("restore: %d %v", code, res)
	}
	treeFile(t, b.dir, recoveryNote, []byte("recovered"))
}

func TestHARouterRecoveryIntentMatchesGeneration(t *testing.T) {
	b, sp := promotedRouterFixture(t)
	snap, err := readHARouterSnapshot(t.Context(), b.ha.standbySnapPath, b.ha.standbySnapEpoch, b.ha.standbySyncSeq)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, sp.routerDir(), recoveryNote, []byte("newer"))
	other, err := encodeHARouterTree(map[string]routerFile{"foreign.md": {Data: []byte("foreign")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveHARouterState(b.dir, haRouterIntentName, other); err != nil {
		t.Fatal(err)
	}
	if st := restartTestRouter(t, b); !st.ReadOnly {
		t.Fatal("foreign recovery released lock")
	}
	if _, err := os.Stat(filepath.Join(sp.routerDir(), "foreign.md")); !os.IsNotExist(err) {
		t.Fatalf("replayed foreign snapshot: %v", err)
	}
	if err := saveHARouterState(b.dir, haRouterIntentName, snap.data); err != nil {
		t.Fatal(err)
	}
	if st := restartTestRouter(t, b); st.ReadOnly || !st.Verified {
		t.Fatalf("same generation failed recovery: %+v", st)
	}
	treeFile(t, b.dir, recoveryNote, []byte("newer"))
	if _, err := os.Stat(filepath.Join(b.dir, haRouterIntentName)); !os.IsNotExist(err) {
		t.Fatalf("pending intent: %v", err)
	}
}

func TestHARouterRecoveryLegacyStandbyNotSynced(t *testing.T) {
	h := newTestHAHub(t, "standby", "master", HAOptions{Standby: true, PeerToken: "peer"})
	h.ha.mu.Lock()
	h.ha.standbySyncAt = h.ha.now()
	h.ha.standbySnapSHA = "legacy"
	h.ha.standbySnapEpoch = h.ha.cfg.Lease.Epoch
	h.ha.mu.Unlock()
	code, res := h.doJSONWithBearer(t, "GET", "/api/ha/health", "peer", nil)
	if code != 200 || res["synced"] != false || res["sync_lag_sec"] != float64(-1) {
		t.Fatalf("health: %d %+v", code, res)
	}
	if code, _ := h.doJSON(t, "POST", testHARecheck, map[string]any{}); code != 409 {
		t.Fatalf("standby verify: %d", code)
	}
}

func TestHARouterRecoveryConfirmsOnlyOneArchive(t *testing.T) {
	const other = "memory/tasks/second.md"
	b, sp := promotedRouterFixture(t, other)
	for _, p := range []string{recoveryTask, other} {
		if err := os.Rename(filepath.Join(sp.routerDir(), p), filepath.Join(sp.routerDir(), "memory", taskArchivePath(p))); err != nil {
			t.Fatal(err)
		}
	}
	if st := restartTestRouter(t, b); !st.ReadOnly {
		t.Fatal("archive bypassed recovery")
	}
	if code, res := b.doJSON(t, "POST", testHARecheck, map[string]string{"confirm_archive": recoveryTask}); code != 409 || res["archive"] != other {
		t.Fatalf("second archive: %d %v", code, res)
	}
	stopRouterDeletionWatch(sp.routerDir())
	if st := restartTestRouter(t, b); !st.ReadOnly {
		t.Fatal("one confirmation authorized two archives")
	}
	if code, res := b.doJSON(t, "POST", testHARecheck, map[string]string{"confirm_archive": other}); code != 200 {
		t.Fatalf("second confirmation: %d %v", code, res)
	}
}

func TestHARouterRecoveryReloadRejectsOtherGeneration(t *testing.T) {
	b, sp := promotedRouterFixture(t)
	snap, err := readHARouterSnapshot(t.Context(), b.ha.standbySnapPath, b.ha.standbySnapEpoch, b.ha.standbySyncSeq)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := encodeHARouterTree(map[string]routerFile{"foreign.md": {Data: []byte("foreign")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := readHARouterState(b.dir, haRouterBaseName)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveHARouterState(b.dir, haRouterIntentName, foreign); err != nil {
		t.Fatal(err)
	}
	snap.origin, err = encodeHARouterTree(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.srv.reloadWithRouterSnapshot(b.ha.standbySnapPath, b.ha.standbySnapSHA, snap); err == nil {
		t.Error("replayed a different generation")
	}
	if _, err := os.Stat(filepath.Join(sp.routerDir(), "foreign.md")); !os.IsNotExist(err) {
		t.Fatalf("foreign file installed: %v", err)
	}
	for name, want := range map[string][]byte{haRouterBaseName: base, haRouterIntentName: foreign} {
		if got, err := readHARouterState(b.dir, name); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("unexpected change to %s: %v", name, err)
		}
	}
}
