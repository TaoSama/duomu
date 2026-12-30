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

// waitSearchBackfillEnd stops the search work of sp and returns once none of it
// can touch the database any more. stopSearchBackfill by itself only tells the
// backfill to stop.
func waitSearchBackfillEnd(t testing.TB, sp *Super) {
	t.Helper()
	sp.stopSearchBackfill()
	if !searchBackfillEnded(sp) {
		t.Error("the search backfill is still running after it was stopped")
	}
}

// searchBackfillEnded waits for the search backfill of sp to end, which it does
// on its own unless it was told to stop. False means it did not within 10 seconds.
func searchBackfillEnded(sp *Super) bool {
	if sp.searchBackfillDone == nil {
		return true
	}
	select {
	case <-sp.searchBackfillDone:
		return true
	case <-time.After(10 * time.Second):
		return false
	}
}
