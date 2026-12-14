package collie

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// A pane opened after Collie first saw its computer is fresh until it is seen
// running or done, or a message to it goes through; panes already there at
// that first look never are. Each answer survives a hub restart.
func TestSeenFreshPaneLifecycle(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	newSP := func() *seenPanes {
		sp := &seenPanes{now: func() time.Time { return now }}
		sp.attachDB(db)
		return sp
	}
	sp := newSP()
	idle := seenRound{HasAgent: true}
	sp.observe("old", "idle", idle)
	sp.finishSync(map[string]bool{"old": true}, map[string]bool{"": true}, map[string]bool{"": true})
	if sp.fresh("old", "idle", false) {
		t.Fatal("a pane there at the first look is not fresh")
	}

	for _, pane := range []string{"typed", "ran", "finished", "context", "launched"} {
		if pane == "launched" {
			sp.RecordStart(pane, now) // Collie's own launch, before herdr lists it
		} else {
			sp.observe(pane, "idle", idle)
		}
		if !sp.fresh(pane, "idle", false) {
			t.Fatalf("%s: a new idle pane is fresh", pane)
		}
		if !sp.fresh(pane, "blocked", false) {
			t.Fatalf("%s: a folder-trust question does not use it", pane)
		}
	}
	sp.markUsed("typed")
	if sp.fresh("typed", "idle", false) {
		t.Fatal("a message sent to it uses it before its status catches up")
	}
	if sp.fresh("ran", "working", false) || sp.fresh("ran", "idle", false) {
		t.Fatal("once seen working it stays used")
	}
	sp.observe("finished", "done", seenRound{HasAgent: true, CompletionSeq: 1})
	sp.mark("finished")
	if sp.fresh("finished", "idle", false) {
		t.Fatal("a finished round uses it even after it was looked at")
	}
	if sp.fresh("context", "idle", true) || sp.fresh("context", "idle", false) {
		t.Fatal("context in use means a turn happened")
	}

	now = now.Add(time.Minute)
	sp = newSP()
	for pane, want := range map[string]bool{"old": false, "typed": false, "ran": false, "finished": false, "context": false, "launched": true} {
		if got := sp.fresh(pane, "idle", false); got != want {
			t.Fatalf("after restart %s fresh = %v, want %v", pane, got, want)
		}
	}
}

// Rows written before used_at existed come back used, never fresh.
func TestMigratePaneSeenMarksExistingRowsUsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "herd.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE pane_seen (pane TEXT PRIMARY KEY, session TEXT NOT NULL DEFAULT '', completion_seq INTEGER NOT NULL DEFAULT 0, done INTEGER NOT NULL DEFAULT 0, done_since INTEGER NOT NULL DEFAULT 0, seen INTEGER NOT NULL DEFAULT 0, seen_at INTEGER NOT NULL DEFAULT 0, first_seen_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0);
		INSERT INTO pane_seen(pane, first_seen_at) VALUES ('w1:p1', 5)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sp := &seenPanes{}
	sp.attachDB(db)
	if sp.fresh("w1:p1", "idle", false) {
		t.Fatal("a pane recorded before the migration is not fresh")
	}
}

// A submit that went through marks the pane used on the hub; a failed one does not.
func TestUsedOnSubmitMarksOnlyDelivered(t *testing.T) {
	s := &Server{}
	s.seen.finishSync(map[string]bool{}, map[string]bool{"remote": true}, map[string]bool{"remote": true})
	for _, tc := range []struct {
		pane string
		code int
	}{{"ok@remote", http.StatusOK}, {"refused@remote", http.StatusConflict}} {
		s.seen.observe(tc.pane, "idle", seenRound{HasAgent: true})
		mux := http.NewServeMux()
		mux.Handle(paneSubmitRoute, s.usedOnSubmit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
		})))
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/panes/"+tc.pane+"/submit", nil))
		if got, want := s.seen.fresh(tc.pane, "idle", false), tc.code != http.StatusOK; got != want {
			t.Fatalf("%s after %d: fresh = %v, want %v", tc.pane, tc.code, got, want)
		}
	}
}
