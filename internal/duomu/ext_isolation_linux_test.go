//go:build linux

package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func fakeStatLine(pid int, comm, state string, ppid, pgrp int, startTicks uint64) string {
	// /proc/<pid>/stat format:
	// pid (comm) state ppid pgrp session tty_nr tpgid flags minflt cminflt majflt cmajflt
	// utime stime cutime cstime priority nice num_threads itrealvalue starttime
	return fmt.Sprintf("%d (%s) %s %d %d %d 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d\n",
		pid, comm, state, ppid, pgrp, pgrp, startTicks)
}

func TestLinuxOOMScoreAdjAndMemoryObservation(t *testing.T) {
	fakeProc := t.TempDir()
	fakeCG := t.TempDir()

	origProc, origCG := extProcRoot, extCgroupRoot
	extProcRoot, extCgroupRoot = fakeProc, fakeCG
	t.Cleanup(func() {
		extProcRoot, extCgroupRoot = origProc, origCG
	})

	writeProc := func(rel, body string, perm os.FileMode) {
		p := filepath.Join(fakeProc, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), perm); err != nil {
			t.Fatal(err)
		}
	}

	selfPID := os.Getpid()
	writeProc("4000/oom_score_adj", "0\n", 0o644)
	writeProc("4000/status", "Name:\tlarkx\nVmRSS:\t102400 kB\n", 0o644)
	writeProc("4000/stat", fakeStatLine(4000, "python3", "S", 1, 4000, 1000), 0o644)
	writeProc("4000/task/4000/children", "4001\n", 0o644)
	writeProc("4000/cgroup", "0::/user.slice/collie-ext\n", 0o644)

	writeProc("4001/oom_score_adj", "0\n", 0o644)
	writeProc("4001/status", "Name:\thelper\nVmRSS:\t20480 kB\n", 0o644)
	writeProc("4001/stat", fakeStatLine(4001, "sub worker", "S", 4000, 4000, 1010), 0o644)

	writeProc("4002/oom_score_adj", "0\n", 0o644)
	writeProc("4002/status", "Name:\tpeer\nVmRSS:\t10240 kB\n", 0o644)
	writeProc("4002/stat", fakeStatLine(4002, "node (v20)", "S", 4001, 4000, 1020), 0o644)

	// Older process claiming pgrp=4000 with startTicks < rootStartTicks (must be ignored).
	writeProc("4003/oom_score_adj", "0\n", 0o644)
	writeProc("4003/status", "Name:\tolder\nVmRSS:\t99999 kB\n", 0o644)
	writeProc("4003/stat", fakeStatLine(4003, "older", "S", 1, 4000, 500), 0o644)

	writeProc("5000/oom_score_adj", "0\n", 0o644)
	writeProc("5000/status", "Name:\tother\nVmRSS:\t500000 kB\n", 0o644)
	writeProc("5000/stat", fakeStatLine(5000, "other", "S", 1, 5000, 1050), 0o644)

	writeProc(strconv.Itoa(selfPID)+"/oom_score_adj", "0\n", 0o644)
	writeProc(strconv.Itoa(selfPID)+"/stat", fakeStatLine(selfPID, "collie", "S", 1, 4000, 1050), 0o644)

	writeProc("meminfo", "MemTotal:       16777216 kB\nMemAvailable:    4194304 kB\n", 0o644)

	cgEvents := filepath.Join(fakeCG, "user.slice/collie-ext/memory.events")
	if err := os.MkdirAll(filepath.Dir(cgEvents), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cgEvents, []byte("low 0\nhigh 0\nmax 2\noom 1\noom_kill 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	applied, note := applyExtOOMScoreAdj(4000, 500)
	if applied != 3 || note != "" {
		t.Fatalf("applyExtOOMScoreAdj = (%d, %q), want (3, \"\")", applied, note)
	}
	for _, pid := range []string{"4000", "4001", "4002"} {
		b, err := os.ReadFile(filepath.Join(fakeProc, pid, "oom_score_adj"))
		if err != nil || strings.TrimSpace(string(b)) != "500" {
			t.Errorf("pid %s oom_score_adj = %q (%v), want 500", pid, strings.TrimSpace(string(b)), err)
		}
	}
	// Older startTicks, unrelated, and self PID must remain untouched.
	for _, pid := range []string{"4003", "5000", strconv.Itoa(selfPID)} {
		b, err := os.ReadFile(filepath.Join(fakeProc, pid, "oom_score_adj"))
		if err != nil || strings.TrimSpace(string(b)) != "0" {
			t.Errorf("pid %s oom_score_adj modified: %q (%v)", pid, strings.TrimSpace(string(b)), err)
		}
	}

	rss, nproc := observeExtMemory(4000)
	wantRSS := uint64(102400+20480+10240) * 1024
	if rss != wantRSS || nproc != 3 {
		t.Fatalf("observeExtMemory = (%d, %d), want (%d, 3)", rss, nproc, wantRSS)
	}

	evPath := extCgroupMemEventsPath(4000)
	if evPath != cgEvents {
		t.Fatalf("extCgroupMemEventsPath = %q, want %q", evPath, cgEvents)
	}
	kills, ok := readCgroupOOMKillsFile(evPath)
	if !ok || kills != 3 {
		t.Fatalf("readCgroupOOMKillsFile = (%d, %v), want (3, true)", kills, ok)
	}

	used, total := readHostMemSummary()
	if total != 16777216*1024 || used != (16777216-4194304)*1024 {
		t.Fatalf("readHostMemSummary = (%d, %d)", used, total)
	}
}

func TestLinuxPIDReuseAndZombieRejectedByIdentity(t *testing.T) {
	fakeProc := t.TempDir()
	origProc := extProcRoot
	extProcRoot = fakeProc
	t.Cleanup(func() { extProcRoot = origProc })

	pidDir := filepath.Join(fakeProc, "4200")
	if err := os.MkdirAll(pidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(fakeStatLine(4200, "ext", "S", 1, 4200, 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "oom_score_adj"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "status"), []byte("VmRSS:\t50000 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := captureExtProcIdentity(4200)
	defer id.close()
	if id.startTicks != 1000 {
		t.Fatalf("captured startTicks = %d, want 1000", id.startTicks)
	}

	// Simulate PID reuse: starttime changed from 1000 to 9999.
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(fakeStatLine(4200, "unrelated", "S", 1, 4200, 9999)), 0o644); err != nil {
		t.Fatal(err)
	}
	applied, note := applyExtOOMScoreAdjWithIdentity(id, 500)
	if applied != 0 || note != "process_identity_changed" {
		t.Fatalf("PID reuse should be rejected: applied=%d note=%q", applied, note)
	}
	if b, _ := os.ReadFile(filepath.Join(pidDir, "oom_score_adj")); strings.TrimSpace(string(b)) != "0" {
		t.Fatalf("PID reuse modified oom_score_adj: %q", string(b))
	}
	if rss, nproc := observeExtMemoryWithIdentity(id); rss != 0 || nproc != 0 {
		t.Fatalf("PID reuse should discard RSS: rss=%d nproc=%d", rss, nproc)
	}

	// Simulate zombie root (same starttime, state Z) -> must also reject.
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(fakeStatLine(4200, "ext", "Z", 1, 4200, 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if applied, _ := applyExtOOMScoreAdjWithIdentity(id, 500); applied != 0 {
		t.Fatalf("zombie process should not be tagged: applied=%d", applied)
	}
	if rss, nproc := observeExtMemoryWithIdentity(id); rss != 0 || nproc != 0 {
		t.Fatalf("zombie process should discard RSS: rss=%d nproc=%d", rss, nproc)
	}
}

func TestLinuxOOMScoreAdjBestEffortOnPermissionError(t *testing.T) {
	fakeProc := t.TempDir()
	origProc := extProcRoot
	extProcRoot = fakeProc
	t.Cleanup(func() { extProcRoot = origProc })

	pidDir := filepath.Join(fakeProc, "4100")
	if err := os.MkdirAll(filepath.Join(pidDir, "oom_score_adj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(fakeStatLine(4100, "ext", "S", 1, 4100, 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	applied, note := applyExtOOMScoreAdj(4100, 500)
	if applied != 0 || note == "" {
		t.Fatalf("expected best-effort failure note, got applied=%d note=%q", applied, note)
	}
}
