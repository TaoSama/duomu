package duomu

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func openKBStatementTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := openKBRuntimeDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func kbStatementSnapshot(t *testing.T, db *sql.DB, query string) (int, *kbStatement) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var count int
	var stmt *kbStatement
	err = conn.Raw(func(raw any) error {
		c := raw.(*kbConnection)
		count = len(c.statements)
		stmt = c.statements[query]
		for _, s := range c.statements {
			if s.busy {
				return fmt.Errorf("cursor still busy: %s", s.query)
			}
		}
		return nil
	})
	if closeErr := conn.Close(); closeErr != nil {
		t.Error(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	return count, stmt
}

func TestKBStatementsReopenAndMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), kbRuntimeDBFile)
	db := openKBStatementTestDB(t, path)
	const query = "SELECT * FROM kb_sample WHERE id=?"
	if _, err := db.Exec("CREATE TABLE kb_sample(id INTEGER); INSERT INTO kb_sample VALUES(7)"); err != nil {
		t.Fatal(err)
	}
	var id int
	for range 2 {
		if err := db.QueryRow(query, 7).Scan(&id); err != nil || id != 7 {
			t.Fatal(id, err)
		}
	}
	_, first := kbStatementSnapshot(t, db, query)
	if first == nil {
		t.Fatal("query was not cached")
	}
	if _, err := db.Exec("ALTER TABLE kb_sample ADD COLUMN label TEXT DEFAULT 'new'; VACUUM"); err != nil {
		t.Fatal(err)
	}
	var label string
	if err := db.QueryRow(query, 7).Scan(&id, &label); err != nil || label != "new" {
		t.Fatal(label, err)
	}
	if _, got := kbStatementSnapshot(t, db, query); got != first {
		t.Fatal("statement not reused")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if first.owner.statements != nil {
		t.Fatal("closed connection retained statements")
	}
	db = openKBStatementTestDB(t, path)
	if err := db.QueryRow(query, 7).Scan(&id, &label); err != nil || label != "new" {
		t.Fatal(label, err)
	}
	if _, got := kbStatementSnapshot(t, db, query); got == nil || got == first {
		t.Fatal("expected a new statement")
	}
}

func TestKBStatementsNestedRollback(t *testing.T) {
	db := openKBStatementTestDB(t, filepath.Join(t.TempDir(), kbRuntimeDBFile))
	const query = "SELECT id FROM kb_sample WHERE id>=? ORDER BY id"
	if _, err := db.Exec("CREATE TABLE kb_sample(id INTEGER); INSERT INTO kb_sample VALUES(1)"); err != nil {
		t.Fatal(err)
	}
	var id int
	if err := db.QueryRow(query, 1).Scan(&id); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			t.Error(err)
		}
	})
	if _, err := tx.Exec("INSERT INTO kb_sample VALUES(2)"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(query, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil || len(types) != 1 || types[0].DatabaseTypeName() != "INTEGER" {
		t.Fatal(types, err)
	}
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	if err := tx.QueryRow(query, 2).Scan(&id); err != nil || id != 2 {
		t.Fatal(id, err)
	}
	if !rows.Next() {
		t.Fatal("lost outer cursor", rows.Err())
	}
	if err := rows.Scan(&id); err != nil || id != 2 {
		t.Fatal(id, err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(query, 2).Scan(&id); err != sql.ErrNoRows {
		t.Fatalf("rollback: %v", err)
	}
}

func TestKBStatementsCapacity(t *testing.T) {
	db := openKBStatementTestDB(t, filepath.Join(t.TempDir(), kbRuntimeDBFile))
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			t.Error(err)
		}
	})
	query := func(i int) string { return fmt.Sprintf("SELECT %d AS kb_value", i) }
	var cursors []*sql.Rows
	for i := range kbStatementLimit + 1 {
		rows, err := tx.Query(query(i))
		if err != nil {
			t.Fatal(err)
		}
		cursors = append(cursors, rows)
	}
	for i, rows := range cursors {
		var got int
		if !rows.Next() {
			t.Fatal(rows.Err())
		}
		if err := rows.Scan(&got); err != nil || got != i {
			t.Fatal(got, err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, s := kbStatementSnapshot(t, db, query(kbStatementLimit)); n != kbStatementLimit || s != nil {
		t.Fatalf("all busy: count=%d cached=%t", n, s != nil)
	}
	var got int
	if err := db.QueryRow(query(kbStatementLimit)).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if n, s := kbStatementSnapshot(t, db, query(kbStatementLimit)); n != kbStatementLimit || s == nil {
		t.Fatalf("idle eviction: count=%d cached=%t", n, s != nil)
	}
}

func TestKBStatementsConcurrentCancel(t *testing.T) {
	db := openKBStatementTestDB(t, filepath.Join(t.TempDir(), kbRuntimeDBFile))
	const query = "SELECT ? AS kb_value"
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			for j := range 30 {
				ctx, cancel := context.WithCancel(t.Context())
				rows, err := tx.QueryContext(ctx, query, i)
				if err != nil {
					cancel()
					t.Error(err)
					return
				}
				if j%2 == 0 {
					cancel()
				} else {
					var got int
					if !rows.Next() {
						t.Error(rows.Err())
					} else if err := rows.Scan(&got); err != nil || got != i {
						t.Error(got, err)
					}
				}
				if err := rows.Close(); err != nil {
					t.Error(err)
				}
				cancel()
			}
		})
	}
	wg.Wait()
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	kbStatementSnapshot(t, db, query)
}
