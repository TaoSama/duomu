package duomu

import (
	"os"
	"path/filepath"
	"testing"
)

func writeCgroupFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const cgroupTestHostMemInfo = "MemTotal:       67108864 kB\nMemFree:         2048000 kB\nMemAvailable:   10485760 kB\n" +
	"Buffers:         1048576 kB\nCached:          4194304 kB\nSwapTotal:       4194304 kB\nSwapFree:        4194304 kB\n"

const cgroupV2MountInfo = "100 1 0:30 / /sys/fs/cgroup rw,nosuid,nodev,noexec - cgroup2 cgroup2 rw\n"

const cgroupV1MountInfo = "110 1 0:31 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n" +
	"111 1 0:32 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"

func TestParseCgroupSelf(t *testing.T) {
	raw := "12:freezer:/\n" +
		"11:memory:/docker/abc\n" +
		"6:cpu,cpuacct:/docker/abc\n" +
		"0::/kubepods/pod/x\n"
	c := parseCgroupSelf(raw)
	if c.v2Path != "/kubepods/pod/x" || c.memoryPath != "/docker/abc" || c.cpuPath != "/docker/abc" {
		t.Fatalf("parsed self = %+v", c)
	}

	v2Only := parseCgroupSelf("0::/\n")
	if v2Only.v2Path != "/" || v2Only.memoryPath != "" || v2Only.cpuPath != "" {
		t.Fatalf("v2-only self = %+v", v2Only)
	}

	mixedCtrl := parseCgroupSelf("9:memory,pids:/slice/container\n")
	if mixedCtrl.memoryPath != "/slice/container" {
		t.Fatalf("mixed controller line = %+v", mixedCtrl)
	}
}

func TestCgroupParseMountInfoEntries(t *testing.T) {
	raw := "22 1 8:1 / / rw - ext4 /dev/sda1 rw\n" +
		"30 29 0:26 / /sys/fs/cgroup rw,shared:10 - cgroup cgroup rw,memory\n" +
		"40 1 0:40 /lxcfs/proc/loadavg /proc/loadavg rw - fuse.lxcfs lxcfs rw\n"
	mounts := parseMountInfoEntries(raw)
	if len(mounts) != 3 {
		t.Fatalf("got %d mounts: %+v", len(mounts), mounts)
	}
	if mounts[1].MountPoint != "/sys/fs/cgroup" || mounts[1].FSType != "cgroup" || !mountHasOpt(mounts[1], "memory") {
		t.Fatalf("cgroup mount parsed wrong: %+v", mounts[1])
	}
	if !hasLoadavgMount(mounts) {
		t.Fatal("expected /proc/loadavg mount")
	}
}

func TestCgroupV2LimitedContainerView(t *testing.T) {
	root := t.TempDir()
	const quota = 8 * guardGiB
	const current = 6 * guardGiB
	files := map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "50.00 40.00 30.00 1/999 1\n",
		"pressure/memory": "some avg10=99.0 full avg10=99.0\n",
		"cpuinfo":         "processor\t: 0\n\nprocessor\t: 1\n",
		"self/cgroup":     "0::/kubepods/podabc/containerxyz\n",
		"self/mountinfo":  cgroupV2MountInfo,
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.max":      "8589934592\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.current":  "6442450944\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.stat":     "inactive_file 1073741824\nactive_file 1073741824\nfile 5368709120\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.pressure": "some avg10=11.50 avg60=1.00 total=100\nfull avg10=7.25 avg60=0.50 total=50\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/cpu.max":         "200000 100000\n",
	}
	writeCgroupFiles(t, root, files)

	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != quota || v.memAvailable != 4*guardGiB {
		t.Fatalf("v2 mem view = %+v, want total=%d avail=%d", v, quota, 4*guardGiB)
	}
	if !v.psiCgroup || v.psiSome != 11.5 || v.psiFull != 7.25 {
		t.Fatalf("v2 psi view = %+v", v)
	}
	if !v.hideLoad {
		t.Fatal("cpu quota without lxcfs must hide host loadavg")
	}

	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.TotalBytes != quota || sample.AvailableBytes != 4*guardGiB {
		t.Fatalf("container sample mem = %d/%d, want %d/%d", sample.AvailableBytes, sample.TotalBytes, 4*guardGiB, quota)
	}
	if sample.SwapTotalBytes != 4*guardGiB || sample.SwapFreeBytes != 4*guardGiB {
		t.Fatalf("swap must keep host source: %+v", sample)
	}
	if sample.PSIFullAvg10 != 7.25 || sample.PSISomeAvg10 != 11.5 {
		t.Fatalf("PSI must come from cgroup: %+v", sample)
	}
	if sample.HasLoad || sample.Load1 != 0 {
		t.Fatalf("loadavg must be suppressed: %+v", sample)
	}
}

func TestCgroupV1LimitedContainerViewAndNoPSI(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "12.0 11.0 10.0 1/999 1\n",
		"pressure/memory": "some avg10=88 full avg10=88\n",
		"self/cgroup":     "11:memory:/docker/abc123\n6:cpu,cpuacct:/docker/abc123\n",
		"self/mountinfo":  cgroupV1MountInfo,
		"sys/fs/cgroup/memory/docker/abc123/memory.limit_in_bytes": "8589934592\n",
		"sys/fs/cgroup/memory/docker/abc123/memory.usage_in_bytes": "6442450944\n",
		"sys/fs/cgroup/memory/docker/abc123/memory.stat": "total_inactive_file 1073741824\n" +
			"total_active_file 1073741824\ncache 5368709120\nshmem 0\nunevictable 0\n",
		"sys/fs/cgroup/cpu,cpuacct/docker/abc123/cpu.cfs_quota_us":  "200000\n",
		"sys/fs/cgroup/cpu,cpuacct/docker/abc123/cpu.cfs_period_us": "100000\n",
	}
	writeCgroupFiles(t, root, files)

	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 8*guardGiB || v.memAvailable != 4*guardGiB {
		t.Fatalf("v1 mem view = %+v", v)
	}
	if !v.psiZero || v.psiCgroup {
		t.Fatalf("v1 must zero PSI, view=%+v", v)
	}
	if !v.hideLoad {
		t.Fatal("v1 cpu quota must hide loadavg")
	}

	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.TotalBytes != 8*guardGiB || sample.AvailableBytes != 4*guardGiB {
		t.Fatalf("v1 sample mem = %d/%d", sample.AvailableBytes, sample.TotalBytes)
	}
	if sample.PSIFullAvg10 != 0 || sample.PSISomeAvg10 != 0 {
		t.Fatalf("v1 PSI must be zeroed, got %+v", sample)
	}
	if sample.HasLoad {
		t.Fatalf("load must be suppressed, got %+v", sample)
	}
}

func TestCgroupV1UnlimitedSentinelStaysHostView(t *testing.T) {
	for _, sentinel := range []string{"9223372036854771712", "9223372036854775807"} {
		root := t.TempDir()
		files := map[string]string{
			"meminfo":         cgroupTestHostMemInfo,
			"loadavg":         "3.5 2.5 1.5 1/999 1\n",
			"pressure/memory": "some avg10=1.0 avg60=0 total=0\nfull avg10=2.0 avg60=0 total=0\n",
			"self/cgroup":     "11:memory:/docker/hostslice\n",
			"self/mountinfo":  cgroupV1MountInfo,
			"sys/fs/cgroup/memory/docker/hostslice/memory.limit_in_bytes": sentinel + "\n",
			"sys/fs/cgroup/memory/docker/hostslice/memory.usage_in_bytes": "1073741824\n",
			"sys/fs/cgroup/memory/docker/hostslice/memory.stat":           "cache 100\n",
		}
		writeCgroupFiles(t, root, files)

		v := readLinuxContainerView(root, root, 32)
		if v.memLimited || v.psiZero || v.psiCgroup || v.hideLoad {
			t.Fatalf("sentinel %s must be unlimited/host view: %+v", sentinel, v)
		}
		sample, ok := readHostResourcesAt("linux", root, 32, nil)
		if !ok {
			t.Fatal("readHostResourcesAt failed")
		}
		if sample.TotalBytes != 64*guardGiB || sample.AvailableBytes != 10*guardGiB {
			t.Fatalf("unlimited cgroup must keep host meminfo: %+v", sample)
		}
		if sample.PSIFullAvg10 != 2.0 || !sample.HasLoad || sample.Load1 != 3.5 {
			t.Fatalf("unlimited cgroup must keep host PSI/load: %+v", sample)
		}
	}
}

func TestCgroupV2MaxUnlimitedStaysHostView(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":                      cgroupTestHostMemInfo,
		"loadavg":                      "1.2 1.1 1.0 1/999 1\n",
		"self/cgroup":                  "0::/\n",
		"self/mountinfo":               cgroupV2MountInfo,
		"sys/fs/cgroup/memory.max":     "max\n",
		"sys/fs/cgroup/memory.current": "1073741824\n",
		"sys/fs/cgroup/memory.stat":    "file 100\n",
		"sys/fs/cgroup/cpu.max":        "max 100000\n",
	})
	v := readLinuxContainerView(root, root, 32)
	if v.memLimited || v.hideLoad {
		t.Fatalf("max cgroup must not be limited: %+v", v)
	}
}

func TestCgroupReclaimableFallbacks(t *testing.T) {
	v2 := func(stat string) uint64 { return parseCgroupV2Reclaimable(stat) }
	if got := v2("inactive_file 300\nactive_file 200\nfile 999\n"); got != 500 {
		t.Fatalf("v2 inactive+active = %d, want 500", got)
	}
	if got := v2("file 777\n"); got != 777 {
		t.Fatalf("v2 file fallback = %d, want 777", got)
	}
	if got := v2("anon 1\n"); got != 0 {
		t.Fatalf("v2 no file fields = %d, want 0", got)
	}
	if got := v2("active_file 400\n"); got != 400 {
		t.Fatalf("v2 active only = %d, want 400", got)
	}

	v1 := func(stat string) uint64 { return parseCgroupV1Reclaimable(stat) }
	if got := v1("total_inactive_file 300\ntotal_active_file 200\ncache 999\n"); got != 500 {
		t.Fatalf("v1 totals = %d, want 500", got)
	}
	if got := v1("cache 500\nshmem 100\nunevictable 50\n"); got != 350 {
		t.Fatalf("v1 cache-shmem-unevictable = %d, want 350", got)
	}
	if got := v1("cache 100\nshmem 80\nunevictable 30\n"); got != 0 {
		t.Fatalf("v1 clamped reclaimable = %d, want 0", got)
	}
}

func TestCgroupBindMountRootFallback(t *testing.T) {
	root := t.TempDir()
	// self/cgroup points at /kubepods/x, but the runtime bind-mounts the
	// container cgroup straight onto the cgroup2 mount root: the relative
	// directory does not exist, files live at the mount root.
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":                      cgroupTestHostMemInfo,
		"self/cgroup":                  "0::/kubepods/x\n",
		"self/mountinfo":               cgroupV2MountInfo,
		"sys/fs/cgroup/memory.max":     "4294967296\n",
		"sys/fs/cgroup/memory.current": "2147483648\n",
		"sys/fs/cgroup/memory.stat":    "inactive_file 536870912\nactive_file 536870912\n",
	})
	primary := filepath.Join(root, "sys/fs/cgroup/kubepods/x")
	if _, err := os.Stat(primary); !os.IsNotExist(err) {
		t.Fatalf("fixture assumption: primary dir should be absent, err=%v", err)
	}
	dir := resolveCgroupDir(root, "/sys/fs/cgroup", "/kubepods/x")
	if dir != filepath.Join(root, "sys/fs/cgroup") {
		t.Fatalf("resolveCgroupDir = %q, want mount root", dir)
	}
	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 4*guardGiB || v.memAvailable != 3*guardGiB {
		t.Fatalf("bind-mount fallback view = %+v", v)
	}
}

func TestCgroupLoadavgSuppressionLXCFSAndBareHost(t *testing.T) {
	// CPU limited, no loadavg mount -> suppressed.
	limited := t.TempDir()
	writeCgroupFiles(t, limited, map[string]string{
		"meminfo":               cgroupTestHostMemInfo,
		"self/cgroup":           "0::/\n",
		"self/mountinfo":        cgroupV2MountInfo,
		"sys/fs/cgroup/cpu.max": "100000 100000\n",
	})
	if v := readLinuxContainerView(limited, limited, 32); !v.hideLoad {
		t.Fatal("limited without lxcfs should hide load")
	}

	// Same limit plus an lxcfs /proc/loadavg mount -> keep load.
	lxcfs := t.TempDir()
	writeCgroupFiles(t, lxcfs, map[string]string{
		"meminfo":     cgroupTestHostMemInfo,
		"self/cgroup": "0::/\n",
		"self/mountinfo": cgroupV2MountInfo +
			"200 1 0:40 /lxcfs/proc/loadavg /proc/loadavg rw - fuse.lxcfs lxcfs rw\n",
		"sys/fs/cgroup/cpu.max": "100000 100000\n",
	})
	if v := readLinuxContainerView(lxcfs, lxcfs, 32); v.hideLoad {
		t.Fatal("lxcfs loadavg mount must keep load")
	}

	// No cgroup files at all -> bare host, load kept.
	bare := t.TempDir()
	writeCgroupFiles(t, bare, map[string]string{"meminfo": cgroupTestHostMemInfo})
	if v := readLinuxContainerView(bare, bare, 32); v.hideLoad || v.memLimited {
		t.Fatalf("bare host view must be zero: %+v", v)
	}
}

func TestCgroupCPUConstraintFromCPUInfoFallback(t *testing.T) {
	raw := "processor\t: 0\nphysical id\t: 0\ncore id\t\t: 0\n\n" +
		"processor\t: 1\nphysical id\t: 0\ncore id\t\t: 0\n\n" +
		"processor\t: 2\nphysical id\t: 1\ncore id\t\t: 1\n\n"
	if cores := parseCPUInfoPhysicalCores(raw); cores != 2 {
		t.Fatalf("physical cores = %d, want 2", cores)
	}
	if got := parseCPUInfoPhysicalCores("processor\t: 0\nprocessor\t: 1\n"); got != 2 {
		t.Fatalf("processor fallback = %d, want 2", got)
	}

	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":               cgroupTestHostMemInfo,
		"self/cgroup":           "0::/\n",
		"self/mountinfo":        cgroupV2MountInfo,
		"sys/fs/cgroup/cpu.max": "max 100000\n",
		"cpuinfo":               raw,
	})
	// numCPU=1 while cpuinfo exposes 2 physical cores -> constrained.
	if v := readLinuxContainerView(root, root, 1); !v.hideLoad {
		t.Fatal("cpuinfo physical cores above reported numCPU must constrain load")
	}
}

func TestCgroupMemoryViewPureMath(t *testing.T) {
	// 8G quota, 6G current, 2G reclaimable -> 4G working set, 4G available.
	total, avail := cgroupMemoryView(8*guardGiB, 6*guardGiB, 2*guardGiB, true)
	if total != 8*guardGiB || avail != 4*guardGiB {
		t.Fatalf("view = %d/%d", total, avail)
	}
	// Reclaimable exceeds usage -> working set clamped to zero.
	total, avail = cgroupMemoryView(8*guardGiB, 1*guardGiB, 5*guardGiB, true)
	if total != 8*guardGiB || avail != 8*guardGiB {
		t.Fatalf("clamped view = %d/%d", total, avail)
	}
	// Unlimited quota must not produce a view.
	if total, avail := cgroupMemoryView(8*guardGiB, 1, 0, false); total != 0 || avail != 0 {
		t.Fatalf("unlimited view = %d/%d, want 0/0", total, avail)
	}
}

func TestCgroupCPUOnlyConstrainedStillAttributesPSI(t *testing.T) {
	// Memory is unlimited (max) but CPU is capped: PSI is still container-scoped
	// on v2 and zeroed on v1, and loadavg is suppressed.
	v2 := t.TempDir()
	writeCgroupFiles(t, v2, map[string]string{
		"meminfo":                       cgroupTestHostMemInfo,
		"self/cgroup":                   "0::/\n",
		"self/mountinfo":                cgroupV2MountInfo,
		"sys/fs/cgroup/memory.max":      "max\n",
		"sys/fs/cgroup/memory.pressure": "some avg10=3.0 avg60=0 total=0\nfull avg10=4.0 avg60=0 total=0\n",
		"sys/fs/cgroup/cpu.max":         "100000 100000\n",
	})
	v := readLinuxContainerView(v2, v2, 32)
	if v.memLimited || !v.psiCgroup || v.psiFull != 4.0 || !v.hideLoad {
		t.Fatalf("v2 cpu-only view = %+v", v)
	}

	v1 := t.TempDir()
	writeCgroupFiles(t, v1, map[string]string{
		"meminfo":        cgroupTestHostMemInfo,
		"self/cgroup":    "11:memory:/\n6:cpu,cpuacct:/\n",
		"self/mountinfo": cgroupV1MountInfo,
		"sys/fs/cgroup/memory/memory.limit_in_bytes":  "9223372036854771712\n",
		"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us":  "100000\n",
		"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us": "100000\n",
	})
	v = readLinuxContainerView(v1, v1, 32)
	if v.memLimited || !v.psiZero || !v.hideLoad {
		t.Fatalf("v1 cpu-only view = %+v", v)
	}
}

func TestSysmonLinuxProbeAppliesCgroupView(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"proc/meminfo":                        "MemTotal:       16000000 kB\nMemAvailable:   12000000 kB\n",
		"proc/loadavg":                        "1.50 1.00 0.50 1/100 42\n",
		"proc/stat":                           "cpu  100 0 100 700 100 0 0 0 0 0\n",
		"proc/self/cgroup":                    "0::/docker\n",
		"proc/self/mountinfo":                 cgroupV2MountInfo,
		"sys/fs/cgroup/docker/memory.max":     "4294967296\n",
		"sys/fs/cgroup/docker/memory.current": "3221225472\n",
		"sys/fs/cgroup/docker/memory.stat":    "inactive_file 536870912\nactive_file 536870912\n",
		"sys/fs/cgroup/docker/cpu.max":        "100000 100000\n",
	})
	p := &linuxProbe{root: root}
	s := sysSample{T: 100}
	p.sample(&s)
	if s.MemTotal != 4*guardGiB {
		t.Fatalf("device curve total = %d, want quota 4GiB", s.MemTotal)
	}
	// current 3G - reclaimable 1G = 2G working set.
	if s.MemUsed != 2*guardGiB {
		t.Fatalf("device curve used = %d, want working set 2GiB", s.MemUsed)
	}
	if s.Load != nil {
		t.Fatalf("load must be suppressed on device curve, got %v", *s.Load)
	}
}

// Hybrid mount layout: cgroup2 is mounted at /sys/fs/cgroup/unified without
// the memory controller, while memory lives in the v1 hierarchy.
const cgroupHybridMountInfo = "30 29 0:26 / /sys/fs/cgroup/unified rw,nosuid,nodev,noexec - cgroup2 cgroup2 rw\n" +
	"110 1 0:31 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n" +
	"111 1 0:32 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"

const cgroupHybridSelf = "0::/user.slice/user-1000.slice/user@1000.service\n" +
	"11:memory:/user.slice/user-1000.slice/user@1000.service\n" +
	"6:cpu,cpuacct:/user.slice/user-1000.slice/user@1000.service\n"

func TestCgroupHybridV2WithoutMemoryControllerFallsBackToV1(t *testing.T) {
	root := t.TempDir()
	// The unified hierarchy exists for the service but carries no memory
	// controller files at any level.
	files := map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "12.0 11.0 10.0 1/999 1\n",
		"pressure/memory": "some avg10=88.0 avg60=80.0 total=1\nfull avg10=77.0 avg60=70.0 total=1\n",
		"self/cgroup":     cgroupHybridSelf,
		"self/mountinfo":  cgroupHybridMountInfo,
		"sys/fs/cgroup/unified/user.slice/user-1000.slice/user@1000.service/cgroup.procs":         "1\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.limit_in_bytes": "8589934592\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.usage_in_bytes": "6442450944\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.stat": "total_inactive_file 1073741824\n" +
			"total_active_file 1073741824\ncache 5368709120\nshmem 0\nunevictable 0\n",
		"sys/fs/cgroup/cpu,cpuacct/user.slice/user-1000.slice/user@1000.service/cpu.cfs_quota_us":  "200000\n",
		"sys/fs/cgroup/cpu,cpuacct/user.slice/user-1000.slice/user@1000.service/cpu.cfs_period_us": "100000\n",
	}
	writeCgroupFiles(t, root, files)

	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 8*guardGiB || v.memAvailable != 4*guardGiB {
		t.Fatalf("hybrid must take the v1 quota, view=%+v", v)
	}
	if v.psiCgroup {
		t.Fatalf("hybrid v2 without memory controller must not set psiCgroup: %+v", v)
	}
	if !v.psiZero {
		t.Fatalf("hybrid must zero PSI through the v1 path: %+v", v)
	}
	if !v.hideLoad {
		t.Fatal("hybrid v1 cpu quota must suppress host loadavg")
	}

	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.TotalBytes != 8*guardGiB || sample.AvailableBytes != 4*guardGiB {
		t.Fatalf("hybrid sample mem = %d/%d", sample.AvailableBytes, sample.TotalBytes)
	}
	if sample.PSISomeAvg10 != 0 || sample.PSIFullAvg10 != 0 {
		t.Fatalf("hybrid PSI must be zeroed, got some=%v full=%v", sample.PSISomeAvg10, sample.PSIFullAvg10)
	}
	if sample.HasLoad {
		t.Fatalf("hybrid load must be suppressed, got %+v", sample)
	}

	// Same memory layout without a CPU quota: load stays visible while the v1
	// memory quota and PSI zeroing still apply.
	noCPU := t.TempDir()
	writeCgroupFiles(t, noCPU, map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "4.0 3.0 2.0 1/999 1\n",
		"pressure/memory": "some avg10=88 full avg10=77\n",
		"self/cgroup":     cgroupHybridSelf,
		"self/mountinfo":  cgroupHybridMountInfo,
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.limit_in_bytes": "8589934592\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.usage_in_bytes": "1073741824\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.stat":           "cache 100\n",
	})
	v2 := readLinuxContainerView(noCPU, noCPU, 32)
	if !v2.memLimited || v2.hideLoad || !v2.psiZero || v2.psiCgroup {
		t.Fatalf("hybrid without cpu quota view wrong: %+v", v2)
	}
	s2, ok := readHostResourcesAt("linux", noCPU, 32, nil)
	if !ok || !s2.HasLoad || s2.Load1 != 4.0 {
		t.Fatalf("host load must be kept without cpu quota: ok=%v sample=%+v", ok, s2)
	}
}

func TestCgroupPureV2WithV1CPUMountOnlyKeepsV2Path(t *testing.T) {
	// cgroup2 carries memory; a v1 cpu,cpuacct mount exists but there is no
	// v1 memory controller mount. The v2 verdict must stand and no v1 fallthrough
	// must happen.
	root := t.TempDir()
	mountInfo := cgroupV2MountInfo +
		"111 1 0:32 / /sys/fs/cgroup/cpu,cpuacct rw - cgroup cgroup rw,cpu,cpuacct\n"
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "1.0 1.0 1.0 1/999 1\n",
		"pressure/memory": "some avg10=1.0 full avg10=1.0\n",
		"self/cgroup": "0::/kubepods/podabc/containerxyz\n" +
			"6:cpu,cpuacct:/kubepods/podabc/containerxyz\n",
		"self/mountinfo": mountInfo,
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.max":      "8589934592\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.current":  "6442450944\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.stat":     "inactive_file 1073741824\nactive_file 1073741824\n",
		"sys/fs/cgroup/kubepods/podabc/containerxyz/memory.pressure": "some avg10=11.50 avg60=1.00 total=100\nfull avg10=7.25 avg60=0.50 total=50\n",
	})
	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 8*guardGiB || v.memAvailable != 4*guardGiB {
		t.Fatalf("pure v2 quota must be authoritative: %+v", v)
	}
	if !v.psiCgroup || v.psiZero || v.psiSome != 11.5 || v.psiFull != 7.25 {
		t.Fatalf("pure v2 PSI must stay cgroup-attributed: %+v", v)
	}
}

func TestCgroupV2AncestorLimitUsedWhenLeafUnlimited(t *testing.T) {
	root := t.TempDir()
	leafRel := "user.slice/user-1000.slice/user@1000.service"
	parentRel := "user.slice/user-1000.slice"
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":        cgroupTestHostMemInfo,
		"self/cgroup":    "0::/" + leafRel + "\n",
		"self/mountinfo": cgroupV2MountInfo,
		// Leaf is unlimited; a bogus leaf current must be ignored.
		"sys/fs/cgroup/" + leafRel + "/memory.max":     "max\n",
		"sys/fs/cgroup/" + leafRel + "/memory.current": "1\n",
		// The finite quota lives one level up; usage/stat/PSI are read there.
		"sys/fs/cgroup/" + parentRel + "/memory.max":      "17179869184\n",
		"sys/fs/cgroup/" + parentRel + "/memory.current":  "10737418240\n",
		"sys/fs/cgroup/" + parentRel + "/memory.stat":     "inactive_file 1073741824\nactive_file 1073741824\n",
		"sys/fs/cgroup/" + parentRel + "/memory.pressure": "some avg10=12.5 avg60=1 total=1\nfull avg10=6.25 avg60=0 total=1\n",
	})
	v := readLinuxContainerView(root, root, 32)
	// 16G limit, 10G current - 2G reclaimable = 8G working -> 8G available.
	if !v.memLimited || v.memTotal != 16*guardGiB || v.memAvailable != 8*guardGiB {
		t.Fatalf("ancestor quota view = %+v", v)
	}
	if !v.psiCgroup || v.psiSome != 12.5 || v.psiFull != 6.25 {
		t.Fatalf("ancestor PSI view = %+v", v)
	}
}

func TestCgroupV2AllAncestorsUnlimitedStaysHostView(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":                             cgroupTestHostMemInfo,
		"loadavg":                             "3.5 2.5 1.5 1/999 1\n",
		"pressure/memory":                     "some avg10=1.0 avg60=0 total=0\nfull avg10=2.0 avg60=0 total=0\n",
		"self/cgroup":                         "0::/user.slice/user-1000.slice/user@1000.service\n",
		"self/mountinfo":                      cgroupV2MountInfo,
		"sys/fs/cgroup/memory.max":            "max\n",
		"sys/fs/cgroup/user.slice/memory.max": "max\n",
		"sys/fs/cgroup/user.slice/user-1000.slice/memory.max":                   "max\n",
		"sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/memory.max": "max\n",
	})
	v := readLinuxContainerView(root, root, 32)
	if v.memLimited || v.psiZero || v.psiCgroup || v.hideLoad {
		t.Fatalf("fully unlimited chain must be a zero host view: %+v", v)
	}
	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.TotalBytes != 64*guardGiB || sample.AvailableBytes != 10*guardGiB {
		t.Fatalf("host meminfo must be untouched: %+v", sample)
	}
	if sample.PSIFullAvg10 != 2.0 || sample.PSISomeAvg10 != 1.0 {
		t.Fatalf("host PSI must be kept: %+v", sample)
	}
	if !sample.HasLoad || sample.Load1 != 3.5 {
		t.Fatalf("host load must be kept: %+v", sample)
	}
}

func TestCgroupV1AncestorLimitUsedWhenLeafSentinel(t *testing.T) {
	root := t.TempDir()
	leafRel := "user.slice/user-1000.slice/user@1000.service"
	parentRel := "user.slice/user-1000.slice"
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":        cgroupTestHostMemInfo,
		"self/cgroup":    "11:memory:/" + leafRel + "\n",
		"self/mountinfo": cgroupV1MountInfo,
		"sys/fs/cgroup/memory/" + leafRel + "/memory.limit_in_bytes":   "9223372036854771712\n",
		"sys/fs/cgroup/memory/" + parentRel + "/memory.limit_in_bytes": "8589934592\n",
		"sys/fs/cgroup/memory/" + parentRel + "/memory.usage_in_bytes": "6442450944\n",
		"sys/fs/cgroup/memory/" + parentRel + "/memory.stat": "total_inactive_file 1073741824\n" +
			"total_active_file 1073741824\ncache 5368709120\nshmem 0\nunevictable 0\n",
	})
	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 8*guardGiB || v.memAvailable != 4*guardGiB {
		t.Fatalf("v1 ancestor quota view = %+v", v)
	}
	if !v.psiZero || v.psiCgroup {
		t.Fatalf("v1 ancestor view must zero PSI: %+v", v)
	}
}

func TestFindFiniteMemoryCgroupDirBoundary(t *testing.T) {
	root := t.TempDir()
	mountRoot := filepath.Join(root, "sys/fs/cgroup")
	leaf := filepath.Join(mountRoot, "user.slice/a.service")
	writeCgroupFiles(t, root, map[string]string{
		"sys/fs/cgroup/user.slice/a.service/memory.max": "max\n",
		"sys/fs/cgroup/user.slice/memory.max":           "4294967296\n",
	})
	dir, limit, ok := findFiniteMemoryCgroupDir(mountRoot, leaf, "memory.max")
	if !ok || limit != 4*guardGiB || dir != filepath.Join(mountRoot, "user.slice") {
		t.Fatalf("ancestor search = %q limit=%d ok=%v", dir, limit, ok)
	}

	// A finite quota at the mount root is the last station.
	rootOnly := t.TempDir()
	rootMount := filepath.Join(rootOnly, "sys/fs/cgroup")
	writeCgroupFiles(t, rootOnly, map[string]string{
		"sys/fs/cgroup/memory.max": "2147483648\n",
	})
	if dir, _, ok := findFiniteMemoryCgroupDir(rootMount, filepath.Join(rootMount, "a/b"), "memory.max"); !ok || dir != rootMount {
		t.Fatalf("mount-root quota not found: dir=%q ok=%v", dir, ok)
	}

	// No finite quota anywhere -> not found.
	unlimited := t.TempDir()
	unlimRoot := filepath.Join(unlimited, "sys/fs/cgroup")
	writeCgroupFiles(t, unlimited, map[string]string{
		"sys/fs/cgroup/memory.max":     "max\n",
		"sys/fs/cgroup/a/memory.max":   "max\n",
		"sys/fs/cgroup/a/b/memory.max": "9223372036854771712\n",
	})
	if _, _, ok := findFiniteMemoryCgroupDir(unlimRoot, filepath.Join(unlimRoot, "a/b"), "memory.max"); ok {
		t.Fatal("all-unlimited chain must report no finite quota")
	}
}

func TestCgroupDirWithinMountRoot(t *testing.T) {
	root := filepath.Clean("/sys/fs/cgroup")
	cases := []struct {
		dir  string
		want bool
	}{
		{"/sys/fs/cgroup", true},
		{"/sys/fs/cgroup/unified", true},
		{"/sys/fs/cgroup/unified/a/b", true},
		{"/sys/fs/cgroup2", false},
		{"/sys/fs/cgroup-evil", false},
		{"/etc/passwd", false},
		{"../outside", false},
	}
	for _, c := range cases {
		if got := cgroupDirWithinMountRoot(root, c.dir); got != c.want {
			t.Errorf("cgroupDirWithinMountRoot(%q) = %v, want %v", c.dir, got, c.want)
		}
	}
}

// TestCgroupV2AncestorMemoryPSIUsesContainerPressure reproduces the systemd
// user-slice layout: the leaf service cgroup has no memory controller files,
// the finite quota and PSI live at an ancestor slice, while the host pressure
// files carry noisy values. The container pressure must win end to end.
func TestCgroupV2AncestorMemoryPSIUsesContainerPressure(t *testing.T) {
	root := t.TempDir()
	leafRel := "user.slice/user-1000.slice/user@1000.service"
	ancestorRel := "user.slice"
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"loadavg":         "50.00 40.00 30.00 1/999 1\n",
		"pressure/memory": "some avg10=88.0 avg60=80.0 total=9\nfull avg10=77.0 avg60=70.0 total=8\n",
		"self/cgroup":     "0::/" + leafRel + "\n",
		"self/mountinfo":  cgroupV2MountInfo,
		// Leaf exists but owns no memory files.
		"sys/fs/cgroup/" + leafRel + "/cgroup.procs": "1\n",
		// The finite quota, usage and PSI are all at the ancestor slice.
		"sys/fs/cgroup/" + ancestorRel + "/memory.max":      "8589934592\n",
		"sys/fs/cgroup/" + ancestorRel + "/memory.current":  "4294967296\n",
		"sys/fs/cgroup/" + ancestorRel + "/memory.stat":     "inactive_file 1073741824\nactive_file 1073741824\nfile 3221225472\n",
		"sys/fs/cgroup/" + ancestorRel + "/memory.pressure": "some avg10=1.25 avg60=1.00 total=100\nfull avg10=0.50 avg60=0.25 total=50\n",
	})

	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited {
		t.Fatalf("ancestor quota must mark memory limited: %+v", v)
	}
	// 4G current - 2G reclaimable = 2G working -> 6G available under an 8G quota.
	if v.memTotal != 8*guardGiB || v.memAvailable != 6*guardGiB {
		t.Fatalf("ancestor mem view = total %d avail %d, want %d/%d", v.memTotal, v.memAvailable, 8*guardGiB, 6*guardGiB)
	}
	if !v.psiCgroup {
		t.Fatalf("ancestor memory.max must attribute container PSI: %+v", v)
	}
	if v.psiSome != 1.25 || v.psiFull != 0.50 {
		t.Fatalf("PSI must come from the ancestor cgroup, got some=%v full=%v", v.psiSome, v.psiFull)
	}

	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.TotalBytes != 8*guardGiB || sample.AvailableBytes != 6*guardGiB {
		t.Fatalf("end-to-end mem = %d/%d", sample.AvailableBytes, sample.TotalBytes)
	}
	if sample.PSISomeAvg10 != 1.25 || sample.PSIFullAvg10 != 0.50 {
		t.Fatalf("host PSI noise must not leak into the container sample: some=%v full=%v", sample.PSISomeAvg10, sample.PSIFullAvg10)
	}
}

// TestCgroupHybridLeafWithoutMemoryMaxFallsBackToV1PSI guards the P1 condition
// change: a hybrid cgroup2 leaf without any memory.max must not be treated as
// a v2 PSI source; the v1 memory hierarchy stays authoritative and zeroes PSI.
func TestCgroupHybridLeafWithoutMemoryMaxFallsBackToV1PSI(t *testing.T) {
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":         cgroupTestHostMemInfo,
		"pressure/memory": "some avg10=88.0 avg60=80.0 total=1\nfull avg10=77.0 avg60=70.0 total=1\n",
		"self/cgroup":     cgroupHybridSelf,
		"self/mountinfo":  cgroupHybridMountInfo,
		"sys/fs/cgroup/unified/user.slice/user-1000.slice/user@1000.service/cgroup.procs":         "1\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.limit_in_bytes": "8589934592\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.usage_in_bytes": "6442450944\n",
		"sys/fs/cgroup/memory/user.slice/user-1000.slice/user@1000.service/memory.stat": "total_inactive_file 1073741824\n" +
			"total_active_file 1073741824\ncache 5368709120\nshmem 0\nunevictable 0\n",
	})

	v := readLinuxContainerView(root, root, 32)
	if !v.memLimited || v.memTotal != 8*guardGiB {
		t.Fatalf("hybrid must take the v1 quota: %+v", v)
	}
	if v.psiCgroup {
		t.Fatalf("leaf without memory.max must not set psiCgroup: %+v", v)
	}
	if !v.psiZero {
		t.Fatalf("v1 path must zero PSI: %+v", v)
	}
	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.PSISomeAvg10 != 0 || sample.PSIFullAvg10 != 0 {
		t.Fatalf("host PSI must be zeroed on the v1 path, got %+v", sample)
	}
}

// TestCgroupV2CPUAncestorQuotaConstrains checks that a cpu.max quota only set
// at an ancestor slice is found by the ancestor walk and suppresses loadavg.
func TestCgroupV2CPUAncestorQuotaConstrains(t *testing.T) {
	leafRel := "user.slice/user-1000.slice/user@1000.service"
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":                               cgroupTestHostMemInfo,
		"loadavg":                               "12.0 11.0 10.0 1/999 1\n",
		"self/cgroup":                           "0::/" + leafRel + "\n",
		"self/mountinfo":                        cgroupV2MountInfo,
		"sys/fs/cgroup/" + leafRel + "/cpu.max": "max 100000\n",
		"sys/fs/cgroup/user.slice/cpu.max":      "200000 100000\n",
	})
	self := parseCgroupSelf(readCgroupFile(root, "self/cgroup"))
	mounts := parseMountInfoEntries(readCgroupFile(root, "self/mountinfo"))
	if !linuxCPUConstrained(root, root, self, mounts, 32) {
		t.Fatal("ancestor v2 cpu.max quota must report constrained")
	}
	v := readLinuxContainerView(root, root, 32)
	if !v.hideLoad {
		t.Fatal("ancestor cpu quota without lxcfs must hide loadavg")
	}
	sample, ok := readHostResourcesAt("linux", root, 32, nil)
	if !ok {
		t.Fatal("readHostResourcesAt failed")
	}
	if sample.HasLoad || sample.Load1 != 0 {
		t.Fatalf("ancestor cpu quota must suppress host load: %+v", sample)
	}

	// Every station reports max and cpuinfo agrees with numCPU: the walk must
	// not derive a constraint from the quota files.
	unlimited := t.TempDir()
	writeCgroupFiles(t, unlimited, map[string]string{
		"self/cgroup":                      "0::/" + leafRel + "\n",
		"self/mountinfo":                   cgroupV2MountInfo,
		"cpuinfo":                          "processor\t: 0\n\nprocessor\t: 1\n",
		"sys/fs/cgroup/cpu.max":            "max 100000\n",
		"sys/fs/cgroup/user.slice/cpu.max": "max 100000\n",
		"sys/fs/cgroup/user.slice/user-1000.slice/cpu.max": "max 100000\n",
		"sys/fs/cgroup/" + leafRel + "/cpu.max":            "max 100000\n",
	})
	selfU := parseCgroupSelf(readCgroupFile(unlimited, "self/cgroup"))
	mountsU := parseMountInfoEntries(readCgroupFile(unlimited, "self/mountinfo"))
	if linuxCPUConstrained(unlimited, unlimited, selfU, mountsU, 32) {
		t.Fatal("all-max cpu chain with matching cpuinfo must not constrain")
	}

	// The cpuinfo physical-core fallback still works independently when the
	// whole quota chain is unlimited and numCPU is below the core count.
	fallback := t.TempDir()
	writeCgroupFiles(t, fallback, map[string]string{
		"self/cgroup":    "0::/" + leafRel + "\n",
		"self/mountinfo": cgroupV2MountInfo,
		"cpuinfo": "processor\t: 0\nphysical id\t: 0\ncore id\t\t: 0\n\n" +
			"processor\t: 1\nphysical id\t: 1\ncore id\t\t: 1\n",
		"sys/fs/cgroup/" + leafRel + "/cpu.max": "max 100000\n",
	})
	selfF := parseCgroupSelf(readCgroupFile(fallback, "self/cgroup"))
	mountsF := parseMountInfoEntries(readCgroupFile(fallback, "self/mountinfo"))
	if !linuxCPUConstrained(fallback, fallback, selfF, mountsF, 1) {
		t.Fatal("cpuinfo physical-core fallback must still constrain with numCPU=1")
	}
}

// TestCgroupV1CPUAncestorQuotaConstrains checks the v1 cpu controller walk:
// an unlimited leaf quota is skipped and a positive ancestor quota constrains.
func TestCgroupV1CPUAncestorQuotaConstrains(t *testing.T) {
	leafRel := "user.slice/user-1000.slice/user@1000.service"
	root := t.TempDir()
	writeCgroupFiles(t, root, map[string]string{
		"meminfo":        cgroupTestHostMemInfo,
		"self/cgroup":    "6:cpu,cpuacct:/" + leafRel + "\n",
		"self/mountinfo": cgroupV1MountInfo,
		"sys/fs/cgroup/cpu,cpuacct/" + leafRel + "/cpu.cfs_quota_us":  "-1\n",
		"sys/fs/cgroup/cpu,cpuacct/" + leafRel + "/cpu.cfs_period_us": "100000\n",
		"sys/fs/cgroup/cpu,cpuacct/user.slice/cpu.cfs_quota_us":       "200000\n",
		"sys/fs/cgroup/cpu,cpuacct/user.slice/cpu.cfs_period_us":      "100000\n",
	})
	self := parseCgroupSelf(readCgroupFile(root, "self/cgroup"))
	mounts := parseMountInfoEntries(readCgroupFile(root, "self/mountinfo"))
	if !linuxCPUConstrained(root, root, self, mounts, 32) {
		t.Fatal("ancestor v1 cfs quota must report constrained")
	}
	if v := readLinuxContainerView(root, root, 32); !v.hideLoad {
		t.Fatal("ancestor v1 cpu quota must hide loadavg")
	}
}
