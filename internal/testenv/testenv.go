// Package testenv provides test-only environment isolation helpers so Go unit
// tests and their child processes never inherit live Duomu Hub, worker, Herdr,
// APNs, or host-agent environment variables from the caller's session.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Options controls narrow exceptions for self-exec test helper subprocesses.
type Options struct {
	// KeepUpdated preserves DUOMU_UPDATED / COLLIE_UPDATED for update-reaper
	// subprocess tests that assert the post-exec marker.
	KeepUpdated bool
}

// RuntimeDuomuEnvSuffixes lists every DUOMU_<suffix> and legacy COLLIE_<suffix>
// runtime variable read by non-test code.
var RuntimeDuomuEnvSuffixes = []string{
	// Hub / CLI targeting and caller identity.
	"HOME",
	"HUB_URL",
	"CALLER_TOKEN",
	"LEADER_CAPABILITY",
	"WORKER_INSTANCE_ID",
	// Hub / node server, HA, migration, and herdr controls.
	"ADDR",
	"TOKEN",
	"URL",
	"UI",
	"WB_DOMAIN",
	"STANDBY",
	"PRIMARY",
	"ADVERTISE",
	"HA_TOKEN",
	"HA_LEASE_URL",
	"HA_ALLOW_HTTP",
	"EPHEMERAL",
	"NO_AUTO_HERDR",
	"NO_SERVICE_MIGRATE",
	"UPDATED",
	// APNs relay and direct push credentials.
	"APNS_RELAY",
	"APNS_RELAY_TOKEN",
	"APNS_RELAY_SECRET",
	"APNS_KEY_PATH",
	"APNS_KEY_PEM",
	"APNS_KEY_ID",
	"APNS_TEAM_ID",
	"APNS_BUNDLE_ID",
	"APNS_ALLOWED_BUNDLE_IDS",
	// Extensions, review pairing, metrics, resource guard, GC, and font config.
	"EXT_PASS_ENV",
	"EXT_OOM_SCORE_ADJ",
	"EXT_MEM_LIMIT_MB",
	"EXTENSION_ID",
	"EXTENSION_DIR",
	"EXTENSION_DATA",
	"LARKX_FAKE",
	"REVIEW_PAIR_CODE",
	"REVIEW_PAIR_EXPIRES",
	"REVIEW_PAIR_MAX_DEVICES",
	"MEM_WARN_PCT",
	"WORKER_RSS_WARN",
	"MAX_WORKERS_PER_NODE",
	"MEM_SNAP_THRESHOLD_PCT",
	"METRICS_RETENTION_RAW",
	"METRICS_RETENTION_1M",
	"METRICS_RETENTION_10M",
	"UPLOADS_GC_GRACE",
	"UPLOADS_MAX_BYTES",
	"UPLOADS_GC_DISABLED",
	"WORKER_IDLE_GC_MINUTES",
	"GIF_FONT",
}

// RuntimeExactEnvKeys lists non-DUOMU/COLLIE host variables read by non-test
// code that could redirect CLI, probe, alias, or credential lookups to live
// machine state.
var RuntimeExactEnvKeys = []string{
	"ZDOTDIR",
	"CODEX_HOME",
	"CLAUDE_CONFIG_DIR",
	"CLAUDECODE",
	"LARK_PROFILE",
	"ANTHROPIC_BASE_URL",
	"ANTHROPIC_AUTH_TOKEN",
	"OPENAI_BASE_URL",
	"OPENAI_API_KEY",
	"GH_TOKEN",
	"GITHUB_TOKEN",
	"XPC_SERVICE_NAME",
}

// RuntimeEnvPrefixes lists variable prefixes stripped from the test process
// environment so neither the test nor any spawned child inherits them.
var RuntimeEnvPrefixes = []string{
	"HERDR_",
	"APNS_",
	"CLAUDE_CODE_",
	"ANTIGRAVITY_",
	"DUOMU_PRESERVED_",
	"COLLIE_PRESERVED_",
}

// Isolate strips live Duomu/Herdr/APNs/agent runtime variables and points
// COLLIE_HOME at a fresh temporary directory while leaving DUOMU_HOME unset.
// Leaving DUOMU_HOME unset ensures:
//  1. Tests that set neither DUOMU_HOME nor COLLIE_HOME resolve to the empty
//     temporary directory instead of ~/.duomu or ~/.collie.
//  2. Existing tests that only set t.Setenv("COLLIE_HOME", ...) override the
//     default cleanly without being shadowed by DUOMU_HOME.
//  3. Tests that set t.Setenv("DUOMU_HOME", ...) take precedence as usual.
//
// Callers must invoke the returned cleanup function before os.Exit.
func Isolate(opts ...Options) func() {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	}
	for _, suffix := range RuntimeDuomuEnvSuffixes {
		if suffix == "UPDATED" && opt.KeepUpdated {
			continue
		}
		_ = os.Unsetenv("DUOMU_" + suffix)
		_ = os.Unsetenv("COLLIE_" + suffix)
	}
	for _, key := range RuntimeExactEnvKeys {
		_ = os.Unsetenv(key)
	}
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, prefix := range RuntimeEnvPrefixes {
			if strings.HasPrefix(key, prefix) {
				_ = os.Unsetenv(key)
				break
			}
		}
	}

	dir, err := os.MkdirTemp("", "duomu-test-home-*")
	if err != nil {
		panic(fmt.Sprintf("create isolated test data dir: %v", err))
	}
	if err := os.Setenv("COLLIE_HOME", dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(fmt.Sprintf("set isolated COLLIE_HOME: %v", err))
	}
	return func() {
		_ = os.RemoveAll(dir)
	}
}

// AssertIsolated fails t if any live runtime environment variable remains set
// in the current test process (and therefore in any child process it spawns).
// Failure messages report only variable names and never print variable values.
func AssertIsolated(t testing.TB) {
	t.Helper()
	for _, suffix := range RuntimeDuomuEnvSuffixes {
		if suffix == "HOME" {
			if _, ok := os.LookupEnv("DUOMU_HOME"); ok {
				t.Errorf("DUOMU_HOME must be unset by testenv.Isolate")
			}
			continue
		}
		for _, key := range []string{"DUOMU_" + suffix, "COLLIE_" + suffix} {
			if _, ok := os.LookupEnv(key); ok {
				t.Errorf("%s must be unset by testenv.Isolate", key)
			}
		}
	}
	for _, key := range RuntimeExactEnvKeys {
		if _, ok := os.LookupEnv(key); ok {
			t.Errorf("%s must be unset by testenv.Isolate", key)
		}
	}
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, prefix := range RuntimeEnvPrefixes {
			if strings.HasPrefix(key, prefix) {
				t.Errorf("%s must be unset by testenv.Isolate", key)
				break
			}
		}
	}
	dir, ok := os.LookupEnv("COLLIE_HOME")
	if !ok || dir == "" {
		t.Fatal("COLLIE_HOME must be set to an isolated temp dir by testenv.Isolate")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("COLLIE_HOME must point to an existing directory (err=%v)", err)
	}
	if !underTempDir(dir) {
		t.Fatalf("COLLIE_HOME must be under the system temp directory")
	}
}

func underTempDir(dir string) bool {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		tmp = filepath.Clean(os.TempDir())
	}
	target, err := filepath.EvalSymlinks(dir)
	if err != nil {
		target = filepath.Clean(dir)
	}
	rel, err := filepath.Rel(tmp, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
