package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	kbRuntimeDBFile     = "kb.sqlite"
	kbRuntimeArchiveDir = "kb"
	kbLegacyImportKey   = "kb_runtime_legacy_import_complete"
)

var kbLegacyDataTables = []string{
	"kb_objects",
	"kb_receipts",
	"kb_provenance",
	"kb_links",
	"kb_merges",
	"kb_outbox",
	"kb_jobs",
	"kb_compress_projects",
	"kb_generated",
	"kb_note_owners",
	"kb_entity_meta",
	"kb_project_log",
	"kb_topic_points",
	"kb_topic_pending",
	"kb_point_rejections",
	"kb_dedupe_verdicts",
	"kb_items",
}

func kbSQLiteDSN(path, mode string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}
	u.RawQuery = url.Values{"mode": {mode}, "_pragma": {"busy_timeout(5000)"}}.Encode()
	return u.String(), nil
}

func checkKBDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("knowledge-base database is not a regular file")
	}
	return nil
}

// openKBRuntimeDB opens only the search and knowledge-base catalogs. The
// database file and archive tree are siblings in a private runtime directory.
func openKBRuntimeDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case err == nil:
		if err := file.Close(); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrExist):
		return nil, err
	}
	return openExistingKBRuntimeDB(path)
}

// A live owner must never create an empty database when its catalog is missing.
// Only stage creation and explicit initialization may create files.
func openExistingKBRuntimeDB(path string) (*sql.DB, error) {
	if err := checkKBDatabaseFile(path); err != nil {
		return nil, err
	}
	dsn, err := kbSQLiteDSN(path, "rw")
	if err != nil {
		return nil, err
	}
	base, err := registeredSQLiteDriver()
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(kbConnector{base: base, dsn: dsn})
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA synchronous=FULL;
		CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);
	` + searchDocumentSchema)
	if err == nil {
		err = migrateSearchDocsProject(db)
	}
	if err == nil {
		err = ensureKBSchema(db, newKBStore(filepath.Dir(path)))
	}
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// importLegacyKBData copies the current main branch's KB data from the shared
// hub catalog. A read-only transaction and an explicit allowlist keep shared
// settings, inbox data and credentials out of the runtime. The archive tree
// stays in place during import; the coordinator puts it beside the new DB.
func importLegacyKBData(ctx context.Context, dst *sql.DB, legacyDBPath string) (err error) {
	dsn, err := kbSQLiteDSN(legacyDBPath, "ro")
	if err != nil {
		return err
	}
	source, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()

	readTx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer readTx.Rollback()

	writeTx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer writeTx.Rollback()

	var imported bool
	if err := writeTx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM kv WHERE k=?)", kbLegacyImportKey).Scan(&imported); err != nil || imported {
		return err
	}
	for _, table := range kbLegacyDataTables {
		if err := importLegacyKBTable(ctx, readTx, writeTx, table); err != nil {
			return fmt.Errorf("copy legacy %s: %w", table, err)
		}
	}
	if err := importLegacyKBSettings(ctx, readTx, writeTx); err != nil {
		return err
	}
	if err := importLegacyKBIndex(ctx, readTx, writeTx); err != nil {
		return err
	}
	if _, err := writeTx.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES(?,?)", kbLegacyImportKey, "1"); err != nil {
		return err
	}
	return writeTx.Commit()
}

func importLegacyKBTable(ctx context.Context, src, dst *sql.Tx, table string) error {
	var sourceExists bool
	if err := src.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", table).Scan(&sourceExists); err != nil {
		return err
	}
	if !sourceExists {
		return nil // The legacy knowledge base may never have been enabled.
	}
	cols, err := dst.QueryContext(ctx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
	if err != nil {
		return err
	}
	var names, selectors []string
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			cols.Close()
			return err
		}
		quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		names = append(names, quoted)
		selectors = append(selectors, "legacy."+quoted)
	}
	if err := cols.Close(); err != nil {
		return err
	}
	if err := cols.Err(); err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("missing runtime table %q", table)
	}
	slots := strings.Join(slices.Repeat([]string{"?"}, len(names)), ",")
	stmt, err := dst.PrepareContext(ctx, "INSERT INTO "+table+"("+strings.Join(names, ",")+") VALUES("+slots+")")
	if err != nil {
		return err
	}
	defer stmt.Close()
	rows, err := src.QueryContext(ctx, "SELECT "+strings.Join(selectors, ",")+" FROM "+table+" AS legacy")
	if err != nil {
		return err
	}
	defer rows.Close()
	values, pointers := make([]any, len(names)), make([]any, len(names))
	for i := range values {
		pointers[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(pointers...); err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return err
		}
	}
	return rows.Err()
}

func importLegacyKBSettings(ctx context.Context, src, dst *sql.Tx) error {
	rows, err := src.QueryContext(ctx, "SELECT k,v FROM kv WHERE k IN (?,?,?)", kbSettingsKey, kbRulesKey, kbHistoryKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return err
		}
		if _, err := dst.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", key, value); err != nil {
			return err
		}
	}
	return rows.Err()
}

func importLegacyKBIndex(ctx context.Context, src, dst *sql.Tx) error {
	rows, err := src.QueryContext(ctx, `SELECT doc_id,kind,title,body,meta,route_json,ts,boost,hash
		FROM search_docs WHERE kind IN (?,?) ORDER BY id`, searchKindKB, searchKindKBPublic)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d searchDoc
		if err := rows.Scan(&d.DocID, &d.Kind, &d.Title, &d.Body, &d.Meta, &d.RouteJSON, &d.TS, &d.Boost, &d.Hash); err != nil {
			return err
		}
		if err := upsertSearchDoc(dst, d); err != nil {
			return err
		}
	}
	return rows.Err()
}

// clearLegacyKBData releases the hub's archived rows after the stopped legacy
// runtime has been replaced and its successor has been verified. Settings
// and rules are still served by the hub's control plane.
func clearLegacyKBData(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, table := range kbLegacyDataTables {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", table).Scan(&exists); err != nil {
			return err
		}
		if exists {
			if _, err := tx.Exec("DELETE FROM " + table); err != nil {
				return fmt.Errorf("clear legacy %s: %w", table, err)
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (
		SELECT id FROM search_docs WHERE kind IN (?,?)
	)`, searchKindKB, searchKindKBPublic); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM search_docs WHERE kind IN (?,?)", searchKindKB, searchKindKBPublic); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM kv WHERE k=?", kbHistoryKey); err != nil {
		return err
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// seedLegacyKBSourcePermits carries the read scope for already archived
// extension messages into the hub's source gateway before legacy data is removed.
func seedLegacyKBSourcePermits(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"kb_outbox", "kb_receipts", "kb_provenance", "kb_objects"} {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", table).Scan(&exists); err != nil || !exists {
			return err
		}
	}
	rows, err := tx.Query(`SELECT event_id,source,ref,payload_json FROM kb_outbox
		WHERE source GLOB 'ext:*' AND status IN (?,?)`, kbOutboxStored, kbOutboxLegacyDone)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := time.Now().Unix()
	proof, err := tx.Prepare(`SELECT MAX(CASE WHEN o.expire_at=0 THEN r.ts+? ELSE o.expire_at END)
		FROM kb_receipts r JOIN kb_objects o ON o.object_id=r.object_id
		JOIN kb_provenance v ON v.object_id=r.object_id AND v.source=r.source AND v.ref=r.ref
		WHERE r.source=? AND r.ref=? AND r.line_hash=? AND v.locator=?
		  AND o.status IN (?,?) AND o.sensitive=0`)
	if err != nil {
		return err
	}
	defer proof.Close()
	for rows.Next() {
		var id, source, ref, payload string
		if err := rows.Scan(&id, &source, &ref, &payload); err != nil {
			return err
		}
		var event kbEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("validate legacy knowledge-base source payload: %w", err)
		}
		if event.Source != source || event.Ref != ref || event.Ref == "" || event.MsgID == "" ||
			id != source+":"+ref+":"+event.MsgID {
			continue
		}
		var expiry sql.NullInt64
		hash := kbHash(source, ref, event.MsgID, event.Text)
		if err := proof.QueryRow(kbDefaultTextDays*86400, source, ref, hash, event.MsgID, kbObjectActive, kbObjectFading).Scan(&expiry); err != nil {
			return err
		}
		if !expiry.Valid || expiry.Int64 <= now {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES(?,?,?,?)
			ON CONFLICT(source,ref,locator) DO NOTHING`, source, ref, event.MsgID, expiry.Int64); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return tx.Commit()
}
