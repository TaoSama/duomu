package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("COLLIE_TEST_CLI") != "1" {
		for _, suffix := range []string{
			"HOME", "HUB_URL", "CALLER_TOKEN", "LEADER_CAPABILITY", "WORKER_INSTANCE_ID",
			"ADDR", "TOKEN", "URL", "UI", "WB_DOMAIN", "STANDBY", "PRIMARY", "ADVERTISE",
			"HA_TOKEN", "HA_LEASE_URL", "HA_ALLOW_HTTP", "EPHEMERAL", "NO_AUTO_HERDR",
			"NO_SERVICE_MIGRATE", "UPDATED",
			"APNS_RELAY", "APNS_RELAY_TOKEN", "APNS_RELAY_SECRET",
			"APNS_KEY_PATH", "APNS_KEY_PEM", "APNS_KEY_ID", "APNS_TEAM_ID",
			"APNS_BUNDLE_ID", "APNS_ALLOWED_BUNDLE_IDS",
			"EXT_PASS_ENV", "EXT_OOM_SCORE_ADJ", "EXT_MEM_LIMIT_MB",
			"EXTENSION_ID", "EXTENSION_DIR", "EXTENSION_DATA", "LARKX_FAKE",
			"REVIEW_PAIR_CODE", "REVIEW_PAIR_EXPIRES", "REVIEW_PAIR_MAX_DEVICES",
			"MEM_WARN_PCT", "WORKER_RSS_WARN", "MAX_WORKERS_PER_NODE", "MEM_SNAP_THRESHOLD_PCT",
			"METRICS_RETENTION_RAW", "METRICS_RETENTION_1M", "METRICS_RETENTION_10M",
			"UPLOADS_GC_GRACE", "UPLOADS_MAX_BYTES", "UPLOADS_GC_DISABLED",
			"WORKER_IDLE_GC_MINUTES", "GIF_FONT",
		} {
			_ = os.Unsetenv("DUOMU_" + suffix)
			_ = os.Unsetenv("COLLIE_" + suffix)
		}
		for _, key := range []string{
			"ZDOTDIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CLAUDECODE",
			"LARK_PROFILE", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN",
			"OPENAI_BASE_URL", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN",
			"XPC_SERVICE_NAME",
		} {
			_ = os.Unsetenv(key)
		}
		for _, kv := range os.Environ() {
			key, _, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			for _, prefix := range []string{
				"HERDR_", "CLAUDE_CODE_", "ANTIGRAVITY_", "DUOMU_PRESERVED_", "COLLIE_PRESERVED_",
			} {
				if strings.HasPrefix(key, prefix) {
					_ = os.Unsetenv(key)
					break
				}
			}
		}
		dir, err := os.MkdirTemp("", "duomu-main-test-home-*")
		if err != nil {
			panic(fmt.Sprintf("create isolated test data dir: %v", err))
		}
		if err := os.Setenv("COLLIE_HOME", dir); err != nil {
			_ = os.RemoveAll(dir)
			panic(fmt.Sprintf("set isolated COLLIE_HOME: %v", err))
		}
		code := m.Run()
		_ = os.RemoveAll(dir)
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestEmbeddedPublicPagesMatchDocs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		embedded []byte
	}{
		{"privacy", filepath.Join("docs", "privacy", "index.html"), privacyHTML},
		{"support", filepath.Join("docs", "support", "index.html"), supportHTML},
	} {
		disk, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		if len(tc.embedded) == 0 || !bytes.Equal(tc.embedded, disk) {
			t.Fatalf("embedded %s does not match %s", tc.name, tc.path)
		}
	}
}

func TestCLICommandDispatch(t *testing.T) {
	if os.Getenv("COLLIE_TEST_CLI") == "1" {
		os.Args = append(os.Args[:1:1], flag.Args()...)
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
		flag.CommandLine.Usage = func() { flag.Usage() }
		main()
		return
	}

	for _, tc := range []struct {
		name  string
		args  []string
		code  int
		want  string
		hubDB bool
	}{
		{"unknown", []string{"alias"}, 2, `unknown command "alias"`, false},
		{"unknown help", []string{"alias", "--help"}, 2, `unknown command "alias"`, false},
		{"unknown after hub flag", []string{"--addr", "invalid-address", "alias"}, 2, `unknown command "alias"`, false},
		{"long help", []string{"--help"}, 0, "usage: duomu", false},
		{"short help", []string{"-h"}, 0, "usage: duomu", false},
		{"serve help", []string{"serve", "--help"}, 0, "usage: duomu", false},
		{"license", []string{"license"}, 0, "Copyright (c) 2026 lihuanyu0w0\nCopyright (c) 2026 TaoSama", false},
		{"no args reaches hub startup", nil, 1, "listen tcp: address invalid-address", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".collie")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			args := append([]string{"-test.run=^TestCLICommandDispatch$", "--"}, tc.args...)
			cmd := exec.CommandContext(ctx, os.Args[0], args...)
			cmd.Env = []string{
				"COLLIE_TEST_CLI=1",
				"HOME=" + home,
				"COLLIE_HOME=" + dir,
				"COLLIE_ADDR=invalid-address",
			}
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run collie %v: %v", tc.args, err)
				}
				code = exitErr.ExitCode()
			}
			if code != tc.code || !strings.Contains(string(out), tc.want) {
				t.Errorf("collie %v exited %d, want %d and %q in output:\n%s", tc.args, code, tc.code, tc.want, out)
			}
			if tc.hubDB {
				if _, err := os.Stat(filepath.Join(dir, "herd.db")); err != nil {
					t.Errorf("hub database must exist before the listen failure: %v", err)
				}
			} else if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("hub data directory must be absent: stat %s: %v", dir, err)
			}
		})
	}
}
