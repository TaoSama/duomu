package duomu

import (
	"fmt"
	"testing"
	"time"
)

func TestTopicRecomputeFailureInvalidatesCacheAndRecoversAfterDBRestored(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	prevAt := base.Add(10 * time.Second)
	otherAt := base.Add(10*time.Second + 500*time.Millisecond)
	removedAt := base.Add(11 * time.Second) // 1s newer than prevAt

	sp.mu.Lock()
	prevEntry := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "older", At: prevAt}
	otherEntry := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "z", Text: "middle", At: otherAt}
	removedEntry := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "withdrawn", At: removedAt}
	sp.appendEntryLocked(prevEntry)
	sp.appendEntryLocked(otherEntry)
	sp.appendEntryLocked(removedEntry)
	sp.st.Workers = map[string]*Worker{
		"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "a"},
		"w-z": {Name: "w-z", Status: "working", CreatedAt: base, Topic: "z"},
	}
	sp.mu.Unlock()
	sp.flush()

	// Sanity check before withdrawal: a (11s) sorts ahead of z (10.5s).
	sp.mu.Lock()
	before := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if len(before) != 2 || before[0].Name != "a" || !before[0].LastChatAt.Equal(removedAt) {
		t.Fatalf("before withdrawal = %+v, want a at %v", before, removedAt)
	}

	// Commit Removed=true using the withdrawal path's write function, then inject a SQLite read failure at recompute.
	sp.mu.Lock()
	updated := *removedEntry
	updated.Removed = true
	if err := sp.saveDeliveryStateLocked(nil, nil, nil, &updated); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	_, idx := sp.entryLocked(removedEntry.ID)
	sp.st.Entries[idx] = &updated
	if _, err := sp.db.Exec(`ALTER TABLE entries RENAME TO entries_hidden`); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	recomputeErr := sp.recomputeTopicChatAtLocked("a")
	_, stillCached := sp.topicChatAt["a"]
	pendingRecompute := sp.topicChatRecompute["a"]

	// While DB is still failing, reads must NOT serve stale removedAt and must NOT cache prematurely.
	duringErr := sp.topicViewsLocked(nil)
	_, cachedDuringErr := sp.topicChatAt["a"]
	pendingReadErr := sp.recomputePendingTopicChatAtLocked()
	flushErr := sp.flushLocked()
	pendingAfterFlush := sp.topicChatRecompute["a"]

	// Restore SQLite entries table.
	if _, err := sp.db.Exec(`ALTER TABLE entries_hidden RENAME TO entries`); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	firstRead := sp.topicViewsLocked(nil)
	secondRead := sp.topicViewsLocked(nil)
	pendingAfterRead := sp.topicChatRecompute["a"]
	recoverFlushErr := sp.flushLocked()
	sp.mu.Unlock()

	if recomputeErr == nil {
		t.Fatal("recomputeTopicChatAtLocked swallowed DB query error")
	}
	if stillCached || !pendingRecompute {
		t.Fatalf("recompute failure state: stillCached=%v pendingRecompute=%v, want false/true", stillCached, pendingRecompute)
	}
	if len(duringErr) != 2 || duringErr[0].Name != "z" || duringErr[1].Name != "a" || !duringErr[1].LastChatAt.Equal(prevAt) {
		t.Fatalf("during DB error = %+v, want [z(%v), a(%v)]", duringErr, otherAt, prevAt)
	}
	if cachedDuringErr {
		t.Fatal("topicChatAt repopulated while recompute was still failing")
	}
	if pendingReadErr == nil {
		t.Fatal("recomputePendingTopicChatAtLocked swallowed DB query error")
	}
	if flushErr != nil || !pendingAfterFlush {
		t.Fatalf("flushLocked during derived read failure: err=%v pending=%v, want nil/true", flushErr, pendingAfterFlush)
	}
	if recoverFlushErr != nil || pendingAfterRead {
		t.Fatalf("after recovery: flushErr=%v pendingAfterRead=%v", recoverFlushErr, pendingAfterRead)
	}
	for i, views := range [][]topicView{firstRead, secondRead} {
		if len(views) != 2 || views[0].Name != "z" || views[1].Name != "a" || !views[1].LastChatAt.Equal(prevAt) {
			t.Fatalf("read #%d after recovery = %+v, want [z(%v), a(%v)]", i+1, views, otherAt, prevAt)
		}
	}

	// Restarting from SQLite must load the recomputed prevAt, never the withdrawn removedAt.
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	afterRestart := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	if len(afterRestart) != 2 || afterRestart[0].Name != "z" || afterRestart[1].Name != "a" || !afterRestart[1].LastChatAt.Equal(prevAt) {
		t.Fatalf("after restart = %+v, want [z(%v), a(%v)]", afterRestart, otherAt, prevAt)
	}
}

func TestTopicRecomputeFailureMergesSQLiteHistoryEvenWithEarlierMemoryChat(t *testing.T) {
	for _, recoverVia := range []string{"read", "flush"} {
		t.Run(recoverVia, func(t *testing.T) {
			sp := topicsTestSuper(t)
			base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			memEarlierAt := base.Add(1 * time.Minute)
			dbHistoryAt := base.Add(5 * time.Minute)  // trimmed out of memory window, newer than memEarlierAt
			withdrawnAt := base.Add(10 * time.Minute) // newest, then withdrawn

			sp.mu.Lock()
			sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "trimmed history", At: dbHistoryAt})
			for i := range keepEntries + 5 {
				sp.appendEntryLocked(&Entry{
					ID: sp.st.nextID("e"), Role: "event", Thread: mainThread,
					Text: fmt.Sprintf("filler-%d", i), At: base.Add(time.Duration(20+i) * time.Second),
				})
			}
			// An earlier timestamp still present in memory (e.g. out-of-order/re-tagged) plus the newest message to withdraw.
			sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "earlier in mem", At: memEarlierAt})
			withdrawn := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "withdrawn", At: withdrawnAt}
			sp.appendEntryLocked(withdrawn)
			sp.st.Workers = map[string]*Worker{
				"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "a"},
			}
			sp.mu.Unlock()
			sp.flush()

			sp.mu.Lock()
			updated := *withdrawn
			updated.Removed = true
			if err := sp.saveDeliveryStateLocked(nil, nil, nil, &updated); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			_, idx := sp.entryLocked(withdrawn.ID)
			sp.st.Entries[idx] = &updated

			if _, err := sp.db.Exec(`ALTER TABLE entries RENAME TO entries_hidden`); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			if err := sp.recomputeTopicChatAtLocked("a"); err == nil {
				sp.mu.Unlock()
				t.Fatal("expected recompute error while entries table unavailable")
			}

			// Read while DB broken returns in-memory earlier chat, NOT withdrawnAt, and keeps pending recompute.
			brokenViews := sp.topicViewsLocked(nil)
			if len(brokenViews) != 1 || !brokenViews[0].LastChatAt.Equal(memEarlierAt) {
				sp.mu.Unlock()
				t.Fatalf("during DB failure = %+v, want memEarlierAt %v", brokenViews, memEarlierAt)
			}
			if !sp.topicChatRecompute["a"] {
				sp.mu.Unlock()
				t.Fatal("topicChatRecompute cleared despite DB failure")
			}

			// Restore DB and recover via either read or flush.
			if _, err := sp.db.Exec(`ALTER TABLE entries_hidden RENAME TO entries`); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			if recoverVia == "flush" {
				if err := sp.flushLocked(); err != nil {
					sp.mu.Unlock()
					t.Fatalf("flush recovery failed: %v", err)
				}
			}
			recovered := sp.topicViewsLocked(nil)
			if recoverVia == "read" {
				if err := sp.flushLocked(); err != nil {
					sp.mu.Unlock()
					t.Fatalf("flush after read recovery failed: %v", err)
				}
			}
			stillPending := sp.topicChatRecompute["a"]
			sp.mu.Unlock()

			if stillPending {
				t.Fatal("topicChatRecompute stayed set after recovery")
			}
			if len(recovered) != 1 || !recovered[0].LastChatAt.Equal(dbHistoryAt) {
				t.Fatalf("recovered via %s = %+v, want SQLite history %v (not memEarlierAt %v or withdrawnAt %v)",
					recoverVia, recovered, dbHistoryAt, memEarlierAt, withdrawnAt)
			}

			// Persisted kv must also carry dbHistoryAt.
			restarted, err := openTestSuper(t, sp.s, sp.dir)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.db.Close()
			if !restarted.topicChatAt["a"].Equal(dbHistoryAt) {
				t.Fatalf("restarted topicChatAt[a] = %v, want %v", restarted.topicChatAt["a"], dbHistoryAt)
			}
		})
	}
}

func TestTopicRecomputeFailureWhenNoRemainingChatClearsPersistedCache(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	onlyAt := base.Add(time.Minute)

	sp.mu.Lock()
	only := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "solo", Text: "only msg", At: onlyAt}
	sp.appendEntryLocked(only)
	sp.st.Workers = map[string]*Worker{
		"w-solo": {Name: "w-solo", Status: "working", CreatedAt: base, Topic: "solo"},
	}
	sp.mu.Unlock()
	sp.flush()

	sp.mu.Lock()
	updated := *only
	updated.Removed = true
	if err := sp.saveDeliveryStateLocked(nil, nil, nil, &updated); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	_, idx := sp.entryLocked(only.ID)
	sp.st.Entries[idx] = &updated

	if _, err := sp.db.Exec(`ALTER TABLE entries RENAME TO entries_hidden`); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := sp.recomputeTopicChatAtLocked("solo"); err == nil {
		sp.mu.Unlock()
		t.Fatal("expected recompute error")
	}
	if _, err := sp.db.Exec(`ALTER TABLE entries_hidden RENAME TO entries`); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatalf("flush recovery failed: %v", err)
	}
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	if len(views) != 1 || !views[0].LastChatAt.IsZero() {
		t.Fatalf("views after clearing only chat = %+v, want zero LastChatAt", views)
	}
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	if _, ok := restarted.topicChatAt["solo"]; ok {
		t.Fatalf("restarted topicChatAt still retained withdrawn solo topic: %v", restarted.topicChatAt["solo"])
	}
}

func TestTopicRestartBeforeCacheRecoveryUsesValidHistory(t *testing.T) {
	for _, restoreBeforeRestart := range []bool{true, false} {
		name := "restore-before-restart"
		if !restoreBeforeRestart {
			name = "restore-after-restart"
		}
		t.Run(name, func(t *testing.T) {
			sp := topicsTestSuper(t)
			base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			prevAt := base.Add(10 * time.Second)
			otherAt := base.Add(11 * time.Second)
			removedAt := base.Add(12 * time.Second) // 2s newer than prevAt

			sp.mu.Lock()
			sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "older", At: prevAt})
			sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "z", Text: "middle", At: otherAt})
			removed := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "withdrawn", At: removedAt}
			sp.appendEntryLocked(removed)
			sp.st.Workers = map[string]*Worker{
				"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "a"},
				"w-z": {Name: "w-z", Status: "working", CreatedAt: base, Topic: "z"},
			}
			sp.mu.Unlock()
			sp.flush()

			// Commit Removed=true via the withdrawal write function, then fail recompute before recovery.
			sp.mu.Lock()
			updated := *removed
			updated.Removed = true
			if err := sp.saveDeliveryStateLocked(nil, nil, nil, &updated); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			_, idx := sp.entryLocked(removed.ID)
			sp.st.Entries[idx] = &updated
			if _, err := sp.db.Exec(`ALTER TABLE entries RENAME TO entries_hidden`); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			if err := sp.recomputeTopicChatAtLocked("a"); err == nil {
				sp.mu.Unlock()
				t.Fatal("expected recompute error while entries table unavailable")
			}
			sameProc := sp.topicViewsLocked(nil)
			if len(sameProc) != 2 || sameProc[0].Name != "z" || sameProc[1].Name != "a" || !sameProc[1].LastChatAt.Equal(prevAt) {
				sp.mu.Unlock()
				t.Fatalf("same-process fallback = %+v, want [z(%v), a(%v)]", sameProc, otherAt, prevAt)
			}
			if _, err := sp.db.Exec(`ALTER TABLE entries_hidden RENAME TO entries`); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			sp.mu.Unlock()

			// Do NOT read or flush on old sp; initialize a fresh Super directly from the same DB.
			var restarted *Super
			var err error
			if restoreBeforeRestart {
				restarted, err = openTestSuper(t, sp.s, sp.dir)
				if err != nil {
					t.Fatal(err)
				}
				defer restarted.db.Close()
			} else {
				// Simulate a new Super whose startup loadTopicChatAt still hits a transient entries query error.
				st, err := loadState(sp.db)
				if err != nil {
					t.Fatal(err)
				}
				restarted = &Super{s: sp.s, dir: sp.dir, db: sp.db, st: st}
				if _, err := restarted.db.Exec(`ALTER TABLE entries RENAME TO entries_hidden`); err != nil {
					t.Fatal(err)
				}
				if err := restarted.loadTopicChatAt(); err != nil {
					t.Fatalf("loadTopicChatAt should survive transient entries read error: %v", err)
				}
				if _, err := restarted.db.Exec(`ALTER TABLE entries_hidden RENAME TO entries`); err != nil {
					t.Fatal(err)
				}
			}

			restarted.mu.Lock()
			views := restarted.topicViewsLocked(nil)
			flushErr := restarted.flushLocked()
			pendingLeft := len(restarted.topicChatRecompute)
			restarted.mu.Unlock()
			if flushErr != nil || pendingLeft != 0 {
				t.Fatalf("after restart recovery: flushErr=%v pendingLeft=%d", flushErr, pendingLeft)
			}
			if len(views) != 2 || views[0].Name != "z" || views[1].Name != "a" || !views[1].LastChatAt.Equal(prevAt) {
				t.Fatalf("restarted views = %+v, want [z(%v), a(%v)] (never withdrawn %v)", views, otherAt, prevAt, removedAt)
			}
		})
	}
}
