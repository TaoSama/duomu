package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	reportOutboxPending             = "pending"
	reportOutboxSending             = "sending"
	reportOutboxFailed              = "failed"
	reportOutboxLease               = 2 * time.Minute
	reportOutboxBoundScope          = "bound-instance"
	reportOutboxGCLockFile          = ".report-outbox-gc.lock"
	reportOutboxLockProtocolVersion = 1
)

const reportOutboxSchema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
PRAGMA user_version=1;
CREATE TABLE IF NOT EXISTS report_outbox (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 report_id TEXT NOT NULL,
 instance_id TEXT NOT NULL,
 hub TEXT NOT NULL,
 scope TEXT NOT NULL,
 payload BLOB NOT NULL,
 state TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 next_attempt_at INTEGER NOT NULL,
 lease_owner TEXT NOT NULL DEFAULT '',
 lease_until INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 UNIQUE(instance_id, report_id)
);
CREATE INDEX IF NOT EXISTS report_outbox_head ON report_outbox(scope, hub, instance_id, seq);
CREATE INDEX IF NOT EXISTS report_outbox_due ON report_outbox(state, next_attempt_at);
`

var errReportOutboxConflict = errors.New("report_id already has a different local report")

type reportOutboxItem struct {
	Seq           int64
	ReportID      string
	InstanceID    string
	Hub           string
	Scope         string
	Payload       []byte
	State         string
	Attempts      int
	NextAttemptAt time.Time
	LeaseOwner    string
	LeaseUntil    time.Time
	LastError     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type reportOutboxStore struct {
	db     *sql.DB
	unlock func() error
}

type reportOutboxProbeState uint8

const (
	reportOutboxProbeMissing reportOutboxProbeState = iota
	reportOutboxProbeNoTable
	reportOutboxProbeEmpty
	reportOutboxProbeHasRows
)

func flockReportOutbox(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// openIsolatedHomesRoot anchors access to <baseDir>/worker-homes without
// following symlinks on worker-homes itself.
func openIsolatedHomesRoot(baseDir string) (*os.Root, error) {
	baseRoot, err := os.OpenRoot(baseDir)
	if err != nil {
		return nil, err
	}
	defer baseRoot.Close()
	info, err := baseRoot.Lstat("worker-homes")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worker-homes is not a directory")
	}
	return baseRoot.OpenRoot("worker-homes")
}

func openReportOutboxGCLockFile(homesRoot *os.Root) (*os.File, error) {
	if info, err := homesRoot.Lstat(reportOutboxGCLockFile); err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", reportOutboxGCLockFile)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return homesRoot.OpenFile(reportOutboxGCLockFile, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
}

// lockIsolatedOutboxWriter coordinates isolated worker-home writers with GC
// using a shared flock on the stable worker-homes/.report-outbox-gc.lock file.
// Non-isolated stores (such as the hub's own main data dir) return (nil, nil).
func lockIsolatedOutboxWriter(dir string) (func() error, error) {
	cleanDir := filepath.Clean(dir)
	instanceID := filepath.Base(cleanDir)
	homesDir := filepath.Dir(cleanDir)
	if filepath.Base(homesDir) != "worker-homes" || !validInstanceID(instanceID) {
		return nil, nil
	}
	if err := os.MkdirAll(homesDir, 0o700); err != nil {
		return nil, err
	}
	homesRoot, err := openIsolatedHomesRoot(filepath.Dir(homesDir))
	if err != nil {
		return nil, err
	}
	lockFile, err := openReportOutboxGCLockFile(homesRoot)
	closeRootErr := homesRoot.Close()
	if err != nil {
		return nil, errors.Join(err, closeRootErr)
	}
	if closeRootErr != nil {
		_ = lockFile.Close()
		return nil, closeRootErr
	}
	if err := flockReportOutbox(lockFile, syscall.LOCK_SH); err != nil {
		_ = lockFile.Close()
		return nil, err
	}
	return func() error {
		return errors.Join(flockReportOutbox(lockFile, syscall.LOCK_UN), lockFile.Close())
	}, nil
}

// tryLockIsolatedOutboxGC acquires the non-blocking exclusive lock required
// before reclaiming an isolated worker-home outbox database or directory.
func tryLockIsolatedOutboxGC(homesRoot *os.Root) (func() error, bool, error) {
	return tryLockIsolatedOutbox(homesRoot, syscall.LOCK_EX)
}

func tryLockIsolatedOutbox(homesRoot *os.Root, mode int) (func() error, bool, error) {
	lockFile, err := openReportOutboxGCLockFile(homesRoot)
	if err != nil {
		return nil, false, err
	}
	if err := flockReportOutbox(lockFile, mode|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() error {
		return errors.Join(flockReportOutbox(lockFile, syscall.LOCK_UN), lockFile.Close())
	}, true, nil
}

func reportOutboxScope(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// reportOutboxScopeForToken maps worker-bound wct.* credentials to a stable
// scope so both re-signed worker tokens and the trusted local Hub/Node outbox
// service can claim and deduplicate queued reports for the same hub+instance.
func reportOutboxScopeForToken(token string) string {
	if strings.HasPrefix(strings.TrimSpace(token), workerCallerTokenPrefix) {
		return reportOutboxBoundScope
	}
	return reportOutboxScope(token)
}

func sqliteFileDSN(path, rawQuery string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: rawQuery,
	}
	return u.String(), nil
}

func openReportOutboxStore(dir string) (*reportOutboxStore, error) {
	unlock, err := lockIsolatedOutboxWriter(dir)
	if err != nil {
		return nil, err
	}
	release := func() {
		if unlock != nil {
			_ = unlock()
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		release()
		return nil, err
	}
	path := filepath.Join(dir, "report-outbox.db")
	dsn, err := sqliteFileDSN(path, "_pragma=busy_timeout(5000)")
	if err != nil {
		release()
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		release()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(reportOutboxSchema); err != nil {
		db.Close()
		release()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		release()
		return nil, err
	}
	return &reportOutboxStore{db: db, unlock: unlock}, nil
}

// probeReportOutboxDB inspects an existing outbox database strictly read-only
// (mode=ro) so probing never creates a missing database file or runs DDL.
// When immutable is true (only safe when -wal/-shm sidecars are confirmed
// absent), SQLite reads the main DB file directly without creating -wal/-shm
// sidecars that a read-only connection cannot clean up on close.
// It also returns SQLite's PRAGMA user_version so GC can distinguish lock-aware
// DBs (>= reportOutboxLockProtocolVersion) from legacy pre-upgrade DBs (0).
func probeReportOutboxDB(path string, immutable bool) (reportOutboxProbeState, int, error) {
	rawQuery := "mode=ro&_pragma=busy_timeout(2000)"
	if immutable {
		rawQuery = "mode=ro&immutable=1&_pragma=busy_timeout(2000)"
	}
	dsn, err := sqliteFileDSN(path, rawQuery)
	if err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	state, version, err := probeReportOutboxDSN(dsn)
	if err != nil {
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return reportOutboxProbeMissing, 0, nil
		}
	}
	return state, version, err
}

func probeReportOutboxDSN(dsn string) (state reportOutboxProbeState, version int, retErr error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	db.SetMaxOpenConns(1)
	defer func() { retErr = errors.Join(retErr, db.Close()) }()

	var name string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='report_outbox'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return reportOutboxProbeNoTable, 0, nil
	}
	if err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	var userVersion int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	var exists int
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM report_outbox)`).Scan(&exists); err != nil {
		return reportOutboxProbeMissing, 0, err
	}
	if exists != 0 {
		return reportOutboxProbeHasRows, userVersion, nil
	}
	return reportOutboxProbeEmpty, userVersion, nil
}

// The scanner can write too (including checkpointing an empty WAL).
func openIsolatedReportOutboxStoreRW(root *os.Root, path string) (*reportOutboxStore, bool, error) {
	unlock, locked, err := tryLockIsolatedOutbox(root, syscall.LOCK_SH)
	if !locked {
		return nil, false, err
	}
	store, ready, err := openExistingReportOutboxStoreRW(path)
	if !ready {
		return nil, false, errors.Join(err, unlock())
	}
	store.unlock = unlock
	return store, true, nil
}

// openExistingReportOutboxStoreRW opens an already-initialized outbox database
// in mode=rw without creating a missing file, creating directories, running
// schema DDL, or chmodding the file. Used both to drain queued rows and to
// recover/checkpoint empty WAL databases whose sidecars were left behind.
func openExistingReportOutboxStoreRW(path string) (*reportOutboxStore, bool, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	dsn, err := sqliteFileDSN(path, "mode=rw&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, false, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, false, err
	}
	db.SetMaxOpenConns(1)
	var name string
	err = db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='report_outbox'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		db.Close()
		return nil, false, nil
	}
	if err != nil {
		db.Close()
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &reportOutboxStore{db: db}, true, nil
}

func (s *reportOutboxStore) hasAnyRows() (bool, error) {
	var exists int
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM report_outbox)`).Scan(&exists); err != nil {
		return false, err
	}
	return exists != 0, nil
}

func (s *reportOutboxStore) userVersion() (int, error) {
	var uv int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil {
		return 0, err
	}
	return uv, nil
}

func (s *reportOutboxStore) close() error {
	err := s.db.Close()
	if s.unlock != nil {
		err = errors.Join(err, s.unlock())
		s.unlock = nil
	}
	return err
}

func (s *reportOutboxStore) enqueue(item reportOutboxItem) (reportOutboxItem, bool, error) {
	now := item.CreatedAt.UnixNano()
	result, err := s.db.Exec(`INSERT INTO report_outbox
		(report_id,instance_id,hub,scope,payload,state,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(instance_id,report_id) DO NOTHING`,
		item.ReportID, item.InstanceID, item.Hub, item.Scope, item.Payload, reportOutboxPending, now, now, now)
	if err != nil {
		return reportOutboxItem{}, false, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return reportOutboxItem{}, false, err
	} else if n == 1 {
		seq, err := result.LastInsertId()
		if err != nil {
			return reportOutboxItem{}, false, err
		}
		item.Seq, item.State, item.NextAttemptAt, item.UpdatedAt = seq, reportOutboxPending, item.CreatedAt, item.CreatedAt
		return item, true, nil
	}
	existing, err := s.get(item.InstanceID, item.ReportID)
	if err != nil {
		return reportOutboxItem{}, false, err
	}
	if !bytes.Equal(existing.Payload, item.Payload) || existing.Hub != item.Hub || existing.Scope != item.Scope {
		return reportOutboxItem{}, false, errReportOutboxConflict
	}
	return existing, false, nil
}

const reportOutboxColumns = `seq,report_id,instance_id,hub,scope,payload,state,attempts,next_attempt_at,lease_owner,lease_until,last_error,created_at,updated_at`

type reportOutboxScanner interface{ Scan(...any) error }

func scanReportOutboxItem(row reportOutboxScanner) (reportOutboxItem, error) {
	var item reportOutboxItem
	var next, lease, created, updated int64
	err := row.Scan(&item.Seq, &item.ReportID, &item.InstanceID, &item.Hub, &item.Scope, &item.Payload, &item.State,
		&item.Attempts, &next, &item.LeaseOwner, &lease, &item.LastError, &created, &updated)
	item.NextAttemptAt, item.LeaseUntil = time.Unix(0, next), time.Unix(0, lease)
	item.CreatedAt, item.UpdatedAt = time.Unix(0, created), time.Unix(0, updated)
	return item, err
}

func (s *reportOutboxStore) get(instance, report string) (reportOutboxItem, error) {
	return scanReportOutboxItem(s.db.QueryRow(`SELECT `+reportOutboxColumns+` FROM report_outbox WHERE instance_id=? AND report_id=?`, instance, report))
}

func (s *reportOutboxStore) instances(scope, hub string) ([]string, error) {
	rows, err := s.db.Query(`SELECT instance_id FROM report_outbox WHERE scope=? AND hub=? AND state!=?
		GROUP BY instance_id ORDER BY min(seq)`, scope, hub, reportOutboxFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var instances []string
	for rows.Next() {
		var instance string
		if err := rows.Scan(&instance); err != nil {
			return nil, err
		}
		instances = append(instances, instance)
	}
	return instances, rows.Err()
}

func (s *reportOutboxStore) claim(scope, hub, instance, owner string, now time.Time, force bool) (reportOutboxItem, error) {
	nowNS := now.UnixNano()
	forceArg := 0
	if force {
		forceArg = 1
	}
	row := s.db.QueryRow(`UPDATE report_outbox SET state=?,lease_owner=?,lease_until=?,updated_at=?
		WHERE seq=(SELECT seq FROM report_outbox WHERE scope=? AND hub=? AND instance_id=? AND state!=? ORDER BY seq LIMIT 1)
		  AND (state=? OR (state=? AND lease_until<=?))
		  AND (state=? OR ?=1 OR next_attempt_at<=?)
		RETURNING `+reportOutboxColumns, reportOutboxSending, owner, now.Add(reportOutboxLease).UnixNano(), nowNS,
		scope, hub, instance, reportOutboxFailed, reportOutboxPending, reportOutboxSending, nowNS,
		reportOutboxSending, forceArg, nowNS)
	item, err := scanReportOutboxItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return reportOutboxItem{}, nil
	}
	return item, err
}

func (s *reportOutboxStore) complete(seq int64, owner string) error {
	result, err := s.db.Exec(`DELETE FROM report_outbox WHERE seq=? AND state=? AND lease_owner=?`, seq, reportOutboxSending, owner)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("report outbox lease changed before acknowledgement")
	}
	return nil
}

func (s *reportOutboxStore) release(item reportOutboxItem, message string, next time.Time, failed bool, now time.Time) error {
	state, nextNS := reportOutboxPending, next.UnixNano()
	if failed {
		state, nextNS = reportOutboxFailed, 0
	}
	result, err := s.db.Exec(`UPDATE report_outbox SET state=?,attempts=?,next_attempt_at=?,lease_owner='',lease_until=0,last_error=?,updated_at=?
		WHERE seq=? AND state=? AND lease_owner=?`, state, item.Attempts+1, nextNS, message, now.UnixNano(),
		item.Seq, reportOutboxSending, item.LeaseOwner)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("report outbox lease changed before retry state was saved")
	}
	return nil
}

// requeueLease hands a claimed row back to the pending freeze state without
// counting an attempt. It covers both pairing-change windows: between claim
// and send, and while the request was in flight when the old generation could
// not produce a valid acknowledgement from the target hub.
func (s *reportOutboxStore) requeueLease(item reportOutboxItem, now time.Time) error {
	result, err := s.db.Exec(`UPDATE report_outbox SET state=?,lease_owner='',lease_until=0,updated_at=?
		WHERE seq=? AND state=? AND lease_owner=?`, reportOutboxPending, now.UnixNano(),
		item.Seq, reportOutboxSending, item.LeaseOwner)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("report outbox lease changed before it could be requeued")
	}
	return nil
}

func (s *reportOutboxStore) expire(now time.Time) error {
	return s.expireRows(now, "")
}

func (s *reportOutboxStore) expireInstance(now time.Time, scope, hub, instance string) error {
	return s.expireRows(now, ` AND scope=? AND hub=? AND instance_id=?`, scope, hub, instance)
}

func (s *reportOutboxStore) expireRows(now time.Time, filter string, args ...any) error {
	cutoff := now.Add(-reportRetryWindow).UnixNano()
	update := []any{reportOutboxFailed, "retry window expired", now.UnixNano(), cutoff, reportOutboxFailed, reportOutboxPending, now.UnixNano()}
	if _, err := s.db.Exec(`UPDATE report_outbox SET state=?,lease_owner='',lease_until=0,last_error=?,updated_at=?
		WHERE created_at<? AND state!=? AND (state=? OR lease_until<=?)`+filter, append(update, args...)...); err != nil {
		return err
	}
	remove := []any{reportOutboxFailed, now.Add(-30 * 24 * time.Hour).UnixNano()}
	_, err := s.db.Exec(`DELETE FROM report_outbox WHERE state=? AND updated_at<?`+filter, append(remove, args...)...)
	return err
}

func drainReportOutboxContext(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}
