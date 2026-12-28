package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// uploadsGCDefaultGrace protects active/in-flight uploads (composer
	// uploads before submit, in-flight semantic evaluations, recent arrivals).
	uploadsGCDefaultGrace = 24 * time.Hour

	// uploadsGCDefaultMaxBytes is the post-orphan total capacity cap for hub
	// uploads/ (2 GiB). When remaining files still exceed this cap, older
	// non-grace files are evicted by mtime ascending.
	uploadsGCDefaultMaxBytes int64 = 2 << 30

	// uploadsGCMinInterval throttles scheduled/nightly uploads GC to once per
	// day (matching dbMaintMinInterval) and is persisted in kv across restarts.
	uploadsGCMinInterval = 20 * time.Hour

	// uploadsGCMaxInterval guarantees daily execution even when a hub misses
	// the low-peak window.
	uploadsGCMaxInterval = 24 * time.Hour

	uploadsGCLastRunKVKey = "last_uploads_gc"

	uploadsGCLockErrMsg = "uploads GC 已在运行中"
)

var errUploadsGCRunning = errors.New(uploadsGCLockErrMsg)

// uploadRefSource names a herd.db table and the text/JSON columns that may
// contain references to hub upload files (e.g. .../uploads/YYYYMMDD/<file>).
type uploadRefSource struct {
	table string
	cols  []string
}

// uploadRefSources covers every durable herd.db table that can store upload
// paths: chat entries, triggers, workers, threads, timers, followups, inbox
// messages, outbox items, drafts, watch rules/batches/items, bookmarks,
// workbench asks/replies, kv settings/prompts, activity logs, leader records,
// and search_docs (which also indexes memory and local session turns).
var uploadRefSources = []uploadRefSource{
	{table: "entries", cols: []string{"data"}},
	{table: "triggers", cols: []string{"data"}},
	{table: "workers", cols: []string{"data"}},
	{table: "threads", cols: []string{"data"}},
	{table: "timers", cols: []string{"data"}},
	{table: "timer_runs", cols: []string{"summary", "error_line"}},
	{table: "task_followups", cols: []string{"data"}},
	{table: "ext_convs", cols: []string{"data"}},
	{table: "ext_msgs", cols: []string{"data"}},
	{table: "ext_outbox", cols: []string{"data"}},
	{table: "inbox_drafts", cols: []string{"data"}},
	{table: "ext_watch_rules", cols: []string{"data"}},
	{table: "ext_watch_batches", cols: []string{"rule_json"}},
	{table: "ext_watch_batch_items", cols: []string{"event_json", "summary", "fixed_reply_json"}},
	{table: "bookmarks", cols: []string{"content", "note", "source_query"}},
	{table: "wb_asks", cols: []string{"question", "summary"}},
	{table: "wb_ask_replies", cols: []string{"text"}},
	{table: "kv", cols: []string{"v"}},
	{table: "activity_logs", cols: []string{"summary", "detail_json"}},
	{table: "leader_runs", cols: []string{"data"}},
	{table: "leader_ops", cols: []string{"data"}},
	{table: "search_docs", cols: []string{"body", "meta"}},
}

// UploadsGCOpts configures one uploads orphan-GC + capacity-cap run.
type UploadsGCOpts struct {
	DataDir     string        // hub data dir (defaults to collieDir())
	DB          *sql.DB       // optional fallback when herd.db does not exist on disk (e.g. in-memory tests)
	DryRun      bool          // when true, estimate deletions without removing any file or dir
	Grace       time.Duration // minimum age before a file may be deleted (default 24h)
	MaxBytes    int64         // post-orphan capacity cap in bytes (default 2 GiB when !DisableCap && <= 0)
	DisableCap  bool          // when true, skip Phase 2 capacity eviction (orphan GC only)
	Now         time.Time     // optional clock override for deterministic tests
	Reason      string        // concise label for audit log (e.g. "scheduled", "nightly", "api", "cli")
	SampleLimit int           // optional max sample relative paths included in report (0 = none)
}

// UploadsGCReport summarizes one uploads GC (or dry-run) execution.
type UploadsGCReport struct {
	DryRun               bool     `json:"dry_run"`
	Dir                  string   `json:"dir"`
	GraceSeconds         int64    `json:"grace_seconds"`
	MaxBytes             int64    `json:"max_bytes"`
	ScannedFiles         int      `json:"scanned_files"`
	BeforeBytes          int64    `json:"before_bytes"`
	AfterFiles           int      `json:"after_files"`
	AfterBytes           int64    `json:"after_bytes"`
	ReferencedFiles      int      `json:"referenced_files"`
	ReferencedBytes      int64    `json:"referenced_bytes"`
	GraceProtectedFiles  int      `json:"grace_protected_files"`
	GraceProtectedBytes  int64    `json:"grace_protected_bytes"`
	OrphanDeletedFiles   int      `json:"orphan_deleted_files"`
	OrphanDeletedBytes   int64    `json:"orphan_deleted_bytes"`
	CapacityEvictedFiles int      `json:"capacity_evicted_files"`
	CapacityEvictedBytes int64    `json:"capacity_evicted_bytes"`
	RemovedEmptyDirs     int      `json:"removed_empty_dirs"`
	DeleteErrors         int      `json:"delete_errors,omitempty"`
	OverCapDueToGrace    bool     `json:"over_cap_due_to_grace,omitempty"`
	DBTablesScanned      int      `json:"db_tables_scanned"`
	DurationMs           int64    `json:"duration_ms"`
	OrphanSamples        []string `json:"orphan_samples,omitempty"`
	CapacitySamples      []string `json:"capacity_samples,omitempty"`
}

type uploadFileEntry struct {
	absPath string
	relPath string
	size    int64
	modTime time.Time
}

func defaultUploadsGCOpts(dataDir string) UploadsGCOpts {
	opts := UploadsGCOpts{
		DataDir:  dataDir,
		Grace:    uploadsGCDefaultGrace,
		MaxBytes: uploadsGCDefaultMaxBytes,
	}
	if raw := strings.TrimSpace(duomuEnv("UPLOADS_GC_GRACE")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			opts.Grace = d
		} else {
			log.Printf("uploads gc: ignoring invalid DUOMU_UPLOADS_GC_GRACE=%q", raw)
		}
	}
	if raw := strings.TrimSpace(duomuEnv("UPLOADS_MAX_BYTES")); raw != "" {
		if n, err := parseUploadsByteSize(raw); err == nil && n >= 0 {
			if n == 0 {
				opts.DisableCap = true
				opts.MaxBytes = 0
			} else {
				opts.MaxBytes = n
			}
		} else {
			log.Printf("uploads gc: ignoring invalid DUOMU_UPLOADS_MAX_BYTES=%q", raw)
		}
	}
	return opts
}

func uploadsGCScheduledDisabled() bool {
	v := strings.ToLower(strings.TrimSpace(duomuEnv("UPLOADS_GC_DISABLED")))
	return v == "1" || v == "true" || v == "yes" || v == "off"
}

// parseUploadsByteSize parses a non-negative byte size supporting plain integer
// bytes and IEC/SI suffixes (K/KB/KiB, M/MB/MiB, G/GB/GiB, T/TB/TiB).
func parseUploadsByteSize(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty byte size")
	}
	if strings.HasPrefix(s, "-") {
		return 0, fmt.Errorf("negative byte size %q", raw)
	}
	upper := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	unit := int64(1)
	numPart := upper
	suffixes := []struct {
		suf  string
		mult int64
	}{
		{"TIB", 1 << 40},
		{"TB", 1000 * 1000 * 1000 * 1000},
		{"GIB", 1 << 30},
		{"GB", 1000 * 1000 * 1000},
		{"MIB", 1 << 20},
		{"MB", 1000 * 1000},
		{"KIB", 1 << 10},
		{"KB", 1000},
		{"T", 1 << 40},
		{"G", 1 << 30},
		{"M", 1 << 20},
		{"K", 1 << 10},
		{"B", 1},
	}
	for _, item := range suffixes {
		if strings.HasSuffix(upper, item.suf) {
			unit = item.mult
			numPart = strings.TrimSuffix(upper, item.suf)
			break
		}
	}
	if numPart == "" {
		return 0, fmt.Errorf("invalid byte size %q", raw)
	}
	if strings.Contains(numPart, ".") {
		f, err := strconv.ParseFloat(numPart, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("invalid byte size %q", raw)
		}
		return int64(f * float64(unit)), nil
	}
	v, err := strconv.ParseInt(numPart, 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid byte size %q", raw)
	}
	if unit > 1 && v > (1<<63-1)/unit {
		return 0, fmt.Errorf("byte size overflow %q", raw)
	}
	return v * unit, nil
}

func normalizeUploadsGCOpts(opts UploadsGCOpts) (UploadsGCOpts, error) {
	if opts.DataDir == "" {
		opts.DataDir = collieDir()
	}
	if opts.Grace < 0 {
		return opts, fmt.Errorf("grace must be non-negative")
	}
	if opts.Grace == 0 {
		opts.Grace = uploadsGCDefaultGrace
	}
	if opts.MaxBytes < 0 {
		return opts, fmt.Errorf("max_bytes must be non-negative")
	}
	if opts.DisableCap {
		opts.MaxBytes = 0
	} else if opts.MaxBytes == 0 {
		opts.MaxBytes = uploadsGCDefaultMaxBytes
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Reason == "" {
		opts.Reason = "manual"
	}
	return opts, nil
}

// RunUploadsGC performs a fail-closed, read-only-DB-whitelisted orphan cleanup
// followed by an optional mtime capacity cap eviction on <DataDir>/uploads.
//
// Invariants:
//   - Any error opening herd.db or querying any existing whitelist table aborts
//     immediately with zero files deleted.
//   - Files whose mtime is within opts.Grace of opts.Now (including future
//     mtimes) are never deleted in either Phase 1 or Phase 2.
//   - Symlinks and hidden files/directories (e.g. .rsync-partial) are never
//     followed, counted, or deleted.
//   - DB queries run on a dedicated mode=ro SQLite connection (query_only=ON)
//     one table at a time so hub write paths never block.
func RunUploadsGC(ctx context.Context, opts UploadsGCOpts) (UploadsGCReport, error) {
	start := time.Now()
	var rep UploadsGCReport
	var err error
	opts, err = normalizeUploadsGCOpts(opts)
	if err != nil {
		return rep, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	uploadsDir := filepath.Join(opts.DataDir, "uploads")
	rep.DryRun = opts.DryRun
	rep.Dir = uploadsDir
	rep.GraceSeconds = int64(opts.Grace.Seconds())
	rep.MaxBytes = opts.MaxBytes

	files, err := walkUploadFiles(ctx, uploadsDir)
	if err != nil {
		if os.IsNotExist(err) {
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, nil
		}
		return rep, err
	}
	rep.ScannedFiles = len(files)
	diskSet := make(map[string]struct{}, len(files))
	for _, f := range files {
		rep.BeforeBytes += f.size
		diskSet[f.relPath] = struct{}{}
	}
	rep.AfterFiles = rep.ScannedFiles
	rep.AfterBytes = rep.BeforeBytes
	if len(files) == 0 {
		rep.DurationMs = time.Since(start).Milliseconds()
		return rep, nil
	}

	referenced, tablesScanned, err := scanReferencedUploads(ctx, opts.DataDir, opts.DB, diskSet)
	if err != nil {
		return rep, err
	}
	rep.DBTablesScanned = tablesScanned

	now := opts.Now
	var (
		orphans     []uploadFileEntry
		capEligible []uploadFileEntry
		graceBytes  int64
		graceFiles  int
	)
	for _, f := range files {
		_, isRef := referenced[f.relPath]
		if isRef {
			rep.ReferencedFiles++
			rep.ReferencedBytes += f.size
		}
		if now.Sub(f.modTime) < opts.Grace {
			graceFiles++
			graceBytes += f.size
			continue
		}
		if !isRef {
			orphans = append(orphans, f)
		} else {
			capEligible = append(capEligible, f)
		}
	}
	rep.GraceProtectedFiles = graceFiles
	rep.GraceProtectedBytes = graceBytes

	// Deterministic oldest-first ordering.
	sortUploadEntriesOldestFirst := func(list []uploadFileEntry) {
		slices.SortFunc(list, func(a, b uploadFileEntry) int {
			if c := a.modTime.Compare(b.modTime); c != 0 {
				return c
			}
			return strings.Compare(a.relPath, b.relPath)
		})
	}
	sortUploadEntriesOldestFirst(orphans)
	sortUploadEntriesOldestFirst(capEligible)

	remainingFiles := rep.ScannedFiles
	remainingBytes := rep.BeforeBytes

	// Phase 1: remove (or count in dry-run) all 0-ref files older than Grace.
	for _, f := range orphans {
		if err := ctx.Err(); err != nil {
			rep.AfterFiles = remainingFiles
			rep.AfterBytes = remainingBytes
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		if opts.DryRun {
			rep.OrphanDeletedFiles++
			rep.OrphanDeletedBytes += f.size
			remainingFiles--
			remainingBytes -= f.size
			if opts.SampleLimit > 0 && len(rep.OrphanSamples) < opts.SampleLimit {
				rep.OrphanSamples = append(rep.OrphanSamples, f.relPath)
			}
			continue
		}
		deleted, skippedGrace, delErr := removeUploadIfStillAged(uploadsDir, f, now, opts.Grace)
		if delErr != nil {
			rep.DeleteErrors++
			log.Printf("uploads gc: remove orphan %s: %v", f.relPath, delErr)
			continue
		}
		if skippedGrace {
			rep.GraceProtectedFiles++
			rep.GraceProtectedBytes += f.size
			continue
		}
		if deleted {
			rep.OrphanDeletedFiles++
			rep.OrphanDeletedBytes += f.size
			remainingFiles--
			remainingBytes -= f.size
			if opts.SampleLimit > 0 && len(rep.OrphanSamples) < opts.SampleLimit {
				rep.OrphanSamples = append(rep.OrphanSamples, f.relPath)
			}
		}
	}

	// Phase 2: capacity fallback by mtime ascending (never touching grace files).
	// Unreferenced files outside grace were already handled in Phase 1; any
	// remaining eligible files outside grace are evicted oldest-mtime-first
	// until remainingBytes <= opts.MaxBytes.
	if !opts.DisableCap && opts.MaxBytes > 0 && remainingBytes > opts.MaxBytes {
		for _, f := range capEligible {
			if remainingBytes <= opts.MaxBytes {
				break
			}
			if err := ctx.Err(); err != nil {
				rep.AfterFiles = remainingFiles
				rep.AfterBytes = remainingBytes
				rep.DurationMs = time.Since(start).Milliseconds()
				return rep, err
			}
			if opts.DryRun {
				rep.CapacityEvictedFiles++
				rep.CapacityEvictedBytes += f.size
				remainingFiles--
				remainingBytes -= f.size
				if opts.SampleLimit > 0 && len(rep.CapacitySamples) < opts.SampleLimit {
					rep.CapacitySamples = append(rep.CapacitySamples, f.relPath)
				}
				continue
			}
			deleted, skippedGrace, delErr := removeUploadIfStillAged(uploadsDir, f, now, opts.Grace)
			if delErr != nil {
				rep.DeleteErrors++
				log.Printf("uploads gc: evict capacity %s: %v", f.relPath, delErr)
				continue
			}
			if skippedGrace {
				rep.GraceProtectedFiles++
				rep.GraceProtectedBytes += f.size
				continue
			}
			if deleted {
				rep.CapacityEvictedFiles++
				rep.CapacityEvictedBytes += f.size
				remainingFiles--
				remainingBytes -= f.size
				if opts.SampleLimit > 0 && len(rep.CapacitySamples) < opts.SampleLimit {
					rep.CapacitySamples = append(rep.CapacitySamples, f.relPath)
				}
			}
		}
		if remainingBytes > opts.MaxBytes && rep.GraceProtectedBytes > 0 {
			rep.OverCapDueToGrace = true
		}
	}

	if !opts.DryRun {
		rep.RemovedEmptyDirs = pruneEmptyUploadDirs(uploadsDir, now.Format("20060102"))
	}

	rep.AfterFiles = remainingFiles
	rep.AfterBytes = remainingBytes
	rep.DurationMs = time.Since(start).Milliseconds()

	log.Printf("uploads gc (%s, dry_run=%v): scanned=%d(%dB) ref=%d(%dB) grace=%d(%dB) orphan_del=%d(%dB) cap_evict=%d(%dB) empty_dirs=%d errs=%d after=%d(%dB) cap=%dB dur=%dms",
		opts.Reason, rep.DryRun,
		rep.ScannedFiles, rep.BeforeBytes,
		rep.ReferencedFiles, rep.ReferencedBytes,
		rep.GraceProtectedFiles, rep.GraceProtectedBytes,
		rep.OrphanDeletedFiles, rep.OrphanDeletedBytes,
		rep.CapacityEvictedFiles, rep.CapacityEvictedBytes,
		rep.RemovedEmptyDirs, rep.DeleteErrors,
		rep.AfterFiles, rep.AfterBytes,
		rep.MaxBytes, rep.DurationMs,
	)
	return rep, nil
}

func walkUploadFiles(ctx context.Context, uploadsDir string) ([]uploadFileEntry, error) {
	fi, err := os.Lstat(uploadsDir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("uploads path is not a directory: %s", uploadsDir)
	}
	var out []uploadFileEntry
	walkErr := filepath.WalkDir(uploadsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if p == uploadsDir {
			return nil
		}
		name := d.Name()
		// Skip hidden files and directories (such as rsync's .rsync-partial).
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Never follow or delete symlinks inside uploads/.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(uploadsDir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || strings.HasPrefix(rel, "..") {
			return nil
		}
		out = append(out, uploadFileEntry{
			absPath: p,
			relPath: rel,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		return nil
	})
	return out, walkErr
}

// removeUploadIfStillAged re-checks Lstat immediately before unlinking so a
// file rewritten/touched or replaced by a symlink during the scan is skipped.
func removeUploadIfStillAged(uploadsDir string, f uploadFileEntry, now time.Time, grace time.Duration) (deleted bool, skippedGrace bool, err error) {
	if !pathStrictlyInsideDir(uploadsDir, f.absPath) {
		return false, false, fmt.Errorf("path escapes uploads root")
	}
	fi, statErr := os.Lstat(f.absPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return false, false, nil
		}
		return false, false, statErr
	}
	if !fi.Mode().IsRegular() {
		return false, false, nil
	}
	if now.Sub(fi.ModTime()) < grace {
		return false, true, nil
	}
	if rmErr := os.Remove(f.absPath); rmErr != nil {
		if os.IsNotExist(rmErr) {
			return false, false, nil
		}
		return false, false, rmErr
	}
	return true, false, nil
}

func pruneEmptyUploadDirs(uploadsDir, today string) int {
	entries, err := os.ReadDir(uploadsDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") || name == today {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		sub := filepath.Join(uploadsDir, name)
		// POSIX rmdir (os.Remove on a dir) succeeds atomically only when empty.
		if os.Remove(sub) == nil {
			removed++
		}
	}
	return removed
}

// scanReferencedUploads opens herd.db via a dedicated read-only connection and
// extracts every disk upload relative path referenced by any whitelist table.
// Any error aborts (fail-closed) so callers delete zero files.
func scanReferencedUploads(ctx context.Context, dataDir string, fallbackDB *sql.DB, diskSet map[string]struct{}) (map[string]struct{}, int, error) {
	dbPath := filepath.Join(dataDir, "herd.db")
	var (
		db      *sql.DB
		closeDB bool
	)
	if fi, err := os.Stat(dbPath); err == nil && fi.Mode().IsRegular() {
		dsn, err := sqliteFileDSN(dbPath, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)")
		if err != nil {
			return nil, 0, fmt.Errorf("uploads gc: build herd.db dsn: %w", err)
		}
		ro, err := sql.Open("sqlite", dsn)
		if err != nil {
			return nil, 0, fmt.Errorf("uploads gc: open herd.db read-only: %w", err)
		}
		ro.SetMaxOpenConns(1)
		db = ro
		closeDB = true
	} else if fallbackDB != nil {
		db = fallbackDB
	} else {
		return nil, 0, fmt.Errorf("uploads gc: herd.db not found at %s (fail-closed)", dbPath)
	}
	if closeDB {
		defer db.Close()
	}

	existingTables, err := listSQLiteTables(ctx, db)
	if err != nil {
		return nil, 0, fmt.Errorf("uploads gc: list herd.db tables: %w", err)
	}
	// Fail closed unless core tables exist; prevents wiping uploads against an
	// empty, wrong, or uninitialized database.
	if !existingTables["entries"] || !existingTables["triggers"] {
		return nil, 0, fmt.Errorf("uploads gc: herd.db missing core tables (entries/triggers); refusing to run")
	}

	refs := make(map[string]struct{})
	scanned := 0
	for _, src := range uploadRefSources {
		if err := ctx.Err(); err != nil {
			return nil, scanned, err
		}
		if !existingTables[src.table] {
			continue
		}
		cols, err := existingTableColumns(ctx, db, src.table, src.cols)
		if err != nil {
			return nil, scanned, fmt.Errorf("uploads gc: inspect %s columns: %w", src.table, err)
		}
		if len(cols) == 0 {
			continue
		}
		if err := scanTableUploadRefs(ctx, db, src.table, cols, diskSet, refs); err != nil {
			return nil, scanned, fmt.Errorf("uploads gc: scan %s: %w", src.table, err)
		}
		scanned++
	}
	return refs, scanned, nil
}

func listSQLiteTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func existingTableColumns(ctx context.Context, db *sql.DB, table string, want []string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, c := range want {
		if have[c] {
			out = append(out, c)
		}
	}
	return out, nil
}

func scanTableUploadRefs(ctx context.Context, db *sql.DB, table string, cols []string, diskSet, out map[string]struct{}) error {
	selectExprs := make([]string, len(cols))
	whereExprs := make([]string, len(cols))
	for i, c := range cols {
		selectExprs[i] = "COALESCE(" + c + ", '')"
		whereExprs[i] = "instr(COALESCE(" + c + ", ''), 'uploads') > 0"
	}
	query := "SELECT " + strings.Join(selectExprs, ", ") + " FROM " + table + " WHERE " + strings.Join(whereExprs, " OR ")
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	vals := make([]string, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for _, v := range vals {
			if v != "" {
				extractUploadRelPaths(v, diskSet, out)
			}
		}
	}
	return rows.Err()
}

// extractUploadRelPaths scans raw text/JSON/URLs for references to upload files
// present in diskSet, normalizing slash-escaped and percent-encoded paths.
func extractUploadRelPaths(raw string, diskSet, out map[string]struct{}) {
	if !strings.Contains(raw, "uploads") {
		return
	}
	s := raw
	if strings.Contains(s, `\/`) {
		s = strings.ReplaceAll(s, `\/`, "/")
	}
	checkCandidate := func(cand string) bool {
		cand = strings.TrimLeft(cand, "/")
		if cand == "" {
			return false
		}
		if _, ok := diskSet[cand]; ok {
			out[cand] = struct{}{}
			return true
		}
		if trimmed := strings.TrimRight(cand, ".,:;!?"); trimmed != cand {
			if _, ok := diskSet[trimmed]; ok {
				out[trimmed] = struct{}{}
				return true
			}
		}
		if strings.Contains(cand, "%") {
			if unesc, err := url.PathUnescape(cand); err == nil {
				unesc = strings.TrimLeft(strings.ReplaceAll(unesc, "\\", "/"), "/")
				if _, ok := diskSet[unesc]; ok {
					out[unesc] = struct{}{}
					return true
				}
				if trimmed := strings.TrimRight(unesc, ".,:;!?"); trimmed != unesc {
					if _, ok := diskSet[trimmed]; ok {
						out[trimmed] = struct{}{}
						return true
					}
				}
			}
			if unesc, err := url.QueryUnescape(cand); err == nil {
				unesc = strings.TrimLeft(strings.ReplaceAll(unesc, "\\", "/"), "/")
				if _, ok := diskSet[unesc]; ok {
					out[unesc] = struct{}{}
					return true
				}
			}
		}
		return false
	}

	const marker = "uploads/"
	for pos := 0; pos < len(s); {
		idx := strings.Index(s[pos:], marker)
		if idx < 0 {
			break
		}
		start := pos + idx + len(marker)
		end := start
		for end < len(s) && !isUploadTokenDelim(s[end]) {
			end++
		}
		matched := false
		if end > start {
			matched = checkCandidate(s[start:end])
		}
		// Fallback for filenames containing spaces/parens inside quoted strings.
		if !matched {
			qEnd := start
			limit := min(len(s), start+256)
			for qEnd < limit && !isUploadQuoteDelim(s[qEnd]) {
				qEnd++
			}
			if qEnd > end {
				checkCandidate(s[start:qEnd])
			}
		}
		pos = start
	}

	if strings.Contains(s, "%") {
		for _, encMarker := range []string{"uploads%2F", "uploads%2f"} {
			for pos := 0; pos < len(s); {
				idx := strings.Index(s[pos:], encMarker)
				if idx < 0 {
					break
				}
				start := pos + idx + len(encMarker)
				end := start
				for end < len(s) && !isUploadTokenDelim(s[end]) {
					end++
				}
				if end > start {
					checkCandidate(s[start:end])
				}
				pos = start
			}
		}
	}
}

func isUploadTokenDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '(', ')', '[', ']', '`', '\\', ';', '|', '&', '?', '#':
		return true
	}
	return false
}

func isUploadQuoteDelim(b byte) bool {
	switch b {
	case '\r', '\n', '"', '\'', '<', '>', '`':
		return true
	}
	return false
}

// ---------------------------------------------------------------- Super integration

func (sp *Super) uploadsRootDir() string {
	if sp != nil && sp.dir != "" {
		return filepath.Join(sp.dir, "uploads")
	}
	return filepath.Join(collieDir(), "uploads")
}

func loadLastUploadsGCFromDB(db *sql.DB) time.Time {
	if db == nil {
		return time.Time{}
	}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, uploadsGCLastRunKVKey).Scan(&raw); err != nil {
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

func persistLastUploadsGCOnDB(db *sql.DB, at time.Time) error {
	if db == nil || at.IsZero() {
		return nil
	}
	_, err := db.Exec(
		`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		uploadsGCLastRunKVKey, at.UTC().Format(time.RFC3339),
	)
	return err
}

func (sp *Super) loadLastUploadsGC() time.Time {
	if sp == nil || sp.db == nil {
		return time.Time{}
	}
	ts := loadLastUploadsGCFromDB(sp.db)
	sp.mu.Lock()
	if !ts.IsZero() && ts.After(sp.lastUploadsGC) {
		sp.lastUploadsGC = ts
	}
	sp.lastUploadsGCLoaded = true
	out := sp.lastUploadsGC
	sp.mu.Unlock()
	return out
}

func (sp *Super) lastUploadsGCTime() time.Time {
	if sp == nil {
		return time.Time{}
	}
	sp.mu.Lock()
	last := sp.lastUploadsGC
	loaded := sp.lastUploadsGCLoaded
	sp.mu.Unlock()
	if !loaded && last.IsZero() && sp.db != nil {
		return sp.loadLastUploadsGC()
	}
	return last
}

// RunUploadsGC runs uploads orphan GC (and optional capacity eviction) against
// this hub's data dir, flushing pending state first and preventing overlapping
// GC runs. Non-dry-run completions persist last_uploads_gc in kv.
func (sp *Super) RunUploadsGC(ctx context.Context, opts UploadsGCOpts) (UploadsGCReport, error) {
	if sp == nil {
		return RunUploadsGC(ctx, opts)
	}
	if !sp.uploadsGCRunning.CompareAndSwap(false, true) {
		return UploadsGCReport{}, errUploadsGCRunning
	}
	defer sp.uploadsGCRunning.Store(false)

	if opts.DataDir == "" {
		opts.DataDir = sp.dir
	}
	if opts.DB == nil {
		opts.DB = sp.db
	}
	if opts.Now.IsZero() {
		opts.Now = sp.now()
	}

	// Flush pending in-memory state briefly so herd.db reflects recent changes;
	// the GC scan itself runs lock-free on a separate mode=ro connection.
	sp.flush()

	rep, err := RunUploadsGC(ctx, opts)
	if err != nil {
		return rep, err
	}
	if !opts.DryRun {
		at := opts.Now
		if sp.db != nil {
			if perr := persistLastUploadsGCOnDB(sp.db, at); perr != nil {
				log.Printf("uploads gc: persist %s: %v", uploadsGCLastRunKVKey, perr)
			}
		}
		sp.mu.Lock()
		if at.After(sp.lastUploadsGC) {
			sp.lastUploadsGC = at
		}
		sp.lastUploadsGCLoaded = true
		sp.mu.Unlock()
	}
	return rep, nil
}

func (sp *Super) startUploadsGCAsync(ctx context.Context, reason string, now time.Time, opts UploadsGCOpts) bool {
	if sp == nil || sp.db == nil {
		return false
	}
	if !sp.uploadsGCRunning.CompareAndSwap(false, true) {
		return false
	}
	opts.Reason = reason
	opts.Now = now
	if opts.DataDir == "" {
		opts.DataDir = sp.dir
	}
	if opts.DB == nil {
		opts.DB = sp.db
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sp.uploadsGCWG.Add(1)
	go func() {
		defer sp.uploadsGCWG.Done()
		defer sp.uploadsGCRunning.Store(false)
		sp.flush()
		if _, err := RunUploadsGC(ctx, opts); err != nil {
			if !errors.Is(err, context.Canceled) && !errors.Is(err, sql.ErrConnDone) {
				log.Printf("uploads gc (%s): %v", reason, err)
			}
			return
		}
		if !opts.DryRun && sp.db != nil {
			if perr := persistLastUploadsGCOnDB(sp.db, now); perr != nil && !errors.Is(perr, sql.ErrConnDone) {
				log.Printf("uploads gc: persist %s: %v", uploadsGCLastRunKVKey, perr)
			}
			sp.mu.Lock()
			if now.After(sp.lastUploadsGC) {
				sp.lastUploadsGC = now
			}
			sp.lastUploadsGCLoaded = true
			sp.mu.Unlock()
		}
	}()
	return true
}

func (sp *Super) waitUploadsGCWithTimeout(d time.Duration) bool {
	if sp == nil {
		return true
	}
	return waitWithTimeout(d, sp.uploadsGCWG.Wait)
}

// maybeRunNightlyUploadsGC triggers async daily uploads GC after the nightly
// memory run, throttled by uploadsGCMinInterval and persisted across restarts.
func (sp *Super) maybeRunNightlyUploadsGC(ctx context.Context, now time.Time) bool {
	if sp == nil || sp.db == nil || uploadsGCScheduledDisabled() {
		return false
	}
	last := sp.lastUploadsGCTime()
	if !last.IsZero() && now.Sub(last) < uploadsGCMinInterval {
		return false
	}
	return sp.startUploadsGCAsync(ctx, "nightly", now, defaultUploadsGCOpts(sp.dir))
}

// maybeRunScheduledUploadsGC triggers async daily uploads GC during low-peak
// hours (or once 24h have elapsed since the previous run/startup so hubs that
// miss the low-peak window still run daily). Unlike full VACUUM, uploads GC
// uses a separate read-only DB connection and does not block hub traffic.
func (sp *Super) maybeRunScheduledUploadsGC(ctx context.Context, now time.Time) bool {
	if sp == nil || sp.db == nil || uploadsGCScheduledDisabled() {
		return false
	}
	last := sp.lastUploadsGCTime()
	if !last.IsZero() {
		elapsed := now.Sub(last)
		if elapsed < uploadsGCMinInterval {
			return false
		}
		if !isDBLowPeakHour(now) && elapsed < uploadsGCMaxInterval {
			return false
		}
	} else {
		// Never run yet: wait for the low-peak window or 24h after startup so
		// upgrading a hub does not unexpectedly start deleting before operators
		// can run an explicit dry-run.
		sp.mu.Lock()
		startedAt := sp.startedAt
		sp.mu.Unlock()
		if !isDBLowPeakHour(now) && (startedAt.IsZero() || now.Sub(startedAt) < uploadsGCMaxInterval) {
			return false
		}
	}
	return sp.startUploadsGCAsync(ctx, "scheduled", now, defaultUploadsGCOpts(sp.dir))
}

// ---------------------------------------------------------------- HTTP API

type uploadsGCRequest struct {
	Apply       bool   `json:"apply,omitempty"`
	DryRun      *bool  `json:"dry_run,omitempty"`
	Grace       string `json:"grace,omitempty"`
	MaxBytes    *int64 `json:"max_bytes,omitempty"`
	SampleLimit int    `json:"sample_limit,omitempty"`
}

// superUploadsGC handles POST /api/super/uploads/gc.
// Fail-safe by default: runs a read-only dry-run unless apply=true is sent
// explicitly (and dry_run is not true).
func (s *Server) superUploadsGC(w http.ResponseWriter, r *http.Request) {
	var req uploadsGCRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decode(w, r, &req) {
			return
		}
	}
	if req.Apply && req.DryRun != nil && *req.DryRun {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "apply 和 dry_run 不能同时为 true"})
		return
	}
	dryRun := !req.Apply
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	opts := defaultUploadsGCOpts(s.sup.dir)
	opts.DryRun = dryRun
	opts.Reason = "api"
	if g := strings.TrimSpace(req.Grace); g != "" {
		d, err := time.ParseDuration(g)
		if err != nil || d <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("无效的 grace 参数: %q", req.Grace)})
			return
		}
		opts.Grace = d
	}
	if req.MaxBytes != nil {
		if *req.MaxBytes < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "max_bytes 不能为负数"})
			return
		}
		if *req.MaxBytes == 0 {
			opts.DisableCap = true
			opts.MaxBytes = 0
		} else {
			opts.DisableCap = false
			opts.MaxBytes = *req.MaxBytes
		}
	}
	if req.SampleLimit > 0 {
		opts.SampleLimit = min(req.SampleLimit, 50)
	}

	rep, err := s.sup.RunUploadsGC(r.Context(), opts)
	if err != nil {
		if errors.Is(err, errUploadsGCRunning) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// ---------------------------------------------------------------- CLI

const uploadsGCCLIUsage = "usage: duomu uploads-gc [--dry-run | --apply] [--grace 24h] [--max-bytes 2GiB] [--samples 0] [--local] [--json]"

func cliUploadsGC(args []string) error {
	fs := flag.NewFlagSet("uploads-gc", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "execute deletions (default is safe read-only dry-run)")
	dryRun := fs.Bool("dry-run", false, "preview orphan GC and capacity eviction without deleting files (default)")
	grace := fs.String("grace", "", "minimum age before a file can be deleted (default DUOMU_UPLOADS_GC_GRACE or 24h)")
	maxBytes := fs.String("max-bytes", "", "capacity cap after orphan GC, e.g. 2GiB or 0 to disable cap (default DUOMU_UPLOADS_MAX_BYTES or 2GiB)")
	samples := fs.Int("samples", 0, "include up to N sample relative paths in the report (max 50)")
	local := fs.Bool("local", false, "scan local DUOMU_HOME directly instead of calling the running hub API")
	jsonOut := fs.Bool("json", false, "output raw JSON report")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, uploadsGCCLIUsage)
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%s", uploadsGCCLIUsage)
	}
	if *apply && *dryRun {
		return fmt.Errorf("--apply and --dry-run cannot be used together")
	}

	var parsedGrace time.Duration
	if g := strings.TrimSpace(*grace); g != "" {
		d, err := time.ParseDuration(g)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid --grace %q: must be a positive duration", *grace)
		}
		parsedGrace = d
	}
	var (
		hasMaxBytes    bool
		parsedMaxBytes int64
	)
	if mb := strings.TrimSpace(*maxBytes); mb != "" {
		n, err := parseUploadsByteSize(mb)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid --max-bytes %q: %v", *maxBytes, err)
		}
		hasMaxBytes = true
		parsedMaxBytes = n
	}

	var (
		rep UploadsGCReport
		raw []byte
		err error
	)
	if *local {
		opts := defaultUploadsGCOpts(collieDir())
		opts.DryRun = !*apply
		opts.Reason = "cli-local"
		if parsedGrace > 0 {
			opts.Grace = parsedGrace
		}
		if hasMaxBytes {
			if parsedMaxBytes == 0 {
				opts.DisableCap = true
				opts.MaxBytes = 0
			} else {
				opts.DisableCap = false
				opts.MaxBytes = parsedMaxBytes
			}
		}
		if *samples > 0 {
			opts.SampleLimit = min(*samples, 50)
		}
		rep, err = RunUploadsGC(context.Background(), opts)
		if err != nil {
			return err
		}
		if *jsonOut {
			raw, _ = json.MarshalIndent(rep, "", "  ")
			fmt.Println(string(raw))
			return nil
		}
	} else {
		dr := !*apply
		body := uploadsGCRequest{
			Apply:       *apply,
			DryRun:      &dr,
			Grace:       strings.TrimSpace(*grace),
			SampleLimit: max(0, min(*samples, 50)),
		}
		if hasMaxBytes {
			body.MaxBytes = &parsedMaxBytes
		}
		raw, err = cliCallTimeout(http.MethodPost, "/api/super/uploads/gc", body, 5*time.Minute)
		if err != nil {
			return err
		}
		if *jsonOut {
			printResult(raw)
			return nil
		}
		if err := json.Unmarshal(raw, &rep); err != nil {
			printResult(raw)
			return nil
		}
	}

	mode := "dry-run"
	if !rep.DryRun {
		mode = "apply"
	}
	fmt.Printf("uploads-gc (%s): dir=%s grace=%ds cap=%s\n", mode, rep.Dir, rep.GraceSeconds, formatUploadBytes(rep.MaxBytes))
	fmt.Printf("  before:   %d files (%s)\n", rep.ScannedFiles, formatUploadBytes(rep.BeforeBytes))
	fmt.Printf("  kept-ref: %d files (%s) | grace-protected: %d files (%s)\n",
		rep.ReferencedFiles, formatUploadBytes(rep.ReferencedBytes),
		rep.GraceProtectedFiles, formatUploadBytes(rep.GraceProtectedBytes))
	verb := "would-delete"
	if !rep.DryRun {
		verb = "deleted"
	}
	fmt.Printf("  orphan %s:   %d files (%s)\n", verb, rep.OrphanDeletedFiles, formatUploadBytes(rep.OrphanDeletedBytes))
	fmt.Printf("  capacity %s: %d files (%s)\n", verb, rep.CapacityEvictedFiles, formatUploadBytes(rep.CapacityEvictedBytes))
	fmt.Printf("  after:    %d files (%s) | empty-dirs=%d errs=%d tables=%d dur=%dms\n",
		rep.AfterFiles, formatUploadBytes(rep.AfterBytes),
		rep.RemovedEmptyDirs, rep.DeleteErrors, rep.DBTablesScanned, rep.DurationMs)
	if rep.OverCapDueToGrace {
		fmt.Printf("  note: remaining size still exceeds cap because recent files are protected by grace window\n")
	}
	if len(rep.OrphanSamples) > 0 {
		fmt.Printf("  orphan samples: %s\n", strings.Join(rep.OrphanSamples, ", "))
	}
	if len(rep.CapacitySamples) > 0 {
		fmt.Printf("  capacity samples: %s\n", strings.Join(rep.CapacitySamples, ", "))
	}
	return nil
}

func formatUploadBytes(n int64) string {
	switch {
	case n <= 0:
		return "0 B"
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
