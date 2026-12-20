package duomu

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func (s *Server) delegatedProcs(ctx context.Context, d delegatedScope, tasks []delegatedTask, now time.Time) []delegatedTask {
	info, err := s.herdr.PaneProcessInfo(ctx, d.pane)
	if err != nil || len(info.ForegroundProcesses) == 0 {
		return tasks
	}
	processes, scanned := s.delegated.process.snapshot(ctx, listProcsContext)
	if len(processes) == 0 {
		return tasks
	}
	anchors := map[int]bool{}
	for _, p := range info.ForegroundProcesses {
		if proc := processes[p.PID]; proc != nil && externalKinds[proc.name] == d.kind && !codexDaemonProcess(proc) {
			anchors[p.PID] = true
		}
	}
	if len(anchors) == 0 {
		return tasks
	}
	children := map[int][]*proc{}
	for _, p := range processes {
		children[p.ppid] = append(children[p.ppid], p)
	}
	var found []*proc
	var walk func(int)
	seen := map[int]bool{}
	walk = func(parent int) {
		if seen[parent] || len(found) >= delegatedMaxTasks {
			return
		}
		seen[parent] = true
		for _, p := range children[parent] {
			if codexDaemonProcess(p) {
				continue
			}
			if anchors[p.pid] || delegatedWrapper(p) && len(children[p.pid]) > 0 {
				walk(p.pid)
				continue
			}
			found = append(found, p)
			if len(found) >= delegatedMaxTasks {
				break
			}
		}
	}
	for pid := range anchors {
		walk(pid)
	}
	if len(found) == 0 {
		return tasks
	}
	pids := make([]int, 0, len(found))
	for _, p := range found {
		pids = append(pids, p.pid)
	}
	dirs := cwdOfContext(ctx, pids)
	for _, p := range found {
		cmd := delegatedShort(strings.Join(p.args, " "), 200)
		if cmd == "" {
			continue
		}
		dir := dirs[p.pid]
		matched := false
		for i := range tasks {
			t := &tasks[i]
			if t.Status == "running" && t.PID == 0 && dir != "" && filepath.Clean(t.Cwd) == filepath.Clean(dir) && sameDelegatedCommand(t.Command, cmd) {
				t.PID = p.pid
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		start := scanned.Add(-p.age).Truncate(time.Second)
		t := delegatedTask{ID: fmt.Sprintf("proc-%d", p.pid), Source: "process", Title: cmd, Command: cmd, Cwd: delegatedShort(dir, 200), PID: p.pid, Status: "running", Updated: start, LogReason: "process_only"}
		t.start(start, now)
		tasks = append(tasks, t)
	}
	return tasks
}

func delegatedWrapper(p *proc) bool {
	switch p.name {
	case "sh", "bash", "zsh", "fish", "env", "timeout", "setsid":
		return true
	default:
		return false
	}
}

func sameDelegatedCommand(a, b string) bool {
	if a == b {
		return true
	}
	ap, ar, _ := strings.Cut(a, " ")
	bp, br, _ := strings.Cut(b, " ")
	return ap != "" && filepath.Base(ap) == filepath.Base(bp) && ar == br
}
