package duomu

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestMaintenanceTimerReEnableSurvivesPrune covers the P0 crash window: a
// one-shot timer that matched the stale scan is re-enabled before the delete
// batch runs. Maintenance must observe the live object and keep the row.
func TestMaintenanceTimerReEnableSurvivesPrune(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	old := now.Add(-45 * 24 * time.Hour)
	tm := &Timer{
		ID: "tm-revive", Spec: "in 15m", Thread: mainThread, Text: "revive me",
		NextRun: old, LastRun: &old, Enabled: false,
	}
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, tm)
	sp.changed()
	sp.mu.Unlock()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}

	// Simulate the user re-enabling/rescheduling the timer while maintenance
	// is about to run. The live object is now active; no stale disk snapshot
	// may override that decision.
	newRun := now.Add(time.Hour)
	sp.mu.Lock()
	tm.Enabled = true
	tm.NextRun = newRun
	sp.changed()
	if err := writeTimerRow(sp.db, tm); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	delTrigs, delTimers, err := sp.pruneMaintenanceData(now, defaultDBMaintenanceOpts())
	if err != nil {
		t.Fatalf("pruneMaintenanceData: %v", err)
	}
	if len(delTimers) != 0 {
		t.Fatalf("re-enabled timer was deleted: %v", delTimers)
	}
	if len(delTrigs) != 0 {
		t.Fatalf("no triggers were seeded, got %v", delTrigs)
	}

	var n int
	if err := sp.db.QueryRow(`SELECT count(*) FROM timers WHERE id='tm-revive'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("re-enabled timer row missing after prune")
	}

	// Reload from disk like a cold restart: the timer must still be present.
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, x := range reloaded.Timers {
		if x.ID == "tm-revive" {
			found = true
			if !x.Enabled || !x.NextRun.Equal(newRun) {
				t.Fatalf("restored timer lost its new state: %+v", x)
			}
		}
	}
	if !found {
		t.Fatal("re-enabled timer permanently lost across reload")
	}
}

// TestMaintenancePruneFlushCannotResurrectRows covers P1-1: flushes that run
// during and after pruning must never UPSERT deleted rows back into SQLite.
func TestMaintenancePruneFlushCannotResurrectRows(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	old20d := now.Add(-20 * 24 * time.Hour)

	old45d := now.Add(-45 * 24 * time.Hour)
	sp.mu.Lock()
	for i := 0; i < 1200; i++ {
		id := fmt.Sprintf("t-old-%04d", i)
		at := old20d.Add(-time.Duration(i) * time.Minute)
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{
			ID: id, At: at, Status: "delivered", Source: "worker",
			Thread: mainThread, Text: "old",
		})
	}
	// Timers need to be idle beyond the 30-day retention window, so use 45 days.
	for i := 0; i < 12; i++ {
		lr := old45d
		sp.st.Timers = append(sp.st.Timers, &Timer{
			ID: fmt.Sprintf("tm-old-%02d", i), Spec: "at 2026-10-20 09:00",
			Thread: mainThread, Text: "old", NextRun: lr, LastRun: &lr, Enabled: false,
		})
	}
	// A queued trigger must always be preserved.
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "queued-1", At: old20d, Status: "queued", Thread: mainThread})
	sp.changed()
	sp.mu.Unlock()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}

	// Concurrent dirty flushes race with prune for sp.mu; each marks state dirty
	// and saves through the normal lock-taking entry point.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					sp.mu.Lock()
					sp.dirty = true
					sp.mu.Unlock()
					sp.flush()
				}
			}
		}()
	}

	delTrigs, delTimers, err := sp.pruneMaintenanceData(now, defaultDBMaintenanceOpts())
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(delTrigs) != 1200 {
		t.Fatalf("deleted triggers = %d, want 1200", len(delTrigs))
	}
	if len(delTimers) != 12 {
		t.Fatalf("deleted timers = %d, want 12", len(delTimers))
	}

	// One more flush after prune: the working set no longer holds the rows, so
	// nothing must be resurrected.
	sp.mu.Lock()
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	var trigRows, timerRows, queuedRows int
	sp.db.QueryRow(`SELECT count(*) FROM triggers`).Scan(&trigRows)
	sp.db.QueryRow(`SELECT count(*) FROM timers`).Scan(&timerRows)
	sp.db.QueryRow(`SELECT count(*) FROM triggers WHERE status='queued'`).Scan(&queuedRows)
	if trigRows != 1 || queuedRows != 1 {
		t.Fatalf("triggers resurrected: total=%d queued=%d, want 1/1", trigRows, queuedRows)
	}
	if timerRows != 0 {
		t.Fatalf("timers resurrected: %d rows remain", timerRows)
	}

	// The in-memory working set agrees with the database.
	sp.mu.Lock()
	memTrigs := len(sp.st.Triggers)
	memTimers := len(sp.st.Timers)
	sp.mu.Unlock()
	if memTrigs != 1 || memTimers != 0 {
		t.Fatalf("memory/DB mismatch: triggers=%d timers=%d", memTrigs, memTimers)
	}

	// Cold restart still sees the pruned result.
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Triggers) != 1 || reloaded.Triggers[0].ID != "queued-1" {
		t.Fatalf("reloaded triggers = %+v, want only queued-1", reloaded.Triggers)
	}
	if len(reloaded.Timers) != 0 {
		t.Fatalf("reloaded timers = %d, want 0", len(reloaded.Timers))
	}
}

// TestMaintenanceUnknownTimerFailsSafe proves the pruner never deletes a row
// it cannot correlate with a live in-memory timer.
func TestMaintenanceUnknownTimerFailsSafe(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	old := now.Add(-45 * 24 * time.Hour)
	orphan := &Timer{ID: "orphan", Spec: "in 5m", Thread: mainThread, NextRun: old, LastRun: &old, Enabled: false}
	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, orphan)
	sp.changed()
	sp.mu.Unlock()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}

	// Drop it from memory only; the disk row now has no live counterpart.
	sp.mu.Lock()
	sp.st.Timers = sp.st.Timers[:0]
	sp.mu.Unlock()

	if _, delTimers, err := sp.pruneMaintenanceData(now, defaultDBMaintenanceOpts()); err != nil {
		t.Fatal(err)
	} else if len(delTimers) != 0 {
		t.Fatalf("pruner deleted a timer with no live object: %v", delTimers)
	}
	var n int
	sp.db.QueryRow(`SELECT count(*) FROM timers WHERE id='orphan'`).Scan(&n)
	if n != 1 {
		t.Fatal("fail-safe guard did not protect the uncorrelated timer row")
	}
}

// TestNormalizeDBMaintenanceOpts guards against a partially populated opts
// (e.g. only AllowFullVacuum set) reaching the prune batch loops with a zero
// BatchSize, which would make the timer batching loop spin forever.
func TestNormalizeDBMaintenanceOpts(t *testing.T) {
	got := normalizeDBMaintenanceOpts(dbMaintenanceOpts{AllowFullVacuum: false})
	if got.BatchSize != dbMaintDeleteBatchSize {
		t.Fatalf("BatchSize = %d, want default %d", got.BatchSize, dbMaintDeleteBatchSize)
	}
	if got.TriggerRetention != dbMaintTriggerRetention {
		t.Fatalf("TriggerRetention = %s, want %s", got.TriggerRetention, dbMaintTriggerRetention)
	}
	if got.DisabledTimerRetention != dbMaintDisabledTimerRetention {
		t.Fatalf("DisabledTimerRetention = %s, want %s", got.DisabledTimerRetention, dbMaintDisabledTimerRetention)
	}
	if got.IncrementalPages != dbMaintIncrementalPages || got.IncrementalMaxPasses != dbMaintIncrementalMaxPasses {
		t.Fatalf("incremental fields not defaulted: pages=%d passes=%d", got.IncrementalPages, got.IncrementalMaxPasses)
	}
	if got.AllowFullVacuum {
		t.Fatal("explicit AllowFullVacuum=false must be preserved")
	}

	// Explicit positive values must survive normalization.
	custom := normalizeDBMaintenanceOpts(dbMaintenanceOpts{BatchSize: 7, TriggerRetention: time.Hour, AllowFullVacuum: true})
	if custom.BatchSize != 7 || custom.TriggerRetention != time.Hour || !custom.AllowFullVacuum {
		t.Fatalf("explicit opts overwritten: %+v", custom)
	}
}

// TestMaintenancePruneReleasesStateLockBetweenBatches locks the contract that
// pruning holds sp.mu only for one batch at a time, never across the whole
// cleanup. The assertion is fully deterministic: after every batch the prune
// loop invokes pruneBatchHook while holding no lock, and the hook takes
// sp.mu through the non-blocking TryLock. Ten batches must admit exactly ten
// acquisitions with no goroutines or wall-clock assumptions; a whole-function
// hold would fail every TryLock instead of blocking the test.
func TestMaintenancePruneReleasesStateLockBetweenBatches(t *testing.T) {
	const (
		batchSize = 100
		seed      = 1000 // 10 batches
	)
	batches := seed / batchSize

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	old20d := now.Add(-20 * 24 * time.Hour)
	sp.mu.Lock()
	for i := 0; i < seed; i++ {
		id := fmt.Sprintf("t-lock-%04d", i)
		at := old20d.Add(-time.Duration(i) * time.Minute)
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{
			ID: id, At: at, Status: "delivered", Source: "worker",
			Thread: mainThread, Text: "old",
		})
	}
	sp.changed()
	sp.mu.Unlock()
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}

	var acquisitions int64
	sp.pruneBatchHook = func() {
		if sp.mu.TryLock() {
			acquisitions++
			sp.mu.Unlock()
		}
	}

	opts := normalizeDBMaintenanceOpts(dbMaintenanceOpts{BatchSize: batchSize, AllowFullVacuum: false})
	delTrigs, _, err := sp.pruneMaintenanceData(now, opts)
	if err != nil {
		t.Fatalf("prune failed: %v", err)
	}
	if len(delTrigs) != seed {
		t.Fatalf("deleted = %d, want %d", len(delTrigs), seed)
	}
	if acquisitions != int64(batches) {
		t.Fatalf("sp.mu acquirable at %d of %d batch boundaries (lock not released between batches)",
			acquisitions, batches)
	}
	t.Logf("batches=%d batch-boundary acquisitions=%d (deterministic TryLock, no wall clock)", batches, acquisitions)
}

// TestShutdownFlushHonorsDeadline locks the contract that the exit path never
// waits without a bound: a normal flush completes, non-positive budgets
// short-circuit, and an already-exhausted shutdown deadline skips the final
// flush instead of blocking process termination.
func TestShutdownFlushHonorsDeadline(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))

	// A healthy flush completes well inside a generous timeout.
	if !sp.flushWithTimeout(5 * time.Second) {
		t.Fatal("flushWithTimeout returned false for a fast flush")
	}
	// Non-positive budgets must not wait at all.
	if sp.flushWithTimeout(0) {
		t.Fatal("flushWithTimeout(0) must return false without waiting")
	}
	if sp.flushWithTimeout(-time.Second) {
		t.Fatal("flushWithTimeout(negative) must return false")
	}

	// Arming stores the deadline; an exhausted deadline makes the final flush skip.
	deadline := sp.armShutdownDeadline(time.Now())
	if deadline.IsZero() {
		t.Fatal("armShutdownDeadline returned a zero deadline")
	}
	sp.mu.Lock()
	sp.shutdownDeadline = time.Now().Add(-time.Second) // already past the budget
	sp.mu.Unlock()
	start := time.Now()
	sp.FlushForShutdown()
	if time.Since(start) > time.Second {
		t.Fatal("FlushForShutdown blocked despite an exhausted shutdown deadline")
	}
}
