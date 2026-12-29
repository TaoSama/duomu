package duomu

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLaunchHerdrServerHeadlessKeyringEnv(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("headless Linux keyring check is Linux-only")
	}
	for _, tc := range []struct {
		name     string
		display  string
		dbus     string
		sshConn  string
		wantHint string
	}{
		{
			name:     "headless systemd injects SSH_CONNECTION",
			display:  "",
			dbus:     "unix:path=/run/user/1000/bus",
			sshConn:  "",
			wantHint: agyHeadlessSSHConnection,
		},
		{
			name:     "desktop linux with display and dbus leaves SSH_CONNECTION empty",
			display:  ":0",
			dbus:     "unix:path=/run/user/1000/bus",
			sshConn:  "",
			wantHint: "",
		},
		{
			name:     "desktop linux with display and no dbus leaves SSH_CONNECTION empty",
			display:  ":0",
			dbus:     "",
			sshConn:  "",
			wantHint: "",
		},
		{
			name:     "existing SSH_CONNECTION preserved",
			display:  "",
			dbus:     "",
			sshConn:  "192.0.2.1 55555 192.0.2.2 22",
			wantHint: "192.0.2.1 55555 192.0.2.2 22",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			t.Setenv("DISPLAY", tc.display)
			t.Setenv("WAYLAND_DISPLAY", "")
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", tc.dbus)
			t.Setenv("SSH_CONNECTION", tc.sshConn)
			t.Setenv("SSH_CLIENT", "")
			bin := writeHerdrTestCommand(t, dir, "herdr", "printf '%s' \"$SSH_CONNECTION\" > herdr.ssh\n: > herdr.done\n")
			if !launchHerdrServer(bin, dir) {
				t.Fatal("herdr server did not start")
			}
			waitUntil(t, 5*time.Second, func() bool {
				// The shell creates herdr.ssh before it writes to it.
				_, err := os.Stat(filepath.Join(dir, "herdr.done"))
				return err == nil
			})
			got, err := os.ReadFile(filepath.Join(dir, "herdr.ssh"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.wantHint {
				t.Fatalf("herdr SSH_CONNECTION = %q, want %q", string(got), tc.wantHint)
			}
		})
	}
}

func TestLinuxInstallerProxyDropInAndHerdrSSH(t *testing.T) {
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
			k, v, ok := strings.Cut(kv, "=")
			if ok {
				env = setEnvKV(env, k, v)
			}
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install node failed: %v\n%s", err, out)
		}
	}

	t.Run("writes proxy credentials to 0600 EnvironmentFile instead of Environment=", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		runInstall(t, home, bin, config, binary, []string{
			"HTTP_PROXY=http://user:topsecret@127.0.0.1:7890",
			"HTTPS_PROXY=http://user:topsecret@127.0.0.1:7890",
			"NO_PROXY=127.0.0.1,localhost,.example.test",
			"http_proxy=http://user:topsecret@127.0.0.1:7890",
			"https_proxy=http://user:topsecret@127.0.0.1:7890",
			"no_proxy=127.0.0.1,localhost",
		})
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		dropIn := filepath.Join(dropDir, "10-proxy.conf")
		envFile := filepath.Join(dropDir, "10-proxy.env")

		for _, p := range []string{dropIn, envFile} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("expected %s: %v", filepath.Base(p), err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %o, want 0600", filepath.Base(p), info.Mode().Perm())
			}
		}
		confRaw, err := os.ReadFile(dropIn)
		if err != nil {
			t.Fatal(err)
		}
		confText := string(confRaw)
		if strings.Contains(confText, "Environment=") || strings.Contains(confText, "topsecret") {
			t.Fatalf("10-proxy.conf must use EnvironmentFile and never expose credentials via Environment=:\n%s", confText)
		}
		if !strings.Contains(confText, "EnvironmentFile=-"+envFile) {
			t.Fatalf("10-proxy.conf missing EnvironmentFile reference to %s:\n%s", envFile, confText)
		}

		envRaw, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		envText := string(envRaw)
		for _, want := range []string{
			`HTTP_PROXY="http://user:topsecret@127.0.0.1:7890"`,
			`HTTPS_PROXY="http://user:topsecret@127.0.0.1:7890"`,
			`NO_PROXY="127.0.0.1,localhost,.example.test"`,
			`http_proxy="http://user:topsecret@127.0.0.1:7890"`,
			`https_proxy="http://user:topsecret@127.0.0.1:7890"`,
			`no_proxy="127.0.0.1,localhost"`,
		} {
			if !strings.Contains(envText, want) {
				t.Fatalf("10-proxy.env missing %q:\n%s", want, envText)
			}
		}

		// Re-installing with different proxy env must NOT overwrite existing 10-proxy.conf / 10-proxy.env.
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:9999",
		})
		afterEnv, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterEnv) != envText {
			t.Fatalf("re-install overwrote existing 10-proxy.env:\nbefore:\n%s\nafter:\n%s", envText, afterEnv)
		}
	})

	t.Run("refuses to traverse dangling symlinks in drop-in dir", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(home, "victim-outside-dropin")
		if err := os.Symlink(victim, filepath.Join(dropDir, "10-proxy.conf")); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Lstat(victim); !os.IsNotExist(err) {
			t.Fatalf("dangling symlink target was created/written: %v", err)
		}
	})

	t.Run("recognizes existing EnvironmentFile proxy drop-in without duplicating", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		extEnv := filepath.Join(home, "custom-proxy.env")
		if err := os.WriteFile(extEnv, []byte("HTTPS_PROXY=http://127.0.0.1:12345\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		custom := "[Service]\nEnvironmentFile=" + extEnv + "\n"
		if err := os.WriteFile(filepath.Join(dropDir, "custom.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Lstat(filepath.Join(dropDir, "10-proxy.conf")); !os.IsNotExist(err) {
			t.Fatalf("expected 10-proxy.conf not to be created alongside EnvironmentFile drop-in, err=%v", err)
		}
	})

	t.Run("preserves 0600 permissions when migrating legacy collie drop-in", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		oldDropDir := filepath.Join(config, "systemd", "user", "collie-node.service.d")
		if err := os.MkdirAll(oldDropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldConf := filepath.Join(oldDropDir, "secret-proxy.conf")
		if err := os.WriteFile(oldConf, []byte("[Service]\nEnvironment=\"HTTPS_PROXY=http://127.0.0.1:8118\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, nil)
		migrated := filepath.Join(config, "systemd", "user", "duomu-node.service.d", "secret-proxy.conf")
		info, err := os.Stat(migrated)
		if err != nil {
			t.Fatalf("expected migrated drop-in: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("migrated drop-in mode = %o, want 0600 (must not degrade to 0644)", info.Mode().Perm())
		}
	})

	t.Run("cold-starting herdr via nohup injects headless SSH_CONNECTION on headless linux", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		sshLog := filepath.Join(home, "herdr-cold.ssh")
		writeHerdrTestCommand(t, bin, "herdr", `
case "$1" in
  status)
    if [ -f `+shellQuote(sshLog)+` ]; then
      printf 'status: running\n'
    else
      exit 1
    fi
    ;;
  server)
    printf '%s' "$SSH_CONNECTION" > `+shellQuote(sshLog)+`
    ;;
  integration)
    exit 0
    ;;
esac
`)
		runInstall(t, home, bin, config, binary, []string{
			"DUOMU_NO_HERDR=",
			"DUOMU_NO_INTEGRATION=1",
			"DISPLAY=",
			"WAYLAND_DISPLAY=",
			"SSH_CONNECTION=",
			"SSH_CLIENT=",
		})
		got, err := os.ReadFile(sshLog)
		if err != nil {
			t.Fatalf("expected herdr server to record SSH_CONNECTION: %v", err)
		}
		if string(got) != agyHeadlessSSHConnection {
			t.Fatalf("nohup herdr SSH_CONNECTION = %q, want %q", string(got), agyHeadlessSSHConnection)
		}
	})

	t.Run("recognizes multi-line Environment= continuation without duplicating", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		custom := "[Service]\nEnvironment=\\\n  \"HTTPS_PROXY=http://127.0.0.1:12345\"\n"
		if err := os.WriteFile(filepath.Join(dropDir, "multiline.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Lstat(filepath.Join(dropDir, "10-proxy.conf")); !os.IsNotExist(err) {
			t.Fatalf("expected 10-proxy.conf not to be created alongside multi-line Environment= drop-in, err=%v", err)
		}
	})

	t.Run("skips 10-proxy.conf when no proxy env is set", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		runInstall(t, home, bin, config, binary, nil)
		dropIn := filepath.Join(config, "systemd", "user", "duomu-node.service.d", "10-proxy.conf")
		if _, err := os.Lstat(dropIn); !os.IsNotExist(err) {
			t.Fatalf("expected no 10-proxy.conf when proxy env is absent, stat err=%v", err)
		}
	})
}
