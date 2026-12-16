package duomu

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

var (
	extCrashSeq   atomic.Uint64
	snapDirLocksM sync.Mutex
	snapDirLocks  = map[string]*sync.Mutex{}
)

// Strict managed filename pattern:
// ext-crash-<YYYYMMDDTHHMMSS.nnnnnnnnnZ>-s<seq>-<extID>-pid<pid>.json
// Timestamp + monotonic sequence precede extID/PID so lexical order is strictly
// chronological even within the same second or with reversed PIDs/extension IDs.
var extCrashFileRe = regexp.MustCompile(`^ext-crash-(\d{8}T\d{6}\.\d{9}Z)-s(\d{9,})-([a-z0-9][a-z0-9_-]{0,31})-pid(\d+)\.json$`)

var safeProtoTokenRe = regexp.MustCompile(`^[A-Za-z0-9_.$:/-]{1,64}$`)

func snapshotDirLock(dir string) *sync.Mutex {
	clean := filepath.Clean(dir)
	snapDirLocksM.Lock()
	mu := snapDirLocks[clean]
	if mu == nil {
		mu = &sync.Mutex{}
		snapDirLocks[clean] = mu
	}
	snapDirLocksM.Unlock()
	return mu
}

// extCrashDir is the fixed per-host directory storing extension crash/OOM
// post-mortem snapshots.
func extCrashDir(home string) string {
	return filepath.Join(home, "diagnostics", "ext-crashes")
}

// extCrashSnapshot is the strictly whitelisted, secret-free post-mortem record
// saved whenever an extension subprocess exits unexpectedly. It intentionally
// omits raw stderr/stdout text, RPC error messages, and initialization free text.
type extCrashSnapshot struct {
	Timestamp           string            `json:"timestamp"`
	ExtensionID         string            `json:"extension_id"`
	ExtensionVersion    string            `json:"extension_version,omitempty"`
	HostOS              string            `json:"host_os"`
	HostArch            string            `json:"host_arch"`
	PID                 int               `json:"pid,omitempty"`
	StartedAt           string            `json:"started_at,omitempty"`
	UptimeSeconds       float64           `json:"uptime_seconds"`
	ExitCode            *int              `json:"exit_code,omitempty"`
	Signal              string            `json:"signal,omitempty"`
	SignalNum           int               `json:"signal_num,omitempty"`
	ErrorCategory       string            `json:"error_category,omitempty"`
	StopReason          string            `json:"stop_reason,omitempty"`
	SuspectedOOM        bool              `json:"suspected_oom"`
	OOMReason           string            `json:"oom_reason,omitempty"`
	OOMSignature        string            `json:"oom_signature,omitempty"`
	OOMEvidence         []string          `json:"oom_evidence,omitempty"`
	Isolation           extIsolationInfo  `json:"isolation"`
	Memory              extMemObservation `json:"memory"`
	StderrLineCount     int               `json:"stderr_line_count,omitempty"`
	StderrOOMSignatures []string          `json:"stderr_oom_signatures,omitempty"`
	StdoutFrameSummary  []string          `json:"stdout_frame_summary,omitempty"`
	StdoutNonJSONCount  int               `json:"stdout_non_json_count,omitempty"`
	OOMRecentCount      int               `json:"oom_recent_count,omitempty"`
	CircuitTripped      bool              `json:"circuit_tripped,omitempty"`
	SnapshotPath        string            `json:"snapshot_path,omitempty"`
}

// extCrashRef is the compact crash reference carried in extProcState for status
// and error views.
type extCrashRef struct {
	At             string `json:"at"`
	Summary        string `json:"summary"`
	Path           string `json:"path,omitempty"`
	SuspectedOOM   bool   `json:"suspected_oom,omitempty"`
	OOMReason      string `json:"oom_reason,omitempty"`
	ErrorCategory  string `json:"error_category,omitempty"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	Signal         string `json:"signal,omitempty"`
	PeakRSSBytes   uint64 `json:"peak_rss_bytes,omitempty"`
	CircuitTripped bool   `json:"circuit_tripped,omitempty"`
}

func saveExtCrashSnapshot(home string, snap *extCrashSnapshot) (string, error) {
	return saveExtCrashSnapshotWithLimits(home, snap, extCrashKeepPerExt, extCrashKeepTotal)
}

func saveExtCrashSnapshotWithLimits(home string, snap *extCrashSnapshot, keepPerExt, keepTotal int) (string, error) {
	if home == "" || snap == nil {
		return "", nil
	}
	dir := extCrashDir(home)
	mu := snapshotDirLock(dir)
	mu.Lock()
	defer mu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	at := time.Now().UTC()
	if snap.Timestamp != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, snap.Timestamp); err == nil {
			at = parsed.UTC()
		}
	} else {
		snap.Timestamp = at.Format(time.RFC3339Nano)
	}
	extID := sanitizeSnapshotToken(strings.ToLower(snap.ExtensionID))
	if extID == "" {
		extID = "ext"
	}
	if len(extID) > 32 {
		extID = extID[:32]
	}
	seq := extCrashSeq.Add(1)
	name := fmt.Sprintf("ext-crash-%s-s%09d-%s-pid%d.json", at.Format("20060102T150405.000000000Z"), seq, extID, max(snap.PID, 0))
	fullPath := filepath.Join(dir, name)

	// Marshal a local copy with SnapshotPath filled, and only assign
	// snap.SnapshotPath on the caller's struct AFTER atomic rename succeeds.
	toWrite := *snap
	toWrite.SnapshotPath = fullPath
	b, err := json.MarshalIndent(&toWrite, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	tmp := fullPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, fullPath); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	snap.SnapshotPath = fullPath
	pruneExtCrashSnapshotsLocked(dir, extID, keepPerExt, keepTotal)
	return fullPath, nil
}

func sanitizeSnapshotToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// pruneExtCrashSnapshotsLocked removes oldest managed crash snapshots beyond
// keepPerExt (for extID) and keepTotal (across all extensions). Unrelated files
// that do not strictly match extCrashFileRe are never touched.
func pruneExtCrashSnapshotsLocked(dir, extID string, keepPerExt, keepTotal int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("ext: read crash snapshot dir %s: %v", dir, err)
		return
	}
	type managedFile struct {
		name  string
		extID string
	}
	var all []managedFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		m := extCrashFileRe.FindStringSubmatch(name)
		if m == nil {
			continue // never touch unknown/unrelated files
		}
		all = append(all, managedFile{name: name, extID: m[3]})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].name < all[j].name })

	removed := map[string]bool{}
	removeFile := func(name string) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			log.Printf("ext: prune crash snapshot %s: %v", name, err)
			return
		}
		removed[name] = true
	}

	if keepPerExt > 0 && extID != "" {
		var mine []string
		for _, f := range all {
			if f.extID == extID {
				mine = append(mine, f.name)
			}
		}
		if excess := len(mine) - keepPerExt; excess > 0 {
			for _, name := range mine[:excess] {
				removeFile(name)
			}
		}
	}

	if keepTotal > 0 {
		remaining := all[:0]
		for _, f := range all {
			if !removed[f.name] {
				remaining = append(remaining, f)
			}
		}
		if excess := len(remaining) - keepTotal; excess > 0 {
			for _, f := range remaining[:excess] {
				removeFile(f.name)
			}
		}
	}
}

// summarizeExtFrame produces a strictly whitelisted envelope summary from an
// already-decoded protocol frame (avoiding a second JSON unmarshal). It records
// only safe frame kind, method/event name, and protocol error code — never
// params, result, or error.message free text.
func summarizeExtFrame(f extproto.Frame) string {
	var parts []string
	switch {
	case f.Method != "":
		parts = append(parts, "kind=request")
		if safeProtoTokenRe.MatchString(f.Method) {
			parts = append(parts, "method="+f.Method)
		}
	case f.Event != "":
		parts = append(parts, "kind=event")
		if safeProtoTokenRe.MatchString(f.Event) {
			parts = append(parts, "event="+f.Event)
		}
	case f.ID != "" || f.Error != nil:
		parts = append(parts, "kind=response")
	default:
		return ""
	}
	if f.Error != nil {
		if safeProtoTokenRe.MatchString(f.Error.Code) {
			parts = append(parts, "err_code="+f.Error.Code)
		} else {
			parts = append(parts, "err_code=unknown")
		}
	}
	return "[frame " + strings.Join(parts, " ") + "]"
}

func formatExtCrashSummary(snap *extCrashSnapshot, window time.Duration) string {
	if snap == nil {
		return ""
	}
	var base string
	switch {
	case snap.CircuitTripped:
		if window <= 0 {
			window = extOOMWindow
		}
		reason := snap.OOMReason
		if reason == "" {
			reason = "oom"
		}
		base = fmt.Sprintf("paused auto-restart after %d suspected OOM exits in %s (%s)", snap.OOMRecentCount, formatShortDuration(window), reason)
	case snap.SuspectedOOM:
		reason := snap.OOMReason
		if reason == "" {
			reason = "oom"
		}
		base = fmt.Sprintf("suspected OOM (%s)", reason)
	case snap.ErrorCategory == "ping_timeout":
		base = "ping timeout"
	case snap.ErrorCategory == "stdout_error":
		base = "stdout read error"
	case snap.ErrorCategory == "init_timeout":
		base = "initialize timeout"
	case snap.ErrorCategory == "init_error":
		base = "initialize failed"
	case snap.Signal != "":
		base = "signal: " + snap.Signal
	case snap.ExitCode != nil && *snap.ExitCode != 0:
		base = fmt.Sprintf("exit status %d", *snap.ExitCode)
	case snap.ExitCode != nil && *snap.ExitCode == 0:
		base = "unexpected clean exit"
	default:
		base = "unexpected exit"
	}
	if peak := snap.Memory.effectivePeakBytes(); peak > 0 {
		base += ", peak RSS " + formatBytesIEC(peak)
	}
	return base
}

func formatExtCrashError(snap *extCrashSnapshot, window time.Duration) string {
	summary := formatExtCrashSummary(snap, window)
	if snap != nil && snap.SnapshotPath != "" {
		return summary + "; snapshot: " + snap.SnapshotPath
	}
	return summary
}

func formatShortDuration(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return d.String()
}
