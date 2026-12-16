package duomu

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

type serviceMigrationState int

const (
	serviceNotManaged serviceMigrationState = iota
	serviceMigrated
	servicePending
	serviceSkipped
)

// migrationStatus records the outcome of startup self-migration from Collie to
// Duomu. Errors are non-fatal: the process keeps running in its current layout
// and reports diagnostics through /api/state and /api/devices.
type migrationStatus struct {
	Migrated bool
	Pending  bool
	Error    string
}

var selfMigration atomic.Pointer[migrationStatus]

func currentMigrationStatus() migrationStatus {
	if p := selfMigration.Load(); p != nil {
		return *p
	}
	return migrationStatus{}
}

func setMigrationStatus(st migrationStatus) {
	cp := st
	selfMigration.Store(&cp)
}

type selfMigrationOptions struct {
	Role        string // "hub" or "node"
	SkipService bool
}

// runSelfMigration performs idempotent, crash-safe migration from Collie's
// runtime layout (~/.collie, bin/collie, collie-<role> service) to Duomu's
// layout before the daemon opens its database or extensions.
func runSelfMigration(opts selfMigrationOptions) migrationStatus {
	var errs []string
	home, _ := os.UserHomeDir()
	dataOK := true
	if home != "" {
		ok, err := migrateDataDir(home)
		dataOK = ok
		if err != nil {
			log.Printf("duomu migrate: data dir: %v", err)
			errs = append(errs, "data dir: "+err.Error())
		}
	}

	binOK := true
	exe, exeErr := os.Executable()
	if exeErr == nil && exe != "" {
		newExe, ok, err := migrateBinary(exe)
		exe = newExe
		binOK = ok
		if err != nil {
			log.Printf("duomu migrate: binary: %v", err)
			errs = append(errs, "binary: "+err.Error())
		}
	}

	svcOK := true
	pending := false
	if !opts.SkipService && opts.Role != "" && !duomuHomeEnvSet() {
		if !dataOK || !binOK {
			svcOK = false
		} else if dataDir, dirErr := resolveDataDir(home); dirErr != nil {
			svcOK = false
			log.Printf("duomu migrate: service skipped due to data dir: %v", dirErr)
			errs = append(errs, "service: "+dirErr.Error())
		} else {
			state, err := migrateService(opts.Role, exe, dataDir)
			if err != nil {
				svcOK = false
				log.Printf("duomu migrate: service: %v", err)
				errs = append(errs, "service: "+err.Error())
			} else {
				switch state {
				case servicePending:
					svcOK = false
					pending = true
				case serviceSkipped:
					svcOK = false
				case serviceMigrated, serviceNotManaged:
					svcOK = true
				}
			}
		}
	}

	st := migrationStatus{
		Migrated: dataOK && binOK && svcOK && len(errs) == 0,
		Pending:  pending,
		Error:    strings.Join(errs, "; "),
	}
	setMigrationStatus(st)
	return st
}

const dataDirMigrateMarker = ".duomu-migrating"

// migrateDataDir atomically renames ~/.collie to ~/.duomu and leaves a
// compatibility symlink ~/.collie -> ~/.duomu. Skipped when DUOMU_HOME or
// COLLIE_HOME is explicitly configured.
func migrateDataDir(home string) (bool, error) {
	if duomuHomeEnvSet() || home == "" {
		return true, nil
	}
	return migrateDataDirAt(filepath.Join(home, ".collie"), filepath.Join(home, ".duomu"))
}

func migrateDataDirAt(oldDir, newDir string) (bool, error) {
	newInfo, newErr := os.Lstat(newDir)
	oldInfo, oldErr := os.Lstat(oldDir)
	markerInNew := filepath.Join(newDir, dataDirMigrateMarker)

	if newErr == nil {
		if oldErr == nil && oldInfo.Mode()&os.ModeSymlink != 0 {
			newStat, nsErr := os.Stat(newDir)
			oldStat, osErr := os.Stat(oldDir)
			if nsErr == nil && osErr == nil && os.SameFile(newStat, oldStat) {
				_ = os.Remove(markerInNew)
				return true, nil
			}
			return false, &dataDirConflictError{OldDir: oldDir, NewDir: newDir}
		}
		if os.IsNotExist(oldErr) {
			if _, merr := os.Lstat(markerInNew); merr == nil {
				if err := os.Symlink(newDir, oldDir); err != nil {
					return false, fmt.Errorf("create symlink %s -> %s: %w", oldDir, newDir, err)
				}
				_ = os.Remove(markerInNew)
			}
			return true, nil
		}
		if oldErr != nil {
			return false, oldErr
		}
		if oldInfo.IsDir() && newInfo.IsDir() {
			return false, &dataDirConflictError{OldDir: oldDir, NewDir: newDir}
		}
		return false, fmt.Errorf("unexpected existing path at %s", oldDir)
	}
	if !os.IsNotExist(newErr) {
		return false, newErr
	}

	// newDir does not exist yet.
	if os.IsNotExist(oldErr) {
		return true, nil // fresh install
	}
	if oldErr != nil {
		return false, oldErr
	}
	if oldInfo.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}
	if !oldInfo.IsDir() {
		return false, fmt.Errorf("%s is not a directory", oldDir)
	}

	markerInOld := filepath.Join(oldDir, dataDirMigrateMarker)
	if err := os.WriteFile(markerInOld, []byte("1\n"), 0o600); err != nil {
		return false, fmt.Errorf("write migration marker: %w", err)
	}
	if err := os.Rename(oldDir, newDir); err != nil {
		_ = os.Remove(markerInOld)
		return false, fmt.Errorf("rename %s -> %s: %w", oldDir, newDir, err)
	}
	if err := os.Symlink(newDir, oldDir); err != nil {
		// Keep markerInNew so the next startup finishes symlink creation.
		return false, fmt.Errorf("create symlink %s -> %s: %w", oldDir, newDir, err)
	}
	_ = os.Remove(markerInNew)
	log.Printf("duomu migrate: moved data dir %s → %s (symlink preserved)", oldDir, newDir)
	return true, nil
}

const binMigrateMarker = ".duomu-bin-migrating"

// migrateBinary renames a regular executable named "collie" to "duomu" in the
// same directory and leaves an atomic relative symlink "collie" -> "duomu".
func migrateBinary(exe string) (string, bool, error) {
	if exe == "" {
		return exe, true, nil
	}
	fi, err := os.Lstat(exe)
	if err != nil {
		return exe, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(exe)
		if rerr != nil {
			return exe, false, rerr
		}
		if filepath.Base(resolved) == "duomu" {
			return resolved, true, nil
		}
		return resolved, true, nil
	}

	dir := filepath.Dir(exe)
	base := filepath.Base(exe)
	marker := filepath.Join(dir, binMigrateMarker)
	legacyPath := filepath.Join(dir, "collie")

	if base == "duomu" {
		if _, merr := os.Lstat(marker); merr == nil {
			if err := atomicSymlink("duomu", legacyPath); err != nil {
				return exe, false, fmt.Errorf("finish symlink %s -> duomu: %w", legacyPath, err)
			}
			_ = os.Remove(marker)
		}
		return exe, true, nil
	}
	if base != "collie" || !fi.Mode().IsRegular() {
		return exe, true, nil
	}

	dst := filepath.Join(dir, "duomu")
	if err := os.WriteFile(marker, []byte("1\n"), 0o600); err != nil {
		return exe, false, fmt.Errorf("write binary migration marker: %w", err)
	}
	if err := os.Rename(exe, dst); err != nil {
		_ = os.Remove(marker)
		return exe, false, fmt.Errorf("rename %s -> %s: %w", exe, dst, err)
	}
	if err := atomicSymlink("duomu", exe); err != nil {
		// Leave marker so the next startup creates the collie -> duomu symlink.
		return dst, false, fmt.Errorf("create symlink %s -> duomu: %w", exe, err)
	}
	_ = os.Remove(marker)
	log.Printf("duomu migrate: moved binary %s → %s (symlink preserved)", exe, dst)
	return dst, true, nil
}

func atomicSymlink(target, linkPath string) error {
	dir := filepath.Dir(linkPath)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s-link-%d", filepath.Base(linkPath), os.Getpid()))
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, linkPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	tmp = ""
	return nil
}
