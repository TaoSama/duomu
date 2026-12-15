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
	oldLabel := "com.collie." + role
	newLabel := "com.duomu." + role
	xpc := os.Getenv("XPC_SERVICE_NAME")
	if xpc == newLabel {
		return serviceMigrated, nil
	}
	uid := strconv.Itoa(os.Getuid())
	managedLegacy := xpc == oldLabel
	if !managedLegacy && xpc == "" {
		out, err := exec.Command("launchctl", "print", fmt.Sprintf("gui/%s/%s", uid, oldLabel)).Output()
		if err == nil && strings.Contains(string(out), fmt.Sprintf("pid = %d\n", os.Getpid())) {
			managedLegacy = true
		}
	}
	if !managedLegacy {
		return serviceNotManaged, nil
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

	raw, err := os.ReadFile(oldPlist)
	if err != nil {
		return serviceSkipped, fmt.Errorf("read %s: %w", oldPlist, err)
	}
	if err := atomicWriteFile(newPlist, []byte(transformLaunchdPlist(string(raw), role, exe)), 0o644); err != nil {
		return serviceSkipped, fmt.Errorf("write %s: %w", newPlist, err)
	}

	if dataDir == "" {
		dataDir = filepath.Join(home, ".duomu")
	}
	helperLabel := "com.duomu.migrate." + role
	helperPlist := filepath.Join(dataDir, helperLabel+".plist")
	helperContent := launchdMigrateHelperPlist(uid, role, oldPlist, newPlist, helperPlist)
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
