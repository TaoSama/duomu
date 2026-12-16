package duomu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// duomuEnv reads DUOMU_<suffix>, falling back to legacy COLLIE_<suffix> only
// when DUOMU_<suffix> is unset (so an explicit empty DUOMU_<suffix>="" clears
// any inherited COLLIE_<suffix>).
func duomuEnv(suffix string) string {
	if v, ok := os.LookupEnv("DUOMU_" + suffix); ok {
		return v
	}
	return os.Getenv("COLLIE_" + suffix)
}

// duomuEnvOr returns duomuEnv(suffix), or def when neither variable is set.
func duomuEnvOr(suffix, def string) string {
	if v := duomuEnv(suffix); v != "" {
		return v
	}
	return def
}

// lookupDuomuEnv checks DUOMU_<suffix>, then legacy COLLIE_<suffix>.
func lookupDuomuEnv(suffix string) (string, bool) {
	if v, ok := os.LookupEnv("DUOMU_" + suffix); ok {
		return v, true
	}
	return os.LookupEnv("COLLIE_" + suffix)
}

// unsetDuomuEnv clears both DUOMU_<suffix> and legacy COLLIE_<suffix>.
func unsetDuomuEnv(suffix string) {
	os.Unsetenv("DUOMU_" + suffix)
	os.Unsetenv("COLLIE_" + suffix)
}

// duomuHomeEnvSet reports whether either DUOMU_HOME or COLLIE_HOME is set.
func duomuHomeEnvSet() bool {
	return duomuEnv("HOME") != ""
}

// dataDirConflictError reports that both ~/.collie and ~/.duomu exist as
// separate entries without one pointing to the other. Hub, Node, and CLI stop
// with this diagnostic instead of silently opening a split-brain directory.
type dataDirConflictError struct {
	OldDir string
	NewDir string
}

func (e *dataDirConflictError) Error() string {
	return fmt.Sprintf("data directory conflict: both %s and %s exist as separate directories; merge or remove one, or set DUOMU_HOME explicitly", e.OldDir, e.NewDir)
}

// resolveDataDir is the unified data-root selector for Hub, Node, and CLI.
// Explicit DUOMU_HOME / COLLIE_HOME always wins. Otherwise ~/.duomu is used
// when ~/.collie is absent or links to ~/.duomu, ~/.collie is used when
// ~/.duomu does not exist yet, and distinct coexisting directories fail closed
// with dataDirConflictError.
func resolveDataDir(home string) (string, error) {
	if d := duomuEnv("HOME"); d != "" {
		return d, nil
	}
	if home == "" {
		return "", errors.New("cannot determine home directory; set DUOMU_HOME explicitly")
	}
	newDir := filepath.Join(home, ".duomu")
	oldDir := filepath.Join(home, ".collie")
	_, newErr := os.Lstat(newDir)
	_, oldErr := os.Lstat(oldDir)
	if newErr != nil && !os.IsNotExist(newErr) {
		return "", newErr
	}
	if oldErr != nil && !os.IsNotExist(oldErr) {
		return "", oldErr
	}
	if newErr == nil && oldErr == nil {
		newStat, nsErr := os.Stat(newDir)
		oldStat, osErr := os.Stat(oldDir)
		if nsErr == nil && osErr == nil && os.SameFile(newStat, oldStat) {
			return newDir, nil
		}
		return "", &dataDirConflictError{OldDir: oldDir, NewDir: newDir}
	}
	if newErr == nil {
		return newDir, nil
	}
	if oldErr == nil {
		if fi, err := os.Stat(oldDir); err == nil && fi.IsDir() {
			return oldDir, nil
		}
	}
	return newDir, nil
}

// defaultDataDir returns the data directory for Duomu when a caller cannot
// surface an error directly (startup entry points validate with resolveDataDir).
func defaultDataDir(home string) string {
	if d, err := resolveDataDir(home); err == nil {
		return d
	}
	if d := duomuEnv("HOME"); d != "" {
		return d
	}
	return filepath.Join(home, ".duomu")
}
