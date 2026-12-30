package duomu

import "testing"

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
		waitRouterLaunch(t, sp)
		sp.routerFilesWG.Wait()
		stopRouterDeletionWatch(sp.routerDir())
		waitSearchBackfillEnd(sp)
		db.Close()
	})
	return sp, nil
}

// waitSearchBackfillEnd stops the search work of sp and returns once none of it
// can touch the database any more. stopSearchBackfill by itself only tells the
// backfill to stop.
func waitSearchBackfillEnd(sp *Super) {
	sp.stopSearchBackfill()
	if sp.searchBackfillDone != nil {
		<-sp.searchBackfillDone
	}
}
