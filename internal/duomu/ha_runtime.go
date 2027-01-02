package duomu

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const nodeHAHubsPath = "/api/node/ha/hubs"

// haNotWritingHeader is on what a hub answers while it does not take writes, as
// it may be out of date. It has the address of the hub that does, if known.
const haNotWritingHeader = "X-Duomu-Not-Writing"

func (m *haManager) markNotWriting(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" { // commands have one, and nobody else needs it
		return
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.acceptsBusinessWritesLocked() {
		w.Header().Set(haNotWritingHeader, cmp.Or(m.cfg.Lease.HolderURL, "unknown"))
	}
}

// haLeaseGate enforces split-brain write fencing on every mutating business HTTP
// request. When the Hub is fenced or running as standby, only read-only routes,
// login/logout/session, and /api/ha/* control-plane endpoints are permitted. A
// standby may also update its own program.
// In-flight mutating requests hold s.haWriteMu.RLock so fencing drains active
// business writes before taking the final handoff snapshot.
func (s *Server) haLeaseGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			if s.ha != nil && !strings.HasPrefix(p, "/api/ha/") {
				s.ha.markNotWriting(w, r)
			}
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/api/ha/") || p == "/api/login" || p == "/api/logout" || p == "/api/session" {
			next.ServeHTTP(w, r)
			return
		}
		if s.ha == nil {
			next.ServeHTTP(w, r)
			return
		}
		s.haWriteMu.RLock()
		if !s.ha.AcceptsBusinessWrites() {
			s.haWriteMu.RUnlock()
			// A standby replaces its own program without touching replicated data.
			if (p == "/api/update" || p == stageUpdatePath) && r.URL.Query().Get("machine") == "" && s.isStandbyHubRole() {
				next.ServeHTTP(w, r)
				return
			}
			s.ha.fenceIfLeaseExpired()
			st := s.ha.Status()
			s.ha.markNotWriting(w, r)
			if st.BootLoadError != "" {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"error":           "database failed to load cleanly at startup; writes are disabled: " + st.BootLoadError,
					"code":            "ha_boot_load_failed",
					"boot_load_error": st.BootLoadError,
					"role":            st.Role,
					"lease":           st.Lease,
				})
				return
			}
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": "hub is fenced or in standby mode; writes are only accepted on the active primary",
				"code":  "ha_fenced",
				"role":  st.Role,
				"lease": st.Lease,
			})
			return
		}
		defer s.haWriteMu.RUnlock()
		if lease := s.ha.businessLease(); lease != nil {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			body := r.Body
			done := make(chan struct{})
			stop := context.AfterFunc(lease.ctx, func() {
				defer close(done)
				cancel()
				if err := http.NewResponseController(w).SetReadDeadline(time.Now()); err != nil && errors.Is(err, http.ErrNotSupported) {
					if err := body.Close(); err != nil {
						log.Printf("ha: interrupt request body: %v", err)
					}
				}
			})
			defer func() {
				if !stop() {
					<-done
				}
			}()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) setHARuntimeFactory(parent context.Context, fn func(context.Context)) {
	s.haRuntimeMu.Lock()
	defer s.haRuntimeMu.Unlock()
	s.haRuntimeFactory = func() (context.CancelFunc, <-chan struct{}) {
		rctx, cancel := context.WithCancel(parent)
		done := make(chan struct{})
		go func() {
			defer close(done)
			fn(rctx)
		}()
		return cancel, done
	}
}

const activeRuntimeStopWait = 5 * time.Second

func (s *Server) startActiveRuntime() {
	if s == nil {
		return
	}
	s.haRuntimeMu.Lock()
	defer s.haRuntimeMu.Unlock()
	if s.haRuntimeCancel != nil || s.haRuntimeFactory == nil {
		return
	}
	s.currentSuper().resumeSearchBackfill()
	s.startSessionSearchIndexer()
	s.haRuntimeCancel, s.haRuntimeDone = s.haRuntimeFactory()
}

func (s *Server) stopActiveRuntime() {
	if s == nil {
		return
	}
	s.haRuntimeMu.Lock()
	cancel := s.haRuntimeCancel
	done := s.haRuntimeDone
	s.haRuntimeCancel = nil
	// Under the lock, so that this never ends the work of a later activation.
	sup, sessionRunOver := s.currentSuper(), s.getSessionIndexer().stop()
	sup.stopSearchBackfill()
	s.haRuntimeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.ext != nil {
		s.ext.mu.Lock()
		runs := make([]*extRun, 0, len(s.ext.runs))
		for _, r := range s.ext.runs {
			runs = append(runs, r)
		}
		s.ext.runs = map[string]*extRun{}
		s.ext.mu.Unlock()
		for _, r := range runs {
			r.stop(false)
		}
	}
	// One deadline for all of it: a demotion must not take longer for search.
	waitWithTimeout(activeRuntimeStopWait, func() {
		if done != nil {
			<-done
		}
		sup.waitSearchBackfill()
		<-sessionRunOver
	})
	if done != nil {
		s.haRuntimeMu.Lock()
		if s.haRuntimeDone == done {
			s.haRuntimeDone = nil
		}
		s.haRuntimeMu.Unlock()
	}
}

// reloadFromHASnapshot drains in-flight writes, verifies snapPath with SQLite
// quick_check, atomically installs it over dataDir/herd.db using an exclusive
// temporary file, reopens SQLite, and reloads Server auths, Super, and ExtHost.
func (s *Server) reloadFromHASnapshot(snapPath string) error {
	return s.reloadFromHASnapshotWithSHA(snapPath, "")
}

func (s *Server) reloadFromHASnapshotWithSHA(snapPath, wantSHA string) error {
	return s.reloadWithRouterSnapshot(snapPath, wantSHA, haRouterSnapshot{})
}

func (s *Server) reloadWithRouterSnapshot(snapPath, wantSHA string, router haRouterSnapshot) error {
	_, _, err := s.installHASnapshot(snapPath, wantSHA, router, false, time.Now(), false, nil)
	return err
}

// installHASnapshotForRestart verifies snapPath before touching live herd.db,
// preserves the pre-swap DB, installs the router tree and herd.db (sealing it
// with ha_installed_seal_v1 before the atomic rename when seal != nil), and
// either leaves herd.db closed for an imminent syscall.Exec (when s.haReexec != nil)
// or reloads in-process cleanly (when s.haReexec == nil in legacy unit tests).
func (s *Server) installHASnapshotForRestart(snapPath, wantSHA string, router haRouterSnapshot, doubtDrafts bool, now time.Time, seal *haInstalledDBSeal) (prevDBPath string, warnings []string, err error) {
	return s.installHASnapshot(snapPath, wantSHA, router, doubtDrafts, now, s.haReexec != nil, seal)
}

func (s *Server) installHASnapshot(snapPath, wantSHA string, router haRouterSnapshot, doubtDrafts bool, now time.Time, forExec bool, seal *haInstalledDBSeal) (prevDBPath string, loadWarnings []string, retErr error) {
	if s == nil || s.ha == nil {
		return "", nil, errors.New("server HA unavailable")
	}
	if strings.TrimSpace(snapPath) == "" {
		return "", nil, errors.New("snapshot path is empty")
	}
	dataDir := s.dataDir
	if dataDir == "" {
		dataDir = s.ha.dataDir
	}
	if dataDir == "" {
		return "", nil, errors.New("data directory is empty")
	}

	// Stop active background loops and drain in-flight HTTP business writes.
	s.stopActiveRuntime()
	// A switch never fails because of search. A backfill that has not ended by now
	// is left behind with its database: closing that ends all but a transaction
	// already open, which goes on in the replaced file. The new Super indexes
	// whatever its own database still lacks.
	backfillIdle := s.currentSuper().searchBackfillIdle()
	if !backfillIdle {
		log.Printf("search: the backfill of the old database did not stop in time; going on without it")
	}
	s.haWriteMu.Lock()
	defer s.haWriteMu.Unlock()

	ctx := context.Background()
	watch := &s.ha.watch
	watch.lap("stop_tasks")
	if _, err := statLocalRegularFile(snapPath); err != nil {
		return "", nil, fmt.Errorf("verify snapshot file before install: %w", err)
	}
	known, checked := s.ha.justChecked(snapPath)
	if !checked {
		if err := verifySQLiteQuickCheck(ctx, snapPath); err != nil {
			return "", nil, fmt.Errorf("verify snapshot before install: %w", err)
		}
	}
	watch.lap("check")

	realDir, err := evalExistingOrCreateDir(dataDir)
	if err != nil {
		return "", nil, err
	}

	// Keep the controller registered with the HTTP mux. Drain ongoing KB
	// operations before swapping the database it reads and writes.
	if p := s.kbPlacement; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.prepareHASnapshot(ctx, snapPath); err != nil {
			return "", nil, fmt.Errorf("verify knowledge-base placement: %w", err)
		}
	}

	// Ensure the pre-swap backup directory is safe before touching the live DB.
	if _, err := ensureNoSymlinkSubdir(realDir, haPrevDBDir); err != nil {
		return "", nil, fmt.Errorf("prepare pre-swap database directory: %w", err)
	}

	// Close any lingering live-copy read transaction so TRUNCATE checkpointing
	// is not blocked by our own reader (keep liveFile until SQLite closes).
	s.ha.closeLive("")

	dbPath := filepath.Join(realDir, "herd.db")
	var (
		preSwapPrevDir    string
		preSwapBackupPath string
		swapCommitted     bool
	)
	defer func() {
		if !swapCommitted && preSwapBackupPath != "" {
			_ = os.Remove(preSwapBackupPath)
		}
	}()

	// Pre-verify candidate DB tables BEFORE checkpointing/closing or touching
	// the live herd.db so a bad copy can never replace a good one.
	if _, err := verifyInstallableDB(ctx, snapPath); err != nil {
		return "", nil, fmt.Errorf("verify candidate herd.db before install: %w", err)
	}

	var preSwapDB *sql.DB
	if s.sup != nil && s.sup.db != nil {
		preSwapDB = s.sup.db
	} else {
		s.ha.mu.RLock()
		preSwapDB = s.ha.db
		s.ha.mu.RUnlock()
	}
	requirePreSwapDB := preSwapDB != nil
	if requirePreSwapDB {
		fi, statErr := os.Lstat(dbPath)
		if statErr != nil {
			return "", nil, fmt.Errorf("pre-swap herd.db unavailable: %w", statErr)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return "", nil, fmt.Errorf("refusing non-regular pre-swap database %q", dbPath)
		}
	}
	if !backfillIdle {
		vCtx, vCancel := context.WithTimeout(ctx, 10*time.Second)
		preSwapPrevDir, preSwapBackupPath, err = preservePreSwapDBVacuum(vCtx, realDir, dbPath, requirePreSwapDB)
		vCancel()
		if err != nil {
			return "", nil, fmt.Errorf("preserve pre-swap herd.db: %w", err)
		}
	} else if preSwapDB != nil {
		cpCtx, cpCancel := context.WithTimeout(ctx, 10*time.Second)
		res, cpErr := walCheckpointCtx(cpCtx, preSwapDB, "TRUNCATE")
		cpCancel()
		if cpErr != nil {
			return "", nil, fmt.Errorf("checkpoint pre-swap herd.db: %w", cpErr)
		}
		if res.Busy != 0 || res.Checkpointed < res.Log {
			// A concurrent reader prevented WAL truncation; fall back to VACUUM INTO
			// on a separate connection so we still preserve an immutable pre-swap copy.
			vCtx, vCancel := context.WithTimeout(ctx, 10*time.Second)
			preSwapPrevDir, preSwapBackupPath, err = preservePreSwapDBVacuum(vCtx, realDir, dbPath, requirePreSwapDB)
			vCancel()
			if err != nil {
				return "", nil, fmt.Errorf("checkpoint pre-swap herd.db incomplete (busy=%d log=%d checkpointed=%d) and vacuum fallback failed: %w", res.Busy, res.Log, res.Checkpointed, err)
			}
		}
	}

	// Both directions are fenced until the tree and DB have been installed.
	// Keep the old DB usable if the directory cannot be published.
	if router.data != nil {
		unlock := s.ha.lockRouterSnapshot()
		defer unlock()
		if err := installHARouterTree(ctx, realDir, router.data, router.origin); err != nil {
			s.ha.rejectRouterSnapshot(err)
			return "", nil, fmt.Errorf("install router: %w", err)
		}
	}
	watch.lap("router")
	// Close existing SQLite connections only at the actual commitSwapDB point
	// so copy/verify/seal failures leave the live DB open and untouched.
	var dbClosed bool
	commitSwapDB := func(src, dst string) error {
		if preSwapDB != nil {
			cpCtx, cpCancel := context.WithTimeout(ctx, 5*time.Second)
			_, _ = walCheckpointCtx(cpCtx, preSwapDB, "TRUNCATE")
			cpCancel()
		}
		var closedDBs = map[any]bool{}
		if s.sup != nil && s.sup.db != nil {
			_ = s.sup.db.Close()
			closedDBs[s.sup.db] = true
			dbClosed = true
		}
		s.ha.mu.Lock()
		oldHADB := s.ha.db
		s.ha.db = nil
		s.ha.lastSnapFP = ""
		s.ha.lastSnapSHA = ""
		s.ha.lastSnapEpoch = 0
		s.ha.lastSnapSeq = 0
		s.ha.mu.Unlock()
		if oldHADB != nil && !closedDBs[oldHADB] {
			_ = oldHADB.Close()
			closedDBs[oldHADB] = true
			dbClosed = true
		}
		s.ha.releaseLiveFile()

		wrapClosed := func(err error) error {
			if err == nil {
				return nil
			}
			if dbClosed {
				wrapped := fmt.Errorf("%w: %w", errHADBSwapClosed, err)
				s.ha.setBootLoadError(wrapped)
				return wrapped
			}
			return err
		}

		prevDir, backupPath := preSwapPrevDir, preSwapBackupPath
		stagingBackup := ""
		if backupPath == "" {
			var preserveErr error
			prevDir, backupPath, stagingBackup, preserveErr = preservePreSwapDBStaged(realDir, dst, src, requirePreSwapDB)
			if preserveErr != nil {
				return wrapClosed(fmt.Errorf("preserve pre-swap herd.db: %w", preserveErr))
			}
		} else {
			oldFI, statErr := os.Lstat(dst)
			if statErr == nil {
				newFI, newErr := os.Lstat(src)
				if newErr != nil {
					return wrapClosed(newErr)
				}
				if os.SameFile(oldFI, newFI) {
					return wrapClosed(errors.New("incoming snapshot shares inode with live herd.db"))
				}
			} else if os.IsNotExist(statErr) && requirePreSwapDB {
				return wrapClosed(fmt.Errorf("pre-swap database %q is missing: %w", dst, statErr))
			} else if !os.IsNotExist(statErr) {
				return wrapClosed(statErr)
			}
		}
		_ = os.Remove(dst + "-wal")
		_ = os.Remove(dst + "-shm")
		if err := os.Rename(src, dst); err != nil {
			if stagingBackup != "" {
				_ = os.Remove(stagingBackup)
			} else if backupPath != "" && preSwapBackupPath == "" {
				_ = os.Remove(backupPath)
			}
			return wrapClosed(err)
		}
		// Sync the parent directory immediately after rename so the new herd.db
		// directory entry is durable BEFORE any installed receipt is published.
		if err := syncDirStrict(realDir); err != nil {
			return wrapClosed(fmt.Errorf("fsync directory after herd.db rename: %w", err))
		}
		// Publish the preserved pre-swap backup ONLY AFTER herd.db has been renamed
		// so a crash between link and rename never leaves a same-inode herd-*.db
		// alongside the active database. Never silently ignore publish failure or
		// prune existing copies if publishing the new backup failed.
		publishedBackup := true
		if stagingBackup != "" && backupPath != "" {
			if err := os.Rename(stagingBackup, backupPath); err != nil {
				publishedBackup = false
				warn := fmt.Sprintf("pre-swap backup was left unpublished at %s: %v", filepath.Base(stagingBackup), err)
				log.Printf("ha: finalize pre-swap backup %s: %v", backupPath, err)
				loadWarnings = append(loadWarnings, warn)
			} else if prevDir != "" {
				if err := syncDirStrict(prevDir); err != nil {
					publishedBackup = false
					warn := fmt.Sprintf("sync pre-swap backup directory failed after publishing %s: %v", filepath.Base(backupPath), err)
					log.Printf("ha: %s", warn)
					loadWarnings = append(loadWarnings, warn)
				}
			}
		}
		swapCommitted = true
		if publishedBackup {
			prevDBPath = backupPath
			if prevDir != "" {
				prunePreSwapDBs(prevDir, haPrevDBKeep, filepath.Base(backupPath))
			}
		} else {
			prevDBPath = stagingBackup
		}
		return nil
	}
	h := sha256.New()
	// Never keep a raw descriptor across SQLite's reopen. On the move
	// path it would refer to the live inode and close would drop its locks.
	install := func(finish func(string) error) error {
		f, err := os.Open(snapPath)
		if err != nil {
			return fmt.Errorf("open snapshot: %w", err)
		}
		return errors.Join(writeAtomicWithCommitReader(realDir, "herd.db", io.TeeReader(f, h), 0o600, finish, commitSwapDB), f.Close())
	}
	if checked && known.disposable {
		wantSHA = "" // nothing is copied that could differ
		install = func(finish func(string) error) error {
			return moveNoSymlinkWithCommit(snapPath, dbPath, finish, commitSwapDB)
		}
	}
	if err := install(func(tmpPath string) error {
		if wantSHA != "" {
			gotHex := hex.EncodeToString(h.Sum(nil))
			if !strings.EqualFold(gotHex, strings.TrimSpace(wantSHA)) {
				return fmt.Errorf("%w: on-disk snapshot digest %s != %s", errHASnapMismatch, gotHex, wantSHA)
			}
		}
		watch.lap("copy")
		if !checked {
			if err := verifySQLiteQuickCheck(ctx, tmpPath); err != nil {
				return err
			}
		}
		if router.data != nil {
			if err := router.unpackDB(ctx, tmpPath); err != nil {
				return err
			}
		}
		if doubtDrafts {
			if err := doubtUnsentDraftsOnPath(ctx, tmpPath, now); err != nil {
				return fmt.Errorf("mark drafts of the lost hub: %w", err)
			}
		}
		if seal != nil {
			if err := writeInstalledDBSealOnPath(ctx, tmpPath, *seal); err != nil {
				return fmt.Errorf("seal installed herd.db: %w", err)
			}
		}
		var verifyErr error
		loadWarnings, verifyErr = verifyInstallableDB(ctx, tmpPath)
		if verifyErr != nil {
			return verifyErr
		}
		if seal != nil {
			fileSHA, fileSize, hashErr := sha256AndSizeFile(tmpPath)
			if hashErr != nil {
				return fmt.Errorf("hash installed herd.db: %w", hashErr)
			}
			seal.InstalledFileSHA256 = fileSHA
			seal.InstalledFileSize = fileSize
			seal.AlreadyOpenedInProcess = !forExec
		}
		return nil
	}); err != nil {
		return "", nil, fmt.Errorf("install restored herd.db: %w", err)
	}
	s.ha.setLoadWarnings(loadWarnings)
	watch.lap("check_copy")
	if forExec {
		// Release the live lock cleanly before syscall.Exec; the newly exec'd
		// process will open and load herd.db through the normal startup path.
		if oldSup := s.sup; oldSup != nil {
			oldSup.endLifetime()
			oldSup.releaseHubLiveLock()
		}
		return prevDBPath, loadWarnings, nil
	}
	defer watch.lap("load")

	if oldSup := s.sup; oldSup != nil {
		if fi, statErr := os.Lstat(dbPath); statErr == nil {
			s.ha.setVerifiedInstalledDBInfo(fi)
		}
		newSup, err := newSuper(s, realDir)
		if err != nil {
			return prevDBPath, loadWarnings, fmt.Errorf("reload super from snapshot: %w", err)
		}
		s.setSuper(newSup)
		oldSup.endLifetime()
		s.resetUpgradeTracker()
		oldSup.releaseHubLiveLock()
		if p := s.kbPlacement; p != nil {
			if err := p.reloadHAPlacement(newSup); err != nil {
				return prevDBPath, loadWarnings, fmt.Errorf("reload knowledge-base placement: %w", err)
			}
		}
		if s.ext != nil {
			newExt, extWarn, extErr := newExtHostChecked(s, newSup, realDir)
			if extErr != nil {
				s.ha.setBootLoadError(extErr)
				return prevDBPath, loadWarnings, fmt.Errorf("reload extensions from snapshot: %w", extErr)
			}
			s.ext = newExt
			newSup.wb.ext = s.ext
			newSup.reconcileStaleConvErrors()
			if len(extWarn) > 0 {
				loadWarnings = extWarn
				s.ha.setLoadWarnings(extWarn)
			}
		}
		s.ha.mu.Lock()
		s.ha.db = newSup.db
		s.ha.bootLoadErr = ""
		s.ha.mu.Unlock()
		if s.auths != nil {
			if err := s.auths.reloadFromDB(newSup.db); err != nil {
				return prevDBPath, loadWarnings, fmt.Errorf("reload auths: %w", err)
			}
		}
		if s.herdr != nil {
			loadAgentNames(newSup.db, s.herdr)
			loadAgentRuns(newSup.db, s.herdr)
		}
		return prevDBPath, loadWarnings, nil
	}

	newDB, err := openDB(dbPath)
	if err != nil {
		return prevDBPath, loadWarnings, fmt.Errorf("reopen herd.db: %w", err)
	}
	if fi, statErr := os.Lstat(dbPath); statErr == nil {
		s.ha.setVerifiedInstalledDBInfo(fi)
	}
	s.ha.mu.Lock()
	s.ha.db = newDB
	s.ha.bootLoadErr = ""
	s.ha.mu.Unlock()
	if s.auths != nil {
		if err := s.auths.reloadFromDB(newDB); err != nil {
			return prevDBPath, loadWarnings, fmt.Errorf("reload auths: %w", err)
		}
	}
	return prevDBPath, loadWarnings, nil
}

// evalExistingOrCreateDir creates baseDir if needed and returns its
// symlink-resolved physical path so symlinked system HOME directories work cleanly.
func evalExistingOrCreateDir(baseDir string) (string, error) {
	if strings.TrimSpace(baseDir) == "" {
		return "", errors.New("empty directory")
	}
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// ensureNoSymlinkSubdir resolves baseDir (handling system HOME symlinks) and
// creates/verifies subName inside it while rejecting symlinks on subName itself.
func ensureNoSymlinkSubdir(baseDir, subName string) (string, error) {
	if strings.TrimSpace(subName) == "" || strings.ContainsAny(subName, `/\`) || subName == "." || subName == ".." {
		return "", errors.New("invalid subdirectory name")
	}
	realBase, err := evalExistingOrCreateDir(baseDir)
	if err != nil {
		return "", err
	}
	subPath := filepath.Join(realBase, subName)
	if fi, err := os.Lstat(subPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symlink target directory %q", subName)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("target %q is not a directory", subName)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	} else {
		if err := os.Mkdir(subPath, 0o700); err != nil && !os.IsExist(err) {
			return "", err
		}
		fi, err := os.Lstat(subPath)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", fmt.Errorf("refusing non-directory/symlink %q", subName)
		}
	}
	realSub, err := filepath.EvalSymlinks(subPath)
	if err != nil {
		return "", err
	}
	prefix := realBase
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if !strings.HasPrefix(realSub, prefix) {
		return "", errors.New("subdirectory escapes verified root")
	}
	return realSub, nil
}

// writeAtomicVerifiedFile writes data into an exclusive random temp file in dir,
// runs verifyFn on that exact file (if non-nil), verifies the final path is not
// a symlink, and atomically renames the temp file into place.
func writeAtomicVerifiedFile(dir, finalName string, data []byte, perm os.FileMode, verifyFn func(string) error) error {
	return writeAtomicWithCommit(dir, finalName, data, perm, verifyFn, os.Rename)
}

func writeAtomicWithCommit(dir, finalName string, data []byte, perm os.FileMode, verifyFn func(string) error, commit func(string, string) error) error {
	return writeAtomicWithCommitReader(dir, finalName, bytes.NewReader(data), perm, verifyFn, commit)
}

const haAtomicTempPrefix = ".tmp-ha-"

func moveNoSymlink(from, to string, finish func(string) error) error {
	return moveNoSymlinkWithCommit(from, to, finish, os.Rename)
}

func moveNoSymlinkWithCommit(from, to string, finish func(string) error, commit func(string, string) error) error {
	if err := finish(from); err != nil {
		return err
	}
	if fi, err := os.Lstat(to); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink destination %q", to)
	}
	if err := commit(from, to); err != nil {
		return err
	}
	return syncDirStrict(filepath.Dir(to))
}

func syncDirStrict(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil && (errors.Is(syncErr, os.ErrInvalid) || strings.Contains(syncErr.Error(), "invalid argument")) {
		syncErr = nil
	}
	return errors.Join(syncErr, closeErr)
}

const (
	haPrevDBDir  = "ha-prev-db"
	haPrevDBKeep = 3
)

// verifyInstallableDB opens a candidate herd.db read-only before it replaces
// the live database and checks that startup tables (core Super tables, timers,
// ext_convs, and ext_action_echo_holds) are queryable and scannable. Single-row
// JSON decode failures in ext_convs are returned as warnings (quarantined on
// load) rather than fatal errors.
func verifyInstallableDB(ctx context.Context, dbPath string) ([]string, error) {
	dsn, err := sqliteFileDSN(dbPath, "mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// Verify core Super & extension tables are readable.
	for _, q := range []string{
		`SELECT k, v FROM kv LIMIT 1`,
		`SELECT data FROM triggers LIMIT 1`,
		`SELECT data FROM entries LIMIT 1`,
		`SELECT data FROM threads LIMIT 1`,
		`SELECT data FROM workers LIMIT 1`,
		`SELECT data FROM task_followups LIMIT 1`,
		`SELECT ref FROM ext_outbox LIMIT 1`,
		`SELECT id FROM inbox_drafts LIMIT 1`,
	} {
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("verify table (%s): %w", q, err)
		}
		if rows.Next() {
			cols, _ := rows.Columns()
			dest := make([]any, len(cols))
			for i := range dest {
				var raw any
				dest[i] = &raw
			}
			if err := rows.Scan(dest...); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan table (%s): %w", q, err)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate table (%s): %w", q, err)
		}
		_ = rows.Close()
	}

	// Strict timers check matches Super startup behavior.
	if err := loadTimersStrict(db, func(*Timer) {}); err != nil {
		return nil, fmt.Errorf("verify timers: %w", err)
	}

	// Verify ext_convs query/scan and collect single-row decode warnings.
	rows, err := db.QueryContext(ctx, `SELECT id, data FROM ext_convs`)
	if err != nil {
		return nil, fmt.Errorf("verify ext_convs: %w", err)
	}
	var warnings []string
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan ext_convs: %w", err)
		}
		var c InboxConv
		if err := json.Unmarshal([]byte(data), &c); err != nil {
			warnings = append(warnings, "ext_convs:"+id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate ext_convs: %w", err)
	}
	_ = rows.Close()

	// Verify ext_action_echo_holds query/scan.
	holdRows, err := db.QueryContext(ctx, `SELECT id, data FROM ext_action_echo_holds ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("verify ext_action_echo_holds: %w", err)
	}
	for holdRows.Next() {
		var id, data string
		if err := holdRows.Scan(&id, &data); err != nil {
			_ = holdRows.Close()
			return nil, fmt.Errorf("scan ext_action_echo_holds: %w", err)
		}
	}
	if err := holdRows.Err(); err != nil {
		_ = holdRows.Close()
		return nil, fmt.Errorf("iterate ext_action_echo_holds: %w", err)
	}
	_ = holdRows.Close()

	return warnings, nil
}

// errHADBSwapClosed indicates that the live SQLite connection was already
// closed when an error occurred during pre-swap preservation or rename. The
// process must not continue serving or retrying on the closed handle.
var errHADBSwapClosed = errors.New("database closed during snapshot swap")

// preservePreSwapDBStaged stages the checkpointed, closed pre-swap herd.db under
// <realDir>/ha-prev-db/ as a .pending file so a crash before os.Rename never
// leaves a published herd-*.db sharing the same inode as the active database.
func preservePreSwapDBStaged(realDir, dbPath, incomingPath string, requireExisting bool) (prevDir, backupPath, stagingPath string, err error) {
	oldFI, err := os.Lstat(dbPath)
	if os.IsNotExist(err) {
		if requireExisting {
			return "", "", "", fmt.Errorf("pre-swap database %q is missing: %w", dbPath, err)
		}
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	if oldFI.Mode()&os.ModeSymlink != 0 || !oldFI.Mode().IsRegular() {
		return "", "", "", fmt.Errorf("refusing non-regular pre-swap database %q", dbPath)
	}
	newFI, err := os.Lstat(incomingPath)
	if err != nil {
		return "", "", "", err
	}
	if os.SameFile(oldFI, newFI) {
		return "", "", "", errors.New("incoming snapshot shares inode with live herd.db")
	}
	if walFI, err := os.Lstat(dbPath + "-wal"); err == nil {
		if walFI.Size() > 0 {
			return "", "", "", fmt.Errorf("pre-swap herd.db-wal still has %d bytes after checkpoint", walFI.Size())
		}
	} else if !os.IsNotExist(err) {
		return "", "", "", err
	}
	prevDir, err = ensureNoSymlinkSubdir(realDir, haPrevDBDir)
	if err != nil {
		return "", "", "", err
	}
	name, err := nextPreSwapDBName(prevDir, time.Now().UTC())
	if err != nil {
		return "", "", "", err
	}
	backupPath = filepath.Join(prevDir, name)
	stagingName := name + ".pending"
	stagingPath = filepath.Join(prevDir, stagingName)
	_ = os.Remove(stagingPath)
	if linkErr := os.Link(dbPath, stagingPath); linkErr != nil {
		f, openErr := os.Open(dbPath)
		if openErr != nil {
			return "", "", "", errors.Join(linkErr, openErr)
		}
		copyErr := errors.Join(writeAtomicWithCommitReader(prevDir, stagingName, f, oldFI.Mode().Perm(), nil, os.Rename), f.Close())
		if copyErr != nil {
			return "", "", "", errors.Join(linkErr, copyErr)
		}
	} else if err := syncDirStrict(prevDir); err != nil {
		_ = os.Remove(stagingPath)
		return "", "", "", err
	}
	return prevDir, backupPath, stagingPath, nil
}

// cleanPreSwapDBDir reconciles <dataDir>/ha-prev-db/ on startup:
//   - A *.pending file is removed ONLY when confirmed to share the exact inode
//     of the active herd.db (crash happened before os.Rename(new, herd.db)).
//   - A *.pending file with a distinct inode from active herd.db is the ONLY
//     preserved copy of the pre-swap database (crash happened between os.Rename
//     and publishing the backup): NEVER delete it; publish it to herd-*.db,
//     fsync prevDir, and only then prune old copies.
//   - If active herd.db cannot be stated, NEVER delete any *.pending file.
//   - Any already-published herd-*.db that shares the exact inode of active
//     herd.db is removed so active writes cannot mutate a preserved copy.
func cleanPreSwapDBDir(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	prevDir := filepath.Join(dataDir, haPrevDBDir)
	entries, err := os.ReadDir(prevDir)
	if err != nil {
		return
	}
	liveFI, liveErr := os.Lstat(filepath.Join(dataDir, "herd.db"))
	var (
		dirty          bool
		publishedNames []string
	)
	var maxPublishedSeq uint64
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "herd-") && strings.HasSuffix(n, ".db") {
			if s := parsePreSwapSeq(n); s > maxPublishedSeq {
				maxPublishedSeq = s
			}
		}
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(prevDir, name)
		if strings.HasSuffix(name, ".pending") {
			if liveErr != nil {
				log.Printf("ha: preserving unpublished pre-swap backup %s because active herd.db could not be stated: %v", name, liveErr)
				continue
			}
			fi, statErr := os.Lstat(p)
			if statErr != nil {
				continue
			}
			if os.SameFile(liveFI, fi) {
				if rmErr := os.Remove(p); rmErr == nil {
					dirty = true
				}
				continue
			}
			// Distinct inode from active herd.db: publish this preserved pre-swap copy!
			// Give it a strictly newer monotonic sequence if it lacks one or is not
			// strictly newer than existing published backups, so clock skew can never
			// sort it older than existing copies.
			base := strings.TrimSuffix(name, ".pending")
			baseSeq := parsePreSwapSeq(base)
			var targetName string
			if strings.HasPrefix(base, "herd-") && strings.HasSuffix(base, ".db") && baseSeq > maxPublishedSeq {
				if _, err := os.Lstat(filepath.Join(prevDir, base)); os.IsNotExist(err) {
					targetName = base
				}
			}
			if targetName == "" {
				var nameErr error
				targetName, nameErr = nextPreSwapDBName(prevDir, time.Now().UTC())
				if nameErr != nil {
					log.Printf("ha: failed to pick publish name for pre-swap backup %s (leaving intact): %v", name, nameErr)
					continue
				}
			}
			target := filepath.Join(prevDir, targetName)
			if renErr := os.Rename(p, target); renErr != nil {
				log.Printf("ha: failed to publish pre-swap backup %s -> %s (leaving intact): %v", name, targetName, renErr)
				continue
			}
			if s := parsePreSwapSeq(targetName); s > maxPublishedSeq {
				maxPublishedSeq = s
			}
			log.Printf("ha: published recovered pre-swap backup %s", targetName)
			dirty = true
			publishedNames = append(publishedNames, targetName)
			continue
		}
		if liveErr == nil && strings.HasPrefix(name, "herd-") && strings.HasSuffix(name, ".db") {
			if fi, err := os.Lstat(p); err == nil && os.SameFile(liveFI, fi) {
				if rmErr := os.Remove(p); rmErr == nil {
					dirty = true
				}
			}
		}
	}
	if dirty {
		if syncErr := syncDirStrict(prevDir); syncErr != nil {
			log.Printf("ha: sync pre-swap backup dir %s: %v", prevDir, syncErr)
			return
		}
	}
	if len(publishedNames) > 0 {
		prunePreSwapDBs(prevDir, haPrevDBKeep, publishedNames...)
	}
}

// preservePreSwapDBVacuum creates a self-contained copy of dbPath under
// <realDir>/ha-prev-db/ via SQLite VACUUM INTO on a separate connection when
// a background search backfill still holds the live connection.
func preservePreSwapDBVacuum(ctx context.Context, realDir, dbPath string, requireExisting bool) (prevDir, backupPath string, err error) {
	oldFI, err := os.Lstat(dbPath)
	if os.IsNotExist(err) {
		if requireExisting {
			return "", "", fmt.Errorf("pre-swap database %q is missing: %w", dbPath, err)
		}
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if oldFI.Mode()&os.ModeSymlink != 0 || !oldFI.Mode().IsRegular() {
		return "", "", fmt.Errorf("refusing non-regular pre-swap database %q", dbPath)
	}
	prevDir, err = ensureNoSymlinkSubdir(realDir, haPrevDBDir)
	if err != nil {
		return "", "", err
	}
	name, err := nextPreSwapDBName(prevDir, time.Now().UTC())
	if err != nil {
		return "", "", err
	}
	backupPath = filepath.Join(prevDir, name)
	tmpPath := filepath.Join(prevDir, haAtomicTempPrefix+"vacuum-"+randomToken()+".db")
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	dsn, err := sqliteFileDSN(dbPath, "_pragma=busy_timeout(2000)")
	if err != nil {
		return "", "", err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", "", err
	}
	db.SetMaxOpenConns(1)
	_, execErr := db.ExecContext(ctx, "VACUUM INTO ?", tmpPath)
	closeErr := db.Close()
	if execErr != nil {
		return "", "", errors.Join(execErr, closeErr)
	}
	if closeErr != nil {
		return "", "", closeErr
	}
	if err := os.Chmod(tmpPath, oldFI.Mode().Perm()); err != nil {
		return "", "", err
	}
	if f, openErr := os.Open(tmpPath); openErr == nil {
		syncErr := f.Sync()
		cErr := f.Close()
		if err := errors.Join(syncErr, cErr); err != nil {
			return "", "", err
		}
	} else {
		return "", "", openErr
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		return "", "", err
	}
	if err := syncDirStrict(prevDir); err != nil {
		return "", "", err
	}
	cleanup = false
	return prevDir, backupPath, nil
}

// parsePreSwapSeq extracts the monotonic sequence prefix from a pre-swap
// backup filename "herd-s<digits>-...db" (or ".pending"). Legacy unnumbered
// wall-clock filenames ("herd-YYYYMMDD...db") return 0.
func parsePreSwapSeq(name string) uint64 {
	base := strings.TrimSuffix(name, ".pending")
	rest, ok := strings.CutPrefix(base, "herd-s")
	if !ok {
		return 0
	}
	dash := strings.IndexByte(rest, '-')
	if dash <= 0 {
		return 0
	}
	var seq uint64
	for i := 0; i < dash; i++ {
		ch := rest[i]
		if ch < '0' || ch > '9' {
			return 0
		}
		seq = seq*10 + uint64(ch-'0')
	}
	return seq
}

// nextPreSwapDBName assigns a strictly monotonic pre-swap backup filename
// ("herd-s<06d>-<utc-stamp>.db") so handover order never depends on wall-clock
// monotonicity.
func nextPreSwapDBName(prevDir string, now time.Time) (string, error) {
	var (
		maxSeq   uint64
		maxStamp string
	)
	entries, err := os.ReadDir(prevDir)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	for _, e := range entries {
		n := e.Name()
		base := strings.TrimSuffix(n, ".pending")
		if !strings.HasPrefix(base, "herd-") || !strings.HasSuffix(base, ".db") {
			continue
		}
		if seq := parsePreSwapSeq(base); seq > maxSeq {
			maxSeq = seq
		}
		stampPart := strings.TrimSuffix(strings.TrimPrefix(base, "herd-"), ".db")
		if strings.HasPrefix(stampPart, "s") {
			if idx := strings.IndexByte(stampPart, '-'); idx > 0 {
				stampPart = stampPart[idx+1:]
			}
		}
		if stampPart > maxStamp {
			maxStamp = stampPart
		}
	}
	stamp := now.UTC().Format("20060102T150405.000000000Z")
	if maxStamp != "" && stamp < maxStamp {
		log.Printf("ha: wall clock (%s) is behind existing pre-swap backup (%s); ordering by monotonic sequence s%06d", stamp, maxStamp, maxSeq+1)
	}
	for seq := maxSeq + 1; ; seq++ {
		name := fmt.Sprintf("herd-s%06d-%s.db", seq, stamp)
		_, statErr := os.Lstat(filepath.Join(prevDir, name))
		_, pendErr := os.Lstat(filepath.Join(prevDir, name+".pending"))
		if os.IsNotExist(statErr) && os.IsNotExist(pendErr) {
			return name, nil
		}
		if statErr != nil && !os.IsNotExist(statErr) {
			return "", statErr
		}
		if pendErr != nil && !os.IsNotExist(pendErr) {
			return "", pendErr
		}
	}
}

func prunePreSwapDBs(prevDir string, keep int, protect ...string) {
	if prevDir == "" || keep <= 0 {
		return
	}
	entries, err := os.ReadDir(prevDir)
	if err != nil {
		log.Printf("ha: list pre-swap databases: %v", err)
		return
	}
	protected := make(map[string]bool, len(protect))
	for _, name := range protect {
		if name != "" {
			protected[name] = true
		}
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		n := e.Name()
		if strings.HasPrefix(n, "herd-") && strings.HasSuffix(n, ".db") {
			names = append(names, n)
		}
	}
	if len(names) <= keep {
		return
	}
	// Order by monotonic handover sequence first (seq == 0 legacy files sort
	// before any seq > 0 files), breaking ties by filename. Never prune any
	// filename in protect (e.g. the copy just published).
	sort.Slice(names, func(i, j int) bool {
		si, sj := parsePreSwapSeq(names[i]), parsePreSwapSeq(names[j])
		if si != sj {
			return si < sj
		}
		return names[i] < names[j]
	})
	toDelete := len(names) - keep
	deleted := 0
	for _, old := range names {
		if deleted >= toDelete {
			break
		}
		if protected[old] {
			continue
		}
		p := filepath.Join(prevDir, old)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			log.Printf("ha: prune pre-swap database %s: %v", old, err)
			continue
		}
		_ = os.Remove(p + "-wal")
		_ = os.Remove(p + "-shm")
		deleted++
	}
}

func writeAtomicWithCommitReader(dir, finalName string, r io.Reader, perm os.FileMode, verifyFn func(string) error, commit func(string, string) error) error {
	if strings.TrimSpace(finalName) == "" || strings.ContainsAny(finalName, `/\`) || finalName == "." || finalName == ".." {
		return errors.New("invalid target filename")
	}
	finalPath := filepath.Join(dir, finalName)
	if fi, err := os.Lstat(finalPath); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink destination %q", finalName)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(dir, haAtomicTempPrefix+"*")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if verifyFn != nil {
		if err := verifyFn(tmpPath); err != nil {
			return err
		}
	}
	// Re-verify destination was not swapped to a symlink before rename.
	if fi, err := os.Lstat(finalPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink destination %q", finalName)
	}
	if err := commit(tmpPath, finalPath); err != nil {
		return err
	}
	cleanup = false
	return syncDirStrict(dir)
}

// ---------------------------------------------------------------- node hub candidate sync

func (s *Server) setNodeHubs(hubs []string) {
	if s == nil {
		return
	}
	cp := make([]string, len(hubs))
	copy(cp, hubs)
	s.nodeHubsMu.Lock()
	s.nodeHubs = cp
	s.nodeHubsMu.Unlock()
}

func (s *Server) getNodeHubs() []string {
	if s == nil {
		return nil
	}
	s.nodeHubsMu.RLock()
	defer s.nodeHubsMu.RUnlock()
	cp := make([]string, len(s.nodeHubs))
	copy(cp, s.nodeHubs)
	return cp
}

// nodeHAHubs receives an updated list of Hub failover candidate URLs from the
// active Hub, updates the live reconnect list, and atomically persists node.json.
func (s *Server) nodeHAHubs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Hubs []string `json:"hubs"`
	}
	if !decode(w, r, &body) {
		return
	}
	seen := map[string]bool{}
	var clean []string
	for _, raw := range body.Hubs {
		u, err := normalizeHAURL(raw)
		if err != nil {
			continue
		}
		if !seen[u] {
			seen[u] = true
			clean = append(clean, u)
		}
	}
	if len(clean) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "at least one valid hub URL is required"})
		return
	}
	cfgDir := s.nodeConfigDir
	if cfgDir == "" {
		cfgDir = s.dataDir
	}
	if cfgDir != "" {
		realDir, err := evalExistingOrCreateDir(cfgDir)
		if err != nil {
			log.Printf("ha: resolve node config dir %q: %v", cfgDir, err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to access node config directory"})
			return
		}
		cfgPath := filepath.Join(realDir, "node.json")
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			log.Printf("ha: read node.json for hub update: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to read node.json"})
			return
		}
		var cfg nodeConfig
		if err := json.Unmarshal(b, &cfg); err != nil {
			log.Printf("ha: parse node.json for hub update: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to parse node.json"})
			return
		}
		if strings.TrimSpace(cfg.Token) == "" {
			log.Printf("ha: refuse to overwrite node.json without pairing token")
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "node.json missing pairing token"})
			return
		}
		if cfg.Hub == "" {
			cfg.Hub = clean[0]
		}
		cfg.Hubs = clean
		out, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			log.Printf("ha: marshal node.json for hub update: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to encode node.json"})
			return
		}
		if err := writeAtomicVerifiedFile(realDir, "node.json", out, 0o600, nil); err != nil {
			log.Printf("ha: write node.json for hub update: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to persist node.json"})
			return
		}
	}
	s.setNodeHubs(clean)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "hubs": clean})
}

// copyFileNoSymlink copies a regular file into dst, refusing symlink sources.
func copyFileNoSymlink(src, dst string, perm os.FileMode) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("source %q is not a regular file", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	return writeAtomicVerifiedFile(filepath.Dir(dst), filepath.Base(dst), data, perm, nil)
}
