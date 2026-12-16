//go:build darwin

package duomu

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func migrateService(role, exe, dataDir string) (serviceMigrationState, error) {
	if duomuHomeEnvSet() {
		return serviceNotManaged, nil
	}
	oldLabel := "com.collie." + role
	newLabel := "com.duomu." + role
	uid := strconv.Itoa(os.Getuid())
	printLabel := func(label string) (string, error) {
		out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%s/%s", uid, label)).Output()
		return string(out), err
	}
	state := detectLaunchdServiceState(oldLabel, newLabel, os.Getenv("XPC_SERVICE_NAME"), os.Getpid(), printLabel)
	if state != servicePending {
		return state, nil
	}
	if duomuEnv("NO_SERVICE_MIGRATE") != "" {
		return serviceSkipped, nil
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return serviceSkipped, fmt.Errorf("resolve home dir: %v", err)
	}
	agentsDir := filepath.Join(home, "Library", "LaunchAgents")
	oldPlist := filepath.Join(agentsDir, oldLabel+".plist")
	newPlist := filepath.Join(agentsDir, newLabel+".plist")
	if dataDir == "" {
		dataDir = filepath.Join(home, ".duomu")
	}
	return migrateLaunchdService(uid, role, exe, oldPlist, newPlist, dataDir)
}

func migrateLaunchdService(uid, role, exe, oldPlist, newPlist, dataDir string) (serviceMigrationState, error) {
	breakerPath, tripped := serviceMigrateBreakerTripped(dataDir, role)
	if tripped {
		return serviceSkipped, fmt.Errorf("previous service switch failed; circuit breaker %s active", breakerPath)
	}
	oldLabel := "com.collie." + role
	newLabel := "com.duomu." + role

	raw, err := os.ReadFile(oldPlist)
	if err != nil {
		return serviceSkipped, fmt.Errorf("read %s: %w", oldPlist, err)
	}
	newContent := transformLaunchdPlist(string(raw), role, exe)
	candidateBin := extractLaunchdProgramBinary(newContent)
	if err := verifyCandidateBinary(candidateBin); err != nil {
		return serviceSkipped, fmt.Errorf("candidate binary %q invalid: %w", candidateBin, err)
	}
	readyPath := serviceReadyPath(dataDir, role)
	if readyPath == "" {
		return serviceSkipped, fmt.Errorf("cannot determine readiness path for %s", newLabel)
	}
	if err := atomicWriteFile(newPlist, []byte(newContent), 0o644); err != nil {
		return serviceSkipped, fmt.Errorf("write %s: %w", newPlist, err)
	}

	helperLabel := "com.duomu.migrate." + role
	helperPlist := filepath.Join(dataDir, helperLabel+".plist")
	helperContent := launchdMigrateHelperPlist(uid, role, oldPlist, newPlist, helperPlist, breakerPath, readyPath)
	if err := atomicWriteFile(helperPlist, []byte(helperContent), 0o600); err != nil {
		return serviceSkipped, fmt.Errorf("write helper plist %s: %w", helperPlist, err)
	}

	_ = exec.Command("launchctl", "bootout", fmt.Sprintf("gui/%s/%s", uid, helperLabel)).Run()
	if out, err := exec.Command("launchctl", "bootstrap", "gui/"+uid, helperPlist).CombinedOutput(); err != nil {
		_ = os.Remove(helperPlist)
		return serviceSkipped, fmt.Errorf("bootstrap helper %s: %v (%s)", helperLabel, err, strings.TrimSpace(string(out)))
	}
	log.Printf("duomu migrate: scheduled launchd service switch %s → %s", oldLabel, newLabel)
	return servicePending, nil
}
