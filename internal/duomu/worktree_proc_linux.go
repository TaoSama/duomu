//go:build linux

package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// findProcessesInDir returns PIDs of live processes on this host whose current
// working directory equals or lies inside dir. Fails closed if /proc cannot be read.
func findProcessesInDir(dir string) ([]int, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree path for process check: %w", err)
	}
	realDir = filepath.Clean(realDir)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read /proc for active process check: %w", err)
	}
	self := os.Getpid()
	var pids []int
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		target, err := os.Readlink(filepath.Join("/proc", entry.Name(), "cwd"))
		if err != nil {
			// Process exited or belongs to another user (e.g. root daemon).
			continue
		}
		target = strings.TrimSuffix(target, " (deleted)")
		if resolved, err := filepath.EvalSymlinks(target); err == nil {
			target = resolved
		}
		target = filepath.Clean(target)
		if pathWithinDir(target, realDir) {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids, nil
}
