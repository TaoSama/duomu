package duomu

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	memSnapDefaultThresholdPct = 75.0
	memSnapSeverePct           = 90.0 // above this, write lightweight summary only to avoid profile allocation
	memSnapKeep                = 5
	memSnapCooldown            = 10 * time.Minute
	memSnapMaxSectionBytes     = 256 << 10 // hard cap per profile section while streaming
	memSnapMaxTotalBytes       = 640 << 10 // hard cap for the entire snapshot buffer
)

var (
	memSnapSeq      atomic.Uint64
	errSectionLimit = errors.New("snapshot section byte limit reached")
	// Strict managed filename pattern:
	// mem-snap-<YYYYMMDDTHHMMSS.nnnnnnnnnZ>-s<seq>-<role>-pid<pid>.txt
	memSnapFileRe = regexp.MustCompile(`^mem-snap-(\d{8}T\d{6}\.\d{9}Z)-s(\d{9,})-([a-z0-9_-]{1,32})-pid(\d+)\.txt$`)
)

// memSnapDir is the fixed per-host directory storing high-watermark memory and
// goroutine snapshots for the Collie main process (hub or node).
func memSnapDir(home string) string {
	return filepath.Join(home, "diagnostics", "mem-snapshots")
}

type memSnapshotter struct {
	dir          string
	role         string
	thresholdPct float64
	severePct    float64
	keep         int
	cooldown     time.Duration
	maxSection   int
	extSummary   func() []extProcMemSummary
	writeProfile func(w io.Writer, profile string, debug int) error
	writeFile    func(dir, name string, data []byte) (string, error)

	mu          sync.Mutex
	lastAttempt time.Time
	capturing   bool
}

type extProcMemSummary struct {
	ID           string
	State        string
	PID          int
	LastRSSBytes uint64
	PeakRSSBytes uint64
}

func newMemSnapshotter(home, role string) *memSnapshotter {
	threshold := memSnapDefaultThresholdPct
	if raw, ok := os.LookupEnv("COLLIE_MEM_SNAP_THRESHOLD_PCT"); ok {
		v := strings.TrimSpace(strings.ToLower(raw))
		switch v {
		case "":
		case "off", "none", "false", "disabled", "0":
			threshold = 0
		default:
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f <= 100 {
				threshold = f
			}
		}
	}
	return &memSnapshotter{
		dir:          memSnapDir(home),
		role:         role,
		thresholdPct: threshold,
		severePct:    memSnapSeverePct,
		keep:         memSnapKeep,
		cooldown:     memSnapCooldown,
		maxSection:   memSnapMaxSectionBytes,
		extSummary:   localExtProcs.memSummaries,
		writeProfile: defaultWriteProfile,
		writeFile:    defaultWriteMemSnapshotFile,
	}
}

func defaultWriteProfile(w io.Writer, profile string, debug int) error {
	p := pprof.Lookup(profile)
	if p == nil {
		return nil
	}
	return p.WriteTo(w, debug)
}

func defaultWriteMemSnapshotFile(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	fullPath := filepath.Join(dir, name)
	tmp := fullPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, fullPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return fullPath, nil
}

func (m *memSnapshotter) shouldTriggerLocked(at time.Time, s sysSample) (float64, bool) {
	if m == nil || m.dir == "" || m.thresholdPct <= 0 || s.MemTotal == 0 {
		return 0, false
	}
	pct := float64(s.MemUsed) * 100 / float64(s.MemTotal)
	if pct < m.thresholdPct {
		return pct, false
	}
	if m.capturing {
		return pct, false
	}
	if !m.lastAttempt.IsZero() && at.Sub(m.lastAttempt) < m.cooldown {
		return pct, false
	}
	return pct, true
}

// maybeCaptureAsync checks the threshold synchronously and writes the snapshot
// in a background goroutine so sysmon sampling never stalls. Cooldown starts
// immediately on capture attempt so persistent disk errors do not cause
// repeated profiling every tick.
func (m *memSnapshotter) maybeCaptureAsync(at time.Time, s sysSample) {
	if m == nil {
		return
	}
	m.mu.Lock()
	pct, ok := m.shouldTriggerLocked(at, s)
	if !ok {
		m.mu.Unlock()
		return
	}
	m.capturing = true
	m.lastAttempt = at
	m.mu.Unlock()
	go func() {
		path, err := m.writeSnapshot(at, s, pct)
		m.mu.Lock()
		m.capturing = false
		m.mu.Unlock()
		if err != nil {
			log.Printf("sysmon: memory snapshot failed: %v", err)
			return
		}
		log.Printf("sysmon: host memory %.1f%% >= %.0f%%, saved snapshot: %s", pct, m.thresholdPct, path)
	}()
}

// maybeCapture synchronously writes a snapshot when above threshold and outside
// cooldown (used by tests and deterministic triggers).
func (m *memSnapshotter) maybeCapture(at time.Time, s sysSample) (string, bool, error) {
	if m == nil {
		return "", false, nil
	}
	m.mu.Lock()
	pct, ok := m.shouldTriggerLocked(at, s)
	if !ok {
		m.mu.Unlock()
		return "", false, nil
	}
	m.capturing = true
	m.lastAttempt = at
	m.mu.Unlock()

	path, err := m.writeSnapshot(at, s, pct)
	m.mu.Lock()
	m.capturing = false
	m.mu.Unlock()
	if err != nil {
		return "", false, err
	}
	return path, true, nil
}

// limitedSectionWriter writes at most limit bytes into dst and immediately
// returns errSectionLimit once full, halting pprof formatting before an
// unbounded buffer can allocate under memory pressure.
type limitedSectionWriter struct {
	dst       *bytes.Buffer
	remaining int
	truncated bool
}

func (w *limitedSectionWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.remaining <= 0 {
		w.truncated = true
		return 0, errSectionLimit
	}
	if len(p) > w.remaining {
		w.dst.Write(p[:w.remaining])
		w.remaining = 0
		w.truncated = true
		return 0, errSectionLimit
	}
	n, _ := w.dst.Write(p)
	w.remaining -= n
	return n, nil
}

func (m *memSnapshotter) writeSnapshot(at time.Time, s sysSample, pct float64) (string, error) {
	if at.IsZero() {
		at = time.Now()
	}
	role := sanitizeSnapshotToken(strings.ToLower(m.role))
	if role == "" {
		role = "collie"
	}
	if len(role) > 32 {
		role = role[:32]
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# Collie High-Memory Snapshot\n")
	fmt.Fprintf(&buf, "timestamp: %s\n", at.UTC().Format(time.RFC3339Nano))
	fmt.Fprintf(&buf, "role: %s\n", role)
	fmt.Fprintf(&buf, "pid: %d\n", os.Getpid())
	fmt.Fprintf(&buf, "os_arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&buf, "host_memory: %.1f%% (%s / %s, threshold %.0f%%)\n", pct, formatBytesIEC(s.MemUsed), formatBytesIEC(s.MemTotal), m.thresholdPct)
	fmt.Fprintf(&buf, "go_goroutines: %d\n", runtime.NumGoroutine())
	fmt.Fprintf(&buf, "go_heap_alloc: %s (%d bytes)\n", formatBytesIEC(ms.HeapAlloc), ms.HeapAlloc)
	fmt.Fprintf(&buf, "go_heap_inuse: %s (%d bytes)\n", formatBytesIEC(ms.HeapInuse), ms.HeapInuse)
	fmt.Fprintf(&buf, "go_heap_sys: %s (%d bytes)\n", formatBytesIEC(ms.HeapSys), ms.HeapSys)
	fmt.Fprintf(&buf, "go_heap_objects: %d\n", ms.HeapObjects)
	fmt.Fprintf(&buf, "go_stack_inuse: %s (%d bytes)\n", formatBytesIEC(ms.StackInuse), ms.StackInuse)
	fmt.Fprintf(&buf, "go_sys: %s (%d bytes)\n", formatBytesIEC(ms.Sys), ms.Sys)
	fmt.Fprintf(&buf, "go_num_gc: %d\n", ms.NumGC)

	if m.extSummary != nil {
		if exts := m.extSummary(); len(exts) > 0 {
			fmt.Fprintf(&buf, "\n## Active Extensions\n")
			for _, e := range exts {
				fmt.Fprintf(&buf, "- %s: state=%s pid=%d last_rss=%s peak_rss=%s\n",
					e.ID, e.State, e.PID, formatBytesIEC(e.LastRSSBytes), formatBytesIEC(e.PeakRSSBytes))
			}
		}
	}

	severePct := m.severePct
	if severePct <= 0 {
		severePct = memSnapSeverePct
	}
	if pct >= severePct {
		fmt.Fprintf(&buf, "\n## Profiles\nprofiles skipped under severe memory pressure (%.1f%% >= %.0f%%); lightweight summary only\n", pct, severePct)
	} else {
		maxSec := m.maxSection
		if maxSec <= 0 {
			maxSec = memSnapMaxSectionBytes
		}
		profileFn := m.writeProfile
		if profileFn == nil {
			profileFn = defaultWriteProfile
		}
		m.writeBoundedProfileSection(&buf, "Heap Profile (debug=1)", "heap", 1, maxSec, profileFn)
		m.writeBoundedProfileSection(&buf, "Goroutine Profile (debug=1)", "goroutine", 1, maxSec, profileFn)
	}

	// Publish + prune serialized per directory to prevent concurrent pruning races.
	dirMu := snapshotDirLock(m.dir)
	dirMu.Lock()
	defer dirMu.Unlock()

	seq := memSnapSeq.Add(1)
	name := fmt.Sprintf("mem-snap-%s-s%09d-%s-pid%d.txt", at.UTC().Format("20060102T150405.000000000Z"), seq, role, os.Getpid())
	writeFn := m.writeFile
	if writeFn == nil {
		writeFn = defaultWriteMemSnapshotFile
	}
	fullPath, err := writeFn(m.dir, name, buf.Bytes())
	if err != nil {
		return "", err
	}
	pruneMemSnapshotsLocked(m.dir, m.keep)
	return fullPath, nil
}

func (m *memSnapshotter) writeBoundedProfileSection(dst *bytes.Buffer, title, profile string, debug, maxSec int, writeFn func(io.Writer, string, int) error) {
	budget := maxSec
	if avail := memSnapMaxTotalBytes - dst.Len(); avail < budget {
		budget = avail
	}
	if budget <= 0 {
		return
	}
	fmt.Fprintf(dst, "\n## %s\n", title)
	lw := &limitedSectionWriter{dst: dst, remaining: budget}
	err := writeFn(lw, profile, debug)
	if lw.truncated || errors.Is(err, errSectionLimit) {
		fmt.Fprintf(dst, "\n... (truncated at %d bytes)\n", budget)
	}
}

// pruneMemSnapshotsLocked removes oldest managed high-memory snapshots beyond
// keep. Files that do not strictly match memSnapFileRe are never touched.
func pruneMemSnapshotsLocked(dir string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("sysmon: read memory snapshot dir %s: %v", dir, err)
		return
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && memSnapFileRe.MatchString(e.Name()) {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if excess := len(files) - keep; excess > 0 {
		for _, name := range files[:excess] {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				log.Printf("sysmon: prune memory snapshot %s: %v", name, err)
			}
		}
	}
}
