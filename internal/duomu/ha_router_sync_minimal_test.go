package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func copyRouterDir(t *testing.T, src, dst string, preserveMod bool) {
	t.Helper()
	if err := os.MkdirAll(dst, 0700); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil || rel == "." {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(target, data, 0600); err != nil {
			return err
		}
		if preserveMod {
			return os.Chtimes(target, info.ModTime(), info.ModTime())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func replaceDirWithBackup(t *testing.T, target, backup string, preserveMod bool) {
	t.Helper()
	tmp := target + ".replace-" + randomToken()
	old := target + ".old-" + randomToken()
	copyRouterDir(t, backup, tmp, preserveMod)
	if err := os.Rename(target, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, target); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
}

func standbyReplicaDir(t *testing.T, standby *testHAHub) string {
	t.Helper()
	st := standby.ha.Status().Router
	if !st.Verified || st.Digest == "" {
		t.Fatalf("standby has no verified router replica: %+v", st)
	}
	return filepath.Join(standby.dir, haStandbySubdir, "router", st.Digest)
}

func readTreeFilesMap(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertTreesEqual(t *testing.T, labelA string, a map[string][]byte, labelB string, b map[string][]byte) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("%s (%d files) != %s (%d files)", labelA, len(a), labelB, len(b))
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok {
			t.Fatalf("missing file %q in %s (present in %s)", k, labelB, labelA)
		}
		if !bytes.Equal(va, vb) {
			t.Fatalf("content mismatch for %q: %s=%q vs %s=%q", k, labelA, va, labelB, vb)
		}
	}
}

func restartTestPrimary(t *testing.T, h *testHAHub) HARouterStatus {
	t.Helper()
	m := newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
	m.nowFn = h.ha.nowFn
	h.ha, h.srv.ha = m, m
	if err := m.ArbitrateLeaseOnce(t.Context()); err != nil {
		t.Fatalf("boot arbitration failed: %v", err)
	}
	if m.Role() != "primary" || !m.AcceptsBusinessWrites() {
		t.Fatalf("missing active lease: %+v", m.Status())
	}
	return m.Status().Router
}

func snapshotSyncHTTPStatus(t *testing.T, primary, standby *testHAHub) int {
	t.Helper()
	standby.ha.mu.RLock()
	peerTok := standby.ha.peerTokenVal
	standby.ha.mu.RUnlock()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, primary.ts.URL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(haPeerTokenHeader, peerTok)
	req.Header.Set(haRouterCapabilityHeader, haRouterCapability)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func waitRouterTombstone(t *testing.T, routerDir, rel string, wantPresent bool) {
	t.Helper()
	waitFor(t, fmt.Sprintf("tombstone %s present=%v", rel, wantPresent), func() bool {
		b, err := os.ReadFile(routerDeletionFile(routerDir))
		if err != nil {
			return false
		}
		var j routerRemovalJournal
		if json.Unmarshal(b, &j) != nil {
			return false
		}
		_, ok := j.Deleted[rel]
		return ok == wantPresent
	})
}

// Required test 1: offline archive followed by editing another file; verify recovers sync.
func TestHASyncMinimal_OfflineArchiveThenEditThenVerifyRecoversSync(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-body"))
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("note-v1"))
	mustSyncRouter(t, a)
	r.pair(t)
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("initial standby pull failed")
	}

	// Simulate an offline archive across a restart on a never-failed-over primary.
	stopRouterDeletionWatch(a.routerDir())
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
		t.Fatal(err)
	}
	startRouterDeletionWatch(a.routerDir())

	st := restartTestPrimary(t, r.primary)
	if st.ReadOnly {
		t.Fatalf("never-failed-over primary should stay writable on restart: %+v", st)
	}

	// Edit another file after the offline archive.
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("note-v2-edited"))

	// Sync fails until archive is confirmed via /api/ha/router/verify.
	if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull unexpectedly succeeded without archive confirmation")
	}
	st = r.primary.ha.Status().Router
	if st.ReadOnly || st.Error == "" {
		t.Fatalf("expected writable primary with sync error, got %+v", st)
	}

	code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
	if code != http.StatusConflict || res["archive"] != recoveryTask {
		t.Fatalf("verify prompt: code=%d res=%+v, want 409 with archive=%q", code, res, recoveryTask)
	}
	code, res = r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
	if code != http.StatusOK {
		t.Fatalf("confirm_archive failed after offline archive + edit: code=%d res=%+v", code, res)
	}
	if st = r.primary.ha.Status().Router; st.ReadOnly || st.Error != "" {
		t.Fatalf("expected clean router status after verify, got %+v", st)
	}

	if got := snapshotSyncHTTPStatus(t, r.primary, r.standby); got != http.StatusOK {
		t.Fatalf("snapshot sync status after verify = %d, want 200", got)
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull failed after verify")
	}
	checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-body"))
	checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("note-v2-edited"))
	if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), recoveryTask)); !os.IsNotExist(err) {
		t.Fatalf("archived source still present on standby: %v", err)
	}
}

// Required test 2: replace directory with identical copy then edit before syncing;
// sync returns HTTP 200 and primary<->standby failover succeeds.
func TestHASyncMinimal_ReplaceDirWithIdenticalCopyThenEditSyncs200AndFailovers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		subDir string
	}{
		{name: "subdir_memory_tasks", subDir: "memory/tasks"},
		{name: "whole_router_dir", subDir: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHARouterRig(t)
			a := r.primary.srv.currentSuper()
			const openTask = "memory/tasks/open.md"
			writeTestFile(t, a.routerDir(), openTask, []byte("open-v1"))
			writeTestFile(t, a.routerDir(), recoveryNote, []byte("keep-v1"))
			mustSyncRouter(t, a)
			r.pair(t)
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("initial pull failed")
			}

			target := a.routerDir()
			if tc.subDir != "" {
				target = filepath.Join(a.routerDir(), tc.subDir)
			}
			backup := filepath.Join(t.TempDir(), "identical-copy")
			copyRouterDir(t, target, backup, true)

			if tc.subDir == "" {
				stopRouterDeletionWatch(a.routerDir())
			}
			replaceDirWithBackup(t, target, backup, true)
			if tc.subDir == "" {
				startRouterDeletionWatch(a.routerDir())
			}

			// Edit immediately after replacing the directory, BEFORE any sync.
			writeTestFile(t, a.routerDir(), openTask, []byte("open-v2-after-replace"))

			if got := snapshotSyncHTTPStatus(t, r.primary, r.standby); got != http.StatusOK {
				t.Fatalf("snapshot sync HTTP status = %d, want 200 (router=%+v)", got, r.primary.ha.Status().Router)
			}
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatalf("standby pull failed after identical-copy replace + edit: %+v", r.primary.ha.Status().Router)
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("open-v2-after-replace"))

			// Failover to standby and failback to primary.
			b := r.switchTo(t, r.standby, true)
			mustSyncRouter(t, b)
			checkHandoverFile(t, b.routerDir(), openTask, []byte("open-v2-after-replace"))
			checkHandoverFile(t, r.node, openTask, []byte("open-v2-after-replace"))

			writeTestFile(t, b.routerDir(), recoveryNote, []byte("keep-v2-on-standby"))
			mustSyncRouter(t, b)
			a = r.switchTo(t, r.primary, true)
			mustSyncRouter(t, a)
			checkHandoverFile(t, a.routerDir(), openTask, []byte("open-v2-after-replace"))
			checkHandoverFile(t, a.routerDir(), recoveryNote, []byte("keep-v2-on-standby"))
		})
	}
}

// Required test 3: restoring an old backup and confirming an archive returns HTTP 409.
func TestHASyncMinimal_OldBackupThenConfirmArchiveReturns409(t *testing.T) {
	t.Run("promoted_hub_read_only", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-body"))
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("note-v1-old"))
		mustSyncRouter(t, a)
		r.pair(t)

		// Promote standby so it holds ha-router-base and becomes read-only on missing task.
		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)

		// Backdate v1 files and capture backup with preserved mtime (as cp -a / tar does).
		oldMod := time.Now().Add(-10 * time.Second)
		for _, rel := range []string{recoveryTask, recoveryNote} {
			if err := os.Chtimes(filepath.Join(b.routerDir(), rel), oldMod, oldMod); err != nil {
				t.Fatal(err)
			}
		}
		v1Backup := filepath.Join(t.TempDir(), "router-v1")
		copyRouterDir(t, b.routerDir(), v1Backup, true)

		// Advance note to v2 and publish so ha-router-published records v2 with current ctime.
		writeTestFile(t, b.routerDir(), recoveryNote, []byte("note-v2-newer"))
		mustSyncRouter(t, b)
		if snap, _, err := r.standby.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0); err != nil {
			t.Fatalf("publish v2 snapshot failed: %v", err)
		} else {
			snap.cleanup()
		}

		// Offline: overwrite router/ with old v1 backup (preserved old mtime) and archive task.
		stopRouterDeletionWatch(b.routerDir())
		replaceDirWithBackup(t, b.routerDir(), v1Backup, true)
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(b.routerDir(), recoveryTask), filepath.Join(b.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		startRouterDeletionWatch(b.routerDir())

		st := restartTestRouter(t, r.standby)
		if !st.ReadOnly {
			t.Fatalf("expected read-only promoted hub after offline archive, got %+v", st)
		}

		// Confirming the archive MUST fail with 409 because recoveryNote was rolled back to v1.
		code, res := r.standby.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
		if code != http.StatusConflict {
			t.Fatalf("confirm_archive accepted old backup overwrite: code=%d res=%+v, want 409", code, res)
		}
		if !strings.Contains(fmt.Sprint(res["error"]), "older copy") {
			t.Fatalf("expected older copy error, got %+v", res)
		}
	})

	t.Run("writable_primary_never_failed_over", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-body"))
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("note-v1-old"))
		oldMod := time.Now().Add(-10 * time.Second)
		for _, rel := range []string{recoveryTask, recoveryNote} {
			if err := os.Chtimes(filepath.Join(a.routerDir(), rel), oldMod, oldMod); err != nil {
				t.Fatal(err)
			}
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v1 pull failed")
		}
		v1Backup := filepath.Join(t.TempDir(), "router-v1")
		copyRouterDir(t, a.routerDir(), v1Backup, true)

		// Advance primary & standby to v2.
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("note-v2-newer"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v2 pull failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("note-v2-newer"))

		// Offline: overwrite router/ with v1 backup (preserving mtime) and archive task.
		stopRouterDeletionWatch(a.routerDir())
		replaceDirWithBackup(t, a.routerDir(), v1Backup, true)
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		startRouterDeletionWatch(a.routerDir())
		restartTestPrimary(t, r.primary)

		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("standby pull unexpectedly succeeded without archive confirmation")
		}
		code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
		if code != http.StatusConflict {
			t.Fatalf("confirm_archive accepted old backup overwrite: code=%d res=%+v, want 409", code, res)
		}
		if !strings.Contains(fmt.Sprint(res["error"]), "older copy") {
			t.Fatalf("expected older copy error, got %+v", res)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("standby pull succeeded after rejected confirm_archive")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("note-v2-newer"))
	})
}

// Required test 4: archive, reopen, and re-archive with interleaved sync never stops syncing.
func TestHASyncMinimal_ArchiveReopenReArchiveWithInterleavedSync(t *testing.T) {
	t.Run("interleaved_sync_and_empty_tasks_dir", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		done := "memory/" + taskArchivePath(recoveryTask)
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-v1"))
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("keep"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(a.routerDir(), recoveryTask)
		dst := filepath.Join(a.routerDir(), done)

		// Round 1: archive -> sync (empties memory/tasks/) -> reopen -> sync -> re-archive -> sync.
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), recoveryTask, true)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("round 1 archive sync failed: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-v1"))
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), recoveryTask)); !os.IsNotExist(err) {
			t.Fatalf("round 1: source still on standby")
		}

		// Reopen while memory/tasks/ was empty after sync: tombstone must clear on recreate.
		if err := os.Rename(dst, src); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), recoveryTask, false)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("round 1 reopen sync failed: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryTask, []byte("task-v1"))

		// Re-archive -> sync.
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), recoveryTask, true)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("round 1 re-archive sync failed: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-v1"))

		// Round 2: reopen -> re-archive WITHOUT an intermediate sync, then sync.
		if err := os.Rename(dst, src); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), recoveryTask, false)
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), recoveryTask, true)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("round 2 reopen->re-archive sync failed: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-v1"))
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), recoveryTask)); !os.IsNotExist(err) {
			t.Fatalf("round 2: source still on standby")
		}
	})

	t.Run("promoted_hub_two_rounds_then_restart", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		done := "memory/" + taskArchivePath(recoveryTask)
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("promoted-task"))
		mustSyncRouter(t, a)
		r.pair(t)

		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}

		src := filepath.Join(b.routerDir(), recoveryTask)
		dst := filepath.Join(b.routerDir(), done)
		for round := 1; round <= 2; round++ {
			if round == 1 {
				if err := os.Rename(src, dst); err != nil {
					t.Fatal(err)
				}
				waitRouterTombstone(t, b.routerDir(), recoveryTask, true)
			}
			if err := os.Rename(dst, src); err != nil {
				t.Fatal(err)
			}
			waitRouterTombstone(t, b.routerDir(), recoveryTask, false)
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
			waitRouterTombstone(t, b.routerDir(), recoveryTask, true)
		}

		stopRouterDeletionWatch(b.routerDir())
		startRouterDeletionWatch(b.routerDir())
		if st := restartTestRouter(t, r.standby); st.ReadOnly || !st.Verified || st.Error != "" {
			t.Fatalf("promoted hub mis-locked on restart after archive->reopen->re-archive: %+v", st)
		}

		a = r.switchTo(t, r.primary, true)
		mustSyncRouter(t, a)
		checkHandoverFile(t, a.routerDir(), done, []byte("promoted-task"))
		if _, err := os.Stat(filepath.Join(a.routerDir(), recoveryTask)); !os.IsNotExist(err) {
			t.Fatalf("archived source resurrected after failback: %v", err)
		}
	})
}

// Applicable kept test from earlier branch: writable primary verify flow.
func TestHASyncMinimal_WritablePrimaryCanVerifyAndRecover(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-body"))
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("keep-body"))
	mustSyncRouter(t, a)
	r.pair(t)
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("initial standby pull failed")
	}

	stopRouterDeletionWatch(a.routerDir())
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
		t.Fatal(err)
	}
	startRouterDeletionWatch(a.routerDir())

	st := restartTestPrimary(t, r.primary)
	if st.ReadOnly {
		t.Fatalf("never-failed-over primary should stay writable on restart: %+v", st)
	}
	if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull unexpectedly succeeded without archive confirmation")
	}
	st = r.primary.ha.Status().Router
	if st.ReadOnly || st.Error == "" {
		t.Fatalf("expected writable primary with sync error, got %+v", st)
	}

	code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
	if code != http.StatusConflict || res["archive"] != recoveryTask {
		t.Fatalf("verify on writable primary: code=%d res=%+v, want 409 with archive=%q", code, res, recoveryTask)
	}
	code, res = r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
	if code != http.StatusOK {
		t.Fatalf("confirm_archive on writable primary failed: code=%d res=%+v", code, res)
	}
	if st = r.primary.ha.Status().Router; st.ReadOnly || st.Error != "" {
		t.Fatalf("expected clean router status after verify, got %+v", st)
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull failed after verify")
	}
	checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-body"))
}

// Applicable kept test from earlier branch: recreating a deleted file invalidates stale tombstone.
func TestHASyncMinimal_DeleteThenRecreateInvalidatesTombstone(t *testing.T) {
	t.Run("recreate_invalidates_tombstone_before_offline_loss", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const target = "memory/tasks/recreate.md"
		writeTestFile(t, a.routerDir(), target, []byte("v1"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		if err := os.Remove(filepath.Join(a.routerDir(), target)); err != nil {
			t.Fatal(err)
		}
		waitRouterTombstone(t, a.routerDir(), target, true)

		writeTestFile(t, a.routerDir(), target, []byte("v2"))
		waitRouterTombstone(t, a.routerDir(), target, false)

		stopRouterDeletionWatch(a.routerDir())
		if err := os.Remove(filepath.Join(a.routerDir(), target)); err != nil {
			t.Fatal(err)
		}
		if _, err := captureHARouterTree(t.Context(), r.primary.dir); err == nil {
			t.Fatal("offline loss of recreated file was silently accepted by stale tombstone")
		}
	})

	t.Run("recreate_after_published_delete_keeps_new_file_across_sync_and_failover", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const target = "memory/tasks/only-one.md"
		writeTestFile(t, a.routerDir(), target, []byte("v1"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		if err := os.Remove(filepath.Join(a.routerDir(), target)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("post-delete pull failed")
		}
		writeTestFile(t, a.routerDir(), target, []byte("v2-recreated"))
		waitRouterTombstone(t, a.routerDir(), target, false)

		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("pull after recreate failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), target, []byte("v2-recreated"))

		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)
		checkHandoverFile(t, b.routerDir(), target, []byte("v2-recreated"))
		checkHandoverFile(t, r.node, target, []byte("v2-recreated"))
	})
}

// 30-round real primary<->standby failover test with file-by-file comparison on every round.
func TestHASyncMinimal_Failover30RoundsFileByFile(t *testing.T) {
	r := newHARouterRig(t)
	activeHub := r.primary
	passiveHub := r.standby
	sp := activeHub.srv.currentSuper()

	writeTestFile(t, sp.routerDir(), "memory/notes/seed.md", []byte("round-0"))
	writeTestFile(t, sp.routerDir(), "memory/tasks/open.md", []byte("open-0"))
	mustSyncRouter(t, sp)
	r.pair(t)

	publishActive := func(t *testing.T, active, passive *testHAHub) bool {
		t.Helper()
		if passive.ha.Role() == "standby" {
			return passive.ha.standbyPullOnce(t.Context(), active.ts.URL)
		}
		snap, _, err := active.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
		if err != nil {
			return false
		}
		if snap.cleanup != nil {
			snap.cleanup()
		}
		return true
	}

	const rounds = 30
	for round := 1; round <= rounds; round++ {
		notePath := fmt.Sprintf("memory/notes/r%02d.md", round)
		taskPath := fmt.Sprintf("memory/tasks/t%02d.md", round)
		recreatePath := "memory/tasks/reusable.md"

		writeTestFile(t, sp.routerDir(), notePath, fmt.Appendf(nil, "note-round-%d", round))
		writeTestFile(t, sp.routerDir(), "memory/notes/seed.md", fmt.Appendf(nil, "round-%d", round))

		// Even rounds: archive a task (and every 6th round: archive -> reopen -> re-archive).
		if round%2 == 0 {
			writeTestFile(t, sp.routerDir(), taskPath, fmt.Appendf(nil, "task-%d", round))
			mustSyncRouter(t, sp)
			if !publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d pre-archive publish failed: %+v", round, activeHub.ha.Status().Router)
			}
			done := "memory/" + taskArchivePath(taskPath)
			src := filepath.Join(sp.routerDir(), taskPath)
			dst := filepath.Join(sp.routerDir(), done)
			if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
			if round%6 == 0 {
				waitRouterTombstone(t, sp.routerDir(), taskPath, true)
				if err := os.Rename(dst, src); err != nil {
					t.Fatal(err)
				}
				waitRouterTombstone(t, sp.routerDir(), taskPath, false)
				if err := os.Rename(src, dst); err != nil {
					t.Fatal(err)
				}
				waitRouterTombstone(t, sp.routerDir(), taskPath, true)
			}
		}

		// Every 3rd round: delete then recreate same path.
		if round%3 == 0 {
			writeTestFile(t, sp.routerDir(), recreatePath, fmt.Appendf(nil, "temp-%d", round))
			mustSyncRouter(t, sp)
			if err := os.Remove(filepath.Join(sp.routerDir(), recreatePath)); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, sp.routerDir(), recreatePath, fmt.Appendf(nil, "recreated-%d", round))
		}

		// Every 10th round: replace notes subdir with identical copy and edit before syncing.
		if round%10 == 0 {
			subRel := "memory/notes/sub"
			subFile := subRel + "/item.md"
			writeTestFile(t, sp.routerDir(), subFile, fmt.Appendf(nil, "sub-before-%d", round))
			mustSyncRouter(t, sp)
			if !publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d pre-replace publish failed", round)
			}
			subDir := filepath.Join(sp.routerDir(), subRel)
			cpDir := filepath.Join(t.TempDir(), fmt.Sprintf("sub-r%d", round))
			copyRouterDir(t, subDir, cpDir, true)
			replaceDirWithBackup(t, subDir, cpDir, true)
			writeTestFile(t, sp.routerDir(), subFile, fmt.Appendf(nil, "sub-after-%d", round))
		}

		mustSyncRouter(t, sp)
		expected := readTreeFilesMap(t, sp.routerDir())

		sp = r.switchTo(t, passiveHub, true)
		mustSyncRouter(t, sp)
		activeHub, passiveHub = passiveHub, activeHub

		gotHub := readTreeFilesMap(t, sp.routerDir())
		gotNode := readTreeFilesMap(t, r.node)
		assertTreesEqual(t, fmt.Sprintf("round%d-expected", round), expected, fmt.Sprintf("round%d-hub", round), gotHub)
		assertTreesEqual(t, fmt.Sprintf("round%d-expected", round), expected, fmt.Sprintf("round%d-node", round), gotNode)
		if !strings.EqualFold(string(gotHub["memory/notes/seed.md"]), fmt.Sprintf("round-%d", round)) {
			t.Fatalf("round %d seed mismatch: %q", round, gotHub["memory/notes/seed.md"])
		}
	}
}
