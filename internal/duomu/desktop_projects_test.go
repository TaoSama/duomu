package duomu

import (
	"database/sql"
	"testing"
	"time"
)

func TestCodexAppRowsProjectDir(t *testing.T) {
	for _, tc := range []struct {
		name, cwd, projectID, want string
		projectCol, rootsTable     bool
	}{
		{"moved to primary root", "/work/second-old", "p", "/work/primary", true, true},
		{"under secondary root", "/work/second/subdir/", "p", "", true, true},
		{"equal to secondary root", "/work/second", "p", "", true, true},
		{"without project tables", "/work/original", "p", "", true, false},
		{"without project column", "/work/original", "", "", false, true},
		{"legacy schema", "/work/original", "", "", false, false},
		{"unassigned", "/work/original", "", "", true, true},
		{"project without roots", "/work/original", "empty", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, add := codexStateFixture(t)
			add("thread", "A Codex task", time.Now())
			s := &Server{home: home}
			db, err := sql.Open("sqlite", s.codexStateDB())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE threads SET cwd = ?", tc.cwd)
			if tc.projectCol {
				exec("ALTER TABLE threads ADD COLUMN project_id TEXT")
				if tc.projectID != "" {
					exec("UPDATE threads SET project_id = ?", tc.projectID)
				}
			}
			if tc.rootsTable {
				exec("CREATE TABLE projects (id TEXT PRIMARY KEY)")
				exec("INSERT INTO projects VALUES ('p'), ('empty'), ('other')")
				exec(`CREATE TABLE project_roots (project_id TEXT REFERENCES projects(id), position INTEGER, path TEXT,
					PRIMARY KEY (project_id, position))`)
				exec(`INSERT INTO project_roots VALUES ('p', 4, '/work/second'), ('p', 2, '/work/primary'),
					('other', 0, '/work/other')`)
			}
			rows := s.codexAppRows()
			if len(rows) != 1 || rows[0].projectDir != tc.want || rows[0].cwd != tc.cwd {
				t.Fatalf("rows = %+v, want one row with projectDir %q and cwd %q", rows, tc.want, tc.cwd)
			}
		})
	}
}
