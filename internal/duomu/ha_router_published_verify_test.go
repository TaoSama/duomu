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
	"slices"
	"strings"
	"testing"
	"time"
)

func restartPrimaryWithArbitration(t *testing.T, p *testHAHub) HARouterStatus {
	t.Helper()
	m := newHAManager(p.srv, p.ha.db, p.dir, p.ha.opts)
	m.nowFn = p.ha.nowFn
	p.ha, p.srv.ha = m, m
	if err := m.ArbitrateLeaseOnce(t.Context()); err != nil {
		t.Fatalf("boot lease arbitration failed: %v", err)
	}
	if m.Role() != "primary" || !m.AcceptsBusinessWrites() {
		t.Fatalf("missing active lease after boot arbitration: %+v", m.Status())
	}
	return m.Status().Router
}

func haStatusRouterLock(t *testing.T, h *testHAHub) (router map[string]any, lock map[string]any) {
	t.Helper()
	code, res := h.doJSON(t, http.MethodGet, "/api/ha/status", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/ha/status: %d %+v", code, res)
	}
	router, _ = res["router"].(map[string]any)
	if router == nil {
		t.Fatalf("missing router status: %+v", res)
	}
	lock, _ = router["lock"].(map[string]any)
	return router, lock
}

func lockFilesFromMap(lock map[string]any) []string {
	raw, _ := lock["files"].([]any)
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func snapshotHTTPStatus(t *testing.T, p *testHAHub) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, p.ts.URL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(haPeerTokenHeader, p.ha.opts.PeerToken)
	req.Header.Set(haRouterCapabilityHeader, haRouterCapability)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func newPairedNeverFailedOverPrimary(t *testing.T, files map[string]string) (*haRouterRig, *Super) {
	t.Helper()
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	for p, body := range files {
		writeTestFile(t, a.routerDir(), p, []byte(body))
	}
	mustSyncRouter(t, a)
	r.pair(t)
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("initial standby pull failed")
	}
	pub, err := readHARouterState(r.primary.dir, haRouterPublishedName)
	if err != nil || pub == nil {
		t.Fatalf("expected ha-router-published after initial sync: err=%v pub=%v", err, pub)
	}
	base, err := readHARouterState(r.primary.dir, haRouterBaseName)
	if err != nil || base != nil {
		t.Fatalf("never-failed-over primary must not have ha-router-base: err=%v base=%v", err, base)
	}
	return r, a
}

func TestSE30_02_ArchiveWithRecordSelfHealsAcrossRestart(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryTask: "queued task",
		recoveryNote: "keep note",
	})
	startRouterDeletionWatch(a.routerDir())
	t.Cleanup(func() { stopRouterDeletionWatch(a.routerDir()) })

	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
		t.Fatal(err)
	}
	// Graceful restart drains watcher into router-deletions.json before standby pulls.
	stopRouterDeletionWatch(a.routerDir())

	st := restartPrimaryWithArbitration(t, r.primary)
	if st.ReadOnly || st.Error != "" {
		t.Fatalf("witnessed archive must auto-heal without locking: %+v", st)
	}
	if err := a.checkRouterWritable(); err != nil {
		t.Fatalf("router must remain writable after witnessed archive: %v", err)
	}
	// Published manifest must already be refreshed with done/ and deletion record.
	pubData, err := readHARouterState(r.primary.dir, haRouterPublishedName)
	if err != nil || pubData == nil {
		t.Fatalf("read refreshed ha-router-published: err=%v", err)
	}
	m, _, err := readHARouterManifest(pubData)
	if err != nil {
		t.Fatal(err)
	}
	if _, stillLive := m.Files[recoveryTask]; stillLive {
		t.Fatalf("ha-router-published still lists archived task %q as live", recoveryTask)
	}
	if _, hasDone := m.Files[done]; !hasDone {
		t.Fatalf("ha-router-published missing archived copy %q", done)
	}
	if m.Deleted[recoveryTask] == "" {
		t.Fatalf("ha-router-published missing deletion record for %q", recoveryTask)
	}

	// Standby sync must succeed cleanly with 200 and mirror done/ without resurrecting source.
	if code := snapshotHTTPStatus(t, r.primary); code != http.StatusOK {
		t.Fatalf("standby snapshot HTTP = %d, want 200", code)
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull failed after witnessed archive self-heal")
	}
	treeFile(t, r.primary.dir, done, []byte("queued task"))
	treeFile(t, r.primary.dir, recoveryNote, []byte("keep note"))
}

func TestSE30_02_OfflineArchiveInBlindWindowLocksAndRecoversWithoutRestart(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryTask: "queued task",
		recoveryNote: "keep note",
	})
	// Simulate 1-5s blind restart window: watcher stopped, Router runs bare mv.
	stopRouterDeletionWatch(a.routerDir())
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
		t.Fatal(err)
	}

	st := restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("unwitnessed offline archive must lock read-only on restart: %+v", st)
	}
	if err := a.checkRouterWritable(); err == nil {
		t.Fatal("router must reject writes while locked")
	}
	_, lock := haStatusRouterLock(t, r.primary)
	if lock == nil || lock["reason"] != "missing_files" || !slices.Equal(lockFilesFromMap(lock), []string{recoveryTask}) {
		t.Fatalf("expected structured missing_files lock for %s, got %+v", recoveryTask, lock)
	}

	// Verify offers confirm_archive and returns structured lock detail.
	code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{})
	if code != http.StatusConflict || res["archive"] != recoveryTask {
		t.Fatalf("verify offer: %d %+v", code, res)
	}
	if resLock, _ := res["lock"].(map[string]any); resLock == nil || resLock["reason"] != "missing_files" {
		t.Fatalf("verify 409 missing structured lock: %+v", res)
	}

	// Tampered archive copy must NOT unlock.
	writeTestFile(t, a.routerDir(), done, []byte("tampered"))
	code, res = r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
	if code != http.StatusConflict || res["archive"] != nil {
		t.Fatalf("tampered archive must be rejected: %d %+v", code, res)
	}
	if !r.primary.ha.Status().Router.ReadOnly {
		t.Fatal("tampered archive unlocked router")
	}

	// Restore exact content and confirm archive -> unlocks & sync recovers WITHOUT restart.
	writeTestFile(t, a.routerDir(), done, []byte("queued task"))
	code, res = r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
	if code != http.StatusOK {
		t.Fatalf("confirm_archive failed: %d %+v", code, res)
	}
	if st := r.primary.ha.Status().Router; st.ReadOnly || st.Error != "" {
		t.Fatalf("router still locked after confirm_archive: %+v", st)
	}
	if err := a.checkRouterWritable(); err != nil {
		t.Fatalf("router not writable after verify: %v", err)
	}
	// Sync recovers immediately WITHOUT restarting Hub.
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby sync did not recover automatically without restart")
	}
	if st := r.primary.ha.Status().Router; st.ReadOnly || !st.Verified || st.Error != "" {
		t.Fatalf("primary router status after sync recovery: %+v", st)
	}
	// Subsequent restart stays healthy.
	stopRouterDeletionWatch(a.routerDir())
	if st := restartPrimaryWithArbitration(t, r.primary); st.ReadOnly || st.Error != "" {
		t.Fatalf("subsequent restart failed: %+v", st)
	}
}

func TestSE30_02_MissingSingleFileWithoutRecordLocksAndRecovers(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryNote: "important note",
		recoveryTask: "open task",
	})
	stopRouterDeletionWatch(a.routerDir())
	if err := os.Remove(filepath.Join(a.routerDir(), recoveryNote)); err != nil {
		t.Fatal(err)
	}

	st := restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("missing file without deletion record must lock read-only: %+v", st)
	}
	if err := a.checkRouterWritable(); err == nil {
		t.Fatal("router must reject writes when a file is missing")
	}
	if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull must fail while primary router is missing a file")
	}
	_, lock := haStatusRouterLock(t, r.primary)
	if lock == nil || lock["reason"] != "missing_files" || !slices.Equal(lockFilesFromMap(lock), []string{recoveryNote}) {
		t.Fatalf("expected missing_files lock for %s, got %+v", recoveryNote, lock)
	}
	if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict || res["archive"] != nil {
		t.Fatalf("verify while file missing must return 409 without archive offer: %d %+v", code, res)
	}

	// Restore file -> verify unlocks and standby sync recovers without restart, 0 files lost.
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("important note"))
	if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusOK {
		t.Fatalf("verify after restore: %d %+v", code, res)
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby sync did not recover after restoring file")
	}
	treeFile(t, r.primary.dir, recoveryNote, []byte("important note"))
	treeFile(t, r.primary.dir, recoveryTask, []byte("open task"))
}

func TestSE30_02_MissingEntireRouterDirLocksAndRecovers(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryNote: "important note",
		recoveryTask: "open task",
	})
	stopRouterDeletionWatch(a.routerDir())
	backupDir := filepath.Join(t.TempDir(), "router-backup")
	if err := os.Rename(a.routerDir(), backupDir); err != nil {
		t.Fatal(err)
	}

	st := restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("missing entire router/ directory must lock read-only: %+v", st)
	}
	if err := a.checkRouterWritable(); err == nil {
		t.Fatal("router must reject writes when router/ directory is missing")
	}
	if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby pull must not overwrite replica when primary router/ is missing")
	}
	_, lock := haStatusRouterLock(t, r.primary)
	if lock == nil || lock["reason"] != "missing_dir" {
		t.Fatalf("expected missing_dir lock, got %+v", lock)
	}
	files := lockFilesFromMap(lock)
	if !slices.Contains(files, recoveryNote) || !slices.Contains(files, recoveryTask) {
		t.Fatalf("missing_dir lock should list missing files, got %v", files)
	}
	if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict || res["archive"] != nil {
		t.Fatalf("verify while router/ missing must return 409: %d %+v", code, res)
	}

	// Restore entire directory -> verify unlocks and standby sync recovers without restart.
	if err := os.Rename(backupDir, a.routerDir()); err != nil {
		t.Fatal(err)
	}
	if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusOK {
		t.Fatalf("verify after restoring router/: %d %+v", code, res)
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("standby sync did not recover after restoring router/")
	}
	treeFile(t, r.primary.dir, recoveryNote, []byte("important note"))
	treeFile(t, r.primary.dir, recoveryTask, []byte("open task"))
}

func TestSE30_02_ArchivePlusAnotherMissingFileLocks(t *testing.T) {
	for _, archiveWitnessed := range []bool{true, false} {
		name := "witnessed_archive_plus_unwitnessed_loss"
		if !archiveWitnessed {
			name = "offline_archive_plus_unwitnessed_loss"
		}
		t.Run(name, func(t *testing.T) {
			r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
				recoveryTask: "queued task",
				recoveryNote: "must not vanish",
			})
			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
				t.Fatal(err)
			}
			if archiveWitnessed {
				startRouterDeletionWatch(a.routerDir())
				if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
					t.Fatal(err)
				}
				stopRouterDeletionWatch(a.routerDir())
			} else {
				stopRouterDeletionWatch(a.routerDir())
				if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
					t.Fatal(err)
				}
			}
			// Now another file disappears WITHOUT a deletion record.
			if err := os.Remove(filepath.Join(a.routerDir(), recoveryNote)); err != nil {
				t.Fatal(err)
			}

			st := restartPrimaryWithArbitration(t, r.primary)
			if !st.ReadOnly {
				t.Fatalf("archive + another missing file must lock read-only: %+v", st)
			}
			_, lock := haStatusRouterLock(t, r.primary)
			if lock == nil || lock["reason"] != "missing_files" {
				t.Fatalf("expected missing_files lock, got %+v", lock)
			}
			missing := lockFilesFromMap(lock)
			if !slices.Contains(missing, recoveryNote) {
				t.Fatalf("lock files must include %q, got %v", recoveryNote, missing)
			}
			if !archiveWitnessed && !slices.Contains(missing, recoveryTask) {
				t.Fatalf("lock files must include both missing files, got %v", missing)
			}
			// Even confirming the archive must NOT unlock while recoveryNote is still missing.
			code, _ := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]string{"confirm_archive": recoveryTask})
			if code != http.StatusConflict {
				t.Fatalf("confirm_archive must not unlock while another file is missing: code=%d", code)
			}
			if !r.primary.ha.Status().Router.ReadOnly {
				t.Fatal("router unlocked while another file was still missing")
			}
		})
	}
}

func TestSE30_02_HalfWrittenDeletionJournalLocksFailClosed(t *testing.T) {
	t.Run("truncated_json", func(t *testing.T) {
		r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
			recoveryTask: "queued task",
			recoveryNote: "keep note",
		})
		stopRouterDeletionWatch(a.routerDir())
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		// Write a truncated half-written deletion journal directly on disk.
		if err := os.WriteFile(routerDeletionFile(a.routerDir()), []byte(`{"root":{"dev":1,"ino":`), 0o600); err != nil {
			t.Fatal(err)
		}

		st := restartPrimaryWithArbitration(t, r.primary)
		if !st.ReadOnly {
			t.Fatalf("truncated router-deletions.json must lock read-only: %+v", st)
		}
		_, lock := haStatusRouterLock(t, r.primary)
		if lock == nil || lock["reason"] != "corrupt_journal" {
			t.Fatalf("expected corrupt_journal lock, got %+v", lock)
		}
		if code, _ := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
			t.Fatalf("verify with corrupt journal must return 409, got %d", code)
		}
		if r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("standby pull must fail when deletion journal is corrupt")
		}
	})

	t.Run("crashed_before_atomic_rename", func(t *testing.T) {
		r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
			recoveryTask: "queued task",
			recoveryNote: "keep note",
		})
		stopRouterDeletionWatch(a.routerDir())
		done := "memory/" + taskArchivePath(recoveryTask)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
			t.Fatal(err)
		}
		// Simulate crash mid-write: partial .tmp-ha-* left behind, final router-deletions.json absent.
		if err := os.WriteFile(filepath.Join(r.primary.dir, ".tmp-ha-half"), []byte(`{"root":{"dev":1`), 0o600); err != nil {
			t.Fatal(err)
		}

		st := restartPrimaryWithArbitration(t, r.primary)
		if !st.ReadOnly {
			t.Fatalf("uncommitted deletion temp file must lock read-only: %+v", st)
		}
		_, lock := haStatusRouterLock(t, r.primary)
		if lock == nil || lock["reason"] != "missing_files" {
			t.Fatalf("expected missing_files lock when rename never committed, got %+v", lock)
		}
	})
}

func TestSE30_02_TenConsecutiveRestartsWithWitnessedArchives(t *testing.T) {
	initial := map[string]string{
		recoveryNote: "persistent note",
	}
	for i := range 10 {
		initial[fmt.Sprintf("memory/tasks/t%02d.md", i)] = fmt.Sprintf("task body %d", i)
	}
	r, a := newPairedNeverFailedOverPrimary(t, initial)

	for i := range 10 {
		startRouterDeletionWatch(a.routerDir())
		srcRel := fmt.Sprintf("memory/tasks/t%02d.md", i)
		doneRel := "memory/" + taskArchivePath(srcRel)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), doneRel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(a.routerDir(), srcRel), filepath.Join(a.routerDir(), doneRel)); err != nil {
			t.Fatal(err)
		}
		stopRouterDeletionWatch(a.routerDir())

		st := restartPrimaryWithArbitration(t, r.primary)
		if st.ReadOnly || st.Error != "" {
			t.Fatalf("restart #%d locked unexpectedly: %+v", i+1, st)
		}
		// Only pull to standby on every 3rd restart to exercise multi-restart accumulation too.
		if i%3 == 2 {
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatalf("standby pull failed on restart #%d", i+1)
			}
		}
	}
	if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("final standby pull after 10 restarts failed")
	}
	treeFile(t, r.primary.dir, recoveryNote, []byte("persistent note"))
	for i := range 10 {
		doneRel := fmt.Sprintf("memory/tasks/done/t%02d.md", i)
		treeFile(t, r.primary.dir, doneRel, []byte(fmt.Sprintf("task body %d", i)))
	}
}

func TestSE30_02_FailedBackPrimaryStillRequiresBaseCheckpoint(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), recoveryNote, []byte("keep"))
	mustSyncRouter(t, a)
	r.pair(t)
	// Failover to standby, then failback to original primary (opts.Standby == false, installed == true).
	r.switchTo(t, r.standby, true)
	r.switchTo(t, r.primary, true)
	stopRouterDeletionWatch(r.primary.srv.currentSuper().routerDir())

	// Remove ha-router-base: a primary that EVER failed over MUST stay strictly locked.
	if err := os.Remove(filepath.Join(r.primary.dir, haRouterBaseName)); err != nil {
		t.Fatal(err)
	}
	st := restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("failed-back primary without ha-router-base must lock read-only: %+v", st)
	}
	_, lock := haStatusRouterLock(t, r.primary)
	if lock == nil || lock["reason"] != "missing_base" {
		t.Fatalf("expected missing_base lock, got %+v", lock)
	}
	if code, _ := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusConflict {
		t.Fatalf("verify without ha-router-base on failed-back primary must return 409, got %d", code)
	}
	if !r.primary.ha.Status().Router.ReadOnly {
		t.Fatal("failed-back primary unlocked without ha-router-base")
	}
}

func TestSE30_02_FirstSyncNeverRanRouterRestartsCleanly(t *testing.T) {
	token := randomToken()
	a := newTestHAHub(t, "primary", randomToken(), HAOptions{PeerToken: token})
	b := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PeerToken: token, PrimaryURL: a.ts.URL})
	if code, resp := a.doJSON(t, "POST", "/api/ha/warm", map[string]any{"name": "standby", "url": b.ts.URL, "enable": true}); code != 200 {
		t.Fatalf("pair: %d %v", code, resp)
	}
	if !b.ha.standbyPullOnce(t.Context(), a.ts.URL) {
		t.Fatal("first sync without router/ dir failed")
	}
	st := restartPrimaryWithArbitration(t, a)
	if st.ReadOnly || st.Error != "" {
		t.Fatalf("hub that never ran Router must not lock on restart: %+v", st)
	}
	if !b.ha.standbyPullOnce(t.Context(), a.ts.URL) {
		t.Fatal("subsequent standby pull failed")
	}
}

func TestSE30_02_SelfUpdateFlushesRouterDeletionsOnHubAndNode(t *testing.T) {
	for _, isNode := range []bool{false, true} {
		mode := "hub"
		if isNode {
			mode = "node"
		}
		t.Run(mode, func(t *testing.T) {
			const newTag = "v9.9.9"
			newBin := []byte("#!/bin/sh\necho duomu " + newTag + "\n")
			sum := sha256.Sum256(newBin)
			sumHex := hex.EncodeToString(sum[:])

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
					fmt.Fprintf(w, "%s  duomu-%s-%s\n", sumHex, "linux", "amd64")
					fmt.Fprintf(w, "%s  duomu-darwin-arm64\n", sumHex)
					fmt.Fprintf(w, "%s  duomu-linux-arm64\n", sumHex)
					fmt.Fprintf(w, "%s  duomu-darwin-amd64\n", sumHex)
				default:
					w.Write(newBin)
				}
			}))
			defer ts.Close()

			tmp := t.TempDir()
			exe := filepath.Join(tmp, "duomu")
			if err := os.WriteFile(exe, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
				t.Fatal(err)
			}

			origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
			version = "v0.2.41"
			releaseRepoURL = ts.URL
			executablePath = func() (string, error) { return exe, nil }
			restarted := make(chan string, 1)
			execUpdated = func(p string) { restarted <- p }
			t.Cleanup(func() {
				version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
				if !selfUpdateMu.TryLock() {
					selfUpdateMu.Unlock()
				} else {
					selfUpdateMu.Unlock()
				}
			})

			var routerDir string
			var srv *Server
			if isNode {
				homeDir := filepath.Join(tmp, "node-home")
				t.Setenv("DUOMU_HOME", homeDir)
				routerDir = nodeRouterDir()
				srv = &Server{node: true, dataDir: homeDir}
			} else {
				dataDir := filepath.Join(tmp, "hub-home")
				routerDir = filepath.Join(dataDir, "router")
				srv = &Server{dataDir: dataDir}
			}

			writeTestFile(t, routerDir, recoveryTask, []byte("queued before upgrade"))
			startRouterDeletionWatch(routerDir)
			t.Cleanup(func() { stopRouterDeletionWatch(routerDir) })

			// Simulate a transient save failure so the witnessed deletion only exists in memory,
			// then fix the path right before selfUpdate so ONLY an explicit flush before execUpdated persists it.
			routerDeletionWatches.Lock()
			w := routerDeletionWatches.watches[routerWatchKey(routerDir)]
			routerDeletionWatches.Unlock()
			if w == nil {
				t.Fatal("missing deletion watcher")
			}
			if err := os.Mkdir(routerDeletionFile(routerDir), 0o700); err != nil {
				t.Fatal(err)
			}
			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(routerDir, done)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(routerDir, recoveryTask), filepath.Join(routerDir, done)); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "in-memory watcher save failure", func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return w.err != nil
			})
			// Remove the blocking directory so the pre-exec flush can now persist the pending journal.
			if err := os.Remove(routerDeletionFile(routerDir)); err != nil {
				t.Fatal(err)
			}

			rec := httptest.NewRecorder()
			srv.selfUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update?tag="+newTag, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("selfUpdate: %d %s", rec.Code, rec.Body.String())
			}
			select {
			case got := <-restarted:
				if got != exe {
					t.Fatalf("execUpdated path = %q, want %q", got, exe)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for execUpdated")
			}

			// Verify router-deletions.json was durably flushed BEFORE execUpdated ran!
			raw, err := os.ReadFile(routerDeletionFile(routerDir))
			if err != nil {
				t.Fatalf("router-deletions.json not flushed before execUpdated: %v", err)
			}
			var journal routerRemovalJournal
			if err := json.Unmarshal(raw, &journal); err != nil {
				t.Fatal(err)
			}
			if journal.Deleted[recoveryTask].Previous != uploadDigest([]byte("queued before upgrade")) {
				t.Fatalf("expected flushed deletion record for %s, got %+v", recoveryTask, journal.Deleted)
			}
		})
	}
}

func TestSE30_02_SelfUpdateFlushTimeoutDoesNotBlockUpgradeAndLocksAfterRestart(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryTask: "queued task",
		recoveryNote: "keep note",
	})
	routerDir := a.routerDir()
	startRouterDeletionWatch(routerDir)

	// Simulate a stuck watcher flush by holding its mutex across selfUpdate.
	routerDeletionWatches.Lock()
	w := routerDeletionWatches.watches[routerWatchKey(routerDir)]
	routerDeletionWatches.Unlock()
	if w == nil {
		t.Fatal("missing watcher")
	}
	w.mu.Lock()
	unlocked := false
	unlockWatcher := func() {
		if !unlocked {
			unlocked = true
			w.mu.Unlock()
		}
	}
	t.Cleanup(func() {
		unlockWatcher()
		stopRouterDeletionWatch(routerDir)
	})

	// Move file while watcher mutex is held so router-deletions.json cannot be written yet.
	done := "memory/" + taskArchivePath(recoveryTask)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(routerDir, done)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(routerDir, recoveryTask), filepath.Join(routerDir, done)); err != nil {
		t.Fatal(err)
	}

	const newTag = "v9.9.9"
	newBin := []byte("#!/bin/sh\necho duomu " + newTag + "\n")
	sum := sha256.Sum256(newBin)
	sumHex := hex.EncodeToString(sum[:])
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
			fmt.Fprintf(w, "%s  duomu-linux-amd64\n%s  duomu-darwin-arm64\n%s  duomu-linux-arm64\n%s  duomu-darwin-amd64\n", sumHex, sumHex, sumHex, sumHex)
		default:
			w.Write(newBin)
		}
	}))
	defer ts.Close()

	exe := filepath.Join(t.TempDir(), "duomu")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origVer, origURL, origExe, origExec, origTimeout, origDelay := version, releaseRepoURL, executablePath, execUpdated, routerUpgradeFlushTimeout, upgradeExecDelay
	version = "v0.2.41"
	releaseRepoURL = ts.URL
	executablePath = func() (string, error) { return exe, nil }
	routerUpgradeFlushTimeout = 30 * time.Millisecond
	upgradeExecDelay = 0
	restarted := make(chan string, 1)
	execUpdated = func(p string) { restarted <- p }
	t.Cleanup(func() {
		version, releaseRepoURL, executablePath, execUpdated, routerUpgradeFlushTimeout, upgradeExecDelay = origVer, origURL, origExe, origExec, origTimeout, origDelay
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	start := time.Now()
	rec := httptest.NewRecorder()
	r.primary.srv.selfUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update?tag="+newTag, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("selfUpdate: %d %s", rec.Code, rec.Body.String())
	}
	select {
	case got := <-restarted:
		if got != exe {
			t.Fatalf("execUpdated path = %q, want %q", got, exe)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("selfUpdate was stalled by hung deletion watcher flush")
	}
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("selfUpdate took too long despite 30ms flush cap: %v", elapsed)
	}

	// Release stuck watcher and remove any stale in-memory watcher (simulating post-exec new process
	// where the timed-out flush never wrote router-deletions.json).
	unlockWatcher()
	routerDeletionWatches.Lock()
	if cur := routerDeletionWatches.watches[routerWatchKey(routerDir)]; cur != nil {
		_ = closeRouterDeletionWatch(cur)
	}
	routerDeletionWatches.Unlock()
	_ = os.Remove(routerDeletionFile(routerDir))

	// After upgrade restart without a deletion record: must strictly lock read-only (never guess!).
	st := restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("restart after timed-out flush with missing deletion record must lock read-only: %+v", st)
	}
	_, lock := haStatusRouterLock(t, r.primary)
	if lock == nil || lock["reason"] != "missing_files" || !slices.Equal(lockFilesFromMap(lock), []string{recoveryTask}) {
		t.Fatalf("expected missing_files lock for %s after timed-out flush, got %+v", recoveryTask, lock)
	}
}

func copyDirRecursive(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		sp := filepath.Join(src, e.Name())
		dp := filepath.Join(dst, e.Name())
		if e.IsDir() {
			copyDirRecursive(t, sp, dp)
			continue
		}
		b, err := os.ReadFile(sp)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dp, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// R1 #1: Archiving during the 800ms post-200 selfUpdate delay must still be witnessed on both Hub and Node.
func TestSE30_02_R1_SelfUpdateArchiveDuringDelayWindowWitnessed(t *testing.T) {
	for _, isNode := range []bool{false, true} {
		mode := "hub"
		if isNode {
			mode = "node"
		}
		t.Run(mode, func(t *testing.T) {
			const newTag = "v9.9.9"
			newBin := []byte("#!/bin/sh\necho duomu " + newTag + "\n")
			sum := sha256.Sum256(newBin)
			sumHex := hex.EncodeToString(sum[:])

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
					fmt.Fprintf(w, "%s  duomu-linux-amd64\n%s  duomu-darwin-arm64\n%s  duomu-linux-arm64\n%s  duomu-darwin-amd64\n", sumHex, sumHex, sumHex, sumHex)
					return
				}
				w.Write(newBin)
			}))
			defer ts.Close()

			tmp := t.TempDir()
			exe := filepath.Join(tmp, "duomu")
			if err := os.WriteFile(exe, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
				t.Fatal(err)
			}

			origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
			version = "v0.2.41"
			releaseRepoURL = ts.URL
			executablePath = func() (string, error) { return exe, nil }
			restarted := make(chan string, 1)
			// Keep execUpdated immediate so we measure whether selfUpdate itself keeps the watcher alive during the 800ms delay.
			execUpdated = func(p string) { restarted <- p }
			t.Cleanup(func() {
				version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
				if !selfUpdateMu.TryLock() {
					selfUpdateMu.Unlock()
				} else {
					selfUpdateMu.Unlock()
				}
			})

			var routerDir string
			var srv *Server
			if isNode {
				homeDir := filepath.Join(tmp, "node-home")
				t.Setenv("DUOMU_HOME", homeDir)
				routerDir = nodeRouterDir()
				srv = &Server{node: true, dataDir: homeDir}
			} else {
				dataDir := filepath.Join(tmp, "hub-home")
				routerDir = filepath.Join(dataDir, "router")
				srv = &Server{dataDir: dataDir}
			}
			writeTestFile(t, routerDir, recoveryTask, []byte("archive during 800ms window"))
			startRouterDeletionWatch(routerDir)
			t.Cleanup(func() { stopRouterDeletionWatch(routerDir) })

			rec := httptest.NewRecorder()
			srv.selfUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/update?tag="+newTag, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("selfUpdate: %d %s", rec.Code, rec.Body.String())
			}

			// Wait 150ms into the 800ms grace period and archive the task: watcher must still be alive!
			time.Sleep(150 * time.Millisecond)
			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(routerDir, done)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(routerDir, recoveryTask), filepath.Join(routerDir, done)); err != nil {
				t.Fatal(err)
			}

			select {
			case got := <-restarted:
				if got != exe {
					t.Fatalf("execUpdated path = %q, want %q", got, exe)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for execUpdated")
			}

			raw, err := os.ReadFile(routerDeletionFile(routerDir))
			if err != nil {
				t.Fatalf("archive during 800ms upgrade delay was missed (no router-deletions.json): %v", err)
			}
			var journal routerRemovalJournal
			if err := json.Unmarshal(raw, &journal); err != nil {
				t.Fatal(err)
			}
			if journal.Deleted[recoveryTask].Previous != uploadDigest([]byte("archive during 800ms window")) {
				t.Fatalf("archive during 800ms upgrade delay not recorded: %+v", journal.Deleted)
			}
		})
	}
}

// R1 #2: Copy-restoring router/, replacing tasks/ with an identical copy, or renaming+recreating router/
// after archiving must NOT lock and Verify must never get stuck in 409 when all manifest files are intact.
func TestSE30_02_R1_CopyRestoreAndTasksReplaceAndRebuildDoNotLock(t *testing.T) {
	for _, mode := range []string{"copy_restore_router", "replace_tasks_copy", "rename_and_rebuild_router"} {
		t.Run(mode, func(t *testing.T) {
			r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
				recoveryTask: "queued task",
				recoveryNote: "keep note",
			})
			startRouterDeletionWatch(a.routerDir())
			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
				t.Fatal(err)
			}
			// Sync so ha-router-published now records done/ in Files and recoveryTask in Deleted.
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatal("standby pull after archive failed")
			}
			stopRouterDeletionWatch(a.routerDir())

			routerDir := a.routerDir()
			switch mode {
			case "copy_restore_router":
				cpDir := filepath.Join(t.TempDir(), "router-copy")
				copyDirRecursive(t, routerDir, cpDir)
				if err := os.RemoveAll(routerDir); err != nil {
					t.Fatal(err)
				}
				copyDirRecursive(t, cpDir, routerDir)
			case "replace_tasks_copy":
				tasksDir := filepath.Join(routerDir, "memory", "tasks")
				cpTasks := filepath.Join(t.TempDir(), "tasks-copy")
				copyDirRecursive(t, tasksDir, cpTasks)
				if err := os.RemoveAll(tasksDir); err != nil {
					t.Fatal(err)
				}
				copyDirRecursive(t, cpTasks, tasksDir)
			case "rename_and_rebuild_router":
				oldDir := filepath.Join(t.TempDir(), "router-old")
				if err := os.Rename(routerDir, oldDir); err != nil {
					t.Fatal(err)
				}
				copyDirRecursive(t, oldDir, routerDir)
			}

			// Simulate real main.go boot order: startRouterDeletionWatch runs before newHAManager!
			startRouterDeletionWatch(routerDir)
			t.Cleanup(func() { stopRouterDeletionWatch(routerDir) })

			st := restartPrimaryWithArbitration(t, r.primary)
			if st.ReadOnly || st.Error != "" {
				t.Fatalf("%s locked unexpectedly despite intact content: %+v", mode, st)
			}
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatalf("%s standby pull failed after restart", mode)
			}

			// Also verify that if Router were locked and content is intact, POST /api/ha/router/verify succeeds (200).
			r.primary.ha.mu.Lock()
			r.primary.ha.routerStatus.ReadOnly = true
			r.primary.ha.routerStatus.Error = "manual lock test"
			r.primary.ha.mu.Unlock()
			if code, res := r.primary.doJSON(t, http.MethodPost, testHARecheck, map[string]any{}); code != http.StatusOK {
				t.Fatalf("%s verify with intact content must succeed 200, got %d %+v", mode, code, res)
			}
			if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
				t.Fatalf("%s standby pull after verify failed", mode)
			}
		})
	}
}

// R1 #2 (symlink): An extra symlink in router/ must NOT lock Router writes on startup (matches prod).
func TestSE30_02_R1_ExtraSymlinkDoesNotLockWrites(t *testing.T) {
	r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
		recoveryNote: "keep note",
	})
	stopRouterDeletionWatch(a.routerDir())
	if err := os.Symlink(t.TempDir(), filepath.Join(a.routerDir(), "extra-link")); err != nil {
		t.Fatal(err)
	}

	st := restartPrimaryWithArbitration(t, r.primary)
	if st.ReadOnly {
		t.Fatalf("extra symlink must not lock Router writes: %+v", st)
	}
	if err := a.checkRouterWritable(); err != nil {
		t.Fatalf("router must remain writable with extra symlink: %v", err)
	}

	// Replacing a tracked manifest file with a symlink MUST still lock!
	if err := os.Remove(filepath.Join(a.routerDir(), "extra-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(a.routerDir(), recoveryNote)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(a.routerDir(), recoveryNote)); err != nil {
		t.Fatal(err)
	}
	st = restartPrimaryWithArbitration(t, r.primary)
	if !st.ReadOnly {
		t.Fatalf("tracked file replaced by symlink must lock read-only: %+v", st)
	}
}

// R1 #3: Archive -> recreate same path -> Hub stops before scan -> file lost offline -> MUST lock!
func TestSE30_02_R1_RecreatedFileLostOfflineLocks(t *testing.T) {
	for _, syncAfterArchive := range []bool{false, true} {
		mode := "before_sync_after_archive"
		if syncAfterArchive {
			mode = "after_sync_after_archive"
		}
		t.Run(mode, func(t *testing.T) {
			r, a := newPairedNeverFailedOverPrimary(t, map[string]string{
				recoveryTask: "v1 task",
				recoveryNote: "keep note",
			})
			startRouterDeletionWatch(a.routerDir())
			t.Cleanup(func() { stopRouterDeletionWatch(a.routerDir()) })

			done := "memory/" + taskArchivePath(recoveryTask)
			if err := os.MkdirAll(filepath.Dir(filepath.Join(a.routerDir(), done)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(a.routerDir(), recoveryTask), filepath.Join(a.routerDir(), done)); err != nil {
				t.Fatal(err)
			}
			if syncAfterArchive {
				if !r.standby.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
					t.Fatal("standby pull after archive failed")
				}
			} else {
				// Wait for the watcher to persist the original archive deletion record.
				waitFor(t, "archive deletion persisted", func() bool {
					b, err := os.ReadFile(routerDeletionFile(a.routerDir()))
					return err == nil && strings.Contains(string(b), recoveryTask)
				})
			}

			// Recreate the same path with new content while Hub is running (no scan/sync follows).
			writeTestFile(t, a.routerDir(), recoveryTask, []byte("v2 recreated task"))

			// Hub stops before any scan runs; during shutdown/offline the recreated file is lost!
			stopRouterDeletionWatch(a.routerDir())
			if err := os.Remove(filepath.Join(a.routerDir(), recoveryTask)); err != nil {
				t.Fatal(err)
			}

			// Restart: the stale archive deletion record MUST NOT approve the loss of the recreated file!
			st := restartPrimaryWithArbitration(t, r.primary)
			if !st.ReadOnly {
				t.Fatalf("%s: stale deletion record approved real loss of recreated file %s: %+v", mode, recoveryTask, st)
			}
			_, lock := haStatusRouterLock(t, r.primary)
			if lock == nil || lock["reason"] != "missing_files" || !slices.Contains(lockFilesFromMap(lock), recoveryTask) {
				t.Fatalf("%s: expected missing_files lock listing %s, got %+v", mode, recoveryTask, lock)
			}
		})
	}
}
