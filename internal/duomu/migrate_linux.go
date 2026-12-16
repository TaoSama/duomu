//go:build linux

package duomu

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func migrateService(role, exe, dataDir string) (serviceMigrationState, error) {
	if duomuHomeEnvSet() {
		return serviceNotManaged, nil
	}
	oldUnit := "collie-" + role + ".service"
	newUnit := "duomu-" + role + ".service"

	cg, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return serviceNotManaged, nil
	}
	state := detectSystemdServiceState(oldUnit, newUnit, string(cg), os.Getpid(), systemctlShowProp)
	if state != servicePending {
		return state, nil
	}
	if duomuEnv("NO_SERVICE_MIGRATE") != "" {
		return serviceSkipped, nil
	}
	return migrateSystemdUnit(oldUnit, newUnit, role, exe, dataDir)
}

func migrateSystemdUnit(oldUnit, newUnit, role, exe, dataDir string) (serviceMigrationState, error) {
	breakerPath, tripped := serviceMigrateBreakerTripped(dataDir, role)
	if tripped {
		return serviceSkipped, fmt.Errorf("previous service switch failed; circuit breaker %s active", breakerPath)
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return serviceSkipped, fmt.Errorf("systemctl not found: %w", err)
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return serviceSkipped, fmt.Errorf("systemd-run not found: %w", err)
	}

	if transient, err := systemctlShowProp(oldUnit, "Transient"); err == nil && transient == "yes" {
		return serviceSkipped, fmt.Errorf("%s is a transient unit; refusing automatic service switch", oldUnit)
	}

	oldPath, err := systemctlShowProp(oldUnit, "FragmentPath")
	if err != nil || oldPath == "" {
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			home, _ := os.UserHomeDir()
			xdg = filepath.Join(home, ".config")
		}
		oldPath = filepath.Join(xdg, "systemd", "user", oldUnit)
	}
	unitDir := filepath.Dir(oldPath)
	newPath := filepath.Join(unitDir, newUnit)

	raw, err := os.ReadFile(oldPath)
	if err != nil {
		return serviceSkipped, fmt.Errorf("read %s: %w", oldPath, err)
	}
	newContent := transformSystemdUnit(string(raw), role, exe)
	candidateBin := extractSystemdExecStartBinary(newContent)
	if err := verifyCandidateBinary(candidateBin); err != nil {
		return serviceSkipped, fmt.Errorf("candidate binary %q invalid: %w", candidateBin, err)
	}
	readyPath := serviceReadyPath(dataDir, role)
	if readyPath == "" {
		return serviceSkipped, fmt.Errorf("cannot determine readiness path for %s", newUnit)
	}
	if err := atomicWriteFile(newPath, []byte(newContent), 0o644); err != nil {
		return serviceSkipped, fmt.Errorf("write %s: %w", newPath, err)
	}

	oldDropInDir := filepath.Join(unitDir, oldUnit+".d")
	newDropInDir := filepath.Join(unitDir, newUnit+".d")
	if err := copySystemdDropIns(oldDropInDir, newDropInDir); err != nil {
		return serviceSkipped, fmt.Errorf("copy drop-ins %s -> %s: %w", oldDropInDir, newDropInDir, err)
	}

	// Safety gate: force KillMode=process on the old unit BEFORE stopping it so
	// other processes in its cgroup (e.g. herdr / workers) are never killed.
	tempDropIn := filepath.Join(oldDropInDir, systemdMigrateDropInName)
	if err := atomicWriteFile(tempDropIn, []byte("[Service]\nKillMode=process\n"), 0o644); err != nil {
		return serviceSkipped, fmt.Errorf("write pre-stop KillMode drop-in: %w", err)
	}
	cleanupTempDropIn := func() {
		_ = os.Remove(tempDropIn)
		_ = os.Remove(oldDropInDir) // succeeds only if empty
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	}

	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		cleanupTempDropIn()
		return serviceSkipped, fmt.Errorf("daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	killMode, err := systemctlShowProp(oldUnit, "KillMode")
	if err != nil || killMode != "process" {
		cleanupTempDropIn()
		return serviceSkipped, fmt.Errorf("expected %s KillMode=process before stop, got %q (%v)", oldUnit, killMode, err)
	}

	script := systemdMigrateScript(oldUnit, newUnit, oldDropInDir, breakerPath, readyPath)
	unitName := fmt.Sprintf("duomu-migrate-%s-%d", role, os.Getpid())
	out, err := exec.Command(
		"systemd-run", "--user",
		"--unit="+unitName,
		"--on-active=2s",
		"--collect",
		"/bin/sh", "-c", script,
	).CombinedOutput()
	if err != nil {
		cleanupTempDropIn()
		return serviceSkipped, fmt.Errorf("schedule systemd-run switch: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	log.Printf("duomu migrate: scheduled systemd service switch %s → %s (KillMode=process verified)", oldUnit, newUnit)
	return servicePending, nil
}

func systemctlShowProp(unit, prop string) (string, error) {
	out, err := exec.Command("systemctl", "--user", "show", unit, "-p", prop, "--value").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func copySystemdDropIns(oldDir, newDir string) error {
	entries, err := os.ReadDir(oldDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".conf") || ent.Name() == systemdMigrateDropInName {
			continue
		}
		src := filepath.Join(oldDir, ent.Name())
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if fi, serr := ent.Info(); serr == nil {
			mode = fi.Mode().Perm()
		}
		dst := filepath.Join(newDir, ent.Name())
		if err := atomicWriteFile(dst, []byte(transformSystemdDropIn(string(data))), mode); err != nil {
			return err
		}
	}
	return nil
}
