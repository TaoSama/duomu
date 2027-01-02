package duomu

import (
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
	"strings"
	"time"
)

const haInstalledSealKVKey = "ha_installed_seal_v1"

// haInstalledDBSeal is written into kv inside the newly installed herd.db
// BEFORE the atomic rename and BEFORE HAInstalledReceipt{State:"installed"} is
// persisted. It survives WAL mode, schema migrations, and normal restarts while
// rejecting missing, 0-byte, unrelated, and older copies of herd.db.
type haInstalledDBSeal struct {
	Seal                   string `json:"seal"`
	OpID                   string `json:"op_id"`
	Action                 string `json:"action"`
	Epoch                  uint64 `json:"epoch"`
	Seq                    uint64 `json:"seq"`
	SHA256                 string `json:"sha256"`
	InstalledFileSHA256    string `json:"-"`
	InstalledFileSize      int64  `json:"-"`
	AlreadyOpenedInProcess bool   `json:"-"`
}

func sha256AndSizeFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func writeInstalledDBSealOnPath(ctx context.Context, dbPath string, seal haInstalledDBSeal) error {
	if strings.TrimSpace(seal.Seal) == "" {
		return errors.New("empty install database seal")
	}
	raw, err := json.Marshal(seal)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
	if err != nil {
		return fmt.Errorf("open candidate db for seal: %w", err)
	}
	db.SetMaxOpenConns(1)
	var hasKV int
	if err := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='kv'`).Scan(&hasKV); err != nil {
		_ = db.Close()
		return fmt.Errorf("candidate db missing kv table: %w", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, haInstalledSealKVKey, string(raw)); err != nil {
		_ = db.Close()
		return fmt.Errorf("write install seal: %w", err)
	}
	_, _ = walCheckpointCtx(ctx, db, "TRUNCATE")
	if err := db.Close(); err != nil {
		return fmt.Errorf("close sealed candidate db: %w", err)
	}
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")
	if f, err := os.Open(dbPath); err == nil {
		syncErr := f.Sync()
		closeErr := f.Close()
		if syncErr != nil {
			return fmt.Errorf("fsync sealed candidate db: %w", syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close synced candidate db: %w", closeErr)
		}
	} else {
		return fmt.Errorf("reopen sealed candidate db for fsync: %w", err)
	}
	return nil
}

func verifyDBMatchesReceipt(ctx context.Context, db *sql.DB, inst *HAInstalledReceipt) error {
	if inst == nil {
		return errors.New("no installed snapshot receipt")
	}
	if db == nil {
		return errors.New("installed database is not open")
	}
	if strings.TrimSpace(inst.DBSeal) == "" {
		return errors.New("installed receipt is missing database seal")
	}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k = ?`, haInstalledSealKVKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("installed database does not match handover receipt (missing install seal)")
	}
	if err != nil {
		return fmt.Errorf("installed database does not match handover receipt (%w)", err)
	}
	var got haInstalledDBSeal
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		return fmt.Errorf("installed database seal unreadable: %w", err)
	}
	if got.Seal != inst.DBSeal ||
		got.OpID != inst.OpID ||
		got.Action != inst.Action ||
		got.Epoch != inst.Epoch ||
		got.Seq != inst.Seq ||
		!strings.EqualFold(got.SHA256, strings.TrimSpace(inst.SHA256)) {
		return fmt.Errorf("installed database does not match handover receipt (op=%q/%q epoch=%d/%d seq=%d/%d)",
			got.OpID, inst.OpID, got.Epoch, inst.Epoch, got.Seq, inst.Seq)
	}
	return nil
}

// verifyAndPinHandoverInstalledDB runs BEFORE openDB can create tables or run
// migrations on dir/herd.db. On a normal start without a recorded handover
// receipt it returns (nil, nil) so first-time creation works normally.
//
// When a handover receipt is recorded:
//   - If BootVerified is already true (the Hub restarted again after opening
//     herd.db but before promoting), it VOIDS the install receipt durably (while
//     preserving Pending on primary) and fails closed — an earlier process's
//     verification NEVER authorises a later process.
//   - On the first cold start after install, it verifies in exact order:
//     1. regular file, 2. not empty, 3. no leftover WAL, 4. size and SHA-256,
//     5. read-only kv install seal match.
//   - It then marks BootVerified=true durably and returns the pinned os.FileInfo
//     (inode) for THIS process only.
func verifyAndPinHandoverInstalledDB(dataDir string) (os.FileInfo, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, nil
	}
	statePath := filepath.Join(dataDir, haLocalStateFileName)
	b, err := os.ReadFile(statePath)
	if err != nil {
		// Missing local state = normal first start; unreadable JSON is gated by loadLocalState().
		return nil, nil
	}
	var st HALocalState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, nil
	}
	hasHandover := (st.Installed != nil && st.Installed.State == "installed") ||
		(st.Pending != nil && st.Pending.Stage == "failback_installed")
	if !hasHandover {
		return nil, nil
	}
	if st.Installed == nil || st.Installed.State != "installed" {
		return nil, fmt.Errorf("handover %s recorded without an installed database receipt", st.Pending.Stage)
	}
	if st.Installed.BootVerified {
		// Earlier process already verified & opened herd.db and restarted before
		// promotion. Void Installed durably (keep Pending intact!) so a later
		// process is never authorised by a previous process's verification.
		st.Installed = nil
		if realDir, dirErr := evalExistingOrCreateDir(dataDir); dirErr == nil {
			if out, mErr := json.MarshalIndent(st, "", "  "); mErr == nil {
				_ = writeAtomicVerifiedFile(realDir, haLocalStateFileName, out, 0o600, nil)
			}
		}
		return nil, errors.New("hub restarted after opening installed database before promotion; install receipt voided")
	}

	dbPath := filepath.Join(dataDir, "herd.db")
	// 1. Regular file.
	fi, err := os.Lstat(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("installed database missing before restart: %s", dbPath)
		}
		return nil, fmt.Errorf("stat installed database before restart: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("installed database is not a regular file: %s", dbPath)
	}
	// 2. Not empty.
	if fi.Size() == 0 {
		return nil, fmt.Errorf("installed database is empty (0 bytes) before restart: %s", dbPath)
	}
	// 3. No leftover WAL.
	if _, walErr := os.Lstat(dbPath + "-wal"); walErr == nil {
		return nil, fmt.Errorf("leftover WAL file beside newly installed database before restart: %s-wal", dbPath)
	} else if !os.IsNotExist(walErr) {
		return nil, fmt.Errorf("stat WAL beside installed database before restart: %w", walErr)
	}
	// 4. Exact size and SHA-256 hash.
	if st.Installed.InstalledFileSHA256 == "" || st.Installed.InstalledFileSize <= 0 {
		return nil, errors.New("installed receipt is missing pre-open file digest")
	}
	if fi.Size() != st.Installed.InstalledFileSize {
		return nil, fmt.Errorf("installed database size changed before restart (%d != %d)", fi.Size(), st.Installed.InstalledFileSize)
	}
	gotSHA, _, hashErr := sha256AndSizeFile(dbPath)
	if hashErr != nil {
		return nil, fmt.Errorf("hash installed database before restart: %w", hashErr)
	}
	if !strings.EqualFold(gotSHA, st.Installed.InstalledFileSHA256) {
		return nil, fmt.Errorf("installed database digest mismatch before restart (%s != %s)", gotSHA, st.Installed.InstalledFileSHA256)
	}
	// 5. Read the seal read-only.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	roDB, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, fmt.Errorf("open installed database read-only: %w", err)
	}
	roDB.SetMaxOpenConns(1)
	sealErr := verifyDBMatchesReceipt(ctx, roDB, st.Installed)
	_ = roDB.Close()
	if sealErr != nil {
		return nil, sealErr
	}
	// Re-stat right before pinning to confirm the path still refers to the exact
	// file we just hashed and read.
	fiAfter, err := os.Lstat(dbPath)
	if err != nil || !fiAfter.Mode().IsRegular() || !os.SameFile(fi, fiAfter) {
		return nil, errors.New("installed database file changed during pre-open verification")
	}

	// Mark BootVerified=true durably so any subsequent cold restart voids the
	// receipt instead of trusting this process's verification.
	st.Installed.BootVerified = true
	realDir, dirErr := evalExistingOrCreateDir(dataDir)
	if dirErr != nil {
		return nil, fmt.Errorf("prepare directory for verified receipt: %w", dirErr)
	}
	out, mErr := json.MarshalIndent(st, "", "  ")
	if mErr != nil {
		return nil, mErr
	}
	if wErr := writeAtomicVerifiedFile(realDir, haLocalStateFileName, out, 0o600, nil); wErr != nil {
		return nil, fmt.Errorf("persist verified handover receipt: %w", wErr)
	}
	return fiAfter, nil
}

// verifyLiveInstalledDBMatchesPinned checks from opening until writes are
// allowed that dir/herd.db still refers to the exact pinned inode verified by
// this process AND that the open SQLite connection still holds the matching
// kv install seal.
func verifyLiveInstalledDBMatchesPinned(ctx context.Context, db *sql.DB, inst *HAInstalledReceipt, pinned os.FileInfo, dataDir string) error {
	if inst == nil {
		return errors.New("no installed snapshot receipt")
	}
	if db == nil {
		return errors.New("installed database is not open")
	}
	if inst.InstalledFileSHA256 != "" {
		if pinned == nil {
			return errors.New("installed database inode was not verified by this process before opening")
		}
		if strings.TrimSpace(dataDir) != "" {
			dbPath := filepath.Join(dataDir, "herd.db")
			curFI, err := os.Lstat(dbPath)
			if err != nil {
				return fmt.Errorf("installed database missing before commit: %w", err)
			}
			if curFI.Mode()&os.ModeSymlink != 0 || !curFI.Mode().IsRegular() {
				return errors.New("installed database path is no longer a regular file")
			}
			if !os.SameFile(pinned, curFI) {
				return errors.New("installed database file was swapped after opening (inode mismatch)")
			}
		}
	}
	return verifyDBMatchesReceipt(ctx, db, inst)
}

type haInstallRequest struct {
	OpID              string `json:"op_id"`
	Action            string `json:"action"`
	ExpectedSnapEpoch uint64 `json:"expected_snap_epoch"`
	ExpectedSnapSHA   string `json:"expected_snap_sha"`
	ExpectedSnapSeq   uint64 `json:"expected_snap_seq"`
	KeysVersion       string `json:"keys_version,omitempty"`
	SwitchID          string `json:"switch_id"`
}

type haInstallResponse struct {
	OK           bool     `json:"ok"`
	Restarting   bool     `json:"restarting,omitempty"`
	Installed    bool     `json:"installed,omitempty"`
	OpID         string   `json:"op_id,omitempty"`
	InstalledSHA string   `json:"installed_sha,omitempty"`
	InstalledSeq uint64   `json:"installed_seq,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

func (s *Server) haPeerInstall(w http.ResponseWriter, r *http.Request) {
	var body haInstallRequest
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	var (
		resp       haInstallResponse
		restarting bool
	)
	err := ha.forSwitch(body.SwitchID, func() error {
		var ierr error
		resp, restarting, ierr = ha.installForPromoteLocked(body)
		return ierr
	})
	if err != nil {
		if errors.Is(err, errHARestarting) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if errors.Is(err, errHADBSwapClosed) && s.haReexec != nil {
			go s.haReexec("ha_install_abort")
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if restarting && s.haReexec != nil {
		go s.haReexec("ha_install")
	}
}

// abortAfterDBClosedLocked handles ANY failure that happens after commitSwapDB
// has closed the live SQLite handles (whether during commitSwapDB itself or
// later while applying keys, checking concurrent primary contact, or persisting
// the installed receipt). It invalidates any incomplete receipt, marks the hub
// closed with bootLoadErr + uncertain state, and arms passive haReexec so the
// process never continues serving on a closed database handle.
func (m *haManager) abortAfterDBClosedLocked(action, opID, targetID string, cause error) error {
	wrapped := cause
	if !errors.Is(cause, errHADBSwapClosed) {
		wrapped = fmt.Errorf("%w: %w", errHADBSwapClosed, cause)
	}
	m.installed = nil
	m.bootLoadErr = wrapped.Error()
	m.failover = HAFailoverState{
		State:     "uncertain",
		Action:    action,
		OpID:      opID,
		TargetID:  targetID,
		Error:     wrapped.Error(),
		UpdatedAt: m.now(),
	}
	if m.srv != nil && m.srv.haReexec != nil {
		m.restarting = true
	}
	_ = m.saveLocalStateLocked()
	return wrapped
}

// installForPromoteLocked implements Phase 1 (Install) of planned promotion:
// verifies the candidate snapshot before touching live files, records
// State="installing" on disk (voiding any prior receipt), preserves the
// pre-swap DB, installs router + herd.db, publishes passive State="installed"
// (keeping role="standby" — never promoting!), and prepares for in-place exec.
// Needs syncCommitMu.
func (m *haManager) installForPromoteLocked(req haInstallRequest) (haInstallResponse, bool, error) {
	action := cmp.Or(strings.TrimSpace(req.Action), "promote")
	opID := strings.TrimSpace(req.OpID)
	if opID == "" {
		return haInstallResponse{}, false, errors.New("install requires an operation id")
	}
	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAStateUnknown
	}
	if m.bootLoadErr != "" {
		msg := m.bootLoadErr
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}
	if m.role != "standby" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHANotStandby
	}
	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	snapSeq := m.standbySyncSeq
	snapEpoch := m.standbySnapEpoch
	curEpoch := m.cfg.Lease.Epoch
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	foreign := ownerID != "" && snapSHA != "" && m.standbySnapFrom != ownerID
	m.mu.Unlock()

	if foreign {
		return haInstallResponse{}, false, errHAForeignSnap
	}
	if snapPath == "" || snapSHA == "" || snapEpoch == 0 || snapEpoch < curEpoch {
		return haInstallResponse{}, false, errHANoVerifiedSnap
	}
	if req.ExpectedSnapEpoch > 0 && snapEpoch != req.ExpectedSnapEpoch {
		return haInstallResponse{}, false, fmt.Errorf("%w: have epoch %d want %d", errHASnapMismatch, snapEpoch, req.ExpectedSnapEpoch)
	}
	if req.ExpectedSnapSHA != "" && !strings.EqualFold(snapSHA, strings.TrimSpace(req.ExpectedSnapSHA)) {
		return haInstallResponse{}, false, fmt.Errorf("%w: have %s want %s", errHASnapMismatch, snapSHA, req.ExpectedSnapSHA)
	}
	if req.ExpectedSnapSeq > 0 && snapSeq != req.ExpectedSnapSeq {
		return haInstallResponse{}, false, fmt.Errorf("%w: have seq %d want %d", errHASnapMismatch, snapSeq, req.ExpectedSnapSeq)
	}
	if _, checked := m.justChecked(snapPath); !checked || req.ExpectedSnapSHA == "" {
		if _, ok := m.verifyLocalStandbySnapshot(context.Background(), snapPath, snapSHA, true); !ok {
			return haInstallResponse{}, false, fmt.Errorf("%w: local standby snapshot failed on-disk digest check", errHASnapMismatch)
		}
	}
	router, err := m.checkedRouterSnapshot(context.Background(), snapPath, snapEpoch, snapSeq)
	if err != nil {
		m.rejectRouterSnapshot(err)
		return haInstallResponse{}, false, err
	}

	m.watch.start()
	m.watch.lap("verify")

	// Pre-verify candidate DB read-only and staged key targets BEFORE writing
	// "installing" or touching any live file so a broken copy or blocked key
	// path leaves the existing DB and state untouched.
	if _, err := verifyInstallableDB(context.Background(), snapPath); err != nil {
		return haInstallResponse{}, false, fmt.Errorf("verify candidate herd.db before install: %w", err)
	}
	if req.KeysVersion != "" {
		if err := m.checkStagedKeysWritable(); err != nil {
			return haInstallResponse{}, false, err
		}
	}

	// Write "installing" BEFORE touching router files or herd.db, durably
	// voiding any previous receipt so a crash mid-swap cannot let an older
	// receipt vouch for the newly renamed database.
	m.mu.Lock()
	m.cancelActiveStandbyPullLocked()
	m.installed = &HAInstalledReceipt{
		State:       "installing",
		OpID:        opID,
		Action:      action,
		Source:      ownerID,
		Epoch:       snapEpoch,
		Seq:         snapSeq,
		SHA256:      snapSHA,
		KeysVersion: req.KeysVersion,
	}
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installing state: %w", err)
	}
	m.mu.Unlock()

	var (
		prevDBPath   string
		warnings     []string
		dbSeal       string
		fileSHA      string
		fileSize     int64
		fileVerified bool
		dbClosed     bool
	)
	if m.srv != nil {
		seal := &haInstalledDBSeal{
			Seal:   randomToken(),
			OpID:   opID,
			Action: action,
			Epoch:  snapEpoch,
			Seq:    snapSeq,
			SHA256: snapSHA,
		}
		prevDBPath, warnings, err = m.srv.installHASnapshotForRestart(snapPath, snapSHA, router, false, m.now(), seal)
		if err != nil {
			m.mu.Lock()
			if errors.Is(err, errHADBSwapClosed) {
				err = m.abortAfterDBClosedLocked(action, opID, "", err)
			} else {
				m.installed = nil
				_ = m.saveLocalStateLocked()
			}
			m.mu.Unlock()
			return haInstallResponse{}, false, fmt.Errorf("install standby snapshot: %w", err)
		}
		dbSeal = seal.Seal
		fileSHA = seal.InstalledFileSHA256
		fileSize = seal.InstalledFileSize
		fileVerified = seal.AlreadyOpenedInProcess
		dbClosed = !fileVerified
		if m.testAfterInstallSwap != nil {
			m.testAfterInstallSwap()
		}
	}

	nowWall := m.now()
	nowBoot := m.clock()
	ttl := m.effectiveReceiptTTL()
	receipt := &HAInstalledReceipt{
		State:               "installed",
		OpID:                opID,
		Action:              action,
		Source:              ownerID,
		Epoch:               snapEpoch,
		Seq:                 snapSeq,
		SHA256:              snapSHA,
		DBSeal:              dbSeal,
		InstalledFileSHA256: fileSHA,
		InstalledFileSize:   fileSize,
		BootVerified:        fileVerified,
		RouterDigest:        router.status.Digest,
		KeysVersion:     req.KeysVersion,
		DoubtDrafts:     false,
		PrevDBPath:      prevDBPath,
		Warnings:        append([]string(nil), warnings...),
		InstalledAt:     nowWall,
		InstalledBootNS: int64(nowBoot),
		ExpiresAt:       nowWall.Add(ttl),
		ExpiresBootNS:   int64(nowBoot + ttl),
	}

	m.mu.Lock()
	m.installed = receipt
	m.routerStatus = router.status
	m.loadWarnings = append([]string(nil), warnings...)
	if err := m.saveLocalStateLocked(); err != nil {
		persistErr := fmt.Errorf("persist installed receipt: %w", err)
		if dbClosed {
			persistErr = m.abortAfterDBClosedLocked(action, opID, "", persistErr)
		} else {
			m.installed = nil
			_ = m.saveLocalStateLocked()
		}
		m.mu.Unlock()
		return haInstallResponse{}, false, persistErr
	}
	restarting := m.srv != nil && m.srv.haReexec != nil
	if restarting {
		m.restarting = true
	} else {
		// In-process tests without real exec still observe the exact restart
		// boundary: pre-restart claim/ticket/outage state is voided immediately.
		m.claim = haClaim{}
		m.takeover = haTakeover{}
		m.primaryDownSince = time.Time{}
		m.promised = 0
	}
	m.mu.Unlock()

	return haInstallResponse{
		OK:           true,
		Restarting:   restarting,
		Installed:    true,
		OpID:         opID,
		InstalledSHA: snapSHA,
		InstalledSeq: snapSeq,
		Warnings:     warnings,
	}, restarting, nil
}

// promoteInstalledLocked implements Phase 2 (Promote) on a standby that has
// already installed the target copy and restarted cleanly. It NEVER swaps the
// database and NEVER restarts: it re-verifies the single-use, op-bound,
// unexpired receipt immediately before commit, acquires any arbiter lease,
// activates keys, consumes Installed=nil, and opens writes. Needs syncCommitMu.
func (m *haManager) promoteInstalledLocked(epoch uint64, action, opID, holderName, holderURL string, expectedSnapEpoch uint64, expectedSnapSHA string, expectedSnapSeq uint64, keysVersion string, doubtDrafts bool, expectedContactGen uint64) (_ HALease, _ []string, retErr error) {
	if action == "" {
		action = "promote"
	}
	opID = strings.TrimSpace(opID)
	if opID == "" {
		return HALease{}, nil, errors.New("two-phase install required: missing operation id")
	}

	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return HALease{}, nil, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return HALease{}, nil, errHAStateUnknown
	}
	if m.bootLoadErr != "" {
		msg := m.bootLoadErr
		m.mu.Unlock()
		return HALease{}, nil, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}
	if epoch == 0 {
		epoch = m.cfg.Lease.Epoch + 1
	}
	if holderName == "" {
		holderName = m.primaryName()
	}
	if holderURL == "" {
		holderURL = m.opts.AdvertiseURL
	}
	if epoch < m.cfg.Lease.Epoch {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, fmt.Errorf("stale promote epoch %d < %d", epoch, cur.Epoch)
	}
	if epoch == m.cfg.Lease.Epoch {
		if m.cfg.LastTransition != nil &&
			m.cfg.LastTransition.Epoch == epoch &&
			m.cfg.LastTransition.Action == action &&
			m.cfg.LastTransition.Holder == holderName &&
			m.cfg.LastTransition.OpID == opID &&
			m.role == "primary" {
			cur := m.cfg.Lease
			warns := append([]string(nil), m.loadWarnings...)
			m.mu.Unlock()
			return cur, warns, nil
		}
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, fmt.Errorf("conflicting transition for epoch %d", epoch)
	}
	if m.role != "standby" {
		cur := m.cfg.Lease
		m.mu.Unlock()
		return cur, nil, errHANotStandby
	}
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	if action == "auto-promote" && (!m.autoEligible || m.policyVersion == 0 || m.cfg.GraceMin <= 0 || strings.TrimSpace(m.opts.LeaseURL) == "" && !m.primaryVotes) {
		m.mu.Unlock()
		return HALease{}, nil, errHAPolicyRevoked
	}
	checkContactGen := action == "outage-promote" || action == "auto-promote"
	if checkContactGen && (m.contactGen != expectedContactGen || (m.installed != nil && m.installed.ContactGen != expectedContactGen)) {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return HALease{}, nil, errHAStaleTicket
	}
	if err := m.receiptMatchesLocked(m.installed, action, opID, ownerID, expectedSnapEpoch, expectedSnapSeq, expectedSnapSHA, doubtDrafts); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return HALease{}, nil, err
	}
	if keysVersion != "" && m.installed.KeysVersion != "" && m.installed.KeysVersion != keysVersion {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return HALease{}, nil, errHAKeysChanged
	}
	curEpoch := m.cfg.Lease.Epoch
	graceMin := m.cfg.GraceMin
	policyVer := m.policyVersion
	instCopy := m.cloneInstalledLocked()
	liveDB := m.db
	pinnedFI := m.verifiedDBInfo
	dataDir := m.dataDir
	instWarnings := append([]string(nil), m.loadWarnings...)
	if len(instWarnings) == 0 && m.installed != nil {
		instWarnings = append([]string(nil), m.installed.Warnings...)
	}
	m.mu.Unlock()

	if liveDB != nil {
		if err := verifyLiveInstalledDBMatchesPinned(context.Background(), liveDB, instCopy, pinnedFI, dataDir); err != nil {
			m.setBootLoadError(err)
			return HALease{}, nil, fmt.Errorf("%w: %w", errHABootLoadFailed, err)
		}
	}

	var promotedDeadline time.Time
	var leaseLocked bool
	defer func() {
		if leaseLocked {
			m.unlockLeaseOp()
		}
	}()
	if strings.TrimSpace(m.opts.LeaseURL) != "" {
		if err := m.lockLeaseOp(context.Background()); err != nil {
			return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		leaseLocked = true
		ttl := m.effectiveLeaseTTL(graceMin)
		reason := action
		if action == "auto-promote" {
			reason = "auto_failover"
		}
		grant, deadline, err := m.acquireArbiterLeaseBounded(context.Background(), epoch, ttl, reason, policyVer)
		if err != nil {
			return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", err)
		}
		if grant.Epoch > epoch {
			epoch = grant.Epoch
		}
		promotedDeadline = deadline
	} else if action == "auto-promote" {
		var err error
		if epoch, err = m.voteToTakeOver(context.Background(), epoch, policyVer); err != nil {
			return HALease{}, nil, err
		}
	}

	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}

	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	if m.srv != nil {
		m.srv.haWriteMu.Lock()
		defer m.srv.haWriteMu.Unlock()
	}
	m.mu.Lock()
	// Re-check receipt, role, epoch, load gate, and policy immediately before commit.
	if m.restarting || m.configLost || m.role != "standby" || m.cfg.Lease.Epoch != curEpoch || m.bootLoadErr != "" {
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errHASwitchChanged
	}
	if action == "auto-promote" && (!m.autoEligible || m.policyVersion != policyVer || policyVer == 0 || m.cfg.GraceMin <= 0) {
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errHAPolicyRevoked
	}
	if checkContactGen && (m.contactGen != expectedContactGen || (m.installed != nil && m.installed.ContactGen != expectedContactGen)) {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errHAStaleTicket
	}
	if err := m.receiptMatchesLocked(m.installed, action, opID, ownerID, expectedSnapEpoch, expectedSnapSeq, expectedSnapSHA, doubtDrafts); err != nil {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, err
	}
	if m.db != nil {
		if err := verifyLiveInstalledDBMatchesPinned(context.Background(), m.db, m.installed, m.verifiedDBInfo, m.dataDir); err != nil {
			m.bootLoadErr = err.Error()
			m.failover = HAFailoverState{State: "uncertain", Action: action, OpID: opID, Error: err.Error(), UpdatedAt: m.now()}
			m.mu.Unlock()
			if !promotedDeadline.IsZero() {
				_ = m.releaseArbiterLease(context.Background(), epoch)
			}
			return HALease{}, nil, fmt.Errorf("%w: %w", errHABootLoadFailed, err)
		}
	}
	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		m.mu.Unlock()
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}
	if err := m.useKeysLocked(); err != nil {
		if keysVersion != "" {
			m.mu.Unlock()
			if !promotedDeadline.IsZero() {
				_ = m.releaseArbiterLease(context.Background(), epoch)
			}
			return HALease{}, nil, err
		}
		log.Printf("ha: taking over without all API keys, enter them again: %v", err)
	}
	// Re-check receipt and lease deadlines AFTER useKeysLocked (which may perform I/O).
	if m.receiptExpiredLocked(m.installed) {
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, errors.New("installed snapshot receipt expired")
	}
	if !promotedDeadline.IsZero() && !m.now().Before(promotedDeadline) {
		m.mu.Unlock()
		_ = m.releaseArbiterLease(context.Background(), epoch)
		return HALease{}, nil, fmt.Errorf("acquire exclusive lease for promotion: %w", errHALeaseExpired)
	}

	now := m.now()
	m.cancelActiveStandbyPullLocked()
	cfg, prevInstalled := m.cfg, m.installed
	m.primaryDownSince = time.Time{}
	m.role = "primary"
	m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
	m.cfg.PersistedRole = "primary"
	m.cfg.Pending = nil
	m.installed = nil // single-use receipt consumed atomically with commit
	m.verifiedDBInfo = nil
	m.autoFailedSnapSHA = ""
	m.autoWaitReason = ""
	m.startWritingLocked()
	m.cfg.Lease = HALease{
		Epoch:     epoch,
		Holder:    holderName,
		HolderID:  "primary",
		HolderURL: holderURL,
		Fenced:    false,
		UpdatedAt: now,
	}
	if !promotedDeadline.IsZero() {
		m.setLeaseDeadlineLocked(promotedDeadline)
	}
	m.cfg.LastTransition = &HATransition{
		Epoch:       epoch,
		Action:      action,
		OpID:        opID,
		Holder:      holderName,
		Stage:       "committed",
		CommittedAt: now,
	}
	m.lastOp = &HALastOp{
		ID:         opID,
		Action:     action,
		State:      "done",
		Warnings:   append([]string(nil), instWarnings...),
		FinishedAt: now,
	}
	if err := m.saveConfigLocked(); err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.installed = "standby", cfg, prevInstalled
		err = errors.Join(err, m.saveLocalStateLocked())
		m.mu.Unlock()
		if !promotedDeadline.IsZero() {
			_ = m.releaseArbiterLease(context.Background(), epoch)
		}
		return HALease{}, nil, fmt.Errorf("persist promoted primary lease: %w", err)
	}
	lease := m.cfg.Lease
	m.mu.Unlock()
	m.watch.lap("start")
	if t, _ := m.watch.end(); len(t.Steps) > 0 {
		m.keepTiming(action, t, false, nil)
	}
	m.wakeLeaseLoop()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return lease, instWarnings, nil
}

// waitStandbyInstalledAfterExec polls the standby with a fresh claim
// (continue_op_id=opID) until it returns from its install restart and reports
// a matching, unexpired receipt, or until the fixed restart deadline elapses.
func (m *haManager) waitStandbyInstalledAfterExec(ctx context.Context, standby WarmStandby, savedHub, savedInst, opID, action string, snapEpoch, snapSeq uint64, snapSHA string) (haSwitchState, error) {
	deadline := time.Now().Add(m.effectiveRestartWaitDeadline())
	var lastErr error
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			if lastErr != nil {
				return haSwitchState{}, fmt.Errorf("standby did not return within restart deadline: %w", lastErr)
			}
			return haSwitchState{}, errors.New("standby did not return within restart deadline")
		}
		pctx, cancel := context.WithTimeout(ctx, min(2*time.Second, rem))
		peer, err := m.claimStandbyWithOpts(pctx, standby, haClaimOpts{
			ContinueOpID:     opID,
			PrimaryEpoch:     snapEpoch,
			ExpectedHub:      savedHub,
			ExpectedInstance: savedInst,
		})
		cancel()
		if err != nil {
			if errors.Is(err, errHAStateUnknown) || errors.Is(err, errHAPeerTooOld) {
				return peer, err
			}
			var statusErr haPeerStatusError
			if errors.As(err, &statusErr) && statusErr.code != http.StatusServiceUnavailable && statusErr.code < 500 {
				return peer, err
			}
			lastErr = err
			if sleepErr := sleepCtx(ctx, min(100*time.Millisecond, time.Until(deadline))); sleepErr != nil {
				return haSwitchState{}, sleepErr
			}
			continue
		}
		if savedHub != "" && peer.Hub != savedHub {
			return peer, fmt.Errorf("%w: standby identity changed (%q != %q)", errHAStateUnknown, peer.Hub, savedHub)
		}
		if savedInst != "" && peer.InstanceID != savedInst {
			return peer, fmt.Errorf("%w: standby instance changed (%q != %q)", errHAStateUnknown, peer.InstanceID, savedInst)
		}
		if peer.Role != "standby" {
			return peer, fmt.Errorf("standby returned in role %q instead of standby", peer.Role)
		}
		if peer.BootLoadError != "" {
			return peer, fmt.Errorf("standby failed to load installed database: %s", peer.BootLoadError)
		}
		if peer.Installed == nil {
			return peer, errors.New("standby returned without an installed snapshot receipt")
		}
		if peer.Installed.State != "installed" || peer.Installed.OpID != opID || peer.Installed.Action != action ||
			peer.Installed.Epoch != snapEpoch || peer.Installed.Seq != snapSeq ||
			!strings.EqualFold(peer.Installed.SHA256, strings.TrimSpace(snapSHA)) || peer.Installed.DoubtDrafts {
			return peer, fmt.Errorf("standby installed receipt mismatch (op=%q sha=%s seq=%d epoch=%d)",
				peer.Installed.OpID, peer.Installed.SHA256, peer.Installed.Seq, peer.Installed.Epoch)
		}
		return peer, nil
	}
}

// reconcileUncertainPromote settles a fenced primary whose promote outcome is
// unknown (Pending.Stage == "promote_sent" or "promote_uncertain", or after a
// cancelled/failed install). It verifies peer.Hub == savedHub and readable
// state before trusting "never wrote", never marks a stepped-down standby as
// writing, and never resumes on a timer or arbiter/votes alone.
func (m *haManager) reconcileUncertainPromote(ctx context.Context, standby WarmStandby, action, opID string, pendingEpoch uint64, step int, cause error) (HAStatusResponse, error) {
	m.mu.RLock()
	configLost := m.configLost
	lostReason := m.configLostReason
	lease := m.cfg.Lease
	provenEpoch := m.provenEpoch
	var pendingCopy *HATransition
	pendingHub := ""
	pendingInst := ""
	if m.cfg.Pending != nil {
		cp := *m.cfg.Pending
		pendingCopy = &cp
		pendingHub = cp.TargetHubID
		pendingInst = cp.TargetInstanceID
	}
	m.mu.RUnlock()
	if configLost {
		lostErr := errHAConfigLost
		if lostReason != "" {
			lostErr = fmt.Errorf("%w: %s", errHAConfigLost, lostReason)
		}
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "unknown", errors.Join(cause, lostErr))
	}
	savedHub := cmp.Or(pendingHub, standby.HubID)
	savedInst := cmp.Or(pendingInst, standby.InstanceID)
	if savedInst == "" {
		// Never add an identity afterwards to a pending handover that lacks one.
		noInstErr := fmt.Errorf("%w: handover lacks peer instance identity; confirm isolation manually", errHAStateUnknown)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "unknown", errors.Join(cause, noInstErr))
	}
	if pendingCopy == nil {
		pendingCopy = &HATransition{
			Epoch:  pendingEpoch,
			Action: action,
			OpID:   opID,
		}
	}
	if step >= 3 && !isPromoteSentStage(pendingCopy.Stage) {
		pendingCopy.Stage = "promote_uncertain"
	}
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), haUndoTimeout)
	defer cancel()
	peer, err := m.claimStandbyWithOpts(uctx, standby, haClaimOpts{
		SettleOpID:       opID,
		ExpectedHub:      savedHub,
		ExpectedInstance: savedInst,
	})
	if err != nil {
		peerRole := ""
		if peer.Role == "unknown" || errors.Is(err, errHAStateUnknown) {
			peerRole = "unknown"
		}
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, peerRole, errors.Join(cause, err))
	}
	if savedHub != "" && peer.Hub != savedHub {
		mismatchErr := fmt.Errorf("%w: standby identity changed (%q != %q): cannot verify whether the previous standby promoted", errHAStateUnknown, peer.Hub, savedHub)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "unknown", errors.Join(cause, mismatchErr))
	}
	if peer.InstanceID != savedInst {
		mismatchErr := fmt.Errorf("%w: standby instance changed (%q != %q): cannot verify whether the previous standby promoted", errHAStateUnknown, peer.InstanceID, savedInst)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, "unknown", errors.Join(cause, mismatchErr))
	}

	// Single shared decision for every reconciliation, failover, drill, undo,
	// and boot-arbitration path.
	switch nextOfSwitch(action, lease, pendingCopy, provenEpoch, peer) {
	case haNextDone:
		matchedOp := opID
		if opID != "" && peer.Epoch >= pendingEpoch && peer.SettledOpID != opID {
			// Verified peer took over on a different transition (e.g., manual
			// outage takeover): fence ourselves at peer.Epoch without falsely
			// marking opID as "done".
			matchedOp = ""
		}
		st, ferr := m.finishPromotionWithWarnings(uctx, standby, action, matchedOp, max(pendingEpoch, peer.Epoch), 0, peer.Warnings)
		if ferr == nil && opID != "" && matchedOp == "" {
			m.mu.Lock()
			m.lastOp = &HALastOp{
				ID:         opID,
				Action:     action,
				State:      "failed",
				Error:      fmt.Sprintf("%s became primary at epoch %d under a different operation", standby.Name, peer.Epoch),
				FinishedAt: m.now(),
			}
			_ = m.saveLocalStateLocked()
			m.mu.Unlock()
			st = m.Status()
			ferr = fmt.Errorf("%s became primary at epoch %d under a different operation", standby.Name, peer.Epoch)
		} else if ferr == nil && step < 3 && cause != nil {
			ferr = fmt.Errorf("%s has taken over without the last changes: %w", standby.Name, cause)
		}
		return st, ferr
	case haNextPromote, haNextWrite:
		// Promote was never sent and the verified standby never promoted.
		// Re-acquire writes only through the normal claim + lease/vote path.
		if err := m.takeWritesAgain(uctx, peer.ID, standby, pendingEpoch, cause); err != nil {
			return m.Status(), err
		}
		return m.Status(), cause
	default:
		peerRole, rejectErr := nextOfSwitchReject(standby.Name, lease, pendingCopy, provenEpoch, peer)
		return m.Status(), m.stayUncertainWithOp(action, opID, standby, step, peerRole, errors.Join(cause, rejectErr))
	}
}

func (m *haManager) stayUncertainWithOp(action, opID string, standby WarmStandby, step int, peer string, cause error) error {
	m.mu.Lock()
	m.failover.State, m.failover.Action, m.failover.OpID, m.failover.TargetID, m.failover.Step = "uncertain", action, opID, standby.ID, step
	m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = peer, cause.Error(), m.now()
	if opID != "" {
		m.lastOp = &HALastOp{ID: opID, Action: action, State: "uncertain", Error: cause.Error(), FinishedAt: m.now()}
		_ = m.saveLocalStateLocked()
	}
	m.mu.Unlock()
	return fmt.Errorf("%w: %w", errHAUncertainState, cause)
}

// settleUncertainPromoteOnce reconciles a fenced primary stuck in promote_sent
// or promote_uncertain once the standby becomes reachable again.
func (m *haManager) settleUncertainPromoteOnce(ctx context.Context) {
	if m == nil || m.opts.Standby {
		return
	}
	m.mu.RLock()
	if m.configLost {
		m.mu.RUnlock()
		return
	}
	role := m.role
	pending := m.cfg.Pending
	active := m.activeWarmLocked()
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()
	if role != "fenced" || pending == nil || active == nil {
		return
	}
	if pending.Stage != "promote_sent" && pending.Stage != "promote_uncertain" {
		return
	}
	if !m.switchMu.TryLock() {
		return
	}
	defer m.switchMu.Unlock()

	// Re-check under switchMu.
	m.mu.RLock()
	if m.configLost || m.role != "fenced" || m.cfg.Pending == nil || (m.cfg.Pending.Stage != "promote_sent" && m.cfg.Pending.Stage != "promote_uncertain") {
		m.mu.RUnlock()
		return
	}
	pCopy := *m.cfg.Pending
	if cur := m.activeWarmLocked(); cur != nil {
		standby = *cur
	}
	if pCopy.TargetHubID != "" {
		standby.HubID = pCopy.TargetHubID
	}
	if pCopy.TargetInstanceID != "" {
		standby.InstanceID = pCopy.TargetInstanceID
	}
	m.mu.RUnlock()

	_, err := m.reconcileUncertainPromote(ctx, standby, pCopy.Action, pCopy.OpID, pCopy.Epoch, 3, nil)
	if err != nil {
		log.Printf("ha: settle uncertain promotion (%s): %v", pCopy.OpID, err)
	}
}

// resumeInstalledFailback runs on primary startup (or immediately after
// in-process install in unit tests) when Pending.Stage == "failback_installed".
// It verifies local state + router (no re-pull loop!), claims the standby fresh,
// checks Role=="standby", Epoch, Latest, Hub, and HandoverOpID, and opens writes
// only when all match. On receipt expiry or local failure, it voids ONLY
// Installed and KEEPS Pending, undoing if standby still matches or staying
// fenced/uncertain with existing pull-back entries.
func (m *haManager) resumeInstalledFailback(ctx context.Context) error {
	if m == nil || m.opts.Standby {
		return nil
	}
	m.mu.RLock()
	role := m.role
	pending := m.cfg.Pending
	active := m.activeWarmLocked()
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()
	if role != "fenced" || pending == nil || pending.Stage != "failback_installed" || active == nil {
		return nil
	}
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	return m.resumeInstalledFailbackLocked(ctx, standby)
}

func (m *haManager) resumeInstalledFailbackLocked(ctx context.Context, standby WarmStandby) error {
	m.mu.RLock()
	if m.role != "fenced" || m.cfg.Pending == nil || m.cfg.Pending.Stage != "failback_installed" {
		m.mu.RUnlock()
		return nil
	}
	pCopy := *m.cfg.Pending
	inst := m.cloneInstalledLocked()
	bootErr := m.bootLoadErr
	configLost := m.configLost
	lostReason := m.configLostReason
	instSource := ""
	if inst != nil {
		instSource = inst.Source
	}
	savedHub := cmp.Or(pCopy.TargetHubID, standby.HubID)
	savedInst := cmp.Or(pCopy.TargetInstanceID, standby.InstanceID)
	m.mu.RUnlock()

	if configLost {
		lostErr := errHAConfigLost
		if lostReason != "" {
			lostErr = fmt.Errorf("%w: %s", errHAConfigLost, lostReason)
		}
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown", lostErr)
	}
	if savedInst == "" {
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown",
			fmt.Errorf("%w: failback handover lacks peer instance identity", errHAStateUnknown))
	}

	var localErr error
	switch {
	case savedHub != "" && instSource != "" && savedHub != instSource:
		localErr = fmt.Errorf("installed receipt source %q does not match saved standby identity %q", instSource, savedHub)
	case bootErr != "":
		localErr = fmt.Errorf("%w: %s", errHABootLoadFailed, bootErr)
	default:
		m.mu.RLock()
		localErr = m.receiptMatchesLocked(m.installed, "failback", pCopy.OpID, savedHub, pCopy.Epoch, pCopy.ExpectedSeq, pCopy.ExpectedSHA, false)
		liveDB := m.db
		pinnedFI := m.verifiedDBInfo
		dataDir := m.dataDir
		m.mu.RUnlock()
		if localErr == nil && liveDB != nil {
			if dbErr := verifyLiveInstalledDBMatchesPinned(ctx, liveDB, inst, pinnedFI, dataDir); dbErr != nil {
				m.setBootLoadError(dbErr)
				localErr = fmt.Errorf("%w: %w", errHABootLoadFailed, dbErr)
			}
		}
	}

	var installedRouter HARouterStatus
	if localErr == nil {
		if rerr := m.restoreActiveRouter(&installedRouter, true); rerr != nil {
			m.rejectRouterSnapshot(rerr)
			localErr = fmt.Errorf("verify installed router after restart: %w", rerr)
		}
	}

	cctx, cancel := context.WithTimeout(ctx, haFailbackResumeDeadline)
	peer, claimErr := m.claimStandbyWithOpts(cctx, standby, haClaimOpts{
		SettleOpID:       pCopy.OpID,
		ExpectedHub:      savedHub,
		ExpectedInstance: savedInst,
	})
	cancel()

	standbyMatches := claimErr == nil &&
		peer.Role == "standby" &&
		peer.Epoch == pCopy.Epoch &&
		peer.Latest &&
		(savedHub == "" || peer.Hub == savedHub) &&
		(savedInst == "" || peer.InstanceID == savedInst) &&
		(pCopy.OpID == "" || peer.HandoverOpID == pCopy.OpID)

	if localErr != nil {
		// Rule 3: void ONLY Installed and KEEP Pending.
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		if standbyMatches {
			return m.undoFailback(ctx, standby, localErr)
		}
		peerRole := ""
		if claimErr == nil {
			peerRole = peer.Role
		} else if errors.Is(claimErr, errHAStateUnknown) || peer.Role == "unknown" {
			peerRole = "unknown"
		}
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, peerRole, errors.Join(localErr, claimErr))
	}

	if claimErr != nil {
		if errors.Is(claimErr, errHAStateUnknown) || peer.Role == "unknown" {
			return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown", claimErr)
		}
		return m.undoFailback(ctx, standby, claimErr)
	}

	if savedHub != "" && peer.Hub != savedHub {
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, "unknown",
			fmt.Errorf("standby identity changed (%q != %q) during failback", peer.Hub, savedHub))
	}

	if peer.Role == "primary" {
		m.mu.RLock()
		lease := m.cfg.Lease
		provenEpoch := m.provenEpoch
		m.mu.RUnlock()
		if peer.Epoch < minProvenPeerEpoch(lease, &pCopy, provenEpoch) {
			// Peer is older than what this hub already demoted/installed:
			// void Installed, keep Pending at the confirmed failback epoch
			// (demoting Stage from failback_installed -> failback_sync_pending so
			// a subsequent restart still opens the verified installed DB read-only
			// while preserving the epoch floor across restarts), and refuse until
			// the peer proves a generation at least this new.
			peerRole, rejectErr := nextOfSwitchReject(standby.Name, lease, &pCopy, provenEpoch, peer)
			m.mu.Lock()
			m.raiseProvenEpochLocked(pCopy.Epoch)
			m.installed = nil
			if m.cfg.Pending != nil && m.cfg.Pending.Action == "failback" && m.cfg.Pending.Stage == "failback_installed" {
				m.cfg.Pending.Stage = "failback_sync_pending"
			}
			_ = m.saveLocalStateLocked()
			m.mu.Unlock()
			return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, peerRole, rejectErr)
		}
		// Standby proved a generation >= floor: void receipt & clear pending.
		err := fmt.Errorf("%s is already primary at epoch %d", standby.Name, peer.Epoch)
		m.mu.Lock()
		now := m.now()
		m.raiseProvenEpochLocked(peer.Epoch)
		m.installed = nil
		m.cfg.Pending = nil
		m.cfg.Lease = HALease{Epoch: peer.Epoch, Holder: standby.Name, HolderID: standby.ID, HolderURL: standby.URL, Fenced: true, UpdatedAt: now}
		m.failover = HAFailoverState{State: "standby", Action: "failback", OpID: pCopy.OpID, TargetID: standby.ID, Error: err.Error(), UpdatedAt: now}
		m.lastOp = &HALastOp{ID: pCopy.OpID, Action: "failback", State: "failed", Error: err.Error(), FinishedAt: now}
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return err
	}

	if !standbyMatches {
		// Rule 3: void ONLY Installed and KEEP Pending; show reason with existing pull-back entry.
		m.mu.RLock()
		lease := m.cfg.Lease
		provenEpoch := m.provenEpoch
		m.mu.RUnlock()
		peerRole := peer.Role
		if peer.Epoch < minProvenPeerEpoch(lease, &pCopy, provenEpoch) {
			peerRole = "unknown"
		}
		m.mu.Lock()
		m.raiseProvenEpochLocked(pCopy.Epoch)
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.stayUncertainWithOp("failback", pCopy.OpID, standby, 3, peerRole,
			fmt.Errorf("%s does not match failback handover (epoch=%d want=%d latest=%v op=%q want=%q)",
				standby.Name, peer.Epoch, pCopy.Epoch, peer.Latest, peer.HandoverOpID, pCopy.OpID))
	}

	// All checks passed: open writes via startWriting (acquiring arbiter/votes within claimUntil).
	pName := m.primaryName()
	var warnings []string
	if inst != nil {
		warnings = append([]string(nil), inst.Warnings...)
	}
	if _, err := m.startWriting(ctx, pCopy.Epoch, "failback", m.claimUntil(), func() error {
		if err := m.switchUnchanged(peer.ID, standby, "failback_installed")(); err != nil {
			return err
		}
		if err := m.receiptMatchesLocked(m.installed, "failback", pCopy.OpID, savedHub, pCopy.Epoch, pCopy.ExpectedSeq, pCopy.ExpectedSHA, false); err != nil {
			return err
		}
		if m.db != nil {
			if err := verifyLiveInstalledDBMatchesPinned(ctx, m.db, m.installed, m.verifiedDBInfo, m.dataDir); err != nil {
				m.bootLoadErr = err.Error()
				return fmt.Errorf("%w: %w", errHABootLoadFailed, err)
			}
		}
		return nil
	}, func(epoch uint64) {
		m.verifiedDBInfo = nil
		now := m.now()
		m.routerStatus = installedRouter
		m.cfg.LastTransition = &HATransition{
			Epoch:       epoch,
			Action:      "failback",
			OpID:        pCopy.OpID,
			TargetID:    "primary",
			Holder:      pName,
			Stage:       "committed",
			CommittedAt: now,
		}
		m.lastOp = &HALastOp{
			ID:         pCopy.OpID,
			Action:     "failback",
			State:      "done",
			Warnings:   warnings,
			FinishedAt: now,
		}
		if !pCopy.StoppedAt.IsZero() {
			stoppedMS := max(1, now.Sub(pCopy.StoppedAt).Milliseconds())
			totalMS := max(stoppedMS, now.Sub(pCopy.StartedAt).Milliseconds())
			steps := append([]HASwitchStep(nil), pCopy.Steps...)
			steps = append(steps, HASwitchStep{Name: "restart_and_claim", MS: max(0, now.Sub(pCopy.StoppedAt).Milliseconds())})
			if m.timings == nil {
				m.timings = map[string]HASwitchTiming{}
			}
			m.timings["failback"] = HASwitchTiming{
				StartedAt: pCopy.StartedAt,
				TotalMS:   totalMS,
				StoppedMS: stoppedMS,
				Steps:     steps,
			}
		}
	}); err != nil {
		// Void ONLY Installed and KEEP Pending, then undo to standby.
		m.mu.Lock()
		m.installed = nil
		_ = m.saveLocalStateLocked()
		m.mu.Unlock()
		return m.undoFailback(ctx, standby, fmt.Errorf("step 3: %w", err))
	}

	reconnected, total := 0, 0
	if m.srv != nil {
		if m.srv.herdr != nil {
			reconnected = m.srv.herdr.OnlineRemoteCount()
		}
		if m.srv.auths != nil {
			total = m.srv.auths.machineCount()
		}
	}
	m.mu.Lock()
	m.failover = HAFailoverState{
		State:            "idle",
		Action:           "failback",
		OpID:             pCopy.OpID,
		FromName:         standby.Name,
		ToName:           pName,
		TargetID:         "primary",
		Step:             4,
		ReconnectedNodes: reconnected,
		TotalNodes:       total,
		Warnings:         warnings,
		UpdatedAt:        m.now(),
	}
	m.mu.Unlock()

	go m.PushHubCandidatesToNodes(context.Background())
	return nil
}

// installUnaskedTakeoverLocked runs Phase 1 (Install) for outage-promote or
// auto-promote: verifies candidate DB + doubts unsent drafts before rename,
// records State="installing", preserves pre-swap DB, swaps router + herd.db,
// publishes passive State="installed" (keeping role="standby", acquiring NO
// lease or vote!), and signals restart. Needs syncCommitMu.
func (m *haManager) installUnaskedTakeoverLocked(action, opID string, ttl time.Duration, expectedContactGen uint64) (haInstallResponse, bool, error) {
	if opID == "" {
		opID = randomToken()
	}
	m.mu.Lock()
	if m.restarting {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAStateUnknown
	}
	if m.bootLoadErr != "" {
		msg := m.bootLoadErr
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}
	if m.unpairedLocked() {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAUnpaired
	}
	if m.role != "standby" {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHANotStandby
	}
	if m.contactGen != expectedContactGen {
		m.mu.Unlock()
		return haInstallResponse{}, false, errHAStaleTicket
	}
	snapPath := m.standbySnapPath
	snapSHA := m.standbySnapSHA
	snapSeq := m.standbySyncSeq
	snapEpoch := m.standbySnapEpoch
	curEpoch := m.cfg.Lease.Epoch
	ownerID := ""
	if m.cfg.Owner != nil {
		ownerID = m.cfg.Owner.ID
	}
	foreign := ownerID != "" && snapSHA != "" && m.standbySnapFrom != ownerID
	m.mu.Unlock()

	if foreign {
		return haInstallResponse{}, false, errHAForeignSnap
	}
	if snapPath == "" || snapSHA == "" || snapEpoch == 0 || snapEpoch < curEpoch {
		return haInstallResponse{}, false, errHANoVerifiedSnap
	}
	if _, ok := m.verifyLocalStandbySnapshot(context.Background(), snapPath, snapSHA, true); !ok {
		return haInstallResponse{}, false, fmt.Errorf("%w: local standby snapshot failed on-disk digest check", errHASnapMismatch)
	}
	router, err := m.checkedRouterSnapshot(context.Background(), snapPath, snapEpoch, snapSeq)
	if err != nil {
		m.rejectRouterSnapshot(err)
		return haInstallResponse{}, false, err
	}
	if _, err := verifyInstallableDB(context.Background(), snapPath); err != nil {
		return haInstallResponse{}, false, fmt.Errorf("verify candidate herd.db before install: %w", err)
	}

	m.mu.Lock()
	m.cancelActiveStandbyPullLocked()
	m.installed = &HAInstalledReceipt{
		State:       "installing",
		OpID:        opID,
		Action:      action,
		Source:      ownerID,
		Epoch:       snapEpoch,
		Seq:         snapSeq,
		SHA256:      snapSHA,
		DoubtDrafts: true,
	}
	if action == "outage-promote" {
		m.autoFailedSnapSHA = ""
		m.autoWaitReason = ""
	}
	if err := m.saveLocalStateLocked(); err != nil {
		m.installed = nil
		m.mu.Unlock()
		return haInstallResponse{}, false, fmt.Errorf("persist installing state: %w", err)
	}
	m.mu.Unlock()

	var (
		prevDBPath   string
		warnings     []string
		dbSeal       string
		fileSHA      string
		fileSize     int64
		fileVerified bool
		dbClosed     bool
	)
	if m.srv != nil {
		seal := &haInstalledDBSeal{
			Seal:   randomToken(),
			OpID:   opID,
			Action: action,
			Epoch:  snapEpoch,
			Seq:    snapSeq,
			SHA256: snapSHA,
		}
		prevDBPath, warnings, err = m.srv.installHASnapshotForRestart(snapPath, snapSHA, router, true, m.now(), seal)
		if err != nil {
			m.mu.Lock()
			if errors.Is(err, errHADBSwapClosed) {
				err = m.abortAfterDBClosedLocked(action, opID, "", err)
			} else {
				m.installed = nil
				_ = m.saveLocalStateLocked()
			}
			m.mu.Unlock()
			return haInstallResponse{}, false, fmt.Errorf("install standby snapshot: %w", err)
		}
		dbSeal = seal.Seal
		fileSHA = seal.InstalledFileSHA256
		fileSize = seal.InstalledFileSize
		fileVerified = seal.AlreadyOpenedInProcess
		dbClosed = !fileVerified
		if m.testAfterInstallSwap != nil {
			m.testAfterInstallSwap()
		}
	}

	nowWall := m.now()
	nowBoot := m.clock()
	if ttl <= 0 {
		ttl = m.effectiveReceiptTTL()
	}
	receipt := &HAInstalledReceipt{
		State:               "installed",
		OpID:                opID,
		Action:              action,
		Source:              ownerID,
		Epoch:               snapEpoch,
		Seq:                 snapSeq,
		SHA256:              snapSHA,
		DBSeal:              dbSeal,
		InstalledFileSHA256: fileSHA,
		InstalledFileSize:   fileSize,
		BootVerified:        fileVerified,
		ContactGen:          expectedContactGen,
		RouterDigest:        router.status.Digest,
		DoubtDrafts:         true,
		PrevDBPath:          prevDBPath,
		Warnings:            append([]string(nil), warnings...),
		InstalledAt:         nowWall,
		InstalledBootNS:     int64(nowBoot),
		ExpiresAt:           nowWall.Add(ttl),
		ExpiresBootNS:       int64(nowBoot + ttl),
	}
	m.mu.Lock()
	if m.contactGen != expectedContactGen {
		// Primary became reachable concurrently during install: void receipt
		// and abort cleanly (passive restart if DB was already closed).
		var staleErr error = errHAStaleTicket
		if dbClosed {
			staleErr = m.abortAfterDBClosedLocked(action, opID, "", errHAStaleTicket)
		} else {
			m.installed = nil
			_ = m.saveLocalStateLocked()
		}
		m.mu.Unlock()
		return haInstallResponse{}, false, staleErr
	}
	m.installed = receipt
	m.routerStatus = router.status
	m.loadWarnings = append([]string(nil), warnings...)
	if err := m.saveLocalStateLocked(); err != nil {
		persistErr := fmt.Errorf("persist installed receipt: %w", err)
		if dbClosed {
			persistErr = m.abortAfterDBClosedLocked(action, opID, "", persistErr)
		} else {
			m.installed = nil
			_ = m.saveLocalStateLocked()
		}
		m.mu.Unlock()
		return haInstallResponse{}, false, persistErr
	}
	restarting := m.srv != nil && m.srv.haReexec != nil
	if restarting {
		m.restarting = true
	}
	m.mu.Unlock()

	return haInstallResponse{
		OK:           true,
		Restarting:   restarting,
		Installed:    true,
		OpID:         opID,
		InstalledSHA: snapSHA,
		InstalledSeq: snapSeq,
		Warnings:     warnings,
	}, restarting, nil
}
