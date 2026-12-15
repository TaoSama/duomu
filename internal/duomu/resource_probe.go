package duomu

import (
	"bufio"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	nodeResourcesPath     = "/api/node/resources"
	nodeOOMAdjPath        = "/api/node/oom-adj"
	defaultProcRoot       = "/proc"
	guardMaxNodeQueryPIDs = 32
	guardOOMBatchRoots    = 16
	workerOOMScoreAdj     = 500
)

func guardRunCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

// HostResourceSample captures a point-in-time host RAM, load, and CPU core snapshot.
// Reuses sysmon when fresh and supplements Linux PSI; works identically on cgroup v1 and v2.
type HostResourceSample struct {
	TotalBytes     uint64    `json:"total_bytes"`
	AvailableBytes uint64    `json:"available_bytes"`
	SwapTotalBytes uint64    `json:"swap_total_bytes,omitempty"`
	SwapFreeBytes  uint64    `json:"swap_free_bytes,omitempty"`
	Load1          float64   `json:"load1,omitempty"`
	HasLoad        bool      `json:"has_load,omitempty"`
	CPU            *float64  `json:"cpu,omitempty"`
	Cores          int       `json:"cores,omitempty"`
	PSISomeAvg10   float64   `json:"psi_some_avg10,omitempty"`
	PSIFullAvg10   float64   `json:"psi_full_avg10,omitempty"`
	SampledAt      time.Time `json:"sampled_at,omitempty"`
	SampleAgeMs    int64     `json:"sample_age_ms,omitempty"`
	OS             string    `json:"os,omitempty"`
}

type nodeResourcesResponse struct {
	HostResourceSample
	TreeRSS map[int]uint64 `json:"tree_rss,omitempty"`
}

type oomAdjRoot struct {
	PID   int   `json:"pid"`
	Extra []int `json:"extra,omitempty"`
}

type oomAdjResponse struct {
	Bumped  int   `json:"bumped"`
	OKRoots []int `json:"ok_roots,omitempty"`
}

func parseMemValueBytes(fields []string) (uint64, bool) {
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, false
	}
	if len(fields) >= 2 {
		switch strings.ToLower(fields[1]) {
		case "kb", "kib":
			return v * guardKiB, true
		case "mb", "mib":
			return v * guardMiB, true
		case "gb", "gib":
			return v * guardGiB, true
		}
	}
	return v, true
}

func parseLinuxMemInfo(raw string) (HostResourceSample, bool) {
	var s HostResourceSample
	var hasTotal, hasAvail, hasFree bool
	var memFree, buffers, cached uint64
	for _, line := range strings.Split(raw, "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v, vok := parseMemValueBytes(strings.Fields(rest))
		if !vok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "MemTotal":
			s.TotalBytes, hasTotal = v, true
		case "MemAvailable":
			s.AvailableBytes, hasAvail = v, true
		case "MemFree":
			memFree, hasFree = v, true
		case "Buffers":
			buffers = v
		case "Cached":
			cached = v
		case "SwapTotal":
			s.SwapTotalBytes = v
		case "SwapFree":
			s.SwapFreeBytes = v
		}
	}
	if !hasTotal || s.TotalBytes == 0 || (!hasAvail && !hasFree) {
		return HostResourceSample{}, false
	}
	if !hasAvail {
		s.AvailableBytes = memFree + buffers + cached
	}
	s.AvailableBytes = min(s.AvailableBytes, s.TotalBytes)
	return s, true
}

func parseLinuxLoad1(raw string) (float64, bool) {
	f := strings.Fields(raw)
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func parseLinuxPSIMemory(raw string) (someAvg10, fullAvg10 float64) {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		var dst *float64
		if fields[0] == "some" {
			dst = &someAvg10
		} else if fields[0] == "full" {
			dst = &fullAvg10
		} else {
			continue
		}
		for _, tok := range fields[1:] {
			if valStr, ok := strings.CutPrefix(tok, "avg10="); ok {
				if v, err := strconv.ParseFloat(valStr, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
					*dst = v
				}
				break
			}
		}
	}
	return someAvg10, fullAvg10
}

func parseDarwinMemoryLevel(raw string, memTotal uint64) (uint64, bool) {
	if memTotal == 0 {
		return 0, false
	}
	level, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil || level > 100 {
		return 0, false
	}
	return memTotal * level / 100, true
}

func readDarwinMemoryAvailable(ctx context.Context, memTotal uint64) (uint64, bool) {
	raw, err := guardRunCmd(ctx, "sysctl", "-n", "kern.memorystatus_level")
	if err != nil {
		return 0, false
	}
	return parseDarwinMemoryLevel(string(raw), memTotal)
}

func parseDarwinLoad1(raw string) (float64, bool) {
	clean := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "{}"))
	return parseLinuxLoad1(clean)
}

func readHostResourcesAt(goos, procRoot string, numCPU int, sysmon *sysMonitor) (HostResourceSample, bool) {
	fsRoot := "/"
	if procRoot != defaultProcRoot {
		// Test fixtures point procRoot at a temp directory that also hosts the
		// simulated /sys hierarchy, so it serves as the filesystem root too.
		fsRoot = procRoot
	}
	return readHostResourcesAtRoots(goos, procRoot, fsRoot, numCPU, sysmon)
}

func readHostResourcesAtRoots(goos, procRoot, fsRoot string, numCPU int, sysmon *sysMonitor) (HostResourceSample, bool) {
	now := time.Now().UTC()
	// Reuse sysmon's 10s load and CPU sample when fresh. Darwin's available
	// memory comes from the kernel memory level rather than Activity Monitor's
	// memory-used figure, which excludes reusable file-backed and cached pages.
	if sysmon != nil && procRoot == defaultProcRoot {
		if sm, cores, ok := sysmon.latestSample(now); ok && sm.MemTotal > 0 {
			avail := uint64(0)
			if sm.MemUsed < sm.MemTotal {
				avail = sm.MemTotal - sm.MemUsed
			}
			sampledAt := time.Unix(sm.T, 0).UTC()
			ageMs := max(now.Sub(sampledAt).Milliseconds(), 0)
			s := HostResourceSample{
				TotalBytes:     sm.MemTotal,
				AvailableBytes: avail,
				CPU:            sm.CPU,
				Cores:          cores,
				OS:             goos,
				SampledAt:      sampledAt,
				SampleAgeMs:    ageMs,
			}
			if s.Cores <= 0 {
				s.Cores = numCPU
			}
			if sm.Load != nil && *sm.Load >= 0 {
				s.Load1, s.HasLoad = *sm.Load, true
			}
			if goos == "darwin" {
				ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
				defer cancel()
				available, ok := readDarwinMemoryAvailable(ctx, s.TotalBytes)
				if !ok {
					return HostResourceSample{}, false
				}
				s.AvailableBytes = available
			}
			if goos == "linux" {
				if psi, err := os.ReadFile(filepath.Join(procRoot, "pressure", "memory")); err == nil {
					s.PSISomeAvg10, s.PSIFullAvg10 = parseLinuxPSIMemory(string(psi))
				}
				applyLinuxContainerView(fsRoot, procRoot, numCPU, &s)
			}
			return s, true
		}
	}
	switch goos {
	case "linux":
		data, err := os.ReadFile(filepath.Join(procRoot, "meminfo"))
		if err != nil {
			return HostResourceSample{}, false
		}
		s, ok := parseLinuxMemInfo(string(data))
		if !ok {
			return HostResourceSample{}, false
		}
		if rawLoad, err := os.ReadFile(filepath.Join(procRoot, "loadavg")); err == nil {
			if l1, lok := parseLinuxLoad1(string(rawLoad)); lok {
				s.Load1, s.HasLoad = l1, true
			}
		}
		if psi, err := os.ReadFile(filepath.Join(procRoot, "pressure", "memory")); err == nil {
			s.PSISomeAvg10, s.PSIFullAvg10 = parseLinuxPSIMemory(string(psi))
		}
		applyLinuxContainerView(fsRoot, procRoot, numCPU, &s)
		s.Cores, s.OS, s.SampledAt = numCPU, "linux", now
		return s, true
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		rawTotal, err := guardRunCmd(ctx, "sysctl", "-n", "hw.memsize")
		if err != nil {
			return HostResourceSample{}, false
		}
		total, err := strconv.ParseUint(strings.TrimSpace(string(rawTotal)), 10, 64)
		if err != nil || total == 0 {
			return HostResourceSample{}, false
		}
		available, ok := readDarwinMemoryAvailable(ctx, total)
		if !ok {
			return HostResourceSample{}, false
		}
		s := HostResourceSample{TotalBytes: total, AvailableBytes: available}
		if rawLoad, err := guardRunCmd(ctx, "sysctl", "-n", "vm.loadavg"); err == nil {
			if l1, lok := parseDarwinLoad1(string(rawLoad)); lok {
				s.Load1, s.HasLoad = l1, true
			}
		}
		s.Cores, s.OS, s.SampledAt = numCPU, "darwin", now
		return s, true
	default:
		return HostResourceSample{}, false
	}
}

// ---- Process tree RSS aggregation ----

func parseLinuxProcStatus(raw string) (ppid int, rssBytes uint64, ok bool) {
	hasPPid := false
	for sc := bufio.NewScanner(strings.NewReader(raw)); sc.Scan(); {
		line := sc.Text()
		if rest, matched := strings.CutPrefix(line, "PPid:"); matched {
			if p, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
				ppid, hasPPid = p, true
			}
		} else if rest, matched := strings.CutPrefix(line, "VmRSS:"); matched {
			if v, vok := parseMemValueBytes(strings.Fields(rest)); vok {
				rssBytes = v
			}
			if hasPPid {
				break
			}
		}
	}
	return ppid, rssBytes, hasPPid
}

func readLinuxProcTree(procRoot string) (map[int][]int, map[int]uint64) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, nil
	}
	children, rss := make(map[int][]int, 256), make(map[int]uint64, 256)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "status"))
		if err != nil {
			continue
		}
		if ppid, bytes, ok := parseLinuxProcStatus(string(data)); ok {
			children[ppid] = append(children[ppid], pid)
			rss[pid] = bytes
		}
	}
	return children, rss
}

func parsePSProcessTree(raw string) (map[int][]int, map[int]uint64) {
	children, rss := make(map[int][]int, 256), make(map[int]uint64, 256)
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		rssKB, e3 := strconv.ParseUint(f[2], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || pid <= 0 {
			continue
		}
		children[ppid] = append(children[ppid], pid)
		rss[pid] = rssKB * 1024
	}
	return children, rss
}

func aggregateTreeRSS(rootPIDs []int, children map[int][]int, rss map[int]uint64) map[int]uint64 {
	out := make(map[int]uint64, len(rootPIDs))
	for _, root := range rootPIDs {
		if root <= 0 {
			continue
		}
		visited := map[int]bool{root: true}
		var sum uint64
		for q := []int{root}; len(q) > 0; q = q[1:] {
			cur := q[0]
			sum += rss[cur]
			for _, ch := range children[cur] {
				if ch > 0 && !visited[ch] {
					visited[ch] = true
					q = append(q, ch)
				}
			}
		}
		out[root] = sum
	}
	return out
}

func readProcessTreeRSSMapAt(goos, procRoot string, rootPIDs []int) map[int]uint64 {
	if len(rootPIDs) == 0 {
		return nil
	}
	switch goos {
	case "linux":
		children, rss := readLinuxProcTree(procRoot)
		if len(rss) == 0 {
			return nil
		}
		return aggregateTreeRSS(rootPIDs, children, rss)
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		raw, err := guardRunCmd(ctx, "ps", "-axo", "pid=,ppid=,rss=")
		if err != nil {
			return nil
		}
		children, rss := parsePSProcessTree(string(raw))
		if len(rss) == 0 {
			return nil
		}
		return aggregateTreeRSS(rootPIDs, children, rss)
	default:
		return nil
	}
}
