package duomu

import (
	"path/filepath"
	"strconv"
	"strings"
)

// CPU quota detection for the process's cgroup. It mirrors the memory lookup
// by walking from the leaf cgroup up to the controller mount root, so a quota
// set only on an ancestor slice (a systemd --user service without delegated
// CPU accounting) is still detected. The generic ancestor walk and its mount
// boundary checks live in resource_cgroup_linux.go.

// parseCPUQuotaV2 parses cpu.max ("max $period" or "$quota $period").
func parseCPUQuotaV2(raw string) (quota int64, constrained bool) {
	fields := strings.Fields(raw)
	if len(fields) == 0 || fields[0] == "max" {
		return 0, false
	}
	q, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || q <= 0 {
		return 0, false
	}
	return q, true
}

// parseCPUQuotaV1 parses cpu.cfs_quota_us / cpu.cfs_period_us. A negative
// quota (normally -1) means unlimited.
func parseCPUQuotaV1(quotaRaw, periodRaw string) (quota, period int64, constrained bool) {
	q, err := strconv.ParseInt(strings.TrimSpace(quotaRaw), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	p, _ := strconv.ParseInt(strings.TrimSpace(periodRaw), 10, 64)
	return q, p, q > 0
}

// parseCPUInfoPhysicalCores counts distinct physical cores from
// physical id/core id pairs; falls back to logical processor count when the
// topology fields are absent.
func parseCPUInfoPhysicalCores(raw string) int {
	type coreKey struct{ phys, core string }
	seen := map[coreKey]bool{}
	processors := 0
	var phys, core string
	havePhys, haveCore := false, false
	flush := func() {
		if havePhys && haveCore {
			seen[coreKey{phys, core}] = true
		}
		phys, core = "", ""
		havePhys, haveCore = false, false
	}
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "processor":
			flush()
			processors++
		case "physical id":
			phys, havePhys = strings.TrimSpace(v), true
		case "core id":
			core, haveCore = strings.TrimSpace(v), true
		}
	}
	flush()
	if len(seen) > 0 {
		return len(seen)
	}
	return processors
}

// linuxCPUConstrained reports whether the process runs under a finite CPU
// quota, either on a v2 unified hierarchy or a v1 cpu controller. When the
// leaf cgroup carries no quota, the ancestor walk finds one on a parent
// slice; a reported processor count below the physical core count is the
// final fallback.
func linuxCPUConstrained(fsRoot, procRoot string, self cgroupSelfPaths, mounts []mountInfoEntry, numCPU int) bool {
	if m, ok := findCgroup2Mount(mounts); ok && self.v2Path != "" {
		mountRoot := filepath.Join(fsRoot, m.MountPoint)
		leaf := resolveCgroupDir(fsRoot, m.MountPoint, self.v2Path)
		_, constrained := findCgroupAncestorDir(mountRoot, leaf, func(dir string) bool {
			_, ok := parseCPUQuotaV2(readCgroupFile(dir, "cpu.max"))
			return ok
		})
		if constrained {
			return true
		}
	}
	if m, ok := findCgroupV1Mount(mounts, "cpu"); ok && self.cpuPath != "" {
		mountRoot := filepath.Join(fsRoot, m.MountPoint)
		leaf := resolveCgroupDir(fsRoot, m.MountPoint, self.cpuPath)
		_, constrained := findCgroupAncestorDir(mountRoot, leaf, func(dir string) bool {
			_, _, ok := parseCPUQuotaV1(
				readCgroupFile(dir, "cpu.cfs_quota_us"),
				readCgroupFile(dir, "cpu.cfs_period_us"),
			)
			return ok
		})
		if constrained {
			return true
		}
	}
	if cores := parseCPUInfoPhysicalCores(readCgroupFile(procRoot, "cpuinfo")); cores > numCPU && numCPU > 0 {
		return true
	}
	return false
}
