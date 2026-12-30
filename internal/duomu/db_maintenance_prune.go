package duomu

import (
	"database/sql"
	"encoding/json"
	"log"
	"strings"
	"time"
)

// selectTerminalTriggerBatch returns the next batch of terminal trigger ids
// older than cutoff. The status predicate is repeated on DELETE so a row that
// changed state between select and delete is never removed.
func selectTerminalTriggerBatch(tx *sql.Tx, cutoffUnix int64, batchSize int) ([]string, error) {
	rows, err := tx.Query(
		`SELECT id FROM triggers
		 WHERE status IN ('delivered', 'ignored') AND at < ?
		 ORDER BY at ASC LIMIT ?`,
		cutoffUnix, batchSize,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	batch := make([]string, 0, batchSize)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		batch = append(batch, id)
	}
	return batch, rows.Err()
}

func deleteTerminalTriggerBatch(tx *sql.Tx, ids []string) error {
	stmt, err := tx.Prepare(`DELETE FROM triggers WHERE id = ? AND status IN ('delivered', 'ignored')`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range ids {
		if _, err := stmt.Exec(id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM trigger_actions WHERE trigger_id = ?1
			AND NOT EXISTS(SELECT 1 FROM triggers WHERE id = ?1)`, id); err != nil {
			return err
		}
	}
	return nil
}

// timerLastActivity returns the most recent fire or scheduled run evidence.
func timerLastActivity(t *Timer) time.Time {
	if t == nil {
		return time.Time{}
	}
	var latest time.Time
	if t.LastRun != nil && t.LastRun.After(latest) {
		latest = *t.LastRun
	}
	if !t.NextRun.IsZero() && t.NextRun.After(latest) {
		latest = t.NextRun
	}
	return latest
}

// isStaleDisabledTimer reports whether a timer is a completed one-shot
// ("in"/"at") or internal decision timer that is disabled and has had no
// activity since cutoff. Internal timers use their scheduled deadline even
// when cancelled before firing. Enabled timers, user-paused recurring timers,
// unfired user one-shots and timers without timestamp evidence are preserved.
func isStaleDisabledTimer(t *Timer, cutoff time.Time) bool {
	if t == nil || t.Enabled || t.Paused {
		return false
	}
	if t.DecisionID != "" {
		ref := timerLastActivity(t)
		return !ref.IsZero() && ref.Before(cutoff)
	}
	if !isOneShotTimerSpec(strings.ToLower(strings.TrimSpace(t.Spec))) {
		return false
	}
	if t.LastRun == nil {
		return false
	}
	ref := timerLastActivity(t)
	if ref.IsZero() {
		return false
	}
	return ref.Before(cutoff)
}

// pruneMaintenanceData keeps sp.mu hold time bounded to a single batch instead
// of the whole cleanup. Candidate scans run without the state lock; every
// DELETE is committed and reconciled into the in-memory working set inside one
// short critical section, then the lock is released before the next batch.
// That preserves crash safety (a committed batch is always already reconciled)
// and rules out flush resurrection while letting normal state work interleave
// between batches.
//
// Callers must not hold sp.mu. The maintenance mutexes are held by the caller;
// the lock order is dbMaintMu -> walCheckpointMu -> sp.mu. No SQL transaction
// is kept open while waiting for sp.mu: with a single connection that would
// deadlock against a flush holding sp.mu and waiting for that connection.
func (sp *Super) pruneMaintenanceData(now time.Time, opts dbMaintenanceOpts) (delTrigs, delTimers []string, err error) {
	delTrigs, err = sp.pruneTerminalTriggers(now, opts)
	if err != nil {
		return delTrigs, nil, err
	}
	delTimers, err = sp.pruneStaleTimers(now, opts)
	if err != nil {
		return delTrigs, delTimers, err
	}
	if err := sp.pruneReportReceipts(now); err != nil {
		return delTrigs, delTimers, err
	}
	return delTrigs, delTimers, sp.pruneTimerRuns(now)
}

// pruneTerminalTriggers deletes expired terminal triggers in bounded batches.
// The candidate SELECT runs lock-free; each batch re-opens a transaction under
// sp.mu so the status-predicated DELETE and the in-memory drop are atomic.
func (sp *Super) pruneTerminalTriggers(now time.Time, opts dbMaintenanceOpts) ([]string, error) {
	cutoff := now.Add(-opts.TriggerRetention).Unix()
	var deleted []string
	for {
		// Lock-free scan; the read tx is closed before acquiring sp.mu.
		readTx, err := sp.db.Begin()
		if err != nil {
			return deleted, err
		}
		ids, queryErr := selectTerminalTriggerBatch(readTx, cutoff, opts.BatchSize)
		readTx.Rollback()
		if queryErr != nil {
			return deleted, queryErr
		}
		if len(ids) == 0 {
			return deleted, nil
		}

		sp.mu.Lock()
		delErr := func() error {
			delTx, err := sp.db.Begin()
			if err != nil {
				return err
			}
			if err := deleteTerminalTriggerBatch(delTx, ids); err != nil {
				delTx.Rollback()
				return err
			}
			if err := delTx.Commit(); err != nil {
				return err
			}
			sp.dropTriggersLocked(ids)
			return nil
		}()
		sp.mu.Unlock()
		if delErr != nil {
			return deleted, delErr
		}
		if sp.pruneBatchHook != nil {
			sp.pruneBatchHook()
		}
		deleted = append(deleted, ids...)
		if len(ids) < opts.BatchSize {
			return deleted, nil
		}
	}
}

// pruneStaleTimers scans candidate rows lock-free, then revalidates every
// batch against the current in-memory timers inside a short locked section.
// A timer re-enabled or rescheduled after the scan is observed at delete time
// and kept; rows without an authoritative in-memory object fail safe and are
// never pruned.
func (sp *Super) pruneStaleTimers(now time.Time, opts dbMaintenanceOpts) ([]string, error) {
	cutoff := now.Add(-opts.DisabledTimerRetention)

	// Lock-free full scan. Timers are user-authored rows, not an event
	// firehose, so reading the whole table once is bounded and cheap.
	rows, err := sp.db.Query(`SELECT id, data FROM timers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var pending []string
	for rows.Next() {
		var id, raw string
		if scanErr := rows.Scan(&id, &raw); scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		// Parse only to detect corrupt rows; the live in-memory object, not this
		// disk copy, is the authority used at delete time.
		var tm Timer
		if err := json.Unmarshal([]byte(raw), &tm); err != nil {
			log.Printf("db maintenance: skip corrupt timer row id=%q: %v", id, err)
			continue
		}
		pending = append(pending, id)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		rows.Close()
		return nil, rowsErr
	}
	rows.Close()

	var deleted []string
	for start := 0; start < len(pending); start += opts.BatchSize {
		end := min(start+opts.BatchSize, len(pending))
		sp.mu.Lock()
		staleIDs, delErr := sp.deleteStaleTimerBatchLocked(pending[start:end], cutoff)
		sp.mu.Unlock()
		if delErr != nil {
			return deleted, delErr
		}
		if sp.pruneBatchHook != nil {
			sp.pruneBatchHook()
		}
		deleted = append(deleted, staleIDs...)
	}
	return deleted, nil
}

// deleteStaleTimerBatchLocked revalidates candidate ids against the live
// in-memory timers, deletes the still-stale ones, and reconciles memory.
// Caller holds sp.mu. It returns the deleted ids (nil when the batch had
// nothing to prune).
func (sp *Super) deleteStaleTimerBatchLocked(batch []string, cutoff time.Time) ([]string, error) {
	live := make(map[string]*Timer, len(sp.st.Timers))
	for _, tm := range sp.st.Timers {
		live[tm.ID] = tm
	}
	staleIDs := make([]string, 0, len(batch))
	for _, id := range batch {
		obj, ok := live[id]
		if !ok {
			// No in-memory counterpart: the row cannot be correlated with an
			// authoritative object, so it is never pruned. Fail safe.
			continue
		}
		if !isStaleDisabledTimer(obj, cutoff) {
			continue
		}
		staleIDs = append(staleIDs, id)
	}
	if len(staleIDs) == 0 {
		return nil, nil
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return nil, err
	}
	stmt, err := tx.Prepare(`DELETE FROM timers WHERE id = ?`)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	for _, id := range staleIDs {
		if _, err := stmt.Exec(id); err != nil {
			stmt.Close()
			tx.Rollback()
			return nil, err
		}
		if err := deleteTimerRunsTx(tx, id); err != nil {
			stmt.Close()
			tx.Rollback()
			return nil, err
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	sp.dropTimersLocked(staleIDs)
	return staleIDs, nil
}

// dropTriggersLocked removes pruned terminal triggers from the in-memory
// working set. Caller must hold sp.mu.
func (sp *Super) dropTriggersLocked(ids []string) {
	if len(ids) == 0 || sp.st == nil {
		return
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	kept := sp.st.Triggers[:0]
	for _, t := range sp.st.Triggers {
		if t != nil && set[t.ID] && (t.Status == "delivered" || t.Status == "ignored") {
			continue
		}
		kept = append(kept, t)
	}
	sp.st.Triggers = kept
}

// dropTimersLocked removes pruned timers from the in-memory working set.
// Caller must hold sp.mu.
func (sp *Super) dropTimersLocked(ids []string) {
	if len(ids) == 0 || sp.st == nil {
		return
	}
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	kept := sp.st.Timers[:0]
	for _, tm := range sp.st.Timers {
		if tm != nil && set[tm.ID] && !tm.Enabled {
			continue
		}
		kept = append(kept, tm)
	}
	sp.st.Timers = kept
}

func optimizeSearchFTS(db *sql.DB) (bool, error) {
	if db == nil {
		return false, nil
	}
	var exists int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='search_fts'`,
	).Scan(&exists); err != nil {
		return false, err
	}
	if exists == 0 {
		return false, nil
	}
	if _, err := db.Exec(`INSERT INTO search_fts(search_fts) VALUES('optimize')`); err != nil {
		return false, err
	}
	return true, nil
}
