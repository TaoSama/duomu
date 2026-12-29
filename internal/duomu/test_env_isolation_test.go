package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// testRuntimeEnvSuffixes lists every DUOMU_<suffix> and legacy COLLIE_<suffix>
// runtime variable read by non-test code in internal/duomu. TestMain clears
// all of them before running unit tests so tests cannot target a live Hub,
// node, push relay, or production data directory inherited from the caller.
var testRuntimeEnvSuffixes = []string{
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

// testRuntimeExactEnvKeys lists non-DUOMU/COLLIE host variables read by
// non-test code that could redirect CLI/probe/alias/credential lookups to live
// machine state.
var testRuntimeExactEnvKeys = []string{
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

var testRuntimeEnvPrefixes = []string{
	"HERDR_",
	"CLAUDE_CODE_",
	"ANTIGRAVITY_",
	"DUOMU_PRESERVED_",
	"COLLIE_PRESERVED_",
}

// isolateTestEnv strips live Duomu/Herdr/agent runtime variables and points
// the default data directory at a fresh temporary directory via COLLIE_HOME.
// DUOMU_HOME is left unset so existing tests that only call
// t.Setenv("COLLIE_HOME", ...) override the default cleanly while tests that
// set neither resolve to the isolated temporary directory instead of ~/.duomu.
func isolateTestEnv() func() {
	keepUpdated := os.Getenv("COLLIE_REAP_HELPER") != ""
	for _, suffix := range testRuntimeEnvSuffixes {
		if suffix == "UPDATED" && keepUpdated {
			continue
		}
		unsetDuomuEnv(suffix)
	}
	for _, key := range testRuntimeExactEnvKeys {
		_ = os.Unsetenv(key)
	}
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		for _, prefix := range testRuntimeEnvPrefixes {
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

func TestTestMainIsolatesRuntimeEnv(t *testing.T) {
	for _, key := range []string{
		"DUOMU_HOME",
		"DUOMU_HUB_URL",
		"COLLIE_HUB_URL",
		"DUOMU_CALLER_TOKEN",
		"COLLIE_CALLER_TOKEN",
		"DUOMU_LEADER_CAPABILITY",
		"COLLIE_LEADER_CAPABILITY",
		"DUOMU_WORKER_INSTANCE_ID",
		"COLLIE_WORKER_INSTANCE_ID",
		"HERDR_PANE_ID",
		"HERDR_SOCKET_PATH",
		"ZDOTDIR",
		"CODEX_HOME",
		"CLAUDE_CONFIG_DIR",
	} {
		if v, ok := os.LookupEnv(key); ok {
			t.Errorf("%s should be unset by TestMain, got %q", key, v)
		}
	}
	dir := collieDir()
	if !ephemeralHome(dir) {
		t.Fatalf("default collieDir() = %q is not an ephemeral temp dir", dir)
	}
	if _, _, err := cliTarget(); err == nil {
		t.Fatalf("cliTarget() unexpectedly succeeded in isolated default dir %q", dir)
	}
}

func TestTestMainIsolationBlocksLeakSubprocess(t *testing.T) {
	var hits atomic.Int32
	sentinel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer sentinel.Close()

	sentinelHome := t.TempDir()
	for name, val := range map[string]string{"addr": sentinel.URL, "token": "sentinel-master-token"} {
		if err := os.WriteFile(filepath.Join(sentinelHome, name), []byte(val), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fallbackHome := t.TempDir()

	cases := []struct {
		name string
		env  []string
	}{
		{
			name: "worker caller env",
			env: []string{
				"DUOMU_HUB_URL=" + sentinel.URL,
				"DUOMU_CALLER_TOKEN=sentinel-caller-token",
				"COLLIE_HUB_URL=" + sentinel.URL,
				"COLLIE_CALLER_TOKEN=sentinel-caller-token",
				"DUOMU_LEADER_CAPABILITY=run1.sentinel",
				"COLLIE_LEADER_CAPABILITY=run1.sentinel",
				"DUOMU_WORKER_INSTANCE_ID=sentinel-instance",
				"COLLIE_WORKER_INSTANCE_ID=sentinel-instance",
				"DUOMU_HOME=" + sentinelHome,
				"COLLIE_HOME=" + fallbackHome,
				"HERDR_PANE_ID=w-sentinel:p-1",
				"HERDR_SOCKET_PATH=" + filepath.Join(fallbackHome, "missing.sock"),
				"ZDOTDIR=" + fallbackHome,
				"CODEX_HOME=" + fallbackHome,
				"CLAUDE_CONFIG_DIR=" + fallbackHome,
			},
		},
		{
			name: "duomu home only",
			env: []string{
				"DUOMU_HOME=" + sentinelHome,
				"COLLIE_HOME=" + fallbackHome,
				"HERDR_PANE_ID=w-sentinel:p-1",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			cmd := exec.CommandContext(t.Context(), os.Args[0],
				"-test.run=^(TestCLIMessageBody|TestCLIReportRetriesLocalProxyFailure|TestLarkPersonalToneActionsAndPermissions|TestCLICommandFamilyViaFakeHub)$")
			cmd.Env = append(os.Environ(), tc.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("isolated subprocess failed: %v\n%s", err, out)
			}
			if got := hits.Load(); got != 0 {
				t.Fatalf("sentinel hub received %d leaked request(s), want 0", got)
			}
		})
	}
}
