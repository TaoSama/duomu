package duomu

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// kbSchemaDepthLimit leaves room below the 100 levels of the parser in SQLite
// before 3.46. Every open parenthesis costs it more than one.
const kbSchemaDepthLimit = 12

// Tools that back up or inspect the database use whatever SQLite the system
// has. A definition it cannot parse makes every statement fail, SELECT 1 too.
func TestKBSchemaOpensInOlderSQLite(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	rows, err := sp.db.Query("SELECT type,name,COALESCE(sql,'') FROM sqlite_master WHERE type IN ('view','trigger','index')")
	defs, err := kbCollectRows(rows, err, func(r *sql.Rows) (o kbSchemaObject, err error) { return o, r.Scan(&o.kind, &o.name, &o.sql) })
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		depth, deepest := 0, 0
		for _, c := range d.sql {
			switch c {
			case '(':
				depth++
				deepest = max(deepest, depth)
			case ')':
				depth--
			}
		}
		if deepest > kbSchemaDepthLimit || strings.HasPrefix(d.name, "kb_open_") {
			t.Errorf("%s %s nests %d levels deep", d.kind, d.name, deepest)
		}
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	path := filepath.Join(t.TempDir(), "kb.sqlite")
	if _, err := sp.db.Exec("VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	const read = `import sqlite3,sys
c=sqlite3.connect("file:"+sys.argv[1]+"?mode=ro",uri=True)
d=sqlite3.connect(sys.argv[1]+".copy")
c.backup(d)
print(sqlite3.sqlite_version,c.execute("select count(*) from kb_past_merges_live").fetchone()[0],d.execute("pragma quick_check").fetchone()[0])`
	out, err := exec.Command(python, "-I", "-c", read, path).CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), " 0 ok") {
		t.Errorf("backup through Python: %v %s", err, out)
	}
	t.Logf("%s", out)
}

// Several processes open the database at once after an update. None may fail,
// and once the schema is in place opening it writes nothing.
func TestKBPastMergesOpenedAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), kbRuntimeDBFile)
	db, err := openKBRuntimeDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for round := range 3 {
		if _, err := db.Exec("DROP TRIGGER kb_past_merges_insert; DROP VIEW kb_past_merges_live; DROP VIEW IF EXISTS kb_open_evidence; CREATE VIEW kb_open_evidence AS SELECT 1"); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				other, err := openKBRuntimeDB(path)
				if err != nil {
					t.Errorf("round %d, process %d: %v", round, i, err)
					return
				}
				if err := other.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		outdated, err := kbOutdatedObjects(context.Background(), db, kbPastMergesSchema())
		if err != nil || len(outdated) > 0 {
			t.Fatalf("still outdated: %v %v", outdated, err)
		}
	}
	// Another connection holding the write lock would block any write.
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(50)", path))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if err := ensureKBPastMerges(other, &kbStore{}); err != nil {
		t.Errorf("nothing to do, but: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}
