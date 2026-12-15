package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func codexArchiveStateDB(root *os.Root) string {
	names, _ := fs.Glob(root.FS(), "state_*.sqlite")
	if name := newestCodexStateDB(names); name != "" {
		return filepath.Join(root.Name(), name)
	}
	return ""
}

func deleteCodexArchiveIndex(ctx context.Context, root *os.Root, id string, files codexArchiveFiles, removeFiles func() error) error {
	history, err := fs.Glob(root.FS(), "thread_history_*.sqlite")
	if err != nil {
		return err
	}
	history = slices.DeleteFunc(history, func(name string) bool {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "thread_history_"), ".sqlite"))
		return err != nil || n < 0
	})
	dbPath := codexArchiveStateDB(root)
	hasState := dbPath != ""
	if !hasState {
		if len(history) == 0 {
			return removeFiles()
		}
		dbPath, history = filepath.Join(root.Name(), history[0]), history[1:]
	}
	if err := checkCodexArchiveDBFiles(root, filepath.Base(dbPath)); err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=rw&_pragma=busy_timeout(500)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var historySchemas []string
	if !hasState {
		historySchemas = append(historySchemas, "main")
	}
	for i, name := range history {
		if err := checkCodexArchiveDBFiles(root, name); err != nil {
			return err
		}
		schema := fmt.Sprintf("history%d", i)
		path := url.URL{Scheme: "file", Path: filepath.Join(root.Name(), name), RawQuery: "mode=rw"}
		if _, err := conn.ExecContext(ctx, "ATTACH DATABASE ? AS "+schema, path.String()); err != nil {
			return err
		}
		historySchemas = append(historySchemas, schema)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if hasState {
		if err := deleteCodexStateRows(ctx, tx, id, files); err != nil {
			return err
		}
	}
	for _, schema := range historySchemas {
		if err := deleteCodexHistoryRows(ctx, tx, schema, id); err != nil {
			return err
		}
	}
	// Leave the native index in place if removal fails so the same entry
	// can be retried. An absent file from a prior attempt is also valid.
	if err := removeFiles(); err != nil {
		return err
	}
	return tx.Commit()
}

func checkCodexArchiveRoot(root *os.Root) error {
	// SQLite opens by absolute path. Confirm the pathname still denotes the
	// same directory as the confined root before handing it to SQLite.
	dir, err := os.Lstat(root.Name())
	if err != nil {
		return err
	}
	pinned, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(dir, pinned) {
		return errArchiveIdentity
	}
	return nil
}

func checkCodexArchiveDBFiles(root *os.Root, name string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := root.Lstat(name + suffix)
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
			return errArchiveIdentity
		}
	}
	return checkCodexArchiveRoot(root)
}

func deleteCodexStateRows(ctx context.Context, tx *sql.Tx, id string, files codexArchiveFiles) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM threads WHERE id=?", id).Scan(&count); err != nil {
		return err
	}
	if count == 0 && !files.indexed {
		return nil
	}
	if count != 1 || !files.indexed {
		return errArchiveIdentity
	}
	if !files.nativeArchived {
		pinned, err := codexIndexColumn(ctx, tx, "threads", "thread_section_id")
		if err != nil {
			return err
		}
		if pinned {
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND thread_section_id=?)", id, codexPinnedSectionID).Scan(&pinned); err != nil {
				return err
			}
			if pinned {
				return errArchiveOccupied
			}
		}
	}
	if connected, err := codexIndexHasTarget(ctx, tx, "threads", "attached_thread_parent_id", id); err != nil {
		return err
	} else if connected {
		return errCodexArchiveReferenced
	}
	for _, index := range [][2]string{
		{"thread_dynamic_tools", "thread_id"},
		{"thread_read_receipts", "thread_id"},
		{"thread_attachments", "thread_id"},
		{"guardian_review_feedback", "thread_id"},
		{"session_model_ids", "session_id"},
		{"thread_spawn_edges", "child_thread_id"},
		{"thread_spawn_edges", "parent_thread_id"},
	} {
		hasColumn, err := codexIndexColumn(ctx, tx, index[0], index[1])
		if err != nil {
			return err
		}
		if hasColumn {
			_, err = tx.ExecContext(ctx, "DELETE FROM "+index[0]+" WHERE "+index[1]+"=?", id)
			if err != nil {
				return err
			}
		}
	}
	row, err := tx.ExecContext(ctx, "DELETE FROM threads WHERE id=? AND archived=? AND rollout_path=?", id, files.nativeArchived, files.indexedPath)
	if err != nil {
		return err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errArchiveIdentity
	}
	return nil
}

func codexIndexColumn(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	var present bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name=?)", table, column).Scan(&present)
	return present, err
}

func codexIndexHasTarget(ctx context.Context, tx *sql.Tx, table, column, id string) (bool, error) {
	hasColumn, err := codexIndexColumn(ctx, tx, table, column)
	if err != nil || !hasColumn {
		return false, err
	}
	var present bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+table+" WHERE "+column+"=?)", id).Scan(&present)
	return present, err
}

func deleteCodexHistoryRows(ctx context.Context, tx *sql.Tx, schema, id string) error {
	// The history index gains new tables across versions. Its projections
	// use the exact thread_id as their key, including the turns and items.
	rows, err := tx.QueryContext(ctx, "SELECT m.name FROM "+schema+`.sqlite_schema m
		WHERE m.type='table' AND m.name GLOB 'thread_*'
		AND EXISTS (SELECT 1 FROM pragma_table_info(m.name, ?) WHERE name='thread_id')`, schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return err
		}
		tables = append(tables, `"`+strings.ReplaceAll(table, `"`, `""`)+`"`)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+schema+"."+table+" WHERE thread_id=?", id); err != nil {
			return err
		}
	}
	return nil
}
