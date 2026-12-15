//go:build darwin

package duomu

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// findProcessesInDir inspects live processes' cwd via lsof on macOS.
// Fails closed if lsof cannot run.
func findProcessesInDir(dir string) ([]int, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree path for process check: %w", err)
	}
	realDir = filepath.Clean(realDir)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "lsof", "-n", "-P", "-d", "cwd", "-F", "pn").Output()
	if err != nil {
		return nil, fmt.Errorf("run lsof for active process check: %w", err)
	}
	self := os.Getpid()
	seen := map[int]bool{}
	var curPID int
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			curPID, _ = strconv.Atoi(line[1:])
		case 'n':
			if curPID <= 0 || curPID == self {
				continue
			}
			target := decodeLsofPath(line[1:])
			if resolved, err := filepath.EvalSymlinks(target); err == nil {
				target = resolved
			}
			if pathWithinDir(filepath.Clean(target), realDir) {
				seen[curPID] = true
			}
		}
	}
	pids := make([]int, 0, len(seen))
	for pid := range seen {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	return pids, nil
}
