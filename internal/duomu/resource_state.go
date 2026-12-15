package duomu

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// superGuard groups the resource-guard and idle-GC state embedded in Super.
type superGuard struct {
	resGuard resourceGuardState // per-machine memory/load watermarks and RSS guard
	gc       workerGCState      // idle managed-worker lossless hibernation GC
	nodes    nodeActivityState  // real node tunnel disconnect/reconnect incidents
}

const (
	memWarnPctEnv    = "DUOMU_MEM_WARN_PCT"
	workerRSSWarnEnv = "DUOMU_WORKER_RSS_WARN"
	resourceGuardRef = "resource-guard"

	guardKiB uint64 = 1024
	guardMiB uint64 = 1024 * guardKiB
	guardGiB uint64 = 1024 * guardMiB

	guardCacheTTL                = 15 * time.Second
	guardStaleTTL                = 60 * time.Second
	guardRemoteTimeout           = 2 * time.Second
	guardAlertCooldown           = 15 * time.Minute
	guardRSSNormalInterval       = 30 * time.Second
	guardConfirmSamples          = 2
	guardCriticalSurfaceDelay    = 90 * time.Second
	guardWarnIdleLimit           = 2 * time.Minute
	guardCritIdleLimit           = 30 * time.Second
	guardWarnFloorLarge          = 4 * guardGiB
	guardWarnFloorSmall          = 2 * guardGiB
	guardWarnSmallHostMax        = 32 * guardGiB
	guardCritFloor               = 2 * guardGiB
	guardHysteresisMinGap        = 512 * guardMiB
	guardWorkerRSSWarnCap        = 24 * guardGiB
	guardPSICritEnter            = 15.0
	guardPSICritExit             = 10.0
	guardLoadWarnEnterMult       = 1.5
	guardLoadWarnExitMult        = 1.0
	guardLoadCritEnterMult       = 3.0
	guardLoadCritExitMult        = 2.0
	guardDarwinLoadMinCPUPercent = 90.0
)

type guardLevel uint8

const (
	guardLevelNormal guardLevel = iota
	guardLevelWarning
	guardLevelCritical
)

func (l guardLevel) String() string {
	switch l {
	case guardLevelWarning:
		return "warning"
	case guardLevelCritical:
		return "critical"
	default:
		return "ok"
	}
}

// guardDimension tracks one independent resource axis (memory or load) with its
// own hysteresis and 2-sample confirmation so spikes on one axis never hijack
// the confirmation state of the other.
type guardDimension struct {
	level   guardLevel
	pending guardLevel
	streak  int
}

func (d *guardDimension) advance(cand guardLevel) bool {
	prev := d.level
	if cand == d.level {
		d.pending, d.streak = d.level, 0
		return false
	}
	if cand == d.pending {
		d.streak++
	} else if cand > d.level && d.pending > d.level && d.streak >= guardConfirmSamples-1 {
		// Normal -> Warn(1) -> Crit(2): confirms Warning immediately while keeping Critical pending.
		d.level = min(cand, d.pending)
		d.pending, d.streak = cand, 1
		return d.level != prev
	} else {
		d.pending, d.streak = cand, 1
	}
	if d.streak >= guardConfirmSamples {
		d.level = cand
		d.pending, d.streak = cand, 0
		return d.level != prev
	}
	return false
}

func (d *guardDimension) resetPending() {
	d.pending, d.streak = d.level, 0
}

func (d *guardDimension) resetAll() {
	d.level, d.pending, d.streak = guardLevelNormal, guardLevelNormal, 0
}

type memThresholds struct {
	WarnEnter, WarnExit, CritEnter, CritExit uint64
}

type workerRSSStat struct {
	Name, Machine, PaneID, WorkspaceID string
	Worker                             *Worker
	CreatedAt, SampledAt               time.Time
	Managed                            bool
	ShellPID                           int
	RSSBytes                           uint64
}

type machineResourceState struct {
	sample                                  HostResourceSample
	valid, refreshing                       bool
	fetchedAt, lastAttemptAt, lastSampledAt time.Time
	lastRSSCheck                            time.Time
	memDim, loadDim                         guardDimension
	level                                   guardLevel
	reason                                  string
	lastWarnAlert, lastCritAt               time.Time
	lastFreshLevel                          guardLevel
	incidentID                              string
	machineLabel                            string
	abnormalSince, criticalSince            time.Time
	alertVisible                            bool
	mutedUntil                              time.Time
	lastRSSWarn                             map[string]time.Time
	rssCursor                               int
	oomAdjSynced                            map[string]bool
	oomAdjLogged                            bool
}

// resourceGuardState tracks per-machine memory/load samples, independent
// hysteresis dimensions, and alert cooldowns. Uses its own mutex and never
// nests with Super.mu or holds locks across HTTP/proc/exec I/O.
type resourceGuardState struct {
	mu                                              sync.Mutex
	machines                                        map[string]*machineResourceState
	cacheTTL, staleTTL, alertCooldown, rssNormalInt time.Duration
	readHostFn                                      func() (HostResourceSample, bool)
	readTreeRSSFn                                   func([]int) map[int]uint64
	getenvFn                                        func(string) string
	numCPUFn                                        func() int
	goosOverride                                    string
	procRootOverride                                string
	selfPIDFn                                       func() int
}

func (rg *resourceGuardState) entryLocked(machine string) *machineResourceState {
	if rg.machines == nil {
		rg.machines = map[string]*machineResourceState{}
	}
	if rg.machines[machine] == nil {
		rg.machines[machine] = &machineResourceState{}
	}
	return rg.machines[machine]
}

func (rg *resourceGuardState) goos() string {
	if rg != nil && rg.goosOverride != "" {
		return rg.goosOverride
	}
	return runtime.GOOS
}

func (rg *resourceGuardState) procRoot() string {
	if rg != nil && rg.procRootOverride != "" {
		return rg.procRootOverride
	}
	return defaultProcRoot
}

func (rg *resourceGuardState) selfPID() int {
	if rg != nil && rg.selfPIDFn != nil {
		return rg.selfPIDFn()
	}
	return os.Getpid()
}

func (rg *resourceGuardState) numCPU() int {
	if rg != nil && rg.numCPUFn != nil {
		return rg.numCPUFn()
	}
	return runtime.NumCPU()
}

func (rg *resourceGuardState) readHost(sysmon *sysMonitor) (HostResourceSample, bool) {
	if rg != nil && rg.readHostFn != nil {
		return rg.readHostFn()
	}
	return readHostResourcesAt(rg.goos(), rg.procRoot(), rg.numCPU(), sysmon)
}

func (rg *resourceGuardState) readTreeRSS(pids []int) map[int]uint64 {
	if rg != nil && rg.readTreeRSSFn != nil {
		return rg.readTreeRSSFn(pids)
	}
	return readProcessTreeRSSMapAt(rg.goos(), rg.procRoot(), pids)
}

func (rg *resourceGuardState) getenv(k string) string {
	get := os.Getenv
	if rg != nil && rg.getenvFn != nil {
		get = rg.getenvFn
	}
	if v := get(k); v != "" {
		return v
	}
	if rest, ok := strings.CutPrefix(k, "DUOMU_"); ok {
		return get("COLLIE_" + rest)
	}
	return ""
}

func (s *Server) resGuardPtr() *resourceGuardState {
	if s != nil && s.sup != nil {
		return &s.sup.resGuard
	}
	return nil
}

// ---- Thresholds, independent hysteresis, and formatting ----

func guardDur(v, def time.Duration) time.Duration {
	if v < 0 {
		return 0
	}
	if v > 0 {
		return v
	}
	return def
}

func pctBytes(total uint64, pct float64) uint64 {
	if total == 0 || pct <= 0 {
		return 0
	}
	return uint64(float64(total) * (pct / 100.0))
}

func calcMemThresholds(totalBytes uint64, warnPctEnv string) (memThresholds, bool) {
	if totalBytes == 0 {
		return memThresholds{}, false
	}
	warnPct := 15.0
	if s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(warnPctEnv), "%")); s != "" {
		if v, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v <= 95 {
			warnPct = v
		}
	}
	warnFloor := guardWarnFloorLarge
	if totalBytes < guardWarnSmallHostMax {
		warnFloor = guardWarnFloorSmall
	}
	warnFloor = min(warnFloor, totalBytes/3)
	warnEnter := max(pctBytes(totalBytes, warnPct), warnFloor)

	critPct := 8.0
	if warnPct < 13.5 {
		critPct = warnPct * 0.6
	}
	minBand := min(400*guardMiB, max(uint64(2), warnEnter/4))
	critCap := warnEnter - minBand
	critFloor := min(guardCritFloor, critCap)
	critEnter := min(max(pctBytes(totalBytes, critPct), critFloor), critCap)
	if critEnter == 0 {
		critEnter = max(uint64(1), warnEnter/2)
	}

	critGap := min(guardHysteresisMinGap, max(uint64(1), (warnEnter-critEnter)/2))
	critExit := max(pctBytes(totalBytes, 12.0), critEnter+critGap)
	if critExit > warnEnter {
		critExit = warnEnter
	}

	warnGap := min(guardHysteresisMinGap, max(uint64(1), (totalBytes-warnEnter)/4))
	warnExit := max(pctBytes(totalBytes, min(warnPct+4.0, 98.0)), warnEnter+warnGap)
	if warnExit >= totalBytes {
		warnExit = warnEnter + max(uint64(1), (totalBytes-warnEnter)/2)
	}
	return memThresholds{WarnEnter: warnEnter, WarnExit: warnExit, CritEnter: critEnter, CritExit: critExit}, true
}

func classifyMemCandidate(cur guardLevel, avail uint64, psiFull float64, th memThresholds) guardLevel {
	// A PSI spike is corroborating evidence, not an independent trigger: host
	// pressure noise must not escalate while the cgroup still has room below
	// the warning exit line. Once Critical, the lower PSI exit threshold keeps
	// the hysteresis until pressure eases.
	psiEnter := psiFull >= guardPSICritEnter && avail < th.WarnExit
	psiHold := cur == guardLevelCritical && psiFull >= guardPSICritExit
	psiCrit := psiEnter || psiHold
	switch {
	case avail < th.CritEnter || psiCrit || (cur == guardLevelCritical && avail < th.CritExit):
		return guardLevelCritical
	case avail < th.WarnEnter || (cur >= guardLevelWarning && avail < th.WarnExit):
		return guardLevelWarning
	default:
		return guardLevelNormal
	}
}

func classifyLoadCandidate(cur guardLevel, s HostResourceSample) guardLevel {
	if !s.HasLoad || s.Cores <= 0 {
		return guardLevelNormal
	}
	// Darwin load includes threads waiting on I/O and waking from sleep. High
	// load alone is not CPU saturation; require the simultaneous CPU sample.
	if s.OS == "darwin" && (s.CPU == nil || *s.CPU < guardDarwinLoadMinCPUPercent) {
		return guardLevelNormal
	}
	c := float64(s.Cores)
	switch {
	case s.Load1 > guardLoadCritEnterMult*c || (cur == guardLevelCritical && s.Load1 >= guardLoadCritExitMult*c):
		return guardLevelCritical
	case s.Load1 > guardLoadWarnEnterMult*c || (cur >= guardLevelWarning && s.Load1 >= guardLoadWarnExitMult*c):
		return guardLevelWarning
	default:
		return guardLevelNormal
	}
}

func formatGuardReason(s HostResourceSample, memLvl, loadLvl guardLevel) string {
	var parts []string
	if memLvl >= guardLevelWarning && s.TotalBytes > 0 {
		p := fmt.Sprintf("可用内存 %s / %s (%.1f%%)", formatBytesIEC(s.AvailableBytes), formatBytesIEC(s.TotalBytes), memAvailPct(s))
		if s.PSIFullAvg10 >= guardPSICritEnter {
			p += fmt.Sprintf("，PSI full=%.1f", s.PSIFullAvg10)
		}
		parts = append(parts, p)
	}
	if loadLvl >= guardLevelWarning && s.HasLoad && s.Cores > 0 {
		parts = append(parts, fmt.Sprintf("1m 负载 %.2f / %d 核", s.Load1, s.Cores))
	}
	return strings.Join(parts, "；")
}

func (m *machineResourceState) resetExpired() {
	m.valid = false
	m.fetchedAt = time.Time{}
	m.lastSampledAt = time.Time{}
	m.memDim.resetAll()
	m.loadDim.resetAll()
	m.level = guardLevelNormal
	m.reason = ""
}

func (m *machineResourceState) reentryPending() bool {
	return m.level == guardLevelNormal && m.lastFreshLevel >= guardLevelWarning &&
		(m.memDim.pending > guardLevelNormal || m.loadDim.pending > guardLevelNormal)
}

func (m *machineResourceState) recordSample(sample HostResourceSample, now time.Time, warnPctEnv string, staleTTL time.Duration) (prevLevel, newLevel guardLevel, changed bool) {
	m.lastAttemptAt = now
	if !m.fetchedAt.IsZero() && now.Sub(m.fetchedAt) > staleTTL {
		m.resetExpired()
	}
	prevLevel = m.level
	if !sample.SampledAt.IsZero() && !m.lastSampledAt.IsZero() && !sample.SampledAt.After(m.lastSampledAt) {
		return prevLevel, m.level, false
	}
	var age time.Duration
	if sample.SampleAgeMs > 0 {
		age = time.Duration(sample.SampleAgeMs) * time.Millisecond
	}
	if age > staleTTL {
		m.resetExpired()
		return prevLevel, m.level, false
	}
	m.sample = sample
	m.valid = sample.TotalBytes > 0
	if !sample.SampledAt.IsZero() {
		m.lastSampledAt = sample.SampledAt
	}
	m.fetchedAt = now.Add(-age)
	th, ok := calcMemThresholds(sample.TotalBytes, warnPctEnv)
	if !ok {
		return prevLevel, m.level, false
	}
	memCand := classifyMemCandidate(m.memDim.level, sample.AvailableBytes, sample.PSIFullAvg10, th)
	loadCand := classifyLoadCandidate(m.loadDim.level, sample)
	m.memDim.advance(memCand)
	m.loadDim.advance(loadCand)
	m.level = max(m.memDim.level, m.loadDim.level)
	m.reason = formatGuardReason(sample, m.memDim.level, m.loadDim.level)
	// Expiry resets confirmation so the breaker fails open, but it is not a
	// recovery. Keep the incident and last confirmed level while fresh danger
	// is being confirmed again; only a fresh normal sample can close it.
	reentryPending := m.reentryPending()
	if m.level == guardLevelNormal && !reentryPending {
		m.abnormalSince = time.Time{}
		m.criticalSince = time.Time{}
		m.incidentID = ""
		m.alertVisible = false
	} else if m.level != guardLevelNormal {
		if m.lastFreshLevel == guardLevelNormal || m.abnormalSince.IsZero() {
			m.abnormalSince = now
			m.incidentID = uuid4()
		}
		if m.level == guardLevelCritical {
			if m.lastFreshLevel != guardLevelCritical || m.criticalSince.IsZero() {
				m.criticalSince = now
				m.alertVisible = false
			}
		} else {
			m.criticalSince = time.Time{}
			m.alertVisible = false
		}
	}
	if !reentryPending {
		m.lastFreshLevel = m.level
	}
	if m.level != prevLevel {
		return prevLevel, m.level, true
	}
	return prevLevel, m.level, false
}

func (m *machineResourceState) recordSampleFailure(now time.Time, staleTTL time.Duration) {
	m.lastAttemptAt = now
	m.memDim.resetPending()
	m.loadDim.resetPending()
	if m.fetchedAt.IsZero() || now.Sub(m.fetchedAt) > staleTTL {
		m.resetExpired()
	}
}

func parseByteLimitEnv(raw string, totalBytes uint64) (bytes uint64, disabled, ok bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "auto" {
		return 0, false, false
	}
	if s == "off" || s == "0" || s == "none" || s == "disabled" {
		return 0, true, true
	}
	if strings.HasSuffix(s, "%") && totalBytes > 0 {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		if err != nil || v <= 0 || v > 100 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false, false
		}
		return pctBytes(totalBytes, v), false, true
	}
	mult := uint64(1)
	switch {
	case strings.HasSuffix(s, "gib"):
		mult, s = guardGiB, strings.TrimSuffix(s, "gib")
	case strings.HasSuffix(s, "g"):
		mult, s = guardGiB, strings.TrimSuffix(s, "g")
	case strings.HasSuffix(s, "mib"):
		mult, s = guardMiB, strings.TrimSuffix(s, "mib")
	case strings.HasSuffix(s, "m"):
		mult, s = guardMiB, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "kib"):
		mult, s = guardKiB, strings.TrimSuffix(s, "kib")
	case strings.HasSuffix(s, "k"):
		mult, s = guardKiB, strings.TrimSuffix(s, "k")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, false
	}
	return uint64(v * float64(mult)), false, true
}

func calcWorkerRSSSoftThreshold(totalBytes uint64, warnEnv string) uint64 {
	softBytes := guardWorkerRSSWarnCap
	if totalBytes > 0 {
		softBytes = min(softBytes, pctBytes(totalBytes, 30.0))
	}
	if v, disabled, ok := parseByteLimitEnv(warnEnv, totalBytes); ok {
		if disabled {
			return 0
		}
		return v
	}
	return softBytes
}

func formatBytesIEC(b uint64) string {
	switch {
	case b >= guardGiB:
		return fmt.Sprintf("%.1f GiB", float64(b)/float64(guardGiB))
	case b >= guardMiB:
		return fmt.Sprintf("%.0f MiB", float64(b)/float64(guardMiB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func memAvailPct(s HostResourceSample) float64 {
	if s.TotalBytes == 0 {
		return 0
	}
	return (float64(s.AvailableBytes) / float64(s.TotalBytes)) * 100.0
}

func formatTopWorkerRSS(stats []workerRSSStat, limit int) string {
	if len(stats) == 0 || limit <= 0 {
		return ""
	}
	cp := append([]workerRSSStat(nil), stats...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].RSSBytes != cp[j].RSSBytes {
			return cp[i].RSSBytes > cp[j].RSSBytes
		}
		return cp[i].Name < cp[j].Name
	})
	var parts []string
	for _, s := range cp {
		if s.RSSBytes == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%s", s.Name, formatBytesIEC(s.RSSBytes)))
		if len(parts) >= limit {
			break
		}
	}
	return strings.Join(parts, ", ")
}
