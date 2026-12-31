package duomu

import (
	"testing"
	"time"
)

// openTestSuper opens a Super on dir the way the hub does. The real
// constructor starts the search backfill, and the test may go on to start more
// background work. All of it writes under dir, so it has to end before TempDir
// removes dir; closing the database alone does not wait for any of it.
func openTestSuper(t testing.TB, s *Server, dir string) (*Super, error) {
	t.Helper()
	sp, err := newSuper(s, dir)
	if err != nil {
		return nil, err
	}
	// The hub gives the lists of a tick 150 ms and leaves a late answer to the next
	// tick. A test reads the result of one tick, so on a busy computer it has to
	// wait for them. Tests about slow lists set this back to 0.
	sp.tickAgentPolls.wait = tickListWait
	db := sp.db // a test may take sp.db away
	t.Cleanup(func() {
		sp.routerFilesWG.Wait()
		stopRouterDeletionWatch(sp.routerDir())
		waitSearchBackfillEnd(t, sp)
		db.Close()
	})
	t.Cleanup(func() { waitRouterLaunch(t, sp) }) // first, and its failure does not skip the rest
	return sp, nil
}

// addWorker files w under the lock: from the moment openTestSuper returns, the
// search backfill may be reading the workers.
func addWorker(sp *Super, w *Worker) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Workers[w.Name] = w
}

// waitSearchBackfillEnd stops the search work of sp, and of the server it
// belongs to, and returns once none of it can touch the database any more.
func waitSearchBackfillEnd(t testing.TB, sp *Super) {
	t.Helper()
	if sp.s != nil {
		sp.s.stopSessionSearchIndexer()
	}
	sp.stopSearchBackfill()
	if !searchBackfillEnded(sp) {
		t.Error("the search backfill is still running after it was stopped")
	}
}

// searchBackfillEnded waits for the search backfill of sp to end, which it does
// on its own unless it was told to stop. False means it did not within 10 seconds.
func searchBackfillEnded(sp *Super) bool {
	return waitWithTimeout(10*time.Second, sp.waitSearchBackfill)
}
