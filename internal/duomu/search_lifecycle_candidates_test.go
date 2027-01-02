package duomu

import (
	"context"
	"testing"
	"time"
)

func TestLifecycleSearchReleasesSQLiteBeforeWorkerLookup(t *testing.T) {
	s := lifecycleFixture(t)
	entry, _ := codexDeleteFixture(t, s.codexHome(), "sessions/2026/12/02", "")
	entry.Ended.Ended = time.Now()
	db := s.currentSuper().db
	if err := writeStopped(t.Context(), db, &entry.Ended); err != nil {
		t.Fatal(err)
	}

	// Queue the indexer's SELECT first. While holding Super.mu, request the
	// same connection as a foreground Hub reader would.
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []sessionIndexCandidate, 1)
	func() {
		s.currentSuper().mu.Lock()
		defer s.currentSuper().mu.Unlock()
		defer conn.Close()
		before := db.Stats().WaitCount
		go func() {
			var candidates []sessionIndexCandidate
			s.addLifecycleSearchCandidates(t.Context(), s.currentSuper(), func(c sessionIndexCandidate, _ int) {
				candidates = append(candidates, c)
			})
			done <- candidates
		}()
		waitForSQLiteWaiter(t, db, before)
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			t.Errorf("SQLite unavailable during worker lookup: %v", err)
		}
	}()
	select {
	case got := <-done:
		if len(got) != 1 || got[0].SessionID != entry.Session {
			t.Fatalf("unexpected candidates: %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lifecycle search did not finish")
	}
}
