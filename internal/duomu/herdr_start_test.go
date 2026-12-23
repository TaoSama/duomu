package duomu

import (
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

func TestLaunchHerdrServerOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux-only")
	}
	for _, tc := range []struct {
		name  string
		scope string
	}{
		{name: "scope", scope: "shift 6\nexec \"$@\"\n"},
		{name: "missing systemd-run"},
		{name: "unreachable user bus", scope: "exit 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			bin := writeHerdrTestCommand(t, dir, "herdr", "printf '%s\\n' \"$@\" > herdr.args\n")
			if tc.scope != "" {
				writeHerdrTestCommand(t, dir, "systemd-run", "printf '%s\\n' \"$@\" > scope.args\n"+tc.scope)
			}
			if !launchHerdrServer(bin, dir) {
				t.Fatal("herdr server did not start")
			}
			waitUntil(t, 5*time.Second, func() bool {
				args, err := os.ReadFile(filepath.Join(dir, "herdr.args"))
				return err == nil && string(args) == "server\n"
			})
			if tc.scope != "" {
				want := strings.Join([]string{"--user", "--scope", "--collect", "--quiet",
					"--description=herdr server", "--", bin, "server", ""}, "\n")
				args, err := os.ReadFile(filepath.Join(dir, "scope.args"))
				if err != nil || string(args) != want {
					t.Fatalf("scope invocation = %q, err = %v; want %q", args, err, want)
				}
			}
		})
	}
}

func TestHerdrScopeRetriesOnlyEarlyFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		command   string
		window    time.Duration
		wantRetry bool
	}{
		{name: "early failure", command: "exit 1", window: time.Hour, wantRetry: true},
		{name: "late failure", command: "exit 1", window: -time.Hour},
		{name: "successful exit", command: "exit 0", window: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", tc.command)
			if err := startDetachedHerdrCommand(cmd, t.TempDir()); err != nil {
				t.Fatal(err)
			}
			if got := herdrScopeFailedEarly(cmd, time.Now().Add(tc.window)); got != tc.wantRetry {
				t.Fatalf("retry = %v; want %v", got, tc.wantRetry)
			}
		})
	}
}

func TestLinuxInstallerReloadsKillModeBeforeStoppingNode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux-only")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	config := filepath.Join(home, "config")
	for _, dir := range []string{bin, filepath.Join(home, ".collie")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".collie", "node.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := writeHerdrTestCommand(t, home, "collie-build", "printf 'collie test\\n'\n")
	writeHerdrTestCommand(t, bin, "herdr", "printf 'status: running\\n'\n")
	writeHerdrTestCommand(t, bin, "loginctl", "printf 'Linger=yes\\n'\n")
	writeHerdrTestCommand(t, bin, "systemctl", `
printf '%s\n' "$*" >> "$HOME/systemctl.log"
if [ "$2" = daemon-reload ]; then
	grep -qx 'KillMode=process' "$XDG_CONFIG_HOME/systemd/user/duomu-node.service"
fi
`)

	cmd := exec.Command("/bin/sh", "../../docs/install.sh", "node")
	cmd.Env = append(os.Environ(),
		"HOME="+home, "PATH="+bin+":/usr/bin:/bin", "TMPDIR="+home,
		"XDG_CONFIG_HOME="+config, "COLLIE_BINARY="+binary,
		"COLLIE_BIN_DIR="+bin, "COLLIE_NO_HERDR=1", "COLLIE_NO_OPEN=1", "COLLIE_DRY_SERVICE=",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install node: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(filepath.Join(home, "systemctl.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "--user daemon-reload\n--user stop duomu-node\n") {
		t.Fatalf("installer did not apply KillMode before stopping the old service:\n%s", calls)
	}
}

func TestInstallerNoHerdrSkipsStoppedHerdrAndPreservesUnit(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "custom-bin")
	localBin := filepath.Join(home, ".local", "bin")
	unitDir := filepath.Join(home, "config", "systemd", "user")
	for _, dir := range []string{bin, localBin, unitDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	unitPath := filepath.Join(unitDir, "collie-hub.service")
	wantUnit := "[Unit]\nDescription=Collie hub\n\n[Service]\nExecStart=\"" + filepath.Join(bin, "collie") + "\" \"serve\" \"-addr\" \"127.0.0.1:17789\" \"-socket\" \"/tmp/custom.sock\" \"-url\" \"https://hub.example.test\"\n"
	if err := os.WriteFile(unitPath, []byte(wantUnit), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyBin := writeHerdrTestCommand(t, bin, "collie", "printf 'collie v2026.1208.15\\n'\n")
	legacyContents, err := os.ReadFile(legacyBin)
	if err != nil {
		t.Fatal(err)
	}
	newBin := writeHerdrTestCommand(t, home, "collie-new", "printf 'collie v2026.1208.16\\n'\n")
	wantBin, err := os.ReadFile(newBin)
	if err != nil {
		t.Fatal(err)
	}
	herdrStub := "printf '%s\\n' \"$*\" >> \"$HOME/herdr.log\"\nprintf 'status: stopped\\n'\nexit 1\n"
	writeHerdrTestCommand(t, bin, "herdr", herdrStub)
	writeHerdrTestCommand(t, localBin, "herdr", herdrStub)

	script, err := os.ReadFile("../../docs/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh")
	cmd.Stdin = strings.NewReader(string(script))
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"PATH="+bin+":"+localBin+":/usr/bin:/bin",
		"TMPDIR="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"COLLIE_BIN_DIR="+bin,
		"COLLIE_BINARY="+newBin,
		"COLLIE_NO_HERDR=1",
		"COLLIE_NO_INTEGRATION=1",
		"COLLIE_NO_OPEN=1",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install binary-only: %v\n%s", err, out)
	}
	gotBin, err := os.ReadFile(filepath.Join(bin, "duomu"))
	if err != nil || string(gotBin) != string(wantBin) {
		t.Fatalf("duomu binary not installed: err=%v got=%q want=%q", err, gotBin, wantBin)
	}
	if info, err := os.Lstat(legacyBin); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("existing legacy binary must remain a regular file: info=%v err=%v", info, err)
	}
	if got, err := os.ReadFile(legacyBin); err != nil || string(got) != string(legacyContents) {
		t.Fatalf("existing legacy binary changed: err=%v got=%q", err, got)
	}
	gotUnit, err := os.ReadFile(unitPath)
	if err != nil || string(gotUnit) != wantUnit {
		t.Fatalf("unit changed: err=%v got=%q want=%q", err, gotUnit, wantUnit)
	}
	if calls, err := os.ReadFile(filepath.Join(home, "herdr.log")); err == nil {
		t.Fatalf("COLLIE_NO_HERDR=1 must not invoke stopped herdr, got calls:\n%s", calls)
	}
}

func TestLinuxInstallerMigratesLegacyCollieServiceAndDropIns(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux-only")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	config := filepath.Join(home, "config")
	unitDir := filepath.Join(config, "systemd", "user")
	oldDropIn := filepath.Join(unitDir, "collie-node.service.d")
	for _, dir := range []string{bin, filepath.Join(home, ".collie"), oldDropIn} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".collie", "node.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "collie-node.service"), []byte("[Service]\nExecStart=/old/collie node\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rawProxy := "[Service]\n# comment COLLIE_KEEP=1\nEnvironment=\"HTTPS_PROXY=http://proxy.example:8118\" \"COLLIE_UI=127.0.0.1:17788\"\n"
	wantProxy := "[Service]\n# comment COLLIE_KEEP=1\nEnvironment=\"HTTPS_PROXY=http://proxy.example:8118\" \"DUOMU_UI=127.0.0.1:17788\"\n"
	if err := os.WriteFile(filepath.Join(oldDropIn, "proxy.conf"), []byte(rawProxy), 0o644); err != nil {
		t.Fatal(err)
	}
	binary := writeHerdrTestCommand(t, home, "duomu-build", "printf 'duomu test\\n'\n")
	writeHerdrTestCommand(t, bin, "loginctl", "printf 'Linger=yes\\n'\n")
	writeHerdrTestCommand(t, bin, "systemctl", `
printf '%s\n' "$*" >> "$HOME/systemctl.log"
if [ "$2" = show ] && [ "$3" = collie-node ]; then
	grep -qx 'KillMode=process' "$XDG_CONFIG_HOME/systemd/user/collie-node.service.d/99-duomu-migrate.conf"
	printf 'process\n'
fi
if [ "$2" = disable ] && [ "$3" = --now ] && [ "$4" = collie-node ]; then
	grep -qx 'KillMode=process' "$XDG_CONFIG_HOME/systemd/user/collie-node.service.d/99-duomu-migrate.conf"
fi
`)

	cmd := exec.Command("/bin/sh", "../../docs/install.sh", "node")
	cmd.Env = append(os.Environ(),
		"HOME="+home, "PATH="+bin+":/usr/bin:/bin", "TMPDIR="+home,
		"XDG_CONFIG_HOME="+config, "DUOMU_BINARY="+binary,
		"DUOMU_BIN_DIR="+bin, "DUOMU_NO_HERDR=1", "DUOMU_NO_OPEN=1", "DUOMU_DRY_SERVICE=",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install node: %v\n%s", err, out)
	}
	calls, err := os.ReadFile(filepath.Join(home, "systemctl.log"))
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(calls)
	if !strings.Contains(logStr, "--user daemon-reload\n--user show collie-node -p KillMode --value\n--user disable --now collie-node\n") {
		t.Fatalf("installer did not verify KillMode before disabling legacy collie-node:\n%s", logStr)
	}
	if !strings.Contains(logStr, "--user enable --now duomu-node\n") {
		t.Fatalf("installer did not enable duomu-node:\n%s", logStr)
	}
	gotProxy, err := os.ReadFile(filepath.Join(unitDir, "duomu-node.service.d", "proxy.conf"))
	if err != nil || string(gotProxy) != wantProxy {
		t.Fatalf("proxy.conf not copied to duomu-node.service.d: err=%v got=%q", err, gotProxy)
	}
	if _, err := os.Stat(filepath.Join(oldDropIn, "99-duomu-migrate.conf")); !os.IsNotExist(err) {
		t.Fatalf("temporary 99-duomu-migrate.conf was not cleaned up: err=%v", err)
	}
}

func TestLinuxInstallerNohupMigratesLegacyDataDirAndStopsOldPid(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("nohup fallback test runs on Linux")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	oldDir := filepath.Join(home, ".collie")
	for _, dir := range []string{bin, oldDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(oldDir, "herd.db"), []byte("existing-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Start a dummy legacy daemon recorded in ~/.collie/hub.pid.
	oldProc := exec.Command("sleep", "30")
	if err := oldProc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = oldProc.Process.Kill()
		_ = oldProc.Wait()
	})
	if err := os.WriteFile(filepath.Join(oldDir, "hub.pid"), []byte(strconv.Itoa(oldProc.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Stub systemctl fails show-environment to enter the nohup fallback branch.
	writeHerdrTestCommand(t, bin, "systemctl", "exit 1\n")
	binary := writeHerdrTestCommand(t, home, "duomu-build", `
if [ "$1" = version ]; then
	printf 'duomu test\n'
	exit 0
fi
exec sleep 30
`)

	cmd := exec.Command("/bin/sh", "../../docs/install.sh", "hub")
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + bin + ":/usr/bin:/bin",
		"TMPDIR=" + home,
		"DUOMU_BINARY=" + binary,
		"DUOMU_BIN_DIR=" + bin,
		"DUOMU_NO_HERDR=1",
		"DUOMU_NO_OPEN=1",
		"DUOMU_DRY_SERVICE=",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install hub (nohup): %v\n%s", err, out)
	}

	newPIDBytes, err := os.ReadFile(filepath.Join(home, ".duomu", "hub.pid"))
	if err != nil {
		t.Fatalf("read new pid file: %v", err)
	}
	newPID, err := strconv.Atoi(strings.TrimSpace(string(newPIDBytes)))
	if err != nil || newPID <= 0 {
		t.Fatalf("invalid new pid %q: %v", string(newPIDBytes), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(newPID, syscall.SIGKILL) })

	// Old process must have been stopped.
	_ = oldProc.Wait()
	if err := syscall.Kill(oldProc.Process.Pid, 0); err == nil {
		t.Fatalf("legacy pid %d from ~/.collie/hub.pid was not stopped", oldProc.Process.Pid)
	}
	// Existing data must move to ~/.duomu with the legacy paths absent.
	gotDB, err := os.ReadFile(filepath.Join(home, ".duomu", "herd.db"))
	if err != nil || string(gotDB) != "existing-db" {
		t.Fatalf("existing ~/.collie/herd.db not migrated into ~/.duomu: err=%v got=%q", err, gotDB)
	}
	for _, path := range []string{oldDir, filepath.Join(bin, "collie")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("legacy path %s must be absent: %v", path, err)
		}
	}
}

func TestMacInstallerBootsOutAndRenamesLegacyPlist(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	agents := filepath.Join(home, "Library", "LaunchAgents")
	for _, dir := range []string{bin, agents, filepath.Join(home, ".collie")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".collie", "node.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldPlist := filepath.Join(agents, "com.collie.node.plist")
	if err := os.WriteFile(oldPlist, []byte("<plist>old</plist>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeHerdrTestCommand(t, bin, "uname", `
case "$1" in
	-s) printf 'Darwin\n' ;;
	-m) printf 'arm64\n' ;;
	*) /usr/bin/uname "$@" ;;
esac
`)
	writeHerdrTestCommand(t, bin, "launchctl", "printf '%s\\n' \"$*\" >> \"$HOME/launchctl.log\"\n")
	binary := writeHerdrTestCommand(t, home, "duomu-build", "printf 'duomu test\\n'\n")

	cmd := exec.Command("/bin/sh", "../../docs/install.sh", "node")
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + bin + ":/usr/bin:/bin",
		"TMPDIR=" + home,
		"DUOMU_BINARY=" + binary,
		"DUOMU_BIN_DIR=" + bin,
		"DUOMU_NO_HERDR=1",
		"DUOMU_NO_OPEN=1",
		"DUOMU_DRY_SERVICE=",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install node (darwin stub): %v\n%s", err, out)
	}
	if _, err := os.Stat(oldPlist); !os.IsNotExist(err) {
		t.Fatalf("legacy plist %s must be renamed away, stat err=%v", oldPlist, err)
	}
	if _, err := os.Stat(oldPlist + ".migrated"); err != nil {
		t.Fatalf("expected %s.migrated, err=%v", oldPlist, err)
	}
	if _, err := os.Stat(filepath.Join(agents, "com.duomu.node.plist")); err != nil {
		t.Fatalf("expected com.duomu.node.plist written, err=%v", err)
	}
	calls, err := os.ReadFile(filepath.Join(home, "launchctl.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "bootout gui/") || !strings.Contains(string(calls), "/com.collie.node\n") || !strings.Contains(string(calls), "bootstrap gui/") {
		t.Fatalf("unexpected launchctl calls:\n%s", calls)
	}
}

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
			bin := writeHerdrTestCommand(t, dir, "herdr", "printf '%s' \"$SSH_CONNECTION\" > herdr.ssh\n")
			if !launchHerdrServer(bin, dir) {
				t.Fatal("herdr server did not start")
			}
			waitUntil(t, 5*time.Second, func() bool {
				_, err := os.Stat(filepath.Join(dir, "herdr.ssh"))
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

func TestLinuxInstallerProxyDropIn(t *testing.T) {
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
		cmd.Env = append([]string{
			"HOME=" + home,
			"PATH=" + bin + ":/usr/bin:/bin",
			"TMPDIR=" + home,
			"XDG_CONFIG_HOME=" + config,
			"DUOMU_BINARY=" + binary,
			"DUOMU_BIN_DIR=" + bin,
			"DUOMU_NO_HERDR=1",
			"DUOMU_NO_OPEN=1",
			"DUOMU_DRY_SERVICE=",
		}, extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install node failed: %v\n%s", err, out)
		}
	}

	t.Run("creates 10-proxy.conf with 0600 preserving NO_PROXY and escaping", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		runInstall(t, home, bin, config, binary, []string{
			"HTTP_PROXY=http://127.0.0.1:7890",
			"HTTPS_PROXY=http://127.0.0.1:7890",
			"NO_PROXY=127.0.0.1,localhost,.example.test",
			"http_proxy=http://127.0.0.1:7890",
			"https_proxy=http://127.0.0.1:7890",
			"no_proxy=127.0.0.1,localhost",
		})
		dropIn := filepath.Join(config, "systemd", "user", "duomu-node.service.d", "10-proxy.conf")
		info, err := os.Stat(dropIn)
		if err != nil {
			t.Fatalf("expected 10-proxy.conf: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("10-proxy.conf mode = %o, want 0600", info.Mode().Perm())
		}
		raw, err := os.ReadFile(dropIn)
		if err != nil {
			t.Fatal(err)
		}
		content := string(raw)
		for _, want := range []string{
			"[Service]\n",
			`Environment="HTTP_PROXY=http://127.0.0.1:7890"`,
			`Environment="HTTPS_PROXY=http://127.0.0.1:7890"`,
			`Environment="NO_PROXY=127.0.0.1,localhost,.example.test"`,
			`Environment="http_proxy=http://127.0.0.1:7890"`,
			`Environment="https_proxy=http://127.0.0.1:7890"`,
			`Environment="no_proxy=127.0.0.1,localhost"`,
		} {
			if !strings.Contains(content, want) {
				t.Fatalf("10-proxy.conf missing %q:\n%s", want, content)
			}
		}

		// Re-installing with different proxy env must NOT overwrite existing 10-proxy.conf.
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:9999",
		})
		after, err := os.ReadFile(dropIn)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != content {
			t.Fatalf("re-install overwrote existing 10-proxy.conf:\nbefore:\n%s\nafter:\n%s", content, after)
		}
	})

	t.Run("does not create 10-proxy.conf when custom proxy drop-in exists", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		custom := "[Service]\nEnvironment=\"HTTPS_PROXY=http://127.0.0.1:12345\"\n"
		if err := os.WriteFile(filepath.Join(dropDir, "proxy.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Stat(filepath.Join(dropDir, "10-proxy.conf")); !os.IsNotExist(err) {
			t.Fatalf("expected 10-proxy.conf not to be created alongside custom proxy.conf, stat err=%v", err)
		}
	})

	t.Run("skips 10-proxy.conf when no proxy env is set", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		runInstall(t, home, bin, config, binary, nil)
		dropIn := filepath.Join(config, "systemd", "user", "duomu-node.service.d", "10-proxy.conf")
		if _, err := os.Stat(dropIn); !os.IsNotExist(err) {
			t.Fatalf("expected no 10-proxy.conf when proxy env is absent, stat err=%v", err)
		}
	})
}

func writeHerdrTestCommand(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
