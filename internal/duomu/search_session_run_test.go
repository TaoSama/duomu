package duomu

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// A demoted hub accepts no new index work, and the work of the next activation
// waits until the last write of the previous one is over.
func TestSearchIndexRunsNeverOverlap(t *testing.T) {
	srv := newSearchPromoteHub(t)
	srv.startActiveRuntime()
	idx := srv.getSessionIndexer()

	writing, release := make(chan struct{}), make(chan struct{})
	oldDone, newBegan := make(chan struct{}), make(chan struct{})
	idx.launch(func(ctx context.Context) {
		close(writing)
		<-ctx.Done()
		<-release // a write that was already under way when the hub stepped down
		close(oldDone)
	})
	<-writing

	idx.stop()
	if idx.launch(func(context.Context) { t.Error("index work ran on a demoted hub") }) {
		t.Fatal("a demoted hub accepted index work")
	}
	srv.triggerSessionSearchRefresh() // a search during the switch, holding the same indexer

	srv.startSessionSearchIndexer()
	srv.startSessionSearchIndexer() // a second activation signal adds nothing
	if !idx.launch(func(context.Context) {
		select {
		case <-oldDone:
		default:
			t.Error("new index work began before the old work ended")
		}
		close(newBegan)
	}) {
		t.Fatal("an active hub refused index work")
	}
	close(release)
	<-newBegan
}

// Searches keep arriving while the hub changes roles. Run with -race.
func TestSearchDuringRoleChanges(t *testing.T) {
	srv := newSearchPromoteHub(t)
	srv.startActiveRuntime()
	writeSearchPromoteSession(t, srv, "33333333-3333-4333-8333-333333333333", "rolechange")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := srv.SearchSessions(context.Background(), sessionSearchRequest{Query: "rolechange", Limit: 5}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for range 15 {
		srv.stopActiveRuntime()
		if srv.getSessionIndexer().indexing.Load() {
			t.Error("indexing goes on after the hub stepped down")
		}
		srv.startActiveRuntime()
	}
	close(stop)
	wg.Wait()
	waitSearchFinds(t, srv, "rolechange")
}

// Promotion does not wait for a backfill that is stuck in a write. The new one
// begins once the old one is over, also when the hub stepped down in between.
func TestPromotionDoesNotWaitForOldBackfill(t *testing.T) {
	srv := newSearchPromoteHub(t)
	sp := srv.currentSuper()
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	dropTrigger := restartFailingBackfill(t, sp, func() { <-release })
	oldDone, _ := sp.searchBackfillChans()
	if _, err := sp.db.Exec(dropTrigger); err != nil { // the new one is able to finish
		t.Fatal(err)
	}

	sp.stopSearchBackfill()
	sp.resumeSearchBackfill()
	calledOff, _ := sp.searchBackfillChans()
	sp.stopSearchBackfill()
	promoted := make(chan struct{})
	go func() {
		defer close(promoted)
		srv.startActiveRuntime()
	}()
	select {
	case <-promoted:
	case <-time.After(10 * time.Second):
		t.Fatal("promotion waits for the old backfill")
	}

	newDone, _ := sp.searchBackfillChans()
	if newDone == oldDone || newDone == calledOff {
		t.Fatal("promotion did not start a backfill of its own")
	}
	// The stop is lifted only when the new backfill begins.
	if !sp.searchStopped() || chanClosed(newDone) || searchBackfillMarkersComplete(sp.db) {
		t.Fatal("the new backfill began while the old one was still writing")
	}
	unblock()
	<-newDone
	if !chanClosed(oldDone) || !chanClosed(calledOff) {
		t.Error("the new backfill finished before an earlier one")
	}
	if sp.searchStopped() || !searchBackfillMarkersComplete(sp.db) {
		t.Error("the new backfill did not finish the index")
	}
}

// Search and the runtime share one deadline when the hub steps down.
func TestDemotionWaitsOnceForSearchAndRuntime(t *testing.T) {
	srv := newSearchPromoteHub(t)
	release := make(chan struct{})
	srv.setHARuntimeFactory(context.Background(), func(context.Context) { <-release })
	srv.startActiveRuntime()
	srv.getSessionIndexer().launch(func(context.Context) { <-release })
	began := time.Now()
	srv.stopActiveRuntime()
	took := time.Since(began)
	close(release)
	if took >= 2*activeRuntimeStopWait {
		t.Errorf("demotion took %s: search and the runtime were waited for one after the other", took)
	}
}

// stuckBackfill makes the search backfill of sp, once it is told to stop, begin a
// write transaction instead and keep it. The returned func lets it commit and end.
func stuckBackfill(t *testing.T, sp *Super) (finish func()) {
	t.Helper()
	release, once := make(chan struct{}), sync.Once{}
	restartFailingBackfill(t, sp, func() {
		select {
		case <-sp.searchStopNotify():
		case <-release:
			return
		}
		tx, err := sp.db.Begin()
		if err != nil {
			t.Errorf("begin the old write: %v", err)
			return
		}
		if _, err := tx.Exec(`INSERT INTO kv (k, v) VALUES ('old-search', '1')`); err != nil {
			t.Errorf("the old write: %v", err)
		}
		<-release
		if _, err := tx.Exec(`INSERT INTO kv (k, v) VALUES ('old-search-late', '1')`); err != nil {
			t.Errorf("the old write after the switch: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("commit the old write: %v", err)
		}
	})
	done, _ := sp.searchBackfillChans()
	finish = func() { once.Do(func() { close(release) }); <-done }
	t.Cleanup(finish)
	return finish
}

func kvValue(t *testing.T, db *sql.DB, key string) string {
	t.Helper()
	var v string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, key).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return v
}

// A switch goes through although the old search backfill cannot be stopped, in
// both directions, and the hub that takes over accepts changes at once. What the
// old backfill still writes stays out of the database that replaced its own.
func TestSwitchLeavesStuckBackfillBehind(t *testing.T) {
	const peerToken = "switch-stuck"
	serve := func(srv *Server) string {
		mux := http.NewServeMux()
		srv.haRoutes(mux)
		ts := httptest.NewServer(srv.haLeaseGate(mux))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	primary := newSearchPromoteHubWith(t, HAOptions{PeerToken: peerToken})
	primaryURL := serve(primary)
	standby := newSearchPromoteHubWith(t, HAOptions{Standby: true, PrimaryURL: primaryURL, PeerToken: peerToken})
	standbyURL := serve(standby)
	primary.startActiveRuntime()
	if _, err := primary.ha.AddWarmStandby(t.Context(), "standby-stuck", standbyURL, peerToken, true, false); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		action string
		next   *Server
	}{{"drill", standby}, {"failback", primary}} {
		old := step.next.currentSuper()
		old.resumeSearchBackfill() // the demoted primary has stopped its own; stand in for one that outlived that
		finish := stuckBackfill(t, old)

		req, err := http.NewRequest(http.MethodPost, primaryURL+"/api/ha/failover", strings.NewReader(`{"action":"`+step.action+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+primary.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s over a stuck backfill = %d %s", step.action, res.StatusCode, body)
		}
		now := step.next.currentSuper()
		if now == old || step.next.ha.Role() != "primary" {
			t.Fatalf("%s did not hand over: role %q", step.action, step.next.ha.Role())
		}
		write := func(key string) {
			t.Helper()
			if _, err := now.db.Exec(`INSERT INTO kv (k, v) VALUES (?, '1')`, key); err != nil {
				t.Fatalf("write after the %s: %v", step.action, err)
			}
		}
		write(step.action + "-before")
		if old.searchBackfillIdle() {
			t.Fatal("the old backfill was not stuck any more")
		}
		finish()
		write(step.action + "-after")

		// Another process sees what a restart of the hub would.
		file := filepath.Join(step.next.home, "herd.db")
		if err := verifySQLiteQuickCheck(t.Context(), file); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(file + "-wal"); err != nil {
			t.Errorf("the old backfill took away the new database's log: %v", err)
		}
		reader, err := sql.Open("sqlite", file)
		if err != nil {
			t.Fatal(err)
		}
		for key, want := range map[string]string{step.action + "-before": "1", step.action + "-after": "1", "old-search": "", "old-search-late": ""} {
			if got := kvValue(t, reader, key); got != want {
				t.Errorf("after the %s, %s = %q, want %q", step.action, key, got, want)
			}
		}
		reader.Close()
	}
	if primary.ha.Role() != "primary" || standby.ha.Role() != "standby" {
		t.Errorf("roles after both switches: %s, %s", primary.ha.Role(), standby.ha.Role())
	}
}

// Index work that is stuck on the old database holds up nothing on the one that
// replaced it: neither the background loop nor what a search starts.
func TestSwitchLeavesStuckIndexWorkBehind(t *testing.T) {
	srv := newSearchPromoteHub(t)
	srv.startActiveRuntime()
	old := srv.getSessionIndexer()
	srv.markSessionSearchDeleted("deleted-before")
	release, working, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	old.launch(func(context.Context) {
		old.mu.Lock() // as a pass does
		defer old.mu.Unlock()
		close(working)
		<-release
		close(ended)
	})
	<-working

	reloadOwnSnapshot(t, srv)
	if srv.getSessionIndexer().launch(func(context.Context) {}) {
		t.Error("a hub that is not active yet took index work")
	}
	srv.startActiveRuntime()
	writeSearchPromoteSession(t, srv, "55555555-5555-4555-8555-555555555555", "pastthestuckone")
	waitSearchFinds(t, srv, "pastthestuckone")
	select {
	case <-ended:
		t.Fatal("the old index work was not stuck any more")
	default:
	}
	if !srv.isSessionSearchDeleted("deleted-before") {
		t.Error("the switch forgot which sessions were deleted")
	}
	now := srv.getSessionIndexer()
	unblock()
	<-old.stop()
	if srv.getSessionIndexer() != now || now.stopped() {
		t.Error("the end of the old work changed the new index")
	}
}

// Runs that are over are not kept: a hub may change roles any number of times.
func TestEndedIndexRunsAreForgotten(t *testing.T) {
	srv := newSearchPromoteHub(t)
	idx := srv.getSessionIndexer()
	collected := make(chan struct{})
	for i := range 3 {
		srv.startSessionSearchIndexer()
		if i == 0 {
			runtime.AddCleanup(idx.run, func(done chan struct{}) { close(done) }, collected)
		}
		<-idx.stop()
	}
	waitFor(t, "the first run to be forgotten", func() bool {
		runtime.GC()
		return chanClosed(collected)
	})
}

// A hub that is active again while its stopped backfill is still finishing a
// write is not shutting down: open pages keep getting the state.
func TestPagesStayLiveWhileOldBackfillEnds(t *testing.T) {
	srv := newSearchPromoteHub(t)
	sp := srv.currentSuper()
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	restartFailingBackfill(t, sp, func() { <-release })
	for range 2 {
		srv.stopActiveRuntime()
		srv.startActiveRuntime()
		if !sp.searchStopped() {
			t.Fatal("the old backfill is over; this shows nothing")
		}
		sp.changed()
		if _, err := srv.sharedSuperJSON(t.Context(), superFrameKey{omitEntries: true}); err != nil {
			t.Fatalf("state for open pages on the active hub: %v", err)
		}
	}
	sp.endLifetime()
	if sp.lifetime().Err() == nil {
		t.Error("shutdown does not reach the pages")
	}
}
