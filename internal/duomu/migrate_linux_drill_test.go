//go:build linux

package duomu

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSystemdZeroDisruptionDrill empirically verifies that migrateSystemdUnit
// switches a live systemd --user service from KillMode=control-group to a new
// duomu-<role>.service with KillMode=process WITHOUT killing other processes
// (e.g. herdr / worker agents) running in the old service's cgroup, and that
// rollback cleanly restores the legacy unit.
//
// Opt-in only: set DUOMU_RUN_SYSTEMD_DRILL=1 to execute against the real user
// systemd manager in an isolated collie-drilltest/duomu-drilltest unit pair.
func TestSystemdZeroDisruptionDrill(t *testing.T) {
	if os.Getenv("DUOMU_RUN_SYSTEMD_DRILL") != "1" {
		t.Skip("set DUOMU_RUN_SYSTEMD_DRILL=1 to run live systemd zero-disruption drill")
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		t.Skipf("systemctl unavailable: %v", err)
	}
	if err := exec.Command("systemctl", "--user", "show-environment").Run(); err != nil {
		t.Skipf("systemd --user bus unavailable: %v", err)
	}

	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		xdg = filepath.Join(home, ".config")
	}
	unitDir := filepath.Join(xdg, "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}

	role := "drilltest"
	oldUnit := "collie-" + role + ".service"
	newUnit := "duomu-" + role + ".service"
	oldUnitPath := filepath.Join(unitDir, oldUnit)
	newUnitPath := filepath.Join(unitDir, newUnit)
	oldDropInDir := filepath.Join(unitDir, oldUnit+".d")
	newDropInDir := filepath.Join(unitDir, newUnit+".d")

	scratch := t.TempDir()
	binDir := filepath.Join(scratch, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldBin := filepath.Join(binDir, "collie")
	newBin := filepath.Join(binDir, "duomu")
	herdrPIDFile := filepath.Join(scratch, "herdr.pid")
	workerPIDFile := filepath.Join(scratch, "worker.pid")
	envDumpFile := filepath.Join(scratch, "new-unit-env.txt")

	readyFile := serviceReadyPath(filepath.Join(scratch, "home", ".duomu"), role)

	// The drill daemon spawns two persistent child processes (simulating herdr
	// and a running worker agent) INSIDE the service's cgroup on first launch,
	// signals readiness with its PID, then stays alive waiting for SIGTERM.
	daemonScript := fmt.Sprintf(`#!/bin/sh
set -eu
env > %q
if [ ! -f %q ]; then
  sleep 300 >/dev/null 2>&1 &
  echo $! > %q
fi
if [ ! -f %q ]; then
  sleep 300 >/dev/null 2>&1 &
  echo $! > %q
fi
mkdir -p %q
printf '%%s\n' "$$" > %q
trap 'exit 0' TERM INT
while true; do sleep 1; done
`, envDumpFile, herdrPIDFile, herdrPIDFile, workerPIDFile, workerPIDFile, filepath.Dir(readyFile), readyFile)

	if err := os.WriteFile(oldBin, []byte(daemonScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate atomic binary migration (collie -> duomu + collie symlink -> duomu).
	if gotBin, _, err := migrateBinary(oldBin); err != nil || gotBin != newBin {
		t.Fatalf("migrateBinary: got %q, err=%v", gotBin, err)
	}
	if target, err := os.Readlink(oldBin); err != nil || target != "duomu" {
		t.Fatalf("expected %s -> duomu symlink, got %q (%v)", oldBin, target, err)
	}

	// Simulate data dir migration in scratch home.
	fakeHome := filepath.Join(scratch, "home")
	if err := os.MkdirAll(filepath.Join(fakeHome, ".collie"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeHome, ".collie", "node.json"), []byte(`{"hub":"http://127.0.0.1:7788"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateDataDirAt(filepath.Join(fakeHome, ".collie"), filepath.Join(fakeHome, ".duomu")); err != nil {
		t.Fatalf("migrateDataDirAt: %v", err)
	}

	var herdrPID, workerPID int
	t.Cleanup(func() {
		_ = exec.Command("systemctl", "--user", "disable", "--now", newUnit).Run()
		_ = exec.Command("systemctl", "--user", "disable", "--now", oldUnit).Run()
		_ = os.Remove(newUnitPath)
		_ = os.Remove(oldUnitPath)
		_ = os.RemoveAll(newDropInDir)
		_ = os.RemoveAll(oldDropInDir)
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "reset-failed", oldUnit, newUnit).Run()
		for _, p := range []int{herdrPID, workerPID} {
			if p > 0 {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
	})

	// 1. Install legacy unit WITHOUT KillMode= (systemd defaults to control-group)
	//    plus a proxy.conf drop-in matching production devbox.
	legacyUnitContent := fmt.Sprintf(`[Unit]
Description=Collie %s drill
After=network-online.target

[Service]
ExecStart=%s node --name drill
Environment="COLLIE_DRILL_FLAG=keep-me"
Restart=always
RestartSec=2

[Install]
WantedBy=default.target
`, role, oldBin)
	if err := os.WriteFile(oldUnitPath, []byte(legacyUnitContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldDropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	proxyConf := "[Service]\nEnvironment=\"HTTPS_PROXY=http://127.0.0.1:18888\"\n"
	if err := os.WriteFile(filepath.Join(oldDropInDir, "proxy.conf"), []byte(proxyConf), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		t.Fatalf("daemon-reload: %v (%s)", err, out)
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", oldUnit).CombinedOutput(); err != nil {
		t.Fatalf("enable --now %s: %v (%s)", oldUnit, err, out)
	}

	readPID := func(path string) int {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			b, err := os.ReadFile(path)
			if err == nil && strings.TrimSpace(string(b)) != "" {
				n, err := strconv.Atoi(strings.TrimSpace(string(b)))
				if err == nil && n > 0 {
					return n
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for PID file %s", path)
		return 0
	}
	herdrPID = readPID(herdrPIDFile)
	workerPID = readPID(workerPIDFile)

	// Confirm legacy unit is active, KillMode=control-group, and mock children sit inside its cgroup.
	kmBefore, err := systemctlShowProp(oldUnit, "KillMode")
	if err != nil || kmBefore != "control-group" {
		t.Fatalf("expected legacy unit KillMode=control-group before migration, got %q (%v)", kmBefore, err)
	}
	herdrCG, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", herdrPID))
	if err != nil || !strings.Contains(string(herdrCG), oldUnit) {
		t.Fatalf("mock herdr PID %d not inside %s cgroup: %q (%v)", herdrPID, oldUnit, string(herdrCG), err)
	}
	workerCG, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", workerPID))
	if err != nil || !strings.Contains(string(workerCG), oldUnit) {
		t.Fatalf("mock worker PID %d not inside %s cgroup: %q (%v)", workerPID, oldUnit, string(workerCG), err)
	}
	t.Logf("BEFORE switch: %s active, KillMode=%s, mock herdr=%d worker=%d in cgroup", oldUnit, kmBefore, herdrPID, workerPID)

	// 2. Execute the EXACT production migrateSystemdUnit function.
	st, err := migrateSystemdUnit(oldUnit, newUnit, role, newBin, filepath.Join(fakeHome, ".duomu"))
	if err != nil || st != servicePending {
		t.Fatalf("migrateSystemdUnit: state=%v err=%v", st, err)
	}

	// Wait for the 2s systemd-run timer to complete the switch.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		newActive, _ := systemctlShowProp(newUnit, "ActiveState")
		oldActive, _ := systemctlShowProp(oldUnit, "ActiveState")
		if newActive == "active" && oldActive != "active" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	newActive, _ := systemctlShowProp(newUnit, "ActiveState")
	oldActive, _ := systemctlShowProp(oldUnit, "ActiveState")
	newKM, _ := systemctlShowProp(newUnit, "KillMode")
	oldEnabled, _ := exec.Command("systemctl", "--user", "is-enabled", oldUnit).Output()
	if newActive != "active" {
		t.Fatalf("expected %s active after switch, got %q (old=%q)", newUnit, newActive, oldActive)
	}
	if oldActive == "active" {
		t.Fatalf("expected %s stopped after switch, still %q", oldUnit, oldActive)
	}
	if newKM != "process" {
		t.Fatalf("expected %s KillMode=process, got %q", newUnit, newKM)
	}
	if strings.TrimSpace(string(oldEnabled)) == "enabled" {
		t.Fatalf("expected %s disabled after switch, still enabled", oldUnit)
	}
	if _, err := os.Stat(filepath.Join(oldDropInDir, systemdMigrateDropInName)); !os.IsNotExist(err) {
		t.Fatalf("expected temporary %s cleaned up, stat err=%v", systemdMigrateDropInName, err)
	}

	// Verify proxy.conf drop-in & upgraded DUOMU_* env arrived on the new unit.
	envData, err := os.ReadFile(envDumpFile)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	if !strings.Contains(string(envData), "HTTPS_PROXY=http://127.0.0.1:18888") {
		t.Fatalf("new unit missing proxy.conf HTTPS_PROXY: %s", string(envData))
	}
	if !strings.Contains(string(envData), "DUOMU_DRILL_FLAG=keep-me") {
		t.Fatalf("new unit missing upgraded DUOMU_DRILL_FLAG: %s", string(envData))
	}

	// CRITICAL ZERO-DISRUPTION GATE (#t61742): both mock herdr and mock worker MUST still be alive!
	if err := syscall.Kill(herdrPID, 0); err != nil {
		t.Fatalf("ZERO-DISRUPTION FAILED: mock herdr PID %d was killed during switch: %v", herdrPID, err)
	}
	if err := syscall.Kill(workerPID, 0); err != nil {
		t.Fatalf("ZERO-DISRUPTION FAILED: mock worker PID %d was killed during switch: %v", workerPID, err)
	}
	t.Logf("AFTER switch: %s active (KillMode=%s), %s %s, proxy.conf+env intact, mock herdr=%d & worker=%d STILL ALIVE", newUnit, newKM, oldUnit, oldActive, herdrPID, workerPID)

	// 3. Rollback drill: switch back to collie-drilltest.service and reverse data dir.
	if out, err := exec.Command("systemctl", "--user", "disable", "--now", newUnit).CombinedOutput(); err != nil {
		t.Fatalf("rollback disable %s: %v (%s)", newUnit, err, out)
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", oldUnit).CombinedOutput(); err != nil {
		t.Fatalf("rollback enable %s: %v (%s)", oldUnit, err, out)
	}
	if err := os.Remove(filepath.Join(fakeHome, ".collie")); err != nil {
		t.Fatalf("rollback remove .collie symlink: %v", err)
	}
	if err := os.Rename(filepath.Join(fakeHome, ".duomu"), filepath.Join(fakeHome, ".collie")); err != nil {
		t.Fatalf("rollback rename .duomu -> .collie: %v", err)
	}
	rbActive, _ := systemctlShowProp(oldUnit, "ActiveState")
	if rbActive != "active" {
		t.Fatalf("rollback failed: %s state=%q", oldUnit, rbActive)
	}
	if err := syscall.Kill(herdrPID, 0); err != nil {
		t.Fatalf("mock herdr PID %d died during rollback: %v", herdrPID, err)
	}
	if err := syscall.Kill(workerPID, 0); err != nil {
		t.Fatalf("mock worker PID %d died during rollback: %v", workerPID, err)
	}
	t.Logf("AFTER rollback: %s active, ~/.collie restored, mock herdr=%d & worker=%d STILL ALIVE", oldUnit, herdrPID, workerPID)
}
