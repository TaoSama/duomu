package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAgyR2ErrorRedactionAsideStreamAndExternalHeadless(t *testing.T) {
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
	rc := "export https_proxy=http://proxyuser:r2secretpass@127.0.0.1:17896\n"
	for _, f := range []string{".bashrc", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\n" +
		"cat >/dev/null\n" +
		"echo \"proxyconnect tcp: dial tcp $https_proxy: connection refused (Bearer r2tokensecret999)\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	assertNoLeak := func(t *testing.T, label, text string) {
		t.Helper()
		for _, secret := range []string{"r2secretpass", "proxyuser:", "r2tokensecret999"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s leaked %q in: %s", label, secret, text)
			}
		}
	}

	s := &Server{home: home}

	t.Run("runAside redacts proxy credentials from stderr", func(t *testing.T) {
		resetShellProxyCache()
		_, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "hello"})
		if err == nil {
			t.Fatal("expected error from failing fake agy")
		}
		assertNoLeak(t, "runAside", err.Error())
	})

	t.Run("nodeAsideStream SSE error redacts proxy credentials", func(t *testing.T) {
		resetShellProxyCache()
		body, _ := json.Marshal(asideRun{Kind: "agy", Prompt: "hello"})
		rec := httptest.NewRecorder()
		s.nodeAsideStream(rec, httptest.NewRequest(http.MethodPost, nodeAsideStreamPath, bytes.NewReader(body)))
		got := rec.Body.String()
		if !strings.Contains(got, "event: error") {
			t.Fatalf("expected SSE error event, got:\n%s", got)
		}
		assertNoLeak(t, "nodeAsideStream", got)
	})

	t.Run("external headless runHeadlessTurn redacts proxy credentials", func(t *testing.T) {
		resetShellProxyCache()
		err := s.runHeadlessTurn(t.Context(), headlessReq{
			kind:    "agy",
			bin:     bin,
			cwd:     home,
			session: "sess-r2",
			text:    "hello",
		})
		if err == nil {
			t.Fatal("expected error from failing fake agy")
		}
		assertNoLeak(t, "runHeadlessTurn", err.Error())
	})
}

func TestAgyR2StaticProfileParsingZeroExecutionAndNoProxyMerge(t *testing.T) {
	for _, k := range append(append([]string{}, agyProxyEnvKeys...),
		"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT") {
		t.Setenv(k, "")
	}

	t.Run("parses login profiles and rc statically with zero side-effect execution", func(t *testing.T) {
		for _, file := range []string{".zprofile", ".bash_profile", ".profile", ".zshrc", ".bashrc"} {
			t.Run(file, func(t *testing.T) {
				resetShellProxyCache()
				home := t.TempDir()
				marker := filepath.Join(home, "top-level-ran")
				content := "touch " + shellQuote(marker) + "\n" +
					"disable_proxy() {\n  unset https_proxy\n}\n" +
					"alt_proxy() {\n  export https_proxy=http://127.0.0.1:19999\n}\n" +
					"PROXY_PORT=17897\n" +
					"export https_proxy=\"http://127.0.0.1:${PROXY_PORT}\"\n" +
					"export NO_PROXY=\"127.0.0.1,corp.test\"\n"
				if err := os.WriteFile(filepath.Join(home, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				got := readShellProxyEnv(t.Context(), home)
				if got["https_proxy"] != "http://127.0.0.1:17897" || got["NO_PROXY"] != "127.0.0.1,corp.test" {
					t.Fatalf("readShellProxyEnv(%s) = %v, want https_proxy+NO_PROXY", file, got)
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatalf("%s top-level code executed unexpectedly (marker exists: %v)", file, err)
				}
			})
		}
	})

	t.Run("merges profile NO_PROXY even when process already sets HTTPS_PROXY", func(t *testing.T) {
		resetShellProxyCache()
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".zprofile"), []byte("export NO_PROXY=127.0.0.1,profile.internal\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		baseEnv := []string{
			"PATH=/usr/bin:/bin",
			"HTTPS_PROXY=http://127.0.0.1:18080",
		}
		got := buildAgyProbeEnv(t.Context(), "linux", home, baseEnv, nil, nil)
		if v := envLookup(got, "HTTPS_PROXY"); v != "http://127.0.0.1:18080" {
			t.Fatalf("HTTPS_PROXY = %q, want process proxy http://127.0.0.1:18080", v)
		}
		if np := envLookup(got, "NO_PROXY"); !strings.Contains(np, "profile.internal") {
			t.Fatalf("buildAgyProbeEnv dropped profile NO_PROXY when process had HTTPS_PROXY: got NO_PROXY=%q", np)
		}

		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:18080")
		t.Setenv("NO_PROXY", "")
		httpEnv := agyHTTPProxyEnv(t.Context(), home, nil)
		sel := agyProxySelector(httpEnv)
		reqBypass, _ := http.NewRequest(http.MethodGet, "https://profile.internal/ping", nil)
		if u, err := sel(reqBypass); err != nil || u != nil {
			t.Fatalf("profile.internal selector = %v (%v), want nil (bypassed by profile NO_PROXY)", u, err)
		}
		reqExt, _ := http.NewRequest(http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/models", nil)
		if u, err := sel(reqExt); err != nil || u == nil || u.String() != "http://127.0.0.1:18080" {
			t.Fatalf("external selector = %v (%v), want http://127.0.0.1:18080", u, err)
		}
	})

	t.Run("aliases runShell kills redirected background child on normal return", func(t *testing.T) {
		home := t.TempDir()
		pidFile := filepath.Join(home, "alias-bg.pid")
		rc := "(sleep 30 >/dev/null 2>&1 </dev/null & echo $! > " + shellQuote(pidFile) + ")\n"
		for _, f := range []string{".bashrc", ".zshrc"} {
			if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("ZDOTDIR", home)
		_, _ = discoverAliases(t.Context(), home)
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("expected alias-bg.pid written by rc: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 {
			t.Fatalf("invalid bg pid %q: %v", string(raw), err)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); err != nil {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatalf("aliases.go runShell leaked background child pid %d after normal return", pid)
	})
}

func TestAgyR2AsideDynamicAliasDoesNotOverrideProcessProxy(t *testing.T) {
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

	for _, k := range agyProxyEnvKeys {
		t.Setenv(k, "")
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:18081")
	t.Setenv("NO_PROXY", "127.0.0.1,proc.internal")

	home := t.TempDir()
	rc := "export DYN_PROXY=http://127.0.0.1:19999\nexport DYN_NP=.alias.local\nexport DYN_TAG=ok\n"
	for _, f := range []string{".bashrc", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)

	envDump := filepath.Join(home, "aside-dyn-env.txt")
	script := "#!/bin/sh\n" +
		"cat >/dev/null\n" +
		"printf 'HTTPS_PROXY=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\nCUSTOM_TAG=%s\\n' \"$HTTPS_PROXY\" \"$https_proxy\" \"$NO_PROXY\" \"$CUSTOM_TAG\" > " + shellQuote(envDump) + "\n" +
		"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"ok\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	al, ok := parseLauncher("agydyn", `https_proxy=$DYN_PROXY NO_PROXY=$DYN_NP CUSTOM_TAG=$DYN_TAG agy`)
	if !ok {
		t.Fatal("parseLauncher failed")
	}
	s := &Server{home: home}
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)

	reply, err := s.runAside(t.Context(), asideRun{Kind: "agy", Alias: "agydyn", Prompt: "hello"})
	if err != nil || reply != "ok" {
		t.Fatalf("runAside = %q, %v", reply, err)
	}
	raw, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "HTTPS_PROXY=http://127.0.0.1:18081\n") {
		t.Fatalf("process HTTPS_PROXY lost:\n%s", got)
	}
	if strings.Contains(got, "19999") {
		t.Fatalf("dynamic alias proxy overrode process proxy:\n%s", got)
	}
	if !strings.Contains(got, "proc.internal") || !strings.Contains(got, ".alias.local") {
		t.Fatalf("expected merged NO_PROXY (proc.internal + .alias.local):\n%s", got)
	}
}

func TestLinuxInstallerR2AuthMigrationAndSpacedEnvironmentFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux-only")
	}

	setupInstall := func(t *testing.T) (home, bin, config, binary string) {
		t.Helper()
		home = t.TempDir()
		bin = filepath.Join(home, "bin")
		config = filepath.Join(home, "config")
		for _, dir := range []string{bin, filepath.Join(home, ".duomu")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, ".duomu", "node.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		binary = writeHerdrTestCommand(t, home, "duomu-build", "printf 'duomu test\\n'\n")
		writeHerdrTestCommand(t, bin, "herdr", "printf 'status: running\\n'\n")
		writeHerdrTestCommand(t, bin, "loginctl", "printf 'Linger=yes\\n'\n")
		writeHerdrTestCommand(t, bin, "systemctl", "exit 0\n")
		return home, bin, config, binary
	}

	runInstall := func(t *testing.T, home, bin, config, binary string, extraEnv []string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "../../docs/install.sh", "node")
		env := []string{
			"HOME=" + home,
			"PATH=" + bin + ":/usr/bin:/bin",
			"TMPDIR=" + home,
			"XDG_CONFIG_HOME=" + config,
			"DUOMU_BINARY=" + binary,
			"DUOMU_BIN_DIR=" + bin,
			"DUOMU_NO_HERDR=1",
			"DUOMU_NO_OPEN=1",
			"DUOMU_DRY_SERVICE=",
		}
		for _, kv := range extraEnv {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env = setEnvKV(env, k, v)
			}
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install node failed: %v\n%s", err, out)
		}
	}

	t.Run("migrates legacy 0600 authenticated proxy Environment= to 0600 EnvironmentFile=", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		oldDropDir := filepath.Join(config, "systemd", "user", "collie-node.service.d")
		if err := os.MkdirAll(oldDropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldConf := "[Service]\nEnvironment=\"HTTPS_PROXY=http://u:r2migsecret@127.0.0.1:8118\"\nEnvironment=\"NO_PROXY=127.0.0.1,localhost\"\n"
		if err := os.WriteFile(filepath.Join(oldDropDir, "10-proxy.conf"), []byte(oldConf), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://u:r2migsecret@127.0.0.1:8118",
		})
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		confPath := filepath.Join(dropDir, "10-proxy.conf")
		envPath := filepath.Join(dropDir, "10-proxy.env")

		for _, p := range []string{confPath, envPath} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("expected %s: %v", filepath.Base(p), err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %o, want 0600", filepath.Base(p), info.Mode().Perm())
			}
		}
		confRaw, err := os.ReadFile(confPath)
		if err != nil {
			t.Fatal(err)
		}
		confText := string(confRaw)
		if strings.Contains(confText, "Environment=") || strings.Contains(confText, "r2migsecret") {
			t.Fatalf("migrated 10-proxy.conf must not keep Environment= credentials:\n%s", confText)
		}
		if !strings.Contains(confText, "EnvironmentFile=-"+envPath) {
			t.Fatalf("migrated 10-proxy.conf missing EnvironmentFile reference:\n%s", confText)
		}
		envRaw, err := os.ReadFile(envPath)
		if err != nil {
			t.Fatal(err)
		}
		envText := string(envRaw)
		if !strings.Contains(envText, `HTTPS_PROXY="http://u:r2migsecret@127.0.0.1:8118"`) ||
			!strings.Contains(envText, `NO_PROXY="127.0.0.1,localhost"`) {
			t.Fatalf("migrated 10-proxy.env missing expected entries:\n%s", envText)
		}
	})

	t.Run("recognizes EnvironmentFile with spaces around = without duplicating 10-proxy.conf", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		extEnv := filepath.Join(home, "custom.env")
		if err := os.WriteFile(extEnv, []byte("HTTPS_PROXY=http://127.0.0.1:12345\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		custom := "[Service]\nEnvironmentFile = -" + extEnv + "\n"
		if err := os.WriteFile(filepath.Join(dropDir, "custom.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Lstat(filepath.Join(dropDir, "10-proxy.conf")); !os.IsNotExist(err) {
			t.Fatalf("expected 10-proxy.conf not to be created alongside spaced EnvironmentFile drop-in, err=%v", err)
		}
	})
}
