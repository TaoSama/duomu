package duomu

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	extDefaultOOMScoreAdj = 500
	extDefaultMemLimitMB  = 512
	extMaxMemLimitMB      = 65536
	extOOMWindow          = 15 * time.Minute
	extOOMTripCount       = 3
	extMemSampleEvery     = 15 * time.Second
	extCrashKeepPerExt    = 10
	extCrashKeepTotal     = 30
	extStdoutTailLines    = 20
)

type extIsolationConfig struct {
	OOMScoreAdjEnabled bool
	OOMScoreAdj        int
	MemLimitMB         int
}

// extIsolationInfo reports the active isolation controls applied to an
// extension subprocess.
type extIsolationInfo struct {
	ProcessGroup    int    `json:"pgid,omitempty"`
	OOMScoreAdj     *int   `json:"oom_score_adj,omitempty"`
	OOMApplied      bool   `json:"oom_applied,omitempty"`
	OOMAdjustedPIDs int    `json:"oom_adjusted_pids,omitempty"`
	OOMNote         string `json:"oom_note,omitempty"`
	MemLimitMB      int    `json:"mem_limit_mb,omitempty"`
	GoMemLimit      string `json:"gomemlimit,omitempty"`
}

// extMemObservation holds RSS and kernel OOM counters captured before and at exit.
type extMemObservation struct {
	LastRSSBytes         uint64 `json:"last_rss_bytes,omitempty"`
	PeakRSSBytes         uint64 `json:"peak_rss_bytes,omitempty"`
	MaxRSSBytes          uint64 `json:"maxrss_bytes,omitempty"`
	ObservedAt           string `json:"observed_at,omitempty"`
	ProcessCount         int    `json:"process_count,omitempty"`
	CgroupOOMKillsBefore uint64 `json:"cgroup_oom_kills_before,omitempty"`
	CgroupOOMKillsAfter  uint64 `json:"cgroup_oom_kills_after,omitempty"`
	CgroupOOMKillsDelta  uint64 `json:"cgroup_oom_kills_delta,omitempty"`
	HostMemUsedBytes     uint64 `json:"host_mem_used_bytes,omitempty"`
	HostMemTotalBytes    uint64 `json:"host_mem_total_bytes,omitempty"`
}

func (m extMemObservation) effectivePeakBytes() uint64 {
	peak := m.PeakRSSBytes
	if m.MaxRSSBytes > peak {
		peak = m.MaxRSSBytes
	}
	if m.LastRSSBytes > peak {
		peak = m.LastRSSBytes
	}
	return peak
}

func resolveExtIsolation(m *ExtManifest, settingMemLimitMB int) extIsolationConfig {
	cfg := extIsolationConfig{
		OOMScoreAdjEnabled: true,
		OOMScoreAdj:        extDefaultOOMScoreAdj,
		MemLimitMB:         extDefaultMemLimitMB,
	}
	if raw, ok := lookupDuomuEnv("EXT_OOM_SCORE_ADJ"); ok {
		v := strings.TrimSpace(strings.ToLower(raw))
		switch v {
		case "":
		case "off", "none", "false", "disabled":
			cfg.OOMScoreAdjEnabled = false
		default:
			if n, err := strconv.Atoi(v); err == nil {
				cfg.OOMScoreAdj = clampInt(n, -1000, 1000)
			}
		}
	}

	switch {
	case settingMemLimitMB < 0:
		cfg.MemLimitMB = 0
	case settingMemLimitMB > 0:
		cfg.MemLimitMB = min(settingMemLimitMB, extMaxMemLimitMB)
	case m != nil && m.Runtime.MemoryLimitMB < 0:
		cfg.MemLimitMB = 0
	case m != nil && m.Runtime.MemoryLimitMB > 0:
		cfg.MemLimitMB = min(m.Runtime.MemoryLimitMB, extMaxMemLimitMB)
	default:
		if raw, ok := lookupDuomuEnv("EXT_MEM_LIMIT_MB"); ok {
			v := strings.TrimSpace(strings.ToLower(raw))
			switch v {
			case "":
			case "off", "none", "false", "disabled", "0", "-1":
				cfg.MemLimitMB = 0
			default:
				if n, err := strconv.Atoi(v); err == nil && n > 0 {
					cfg.MemLimitMB = min(n, extMaxMemLimitMB)
				}
			}
		}
	}
	return cfg
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// extApplyMemLimitEnv sets GOMEMLIMIT for Go extension subprocesses when a soft
// memory limit is active and GOMEMLIMIT was not already explicitly injected.
func extApplyMemLimitEnv(env []string, limitMB int) ([]string, string) {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "GOMEMLIMIT" && strings.TrimSpace(v) != "" {
			return env, v
		}
	}
	if limitMB <= 0 {
		return env, ""
	}
	val := fmt.Sprintf("%dMiB", limitMB)
	return append(env, "GOMEMLIMIT="+val), val
}

type extExitDiagnosis struct {
	ExitCode      *int
	Signal        string
	SignalNum     int
	ErrorCategory string
	SuspectedOOM  bool
	OOMReason     string
	OOMSignature  string
	Evidence      []string
}

var extOOMLogPatterns = []string{
	"fatal error: runtime: out of memory",
	"cannot allocate memory",
	"out of memory",
	"memoryerror",
	"javascript heap out of memory",
	"oom-kill",
	"oom_kill",
	"memory limit exceeded",
}

// matchOOMLogPattern returns the fixed signature constant matched by line, or
// "" if none matched. Never returns raw log text.
func matchOOMLogPattern(line string) string {
	lower := strings.ToLower(line)
	for _, pat := range extOOMLogPatterns {
		if strings.Contains(lower, pat) {
			return pat
		}
	}
	return ""
}

// classifyExtExit derives structured, whitelist-only exit diagnostics. Shared
// cgroup oom_kill deltas are treated as supporting background evidence only and
// never trigger SuspectedOOM without process-level OOM evidence.
func classifyExtExit(exitErr error, stopReason string, mem extMemObservation, limitMB int, matchedOOMSignatures []string) extExitDiagnosis {
	var diag extExitDiagnosis
	if exitErr == nil {
		code := 0
		diag.ExitCode = &code
		diag.ErrorCategory = "clean_exit"
	} else {
		var ee *exec.ExitError
		if errors.As(exitErr, &ee) && ee.ProcessState != nil {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok {
				switch {
				case ws.Signaled():
					sig := ws.Signal()
					diag.Signal = sig.String()
					diag.SignalNum = int(sig)
					diag.ErrorCategory = "signaled"
				case ws.Exited():
					code := ws.ExitStatus()
					diag.ExitCode = &code
					diag.ErrorCategory = "exited"
				}
			} else if code := ee.ExitCode(); code >= 0 {
				diag.ExitCode = &code
				diag.ErrorCategory = "exited"
			}
		}
	}

	switch stopReason {
	case "init_failed":
		if extproto.IsCode(exitErr, extproto.ErrTimeout) {
			diag.ErrorCategory = "init_timeout"
		} else {
			diag.ErrorCategory = "init_error"
		}
	case "ping_timeout":
		diag.ErrorCategory = "ping_timeout"
	case "stdout_error":
		diag.ErrorCategory = "stdout_error"
	default:
		if diag.ErrorCategory == "" {
			diag.ErrorCategory = "process_error"
		}
	}

	unsolicitedSIGKILL := stopReason == "" && (diag.SignalNum == int(syscall.SIGKILL) || (diag.ExitCode != nil && *diag.ExitCode == 137))
	if unsolicitedSIGKILL {
		diag.SuspectedOOM = true
		if mem.CgroupOOMKillsDelta > 0 {
			diag.OOMReason = "sigkill_with_cgroup_oom"
		} else {
			diag.OOMReason = "sigkill_unsolicited"
		}
		if diag.ExitCode != nil && *diag.ExitCode == 137 {
			diag.Evidence = append(diag.Evidence, "exited with status 137 (SIGKILL) without supervisor stop")
		} else {
			diag.Evidence = append(diag.Evidence, "terminated by SIGKILL without supervisor stop")
		}
	}

	if len(matchedOOMSignatures) > 0 {
		sig := matchedOOMSignatures[len(matchedOOMSignatures)-1]
		diag.OOMSignature = sig
		if stopReason == "" {
			diag.SuspectedOOM = true
			if diag.OOMReason == "" {
				diag.OOMReason = "oom_log_signature"
			}
		}
		diag.Evidence = append(diag.Evidence, "matched OOM log signature: "+sig)
	}

	if mem.CgroupOOMKillsDelta > 0 {
		if unsolicitedSIGKILL {
			diag.Evidence = append(diag.Evidence, fmt.Sprintf("shared cgroup memory.events oom_kill increased by %d", mem.CgroupOOMKillsDelta))
		} else {
			diag.Evidence = append(diag.Evidence, fmt.Sprintf("shared cgroup memory.events oom_kill increased by %d (background only)", mem.CgroupOOMKillsDelta))
		}
	}

	if peak := mem.effectivePeakBytes(); peak > 0 && limitMB > 0 {
		limitBytes := uint64(limitMB) << 20
		if peak*100 >= limitBytes*80 {
			diag.Evidence = append(diag.Evidence, fmt.Sprintf("peak RSS %s reached >=80%% of %d MiB soft limit", formatBytesIEC(peak), limitMB))
		}
	}
	if mem.HostMemTotalBytes > 0 {
		pct := float64(mem.HostMemUsedBytes) * 100 / float64(mem.HostMemTotalBytes)
		if pct >= 85 {
			diag.Evidence = append(diag.Evidence, fmt.Sprintf("host memory usage was %.1f%%", pct))
		}
	}
	return diag
}

// extOOMCircuit tracks suspected OOM exits inside a sliding window and trips
// auto-restart pause once threshold is reached. It is intentionally independent
// of extRecovered so slow memory leaks that survive >1 minute still trip.
type extOOMCircuit struct {
	window    time.Duration
	threshold int
	events    []time.Time
}

func (c *extOOMCircuit) ensureDefaults() {
	if c.window <= 0 {
		c.window = extOOMWindow
	}
	if c.threshold <= 0 {
		c.threshold = extOOMTripCount
	}
}

func (c *extOOMCircuit) prune(now time.Time) int {
	c.ensureDefaults()
	cutoff := now.Add(-c.window)
	keep := c.events[:0]
	for _, at := range c.events {
		if !at.Before(cutoff) {
			keep = append(keep, at)
		}
	}
	c.events = keep
	return len(c.events)
}

func (c *extOOMCircuit) record(now time.Time) (recent int, tripped bool) {
	c.prune(now)
	c.events = append(c.events, now)
	return len(c.events), len(c.events) >= c.threshold
}
