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
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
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

	uploadsGCLockFile = ".uploads-gc.lock"

	hubLiveLockFile = ".hub-live.lock"

	uploadsGCLockErrMsg = "uploads GC 已在运行中"

	// uploadsGCDeleteBatchSize bounds the number of unlinks executed under one
	// brief writer-fence verification window so hub writes interleave freely.
	uploadsGCDeleteBatchSize = 16

	uploadsGCBatchMaxRetries = 8
)

var (
	errUploadsGCRunning   = errors.New(uploadsGCLockErrMsg)
	errUploadsGCHubActive = errors.New("uploads GC 检测到在线 Hub 正在使用该数据目录；请去掉 --local 经由在线 Hub 执行，或先停止 Hub 再离线清理")
)

// uploadRefSource names a herd.db table and the text/JSON columns that may
// contain references to hub upload files (e.g. .../uploads/YYYYMMDD/<file>).
type uploadRefSource struct {
	table string
	cols  []string
}

// uploadRefSources covers every durable herd.db table and text/JSON column
// that can store upload paths: chat entries, triggers, workers, threads,
// timers, timer runs, followups, inbox conversations/messages/outbox/drafts,
// watch rules/hits/batches/items, bookmarks (including editable title/anchor),
// workbench asks/replies, kv settings/prompts, activity logs, leader records,
// dream skill candidates, terminal tails, and search_docs.
var uploadRefSources = []uploadRefSource{
	{table: "entries", cols: []string{"data"}},
	{table: "triggers", cols: []string{"data"}},
	{table: "workers", cols: []string{"data"}},
	{table: "threads", cols: []string{"data"}},
	{table: "timers", cols: []string{"data"}},
	{table: "timer_runs", cols: []string{"summary", "error_line", "worker_or_thread_ref"}},
	{table: "task_followups", cols: []string{"data"}},
	{table: "ext_convs", cols: []string{"data"}},
	{table: "ext_msgs", cols: []string{"data"}},
	{table: "ext_outbox", cols: []string{"data"}},
	{table: "inbox_drafts", cols: []string{"data"}},
	{table: "ext_watch_rules", cols: []string{"data"}},
	{table: "ext_watch_hits", cols: []string{"summary", "msg_preview"}},
	{table: "ext_watch_batches", cols: []string{"rule_json"}},
	{table: "ext_watch_batch_items", cols: []string{"event_json", "summary", "fixed_reply_json"}},
	{table: "bookmarks", cols: []string{"title", "content", "excerpt_anchor", "note", "tags_json", "source_query"}},
	{table: "wb_asks", cols: []string{"question", "module_title", "summary"}},
	{table: "wb_ask_replies", cols: []string{"text"}},
	{table: "kv", cols: []string{"v"}},
	{table: "activity_logs", cols: []string{"summary", "detail_json"}},
	{table: "leader_runs", cols: []string{"data"}},
	{table: "leader_ops", cols: []string{"data"}},
	{table: "dream_skill_candidates", cols: []string{"title", "journal"}},
	{table: "terminal_tails", cols: []string{"text"}},
	{table: "search_docs", cols: []string{"title", "body", "meta"}},
}

// UploadsGCOpts configures one uploads orphan-GC + capacity-cap run.
type UploadsGCOpts struct {
	DataDir     string        // hub data dir (defaults to collieDir())
	DB          *sql.DB       // optional fallback when herd.db does not exist on disk (e.g. in-memory tests)
	DryRun      bool          // when true, estimate deletions with zero DB writes and zero file/dir mutations
	Grace       time.Duration // minimum age before a file may be deleted (default 24h)
	MaxBytes    int64         // post-orphan capacity cap in bytes (default 2 GiB when !DisableCap && <= 0)
	DisableCap  bool          // when true, skip Phase 2 capacity eviction (orphan GC only)
	Now         time.Time     // optional clock override for deterministic tests
	Reason      string        // concise label for audit log (e.g. "scheduled", "nightly", "api", "cli")
	SampleLimit int           // optional max sample relative paths included in report (0 = none)

	// internal hooks / hub wiring
	super              *Super
	beforeDeleteBatch  func(batchIndex int)
	beforeCapacityWalk func()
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

// uploadDiskIndex accelerates matching upload references inside arbitrary text,
// JSON, Markdown, and URLs against the exact set of relative paths on disk.
type uploadDiskIndex struct {
	exact      map[string]struct{}
	byDirFirst map[string][]string // "<dir>/<firstRune>" -> relPaths
}

func newUploadDiskIndex(files []uploadFileEntry) *uploadDiskIndex {
	idx := &uploadDiskIndex{
		exact:      make(map[string]struct{}, len(files)),
		byDirFirst: make(map[string][]string, len(files)),
	}
	for _, f := range files {
		idx.add(f.relPath)
	}
	return idx
}

func uploadPrefixBucketKey(rel string) string {
	slash := strings.IndexByte(rel, '/')
	var dir, base string
	if slash >= 0 {
		dir = rel[:slash]
		base = rel[slash+1:]
	} else {
		base = rel
	}
	if base == "" {
		return ""
	}
	r, _ := utf8.DecodeRuneInString(base)
	return dir + "/" + string(r)
}

func (idx *uploadDiskIndex) add(rel string) {
	if _, dup := idx.exact[rel]; dup {
		return
	}
	idx.exact[rel] = struct{}{}
	if key := uploadPrefixBucketKey(rel); key != "" {
		idx.byDirFirst[key] = append(idx.byDirFirst[key], rel)
	}
}

func (idx *uploadDiskIndex) len() int {
	if idx == nil {
		return 0
	}
	return len(idx.exact)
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

// acquireHubLiveLock takes a shared flock on <dir>/.hub-live.lock for the
// lifetime of a live Super instance. Multiple Super instances in tests share
// LOCK_SH without conflict, while offline `RunUploadsGC(..., DryRun=false)` /
// `--local --apply` takes LOCK_EX|LOCK_NB and refuses to delete while any live
// Hub may still hold unflushed in-memory references. The OS kernel releases the
// flock automatically if the Hub exits or is killed with SIGKILL. Disk-backed
// Hubs (sp.dir != "") fail closed if the lock cannot be acquired.
func (sp *Super) acquireHubLiveLock() error {
	if sp == nil || sp.dir == "" {
		return nil
	}
	sp.hubLiveLockMu.Lock()
	defer sp.hubLiveLockMu.Unlock()
	if sp.hubLiveLock != nil {
		sp.hubLiveLockReady.Store(true)
		return nil
	}
	fi, err := os.Stat(sp.dir)
	if err != nil {
		return fmt.Errorf("hub live lock: stat %s: %w", sp.dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("hub live lock: %s is not a directory", sp.dir)
	}
	lockPath := filepath.Join(sp.dir, hubLiveLockFile)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("hub live lock: open %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		_ = f.Close()
		return fmt.Errorf("hub live lock: flock %s: %w", lockPath, err)
	}
	sp.hubLiveLock = f
	sp.hubLiveLockReady.Store(true)
	return nil
}

func (sp *Super) releaseHubLiveLock() {
	if sp == nil {
		return
	}
	sp.hubLiveLockMu.Lock()
	defer sp.hubLiveLockMu.Unlock()
	sp.hubLiveLockReady.Store(false)
	if sp.hubLiveLock != nil {
		_ = syscall.Flock(int(sp.hubLiveLock.Fd()), syscall.LOCK_UN)
		_ = sp.hubLiveLock.Close()
		sp.hubLiveLock = nil
	}
}

// acquireOfflineHubExclusiveLock ensures no live Hub owns dataDir while an
// offline (non-Hub, non-dry-run) RunUploadsGC deletes files.
func acquireOfflineHubExclusiveLock(dataDir string) (func(), error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("uploads gc: ensure data dir: %w", err)
	}
	lockPath := filepath.Join(dataDir, hubLiveLockFile)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("uploads gc: open hub live lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errUploadsGCHubActive
		}
		return nil, fmt.Errorf("uploads gc: flock %s: %w", lockPath, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// acquireUploadsGCFileLock takes a non-blocking exclusive flock on
// <dataDir>/.uploads-gc.lock so live hub GC and CLI `--local --apply` cannot
// run concurrently. Dry-run never creates or touches this lock file.
func acquireUploadsGCFileLock(dataDir string) (func(), error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("uploads gc: ensure data dir: %w", err)
	}
	lockPath := filepath.Join(dataDir, uploadsGCLockFile)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("uploads gc: open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errUploadsGCRunning
		}
		return nil, fmt.Errorf("uploads gc: flock %s: %w", lockPath, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// RunUploadsGC performs a fail-closed, read-only-DB-whitelisted orphan cleanup
// followed by an optional mtime capacity cap eviction on <DataDir>/uploads.
//
// Invariants:
//   - DryRun=true is 100% read-only: zero DB writes, zero file deletions, zero
//     lock-file creation, while still merging unflushed in-memory Super refs.
//   - Any error opening herd.db or querying any existing whitelist table aborts
//     immediately with zero files deleted.
//   - Files whose mtime is within opts.Grace of opts.Now (including future
//     mtimes) are never deleted in either Phase 1 or Phase 2.
//   - Before unlinking each Phase 1 orphan batch, a brief writer fence
//     (sp.mu + SQLite BEGIN IMMEDIATE + PRAGMA data_version check) guarantees
//     that references committed or added in memory after the initial scan are
//     never deleted.
//   - Before Phase 2 capacity eviction, actual disk usage is re-walked so
//     concurrently removed files never cause over-eviction of referenced files.
//   - Symlinks and hidden files/directories (e.g. .rsync-partial) are never
//     followed, counted, or deleted.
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

	if !opts.DryRun {
		if opts.super == nil {
			unlockHub, hubLockErr := acquireOfflineHubExclusiveLock(opts.DataDir)
			if hubLockErr != nil {
				return rep, hubLockErr
			}
			defer unlockHub()
		}
		unlock, lockErr := acquireUploadsGCFileLock(opts.DataDir)
		if lockErr != nil {
			return rep, lockErr
		}
		defer unlock()
	}

	files, err := walkUploadFiles(ctx, uploadsDir)
	if err != nil {
		if os.IsNotExist(err) {
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, nil
		}
		return rep, err
	}
	rep.ScannedFiles = len(files)
	for _, f := range files {
		rep.BeforeBytes += f.size
	}
	rep.AfterFiles = rep.ScannedFiles
	rep.AfterBytes = rep.BeforeBytes
	if len(files) == 0 {
		rep.DurationMs = time.Since(start).Milliseconds()
		return rep, nil
	}

	roDB, closeRO, err := openUploadsGCReadOnlyDB(ctx, opts.DataDir, opts.DB)
	if err != nil {
		return rep, err
	}
	if closeRO {
		defer roDB.Close()
	}

	diskIdx := newUploadDiskIndex(files)

	// Capture SQLite data_version BEFORE scanning tables so any write that
	// commits while the scan is in flight is detected by subsequent checks.
	var scannedVer int64
	if closeRO {
		scannedVer, err = readSQLiteDataVersion(ctx, roDB)
		if err != nil {
			return rep, fmt.Errorf("uploads gc: read data_version: %w", err)
		}
	}
	referenced, tablesScanned, err := scanReferencedUploadsOnDB(ctx, roDB, diskIdx)
	if err != nil {
		return rep, err
	}
	rep.DBTablesScanned = tablesScanned

	// Union any in-memory Super/ext references (essential for zero-write dry-run
	// and as defense-in-depth for apply).
	if opts.super != nil {
		collectSuperUploadRefs(opts.super, diskIdx, referenced)
	}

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
	if opts.DryRun {
		for _, f := range orphans {
			if err := ctx.Err(); err != nil {
				rep.AfterFiles = remainingFiles
				rep.AfterBytes = remainingBytes
				rep.DurationMs = time.Since(start).Milliseconds()
				return rep, err
			}
			rep.OrphanDeletedFiles++
			rep.OrphanDeletedBytes += f.size
			remainingFiles--
			remainingBytes -= f.size
			if opts.SampleLimit > 0 && len(rep.OrphanSamples) < opts.SampleLimit {
				rep.OrphanSamples = append(rep.OrphanSamples, f.relPath)
			}
		}
	} else if len(orphans) > 0 {
		fenceDB, closeFence, fenceErr := openUploadsGCFenceDB(opts.DataDir, opts.super, opts.DB)
		if fenceErr != nil {
			return rep, fenceErr
		}
		if closeFence {
			defer fenceDB.Close()
		}

		lateRefs := make(map[string]struct{})
		var dirtyScan uploadsGCDirtyScanState
		for batchIdx, bStart := 0, 0; bStart < len(orphans); batchIdx, bStart = batchIdx+1, bStart+uploadsGCDeleteBatchSize {
			if err := ctx.Err(); err != nil {
				rep.AfterFiles = remainingFiles
				rep.AfterBytes = remainingBytes
				rep.DurationMs = time.Since(start).Milliseconds()
				return rep, err
			}
			if opts.beforeDeleteBatch != nil {
				opts.beforeDeleteBatch(batchIdx)
			}
			bEnd := min(bStart+uploadsGCDeleteBatchSize, len(orphans))
			var batchErr error
			scannedVer, batchErr = deleteOrphanBatchSafely(
				ctx,
				uploadsDir,
				opts,
				roDB,
				closeRO,
				fenceDB,
				orphans[bStart:bEnd],
				orphans[bStart:],
				lateRefs,
				&dirtyScan,
				scannedVer,
				now,
				&rep,
				&remainingFiles,
				&remainingBytes,
			)
			if batchErr != nil {
				rep.AfterFiles = remainingFiles
				rep.AfterBytes = remainingBytes
				rep.DurationMs = time.Since(start).Milliseconds()
				return rep, batchErr
			}
		}
		for rel := range lateRefs {
			referenced[rel] = struct{}{}
		}
	}

	// Phase 2: capacity fallback by mtime ascending (never touching grace files).
	if !opts.DisableCap && opts.MaxBytes > 0 {
		if opts.DryRun {
			if remainingBytes > opts.MaxBytes {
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
					rep.CapacityEvictedFiles++
					rep.CapacityEvictedBytes += f.size
					remainingFiles--
					remainingBytes -= f.size
					if opts.SampleLimit > 0 && len(rep.CapacitySamples) < opts.SampleLimit {
						rep.CapacitySamples = append(rep.CapacitySamples, f.relPath)
					}
				}
				if remainingBytes > opts.MaxBytes && rep.GraceProtectedBytes > 0 {
					rep.OverCapDueToGrace = true
				}
			}
		} else {
			if opts.beforeCapacityWalk != nil {
				opts.beforeCapacityWalk()
			}
			// Re-walk actual disk contents before Phase 2 so concurrently
			// removed or resized files never trigger unnecessary eviction of
			// referenced uploads.
			freshFiles, walkErr := walkUploadFiles(ctx, uploadsDir)
			if walkErr != nil && !os.IsNotExist(walkErr) {
				rep.AfterFiles = remainingFiles
				rep.AfterBytes = remainingBytes
				rep.DurationMs = time.Since(start).Milliseconds()
				return rep, walkErr
			}
			remainingFiles = len(freshFiles)
			remainingBytes = 0
			var freshGraceBytes int64
			var freshNonGrace []uploadFileEntry
			var needRefCheck []uploadFileEntry
			for _, f := range freshFiles {
				remainingBytes += f.size
				if now.Sub(f.modTime) < opts.Grace {
					freshGraceBytes += f.size
					continue
				}
				freshNonGrace = append(freshNonGrace, f)
				if _, isRef := referenced[f.relPath]; !isRef {
					needRefCheck = append(needRefCheck, f)
				}
			}
			if remainingBytes > opts.MaxBytes {
				// Re-verify any non-grace file not already confirmed in
				// `referenced` (e.g. files migrated with preserved older mtime
				// after Phase 1 started) so newly referenced files are never
				// misclassified as orphans and evicted ahead of older files.
				if len(needRefCheck) > 0 {
					checkIdx := newUploadDiskIndex(needRefCheck)
					recheckRefs, _, scanErr := scanReferencedUploadsOnDB(ctx, roDB, checkIdx)
					if scanErr != nil {
						rep.AfterFiles = remainingFiles
						rep.AfterBytes = remainingBytes
						rep.DurationMs = time.Since(start).Milliseconds()
						return rep, scanErr
					}
					if opts.super != nil {
						collectSuperUploadRefs(opts.super, checkIdx, recheckRefs)
					}
					for rel := range recheckRefs {
						referenced[rel] = struct{}{}
					}
				}
				var freshCapUnref, freshCapRef []uploadFileEntry
				for _, f := range freshNonGrace {
					if _, isRef := referenced[f.relPath]; isRef {
						freshCapRef = append(freshCapRef, f)
					} else {
						freshCapUnref = append(freshCapUnref, f)
					}
				}
				sortUploadEntriesOldestFirst(freshCapUnref)
				sortUploadEntriesOldestFirst(freshCapRef)
				capOrder := append(freshCapUnref, freshCapRef...)
				for _, f := range capOrder {
					if remainingBytes <= opts.MaxBytes {
						break
					}
					if err := ctx.Err(); err != nil {
						rep.AfterFiles = remainingFiles
						rep.AfterBytes = remainingBytes
						rep.DurationMs = time.Since(start).Milliseconds()
						return rep, err
					}
					status, actualSize, delErr := removeUploadIfStillAged(uploadsDir, f, now, opts.Grace)
					switch status {
					case uploadRemoveDeleted:
						rep.CapacityEvictedFiles++
						rep.CapacityEvictedBytes += f.size
						remainingFiles--
						remainingBytes -= f.size
						if opts.SampleLimit > 0 && len(rep.CapacitySamples) < opts.SampleLimit {
							rep.CapacitySamples = append(rep.CapacitySamples, f.relPath)
						}
					case uploadRemoveAlreadyGone:
						remainingFiles--
						remainingBytes -= f.size
					case uploadRemoveSkippedGrace:
						remainingBytes += actualSize - f.size
						freshGraceBytes += actualSize
					case uploadRemoveError:
						rep.DeleteErrors++
						log.Printf("uploads gc: evict capacity %s: %v", f.relPath, delErr)
					}
				}
				if remainingBytes > opts.MaxBytes && freshGraceBytes > 0 {
					rep.OverCapDueToGrace = true
				}
			}
		}
	}

	if !opts.DryRun {
		rep.RemovedEmptyDirs = pruneEmptyUploadDirs(uploadsDir, now.Format("20060102"))
	}

	rep.AfterFiles = max(0, remainingFiles)
	rep.AfterBytes = max(int64(0), remainingBytes)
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

type uploadsGCDirtyScanState struct {
	scannedSeq  uint64
	scannedOnce bool
}

// deleteOrphanBatchSafely verifies that no file in chunk was newly referenced
// in herd.db or in-memory Super state after the initial scan, then unlinks the
// small batch under a brief writer fence (sp.mu + SQLite BEGIN IMMEDIATE).
func deleteOrphanBatchSafely(
	ctx context.Context,
	uploadsDir string,
	opts UploadsGCOpts,
	roDB *sql.DB,
	roSeparate bool,
	fenceDB *sql.DB,
	chunk []uploadFileEntry,
	remainingTail []uploadFileEntry,
	lateRefs map[string]struct{},
	dirtyScan *uploadsGCDirtyScanState,
	scannedVer int64,
	now time.Time,
	rep *UploadsGCReport,
	remainingFiles *int,
	remainingBytes *int64,
) (int64, error) {
	filterUnref := func(items []uploadFileEntry) []uploadFileEntry {
		var out []uploadFileEntry
		for _, f := range items {
			if _, ref := lateRefs[f.relPath]; !ref {
				out = append(out, f)
			}
		}
		return out
	}

	rescanTail := func() error {
		tail := filterUnref(remainingTail)
		if len(tail) == 0 {
			return nil
		}
		tailIdx := newUploadDiskIndex(tail)
		var newVer int64
		var err error
		if roSeparate {
			newVer, err = readSQLiteDataVersion(ctx, roDB)
			if err != nil {
				return fmt.Errorf("uploads gc: read data_version on rescan: %w", err)
			}
		}
		found, _, err := scanReferencedUploadsOnDB(ctx, roDB, tailIdx)
		if err != nil {
			return err
		}
		for rel := range found {
			lateRefs[rel] = struct{}{}
		}
		if roSeparate {
			scannedVer = newVer
		}
		return nil
	}

	for attempt := 0; attempt < uploadsGCBatchMaxRetries; attempt++ {
		liveChunk := filterUnref(chunk)
		if len(liveChunk) == 0 {
			return scannedVer, nil
		}

		// Lock-free change check before acquiring any writer fence.
		if roSeparate {
			curVer, err := readSQLiteDataVersion(ctx, roDB)
			if err != nil {
				return scannedVer, fmt.Errorf("uploads gc: check data_version: %w", err)
			}
			if curVer != scannedVer {
				if err := rescanTail(); err != nil {
					return scannedVer, err
				}
				liveChunk = filterUnref(chunk)
				if len(liveChunk) == 0 {
					return scannedVer, nil
				}
			}
		}

		chunkIdx := newUploadDiskIndex(liveChunk)

		// Snapshot ext in-memory drafts outside sp.mu to avoid lock nesting.
		if opts.super != nil {
			collectExtDraftUploadRefs(opts.super, chunkIdx, lateRefs)
			liveChunk = filterUnref(liveChunk)
			if len(liveChunk) == 0 {
				return scannedVer, nil
			}
			chunkIdx = newUploadDiskIndex(liveChunk)
		}

		// Acquire brief fence: sp.mu (if live Hub) -> SQLite BEGIN IMMEDIATE.
		if opts.super != nil {
			opts.super.mu.Lock()
			if opts.super.dirty {
				curSeq := opts.super.snapshotSeq.Load()
				if dirtyScan == nil || !dirtyScan.scannedOnce || curSeq == 0 || curSeq != dirtyScan.scannedSeq {
					// Scan dirty in-memory state once against the remaining
					// tail so subsequent batches skip re-marshaling unless
					// another state mutation occurs.
					tailIdx := newUploadDiskIndex(filterUnref(remainingTail))
					collectSuperUploadRefsLocked(opts.super, tailIdx, lateRefs)
					if dirtyScan != nil {
						dirtyScan.scannedSeq = curSeq
						dirtyScan.scannedOnce = true
					}
				}
			} else if len(opts.super.clearedHeld) > 0 {
				collectSuperClearedHeldLocked(opts.super, chunkIdx, lateRefs)
			}
			liveChunk = filterUnref(liveChunk)
			if len(liveChunk) == 0 {
				opts.super.mu.Unlock()
				return scannedVer, nil
			}
		}

		fenceConn, unlockFence, fenceErr := acquireSQLiteWriteFence(ctx, fenceDB)
		if fenceErr != nil {
			if opts.super != nil {
				opts.super.mu.Unlock()
			}
			return scannedVer, fmt.Errorf("uploads gc: acquire db write fence: %w", fenceErr)
		}

		if roSeparate {
			postVer, verErr := readSQLiteDataVersion(ctx, roDB)
			if verErr != nil {
				unlockFence()
				if opts.super != nil {
					opts.super.mu.Unlock()
				}
				return scannedVer, fmt.Errorf("uploads gc: verify data_version under fence: %w", verErr)
			}
			if postVer != scannedVer {
				// A write committed right before our write fence; release fence,
				// re-scan lock-free on roDB, and retry this batch.
				unlockFence()
				if opts.super != nil {
					opts.super.mu.Unlock()
				}
				if err := rescanTail(); err != nil {
					return scannedVer, err
				}
				continue
			}
		} else {
			// Fallback for pure :memory: DB without a separate roDB connection:
			// query directly on the already-acquired fenceConn so single-conn
			// pools (SetMaxOpenConns(1)) never self-deadlock.
			found, _, scanErr := scanReferencedUploadsOnDB(ctx, fenceConn, newUploadDiskIndex(liveChunk))
			if scanErr != nil {
				unlockFence()
				if opts.super != nil {
					opts.super.mu.Unlock()
				}
				return scannedVer, scanErr
			}
			for rel := range found {
				lateRefs[rel] = struct{}{}
			}
			liveChunk = filterUnref(liveChunk)
		}

		// Verified: zero DB commits since scannedVer, no writer can commit while
		// the fence is held, and no Super in-memory ref exists while sp.mu is held.
		for _, f := range liveChunk {
			status, actualSize, delErr := removeUploadIfStillAged(uploadsDir, f, now, opts.Grace)
			switch status {
			case uploadRemoveDeleted:
				rep.OrphanDeletedFiles++
				rep.OrphanDeletedBytes += f.size
				*remainingFiles--
				*remainingBytes -= f.size
				if opts.SampleLimit > 0 && len(rep.OrphanSamples) < opts.SampleLimit {
					rep.OrphanSamples = append(rep.OrphanSamples, f.relPath)
				}
			case uploadRemoveAlreadyGone:
				*remainingFiles--
				*remainingBytes -= f.size
			case uploadRemoveSkippedGrace:
				rep.GraceProtectedFiles++
				rep.GraceProtectedBytes += actualSize
				*remainingBytes += actualSize - f.size
			case uploadRemoveError:
				rep.DeleteErrors++
				log.Printf("uploads gc: remove orphan %s: %v", f.relPath, delErr)
			}
		}

		unlockFence()
		if opts.super != nil {
			opts.super.mu.Unlock()
		}
		return scannedVer, nil
	}

	// Retries exhausted under sustained write traffic: fail safe by leaving
	// this batch untouched on disk rather than risking deleting a new ref.
	log.Printf("uploads gc: skipped %d orphan candidate(s) after %d concurrent DB write retries (fail-safe)", len(chunk), uploadsGCBatchMaxRetries)
	return scannedVer, nil
}

func sqliteDBMainFilePath(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			seq  int
			name string
			file string
		)
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return "", err
		}
		if name == "main" {
			return strings.TrimSpace(file), nil
		}
	}
	return "", rows.Err()
}

func openUploadsGCReadOnlyDB(ctx context.Context, dataDir string, fallbackDB *sql.DB) (db *sql.DB, closeOnExit bool, err error) {
	dbPath := filepath.Join(dataDir, "herd.db")
	if fi, statErr := os.Stat(dbPath); statErr == nil && fi.Mode().IsRegular() {
		dsn, dsnErr := sqliteFileDSN(dbPath, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)")
		if dsnErr != nil {
			return nil, false, fmt.Errorf("uploads gc: build herd.db dsn: %w", dsnErr)
		}
		ro, openErr := sql.Open("sqlite", dsn)
		if openErr != nil {
			return nil, false, fmt.Errorf("uploads gc: open herd.db read-only: %w", openErr)
		}
		ro.SetMaxOpenConns(1)
		return ro, true, nil
	}
	if fallbackDB != nil {
		// Fail closed if the fallback handle belongs to an on-disk database
		// whose file was moved or deleted; allow fallback ONLY for pure
		// in-memory (:memory:) test databases.
		mainFile, dbErr := sqliteDBMainFilePath(ctx, fallbackDB)
		if dbErr != nil {
			return nil, false, fmt.Errorf("uploads gc: herd.db missing at %s and inspect fallback db failed: %w", dbPath, dbErr)
		}
		if mainFile != "" {
			return nil, false, fmt.Errorf("uploads gc: herd.db missing on disk at %s (fail-closed)", dbPath)
		}
		return fallbackDB, false, nil
	}
	return nil, false, fmt.Errorf("uploads gc: herd.db not found at %s (fail-closed)", dbPath)
}

func openUploadsGCFenceDB(dataDir string, sp *Super, fallbackDB *sql.DB) (db *sql.DB, closeOnExit bool, err error) {
	if sp != nil && sp.db != nil {
		return sp.db, false, nil
	}
	if fallbackDB != nil {
		return fallbackDB, false, nil
	}
	dbPath := filepath.Join(dataDir, "herd.db")
	dsn, err := sqliteFileDSN(dbPath, "_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, false, fmt.Errorf("uploads gc: build rw herd.db dsn: %w", err)
	}
	rw, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, false, fmt.Errorf("uploads gc: open herd.db for write fence: %w", err)
	}
	rw.SetMaxOpenConns(1)
	return rw, true, nil
}

// acquireSQLiteWriteFence opens a short BEGIN IMMEDIATE transaction (writing
// zero pages) to serialize a tiny unlink batch against all SQLite writers
// across connections and processes, and rolls it back on release. The pinned
// *sql.Conn is returned so pure in-memory single-conn pools can query on it
// directly without self-deadlocking.
func acquireSQLiteWriteFence(ctx context.Context, db *sql.DB) (*sql.Conn, func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, func() {
		_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		_ = conn.Close()
	}, nil
}

func readSQLiteDataVersion(ctx context.Context, db *sql.DB) (int64, error) {
	var ver int64
	if err := db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&ver); err != nil {
		return 0, err
	}
	return ver, nil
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
			return err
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

type uploadRemoveStatus int

const (
	uploadRemoveDeleted uploadRemoveStatus = iota
	uploadRemoveAlreadyGone
	uploadRemoveSkippedGrace
	uploadRemoveError
)

// removeUploadIfStillAged re-checks Lstat immediately before unlinking so a
// file rewritten/touched or replaced by a symlink during the scan is skipped,
// and distinguishes concurrent removal (AlreadyGone) from a real deletion.
func removeUploadIfStillAged(uploadsDir string, f uploadFileEntry, now time.Time, grace time.Duration) (uploadRemoveStatus, int64, error) {
	if !pathStrictlyInsideDir(uploadsDir, f.absPath) {
		return uploadRemoveError, 0, fmt.Errorf("path escapes uploads root")
	}
	fi, statErr := os.Lstat(f.absPath)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return uploadRemoveAlreadyGone, 0, nil
		}
		return uploadRemoveError, 0, statErr
	}
	if !fi.Mode().IsRegular() {
		return uploadRemoveAlreadyGone, 0, nil
	}
	if now.Sub(fi.ModTime()) < grace {
		return uploadRemoveSkippedGrace, fi.Size(), nil
	}
	if rmErr := os.Remove(f.absPath); rmErr != nil {
		if os.IsNotExist(rmErr) {
			return uploadRemoveAlreadyGone, 0, nil
		}
		return uploadRemoveError, 0, rmErr
	}
	return uploadRemoveDeleted, 0, nil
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

type uploadsGCQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// scanReferencedUploadsOnDB queries every existing whitelist table on db and
// extracts disk upload relative paths present in diskIdx. Any error aborts
// (fail-closed) so callers delete zero files.
func scanReferencedUploadsOnDB(ctx context.Context, db uploadsGCQuerier, diskIdx *uploadDiskIndex) (map[string]struct{}, int, error) {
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
		if err := scanTableUploadRefs(ctx, db, src.table, cols, diskIdx, refs); err != nil {
			return nil, scanned, fmt.Errorf("uploads gc: scan %s: %w", src.table, err)
		}
		scanned++
	}
	return refs, scanned, nil
}

func listSQLiteTables(ctx context.Context, db uploadsGCQuerier) (map[string]bool, error) {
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

func existingTableColumns(ctx context.Context, db uploadsGCQuerier, table string, want []string) ([]string, error) {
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

func scanTableUploadRefs(ctx context.Context, db uploadsGCQuerier, table string, cols []string, diskIdx *uploadDiskIndex, out map[string]struct{}) error {
	selectExprs := make([]string, len(cols))
	whereExprs := make([]string, len(cols))
	for i, c := range cols {
		selectExprs[i] = "COALESCE(" + c + ", '')"
		// Match literal "uploads", percent-encoded paths (e.g. %75ploads),
		// or JSON unicode escapes (e.g. \u002f / \u0075).
		whereExprs[i] = "(instr(COALESCE(" + c + ", ''), 'uploads') > 0 OR instr(COALESCE(" + c + ", ''), '%') > 0 OR instr(COALESCE(" + c + ", ''), '\\u') > 0)"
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
				extractUploadRelPaths(v, diskIdx, out)
			}
		}
	}
	return rows.Err()
}

// collectSuperUploadRefs merges all upload references held in live Super and
// extHost in-memory state into out without writing to herd.db.
func collectSuperUploadRefs(sp *Super, idx *uploadDiskIndex, out map[string]struct{}) {
	if sp == nil || idx.len() == 0 {
		return
	}
	collectExtDraftUploadRefs(sp, idx, out)
	sp.mu.Lock()
	collectSuperUploadRefsLocked(sp, idx, out)
	sp.mu.Unlock()
}

func collectExtDraftUploadRefs(sp *Super, idx *uploadDiskIndex, out map[string]struct{}) {
	if sp == nil || sp.s == nil || sp.extHost() == nil || idx.len() == 0 {
		return
	}
	h := sp.extHost()
	h.draftMu.Lock()
	var texts []string
	for _, d := range h.drafts {
		if d == nil {
			continue
		}
		if d.Draft != "" {
			texts = append(texts, d.Draft)
		}
		if d.Error != "" {
			texts = append(texts, d.Error)
		}
	}
	h.draftMu.Unlock()
	for _, t := range texts {
		extractUploadRelPaths(t, idx, out)
	}
}

// collectSuperClearedHeldLocked scans only the tiny clearedHeld undo map.
// Caller holds sp.mu.
func collectSuperClearedHeldLocked(sp *Super, idx *uploadDiskIndex, out map[string]struct{}) {
	if sp == nil || len(sp.clearedHeld) == 0 || idx.len() == 0 {
		return
	}
	if b, err := json.Marshal(sp.clearedHeld); err == nil {
		extractUploadRelPaths(string(b), idx, out)
	}
}

// collectSuperUploadRefsLocked scans live in-memory Super state (including
// dirty unflushed entries, triggers, workers, threads, timers, caches,
// settings, and watches). Caller holds sp.mu.
func collectSuperUploadRefsLocked(sp *Super, idx *uploadDiskIndex, out map[string]struct{}) {
	if sp == nil || idx.len() == 0 {
		return
	}
	scanJSON := func(v any) {
		if v == nil {
			return
		}
		if b, err := json.Marshal(v); err == nil {
			extractUploadRelPaths(string(b), idx, out)
		}
	}
	if sp.st != nil {
		scanJSON(sp.st)
	}
	if len(sp.pinnedCache) > 0 {
		scanJSON(sp.pinnedCache)
	}
	if len(sp.heldCache) > 0 {
		scanJSON(sp.heldCache)
	}
	if len(sp.clearedHeld) > 0 {
		scanJSON(sp.clearedHeld)
	}
	if len(sp.watches) > 0 {
		scanJSON(sp.watches)
	}
}

func mayContainUploadRef(s string) bool {
	return strings.Contains(s, "uploads") || strings.Contains(s, "%") || strings.Contains(s, `\u`)
}

// extractUploadRelPaths scans raw text/JSON/Markdown/URLs for references to
// upload files present in idx. Structured JSON strings (decoding \u002f,
// \u0075, \/) and URL query parameters (decoding %75ploads, %2F, etc.) are
// parsed and normalized with path.Clean (matching readFile/hubUploadPath)
// before falling back to literal text scanning for plain-text and CJK edges.
func extractUploadRelPaths(raw string, idx *uploadDiskIndex, out map[string]struct{}) {
	if idx.len() == 0 || !mayContainUploadRef(raw) {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == '"') {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			extractUploadFromJSONValue(parsed, 0, idx, out)
		}
	}
	extractUploadFromString(raw, idx, out)
	if strings.Contains(raw, `\u`) {
		if unesc := decodeJSONUnicodeEscapes(raw); unesc != raw {
			extractUploadFromString(unesc, idx, out)
		}
	}
}

func extractUploadFromJSONValue(v any, depth int, idx *uploadDiskIndex, out map[string]struct{}) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if mayContainUploadRef(k) {
				extractUploadFromString(k, idx, out)
			}
			extractUploadFromJSONValue(val, depth, idx, out)
		}
	case []any:
		for _, elem := range x {
			extractUploadFromJSONValue(elem, depth, idx, out)
		}
	case string:
		if !mayContainUploadRef(x) {
			return
		}
		extractUploadFromString(x, idx, out)
		if depth < 3 {
			trimmed := strings.TrimSpace(x)
			if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == '"') {
				var nested any
				if json.Unmarshal([]byte(trimmed), &nested) == nil {
					extractUploadFromJSONValue(nested, depth+1, idx, out)
				}
			}
		}
	}
}

// extractUploadFromString parses URLs / query parameters and percent-encoded
// paths before running literal/cleaned path matching on the string.
func extractUploadFromString(s string, idx *uploadDiskIndex, out map[string]struct{}) {
	if !mayContainUploadRef(s) {
		return
	}
	// 1. Parse full string if it looks like a URL or query string.
	if trimmed := strings.TrimSpace(s); strings.Contains(trimmed, "?") || strings.Contains(trimmed, "://") {
		extractUploadFromURLToken(trimmed, idx, out)
	}
	// 2. Scan embedded URLs and query fragments inside prose/markdown.
	for _, prefix := range []string{"http://", "https://", "file://", "/api/file?", "path="} {
		for pos := 0; pos < len(s); {
			hit := strings.Index(s[pos:], prefix)
			if hit < 0 {
				break
			}
			start := pos + hit
			end := scanUntilURLTokenEnd(s, start)
			if end > start {
				tok := s[start:end]
				if prefix == "path=" {
					if vals, err := url.ParseQuery(tok); err == nil {
						for _, vs := range vals {
							for _, v := range vs {
								extractUploadFromPathOrText(v, idx, out)
							}
						}
					}
				} else {
					extractUploadFromURLToken(tok, idx, out)
				}
			}
			pos = start + len(prefix)
		}
	}
	// 3. Direct path/text scan on original string.
	extractUploadFromPathOrText(s, idx, out)
	// 4. Tolerant percent-unescape catches arbitrary encodings like %75ploads
	// even alongside unrelated '%' characters (e.g. "100% done").
	if strings.Contains(s, "%") {
		if dec := tolerantPercentUnescape(s); dec != s {
			extractUploadFromPathOrText(dec, idx, out)
		}
	}
}

func extractUploadFromURLToken(tok string, idx *uploadDiskIndex, out map[string]struct{}) {
	u, err := url.Parse(tok)
	if err != nil {
		return
	}
	if u.Path != "" {
		extractUploadFromPathOrText(u.Path, idx, out)
	}
	if u.RawQuery != "" {
		if q, qErr := url.ParseQuery(u.RawQuery); qErr == nil {
			for _, vs := range q {
				for _, v := range vs {
					extractUploadFromPathOrText(v, idx, out)
				}
			}
		}
	}
}

func scanUntilURLTokenEnd(s string, start int) int {
	i := start
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < utf8.RuneSelf {
			switch r {
			case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '(', ')', '[', ']', '{', '}', '`', '\\':
				return i
			}
		} else if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return i
		}
		i += size
	}
	return i
}

// tolerantPercentUnescape decodes valid %HH hex pairs while leaving invalid
// '%' sequences untouched.
func tolerantPercentUnescape(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := fromHexChar(s[i+1])
			lo, ok2 := fromHexChar(s[i+2])
			if ok1 && ok2 {
				b.WriteByte((hi << 4) | lo)
				i += 3
				changed = true
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

// decodeJSONUnicodeEscapes decodes \uXXXX escapes in non-JSON plain text.
func decodeJSONUnicodeEscapes(s string) string {
	if !strings.Contains(s, `\u`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+5 < len(s) && s[i+1] == 'u' {
			h0, ok0 := fromHexChar(s[i+2])
			h1, ok1 := fromHexChar(s[i+3])
			h2, ok2 := fromHexChar(s[i+4])
			h3, ok3 := fromHexChar(s[i+5])
			if ok0 && ok1 && ok2 && ok3 {
				r := rune(uint16(h0)<<12 | uint16(h1)<<8 | uint16(h2)<<4 | uint16(h3))
				if r >= 0x20 && r <= 0x7e {
					b.WriteRune(r)
					i += 6
					changed = true
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	if !changed {
		return s
	}
	return b.String()
}

func fromHexChar(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// normalizeUploadRelCandidate cleans dot-segments (e.g. ./20261201/a.png or
// 20261201/../20261201/a.png) identically to readFile/hubUploadPath's
// path.Clean while refusing traversal above uploads/.
func normalizeUploadRelCandidate(cand string) string {
	cand = strings.ReplaceAll(cand, "\\", "/")
	cand = strings.TrimLeft(cand, "/")
	if cand == "" {
		return ""
	}
	cleaned := path.Clean("uploads/" + cand)
	if !strings.HasPrefix(cleaned, "uploads/") {
		return ""
	}
	return strings.TrimPrefix(cleaned, "uploads/")
}

func extractUploadFromPathOrText(raw string, idx *uploadDiskIndex, out map[string]struct{}) {
	if idx.len() == 0 || !strings.Contains(raw, "uploads") {
		return
	}
	s := raw
	if strings.Contains(s, `\/`) {
		s = strings.ReplaceAll(s, `\/`, "/")
	}

	matchPrefix := func(rest string) bool {
		rest = strings.TrimLeft(rest, "/")
		if rest == "" {
			return false
		}
		slash := strings.IndexByte(rest, '/')
		var dir, after string
		if slash >= 0 {
			dir = rest[:slash]
			after = rest[slash+1:]
		} else {
			after = rest
		}
		if after == "" {
			return false
		}
		r, _ := utf8.DecodeRuneInString(after)
		matched := false
		for _, cand := range idx.byDirFirst[dir+"/"+string(r)] {
			if strings.HasPrefix(rest, cand) {
				out[cand] = struct{}{}
				matched = true
			}
		}
		return matched
	}

	matchNormalized := func(cand string) bool {
		if cand == "" {
			return false
		}
		if _, ok := idx.exact[cand]; ok {
			out[cand] = struct{}{}
			return true
		}
		if trimmed := strings.TrimRight(cand, ".,:;!?"); trimmed != cand {
			if _, ok := idx.exact[trimmed]; ok {
				out[trimmed] = struct{}{}
				return true
			}
		}
		return matchPrefix(cand)
	}

	checkCandidate := func(cand string) bool {
		cand = strings.TrimLeft(cand, "/")
		if cand == "" {
			return false
		}
		if matchNormalized(cand) {
			return true
		}
		if norm := normalizeUploadRelCandidate(cand); norm != "" && norm != cand {
			if matchNormalized(norm) {
				return true
			}
		}
		if strings.Contains(cand, "%") {
			for _, unesc := range []string{tolerantPercentUnescape(cand)} {
				unesc = strings.TrimLeft(strings.ReplaceAll(unesc, "\\", "/"), "/")
				if matchNormalized(unesc) {
					return true
				}
				if norm := normalizeUploadRelCandidate(unesc); norm != "" && norm != unesc {
					if matchNormalized(norm) {
						return true
					}
				}
			}
			if unesc, err := url.QueryUnescape(cand); err == nil {
				unesc = strings.TrimLeft(strings.ReplaceAll(unesc, "\\", "/"), "/")
				if matchNormalized(unesc) {
					return true
				}
				if norm := normalizeUploadRelCandidate(unesc); norm != "" && norm != unesc {
					if matchNormalized(norm) {
						return true
					}
				}
			}
		}
		return false
	}

	// If the string itself is a path (e.g. from JSON field or URL path param),
	// clean it first so parent traversals like /a/../uploads/./20261201/x.png
	// resolve identically to readFile.
	if cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/")); strings.Contains(cleaned, "uploads/") {
		if hit := strings.Index(cleaned, "uploads/"); hit >= 0 {
			checkCandidate(cleaned[hit+len("uploads/"):])
		}
	}

	const marker = "uploads/"
	for pos := 0; pos < len(s); {
		idxPos := strings.Index(s[pos:], marker)
		if idxPos < 0 {
			break
		}
		start := pos + idxPos + len(marker)
		end := scanUntilUploadDelim(s, start)
		matched := false
		if end > start {
			matched = checkCandidate(s[start:end])
		}
		// Fallback for filenames containing spaces/punctuation inside quotes
		// or immediately followed by glued CJK text without punctuation.
		if !matched {
			qEnd := start
			limit := min(len(s), start+256)
			for qEnd < limit && !isUploadQuoteDelim(s[qEnd]) {
				qEnd++
			}
			if qEnd > start {
				checkCandidate(s[start:qEnd])
			}
		}
		pos = start
	}

	if strings.Contains(s, "%") {
		for _, encMarker := range []string{"uploads%2F", "uploads%2f"} {
			for pos := 0; pos < len(s); {
				idxPos := strings.Index(s[pos:], encMarker)
				if idxPos < 0 {
					break
				}
				start := pos + idxPos + len(encMarker)
				end := scanUntilUploadDelim(s, start)
				if end > start {
					checkCandidate(s[start:end])
				}
				pos = start
			}
		}
	}
}

func scanUntilUploadDelim(s string, start int) int {
	i := start
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if isUploadTokenDelimRune(r) {
			break
		}
		i += size
	}
	return i
}

func isUploadTokenDelimRune(r rune) bool {
	if r < utf8.RuneSelf {
		switch r {
		case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '(', ')', '[', ']', '{', '}', '`', '\\', ';', '|', '&', '?', '#', ',':
			return true
		}
		return false
	}
	if unicode.IsSpace(r) {
		return true
	}
	// Stop at CJK/fullwidth/Unicode punctuation (，。、；：！？（）【】「」《》“”‘’ etc.).
	if unicode.IsPunct(r) || unicode.IsSymbol(r) {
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
// this hub's data dir. Dry-run is strictly read-only (zero DB writes, merging
// live in-memory references with herd.db). Real runs propagate any flush error
// and abort without deleting a single file if state persistence fails.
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
	opts.super = sp

	if !opts.DryRun {
		if err := sp.flushErr(); err != nil {
			return UploadsGCReport{}, fmt.Errorf("uploads gc: flush state before gc: %w", err)
		}
	}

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
	opts.super = sp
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
		if !opts.DryRun {
			if err := sp.flushErr(); err != nil {
				log.Printf("uploads gc (%s): flush state failed, aborting without deleting: %v", reason, err)
				return
			}
		}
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
// Fail-safe by default: ONLY apply=true enables deletion. Passing dry_run=false
// without apply=true (e.g. a struct serialized with default false booleans)
// still executes a safe read-only dry-run; apply=true with dry_run=true returns
// 400 Bad Request.
func (s *Server) superUploadsGC(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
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

	opts := defaultUploadsGCOpts(curSup.dir)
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

	rep, err := curSup.RunUploadsGC(r.Context(), opts)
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
