package collie

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	grep -qx 'KillMode=process' "$XDG_CONFIG_HOME/systemd/user/collie-node.service"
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
	if !strings.Contains(string(calls), "--user daemon-reload\n--user stop collie-node\n") {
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
	writeHerdrTestCommand(t, bin, "collie", "printf 'collie v2026.1208.15\\n'\n")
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
	gotBin, err := os.ReadFile(filepath.Join(bin, "collie"))
	if err != nil || string(gotBin) != string(wantBin) {
		t.Fatalf("binary not replaced: err=%v got=%q want=%q", err, gotBin, wantBin)
	}
	gotUnit, err := os.ReadFile(unitPath)
	if err != nil || string(gotUnit) != wantUnit {
		t.Fatalf("unit changed: err=%v got=%q want=%q", err, gotUnit, wantUnit)
	}
	if calls, err := os.ReadFile(filepath.Join(home, "herdr.log")); err == nil {
		t.Fatalf("COLLIE_NO_HERDR=1 must not invoke stopped herdr, got calls:\n%s", calls)
	}
}

func writeHerdrTestCommand(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// herdr hands its environment to every pane: the proxy Collie uses to reach
// the hub must not become every worker's proxy.
func TestHerdrServerLeavesOutCollieProxy(t *testing.T) {
	for _, name := range herdrProxyVars {
		t.Setenv(name, "http://hub-proxy.invalid:8118")
	}
	t.Setenv("COLLIE_HERDR_ENV_PROBE", "kept")
	dir := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", "env > env.out")
	if err := startDetachedHerdrCommand(cmd, dir); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(dir, "env.out"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(env), "hub-proxy.invalid") || !strings.Contains(string(env), "COLLIE_HERDR_ENV_PROBE=kept") {
		t.Fatalf("herdr environment:\n%s", env)
	}
}
