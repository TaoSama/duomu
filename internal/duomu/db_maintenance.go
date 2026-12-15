package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// dbJournalSizeLimitBytes caps the retained WAL file after checkpoints.
	dbJournalSizeLimitBytes int64 = 16 << 20

	// Retention windows for ephemeral process data. Core user data
	// (entries, threads, kv, workers) is never pruned here.
	dbMaintTriggerRetention       = 14 * 24 * time.Hour
	dbMaintDisabledTimerRetention = 30 * 24 * time.Hour

	// Small per-transaction batches keep write locks brief.
	dbMaintDeleteBatchSize      = 500
	dbMaintIncrementalPages     = 2000 // ~8 MiB at 4 KiB page size
	dbMaintIncrementalMaxPasses = 16
	dbMaintFullVacuumFragPct    = 20.0
	// Full VACUUM on an already-incremental database only pays off once the
	// file is large enough that rewriting it is worth the single-connection
	// stall. Legacy auto_vacuum migrations ignore this gate (they must VACUUM
	// once for the pragma to take effect).
	dbMaintMinVacuumBytes int64 = 1 << 20
	dbMaintMinInterval          = 20 * time.Hour
	dbMaintLastRunKVKey         = "last_db_maint"
	// Total budget for the exit DB path: the final flush and maintenance drain
	// give up once this elapses so neither can stall process exit until the
	// service manager force-kills it.
	dbShutdownBudget = 30 * time.Second
	// Fallback cap for the post-Run flush in main when no deadline was armed.
	dbShutdownFinalFlushCap = 5 * time.Second
	// The final WAL checkpoint is skipped unless at least this much budget
	// remains, so a nearly-exhausted deadline does not start a long statement.
	dbShutdownCheckpointFloor = 250 * time.Millisecond

	// Low-peak local-time window for fallback maintenance when the nightly
	// memory整理 run is disabled or skipped.
	dbMaintLowPeakStartHour = 2
	dbMaintLowPeakEndHour   = 5
)

// DBHealthStats is a read-only storage snapshot used by maintenance logs.
type DBHealthStats struct {
	DBBytes          int64            `json:"db_bytes"`
	WALBytes         int64            `json:"wal_bytes"`
	SHMBytes         int64            `json:"shm_bytes,omitempty"`
	PageSize         int64            `json:"page_size"`
	PageCount        int64            `json:"page_count"`
	FreelistCount    int64            `json:"freelist_count"`
	FragPct          float64          `json:"frag_pct"`
	AutoVacuum       int              `json:"auto_vacuum"`
	JournalSizeLimit int64            `json:"journal_size_limit"`
	RowCounts        map[string]int64 `json:"row_counts"`
}

var dbHealthTables = []string{
	"entries",
	"triggers",
	"workers",
	"threads",
	"timers",
	"kv",
	"search_docs",
	"ext_outbox",
	"ext_audit",
	"pane_seen",
	"terminal_tails",
}

func dbFragPct(pageCount, freelistCount int64) float64 {
	if pageCount <= 0 || freelistCount <= 0 {
		return 0
	}
	pct := float64(freelistCount) * 100.0 / float64(pageCount)
	return math.Round(pct*100) / 100
}

// decideDBVacuumAction picks the safest reclamation strategy for the current
// auto_vacuum mode and fragmentation ratio.
func decideDBVacuumAction(autoVacuum int, pageSize, pageCount, freelistCount int64, allowFullVacuum bool) string {
	if pageCount <= 0 {
		return "none"
	}
	fragPct := dbFragPct(pageCount, freelistCount)
	if allowFullVacuum {
		if autoVacuum != 2 {
			// One-time migration to incremental mode; required for the
			// auto_vacuum pragma to take effect, regardless of file size.
			return "vacuum"
		}
		if freelistCount > 0 && fragPct > dbMaintFullVacuumFragPct &&
			pageCount*pageSize >= dbMaintMinVacuumBytes {
			return "vacuum"
		}
	}
	if autoVacuum == 2 && freelistCount > 0 {
		return "incremental"
	}
	return "none"
}

func isDBLowPeakHour(now time.Time) bool {
	h := now.Hour()
	return h >= dbMaintLowPeakStartHour && h < dbMaintLowPeakEndHour
}

func fileSizeOrZero(path string) int64 {
	if path == "" {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// readDBHealth collects read-only storage and fragmentation metrics.
func readDBHealth(db *sql.DB, dbPath string) (DBHealthStats, error) {
	stats := DBHealthStats{RowCounts: make(map[string]int64, len(dbHealthTables))}
	if db == nil {
		return stats, nil
	}
	stats.DBBytes = fileSizeOrZero(dbPath)
	stats.WALBytes = fileSizeOrZero(dbPath + "-wal")
	stats.SHMBytes = fileSizeOrZero(dbPath + "-shm")

	if err := db.QueryRow(`PRAGMA page_size`).Scan(&stats.PageSize); err != nil {
		return stats, fmt.Errorf("pragma page_size: %w", err)
	}
	if err := db.QueryRow(`PRAGMA page_count`).Scan(&stats.PageCount); err != nil {
		return stats, fmt.Errorf("pragma page_count: %w", err)
	}
	if err := db.QueryRow(`PRAGMA freelist_count`).Scan(&stats.FreelistCount); err != nil {
		return stats, fmt.Errorf("pragma freelist_count: %w", err)
	}
	if err := db.QueryRow(`PRAGMA auto_vacuum`).Scan(&stats.AutoVacuum); err != nil {
		return stats, fmt.Errorf("pragma auto_vacuum: %w", err)
	}
	if err := db.QueryRow(`PRAGMA journal_size_limit`).Scan(&stats.JournalSizeLimit); err != nil {
		return stats, fmt.Errorf("pragma journal_size_limit: %w", err)
	}
	stats.FragPct = dbFragPct(stats.PageCount, stats.FreelistCount)

	for _, tbl := range dbHealthTables {
		var n int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err == nil {
			stats.RowCounts[tbl] = n
		}
	}
	return stats, nil
}

// DBHealth returns a read-only health snapshot of herd.db.
func (sp *Super) DBHealth() (DBHealthStats, error) {
	if sp == nil || sp.db == nil {
		return DBHealthStats{RowCounts: map[string]int64{}}, nil
	}
	dbPath := ""
	if sp.dir != "" {
		dbPath = filepath.Join(sp.dir, "herd.db")
	}
	return readDBHealth(sp.db, dbPath)
}

func loadLastDBMaintFromDB(db *sql.DB) time.Time {
	if db == nil {
		return time.Time{}
	}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, dbMaintLastRunKVKey).Scan(&raw); err != nil {
		return time.Time{}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts
	}
	return time.Time{}
}

func persistLastDBMaintOnDB(db *sql.DB, at time.Time) error {
	if db == nil || at.IsZero() {
		return nil
	}
	_, err := db.Exec(
		`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		dbMaintLastRunKVKey, at.UTC().Format(time.RFC3339),
	)
	return err
}

func (sp *Super) loadLastDBMaint() time.Time {
	if sp == nil || sp.db == nil {
		return time.Time{}
	}
	ts := loadLastDBMaintFromDB(sp.db)
	sp.mu.Lock()
	if !ts.IsZero() && ts.After(sp.lastDBMaint) {
		sp.lastDBMaint = ts
	}
	sp.lastDBMaintLoaded = true
	out := sp.lastDBMaint
	sp.mu.Unlock()
	return out
}

func (sp *Super) lastDBMaintTime() time.Time {
	if sp == nil {
		return time.Time{}
	}
	sp.mu.Lock()
	last := sp.lastDBMaint
	loaded := sp.lastDBMaintLoaded
	sp.mu.Unlock()
	if !loaded && last.IsZero() && sp.db != nil {
		return sp.loadLastDBMaint()
	}
	return last
}

type dbMaintenanceOpts struct {
	TriggerRetention       time.Duration
	DisabledTimerRetention time.Duration
	BatchSize              int
	AllowFullVacuum        bool
	IncrementalPages       int
	IncrementalMaxPasses   int
}

func defaultDBMaintenanceOpts() dbMaintenanceOpts {
	return dbMaintenanceOpts{
		TriggerRetention:       dbMaintTriggerRetention,
		DisabledTimerRetention: dbMaintDisabledTimerRetention,
		BatchSize:              dbMaintDeleteBatchSize,
		AllowFullVacuum:        true,
		IncrementalPages:       dbMaintIncrementalPages,
		IncrementalMaxPasses:   dbMaintIncrementalMaxPasses,
	}
}

// normalizeDBMaintenanceOpts fills zero-valued fields with production
// defaults. It must run before every maintenance step, including pruning, so
// callers that pass a partially populated opts (e.g. only AllowFullVacuum)
// cannot make a batch size or retention window zero.
func normalizeDBMaintenanceOpts(opts dbMaintenanceOpts) dbMaintenanceOpts {
	if opts.TriggerRetention <= 0 {
		opts.TriggerRetention = dbMaintTriggerRetention
	}
	if opts.DisabledTimerRetention <= 0 {
		opts.DisabledTimerRetention = dbMaintDisabledTimerRetention
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = dbMaintDeleteBatchSize
	}
	if opts.IncrementalPages <= 0 {
		opts.IncrementalPages = dbMaintIncrementalPages
	}
	if opts.IncrementalMaxPasses <= 0 {
		opts.IncrementalMaxPasses = dbMaintIncrementalMaxPasses
	}
	return opts
}

type dbMaintenanceReport struct {
	Before            DBHealthStats       `json:"before"`
	After             DBHealthStats       `json:"after"`
	DeletedTriggers   int                 `json:"deleted_triggers"`
	DeletedTimers     int                 `json:"deleted_timers"`
	DeletedTriggerIDs []string            `json:"-"`
	DeletedTimerIDs   []string            `json:"-"`
	FTSOptimized      bool                `json:"fts_optimized"`
	VacuumAction      string              `json:"vacuum_action"`
	IncrementalPasses int                 `json:"incremental_passes"`
	WALCheckpointed   bool                `json:"wal_checkpointed"`
	WALResult         walCheckpointResult `json:"wal_result"`
	Duration          time.Duration       `json:"duration"`
}

// runDBMaintenanceOnDB performs the connection-local governance steps
// (health probes, FTS merge, dead-page reclamation, WAL truncation) without
// touching tables that need in-memory reconciliation. Pruning is driven by
// Super.runDBMaintenance so it stays serialized with state saves.
func runDBMaintenanceOnDB(db *sql.DB, dbPath string, now time.Time, opts dbMaintenanceOpts) (dbMaintenanceReport, error) {
	start := time.Now()
	var rep dbMaintenanceReport
	if db == nil {
		return rep, nil
	}
	opts = normalizeDBMaintenanceOpts(opts)

	var err error
	rep.Before, err = readDBHealth(db, dbPath)
	if err != nil {
		return rep, err
	}

	_, _ = db.Exec(fmt.Sprintf(`PRAGMA journal_size_limit=%d`, dbJournalSizeLimitBytes))

	ftsOpt, err := optimizeSearchFTS(db)
	if err != nil {
		return rep, fmt.Errorf("fts optimize: %w", err)
	}
	rep.FTSOptimized = ftsOpt

	mid, err := readDBHealth(db, dbPath)
	if err != nil {
		return rep, err
	}
	action := decideDBVacuumAction(mid.AutoVacuum, mid.PageSize, mid.PageCount, mid.FreelistCount, opts.AllowFullVacuum)
	rep.VacuumAction = action
	switch action {
	case "vacuum":
		if mid.AutoVacuum != 2 {
			if _, err := db.Exec(`PRAGMA auto_vacuum=INCREMENTAL`); err != nil {
				return rep, fmt.Errorf("pragma auto_vacuum=INCREMENTAL: %w", err)
			}
		}
		if _, err := db.Exec(`VACUUM`); err != nil {
			return rep, fmt.Errorf("vacuum: %w", err)
		}
	case "incremental":
		prevFree := mid.FreelistCount
		for pass := 0; pass < opts.IncrementalMaxPasses && prevFree > 0; pass++ {
			if _, err := db.Exec(fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, opts.IncrementalPages)); err != nil {
				return rep, fmt.Errorf("incremental_vacuum: %w", err)
			}
			rep.IncrementalPasses++
			var curFree int64
			if err := db.QueryRow(`PRAGMA freelist_count`).Scan(&curFree); err != nil || curFree >= prevFree {
				break
			}
			prevFree = curFree
		}
	}

	// Persist before the WAL truncate so restarts inside the low-peak window
	// do not repeat a full VACUUM.
	if err := persistLastDBMaintOnDB(db, now); err != nil {
		log.Printf("db maintenance: persist %s: %v", dbMaintLastRunKVKey, err)
	}

	walRes, err := walCheckpoint(db, "TRUNCATE")
	if err != nil {
		return rep, fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err)
	}
	rep.WALCheckpointed = true
	rep.WALResult = walRes

	rep.After, err = readDBHealth(db, dbPath)
	if err != nil {
		return rep, err
	}
	rep.Duration = time.Since(start)
	return rep, nil
}

// runDBMaintenance executes governance against sp.db. Pruning runs under
// sp.mu in per-batch critical sections covering both the SQL DELETE and the
// in-memory reconcile, so concurrent state saves cannot resurrect pruned
// rows and timer edits cannot be deleted from underneath their writer.
func (sp *Super) runDBMaintenance(now time.Time, opts dbMaintenanceOpts) (dbMaintenanceReport, error) {
	if sp == nil || sp.db == nil {
		return dbMaintenanceReport{}, nil
	}
	sp.dbMaintMu.Lock()
	defer sp.dbMaintMu.Unlock()

	sp.walCheckpointMu.Lock()
	defer sp.walCheckpointMu.Unlock()

	// Normalize before pruning: a partial opts (zero BatchSize or retention)
	// would otherwise spin the batch loops or disable the retention windows.
	opts = normalizeDBMaintenanceOpts(opts)

	// Persist pending state first; prune itself takes sp.mu.
	sp.flush()

	dbPath := ""
	if sp.dir != "" {
		dbPath = filepath.Join(sp.dir, "herd.db")
	}

	if opts.AllowFullVacuum && !sp.searchBackfillIdle() {
		opts.AllowFullVacuum = false
	}

	// Serialized prune + reconcile; each committed batch is reconciled before
	// the lock is released, so a crash after commit leaves no memory/DB gap.
	delTrigs, delTimers, err := sp.pruneMaintenanceData(now, opts)
	if err != nil {
		return dbMaintenanceReport{
			DeletedTriggerIDs: delTrigs, DeletedTimerIDs: delTimers,
			DeletedTriggers: len(delTrigs), DeletedTimers: len(delTimers),
		}, err
	}

	rep, err := runDBMaintenanceOnDB(sp.db, dbPath, now, opts)
	rep.DeletedTriggerIDs = delTrigs
	rep.DeletedTimerIDs = delTimers
	rep.DeletedTriggers = len(delTrigs)
	rep.DeletedTimers = len(delTimers)
	if err != nil {
		return rep, err
	}

	sp.mu.Lock()
	sp.lastDBMaint = now
	sp.lastDBMaintLoaded = true
	sp.lastWALPassive = now
	if rep.WALResult.Busy == 0 {
		sp.lastWALTruncate = now
	}
	sp.mu.Unlock()

	log.Printf("db maintenance: deleted(triggers=%d timers=%d) fts_opt=%v vacuum=%s(passes=%d) db=%dB->%dB wal=%dB->%dB frag=%.1f%%->%.1f%% dur=%s",
		rep.DeletedTriggers, rep.DeletedTimers,
		rep.FTSOptimized, rep.VacuumAction, rep.IncrementalPasses,
		rep.Before.DBBytes, rep.After.DBBytes,
		rep.Before.WALBytes, rep.After.WALBytes,
		rep.Before.FragPct, rep.After.FragPct,
		rep.Duration.Round(time.Millisecond),
	)
	return rep, nil
}

// startDBMaintenanceAsync runs maintenance in a background goroutine with an
// atomic re-entrancy guard so callers never block on pruning or VACUUM.
func (sp *Super) startDBMaintenanceAsync(reason string, now time.Time, opts dbMaintenanceOpts) bool {
	if sp == nil || sp.db == nil {
		return false
	}
	if !sp.dbMaintRunning.CompareAndSwap(false, true) {
		return false
	}
	sp.dbMaintWG.Add(1)
	go func() {
		defer sp.dbMaintWG.Done()
		defer sp.dbMaintRunning.Store(false)
		if _, err := sp.runDBMaintenance(now, opts); err != nil &&
			!errors.Is(err, sql.ErrConnDone) && !strings.Contains(err.Error(), "database is closed") {
			log.Printf("db maintenance (%s): %v", reason, err)
		}
	}()
	return true
}

// waitDBMaintenance blocks until maintenance finishes.
func (sp *Super) waitDBMaintenance() {
	if sp != nil {
		sp.dbMaintWG.Wait()
	}
}

// waitWithTimeout runs fn in a goroutine and waits at most d for it to finish.
// It returns true if fn completed, false on timeout; an over-running fn keeps
// going on its own goroutine, which keeps process exit inside its budget.
func waitWithTimeout(d time.Duration, fn func()) bool {
	if d <= 0 || fn == nil {
		return false
	}
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// waitDBMaintenanceWithTimeout bounds shutdown waiting so a long VACUUM cannot
// stall process exit until the service manager force-kills the process. It
// returns true if maintenance completed, false if the wait timed out.
func (sp *Super) waitDBMaintenanceWithTimeout(d time.Duration) bool {
	if sp == nil {
		return true
	}
	return waitWithTimeout(d, sp.dbMaintWG.Wait)
}

// flushWithTimeout runs a state save but never blocks the caller longer than d.
// A flush that overruns keeps running in its own goroutine; the caller simply
// stops waiting, which keeps process exit inside the shutdown budget.
func (sp *Super) flushWithTimeout(d time.Duration) bool {
	if sp == nil {
		return false
	}
	return waitWithTimeout(d, sp.flush)
}

// armShutdownDeadline starts the single deadline shared by every DB step on
// the exit path. Subsequent steps subtract their own elapsed time from it.
func (sp *Super) armShutdownDeadline(now time.Time) time.Time {
	deadline := now.Add(dbShutdownBudget)
	sp.mu.Lock()
	sp.shutdownDeadline = deadline
	sp.mu.Unlock()
	return deadline
}

// FlushForShutdown is the final, bounded state save called from main after Run
// returns. It honors the armed shutdown deadline and never waits without bound.
func (sp *Super) FlushForShutdown() {
	if sp == nil {
		return
	}
	d := dbShutdownFinalFlushCap
	sp.mu.Lock()
	if !sp.shutdownDeadline.IsZero() {
		if rem := time.Until(sp.shutdownDeadline); rem < d {
			d = rem
		}
	}
	sp.mu.Unlock()
	if d <= 0 {
		log.Printf("shutdown budget exhausted; skipping final flush")
		return
	}
	if !sp.flushWithTimeout(d) {
		log.Printf("final flush exceeded %s shutdown budget; exiting without waiting", d.Round(time.Millisecond))
	}
}

// maybeRunNightlyDBMaintenance triggers async maintenance after the nightly
// memory run, throttled by the minimum interval and persisted across restarts.
func (sp *Super) maybeRunNightlyDBMaintenance(now time.Time) bool {
	if sp == nil || sp.db == nil {
		return false
	}
	last := sp.lastDBMaintTime()
	if !last.IsZero() && now.Sub(last) < dbMaintMinInterval {
		return false
	}
	return sp.startDBMaintenanceAsync("nightly", now, defaultDBMaintenanceOpts())
}

// maybeRunScheduledDBMaintenance triggers async low-peak idle maintenance for
// hubs where the nightly memory run is disabled or skipped.
func (sp *Super) maybeRunScheduledDBMaintenance(now time.Time) bool {
	if sp == nil || sp.db == nil || !isDBLowPeakHour(now) {
		return false
	}
	sp.mu.Lock()
	idle := !sp.dirty && !sp.routerLaunching && sp.handover == nil && sp.dream == nil && sp.searchBackfillIdle()
	sp.mu.Unlock()
	if !idle {
		return false
	}
	last := sp.lastDBMaintTime()
	if !last.IsZero() && now.Sub(last) < dbMaintMinInterval {
		return false
	}
	return sp.startDBMaintenanceAsync("low-peak", now, defaultDBMaintenanceOpts())
}

func formatDBHealthSummary(h DBHealthStats) string {
	parts := []string{fmt.Sprintf(
		"db=%dB wal=%dB pages=%d free=%d frag=%.1f%% auto_vacuum=%d journal_limit=%d",
		h.DBBytes, h.WALBytes, h.PageCount, h.FreelistCount, h.FragPct, h.AutoVacuum, h.JournalSizeLimit,
	)}
	if len(h.RowCounts) > 0 {
		var tbls []string
		for _, k := range dbHealthTables {
			if v, ok := h.RowCounts[k]; ok {
				tbls = append(tbls, fmt.Sprintf("%s=%d", k, v))
			}
		}
		if len(tbls) > 0 {
			parts = append(parts, "rows("+strings.Join(tbls, " ")+")")
		}
	}
	return strings.Join(parts, " ")
}
