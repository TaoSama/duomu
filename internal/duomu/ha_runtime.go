package duomu

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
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
	if s == nil || s.ha == nil {
		return errors.New("server HA unavailable")
	}
	if strings.TrimSpace(snapPath) == "" {
		return errors.New("snapshot path is empty")
	}
	dataDir := s.dataDir
	if dataDir == "" {
		dataDir = s.ha.dataDir
	}
	if dataDir == "" {
		return errors.New("data directory is empty")
	}

	// Stop active background loops and drain in-flight HTTP business writes.
	s.stopActiveRuntime()
	// A switch never fails because of search. A backfill that has not ended by now
	// is left behind with its database: closing that ends all but a transaction
	// already open, which goes on in the replaced file. The new Super indexes
	// whatever its own database still lacks.
	if !s.currentSuper().searchBackfillIdle() {
		log.Printf("search: the backfill of the old database did not stop in time; going on without it")
	}
	s.haWriteMu.Lock()
	defer s.haWriteMu.Unlock()

	ctx := context.Background()
	watch := &s.ha.watch
	watch.lap("stop_tasks")
	if _, err := statLocalRegularFile(snapPath); err != nil {
		return fmt.Errorf("verify snapshot file before install: %w", err)
	}
	known, checked := s.ha.justChecked(snapPath)
	if !checked {
		if err := verifySQLiteQuickCheck(ctx, snapPath); err != nil {
			return fmt.Errorf("verify snapshot before install: %w", err)
		}
	}
	watch.lap("check")

	realDir, err := evalExistingOrCreateDir(dataDir)
	if err != nil {
		return err
	}

	// Keep the controller registered with the HTTP mux. Drain ongoing KB
	// operations before swapping the database it reads and writes.
	if p := s.kbPlacement; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.prepareHASnapshot(ctx, snapPath); err != nil {
			return fmt.Errorf("verify knowledge-base placement: %w", err)
		}
	}

	// Both directions are fenced until the tree and DB have been installed.
	// Keep the old DB usable if the directory cannot be published.
	if router.data != nil {
		unlock := s.ha.lockRouterSnapshot()
		defer unlock()
		if err := installHARouterTree(ctx, realDir, router.data, router.origin); err != nil {
			s.ha.rejectRouterSnapshot(err)
			return fmt.Errorf("install router: %w", err)
		}
	}
	watch.lap("router")
	// Close existing SQLite connections cleanly before swapping herd.db.
	var closedDBs = map[any]bool{}
	if s.sup != nil && s.sup.db != nil {
		_ = s.sup.db.Close()
		closedDBs[s.sup.db] = true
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
	}
	dbPath := filepath.Join(realDir, "herd.db")
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	s.ha.releaseLiveFile()
	h := sha256.New()
	// Never keep a raw descriptor across SQLite's reopen. On the move
	// path it would refer to the live inode and close would drop its locks.
	install := func(finish func(string) error) error {
		f, err := os.Open(snapPath)
		if err != nil {
			return fmt.Errorf("open snapshot: %w", err)
		}
		return errors.Join(writeAtomicWithCommitReader(realDir, "herd.db", io.TeeReader(f, h), 0o600, finish, os.Rename), f.Close())
	}
	if checked && known.disposable {
		wantSHA = "" // nothing is copied that could differ
		install = func(finish func(string) error) error { return moveNoSymlink(snapPath, dbPath, finish) }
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
			return router.unpackDB(ctx, tmpPath)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("install restored herd.db: %w", err)
	}
	watch.lap("check_copy")
	defer watch.lap("load")

	if oldSup := s.sup; oldSup != nil {
		newSup, err := newSuper(s, realDir)
		if err != nil {
			return fmt.Errorf("reload super from snapshot: %w", err)
		}
		s.setSuper(newSup)
		oldSup.endLifetime()
		s.resetUpgradeTracker()
		oldSup.releaseHubLiveLock()
		if p := s.kbPlacement; p != nil {
			if err := p.reloadHAPlacement(newSup); err != nil {
				return fmt.Errorf("reload knowledge-base placement: %w", err)
			}
		}
		if s.ext != nil {
			s.ext.reloadFromDB(newSup)
			newSup.wb.ext = s.ext
			newSup.reconcileStaleConvErrors()
		}
		s.ha.mu.Lock()
		s.ha.db = newSup.db
		s.ha.mu.Unlock()
		if s.auths != nil {
			if err := s.auths.reloadFromDB(newSup.db); err != nil {
				return fmt.Errorf("reload auths: %w", err)
			}
		}
		if s.herdr != nil {
			loadAgentNames(newSup.db, s.herdr)
			loadAgentRuns(newSup.db, s.herdr)
		}
		return nil
	}

	newDB, err := openDB(dbPath)
	if err != nil {
		return fmt.Errorf("reopen herd.db: %w", err)
	}
	s.ha.mu.Lock()
	s.ha.db = newDB
	s.ha.mu.Unlock()
	if s.auths != nil {
		if err := s.auths.reloadFromDB(newDB); err != nil {
			return fmt.Errorf("reload auths: %w", err)
		}
	}
	return nil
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
	if err := finish(from); err != nil {
		return err
	}
	if fi, err := os.Lstat(to); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink destination %q", to)
	}
	return os.Rename(from, to)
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
	return nil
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
