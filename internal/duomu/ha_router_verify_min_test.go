package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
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

func TestHAVerifyMin_WritablePrimaryCanVerifyAndRecover(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-body"))
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("keep-body"))
	mustSyncRouter(t, a)
	r.pair(t)
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("initial standby pull failed")
	}

	// Simulate an offline archive right across a restart on a never-failed-over primary.
	stopRouterDeletionWatch(a.routerDir())
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
		t.Fatal(err)
	}
	startRouterDeletionWatch(a.routerDir())

	// Never-failed-over primary must NOT be startup-locked (stays writable).
	st := restartTestPrimary(t, r.primary)
	if st.ReadOnly {
		t.Fatalf("never-failed-over primary should stay writable on restart: %+v", st)
	}
	// Sync attempt fails because archive happened offline without a deletion witness.
	if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull unexpectedly succeeded without archive confirmation")
	}
	st = r.primary.ha.Status().Router
	if st.ReadOnly {
		t.Fatalf("primary unexpectedly became read-only: %+v", st)
	}
	if st.Error == "" {
		t.Fatalf("expected router sync error on primary, got %+v", st)
	}

	// Writable primary MUST allow /api/ha/router/verify and prompt confirm_archive.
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

func TestHAVerifyMin_DeleteThenRecreateInvalidatesTombstone(t *testing.T) {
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

		// Delete while watched -> watcher writes tombstone to router-deletions.json.
		if err := os.Remove(filepath.Join(a.routerDir(), target)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "tombstone written", func() bool {
			b, err := os.ReadFile(routerDeletionFile(a.routerDir()))
			if err != nil {
				return false
			}
			var j routerRemovalJournal
			return json.Unmarshal(b, &j) == nil && j.Deleted[target].Previous != ""
		})

		// Recreate same path WITHOUT triggering a sync/scan first.
		writeTestFile(t, a.routerDir(), target, []byte("v2"))
		waitFor(t, "stale tombstone invalidated on recreate", func() bool {
			b, err := os.ReadFile(routerDeletionFile(a.routerDir()))
			if err != nil {
				return false
			}
			var j routerRemovalJournal
			return json.Unmarshal(b, &j) == nil && j.Deleted[target].Previous == ""
		})

		// Stop watcher and lose the recreated file offline -> must NOT be excused by old tombstone.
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

		// Delete the ONLY file in memory/tasks/ and publish snapshot (leaves memory/tasks/ empty).
		if err := os.Remove(filepath.Join(a.routerDir(), target)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("post-delete pull failed")
		}
		// Recreate same path inside previously-empty memory/tasks/.
		writeTestFile(t, a.routerDir(), target, []byte("v2-recreated"))
		waitFor(t, "tombstone invalidated in empty subdir", func() bool {
			b, err := os.ReadFile(routerDeletionFile(a.routerDir()))
			if err != nil {
				return false
			}
			var j routerRemovalJournal
			return json.Unmarshal(b, &j) == nil && j.Deleted[target].Previous == ""
		})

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

func TestHAVerifyMin_OldBackupNeverOverwritesStandby(t *testing.T) {
	for _, preserveMod := range []bool{true, false} {
		mode := "preserve_mtime"
		if !preserveMod {
			mode = "fresh_mtime"
		}
		t.Run("no_deletions_"+mode, func(t *testing.T) {
			r := newHARouterRig(t)
			a := r.primary.srv.currentSuper()
			writeTestFile(t, a.routerDir(), recoveryNote, []byte("v1-old-backup"))
			mustSyncRouter(t, a)
			r.pair(t)
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("v1 pull failed")
			}

			// Take backup at v1 (NO deletions at all).
			backup := filepath.Join(t.TempDir(), "router-v1")
			copyRouterDir(t, a.routerDir(), backup, true)

			// Advance primary & standby to v2.
			writeTestFile(t, a.routerDir(), recoveryNote, []byte("v2-newer-live"))
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("v2 pull failed")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))

			// Restore old backup v1 to router/.
			stopRouterDeletionWatch(a.routerDir())
			replaceDirWithBackup(t, a.routerDir(), backup, preserveMod)
			startRouterDeletionWatch(a.routerDir())

			// 1. Without clicking Verify: standby pull MUST fail and keep v2!
			if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("old backup without deletions silently overwrote standby")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))

			// 2. Clicking Verify MUST also reject (409) and keep v2!
			code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
			if code != http.StatusConflict {
				t.Fatalf("verify allowed old backup overwrite: code=%d res=%+v", code, res)
			}
			if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("standby pull succeeded after rejected verify")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))
		})

		t.Run("with_deletions_"+mode, func(t *testing.T) {
			r := newHARouterRig(t)
			a := r.primary.srv.currentSuper()
			writeTestFile(t, a.routerDir(), recoveryTask, []byte("task1"))
			writeTestFile(t, a.routerDir(), recoveryNote, []byte("v1-old-backup"))
			mustSyncRouter(t, a)
			r.pair(t)
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("initial pull failed")
			}

			// Archive task1 so ha-router-published.Deleted is non-empty, then take backup.
			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
				t.Fatal(err)
			}
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("post-archive pull failed")
			}
			backup := filepath.Join(t.TempDir(), "router-after-archive-v1")
			copyRouterDir(t, a.routerDir(), backup, true)

			// Advance primary & standby to v2.
			writeTestFile(t, a.routerDir(), recoveryNote, []byte("v2-newer-live"))
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("v2 pull failed")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))

			// Restore old backup (same filenames as v2, but old content v1!).
			stopRouterDeletionWatch(a.routerDir())
			replaceDirWithBackup(t, a.routerDir(), backup, preserveMod)
			startRouterDeletionWatch(a.routerDir())

			// Neither automatic sync nor clicking Verify may overwrite standby's v2!
			if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("old backup silently overwrote standby")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))

			code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
			if code != http.StatusConflict {
				t.Fatalf("verify allowed old backup overwrite (P0-1 regression): code=%d res=%+v", code, res)
			}
			if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("standby pull succeeded after verify on old backup")
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-newer-live"))
		})
	}

	t.Run("old_backup_resurrects_deleted_file", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const doomed = "memory/notes/doomed.md"
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("same"))
		writeTestFile(t, a.routerDir(), doomed, []byte("gone-later"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}
		backup := filepath.Join(t.TempDir(), "router-with-doomed")
		copyRouterDir(t, a.routerDir(), backup, true)

		if err := os.Remove(filepath.Join(a.routerDir(), doomed)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("post-delete pull failed")
		}
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), doomed)); !os.IsNotExist(err) {
			t.Fatalf("expected doomed.md deleted on standby: %v", err)
		}

		stopRouterDeletionWatch(a.routerDir())
		replaceDirWithBackup(t, a.routerDir(), backup, false)
		startRouterDeletionWatch(a.routerDir())

		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("old backup resurrected deleted file on standby")
		}
		code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
		if code != http.StatusConflict {
			t.Fatalf("verify allowed resurrection of deleted file: code=%d res=%+v", code, res)
		}
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), doomed)); !os.IsNotExist(err) {
			t.Fatalf("doomed.md resurrected on standby: %v", err)
		}
	})

	t.Run("subdir_old_backup_memory_tasks", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const openTask = "memory/tasks/open.md"
		writeTestFile(t, a.routerDir(), openTask, []byte("task-v1"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}
		tasksBackup := filepath.Join(t.TempDir(), "tasks-v1")
		copyRouterDir(t, filepath.Join(a.routerDir(), "memory/tasks"), tasksBackup, true)

		writeTestFile(t, a.routerDir(), openTask, []byte("task-v2"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v2 pull failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("task-v2"))

		replaceDirWithBackup(t, filepath.Join(a.routerDir(), "memory/tasks"), tasksBackup, false)
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("old tasks/ backup silently overwrote standby")
		}
		code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
		if code != http.StatusConflict {
			t.Fatalf("verify allowed old tasks/ backup: code=%d res=%+v", code, res)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("task-v2"))
	})
}

func TestHAVerifyMin_RenameAndRebuildDir(t *testing.T) {
	t.Run("never_failed_over_tasks_rename_and_rebuild", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const openTask = "memory/tasks/open.md"
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("done-task"))
		writeTestFile(t, a.routerDir(), openTask, []byte("open-v1"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		// Archive task while running and publish.
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("post-archive pull failed")
		}

		// Rename tasks/ away and immediately rebuild tasks/ with identical files.
		tasksDir := filepath.Join(a.routerDir(), "memory/tasks")
		renamed := filepath.Join(t.TempDir(), "tasks-moved")
		if err := os.Rename(tasksDir, renamed); err != nil {
			t.Fatal(err)
		}
		copyRouterDir(t, renamed, tasksDir, true)

		// Sync surfaces missing deletion witness (inode changed); Verify MUST unlock cleanly.
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("verify after rename+rebuild failed: code=%d res=%+v", code, res)
			}
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("standby pull failed after verify")
			}
		}
		// Subsequent edit inside rebuilt tasks/ must sync normally.
		writeTestFile(t, a.routerDir(), openTask, []byte("open-v2"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("subsequent edit sync failed after rename+rebuild verify")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("open-v2"))
	})

	t.Run("no_deletions_notes_subdir_rename_and_rebuild", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const subNote = "memory/notes/sub/item.md"
		writeTestFile(t, a.routerDir(), subNote, []byte("same-content"))
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		subDir := filepath.Join(a.routerDir(), "memory/notes/sub")
		renamed := filepath.Join(t.TempDir(), "sub-moved")
		if err := os.Rename(subDir, renamed); err != nil {
			t.Fatal(err)
		}
		copyRouterDir(t, renamed, subDir, true)

		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("rename+rebuild of subdir without deletions should not lock: %+v", r.primary.ha.Status().Router)
		}
		writeTestFile(t, a.routerDir(), subNote, []byte("after-rebuild"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("subsequent edit after subdir rebuild failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), subNote, []byte("after-rebuild"))
	})
}

func TestHAVerifyMin_ReplaceTasksDirWithIdenticalCopy(t *testing.T) {
	t.Run("promoted_hub_replace_tasks_after_archive_then_verify", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const openTask = "memory/tasks/open.md"
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("archived-task"))
		writeTestFile(t, a.routerDir(), openTask, []byte("open-body"))
		mustSyncRouter(t, a)
		r.pair(t)

		// Promote standby (now promoted hub has ha-router-base!).
		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)

		// Archive task AFTER promotion so router-deletions.json binds d.Parent to tasks/'s inode,
		// then publish snapshot so ha-router-published.Deleted records recoveryTask.
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(b.routerDir(), recoveryTask), filepath.Join(b.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, b)
		if snap, _, err := r.standby.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0); err != nil {
			t.Fatalf("post-archive snapshot on promoted hub failed: %v", err)
		} else {
			snap.cleanup()
		}

		// Replace tasks/ with an identical copy, then restart promoted hub.
		tasksDir := filepath.Join(b.routerDir(), "memory/tasks")
		snapshotCopy := filepath.Join(t.TempDir(), "tasks-identical")
		copyRouterDir(t, tasksDir, snapshotCopy, true)
		stopRouterDeletionWatch(b.routerDir())
		replaceDirWithBackup(t, tasksDir, snapshotCopy, true)
		startRouterDeletionWatch(b.routerDir())

		st := restartTestRouter(t, r.standby)
		if !st.ReadOnly {
			t.Fatalf("expected promoted hub to require verify after tasks/ inode change dropped deletion witness: %+v", st)
		}
		code, res := r.standby.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("promoted hub verify after identical tasks/ replace failed (P1): code=%d res=%+v", code, res)
		}
		if st = r.standby.ha.Status().Router; st.ReadOnly || st.Error != "" {
			t.Fatalf("promoted hub still locked after verify: %+v", st)
		}

		// Subsequent edit + failback to primary must succeed with zero loss.
		writeTestFile(t, b.routerDir(), openTask, []byte("open-after-verify"))
		mustSyncRouter(t, b)
		a = r.switchTo(t, r.primary, true)
		mustSyncRouter(t, a)
		checkHandoverFile(t, a.routerDir(), openTask, []byte("open-after-verify"))
		checkHandoverFile(t, a.routerDir(), done, []byte("archived-task"))
		if _, err := os.Stat(filepath.Join(a.routerDir(), recoveryTask)); !os.IsNotExist(err) {
			t.Fatalf("archived source resurrected after verify+failback: %v", err)
		}
	})

	t.Run("promoted_hub_replace_tasks_while_running_writable", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const openTask = "memory/tasks/open.md"
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("archived-task"))
		writeTestFile(t, a.routerDir(), openTask, []byte("open-body"))
		mustSyncRouter(t, a)
		r.pair(t)

		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)

		// Archive AFTER promotion & publish snapshot.
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(b.routerDir(), recoveryTask), filepath.Join(b.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, b)
		if snap, _, err := r.standby.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0); err != nil {
			t.Fatalf("post-archive snapshot failed: %v", err)
		} else {
			snap.cleanup()
		}

		// Replace tasks/ while running (no restart -> writable primary!).
		tasksDir := filepath.Join(b.routerDir(), "memory/tasks")
		snapshotCopy := filepath.Join(t.TempDir(), "tasks-identical")
		copyRouterDir(t, tasksDir, snapshotCopy, true)
		replaceDirWithBackup(t, tasksDir, snapshotCopy, true)

		// Trigger snapshot build -> fails with missing deletion record while writable.
		if snap, _, err := r.standby.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0); err == nil {
			snap.cleanup()
			t.Fatal("expected snapshot build to detect dropped deletion witness")
		}
		code, res := r.standby.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("writable promoted hub verify after identical tasks/ replace failed: code=%d res=%+v", code, res)
		}
		writeTestFile(t, b.routerDir(), openTask, []byte("open-v2"))
		mustSyncRouter(t, b)
		a = r.switchTo(t, r.primary, true)
		mustSyncRouter(t, a)
		checkHandoverFile(t, a.routerDir(), openTask, []byte("open-v2"))
	})
}

func TestHAVerifyMin_Failover12RoundsFileByFile(t *testing.T) {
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

	for round := 1; round <= 12; round++ {
		notePath := fmt.Sprintf("memory/notes/r%02d.md", round)
		taskPath := fmt.Sprintf("memory/tasks/t%02d.md", round)
		recreatePath := "memory/tasks/reusable.md"

		// Normal write + update.
		writeTestFile(t, sp.routerDir(), notePath, fmt.Appendf(nil, "note-round-%d", round))
		writeTestFile(t, sp.routerDir(), "memory/notes/seed.md", fmt.Appendf(nil, "round-%d", round))

		// Archive a task every even round.
		if round%2 == 0 {
			writeTestFile(t, sp.routerDir(), taskPath, fmt.Appendf(nil, "task-%d", round))
			mustSyncRouter(t, sp)
			if !publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d pre-archive pull failed: %+v", round, activeHub.ha.Status().Router)
			}
			done := "memory/" + taskArchivePath(taskPath)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(sp.routerDir(), done)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(sp.routerDir(), taskPath), filepath.Join(sp.routerDir(), done)); err != nil {
				t.Fatal(err)
			}
		}

		// Delete then recreate same path every 3rd round.
		if round%3 == 0 {
			writeTestFile(t, sp.routerDir(), recreatePath, fmt.Appendf(nil, "temp-%d", round))
			mustSyncRouter(t, sp)
			if err := os.Remove(filepath.Join(sp.routerDir(), recreatePath)); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, sp.routerDir(), recreatePath, fmt.Appendf(nil, "recreated-%d", round))
		}

		// Round 6: identical tasks/ replacement + verify must unlock without loss.
		if round == 6 {
			mustSyncRouter(t, sp)
			if !publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d pre-replace publish failed", round)
			}
			tasksDir := filepath.Join(sp.routerDir(), "memory/tasks")
			cpDir := filepath.Join(t.TempDir(), "tasks-r6")
			copyRouterDir(t, tasksDir, cpDir, true)
			replaceDirWithBackup(t, tasksDir, cpDir, true)
			if !publishActive(t, activeHub, passiveHub) {
				code, res := activeHub.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
				if code != http.StatusOK {
					t.Fatalf("round %d verify after tasks/ replace failed: %d %+v", round, code, res)
				}
			}
		}

		// Round 9: verify restoring an old backup onto activeHub is blocked and does NOT overwrite passiveHub!
		if round == 9 {
			mustSyncRouter(t, sp)
			if !publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d pre-backup pull failed", round)
			}
			liveCopy := filepath.Join(t.TempDir(), "router-r9-live")
			copyRouterDir(t, sp.routerDir(), liveCopy, true)
			oldCopy := filepath.Join(t.TempDir(), "router-r9-old")
			copyRouterDir(t, sp.routerDir(), oldCopy, true)
			if err := os.WriteFile(filepath.Join(oldCopy, "memory/notes/seed.md"), []byte("stale-old-backup"), 0600); err != nil {
				t.Fatal(err)
			}
			// Inject old backup onto activeHub -> pull AND verify MUST refuse; passiveHub MUST keep "round-9".
			stopRouterDeletionWatch(sp.routerDir())
			replaceDirWithBackup(t, sp.routerDir(), oldCopy, false)
			startRouterDeletionWatch(sp.routerDir())
			if publishActive(t, activeHub, passiveHub) {
				t.Fatalf("round %d: old backup overwrote standby", round)
			}
			if code, res := activeHub.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
				t.Fatalf("round %d: verify accepted old backup: %d %+v", round, code, res)
			}
			checkHandoverFile(t, standbyReplicaDir(t, passiveHub), "memory/notes/seed.md", []byte("round-9"))

			// Restore true live tree and verify -> recovers cleanly!
			stopRouterDeletionWatch(sp.routerDir())
			replaceDirWithBackup(t, sp.routerDir(), liveCopy, true)
			startRouterDeletionWatch(sp.routerDir())
			if code, res := activeHub.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusOK {
				t.Fatalf("round %d: verify after restoring exact live copy failed: %d %+v", round, code, res)
			}
		}

		mustSyncRouter(t, sp)
		expected := readTreeFilesMap(t, sp.routerDir())

		// Real HA switch to passiveHub!
		sp = r.switchTo(t, passiveHub, true)
		mustSyncRouter(t, sp)
		activeHub, passiveHub = passiveHub, activeHub

		gotHub := readTreeFilesMap(t, sp.routerDir())
		gotNode := readTreeFilesMap(t, r.node)
		// Strip generated files if any differ? No — router files on hub and node must match file-by-file!
		assertTreesEqual(t, fmt.Sprintf("round%d-expected", round), expected, fmt.Sprintf("round%d-hub", round), gotHub)
		assertTreesEqual(t, fmt.Sprintf("round%d-expected", round), expected, fmt.Sprintf("round%d-node", round), gotNode)
		if !strings.EqualFold(string(gotHub["memory/notes/seed.md"]), fmt.Sprintf("round-%d", round)) {
			t.Fatalf("round %d seed mismatch: %q", round, gotHub["memory/notes/seed.md"])
		}
	}
}

func TestHAVerifyMin_R3_InPlaceBackupBlocked(t *testing.T) {
	t.Run("whole_dir_cp_a_in_place", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const doomed = "memory/notes/doomed.md"
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("v1-old"))
		writeTestFile(t, a.routerDir(), doomed, []byte("was-deleted"))
		// Backdate v1 by 10s so backup mtime is clearly older than v2 even on coarse FS.
		v1Time := time.Now().Add(-10 * time.Second)
		for _, rel := range []string{recoveryNote, doomed} {
			if err := os.Chtimes(filepath.Join(a.routerDir(), rel), v1Time, v1Time); err != nil {
				t.Fatal(err)
			}
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v1 pull failed")
		}
		backup := filepath.Join(t.TempDir(), "router-v1")
		copyRouterDir(t, a.routerDir(), backup, true)

		// Advance primary & standby to v2 (edit keep.md, delete doomed.md).
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("v2-live"))
		if err := os.Remove(filepath.Join(a.routerDir(), doomed)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v2 pull failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-live"))
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), doomed)); !os.IsNotExist(err) {
			t.Fatalf("expected doomed deleted on standby: %v", err)
		}

		// In-place cp -a overwrite keeping router/ and subdir inodes unchanged.
		if out, err := exec.Command("cp", "-a", backup+"/.", a.routerDir()+"/").CombinedOutput(); err != nil {
			t.Fatalf("cp -a failed: %v (%s)", err, out)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("in-place cp -a old backup silently overwrote standby")
		}
		if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
			t.Fatalf("verify allowed in-place cp -a old backup: %d %+v", code, res)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("v2-live"))
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), doomed)); !os.IsNotExist(err) {
			t.Fatalf("in-place cp -a resurrected doomed.md on standby: %v", err)
		}
	})

	t.Run("whole_dir_tar_extract_in_place_resurrect_only", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const doomed = "memory/notes/tar-doomed.md"
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("unchanged"))
		writeTestFile(t, a.routerDir(), doomed, []byte("old-deleted"))
		v1Time := time.Now().Add(-10 * time.Second)
		for _, rel := range []string{recoveryNote, doomed} {
			if err := os.Chtimes(filepath.Join(a.routerDir(), rel), v1Time, v1Time); err != nil {
				t.Fatal(err)
			}
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v1 pull failed")
		}
		tarPath := filepath.Join(t.TempDir(), "router-v1.tar")
		if out, err := exec.Command("tar", "-cf", tarPath, "-C", a.routerDir(), ".").CombinedOutput(); err != nil {
			t.Fatalf("tar -cf failed: %v (%s)", err, out)
		}

		// Delete doomed.md only (keep.md unchanged), publish.
		if err := os.Remove(filepath.Join(a.routerDir(), doomed)); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("post-delete pull failed")
		}

		// Extract tar directly over original router/ directory.
		if out, err := exec.Command("tar", "-xf", tarPath, "-C", a.routerDir()).CombinedOutput(); err != nil {
			t.Fatalf("tar -xf failed: %v (%s)", err, out)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("tar in-place restore resurrected deleted file on standby")
		}
		if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
			t.Fatalf("verify allowed tar resurrection of deleted file: %d %+v", code, res)
		}
		if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), doomed)); !os.IsNotExist(err) {
			t.Fatalf("tar resurrected doomed.md on standby: %v", err)
		}
	})

	t.Run("subdir_in_place_memory_tasks_cp_a", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		const openTask = "memory/tasks/open.md"
		writeTestFile(t, a.routerDir(), openTask, []byte("task-v1"))
		v1Time := time.Now().Add(-10 * time.Second)
		if err := os.Chtimes(filepath.Join(a.routerDir(), openTask), v1Time, v1Time); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v1 pull failed")
		}
		tasksBak := filepath.Join(t.TempDir(), "tasks-v1")
		copyRouterDir(t, filepath.Join(a.routerDir(), "memory/tasks"), tasksBak, true)

		writeTestFile(t, a.routerDir(), openTask, []byte("task-v2"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v2 pull failed")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("task-v2"))

		// Overwrite ONLY files inside existing memory/tasks/ keeping directory inode intact.
		if out, err := exec.Command("cp", "-a", tasksBak+"/.", filepath.Join(a.routerDir(), "memory/tasks")+"/").CombinedOutput(); err != nil {
			t.Fatalf("cp -a subdir failed: %v (%s)", err, out)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("in-place subdir cp -a overwrote standby")
		}
		if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
			t.Fatalf("verify allowed in-place subdir cp -a: %d %+v", code, res)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), openTask, []byte("task-v2"))
	})
}

func TestHAVerifyMin_R3_ClockSkewedPeers(t *testing.T) {
	t.Run("primary_5m_behind_standby_allows_normal_and_atomic_edits", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("from-faster-peer"))
		// Simulate file installed from a peer whose clock is +5m ahead of this host.
		futureMod := time.Now().Add(5 * time.Minute)
		if err := os.Chtimes(filepath.Join(a.routerDir(), recoveryNote), futureMod, futureMod); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		// Normal atomic edit on primary (local clock is 5m behind published.Mod, with slight rename lag).
		target := filepath.Join(a.routerDir(), recoveryNote)
		tmp := filepath.Join(filepath.Dir(target), ".duomu-archive-edit")
		if err := os.WriteFile(tmp, []byte("local-edit-on-slower-host"), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Millisecond)
		if err := os.Rename(tmp, target); err != nil {
			t.Fatal(err)
		}
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("clock-skewed normal edit was falsely blocked: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("local-edit-on-slower-host"))
	})

	t.Run("primary_5m_behind_standby_still_blocks_faster_peer_old_backup", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("peer-v2"))
		futureV2 := time.Now().Add(5 * time.Minute)
		if err := os.Chtimes(filepath.Join(a.routerDir(), recoveryNote), futureV2, futureV2); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("v2 pull failed")
		}

		// Restore an older backup taken on the +5m peer at +3m (still > local clock, but < peer-v2).
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("peer-v1-stale"))
		futureV1 := time.Now().Add(3 * time.Minute)
		if err := os.Chtimes(filepath.Join(a.routerDir(), recoveryNote), futureV1, futureV1); err != nil {
			t.Fatal(err)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("older peer backup overwrote standby despite +5m clock skew")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("peer-v2"))
	})

	t.Run("primary_5m_ahead_of_standby_blocks_local_old_backup_and_allows_normal_edit", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("from-slower-peer"))
		// Simulate file installed from a peer whose clock is -5m behind this host.
		pastPeerMod := time.Now().Add(-5 * time.Minute)
		if err := os.Chtimes(filepath.Join(a.routerDir(), recoveryNote), pastPeerMod, pastPeerMod); err != nil {
			t.Fatal(err)
		}
		mustSyncRouter(t, a)
		r.pair(t)
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("initial pull failed")
		}

		// Restore a local backup from 1 minute ago (newer than -5m peer Mod, but older than local pubCtime).
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("local-old-backup"))
		localOld := time.Now().Add(-1 * time.Minute)
		if err := os.Chtimes(filepath.Join(a.routerDir(), recoveryNote), localOld, localOld); err != nil {
			t.Fatal(err)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("local old backup bypassed check when primary clock was ahead of standby")
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("from-slower-peer"))

		// Normal local edit right now must succeed.
		writeTestFile(t, a.routerDir(), recoveryNote, []byte("fresh-local-edit"))
		if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatalf("normal edit failed on faster primary: %+v", r.primary.ha.Status().Router)
		}
		checkHandoverFile(t, standbyReplicaDir(t, r.standby), recoveryNote, []byte("fresh-local-edit"))
	})
}

func TestHAVerifyMin_R3_ArchiveReopenReArchiveTwoRounds(t *testing.T) {
	waitTombstone := func(t *testing.T, routerDir, rel string, wantPresent bool) {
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

	t.Run("never_failed_over_two_rounds", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		done := "memory/" + taskArchivePath(recoveryTask)
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("task-v1"))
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
		for round := 1; round <= 2; round++ {
			if round == 1 {
				// Archive -> Reopen -> Re-archive WITHOUT any scan in between!
				if err := os.Rename(src, dst); err != nil {
					t.Fatal(err)
				}
				waitTombstone(t, a.routerDir(), recoveryTask, true)
			}
			// Reopen (move back from done/).
			if err := os.Rename(dst, src); err != nil {
				t.Fatal(err)
			}
			waitTombstone(t, a.routerDir(), recoveryTask, false)
			// Re-archive immediately (still no scan between reopen and re-archive!).
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
			waitTombstone(t, a.routerDir(), recoveryTask, true)
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatalf("round %d: sync stopped after archive->reopen->re-archive: %+v", round, r.primary.ha.Status().Router)
			}
			checkHandoverFile(t, standbyReplicaDir(t, r.standby), done, []byte("task-v1"))
			if _, err := os.Stat(filepath.Join(standbyReplicaDir(t, r.standby), recoveryTask)); !os.IsNotExist(err) {
				t.Fatalf("round %d: source still on standby", round)
			}
		}
	})

	t.Run("promoted_hub_two_rounds_then_restart", func(t *testing.T) {
		r := newHARouterRig(t)
		a := r.primary.srv.currentSuper()
		done := "memory/" + taskArchivePath(recoveryTask)
		writeTestFile(t, a.routerDir(), recoveryTask, []byte("promoted-task"))
		mustSyncRouter(t, a)
		r.pair(t)

		// Promote standby (has ha-router-base!).
		b := r.switchTo(t, r.standby, true)
		mustSyncRouter(t, b)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.routerDir(), done)), 0700); err != nil {
			t.Fatal(err)
		}

		src := filepath.Join(b.routerDir(), recoveryTask)
		dst := filepath.Join(b.routerDir(), done)
		// Round 1: archive -> reopen -> re-archive (no scan between!).
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitTombstone(t, b.routerDir(), recoveryTask, true)
		if err := os.Rename(dst, src); err != nil {
			t.Fatal(err)
		}
		waitTombstone(t, b.routerDir(), recoveryTask, false)
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitTombstone(t, b.routerDir(), recoveryTask, true)

		// Round 2: reopen -> re-archive again (still before restart!).
		if err := os.Rename(dst, src); err != nil {
			t.Fatal(err)
		}
		waitTombstone(t, b.routerDir(), recoveryTask, false)
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		waitTombstone(t, b.routerDir(), recoveryTask, true)

		// Restart promoted hub -> MUST NOT mis-lock!
		stopRouterDeletionWatch(b.routerDir())
		startRouterDeletionWatch(b.routerDir())
		if st := restartTestRouter(t, r.standby); st.ReadOnly || !st.Verified || st.Error != "" {
			t.Fatalf("promoted hub mis-locked on restart after archive->reopen->re-archive: %+v", st)
		}

		// Failback to primary must succeed cleanly with archived task intact.
		a = r.switchTo(t, r.primary, true)
		mustSyncRouter(t, a)
		checkHandoverFile(t, a.routerDir(), done, []byte("promoted-task"))
		if _, err := os.Stat(filepath.Join(a.routerDir(), recoveryTask)); !os.IsNotExist(err) {
			t.Fatalf("archived source resurrected after failback: %v", err)
		}
	})
}
