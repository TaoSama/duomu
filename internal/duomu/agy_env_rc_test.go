package duomu

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAgyProxyPrecedenceAllProxyAndNoProxyMerge(t *testing.T) {
	clearProxy := func(t *testing.T) {
		t.Helper()
		for _, k := range append(append([]string{}, agyProxyEnvKeys...),
			"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT") {
			t.Setenv(k, "")
		}
		resetShellProxyCache()
	}

	t.Run("process ALL_PROXY alone routes HTTPS requests and merges alias NO_PROXY", func(t *testing.T) {
		clearProxy(t)
		t.Setenv("ALL_PROXY", "http://127.0.0.1:17891")
		t.Setenv("NO_PROXY", "127.0.0.1,corp.internal")

		// Both agyProxySelector(nil) and agyHTTPProxyEnv + agyProxySelector must honor ALL_PROXY.
		for _, tc := range []struct {
			name     string
			proxyEnv map[string]string
		}{
			{name: "direct nil proxyEnv", proxyEnv: nil},
			{name: "via agyHTTPProxyEnv with alias NO_PROXY", proxyEnv: agyHTTPProxyEnv(t.Context(), t.TempDir(), map[string]string{
				"NO_PROXY": ".alias.local",
			})},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sel := agyProxySelector(tc.proxyEnv)
				reqExt, _ := http.NewRequest(http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models", nil)
				u, err := sel(reqExt)
				if err != nil || u == nil || u.String() != "http://127.0.0.1:17891" {
					t.Fatalf("external request proxy = %v, err=%v; want http://127.0.0.1:17891", u, err)
				}
				// Original process NO_PROXY entry must never be dropped when alias sets NO_PROXY.
				reqCorp, _ := http.NewRequest(http.MethodGet, "https://corp.internal/health", nil)
				uCorp, err := sel(reqCorp)
				if err != nil || uCorp != nil {
					t.Fatalf("corp.internal proxy = %v, err=%v; want nil (bypassed by process NO_PROXY)", uCorp, err)
				}
				if tc.proxyEnv != nil {
					reqAlias, _ := http.NewRequest(http.MethodGet, "https://svc.alias.local/api", nil)
					uAlias, err := sel(reqAlias)
					if err != nil || uAlias != nil {
						t.Fatalf("svc.alias.local proxy = %v, err=%v; want nil (bypassed by merged alias NO_PROXY)", uAlias, err)
					}
				}
			})
		}
	})

	t.Run("process explicit proxy wins over alias while backfilling missing keys and union-merging NO_PROXY", func(t *testing.T) {
		clearProxy(t)
		baseEnv := []string{
			"PATH=/usr/bin:/bin",
			"HTTPS_PROXY=http://127.0.0.1:18080",
			"NO_PROXY=127.0.0.1,corp.internal",
		}
		aliasEnv := map[string]string{
			"HTTPS_PROXY": "http://127.0.0.1:19999",
			"https_proxy": "http://127.0.0.1:19999",
			"HTTP_PROXY":  "http://127.0.0.1:19001",
			"NO_PROXY":    "corp.internal,.alias.local",
		}
		got := buildAgyProbeEnv(t.Context(), "linux", t.TempDir(), baseEnv, aliasEnv, nil)
		if v := envLookup(got, "HTTPS_PROXY"); v != "http://127.0.0.1:18080" {
			t.Fatalf("HTTPS_PROXY = %q, want process value http://127.0.0.1:18080", v)
		}
		if v := envLookup(got, "https_proxy"); v != "" {
			t.Fatalf("https_proxy = %q, want empty so lowercase alias does not shadow uppercase process HTTPS_PROXY", v)
		}
		if v := envLookup(got, "HTTP_PROXY"); v != "http://127.0.0.1:19001" {
			t.Fatalf("HTTP_PROXY = %q, want missing key backfilled http://127.0.0.1:19001", v)
		}
		np := envLookup(got, "NO_PROXY")
		if !strings.Contains(np, "127.0.0.1") || !strings.Contains(np, "corp.internal") || !strings.Contains(np, ".alias.local") {
			t.Fatalf("NO_PROXY = %q, want union of process and alias entries", np)
		}
		if strings.Count(strings.ToLower(np), "corp.internal") != 1 {
			t.Fatalf("NO_PROXY = %q, expected deduplicated corp.internal", np)
		}

		// Same precedence in agyHTTPProxyEnv + agyProxySelector.
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:18080")
		t.Setenv("NO_PROXY", "127.0.0.1,corp.internal")
		httpEnv := agyHTTPProxyEnv(t.Context(), t.TempDir(), aliasEnv)
		sel := agyProxySelector(httpEnv)
		reqHTTPS, _ := http.NewRequest(http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models", nil)
		if u, err := sel(reqHTTPS); err != nil || u == nil || u.String() != "http://127.0.0.1:18080" {
			t.Fatalf("HTTPS selector = %v (%v), want process proxy http://127.0.0.1:18080", u, err)
		}
		reqHTTP, _ := http.NewRequest(http.MethodGet, "http://example.org/test", nil)
		if u, err := sel(reqHTTP); err != nil || u == nil || u.String() != "http://127.0.0.1:19001" {
			t.Fatalf("HTTP selector = %v (%v), want backfilled http://127.0.0.1:19001", u, err)
		}
		reqBypass, _ := http.NewRequest(http.MethodGet, "https://corp.internal/x", nil)
		if u, err := sel(reqBypass); err != nil || u != nil {
			t.Fatalf("corp.internal selector = %v (%v), want nil", u, err)
		}
		reqBypassAlias, _ := http.NewRequest(http.MethodGet, "https://foo.alias.local/x", nil)
		if u, err := sel(reqBypassAlias); err != nil || u != nil {
			t.Fatalf("foo.alias.local selector = %v (%v), want nil", u, err)
		}
	})
}

func TestReadShellProxyProfileUseProxyAndCleanup(t *testing.T) {
	for _, k := range agyProxyEnvKeys {
		t.Setenv(k, "")
	}

	t.Run("reads proxy from login profile (.zprofile / .bash_profile / .profile)", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			file string
		}{
			{name: "zprofile", file: ".zprofile"},
			{name: "bash_profile", file: ".bash_profile"},
			{name: "profile", file: ".profile"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				resetShellProxyCache()
				home := t.TempDir()
				content := "export https_proxy=http://127.0.0.1:17892\nexport NO_PROXY=127.0.0.1,localhost\n"
				if err := os.WriteFile(filepath.Join(home, tc.file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				got := readShellProxyEnv(t.Context(), home)
				if got["https_proxy"] != "http://127.0.0.1:17892" || got["NO_PROXY"] != "127.0.0.1,localhost" {
					t.Fatalf("readShellProxyEnv(%s) = %v, want https_proxy+NO_PROXY", tc.file, got)
				}
			})
		}
	})

	t.Run("extracts proxy from use_proxy function without executing side effects", func(t *testing.T) {
		resetShellProxyCache()
		home := t.TempDir()
		marker := filepath.Join(home, "side-effect-ran")
		rc := "use_proxy() {\n" +
			"  touch " + shellQuote(marker) + "\n" +
			"  local port=\"${1:-17893}\"\n" +
			"  export http_proxy=\"http://127.0.0.1:${port}\"\n" +
			"  export https_proxy=\"$http_proxy\"\n" +
			"  export NO_PROXY=\"127.0.0.1,localhost\"\n" +
			"}\n"
		for _, f := range []string{".bashrc", ".zshrc"} {
			if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := readShellProxyEnv(t.Context(), home)
		if got["http_proxy"] != "http://127.0.0.1:17893" ||
			got["https_proxy"] != "http://127.0.0.1:17893" ||
			got["NO_PROXY"] != "127.0.0.1,localhost" {
			t.Fatalf("readShellProxyEnv(use_proxy) = %v, want extracted proxy vars", got)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("use_proxy() side effect executed unexpectedly (marker exists: %v)", err)
		}
	})

	t.Run("kills redirected background child spawned by rc on normal return", func(t *testing.T) {
		resetShellProxyCache()
		home := t.TempDir()
		pidFile := filepath.Join(home, "bg.pid")
		rc := "(sleep 30 >/dev/null 2>&1 </dev/null & echo $! > " + shellQuote(pidFile) + ")\n" +
			"export https_proxy=http://127.0.0.1:17894\n"
		for _, f := range []string{".bashrc", ".zshrc"} {
			if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := readShellProxyEnv(t.Context(), home)
		if got["https_proxy"] != "http://127.0.0.1:17894" {
			t.Fatalf("readShellProxyEnv = %v, want https_proxy", got)
		}
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("expected bg.pid written by rc: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 {
			t.Fatalf("invalid bg pid %q: %v", string(raw), err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); err != nil {
				return // process is dead, cleanup succeeded
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatalf("background child pid %d leaked and is still alive after readShellProxyEnv returned", pid)
	})
}

func TestAgyBackgroundPathsInheritShellProxyAndHeadlessKeyring(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "agy")
	oldBin, hadBin := binCache.Swap("agy", bin)
	t.Cleanup(func() {
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
		resetShellProxyCache()
	})

	for _, k := range append(append([]string{}, agyProxyEnvKeys...),
		"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT") {
		t.Setenv(k, "")
	}

	home := t.TempDir()
	rc := "export https_proxy=http://127.0.0.1:17895\nexport NO_PROXY=127.0.0.1,localhost\n"
	for _, f := range []string{".bashrc", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	assertEnv := func(t *testing.T, path string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		if !strings.Contains(got, "https_proxy=http://127.0.0.1:17895\n") ||
			!strings.Contains(got, "NO_PROXY=127.0.0.1,localhost\n") {
			t.Fatalf("missing inherited shell proxy in env:\n%s", got)
		}
		if runtime.GOOS == "linux" && !strings.Contains(got, "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 0\n") {
			t.Fatalf("missing headless SSH_CONNECTION in env:\n%s", got)
		}
	}

	t.Run("aside runAside inherits shell proxy", func(t *testing.T) {
		resetShellProxyCache()
		envDump := filepath.Join(home, "aside-env.txt")
		script := "#!/bin/sh\n" +
			"cat >/dev/null\n" +
			"printf 'SSH_CONNECTION=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\n' \"$SSH_CONNECTION\" \"$https_proxy\" \"$NO_PROXY\" > " + shellQuote(envDump) + "\n" +
			"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"ok\"}}'\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		s := &Server{home: home}
		reply, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "hi"})
		if err != nil || reply != "ok" {
			t.Fatalf("runAside = %q, %v", reply, err)
		}
		assertEnv(t, envDump)
	})

	t.Run("aside_stream runAsideStream inherits shell proxy", func(t *testing.T) {
		resetShellProxyCache()
		envDump := filepath.Join(home, "aside-stream-env.txt")
		script := "#!/bin/sh\n" +
			"cat >/dev/null\n" +
			"printf 'SSH_CONNECTION=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\n' \"$SSH_CONNECTION\" \"$https_proxy\" \"$NO_PROXY\" > " + shellQuote(envDump) + "\n" +
			"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"stream-ok\"}}'\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		s := &Server{home: home}
		reply, err := s.runAsideStream(t.Context(), asideRun{Kind: "agy", Prompt: "hi"}, nil)
		if err != nil || reply != "stream-ok" {
			t.Fatalf("runAsideStream = %q, %v", reply, err)
		}
		assertEnv(t, envDump)
	})

	t.Run("external_headless headlessCommand inherits shell proxy", func(t *testing.T) {
		resetShellProxyCache()
		s := &Server{home: home}
		cmd, err := s.headlessCommand(t.Context(), headlessReq{
			kind:    "agy",
			bin:     bin,
			cwd:     home,
			session: "sess-1",
			text:    "hello",
		})
		if err != nil {
			t.Fatalf("headlessCommand failed: %v", err)
		}
		if v := envLookup(cmd.Env, "https_proxy"); v != "http://127.0.0.1:17895" {
			t.Fatalf("headlessCommand https_proxy = %q, want http://127.0.0.1:17895", v)
		}
		if v := envLookup(cmd.Env, "NO_PROXY"); v != "127.0.0.1,localhost" {
			t.Fatalf("headlessCommand NO_PROXY = %q, want 127.0.0.1,localhost", v)
		}
		if runtime.GOOS == "linux" && envLookup(cmd.Env, "SSH_CONNECTION") != agyHeadlessSSHConnection {
			t.Fatalf("headlessCommand SSH_CONNECTION = %q, want %q", envLookup(cmd.Env, "SSH_CONNECTION"), agyHeadlessSSHConnection)
		}
	})
}
