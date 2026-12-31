package duomu

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
	var first *kbStatement
	for range 2 {
		if err := db.QueryRow(query, 7).Scan(&id); err != nil || id != 7 {
			t.Fatal(id, err)
		}
		_, got := kbStatementSnapshot(t, db, query)
		if got == nil || first != nil && got != first {
			t.Fatal("statement not reused")
		}
		first = got
	}
	if _, err := db.Exec("ALTER TABLE kb_sample ADD COLUMN label TEXT DEFAULT 'new'; VACUUM"); err != nil {
		t.Fatal(err)
	}
	var label string
	if err := db.QueryRow(query, 7).Scan(&id, &label); err != nil || label != "new" {
		t.Fatal(label, err)
	}
	if _, got := kbStatementSnapshot(t, db, query); got == nil || got == first {
		t.Fatal("expected fresh statement after ALTER TABLE")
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

func TestKBStatementsPartialIndex(t *testing.T) {
	db := openKBStatementTestDB(t, filepath.Join(t.TempDir(), kbRuntimeDBFile))
	if _, err := db.Exec(`CREATE TABLE kb_o(id INTEGER PRIMARY KEY, k TEXT, s TEXT COLLATE NOCASE, n INT);
 INSERT INTO kb_o(k,s,n) VALUES('B','B',753);
 ALTER TABLE kb_o ADD COLUMN extra TEXT DEFAULT 'q'`); err != nil {
		t.Fatal(err)
	}
	const query = "SELECT extra FROM kb_o WHERE k=?"
	var got string
	if err := db.QueryRow(query, "").Scan(&got); err != sql.ErrNoRows {
		t.Fatal(err)
	}
	if _, err := db.Exec("SELECT 1; create index i2 ON kb_o(n) WHERE k='a'"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(query, "a").Scan(&got); err != sql.ErrNoRows {
		t.Fatal(err)
	}
	if err := db.QueryRow(query, "B").Scan(&got); err != nil || got != "q" {
		t.Fatal(got, err)
	}
}

type kbCountingStmt struct {
	driver.Stmt
	closes int
}

func (s *kbCountingStmt) Close() error { s.closes++; return nil }

func TestKBStatementsRelease(t *testing.T) {
	base, err := registeredSQLiteDriver()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := (kbConnector{base: base, dsn: ":memory:"}).Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c := raw.(*kbConnection)
	idle, busy := new(kbCountingStmt), new(kbCountingStmt)
	c.statements = map[string]*kbStatement{
		"idle": {Stmt: idle, owner: c, query: "idle"},
		"busy": {Stmt: busy, owner: c, query: "busy", busy: true},
	}
	if err := c.evictIdle(); err != nil {
		t.Error(err)
	}
	if idle.closes != 1 || busy.closes != 0 {
		t.Error("eviction", idle.closes, busy.closes)
	}
	c.statements["busy"].busy = false
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if idle.closes != 1 || busy.closes != 1 {
		t.Fatal("connection close", idle.closes, busy.closes)
	}
}

func TestKBStatementsDiscardErrors(t *testing.T) {
	db := openKBStatementTestDB(t, filepath.Join(t.TempDir(), kbRuntimeDBFile))
	const query = "SELECT json(?) AS kb_value UNION ALL SELECT json(?)"
	for _, args := range [][2]string{{"bad", "1"}, {"1", "bad"}} {
		rows, err := db.Query(query, args[0], args[1])
		if args[0] == "bad" {
			if err == nil {
				rows.Close()
				t.Fatal("expected query error")
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			if !rows.Next() || rows.Next() || rows.Err() == nil {
				rows.Close()
				t.Fatal("expected error on second row")
			}
		}
		if _, s := kbStatementSnapshot(t, db, query); s != nil {
			t.Fatal("failed statement retained", args)
		}
	}
}
