package duomu

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// linuxContainerView is the resource perspective of the process's cgroup.
// The zero value means no limiting cgroup was detected: callers keep the
// host /proc readings untouched.
type linuxContainerView struct {
	// memLimited is true when a finite quota strictly below host MemTotal applies.
	memLimited   bool
	memTotal     uint64
	memAvailable uint64

	// psiCgroup carries the container directory's PSI readings (cgroup v2).
	psiCgroup bool
	psiSome   float64
	psiFull   float64
	// psiZero means a limiting cgroup without container PSI (cgroup v1): host
	// PSI must not be attributed to the container.
	psiZero bool

	// hideLoad is true when CPU quota is constrained and /proc/loadavg is not
	// virtualized by lxcfs, so the host-wide load average is meaningless here.
	hideLoad bool
}

type cgroupSelfPaths struct {
	v2Path     string // "0::<path>"
	memoryPath string // v1 memory controller relative path
	cpuPath    string // v1 cpu,cpuacct controller relative path
}

type mountInfoEntry struct {
	MountPoint string // mount point in this namespace
	FSType     string
	SuperOpts  string
}

// parseCgroupSelf parses /proc/self/cgroup. The unified line is "0::/path";
// v1 lines are "id:controller[,controller]:/path", e.g.
// "11:memory:/docker/abc" or "6:cpu,cpuacct:/".
func parseCgroupSelf(raw string) cgroupSelfPaths {
	var c cgroupSelfPaths
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 {
			continue
		}
		controllers, path := fields[1], fields[2]
		if fields[0] == "0" && controllers == "" {
			c.v2Path = path
			continue
		}
		for _, ctrl := range strings.Split(controllers, ",") {
			switch ctrl {
			case "memory":
				c.memoryPath = path
			case "cpu":
				c.cpuPath = path
			}
		}
	}
	return c
}

// parseMountInfoEntries parses /proc/self/mountinfo lines.
func parseMountInfoEntries(raw string) []mountInfoEntry {
	var out []mountInfoEntry
	for _, line := range strings.Split(raw, "\n") {
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f := strings.Fields(pre)
		g := strings.Fields(post)
		if len(f) < 5 || len(g) < 3 {
			continue
		}
		out = append(out, mountInfoEntry{
			MountPoint: unescapeMount(f[4]),
			FSType:     g[0],
			SuperOpts:  g[2],
		})
	}
	return out
}

func mountHasOpt(m mountInfoEntry, opt string) bool {
	for _, tok := range strings.Split(m.SuperOpts, ",") {
		if tok == opt {
			return true
		}
	}
	return false
}

func findCgroup2Mount(mounts []mountInfoEntry) (mountInfoEntry, bool) {
	for _, m := range mounts {
		if m.FSType == "cgroup2" {
			return m, true
		}
	}
	return mountInfoEntry{}, false
}

func findCgroupV1Mount(mounts []mountInfoEntry, controller string) (mountInfoEntry, bool) {
	for _, m := range mounts {
		if m.FSType == "cgroup" && mountHasOpt(m, controller) {
			return m, true
		}
	}
	return mountInfoEntry{}, false
}

// hasLoadavgMount reports whether /proc/loadavg has its own mount, which is
// how lxcfs presents a virtualized load average.
func hasLoadavgMount(mounts []mountInfoEntry) bool {
	for _, m := range mounts {
		if m.MountPoint == "/proc/loadavg" {
			return true
		}
	}
	return false
}

// cgroupDirCandidates lists the directories to try for a controller: the
// mount point joined with the /proc/self/cgroup relative path first, then the
// mount root itself. The latter covers runtimes that bind-mount the container
// cgroup directly onto the controller mount point.
func cgroupDirCandidates(fsRoot, mountPoint, relPath string) []string {
	base := filepath.Join(fsRoot, mountPoint)
	if relPath == "" || relPath == "/" || relPath == "." {
		return []string{base}
	}
	return []string{filepath.Join(base, relPath), base}
}

// resolveCgroupDir returns the first existing candidate directory.
func resolveCgroupDir(fsRoot, mountPoint, relPath string) string {
	candidates := cgroupDirCandidates(fsRoot, mountPoint, relPath)
	for _, dir := range candidates {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
	}
	return candidates[len(candidates)-1]
}

// cgroupDirWithinMountRoot reports whether dir is mountRoot itself or a
// descendant of it. A Relative path starting with ".." means the walk would
// escape the controller mount (for example a malformed or symlinked path).
func cgroupDirWithinMountRoot(mountRoot, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(mountRoot), filepath.Clean(dir))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// findCgroupAncestorDir walks startDir and its ancestors up to mountRoot
// (inclusive) and returns the first directory for which match reports true.
// The walk never leaves mountRoot.
func findCgroupAncestorDir(mountRoot, startDir string, match func(dir string) bool) (dir string, found bool) {
	root := filepath.Clean(mountRoot)
	dir = filepath.Clean(startDir)
	for {
		if !cgroupDirWithinMountRoot(root, dir) {
			return "", false
		}
		if match(dir) {
			return dir, true
		}
		if dir == root {
			return "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir || !cgroupDirWithinMountRoot(root, parent) {
			return "", false
		}
		dir = parent
	}
}

// findFiniteMemoryCgroupDir walks start and its ancestors up to mountRoot
// (inclusive) and returns the first directory whose limitFile holds a finite
// memory quota. A leaf with "max" or the v1 unlimited sentinel is skipped so
// the nearest limiting ancestor (typically a systemd slice) is found. The
// walk never leaves mountRoot.
func findFiniteMemoryCgroupDir(mountRoot, startDir, limitFile string) (dir string, limit uint64, found bool) {
	var finite uint64
	dir, found = findCgroupAncestorDir(mountRoot, startDir, func(d string) bool {
		raw := readCgroupFile(d, limitFile)
		if raw == "" {
			return false
		}
		lim, unlimited := parseCgroupLimit(raw)
		if unlimited || lim == 0 {
			return false
		}
		finite = lim
		return true
	})
	if !found {
		return "", 0, false
	}
	return dir, finite, true
}

// cgroupUnlimitedFloor is the kernel's sentinel range for an unlimited v1
// memory limit (typically 9223372036854771712 = 2^63-4096 or MaxInt64).
const cgroupUnlimitedFloor = uint64(1 << 62)

// parseCgroupLimit parses a cgroup byte limit. The literal "max" (v2) and
// the near-Int64 sentinel (v1) both mean unlimited.
func parseCgroupLimit(raw string) (limit uint64, unlimited bool) {
	s := strings.TrimSpace(raw)
	if s == "max" {
		return 0, true
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, true
	}
	if v >= cgroupUnlimitedFloor {
		return 0, true
	}
	return v, false
}

func parseCgroupUint(raw string) uint64 {
	v, _ := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	return v
}

// cgroupMemoryView derives quota total and available from limit, current usage
// and reclaimable file cache. workingSet = max(current - reclaimable, 0).
func cgroupMemoryView(limit, current, reclaimable uint64, limited bool) (total, available uint64) {
	if !limited || limit == 0 {
		return 0, 0
	}
	working := current
	if reclaimable < working {
		working -= reclaimable
	} else {
		working = 0
	}
	if working < limit {
		available = limit - working
	}
	return limit, available
}

// parseCgroupV2Reclaimable prefers inactive_file + active_file and falls back
// to the aggregated file field.
func parseCgroupV2Reclaimable(statRaw string) uint64 {
	kv := keyValues(statRaw, " ")
	if _, ok := kv["inactive_file"]; ok {
		return parseCgroupUint(kv["inactive_file"]) + parseCgroupUint(kv["active_file"])
	}
	if _, ok := kv["active_file"]; ok {
		return parseCgroupUint(kv["active_file"])
	}
	return parseCgroupUint(kv["file"])
}

// parseCgroupV1Reclaimable prefers total_inactive_file + total_active_file and
// falls back to cache - shmem - unevictable.
func parseCgroupV1Reclaimable(statRaw string) uint64 {
	kv := keyValues(statRaw, " ")
	if _, ok := kv["total_inactive_file"]; ok {
		return parseCgroupUint(kv["total_inactive_file"]) + parseCgroupUint(kv["total_active_file"])
	}
	if _, ok := kv["total_active_file"]; ok {
		return parseCgroupUint(kv["total_active_file"])
	}
	cache := parseCgroupUint(kv["cache"])
	shmem := parseCgroupUint(kv["shmem"])
	unevictable := parseCgroupUint(kv["unevictable"])
	if shmem+unevictable >= cache {
		return 0
	}
	return cache - shmem - unevictable
}

// readCgroupFile reads a cgroup control file under dir; a missing or
// unreadable file is an empty string so callers treat it as "not present".
func readCgroupFile(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return string(b)
}

// readLinuxContainerView inspects the cgroup hierarchy under procRoot (the
// /proc directory) and fsRoot (the filesystem root hosting mount points such
// as /sys/fs/cgroup). Host MemTotal is read from procRoot/meminfo.
func readLinuxContainerView(fsRoot, procRoot string, numCPU int) linuxContainerView {
	var v linuxContainerView
	selfRaw, err := os.ReadFile(filepath.Join(procRoot, "self", "cgroup"))
	if err != nil {
		return v
	}
	self := parseCgroupSelf(string(selfRaw))
	mounts := parseMountInfoEntries(readCgroupFile(procRoot, filepath.Join("self", "mountinfo")))
	loadavgVirtualized := hasLoadavgMount(mounts)
	cpuLimited := linuxCPUConstrained(fsRoot, procRoot, self, mounts, numCPU)
	v.hideLoad = cpuLimited && !loadavgVirtualized

	var hostMemTotal uint64
	if host, ok := parseLinuxMemInfo(readCgroupFile(procRoot, "meminfo")); ok {
		hostMemTotal = host.TotalBytes
	}

	// cgroup v2: the unified hierarchy carries memory and cpu files together.
	// In hybrid mode the cgroup2 mount (often at /sys/fs/cgroup/unified) has
	// no memory controller: memory.max/memory.pressure are absent and the real
	// quota lives in the v1 memory hierarchy. Such a v2 block must fall through
	// instead of returning a host-memory view.
	if m, ok := findCgroup2Mount(mounts); ok && self.v2Path != "" {
		mountRoot := filepath.Join(fsRoot, m.MountPoint)
		leaf := resolveCgroupDir(fsRoot, m.MountPoint, self.v2Path)
		memDir, limit, found := findFiniteMemoryCgroupDir(mountRoot, leaf, "memory.max")
		if found {
			current := parseCgroupUint(readCgroupFile(memDir, "memory.current"))
			reclaim := parseCgroupV2Reclaimable(readCgroupFile(memDir, "memory.stat"))
			total, avail := cgroupMemoryView(limit, current, reclaim, true)
			if total > 0 && (hostMemTotal == 0 || total < hostMemTotal) {
				v.memLimited, v.memTotal, v.memAvailable = true, total, avail
			}
		} else {
			memDir = leaf
		}
		// PSI is only attributable to v2 when the unified hierarchy actually
		// owns the memory controller for this cgroup. The finite limit may
		// sit at a limiting ancestor (a systemd user slice whose leaf has no
		// memory.max); probe the directory that supplied the quota so its
		// pressure is read instead of the host /proc pressure. A hybrid
		// cgroup2 mount without memory.max has no memory.pressure either;
		// the v1 branch zeroes PSI there.
		if readCgroupFile(memDir, "memory.max") != "" && (v.memLimited || cpuLimited) {
			v.psiCgroup = true
			if psi := readCgroupFile(memDir, "memory.pressure"); psi != "" {
				v.psiSome, v.psiFull = parseLinuxPSIMemory(psi)
			}
		}
		if v.memLimited {
			return v
		}
		if _, hasV1Memory := findCgroupV1Mount(mounts, "memory"); !hasV1Memory || self.memoryPath == "" {
			return v
		}
		// Hybrid: v2 has no usable memory quota; the v1 memory controller is
		// authoritative below.
		v.psiCgroup = false
		v.psiSome, v.psiFull = 0, 0
	}

	// cgroup v1: memory and cpu live in separate controller mounts.
	if m, ok := findCgroupV1Mount(mounts, "memory"); ok && self.memoryPath != "" {
		mountRoot := filepath.Join(fsRoot, m.MountPoint)
		leaf := resolveCgroupDir(fsRoot, m.MountPoint, self.memoryPath)
		dir, limit, found := findFiniteMemoryCgroupDir(mountRoot, leaf, "memory.limit_in_bytes")
		if found {
			usage := parseCgroupUint(readCgroupFile(dir, "memory.usage_in_bytes"))
			reclaim := parseCgroupV1Reclaimable(readCgroupFile(dir, "memory.stat"))
			total, avail := cgroupMemoryView(limit, usage, reclaim, true)
			if total > 0 && (hostMemTotal == 0 || total < hostMemTotal) {
				v.memLimited, v.memTotal, v.memAvailable = true, total, avail
			}
		}
		if v.memLimited || cpuLimited {
			// cgroup v1 has no container-level PSI; host PSI is not attributable.
			v.psiZero = true
		}
	}
	return v
}

// applyLinuxContainerView overlays the cgroup perspective onto a sample that
// already carries host /proc readings. Host fields are untouched unless the
// process is inside a limiting cgroup.
func applyLinuxContainerView(fsRoot, procRoot string, numCPU int, s *HostResourceSample) {
	if s == nil {
		return
	}
	v := readLinuxContainerView(fsRoot, procRoot, numCPU)
	if v.memLimited {
		s.TotalBytes = v.memTotal
		s.AvailableBytes = v.memAvailable
	}
	switch {
	case v.psiCgroup:
		s.PSISomeAvg10, s.PSIFullAvg10 = v.psiSome, v.psiFull
	case v.psiZero:
		s.PSISomeAvg10, s.PSIFullAvg10 = 0, 0
	}
	if v.hideLoad {
		s.Load1, s.HasLoad = 0, false
	}
}
