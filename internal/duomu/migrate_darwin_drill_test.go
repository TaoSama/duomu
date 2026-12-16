//go:build darwin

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

// TestLaunchdZeroDisruptionDrill empirically verifies on real macOS launchd
// that migrateLaunchdService switches com.collie.drilltest -> com.duomu.drilltest
// without killing detached herdr/worker processes, handles an already-loaded
// com.duomu.drilltest without rolling back to duplicates, survives kill -9 +
// re-run, and supports clean rollback + circuit breaker halting.
//
// Opt-in only: set DUOMU_RUN_LAUNCHD_DRILL=1 on a non-Router Mac.
func TestLaunchdZeroDisruptionDrill(t *testing.T) {
	if os.Getenv("DUOMU_RUN_LAUNCHD_DRILL") != "1" {
		t.Skip("set DUOMU_RUN_LAUNCHD_DRILL=1 to run live macOS launchd drill")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Fatalf("resolve home: %v", err)
	}
	uid := strconv.Itoa(os.Getuid())
	role := "drilltest"
	oldLabel := "com.collie." + role
	newLabel := "com.duomu." + role
	helperLabel := "com.duomu.migrate." + role
	oldDomain := fmt.Sprintf("gui/%s/%s", uid, oldLabel)
	newDomain := fmt.Sprintf("gui/%s/%s", uid, newLabel)
	helperDomain := fmt.Sprintf("gui/%s/%s", uid, helperLabel)
	guiDomain := fmt.Sprintf("gui/%s", uid)

	agentsDir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPlist := filepath.Join(agentsDir, oldLabel+".plist")
	newPlist := filepath.Join(agentsDir, newLabel+".plist")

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
	logFile := filepath.Join(scratch, "collie-"+role+".log")

	fakeHome := filepath.Join(scratch, "home")
	fakeOldData := filepath.Join(fakeHome, ".collie")
	fakeNewData := filepath.Join(fakeHome, ".duomu")
	if err := os.MkdirAll(fakeOldData, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeOldData, "node.json"), []byte(`{"hub":"http://127.0.0.1:7788"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var herdrPID, workerPID int
	t.Cleanup(func() {
		_ = exec.Command("launchctl", "bootout", helperDomain).Run()
		_ = exec.Command("launchctl", "bootout", newDomain).Run()
		_ = exec.Command("launchctl", "bootout", oldDomain).Run()
		_ = os.Remove(oldPlist)
		_ = os.Remove(oldPlist + ".migrated")
		_ = os.Remove(newPlist)
		_ = os.Remove(filepath.Join(fakeNewData, helperLabel+".plist"))
		for _, p := range []int{herdrPID, workerPID} {
			if p > 0 {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		}
	})

	readyFile := serviceReadyPath(fakeNewData, role)

	// Spawn a detached mock herdr (Setsid=true, matching startDetachedHerdrCommand
	// in herdr.go) which spawns a mock worker process underneath it.
	daemonScript := fmt.Sprintf(`#!/bin/sh
set -eu
env > %q
if [ ! -f %q ]; then
  /usr/bin/perl -MPOSIX -e '
    my $pid = fork(); exit 0 if $pid;
    POSIX::setsid();
    open(my $hf, ">", $ARGV[0]) or die $!; print $hf "$$\n"; close($hf);
    my $wpid = fork();
    if ($wpid == 0) {
      open(my $wf, ">", $ARGV[1]) or die $!; print $wf "$$\n"; close($wf);
      sleep 300;
      exit 0;
    }
    sleep 300;
  ' %q %q
fi
mkdir -p %q
printf '%%s\n' "$$" > %q
trap 'exit 0' TERM INT
while true; do sleep 1; done
`, envDumpFile, herdrPIDFile, herdrPIDFile, workerPIDFile, filepath.Dir(readyFile), readyFile)

	if err := os.WriteFile(oldBin, []byte(daemonScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if gotBin, _, err := migrateBinary(oldBin); err != nil || gotBin != newBin {
		t.Fatalf("migrateBinary: got %q err=%v", gotBin, err)
	}
	if _, err := migrateDataDirAt(fakeOldData, fakeNewData); err != nil {
		t.Fatalf("migrateDataDirAt: %v", err)
	}

	legacyPlistContent := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>node</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string>
    <key>COLLIE_DRILL_FLAG</key><string>keep-me</string>
  </dict>
  <key>WorkingDirectory</key><string>%s</string>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>2</integer>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, oldLabel, oldBin, scratch, logFile, logFile)

	if err := os.WriteFile(oldPlist, []byte(legacyPlistContent), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command("launchctl", "bootout", oldDomain).Run()
	_ = exec.Command("launchctl", "bootout", newDomain).Run()
	if out, err := exec.Command("launchctl", "bootstrap", guiDomain, oldPlist).CombinedOutput(); err != nil {
		t.Fatalf("bootstrap %s: %v (%s)", oldLabel, err, out)
	}

	readPID := func(path string) int {
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			b, err := os.ReadFile(path)
			if err == nil && strings.TrimSpace(string(b)) != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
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

	launchctlPrint := func(label string) (string, error) {
		out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%s/%s", uid, label)).Output()
		return string(out), err
	}
	waitRunningPID := func(label string) int {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			out, err := launchctlPrint(label)
			if err == nil {
				for _, line := range strings.Split(out, "\n") {
					s := strings.TrimSpace(line)
					if strings.HasPrefix(s, "pid = ") {
						if n, err := strconv.Atoi(strings.TrimPrefix(s, "pid = ")); err == nil && n > 0 {
							return n
						}
					}
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s to have a running pid", label)
		return 0
	}

	oldMainPID := waitRunningPID(oldLabel)
	// Verify P1-2 PID check against real launchctl print output.
	if st := detectLaunchdServiceState(oldLabel, newLabel, oldLabel, oldMainPID, launchctlPrint); st != servicePending {
		t.Fatalf("detectLaunchdServiceState for real MainPID %d: got %v, want servicePending", oldMainPID, st)
	}
	if st := detectLaunchdServiceState(oldLabel, newLabel, oldLabel, oldMainPID+9999, launchctlPrint); st != serviceNotManaged {
		t.Fatalf("detectLaunchdServiceState for child PID with inherited XPC: got %v, want serviceNotManaged", st)
	}
	t.Logf("BEFORE switch: %s running pid=%d, mock herdr=%d worker=%d", oldLabel, oldMainPID, herdrPID, workerPID)

	// 1. Live switch using production migrateLaunchdService.
	st, err := migrateLaunchdService(uid, role, newBin, oldPlist, newPlist, fakeNewData)
	if err != nil || st != servicePending {
		t.Fatalf("migrateLaunchdService: state=%v err=%v", st, err)
	}

	newMainPID := waitRunningPID(newLabel)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, oldErr := launchctlPrint(oldLabel)
		_, oldPlistErr := os.Stat(oldPlist)
		_, helperPlistErr := os.Stat(filepath.Join(fakeNewData, helperLabel+".plist"))
		if oldErr != nil && os.IsNotExist(oldPlistErr) && os.IsNotExist(helperPlistErr) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := launchctlPrint(oldLabel); err == nil {
		t.Fatalf("expected %s booted out after switch", oldLabel)
	}
	if _, err := os.Stat(oldPlist); !os.IsNotExist(err) {
		t.Fatalf("expected %s renamed away after switch, stat err=%v", oldPlist, err)
	}
	if _, err := os.Stat(oldPlist + ".migrated"); err != nil {
		t.Fatalf("expected %s.migrated after switch, err=%v", oldPlist, err)
	}
	if _, err := os.Stat(filepath.Join(fakeNewData, helperLabel+".plist")); !os.IsNotExist(err) {
		t.Fatalf("expected helper plist cleaned up, stat err=%v", err)
	}
	envData, err := os.ReadFile(envDumpFile)
	if err != nil || !strings.Contains(string(envData), "DUOMU_DRILL_FLAG=keep-me") {
		t.Fatalf("new launchd service missing upgraded DUOMU_DRILL_FLAG: err=%v env=%s", err, string(envData))
	}
	if err := syscall.Kill(herdrPID, 0); err != nil {
		t.Fatalf("ZERO-DISRUPTION FAILED: mock herdr PID %d died during launchd switch: %v", herdrPID, err)
	}
	if err := syscall.Kill(workerPID, 0); err != nil {
		t.Fatalf("ZERO-DISRUPTION FAILED: mock worker PID %d died during launchd switch: %v", workerPID, err)
	}
	t.Logf("AFTER switch: %s running pid=%d, %s unloaded + .migrated, helper cleaned, mock herdr=%d & worker=%d STILL ALIVE", newLabel, newMainPID, oldLabel, herdrPID, workerPID)

	// 2. P1-3 already-loaded path: both com.duomu.drilltest and com.collie.drilltest loaded.
	if err := os.Rename(oldPlist+".migrated", oldPlist); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("launchctl", "bootstrap", guiDomain, oldPlist).CombinedOutput(); err != nil {
		t.Fatalf("bootstrap duplicate %s: %v (%s)", oldLabel, err, out)
	}
	_ = waitRunningPID(oldLabel)
	if st, err := migrateLaunchdService(uid, role, newBin, oldPlist, newPlist, fakeNewData); err != nil || st != servicePending {
		t.Fatalf("already-loaded migrateLaunchdService: state=%v err=%v", st, err)
	}
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, oldErr := launchctlPrint(oldLabel)
		_, oldPlistErr := os.Stat(oldPlist)
		if oldErr != nil && os.IsNotExist(oldPlistErr) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, err := launchctlPrint(oldLabel); err == nil {
		t.Fatalf("already-loaded path left %s running (duplicate!)", oldLabel)
	}
	if _, err := launchctlPrint(newLabel); err != nil {
		t.Fatalf("already-loaded path stopped %s: %v", newLabel, err)
	}
	if _, tripped := serviceMigrateBreakerTripped(fakeNewData, role); tripped {
		t.Fatal("already-loaded path must not trip circuit breaker")
	}
	t.Logf("AFTER already-loaded path: %s kept running, duplicate %s booted out + renamed to .migrated", newLabel, oldLabel)

	// 3. Kill -9 + KeepAlive recovery and marker idempotency.
	curPID := waitRunningPID(newLabel)
	if err := syscall.Kill(curPID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill -9 %d: %v", curPID, err)
	}
	recoveredPID := 0
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, err := launchctlPrint(newLabel)
		if err == nil {
			for _, line := range strings.Split(out, "\n") {
				s := strings.TrimSpace(line)
				if strings.HasPrefix(s, "pid = ") {
					if n, err := strconv.Atoi(strings.TrimPrefix(s, "pid = ")); err == nil && n > 0 && n != curPID {
						recoveredPID = n
						break
					}
				}
			}
		}
		if recoveredPID > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if recoveredPID == 0 {
		t.Fatalf("launchd did not restart %s after kill -9 %d", newLabel, curPID)
	}
	// Simulate crash between data dir rename and symlink creation, then re-run.
	if err := os.Remove(fakeOldData); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeNewData, dataDirMigrateMarker), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := migrateDataDirAt(fakeOldData, fakeNewData); !ok || err != nil {
		t.Fatalf("kill-9 data dir recovery: ok=%v err=%v", ok, err)
	}
	if err := syscall.Kill(herdrPID, 0); err != nil {
		t.Fatalf("mock herdr PID %d died during kill-9 test: %v", herdrPID, err)
	}
	if err := syscall.Kill(workerPID, 0); err != nil {
		t.Fatalf("mock worker PID %d died during kill-9 test: %v", workerPID, err)
	}
	t.Logf("AFTER kill-9: %s restarted (old=%d -> new=%d), data marker recovered, mock herdr=%d & worker=%d STILL ALIVE", newLabel, curPID, recoveredPID, herdrPID, workerPID)

	// 4. Rollback + circuit breaker drill.
	if out, err := exec.Command("launchctl", "bootout", newDomain).CombinedOutput(); err != nil {
		t.Fatalf("rollback bootout %s: %v (%s)", newLabel, err, out)
	}
	if err := os.Rename(oldPlist+".migrated", oldPlist); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("launchctl", "bootstrap", guiDomain, oldPlist).CombinedOutput(); err != nil {
		t.Fatalf("rollback bootstrap %s: %v (%s)", oldLabel, err, out)
	}
	rbPID := waitRunningPID(oldLabel)
	if err := os.Remove(fakeOldData); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fakeNewData, fakeOldData); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(herdrPID, 0); err != nil {
		t.Fatalf("mock herdr PID %d died during rollback: %v", herdrPID, err)
	}
	if err := syscall.Kill(workerPID, 0); err != nil {
		t.Fatalf("mock worker PID %d died during rollback: %v", workerPID, err)
	}
	t.Logf("AFTER rollback: %s restored pid=%d, ~/.collie restored, mock herdr=%d & worker=%d STILL ALIVE", oldLabel, rbPID, herdrPID, workerPID)

	// 5. Failed bootstrap triggers helper rollback + circuit breaker (no retry loop).
	// Pass an invalid newPlist path inside helper so bootstrap fails deterministically.
	breakerPath := serviceMigrateBreakerPath(fakeOldData, role)
	badNewPlist := filepath.Join(scratch, "does-not-exist.plist")
	helperPlist := filepath.Join(fakeOldData, helperLabel+".plist")
	if err := atomicWriteFile(helperPlist, []byte(launchdMigrateHelperPlist(uid, role, oldPlist, badNewPlist, helperPlist, breakerPath, serviceReadyPath(fakeOldData, role))), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command("launchctl", "bootout", helperDomain).Run()
	if out, err := exec.Command("launchctl", "bootstrap", guiDomain, helperPlist).CombinedOutput(); err != nil {
		t.Fatalf("bootstrap failure-path helper: %v (%s)", err, out)
	}
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(breakerPath); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if _, tripped := serviceMigrateBreakerTripped(fakeOldData, role); !tripped {
		t.Fatalf("expected circuit breaker %s tripped after failed bootstrap", breakerPath)
	}
	rbPID2 := waitRunningPID(oldLabel)
	if st, err := migrateLaunchdService(uid, role, newBin, oldPlist, newPlist, fakeOldData); st != serviceSkipped || err == nil {
		t.Fatalf("expected migrateLaunchdService halted by breaker, got state=%v err=%v", st, err)
	}
	t.Logf("AFTER failed-bootstrap rollback: %s restored pid=%d, circuit breaker tripped and halted retry loop", oldLabel, rbPID2)
}
