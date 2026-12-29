package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/testenv"
)

func TestMain(m *testing.M) {
	if os.Getenv("COLLIE_TEST_CLI") != "1" {
		cleanup := testenv.Isolate()
		code := m.Run()
		cleanup()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func TestTestEnvIsolated(t *testing.T) {
	testenv.AssertIsolated(t)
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
