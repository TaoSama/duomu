package duomu

import (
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

// defaultDataDir returns the data directory for Duomu:
// explicit DUOMU_HOME / COLLIE_HOME wins; otherwise ~/.duomu, falling back to
// ~/.collie only when ~/.duomu does not exist yet and ~/.collie is a directory
// (e.g. a CLI command run before the daemon migrates, or if migration failed).
func defaultDataDir(home string) string {
	if d := duomuEnv("HOME"); d != "" {
		return d
	}
	newDir := filepath.Join(home, ".duomu")
	if _, err := os.Lstat(newDir); err == nil {
		return newDir
	}
	oldDir := filepath.Join(home, ".collie")
	if fi, err := os.Stat(oldDir); err == nil && fi.IsDir() {
		return oldDir
	}
	return newDir
}
