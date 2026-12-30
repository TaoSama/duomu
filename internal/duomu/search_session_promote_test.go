package duomu

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newSearchPromoteHub(t *testing.T) *Server {
	t.Helper()
	return newSearchPromoteHubWith(t, HAOptions{PeerToken: "peer"})
}

func newSearchPromoteHubWith(t *testing.T, opts HAOptions) *Server {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "claude-home"))
	srv := &Server{herdr: newHerdr("", "hub", dir), token: "tok", dataDir: dir, home: dir}
	sp, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.setSuper(sp)
	srv.auths = newAuth(sp.db, "tok")
	srv.ha = newHAManager(srv, sp.db, dir, opts)
	srv.setHARuntimeFactory(context.Background(), func(ctx context.Context) { srv.currentSuper().Run(ctx) })
	t.Cleanup(func() {
		srv.stopActiveRuntime()
		last := srv.currentSuper() // a snapshot may have replaced the one opened above
		waitSearchBackfillEnd(t, last)
		last.releaseHubLiveLock()
		last.db.Close()
		stopRouterDeletionWatch(last.routerDir())
	})
	return srv
}

func writeSearchPromoteSession(t *testing.T, srv *Server, id, text string) {
	t.Helper()
	dir := filepath.Join(srv.home, "claude-home", "projects", "promote-proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"user","sessionId":%q,"cwd":"/projects/promote","timestamp":%q,"message":{"content":%q}}`,
		id, time.Now().UTC().Format(time.RFC3339), text)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitSearchFinds(t *testing.T, srv *Server, word string) {
	t.Helper()
	waitFor(t, "search to find "+word, func() bool {
		res, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: word, Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Results) > 0
	})
}

// A hub that stepped down and became active again keeps indexing new messages,
// both on the Super it had and on one reloaded from the other hub's snapshot.
func TestSearchFindsMessagesWrittenAfterPromotion(t *testing.T) {
	for _, reload := range []bool{false, true} {
		t.Run(fmt.Sprintf("snapshot=%v", reload), func(t *testing.T) {
			srv := newSearchPromoteHub(t)
			srv.startActiveRuntime()
			srv.startSessionSearchIndexer()
			writeSearchPromoteSession(t, srv, "11111111-1111-4111-8111-111111111111", "beforestepdown")
			waitSearchFinds(t, srv, "beforestepdown")

			srv.stopActiveRuntime()
			if reload {
				path, _, sha, cleanup, err := srv.ha.buildConsistentDBSnapshotFile(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				if err := srv.reloadFromHASnapshotWithSHA(path, sha); err != nil {
					t.Fatal(err)
				}
			}
			srv.startActiveRuntime()

			writeSearchPromoteSession(t, srv, "22222222-2222-4222-8222-222222222222", "afterpromotion")
			waitSearchFinds(t, srv, "afterpromotion")
			if srv.currentSuper().searchStopped() {
				t.Error("the active hub's own search work is still marked as stopped")
			}
		})
	}
}

// restartFailingBackfill starts the search backfill of sp over, unable to finish
// while the returned trigger is in place. held runs inside its first attempt.
func restartFailingBackfill(t *testing.T, sp *Super, held func()) (dropTrigger string) {
	t.Helper()
	<-sp.searchBackfillDone
	for _, q := range []string{
		`DELETE FROM kv WHERE k='` + searchBackfillMarker + `'`,
		`CREATE TRIGGER hold_backfill BEFORE INSERT ON kv WHEN NEW.k='` + searchBackfillMarker + `'
			BEGIN SELECT RAISE(ABORT, 'held by test'); END`,
	} {
		if _, err := sp.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	entered := make(chan struct{})
	var once sync.Once
	sp.searchBackfillRetryBase = time.Millisecond
	sp.searchBackfillRetryHook = func(int, error) {
		once.Do(func() { close(entered); held() })
	}
	sp.searchBackfillOnce = sync.Once{}
	sp.startSearchBackfill()
	<-entered
	return `DROP TRIGGER hold_backfill`
}

// A standby never ran its Super's loops, but opening it started the search
// backfill. Installing a snapshot ends that backfill before it closes the
// database under it.
func TestSnapshotReloadEndsOldSearchBackfill(t *testing.T) {
	srv := newSearchPromoteHub(t)
	old := srv.currentSuper()
	<-old.searchBackfillDone
	path, _, sha, cleanup, err := srv.ha.buildConsistentDBSnapshotFile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	reloaded := make(chan struct{})
	dbAtStop := make(chan error, 1)
	t.Cleanup(old.stopSearchBackfill)
	restartFailingBackfill(t, old, func() {
		select {
		case <-old.searchStopNotify():
		case <-reloaded:
		}
		dbAtStop <- old.db.Ping()
	})

	err = srv.reloadFromHASnapshotWithSHA(path, sha)
	close(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-dbAtStop; err != nil {
		t.Errorf("the database was closed under a running backfill: %v", err)
	}
	select {
	case <-old.searchBackfillDone:
	default:
		t.Error("the old backfill is still running after the reload")
	}
}
