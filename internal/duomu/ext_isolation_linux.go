//go:build linux

package duomu

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

var (
	extProcRoot   = "/proc"
	extCgroupRoot = "/sys/fs/cgroup"
)

const extMaxTreePIDs = 128

// extProcIdentity pins a started extension process by PID, procfs start time
// (ticks since boot), and an open /proc/<pid> directory descriptor so PID reuse
// cannot redirect oom_score_adj writes or RSS attribution to another process.
type extProcIdentity struct {
	pid        int
	startTicks uint64
	dirFD      int
}

func captureExtProcIdentity(pid int) extProcIdentity {
	id := extProcIdentity{pid: pid, dirFD: -1}
	if pid <= 1 {
		return id
	}
	fd, err := syscall.Open(filepath.Join(extProcRoot, strconv.Itoa(pid)), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err == nil {
		id.dirFD = fd
	}
	if stat, ok := id.readRootStat(); ok {
		id.startTicks = stat.startTicks
	}
	return id
}

func (id *extProcIdentity) close() {
	if id != nil && id.dirFD >= 0 {
		_ = syscall.Close(id.dirFD)
		id.dirFD = -1
	}
}

type procStatInfo struct {
	state      string
	pgrp       int
	startTicks uint64
}

func parseProcStat(raw string) (procStatInfo, bool) {
	// Format: pid (comm) state ppid pgrp ... starttime (field 22 => index 19 after ')').
	// comm may contain spaces and ')', so locate the last ')'.
	idx := strings.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return procStatInfo{}, false
	}
	fields := strings.Fields(raw[idx+2:])
	if len(fields) < 3 {
		return procStatInfo{}, false
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return procStatInfo{}, false
	}
	var startTicks uint64
	if len(fields) >= 20 {
		startTicks, _ = strconv.ParseUint(fields[19], 10, 64)
	}
	return procStatInfo{state: fields[0], pgrp: pgrp, startTicks: startTicks}, true
}

func readFileAtFD(dirFD int, name string) ([]byte, error) {
	fd, err := syscall.Openat(dirFD, name, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

func writeFileAtFD(dirFD int, name string, data []byte) error {
	fd, err := syscall.Openat(dirFD, name, syscall.O_WRONLY|syscall.O_TRUNC|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func (id extProcIdentity) readRootFile(name string) ([]byte, error) {
	if id.dirFD >= 0 {
		return readFileAtFD(id.dirFD, name)
	}
	return os.ReadFile(filepath.Join(extProcRoot, strconv.Itoa(id.pid), name))
}

func (id extProcIdentity) writeRootFile(name string, data []byte) error {
	if id.dirFD >= 0 {
		return writeFileAtFD(id.dirFD, name, data)
	}
	return os.WriteFile(filepath.Join(extProcRoot, strconv.Itoa(id.pid), name), data, 0o644)
}

func (id extProcIdentity) readRootStat() (procStatInfo, bool) {
	b, err := id.readRootFile("stat")
	if err != nil {
		return procStatInfo{}, false
	}
	return parseProcStat(string(b))
}

// rootAliveMatches reports whether the root process still exists, is not a
// zombie, and matches the captured start time.
func (id extProcIdentity) rootAliveMatches() bool {
	if id.pid <= 1 || id.pid == os.Getpid() {
		return false
	}
	st, ok := id.readRootStat()
	if !ok || st.state == "Z" || st.state == "X" {
		return false
	}
	if id.startTicks > 0 && st.startTicks != id.startTicks {
		return false
	}
	return true
}

// extProcessGroupPIDs returns rootPID plus any descendants or peers in its
// process group (since extensions run with Setpgid: true), excluding Collie.
func extProcessGroupPIDs(rootPID int) []int {
	if rootPID <= 1 {
		return nil
	}
	self := os.Getpid()
	seen := map[int]bool{}
	var out []int
	add := func(pid int) {
		if pid <= 1 || pid == self || seen[pid] || len(out) >= extMaxTreePIDs {
			return
		}
		seen[pid] = true
		out = append(out, pid)
	}
	add(rootPID)

	// Walk /proc/<pid>/task/*/children BFS.
	for i := 0; i < len(out) && len(out) < extMaxTreePIDs; i++ {
		p := out[i]
		childrenFiles, _ := filepath.Glob(filepath.Join(extProcRoot, strconv.Itoa(p), "task", "*", "children"))
		for _, f := range childrenFiles {
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			for _, field := range strings.Fields(string(b)) {
				if child, err := strconv.Atoi(field); err == nil {
					add(child)
				}
			}
		}
	}

	// Also match any process in the same process group (pgrp == rootPID).
	if entries, err := os.ReadDir(extProcRoot); err == nil {
		for _, e := range entries {
			if len(out) >= extMaxTreePIDs {
				break
			}
			if !e.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(e.Name())
			if err != nil || seen[pid] || pid <= 1 || pid == self {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(extProcRoot, strconv.Itoa(pid), "stat")); err == nil {
				if st, ok := parseProcStat(string(b)); ok && st.pgrp == rootPID {
					add(pid)
				}
			}
		}
	}

	if len(out) > 1 {
		sort.Ints(out[1:])
	}
	return out
}

func applyExtOOMScoreAdj(pid int, score int) (applied int, note string) {
	id := captureExtProcIdentity(pid)
	defer id.close()
	return applyExtOOMScoreAdjWithIdentity(id, score)
}

// applyExtOOMScoreAdjWithIdentity writes score to oom_score_adj for the pinned
// root process and verified members of its process group/tree. Best-effort:
// never blocks extension startup if the kernel or container restricts writes.
func applyExtOOMScoreAdjWithIdentity(id extProcIdentity, score int) (applied int, note string) {
	if !id.rootAliveMatches() {
		return 0, "process_identity_changed"
	}
	score = clampInt(score, -1000, 1000)
	want := strconv.Itoa(score)

	// 1. Update pinned root process via dirFD / verified identity.
	if cur, err := id.readRootFile("oom_score_adj"); err == nil && strings.TrimSpace(string(cur)) == want {
		applied++
	} else if err := id.writeRootFile("oom_score_adj", []byte(want+"\n")); err != nil {
		if !os.IsNotExist(err) {
			note = err.Error()
		}
	} else {
		applied++
	}

	// 2. Update verified children / process-group peers.
	for _, p := range extProcessGroupPIDs(id.pid) {
		if p == id.pid {
			continue
		}
		if !id.rootAliveMatches() {
			break
		}
		cfd, err := syscall.Open(filepath.Join(extProcRoot, strconv.Itoa(p)), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		statBytes, err := readFileAtFD(cfd, "stat")
		if err != nil {
			_ = syscall.Close(cfd)
			continue
		}
		st, ok := parseProcStat(string(statBytes))
		if !ok || st.state == "Z" || st.state == "X" || st.pgrp != id.pid || (id.startTicks > 0 && st.startTicks > 0 && st.startTicks < id.startTicks) {
			_ = syscall.Close(cfd)
			continue
		}
		if cur, err := readFileAtFD(cfd, "oom_score_adj"); err == nil && strings.TrimSpace(string(cur)) == want {
			applied++
			_ = syscall.Close(cfd)
			continue
		}
		if writeFileAtFD(cfd, "oom_score_adj", []byte(want+"\n")) == nil {
			applied++
		}
		_ = syscall.Close(cfd)
	}
	return applied, note
}

func observeExtMemory(pid int) (rssBytes uint64, procCount int) {
	id := captureExtProcIdentity(pid)
	defer id.close()
	return observeExtMemoryWithIdentity(id)
}

// observeExtMemoryWithIdentity sums VmRSS across the pinned root process and
// verified members of its process group / tree. Returns (0, 0) if the root
// process identity no longer matches.
func observeExtMemoryWithIdentity(id extProcIdentity) (rssBytes uint64, procCount int) {
	if !id.rootAliveMatches() {
		return 0, 0
	}
	if b, err := id.readRootFile("status"); err == nil {
		procCount++
		rssBytes += parseVmRSSBytes(string(b))
	}
	for _, p := range extProcessGroupPIDs(id.pid) {
		if p == id.pid {
			continue
		}
		if !id.rootAliveMatches() {
			return 0, 0
		}
		cfd, err := syscall.Open(filepath.Join(extProcRoot, strconv.Itoa(p)), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		statBytes, err := readFileAtFD(cfd, "stat")
		if err != nil {
			_ = syscall.Close(cfd)
			continue
		}
		st, ok := parseProcStat(string(statBytes))
		if !ok || st.state == "Z" || st.state == "X" || st.pgrp != id.pid || (id.startTicks > 0 && st.startTicks > 0 && st.startTicks < id.startTicks) {
			_ = syscall.Close(cfd)
			continue
		}
		if b, err := readFileAtFD(cfd, "status"); err == nil {
			procCount++
			rssBytes += parseVmRSSBytes(string(b))
		}
		_ = syscall.Close(cfd)
	}
	return rssBytes, procCount
}

func parseVmRSSBytes(status string) uint64 {
	for _, line := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if kb, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					return kb * 1024
				}
			}
			break
		}
	}
	return 0
}

// extCgroupMemEventsPath locates the cgroup v2 memory.events file for pid
// while it is alive so oom_kill deltas can still be checked after pid exits.
func extCgroupMemEventsPath(pid int) string {
	b, err := os.ReadFile(filepath.Join(extProcRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rel, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			clean := path.Clean("/" + strings.TrimSpace(rel))
			candidate := filepath.Join(extCgroupRoot, filepath.FromSlash(strings.TrimPrefix(clean, "/")), "memory.events")
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}
	return ""
}

func readCgroupOOMKillsFile(file string) (uint64, bool) {
	if file == "" {
		return 0, false
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "oom_kill" {
			n, err := strconv.ParseUint(fields[1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func readHostMemSummary() (used, total uint64) {
	b, err := os.ReadFile(filepath.Join(extProcRoot, "meminfo"))
	if err != nil {
		return 0, 0
	}
	kb := func(v string) uint64 {
		fields := strings.Fields(v)
		if len(fields) == 0 {
			return 0
		}
		n, _ := strconv.ParseUint(fields[0], 10, 64)
		return n * 1024
	}
	m := keyValues(string(b), ":")
	total = kb(m["MemTotal"])
	avail := kb(m["MemAvailable"])
	if _, ok := m["MemAvailable"]; !ok {
		avail = kb(m["MemFree"]) + kb(m["Buffers"]) + kb(m["Cached"])
	}
	if total > 0 && avail <= total {
		return total - avail, total
	}
	return 0, total
}

func rusageMaxRSSBytes(ps *os.ProcessState) uint64 {
	if ps == nil {
		return 0
	}
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || ru == nil || ru.Maxrss <= 0 {
		return 0
	}
	// Linux reports ru_maxrss in KiB.
	return uint64(ru.Maxrss) * 1024
}
