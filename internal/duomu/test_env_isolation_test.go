package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/TaoSama/duomu/internal/testenv"
)

func TestTestMainIsolatesRuntimeEnv(t *testing.T) {
	testenv.AssertIsolated(t)
	dir := collieDir()
	if !ephemeralHome(dir) {
		t.Fatalf("default collieDir() is not an ephemeral temp dir")
	}
	if _, _, err := cliTarget(); err == nil {
		t.Fatalf("cliTarget() unexpectedly succeeded in isolated default dir")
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
