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
	binary   string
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
		binary:   exe,
	}
	setMigrationStatus(st)
	return st
}

const dataDirMigrateMarker = ".duomu-migrating"

// migrateDataDir atomically renames ~/.collie to ~/.duomu. Skipped when
// DUOMU_HOME or COLLIE_HOME is explicitly configured.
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
				return clearLegacyMigrationMarker(markerInNew)
			}
			return false, &dataDirConflictError{OldDir: oldDir, NewDir: newDir}
		}
		if os.IsNotExist(oldErr) {
			return clearLegacyMigrationMarker(markerInNew)
		}
		if oldErr != nil {
			return false, oldErr
		}
		if oldInfo.IsDir() && newInfo.IsDir() {
			if absorbed, err := absorbLegacyImagesShell(oldDir, newDir); err != nil {
				return false, err
			} else if absorbed {
				return clearLegacyMigrationMarker(markerInNew)
			}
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

	if err := os.Rename(oldDir, newDir); err != nil {
		return false, fmt.Errorf("rename %s -> %s: %w", oldDir, newDir, err)
	}
	log.Printf("duomu migrate: moved data dir %s → %s", oldDir, newDir)
	return clearLegacyMigrationMarker(markerInNew)
}

// absorbLegacyImagesShell cleans up a residual ~/.collie directory created on
// fresh Duomu installs by older imageToken code that hardcoded ~/.collie/images.
// It only acts when oldDir contains solely a real images/ directory with zero
// or more cached transcript image files (<20 hex>.<ext>[.tmp]), moving any
// cached images into newDir/images/ and removing the empty shell so dual-dir
// checks do not falsely trip.
func absorbLegacyImagesShell(oldDir, newDir string) (bool, error) {
	entries, err := os.ReadDir(oldDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "images" {
		return false, nil
	}
	imgDir := filepath.Join(oldDir, "images")
	imgInfo, err := os.Lstat(imgDir)
	if err != nil || !imgInfo.IsDir() || imgInfo.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	imgEntries, err := os.ReadDir(imgDir)
	if err != nil {
		return false, nil
	}
	for _, e := range imgEntries {
		fi, err := os.Lstat(filepath.Join(imgDir, e.Name()))
		if err != nil || !fi.Mode().IsRegular() || !isLegacyCachedImageName(e.Name()) {
			return false, nil
		}
	}
	if len(imgEntries) > 0 {
		dstImgDir := filepath.Join(newDir, "images")
		if err := os.MkdirAll(dstImgDir, 0o700); err != nil {
			return false, fmt.Errorf("create %s: %w", dstImgDir, err)
		}
		for _, e := range imgEntries {
			src := filepath.Join(imgDir, e.Name())
			if strings.HasSuffix(e.Name(), ".tmp") {
				if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
					return false, err
				}
				continue
			}
			dst := filepath.Join(dstImgDir, e.Name())
			if _, err := os.Stat(dst); err == nil {
				if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
					return false, err
				}
				continue
			}
			if err := os.Rename(src, dst); err != nil {
				return false, fmt.Errorf("move cached image %s -> %s: %w", src, dst, err)
			}
		}
	}
	if err := os.Remove(imgDir); err != nil {
		return false, fmt.Errorf("remove %s: %w", imgDir, err)
	}
	if err := os.Remove(oldDir); err != nil {
		return false, fmt.Errorf("remove %s: %w", oldDir, err)
	}
	log.Printf("duomu migrate: absorbed legacy images shell %s into %s", oldDir, newDir)
	return true, nil
}

func isLegacyCachedImageName(name string) bool {
	base := strings.TrimSuffix(name, ".tmp")
	ext := filepath.Ext(base)
	switch ext {
	case ".png", ".jpg", ".gif", ".webp":
	default:
		return false
	}
	stem := strings.TrimSuffix(base, ext)
	if len(stem) != 20 {
		return false
	}
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

const binMigrateMarker = ".duomu-bin-migrating"

// migrateBinary installs the canonical duomu executable beside a real legacy
// executable. Keep the original file so a service still pointing to it can
// restart during handoff or rollback.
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
		exe = resolved
		if filepath.Base(exe) != "duomu" {
			return exe, true, nil
		}
	}

	dir := filepath.Dir(exe)
	marker := filepath.Join(dir, binMigrateMarker)
	if filepath.Base(exe) == "duomu" {
		ok, err := clearLegacyMigrationMarker(marker)
		return exe, ok, err
	}
	if filepath.Base(exe) != "collie" || !fi.Mode().IsRegular() {
		return exe, true, nil
	}

	dst := filepath.Join(dir, "duomu")
	data, err := os.ReadFile(exe)
	if err != nil {
		return exe, false, err
	}
	if err := atomicWriteFile(dst, data, fi.Mode().Perm()); err != nil {
		return exe, false, fmt.Errorf("install %s: %w", dst, err)
	}
	log.Printf("duomu migrate: installed binary %s → %s", exe, dst)
	ok, err := clearLegacyMigrationMarker(marker)
	return dst, ok, err
}

func clearLegacyMigrationMarker(path string) (bool, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("remove legacy migration marker %s: %w", path, err)
	}
	return true, nil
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
