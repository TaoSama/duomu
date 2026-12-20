package duomu

import (
	"context"
	"encoding/xml"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMigrateDataDirAtomicAndIdempotent(t *testing.T) {
	home := t.TempDir()
	oldDir := filepath.Join(home, ".collie")
	newDir := filepath.Join(home, ".duomu")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "herd.db"), []byte("sqlite-payload"), 0o600); err != nil {
		t.Fatal(err)
	}

	ok, err := migrateDataDirAt(oldDir, newDir)
	if !ok || err != nil {
		t.Fatalf("first migrateDataDirAt: ok=%v err=%v", ok, err)
	}

	// Verify the data moved to ~/.duomu and the legacy path is absent.
	got, err := os.ReadFile(filepath.Join(newDir, "herd.db"))
	if err != nil || string(got) != "sqlite-payload" {
		t.Fatalf("newDir data: got=%q err=%v", string(got), err)
	}
	if _, err := os.Lstat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("legacy data path must be absent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(newDir, dataDirMigrateMarker)); !os.IsNotExist(err) {
		t.Fatalf("expected migration marker cleaned up, err=%v", err)
	}

	// Idempotent second run.
	ok, err = migrateDataDirAt(oldDir, newDir)
	if !ok || err != nil {
		t.Fatalf("second migrateDataDirAt: ok=%v err=%v", ok, err)
	}
}

func TestMigrateDataDirClearsLegacyMarkerWithoutRecreatingSymlink(t *testing.T) {
	home := t.TempDir()
	oldDir := filepath.Join(home, ".collie")
	newDir := filepath.Join(home, ".duomu")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// An older binary could crash after the rename and leave this marker.
	if err := os.WriteFile(filepath.Join(newDir, dataDirMigrateMarker), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ok, err := migrateDataDirAt(oldDir, newDir)
	if !ok || err != nil {
		t.Fatalf("recovery migrateDataDirAt: ok=%v err=%v", ok, err)
	}
	if _, err := os.Lstat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("legacy data path must remain absent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(newDir, dataDirMigrateMarker)); !os.IsNotExist(err) {
		t.Fatalf("expected marker removed after recovery, err=%v", err)
	}
}

func TestMigrateDataDirSkipsExplicitEnvAndFreshInstall(t *testing.T) {
	home := t.TempDir()
	// Fresh install: neither exists, should not create ~/.collie symlink.
	ok, err := migrateDataDirAt(filepath.Join(home, ".collie"), filepath.Join(home, ".duomu"))
	if !ok || err != nil {
		t.Fatalf("fresh install: ok=%v err=%v", ok, err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("fresh install must not create .collie symlink")
	}

	// Explicit DUOMU_HOME / COLLIE_HOME skips migration.
	if err := os.MkdirAll(filepath.Join(home, ".collie"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DUOMU_HOME", filepath.Join(home, "custom"))
	ok, err = migrateDataDir(home)
	if !ok || err != nil {
		t.Fatalf("explicit DUOMU_HOME: ok=%v err=%v", ok, err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".duomu")); !os.IsNotExist(err) {
		t.Fatalf("explicit DUOMU_HOME must not rename ~/.collie")
	}
}

func TestMigrateDataDirBothRealDirsNonFatalError(t *testing.T) {
	home := t.TempDir()
	oldDir := filepath.Join(home, ".collie")
	newDir := filepath.Join(home, ".duomu")
	os.MkdirAll(oldDir, 0o700)
	os.MkdirAll(newDir, 0o700)

	ok, err := migrateDataDirAt(oldDir, newDir)
	if ok || err == nil {
		t.Fatalf("expected non-fatal conflict error when both real dirs exist, got ok=%v err=%v", ok, err)
	}
}

func TestMigrateDataDirAbsorbsLegacyImagesOnlyShell(t *testing.T) {
	t.Run("moves cached images and removes shell dir", func(t *testing.T) {
		home := t.TempDir()
		oldDir := filepath.Join(home, ".collie")
		newDir := filepath.Join(home, ".duomu")
		if err := os.MkdirAll(filepath.Join(oldDir, "images"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(newDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(newDir, dataDirMigrateMarker), []byte("1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		imgName := "0123456789abcdef0123.png"
		if err := os.WriteFile(filepath.Join(oldDir, "images", imgName), []byte("png-data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(oldDir, "images", imgName+".tmp"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		ok, err := migrateDataDirAt(oldDir, newDir)
		if !ok || err != nil {
			t.Fatalf("migrateDataDirAt(legacy images shell): ok=%v err=%v", ok, err)
		}
		if _, err := os.Lstat(oldDir); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", oldDir, err)
		}
		got, err := os.ReadFile(filepath.Join(newDir, "images", imgName))
		if err != nil || string(got) != "png-data" {
			t.Fatalf("moved image = %q err=%v, want png-data", got, err)
		}
		if _, err := os.Lstat(filepath.Join(newDir, "images", imgName+".tmp")); !os.IsNotExist(err) {
			t.Fatalf("expected .tmp not moved into %s/images, err=%v", newDir, err)
		}
	})

	t.Run("removes empty images shell dir", func(t *testing.T) {
		home := t.TempDir()
		oldDir := filepath.Join(home, ".collie")
		newDir := filepath.Join(home, ".duomu")
		if err := os.MkdirAll(filepath.Join(oldDir, "images"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(newDir, 0o700); err != nil {
			t.Fatal(err)
		}

		ok, err := migrateDataDirAt(oldDir, newDir)
		if !ok || err != nil {
			t.Fatalf("migrateDataDirAt(empty images shell): ok=%v err=%v", ok, err)
		}
		if _, err := os.Lstat(oldDir); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", oldDir, err)
		}
	})

	t.Run("does not absorb non-cached file or real data", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			rel  string
		}{
			{"unknown file in images", filepath.Join("images", "notes.txt")},
			{"real database beside images", "herd.db"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := t.TempDir()
				oldDir := filepath.Join(home, ".collie")
				newDir := filepath.Join(home, ".duomu")
				if err := os.MkdirAll(filepath.Join(oldDir, "images"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(newDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(oldDir, tc.rel), []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}

				ok, err := migrateDataDirAt(oldDir, newDir)
				if ok || err == nil {
					t.Fatalf("expected conflict error for %s, got ok=%v err=%v", tc.name, ok, err)
				}
				if _, statErr := os.Stat(filepath.Join(oldDir, tc.rel)); statErr != nil {
					t.Fatalf("unexpectedly removed %s: %v", tc.rel, statErr)
				}
			})
		}
	})
}

func TestMigrateBinaryKeepsRealLegacyExecutableForServiceRollback(t *testing.T) {
	binDir := t.TempDir()
	oldBin := filepath.Join(binDir, "collie")
	newBin := filepath.Join(binDir, "duomu")
	const payload = "#!/bin/sh\necho duomu\n"
	if err := os.WriteFile(oldBin, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}

	got, ok, err := migrateBinary(oldBin)
	if !ok || err != nil || got != newBin {
		t.Fatalf("migrateBinary: got=%q ok=%v err=%v", got, ok, err)
	}
	for _, name := range []string{oldBin, newBin} {
		info, err := os.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
			t.Fatalf("expected regular executable at %s: info=%v err=%v", name, info, err)
		}
		data, err := os.ReadFile(name)
		if err != nil || string(data) != payload {
			t.Fatalf("expected executable contents at %s: data=%q err=%v", name, data, err)
		}
	}
}

func TestMigrateBinaryClearsLegacyMarkerWithoutRecreatingSymlink(t *testing.T) {
	binDir := t.TempDir()
	oldBin := filepath.Join(binDir, "collie")
	newBin := filepath.Join(binDir, "duomu")
	marker := filepath.Join(binDir, binMigrateMarker)
	for _, name := range []string{newBin, marker} {
		if err := os.WriteFile(name, []byte("fixture"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got, ok, err := migrateBinary(newBin)
	if !ok || err != nil || got != newBin {
		t.Fatalf("recover binary migration: got=%q ok=%v err=%v", got, ok, err)
	}
	for _, name := range []string{oldBin, marker} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("expected %s absent: %v", name, err)
		}
	}

	if err := os.Symlink("duomu", oldBin); err != nil {
		t.Fatal(err)
	}
	got, ok, err = migrateBinary(oldBin)
	if !ok || err != nil || got != newBin {
		t.Fatalf("migrateBinary via existing symlink: got=%q ok=%v err=%v", got, ok, err)
	}
	if target, err := os.Readlink(oldBin); err != nil || target != "duomu" {
		t.Fatalf("expected existing symlink to remain: target=%q err=%v", target, err)
	}
}

func TestStableBinPublishesOnlyDuomu(t *testing.T) {
	home := t.TempDir()
	buildDir := filepath.Join(home, "go-build")
	if err := os.Mkdir(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(buildDir, "duomu")
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := stableBin(exe, home)
	if want := filepath.Join(home, "bin", "duomu"); got != want {
		t.Fatalf("stableBin returned %q, want %q", got, want)
	}
	if data, err := os.ReadFile(got); err != nil || string(data) != "fixture" {
		t.Fatalf("stableBin copy: data=%q err=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(home, "bin", "collie")); !os.IsNotExist(err) {
		t.Fatalf("stableBin created a legacy binary path: %v", err)
	}
}

func TestParseSystemdCgroupUnit(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "cgroup v1 hybrid collie-node",
			in:   "11:memory:/user.slice/user-1001.slice/user@1001.service\n1:name=systemd:/user.slice/user-1001.slice/user@1001.service/app.slice/collie-node.service\n",
			want: "collie-node.service",
		},
		{
			name: "cgroup v2 duomu-hub",
			in:   "0::/user.slice/user-0.slice/user@0.service/app.slice/duomu-hub.service\n",
			want: "duomu-hub.service",
		},
		{
			name: "interactive scope not a service",
			in:   "1:name=systemd:/user.slice/user-1001.slice/user@1001.service/app.slice/run-r123.scope\n",
			want: "",
		},
	}
	for _, tc := range cases {
		if got := parseSystemdCgroupUnit(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTransformSystemdUnitAndDropIn(t *testing.T) {
	oldUnit := `[Unit]
Description=Collie node
After=network-online.target

[Service]
ExecStart="/home/test/.local/bin/collie" "node"
WorkingDirectory=%h
Environment=PATH=/home/test/.local/bin:/usr/bin COLLIE_UI=127.0.0.1:17788
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`
	got := transformSystemdUnit(oldUnit, "node", "/home/test/.local/bin/duomu")
	for _, want := range []string{
		"Description=Duomu node",
		`ExecStart="/home/test/.local/bin/duomu" "node"`,
		"DUOMU_UI=127.0.0.1:17788",
		"KillMode=process",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("transformed unit missing %q:\n%s", want, got)
		}
	}

	// Hub unit with unquoted ExecStart and existing flags.
	oldHub := "[Unit]\nDescription=Collie hub\n\n[Service]\nExecStart=/root/.local/bin/collie serve -url https://c.taoai.site -wb-domain wb.taoai.site\nKillMode=control-group\n"
	gotHub := transformSystemdUnit(oldHub, "hub", "/root/.local/bin/duomu")
	if !strings.Contains(gotHub, "ExecStart=/root/.local/bin/duomu serve -url https://c.taoai.site -wb-domain wb.taoai.site") {
		t.Errorf("unquoted hub ExecStart not preserved:\n%s", gotHub)
	}
	if strings.Contains(gotHub, "control-group") || !strings.Contains(gotHub, "KillMode=process") {
		t.Errorf("KillMode not upgraded to process:\n%s", gotHub)
	}

	// Drop-in with proxy config preserves comments and proxy values.
	dropIn := "[Service]\n# comment about collie\nEnvironment=HTTPS_PROXY=http://proxy.example:8118 COLLIE_HOME=/tmp/x\n"
	gotDropIn := transformSystemdDropIn(dropIn)
	if !strings.Contains(gotDropIn, "# comment about collie") {
		t.Errorf("drop-in comment altered:\n%s", gotDropIn)
	}
	if !strings.Contains(gotDropIn, "HTTPS_PROXY=http://proxy.example:8118 DUOMU_HOME=/tmp/x") {
		t.Errorf("drop-in env unexpected:\n%s", gotDropIn)
	}
}

func TestTransformLaunchdPlistAndHelper(t *testing.T) {
	oldPlist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key><string>com.collie.node</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/alice/.local/bin/collie</string>
    <string>node</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict><key>COLLIE_UI</key><string>127.0.0.1:17788</string></dict>
  <key>StandardOutPath</key><string>/Users/alice/Library/Logs/collie-node.log</string>
  <key>StandardErrorPath</key><string>/Users/alice/Library/Logs/collie-node.log</string>
</dict>
</plist>
`
	got := transformLaunchdPlist(oldPlist, "node", "/Users/alice/.local/bin/duomu")
	for _, want := range []string{
		"<string>com.duomu.node</string>",
		"<string>/Users/alice/.local/bin/duomu</string>",
		"<key>DUOMU_UI</key>",
		"/Users/alice/Library/Logs/duomu-node.log",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("transformed plist missing %q:\n%s", want, got)
		}
	}

	helper := launchdMigrateHelperPlist("501", "node", "/p/com.collie.node.plist", "/p/com.duomu.node.plist", "/d/helper.plist", "/d/.duomu-service-migrate-failed-node", "/d/.duomu-ready-node")
	for _, want := range []string{
		"<string>com.duomu.migrate.node</string>",
		"launchctl print 'gui/501/com.duomu.node'",
		"launchctl bootout 'gui/501/com.collie.node'",
		"launchctl bootstrap 'gui/501' '/p/com.duomu.node.plist'",
		".plist.migrated",
		".plist.failed",
		".duomu-ready-node",
		".duomu-service-migrate-failed-node",
	} {
		if !strings.Contains(helper, want) {
			t.Errorf("helper plist missing %q:\n%s", want, helper)
		}
	}
}

func TestDetectSystemdServiceStateChecksMainPID(t *testing.T) {
	cgOld := "1:name=systemd:/user.slice/user-1001.slice/user@1001.service/app.slice/collie-node.service\n"
	cgNew := "0::/user.slice/user-1001.slice/user@1001.service/app.slice/duomu-node.service\n"
	cgScope := "1:name=systemd:/user.slice/user-1001.slice/user@1001.service/app.slice/run-r123.scope\n"

	show := func(pid string, err error) func(string, string) (string, error) {
		return func(unit, prop string) (string, error) {
			if prop != "MainPID" {
				t.Fatalf("unexpected prop %q", prop)
			}
			return pid, err
		}
	}

	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgOld, 4242, show("4242", nil)); got != servicePending {
		t.Fatalf("matching MainPID: got %v, want servicePending", got)
	}
	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgOld, 9999, show("4242", nil)); got != serviceNotManaged {
		t.Fatalf("child process in old service cgroup must be NotManaged, got %v", got)
	}
	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgOld, 4242, show("", os.ErrNotExist)); got != serviceNotManaged {
		t.Fatalf("systemctl show error must fail closed to NotManaged, got %v", got)
	}
	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgNew, 5151, show("5151", nil)); got != serviceMigrated {
		t.Fatalf("matching new unit MainPID: got %v, want serviceMigrated", got)
	}
	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgNew, 9999, show("5151", nil)); got != serviceNotManaged {
		t.Fatalf("child process in new service cgroup must be NotManaged, got %v", got)
	}
	if got := detectSystemdServiceState("collie-node.service", "duomu-node.service", cgScope, 4242, show("4242", nil)); got != serviceNotManaged {
		t.Fatalf("scope unit: got %v, want serviceNotManaged", got)
	}
}

func TestDetectLaunchdServiceStateChecksPID(t *testing.T) {
	if launchctlPrintMatchesPID("\tparent pid = 1234\n", 1234) {
		t.Fatal("launchctlPrintMatchesPID must not match substring lines")
	}
	if !launchctlPrintMatchesPID("\tstate = running\n\tpid = 1234\n", 1234) {
		t.Fatal("launchctlPrintMatchesPID should match indented pid line")
	}

	printOld := func(pid string) func(string) (string, error) {
		return func(label string) (string, error) {
			return "\tstate = running\n\tpid = " + pid + "\n", nil
		}
	}

	if got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "com.collie.node", 81723, printOld("81723")); got != servicePending {
		t.Fatalf("matching XPC + PID: got %v, want servicePending", got)
	}
	if got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "com.collie.node", 99999, printOld("81723")); got != serviceNotManaged {
		t.Fatalf("inherited XPC_SERVICE_NAME with different PID must be NotManaged, got %v", got)
	}
	if got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "", 81723, printOld("81723")); got != servicePending {
		t.Fatalf("empty XPC + matching PID: got %v, want servicePending", got)
	}
	if got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "com.duomu.node", 81723, printOld("81723")); got != serviceMigrated {
		t.Fatalf("matching new label PID: got %v, want serviceMigrated", got)
	}
	if got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "com.duomu.node", 99999, printOld("81723")); got != serviceNotManaged {
		t.Fatalf("child with inherited new XPC must be NotManaged, got %v", got)
	}
	called := false
	got := detectLaunchdServiceState("com.collie.node", "com.duomu.node", "application.com.apple.Terminal.123", 100, func(string) (string, error) {
		called = true
		return "", nil
	})
	if got != serviceNotManaged || called {
		t.Fatalf("unrelated XPC should short-circuit to NotManaged without launchctl, got=%v called=%v", got, called)
	}
}

func TestServiceMigrateCircuitBreakerAndHomeEnvGuard(t *testing.T) {
	dir := t.TempDir()
	breaker, tripped := serviceMigrateBreakerTripped(dir, "node")
	if tripped || breaker == "" {
		t.Fatalf("fresh breaker: tripped=%v path=%q", tripped, breaker)
	}
	if err := os.WriteFile(breaker, []byte("failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, tripped := serviceMigrateBreakerTripped(dir, "node"); !tripped {
		t.Fatal("expected breaker tripped when marker exists")
	}

	script := systemdMigrateScript("collie-node.service", "duomu-node.service", "/u/collie-node.service.d", breaker, serviceReadyPath(dir, "node"))
	if !strings.Contains(script, "rm -f '"+breaker+"'") || !strings.Contains(script, "printf 'failed\\n' > '"+breaker+"'") {
		t.Fatalf("systemdMigrateScript missing breaker clear/trip:\n%s", script)
	}

	t.Setenv("DUOMU_HOME", dir)
	st, err := migrateService("node", "/bin/duomu", dir)
	if err != nil || st != serviceNotManaged {
		t.Fatalf("explicit DUOMU_HOME must skip service migration, got state=%v err=%v", st, err)
	}
}

func TestDuomuEnvFallback(t *testing.T) {
	t.Setenv("COLLIE_TEST_SAMPLE", "old")
	os.Unsetenv("DUOMU_TEST_SAMPLE")
	if got := duomuEnv("TEST_SAMPLE"); got != "old" {
		t.Fatalf("fallback got %q, want old", got)
	}
	t.Setenv("DUOMU_TEST_SAMPLE", "")
	if got := duomuEnv("TEST_SAMPLE"); got != "" {
		t.Fatalf("explicit empty DUOMU_* got %q, want empty", got)
	}
	t.Setenv("DUOMU_TEST_SAMPLE", "new")
	if got := duomuEnv("TEST_SAMPLE"); got != "new" {
		t.Fatalf("primary got %q, want new", got)
	}
}

func TestResolveDataDirUnifiedAndConflictHalt(t *testing.T) {
	t.Setenv("DUOMU_HOME", "")
	t.Setenv("COLLIE_HOME", "")
	os.Unsetenv("DUOMU_HOME")
	os.Unsetenv("COLLIE_HOME")

	home := t.TempDir()
	oldDir := filepath.Join(home, ".collie")
	newDir := filepath.Join(home, ".duomu")

	// Fresh install -> ~/.duomu.
	if got, err := resolveDataDir(home); err != nil || got != newDir {
		t.Fatalf("fresh install: got=%q err=%v, want %q", got, err, newDir)
	}

	// Legacy only -> ~/.collie.
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveDataDir(home); err != nil || got != oldDir {
		t.Fatalf("legacy only: got=%q err=%v, want %q", got, err, oldDir)
	}

	// Both real directories exist (e.g. empty shell ~/.duomu created alongside ~/.collie) -> conflict error.
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveDataDir(home); err == nil {
		t.Fatal("expected conflict error when both ~/.collie and ~/.duomu exist as real dirs")
	} else {
		var conflict *dataDirConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("expected dataDirConflictError, got %T: %v", err, err)
		}
	}

	// CLI target must also fail closed on the same conflict instead of opening ~/.duomu.
	t.Setenv("HOME", home)
	if _, _, err := cliTarget(); err == nil {
		t.Fatal("cliTarget must fail closed on data directory conflict")
	} else {
		var conflict *dataDirConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("cliTarget error = %T (%v), want dataDirConflictError", err, err)
		}
	}

	// Explicit DUOMU_HOME resolves conflict cleanly.
	t.Setenv("DUOMU_HOME", oldDir)
	if got, err := resolveDataDir(home); err != nil || got != oldDir {
		t.Fatalf("explicit DUOMU_HOME: got=%q err=%v, want %q", got, err, oldDir)
	}
	os.Unsetenv("DUOMU_HOME")

	// Normal migrated layout (~/.collie symlink -> ~/.duomu) resolves to ~/.duomu.
	if err := os.RemoveAll(oldDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(newDir, oldDir); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveDataDir(home); err != nil || got != newDir {
		t.Fatalf("migrated symlink: got=%q err=%v, want %q", got, err, newDir)
	}

	// Symlink ~/.collie pointing elsewhere while ~/.duomu exists -> conflict.
	otherDir := filepath.Join(home, "elsewhere")
	os.MkdirAll(otherDir, 0o700)
	os.Remove(oldDir)
	os.Symlink(otherDir, oldDir)
	if _, err := resolveDataDir(home); err == nil {
		t.Fatal("expected conflict error when ~/.collie links elsewhere")
	}
}

func TestVerifyCandidateBinaryAndExtraction(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "duomu")
	if err := os.WriteFile(good, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(dir, "not-exec")
	if err := os.WriteFile(nonExec, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	brokenLink := filepath.Join(dir, "broken")
	if err := os.Symlink(filepath.Join(dir, "missing"), brokenLink); err != nil {
		t.Fatal(err)
	}

	if err := verifyCandidateBinary(good); err != nil {
		t.Fatalf("valid binary rejected: %v", err)
	}
	for name, path := range map[string]string{
		"missing":     filepath.Join(dir, "nope"),
		"directory":   dir,
		"non-exec":    nonExec,
		"broken-link": brokenLink,
		"empty":       "",
	} {
		if err := verifyCandidateBinary(path); err == nil {
			t.Errorf("verifyCandidateBinary(%s=%q) unexpectedly succeeded", name, path)
		}
	}

	unit := "[Service]\nExecStart=-\"" + good + "\" node --ui off\n"
	if got := extractSystemdExecStartBinary(unit); got != good {
		t.Fatalf("extractSystemdExecStartBinary = %q, want %q", got, good)
	}
	plist := "<dict><key>ProgramArguments</key><array><string>" + good + "</string><string>node</string></array></dict>"
	if got := extractLaunchdProgramBinary(plist); got != good {
		t.Fatalf("extractLaunchdProgramBinary = %q, want %q", got, good)
	}
}

func TestSystemdMigrateScriptReadinessGateAndRollback(t *testing.T) {
	runCase := func(t *testing.T, mode string) (int, string, bool) {
		t.Helper()
		tmp := t.TempDir()
		binDir := filepath.Join(tmp, "bin")
		os.MkdirAll(binDir, 0o755)
		logPath := filepath.Join(tmp, "systemctl.log")
		breakerPath := serviceMigrateBreakerPath(tmp, "node")
		readyPath := serviceReadyPath(tmp, "node")
		oldDropIn := filepath.Join(tmp, "collie-node.service.d")
		os.MkdirAll(oldDropIn, 0o755)
		os.WriteFile(filepath.Join(oldDropIn, systemdMigrateDropInName), []byte("[Service]\nKillMode=process\n"), 0o644)

		fakeSystemctl := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellSingleQuote(logPath) + `
# strip leading --user
if [ "$1" = "--user" ]; then shift; fi
cmd="$1"; shift
case "$cmd" in
  start)
    if [ "$1" = "duomu-node.service" ] && [ "` + mode + `" = "ready" -o "` + mode + `" = "enable-fail" ]; then
      printf '4242\n' > ` + shellSingleQuote(readyPath) + `
    fi
    exit 0
    ;;
  show)
    unit="$1"; shift
    prop=""
    while [ $# -gt 0 ]; do
      if [ "$1" = "-p" ]; then prop="$2"; shift 2; else shift; fi
    done
    if [ "` + mode + `" = "early-exit" ]; then
      if [ "$prop" = "ActiveState" ]; then echo "failed"; else echo "0"; fi
      exit 0
    fi
    if [ "$prop" = "ActiveState" ]; then echo "active"; else echo "4242"; fi
    exit 0
    ;;
  enable)
    if [ "$1" = "duomu-node.service" ] && [ "` + mode + `" = "enable-fail" ]; then
      exit 1
    fi
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
`
		if err := os.WriteFile(filepath.Join(binDir, "systemctl"), []byte(fakeSystemctl), 0o755); err != nil {
			t.Fatal(err)
		}
		script := systemdMigrateScript("collie-node.service", "duomu-node.service", oldDropIn, breakerPath, readyPath)
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+":"+os.Getenv("PATH"),
			"DUOMU_MIGRATE_READY_CHECKS=3",
			"DUOMU_MIGRATE_READY_INTERVAL=0.05",
		)
		err := cmd.Run()
		exitCode := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exitCode = ee.ExitCode()
			} else {
				t.Fatalf("exec sh: %v", err)
			}
		}
		logBytes, _ := os.ReadFile(logPath)
		_, breakerTripped := serviceMigrateBreakerTripped(tmp, "node")
		return exitCode, string(logBytes), breakerTripped
	}

	t.Run("ready-commits-and-disables-old", func(t *testing.T) {
		code, logOut, tripped := runCase(t, "ready")
		if code != 0 || tripped {
			t.Fatalf("ready case failed: code=%d tripped=%v\nlog:\n%s", code, tripped, logOut)
		}
		if strings.Contains(logOut, "enable --now duomu-node.service") {
			t.Fatalf("must not enable --now before readiness check:\n%s", logOut)
		}
		if !strings.Contains(logOut, "--user start duomu-node.service") ||
			!strings.Contains(logOut, "--user enable duomu-node.service") ||
			!strings.Contains(logOut, "--user disable collie-node.service") {
			t.Fatalf("missing expected commit sequence:\n%s", logOut)
		}
	})

	t.Run("early-exit-revokes-new-and-restores-old", func(t *testing.T) {
		code, logOut, tripped := runCase(t, "early-exit")
		if code == 0 || !tripped {
			t.Fatalf("early-exit should fail and trip breaker: code=%d tripped=%v\nlog:\n%s", code, tripped, logOut)
		}
		if strings.Contains(logOut, "--user disable collie-node.service") {
			t.Fatalf("early-exit disabled old unit:\n%s", logOut)
		}
		if !strings.Contains(logOut, "--user disable --now duomu-node.service") {
			t.Fatalf("early-exit did not revoke new unit autostart:\n%s", logOut)
		}
		if !strings.Contains(logOut, "--user enable --now collie-node.service") {
			t.Fatalf("early-exit did not restore old unit:\n%s", logOut)
		}
	})

	t.Run("enable-fail-revokes-new-and-restores-old", func(t *testing.T) {
		code, logOut, tripped := runCase(t, "enable-fail")
		if code == 0 || !tripped {
			t.Fatalf("enable-fail should fail and trip breaker: code=%d tripped=%v\nlog:\n%s", code, tripped, logOut)
		}
		if strings.Contains(logOut, "--user disable collie-node.service") {
			t.Fatalf("enable-fail disabled old unit:\n%s", logOut)
		}
		if !strings.Contains(logOut, "--user disable --now duomu-node.service") ||
			!strings.Contains(logOut, "--user enable --now collie-node.service") {
			t.Fatalf("enable-fail rollback incomplete:\n%s", logOut)
		}
	})
}

func TestLaunchdMigrateHelperReadinessGateAndRollback(t *testing.T) {
	extractScript := func(t *testing.T, plistXML string) string {
		t.Helper()
		var doc struct {
			Dict struct {
				Array struct {
					Strings []string `xml:"string"`
				} `xml:"array"`
			} `xml:"dict"`
		}
		if err := xml.Unmarshal([]byte(plistXML), &doc); err != nil {
			t.Fatalf("parse helper plist XML: %v", err)
		}
		if len(doc.Dict.Array.Strings) < 3 {
			t.Fatalf("unexpected ProgramArguments: %v", doc.Dict.Array.Strings)
		}
		return doc.Dict.Array.Strings[2]
	}

	runCase := func(t *testing.T, ready bool) (tmp, oldPlist, newPlist, logOut string, tripped bool) {
		t.Helper()
		tmp = t.TempDir()
		binDir := filepath.Join(tmp, "bin")
		os.MkdirAll(binDir, 0o755)
		logPath := filepath.Join(tmp, "launchctl.log")
		oldPlist = filepath.Join(tmp, "com.collie.node.plist")
		newPlist = filepath.Join(tmp, "com.duomu.node.plist")
		helperPlist := filepath.Join(tmp, "com.duomu.migrate.node.plist")
		breakerPath := serviceMigrateBreakerPath(tmp, "node")
		readyPath := serviceReadyPath(tmp, "node")
		os.WriteFile(oldPlist, []byte("<plist>old</plist>"), 0o644)
		os.WriteFile(newPlist, []byte("<plist>new</plist>"), 0o644)
		os.WriteFile(helperPlist, []byte("<plist>helper</plist>"), 0o600)

		readyFlag := "0"
		if ready {
			readyFlag = "1"
		}
		stateFile := filepath.Join(tmp, "bootstrapped")
		fakeLaunchctl := `#!/bin/sh
printf '%s\n' "$*" >> ` + shellSingleQuote(logPath) + `
case "$1" in
  bootstrap)
    if [ "$3" = ` + shellSingleQuote(newPlist) + ` ]; then
      touch ` + shellSingleQuote(stateFile) + `
      if [ "` + readyFlag + `" = "1" ]; then
        printf '5151\n' > ` + shellSingleQuote(readyPath) + `
      fi
    fi
    exit 0
    ;;
  print)
    if [ "$2" = "gui/501/com.duomu.node" ] && [ -f ` + shellSingleQuote(stateFile) + ` ]; then
      if [ "` + readyFlag + `" = "1" ]; then
        printf '\tstate = running\n\tpid = 5151\n'
      else
        printf '\tstate = not running\n'
      fi
      exit 0
    fi
    exit 1
    ;;
  *)
    exit 0
    ;;
esac
`
		if err := os.WriteFile(filepath.Join(binDir, "launchctl"), []byte(fakeLaunchctl), 0o755); err != nil {
			t.Fatal(err)
		}
		plistXML := launchdMigrateHelperPlist("501", "node", oldPlist, newPlist, helperPlist, breakerPath, readyPath)
		script := extractScript(t, plistXML)
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+":"+os.Getenv("PATH"),
			"DUOMU_MIGRATE_START_DELAY=0",
			"DUOMU_MIGRATE_READY_CHECKS=3",
			"DUOMU_MIGRATE_READY_INTERVAL=0.05",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("helper script error: %v\n%s", err, out)
		}
		b, _ := os.ReadFile(logPath)
		_, tripped = serviceMigrateBreakerTripped(tmp, "node")
		return tmp, oldPlist, newPlist, string(b), tripped
	}

	t.Run("ready-commits-and-retires-old-plist", func(t *testing.T) {
		_, oldPlist, newPlist, logOut, tripped := runCase(t, true)
		if tripped {
			t.Fatalf("breaker tripped on ready case\nlog:\n%s", logOut)
		}
		if _, err := os.Stat(oldPlist + ".migrated"); err != nil {
			t.Fatalf("expected old plist moved to .migrated: %v", err)
		}
		if _, err := os.Stat(newPlist); err != nil {
			t.Fatalf("expected new plist kept: %v", err)
		}
	})

	t.Run("early-exit-revokes-new-plist-and-restores-old", func(t *testing.T) {
		_, oldPlist, newPlist, logOut, tripped := runCase(t, false)
		if !tripped {
			t.Fatalf("expected breaker tripped on failed readiness\nlog:\n%s", logOut)
		}
		if _, err := os.Stat(oldPlist); err != nil {
			t.Fatalf("expected old plist preserved on rollback: %v", err)
		}
		if _, err := os.Stat(oldPlist + ".migrated"); !os.IsNotExist(err) {
			t.Fatalf("old plist must not be renamed to .migrated on failure")
		}
		if _, err := os.Stat(newPlist); !os.IsNotExist(err) {
			t.Fatalf("new plist must be moved aside on failure so reboot does not autostart it")
		}
		if _, err := os.Stat(newPlist + ".failed"); err != nil {
			t.Fatalf("expected new plist moved to .failed: %v", err)
		}
		if !strings.Contains(logOut, "bootstrap gui/501 "+oldPlist) {
			t.Fatalf("rollback did not re-bootstrap old plist:\n%s", logOut)
		}
	})
}

func TestSignalHubReadyMarksPIDOnlyAfterHTTP200(t *testing.T) {
	dir := t.TempDir()
	ready := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session" || r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		select {
		case <-ready:
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer ts.Close()

	addr := ts.Listener.Addr().(*net.TCPAddr)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		signalHubReady(ctx, dir, addr, "tok-123")
		close(done)
	}()

	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(serviceReadyPath(dir, "hub")); !os.IsNotExist(err) {
		t.Fatal("ready file created before HTTP 200")
	}

	close(ready)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("signalHubReady did not complete after HTTP 200")
	}
	got, err := os.ReadFile(serviceReadyPath(dir, "hub"))
	if err != nil || strings.TrimSpace(string(got)) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("ready file = %q (err=%v), want pid %d", string(got), err, os.Getpid())
	}
}
