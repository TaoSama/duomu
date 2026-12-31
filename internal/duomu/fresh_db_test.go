package duomu

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// emptyDB is the file openDB leaves for a path that did not exist.
var emptyDB = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "duomu-empty-db-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "herd.db")
	db, err := openDB(path)
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// openFreshTestDB opens a new database at path. It starts from a copy of an empty one,
// which saves creating every table again; TestFreshTestDBMatchesNewDatabase compares both.
func openFreshTestDB(path string) (*sql.DB, error) {
	raw, err := emptyDB()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return nil, err
	}
	return openDB(path)
}

func databaseContents(t *testing.T, db *sql.DB) []string {
	t.Helper()
	query := func(sql string) [][]any {
		rows, err := db.Query(sql)
		must(t, err)
		defer rows.Close()
		columns, err := rows.Columns()
		must(t, err)
		var all [][]any
		for rows.Next() {
			values, targets := make([]any, len(columns)), make([]any, len(columns))
			for i := range values {
				targets[i] = &values[i]
			}
			must(t, rows.Scan(targets...))
			all = append(all, values)
		}
		must(t, rows.Err())
		return all
	}
	var out []string
	for _, pragma := range []string{"user_version", "application_id", "auto_vacuum", "journal_mode", "page_size", "encoding"} {
		out = append(out, fmt.Sprintf("%s: %v", pragma, query("PRAGMA "+pragma)))
	}
	for _, entry := range query(`SELECT name, type, sql FROM sqlite_master ORDER BY type, name`) {
		out = append(out, fmt.Sprint(entry...))
		if entry[1] == "table" {
			out = append(out, fmt.Sprint(query(fmt.Sprintf("SELECT * FROM %q", entry[0]))))
		}
	}
	return out
}

func TestFreshTestDBMatchesNewDatabase(t *testing.T) {
	contents := func(open func(string) (*sql.DB, error)) ([]string, os.FileMode, []string) {
		dir := t.TempDir()
		path := filepath.Join(dir, "herd.db")
		db, err := open(path)
		must(t, err)
		defer db.Close()
		rows := databaseContents(t, db)
		info, err := os.Stat(path)
		must(t, err)
		files, err := os.ReadDir(dir)
		must(t, err)
		var names []string
		for _, file := range files {
			names = append(names, file.Name())
		}
		return rows, info.Mode(), names
	}
	newRows, newMode, newFiles := contents(openDB)
	copyRows, copyMode, copyFiles := contents(openFreshTestDB)
	if len(newRows) < 100 {
		t.Fatalf("read only %d entries of the new database", len(newRows))
	}
	if !reflect.DeepEqual(newRows, copyRows) {
		t.Errorf("contents differ:\nnew  %v\ncopy %v", newRows, copyRows)
	}
	if newMode != copyMode || !reflect.DeepEqual(newFiles, copyFiles) {
		t.Errorf("files differ: new %v %v, copy %v %v", newMode, newFiles, copyMode, copyFiles)
	}
}
