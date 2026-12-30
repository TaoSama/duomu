package duomu

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

type kbOwnerInspection struct {
	Epoch    uint64 `json:"epoch"`
	Objects  int64  `json:"objects"`
	Receipts int64  `json:"receipts"`
	Cursor   int64  `json:"cursor"`
	Pending  int64  `json:"pending"`
	Leased   bool   `json:"leased"`
}

// inspect does not activate the engine, renew a lease, or run schema migrations.
// Keep promotion, expiry cleanup and staging out while validating the live files.
func (o *kbOwnerRuntime) inspect(ctx context.Context, epoch uint64) (kbOwnerInspection, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var result kbOwnerInspection
	if epoch == 0 || o.epoch > epoch || (o.engine != nil && o.epoch != epoch) {
		return result, errKBOwnerGeneration
	}
	live := o.livePath()
	for _, dir := range []string{o.root, live} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return result, errors.Join(errKBMarkerMissing, err)
		}
		if err != nil || !info.IsDir() {
			return result, errors.Join(errKBMarkerInvalid, err)
		}
	}
	if err := checkKBDatabaseFile(filepath.Join(live, kbOwnerMarker)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, errors.Join(errKBMarkerMissing, err)
		}
		return result, errors.Join(errKBMarkerInvalid, err)
	}
	if err := o.checkGeneration(epoch); err != nil {
		return result, err
	}
	path := filepath.Join(live, kbRuntimeDBFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Size() == 0 {
		return result, errors.Join(errKBCatalogMissing, err)
	}
	if err != nil || !info.Mode().IsRegular() {
		return result, errors.Join(errKBCatalogOpen, err)
	}
	if o.engine != nil {
		err = result.read(ctx, o.engine.db)
	} else {
		err = result.readInactive(ctx, path, info)
	}
	if err != nil {
		return kbOwnerInspection{}, errors.Join(errKBCatalogOpen, err)
	}
	result.Epoch = epoch
	_, result.Leased = o.liveLease()
	return result, nil
}

// SQLite's immutable flag ignores the WAL, while even mode=ro can create a
// shared-memory file beside it. Recover an inactive WAL only in private scratch
// space. An already open engine uses its own reader transaction instead.
func (r *kbOwnerInspection) readInactive(ctx context.Context, path string, main os.FileInfo) (err error) {
	if _, err := os.Lstat(path + "-journal"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot inspect knowledge-base database with unresolved journal")
	}
	wal, err := os.Lstat(path + "-wal")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if wal != nil && !wal.Mode().IsRegular() {
		return errors.New("invalid knowledge-base WAL")
	}
	// A second process must not change either source across inspection.
	source := path
	defer func() {
		for name, before := range map[string]os.FileInfo{source: main, source + "-wal": wal} {
			after, statErr := os.Lstat(name)
			if before == nil && errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			if statErr != nil || !sameFileSnapshot(before, after) {
				err = errors.Join(err, statErr, errors.New("knowledge-base database changed during inspection"))
			}
		}
	}()
	immutable := wal == nil || wal.Size() == 0
	if !immutable {
		dir, err := os.MkdirTemp("", "kb-inspect-*")
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
		if err := copyKBInspectionFiles(ctx, path, dir); err != nil {
			return err
		}
		path = filepath.Join(dir, kbRuntimeDBFile)
	}
	dsn, err := kbSQLiteDSN(path, "ro")
	if err != nil {
		return err
	}
	if immutable {
		dsn += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return r.read(ctx, db)
}

func copyKBInspectionFiles(ctx context.Context, path, dir string) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	for _, src := range []string{path, path + "-wal"} {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err == nil {
			err = writeKBArchiveFile(root, filepath.Base(src), kbSnapshotReader{ctx, f}, info.Size())
		}
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	return nil
}

func (r *kbOwnerInspection) read(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var check string
	if err := tx.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("knowledge-base quick_check failed")
	}
	var schema int
	err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM kb_objects),
		(SELECT count(*) FROM kb_receipts),
		coalesce((SELECT v FROM kv WHERE k='kb_source_cursor'), '0'),
		(SELECT count(*) FROM kb_jobs WHERE status IN ('pending','running')) +
		(SELECT count(*) FROM kb_outbox WHERE status='pending'),
		(SELECT v FROM kv WHERE k=?)`, kbSchemaKey).Scan(&r.Objects, &r.Receipts, &r.Cursor, &r.Pending, &schema)
	if err != nil {
		return err
	}
	if schema <= 0 || schema > kbSchemaVersion || r.Cursor < 0 {
		return errors.New("invalid knowledge-base schema or source cursor")
	}
	return tx.Commit()
}
