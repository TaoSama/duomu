package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Only the transfer image carries the full tree. The existing HA
// file hash, gzip stream and commit journal cover the tree and its sync bases.
const (
	// The promoted Hub returns the exact common manifest on failback, even
	// after a source outage where no final checkpoint could be taken.
	haRouterOriginKey = "ha_router_origin_v1"
	haRouterTreeKey   = "ha_router_tree_v1"
	haRouterHeaderKey = "ha_router_generation_v1"
)

const (
	haRouterLockMissingFiles   = "missing_files"
	haRouterLockMissingDir     = "missing_dir"
	haRouterLockCorruptJournal = "corrupt_journal"
	haRouterLockMissingBase    = "missing_base"
	haRouterLockInvalidState   = "invalid_state"
)

type HARouterLockDetail struct {
	Reason string   `json:"reason"`
	Files  []string `json:"files,omitempty"`
	Total  int      `json:"total,omitempty"`
}

type haRouterLockError struct {
	detail HARouterLockDetail
	msg    string
	cause  error
}

func (e *haRouterLockError) Error() string { return e.msg }
func (e *haRouterLockError) Unwrap() error { return e.cause }

func newHARouterLockError(reason, msg string, cause error) error {
	return &haRouterLockError{
		detail: HARouterLockDetail{Reason: reason},
		msg:    msg,
		cause:  cause,
	}
}

func routerLockDetailFromErr(err error) *HARouterLockDetail {
	if err == nil {
		return nil
	}
	var le *haRouterLockError
	if errors.As(err, &le) {
		d := le.detail
		if len(d.Files) > 0 {
			d.Files = append([]string(nil), d.Files...)
		}
		return &d
	}
	return &HARouterLockDetail{Reason: haRouterLockInvalidState}
}

type HARouterStatus struct {
	poll      *haRouterPoll // local inventory, never sent or persisted
	Supported bool          `json:"supported"`
	Verified  bool          `json:"verified"`
	ReadOnly  bool          `json:"read_only"`
	Epoch     uint64        `json:"epoch"`
	Seq       uint64        `json:"seq"`
	Digest    string        `json:"digest,omitempty"`
	Files     int           `json:"files"`
	LagSec    int           `json:"lag_sec"`
	Error     string        `json:"error,omitempty"`
	Lock      *HARouterLockDetail `json:"lock,omitempty"`
}

type haRouterSnapshot struct {
	status HARouterStatus
	data   []byte
	origin []byte
}

func (m *haManager) routerStatusLocked() HARouterStatus {
	r := m.routerStatus
	r.poll = nil
	r.Supported = true
	r.ReadOnly = !m.acceptsBusinessWritesLocked() || r.ReadOnly
	r.LagSec = -1
	if r.Verified {
		if m.role == "primary" {
			r.LagSec = 0
		} else if !m.standbySyncAt.IsZero() {
			r.LagSec = max(0, int(m.now().Sub(m.standbySyncAt).Seconds()))
		}
	}
	return r
}

func (sp *Super) checkRouterWritable() error {
	if sp.s == nil || sp.s.ha == nil {
		return nil
	}
	if current := sp.s.currentSuper(); current != nil && current != sp {
		return errors.New("router belongs to a retired HA runtime")
	}
	m := sp.s.ha
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.acceptsBusinessWritesLocked() || m.routerStatus.ReadOnly {
		return fmt.Errorf("router is read-only on %s: %s", m.role, m.routerStatus.Error)
	}
	return nil
}

func (m *haManager) restoreRouterStatus() {
	m.routerStatus = HARouterStatus{Supported: true, LagSec: -1}
	if m.role == "primary" && m.dataDir != "" {
		if err := m.restoreActiveRouter(&m.routerStatus, m.opts.Standby); err != nil {
			m.routerStatus = HARouterStatus{
				Supported: true,
				ReadOnly:  true,
				LagSec:    -1,
				Error:     err.Error(),
				Lock:      routerLockDetailFromErr(err),
			}
		}
		return
	}
	if m.role != "standby" || m.standbySnapPath == "" {
		return
	}
	ctx := context.Background()
	if _, ok := m.verifyLocalStandbySnapshot(ctx, m.standbySnapPath, m.standbySnapSHA, true); !ok {
		m.routerStatus.Error = "standby snapshot failed verification"
		return
	}
	snap, err := m.checkedRouterSnapshot(ctx, m.standbySnapPath, m.standbySnapEpoch, m.standbySyncSeq)
	if err != nil {
		m.routerStatus.Error = err.Error()
		return
	}
	m.routerStatus = snap.status
}

// A promoted standby can reboot as primary. Check the installed DB and
// local checkpoint before enabling any background push, including a first
// boot with this binary after an older version performed the promotion.
func (m *haManager) restoreActiveRouter(status *HARouterStatus, requireBase bool) error {
	return m.verifyActiveRouter(context.Background(), status, requireBase, nil)
}

func (m *haManager) verifyActiveRouter(ctx context.Context, status *HARouterStatus, requireBase bool, request *routerRecheck) error {
	intent, err := readHARouterState(m.dataDir, haRouterIntentName)
	if err != nil {
		return err
	}
	base, err := readHARouterState(m.dataDir, haRouterBaseName)
	if err != nil {
		return err
	}
	if base == nil && !requireBase && intent == nil {
		if m.db == nil {
			return nil
		}
		var installed bool
		if err := m.db.QueryRow("SELECT EXISTS(SELECT 1 FROM kv WHERE k=?)", haRouterOriginKey).Scan(&installed); err != nil {
			return err
		}
		if !installed {
			published, err := readHARouterState(m.dataDir, haRouterPublishedName)
			if err != nil || published == nil {
				return err
			}
			filesCount, err := verifyRouterInventory(ctx, m.dataDir, published, request)
			if err != nil {
				return err
			}
			*status = HARouterStatus{Supported: true, Files: filesCount, LagSec: -1}
			return nil
		}
	}
	if m.db == nil || len(base) == 0 {
		return newHARouterLockError(haRouterLockMissingBase, "missing installed Router checkpoint", nil)
	}
	var origin, header []byte
	if err := m.db.QueryRow("SELECT o.v,h.v FROM kv o, kv h WHERE o.k=? AND h.k=?", haRouterOriginKey, haRouterHeaderKey).Scan(&origin, &header); err != nil {
		return newHARouterLockError(haRouterLockMissingBase, fmt.Sprintf("installed Router generation: %v", err), err)
	}
	if !bytes.Equal(base, origin) {
		return newHARouterLockError(haRouterLockMissingBase, "installed Router generation differs from database", nil)
	}
	if err := json.Unmarshal(header, status); err != nil {
		return err
	}
	if !status.Verified || !status.Supported || status.Seq == 0 {
		return newHARouterLockError(haRouterLockMissingBase, "invalid installed Router generation", nil)
	}
	published, err := readHARouterState(m.dataDir, haRouterPublishedName)
	if err != nil || published == nil {
		return newHARouterLockError(haRouterLockMissingBase, errors.Join(errors.New("missing local Router inventory"), err).Error(), err)
	}
	if intent != nil && (uploadDigest(intent) != status.Digest || !bytes.HasPrefix(intent, origin)) {
		return newHARouterLockError(haRouterLockMissingBase, "unfinished Router installation differs from installed generation", nil)
	}
	if _, err := verifyRouterInventory(ctx, m.dataDir, published, request); err != nil {
		return err
	}
	// Installation writes the base after verifying the merged directory and
	// saving its inventory. Only the final unlink remains. Reapplying the
	// transfer now could overwrite subsequent edits.
	if intent != nil {
		if err := os.Remove(filepath.Join(m.dataDir, haRouterIntentName)); err != nil {
			return err
		}
		return flushRouterDir(m.dataDir)
	}
	return nil
}

func (snap haRouterSnapshot) seal(ctx context.Context, path string) (err error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err = checkRouterSnapshotBase(ctx, db, snap.data); err != nil {
		return err
	}
	header, err := json.Marshal(snap.status)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO kv(k,v) VALUES (?,?),(?,?)", haRouterHeaderKey, string(header), haRouterTreeKey, snap.data)
	return err
}

// A pre-upgrade primary may already have an incomplete tree. Only the
// current machine's base describes this tree; retired peers may be stale.
func checkRouterSnapshotBase(ctx context.Context, db *sql.DB, data []byte) error {
	var raw string
	err := db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k='router_on'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var launch routerLaunch
	if json.Unmarshal([]byte(raw), &launch) != nil {
		launch.Machine = raw
	}
	if launch.Machine == "" {
		return nil
	}
	err = db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k=?", "router_sync:"+launch.Machine).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var base map[string]string
	if err = json.Unmarshal([]byte(raw), &base); err != nil {
		return fmt.Errorf("router base: %w", err)
	}
	hashes, deleted, err := haRouterTreeIndex(data)
	if err != nil {
		return err
	}
	for path, old := range base {
		if old != "" && hashes[path] == "" && deleted[path] == "" {
			return fmt.Errorf("router snapshot lacks %q without a deletion record", path)
		}
	}
	return nil
}

func readHARouterSnapshot(ctx context.Context, path string, epoch, seq uint64) (snap haRouterSnapshot, err error) {
	dsn, err := sqliteFileDSN(path, "mode=ro&immutable=1")
	if err != nil {
		return snap, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return snap, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var header []byte
	if err = db.QueryRowContext(ctx, "SELECT h.v,t.v FROM kv h, kv t WHERE h.k=? AND t.k=?", haRouterHeaderKey, haRouterTreeKey).Scan(&header, &snap.data); err != nil {
		return snap, fmt.Errorf("router snapshot missing: %w", err)
	}
	if err = json.Unmarshal(header, &snap.status); err != nil {
		return snap, err
	}
	s := snap.status
	if !s.Supported || !s.Verified || s.Epoch != epoch || s.Seq != seq || s.Digest != uploadDigest(snap.data) {
		return snap, errors.New("router snapshot generation or digest mismatch")
	}
	if err = validateHARouterTree(snap.data); err != nil {
		return snap, err
	}
	snap.status.poll, err = newHARouterPoll(snap.data)
	if err != nil {
		return snap, err
	}
	if s.Files != len(snap.status.poll.Files) {
		return snap, errors.New("router snapshot file count mismatch")
	}
	return snap, nil
}

// Immutable by content. A database-only change reuses the previous tree.
// No live router directory is modified by a routine standby pull.
func (m *haManager) stageRouterSnapshot(ctx context.Context, path string, epoch, seq uint64) (HARouterStatus, error) {
	snap, err := readHARouterSnapshot(ctx, path, epoch, seq)
	if err != nil {
		return HARouterStatus{}, err
	}
	root, err := ensureNoSymlinkSubdir(filepath.Dir(path), "router")
	if err != nil {
		return HARouterStatus{}, err
	}
	dst := filepath.Join(root, snap.status.Digest)
	if err = snap.status.poll.check(ctx, dst, false); err == nil {
		return snap.status, nil
	}
	tmp, err := os.MkdirTemp(root, ".pending-")
	if err != nil {
		return HARouterStatus{}, err
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			log.Printf("ha: clean router stage: %v", err)
		}
	}()
	if err = materializeHARouterTree(ctx, tmp, snap.data); err != nil {
		return HARouterStatus{}, err
	}
	if err = snap.status.poll.check(ctx, tmp, false); err != nil {
		return HARouterStatus{}, err
	}
	if err = ctx.Err(); err != nil {
		return HARouterStatus{}, err
	}
	// A damaged cache is replaced only after independently verifying its replacement.
	if err = os.RemoveAll(dst); err != nil {
		return HARouterStatus{}, err
	}
	if err = os.Rename(tmp, dst); err != nil {
		return HARouterStatus{}, err
	}
	return snap.status, flushRouterDir(root)
}

func (m *haManager) checkedRouterSnapshot(ctx context.Context, path string, epoch, seq uint64) (haRouterSnapshot, error) {
	snap, err := readHARouterSnapshot(ctx, path, epoch, seq)
	if err != nil {
		return snap, err
	}
	dir := filepath.Join(filepath.Dir(path), "router", snap.status.Digest)
	if err = snap.status.poll.check(ctx, dir, false); err != nil {
		return snap, fmt.Errorf("router replica: %w", err)
	}
	return snap, nil
}

func pruneHARouterReplicas(dir, keep string) error {
	root, err := ensureNoSymlinkSubdir(dir, "router")
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == keep {
			continue
		}
		digest, err := hex.DecodeString(e.Name())
		if (err != nil || len(digest) != sha256.Size) && !strings.HasPrefix(e.Name(), ".pending-") {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Hold the same locks as syncRouterWith so that its baseline, pending receipt
// and file contents belong to one snapshot. Do not take m.mu while waiting.
func (m *haManager) lockRouterSnapshot() func() {
	if m.srv != nil {
		if sp := m.srv.currentSuper(); sp != nil {
			sp.rsync.run.Lock()
			sp.rsync.write.Lock()
			return func() { sp.rsync.write.Unlock(); sp.rsync.run.Unlock() }
		}
	}
	return func() {}
}

func (m *haManager) rejectRouterSnapshot(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.role == "primary" {
		return
	}
	m.routerStatus.Verified = false
	m.routerStatus.ReadOnly = true
	m.routerStatus.Error = err.Error()
}

// Pull a final set of changes while the old lease and tunnel are still valid.
// If the peer is absent its receipt and outstanding edits stay on that peer
// for reconciliation after reconnect. A reachable peer must commit or abort.
func (m *haManager) syncRouterBeforeFence(ctx context.Context) error {
	if m.srv == nil || m.srv.herdr == nil || !m.AcceptsBusinessWrites() {
		return nil
	}
	sp := m.srv.currentSuper()
	if sp == nil {
		return nil
	}
	machine := sp.backgroundRouterSyncMachine()
	if machine == "" {
		return nil
	}
	if _, err := m.srv.herdr.Client(machine); err != nil {
		log.Printf("ha: defer router sync until %s reconnects: %v", machine, err)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, m.effectiveTransferTimeout())
	defer cancel()
	if err := sp.syncRouter(ctx); err != nil {
		return fmt.Errorf("final router sync: %w", err)
	}
	return nil
}

func (snap *haRouterSnapshot) loadOrigin(ctx context.Context, path string) (err error) {
	dsn, err := sqliteFileDSN(path, "mode=ro&immutable=1")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if err = db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k=?", haRouterOriginKey).Scan(&snap.origin); err != nil {
		return fmt.Errorf("reverse snapshot lacks Router handover manifest: %w", err)
	}
	_, _, err = readHARouterManifest(snap.origin)
	return err
}

func (snap haRouterSnapshot) unpackDB(ctx context.Context, path string) (err error) {
	_, body, err := readHARouterManifest(snap.data)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	// This is still the unpublished, disposable DB copy.
	if _, err = db.ExecContext(ctx, "DELETE FROM kv WHERE k=?", haRouterTreeKey); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)", haRouterOriginKey, snap.data[:len(snap.data)-len(body)])
	return err
}
