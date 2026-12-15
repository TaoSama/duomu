package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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

	// Verify ~/.duomu has data and ~/.collie is a symlink to ~/.duomu.
	got, err := os.ReadFile(filepath.Join(newDir, "herd.db"))
	if err != nil || string(got) != "sqlite-payload" {
		t.Fatalf("newDir data: got=%q err=%v", string(got), err)
	}
	fi, err := os.Lstat(oldDir)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to be symlink, got fi=%v err=%v", oldDir, fi, err)
	}
	target, err := os.Readlink(oldDir)
	if err != nil || target != newDir {
		t.Fatalf("symlink target=%q, want %q (err=%v)", target, newDir, err)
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

func TestMigrateDataDirKill9RecoveryBetweenRenameAndSymlink(t *testing.T) {
	home := t.TempDir()
	oldDir := filepath.Join(home, ".collie")
	newDir := filepath.Join(home, ".duomu")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Simulate crash right after Rename(oldDir, newDir) and before Symlink.
	if err := os.WriteFile(filepath.Join(newDir, dataDirMigrateMarker), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ok, err := migrateDataDirAt(oldDir, newDir)
	if !ok || err != nil {
		t.Fatalf("recovery migrateDataDirAt: ok=%v err=%v", ok, err)
	}
	target, err := os.Readlink(oldDir)
	if err != nil || target != newDir {
		t.Fatalf("expected recovered symlink %s -> %s, got %q err=%v", oldDir, newDir, target, err)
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

func TestMigrateBinaryAtomicAndKill9Recovery(t *testing.T) {
	binDir := t.TempDir()
	oldBin := filepath.Join(binDir, "collie")
	newBin := filepath.Join(binDir, "duomu")
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\necho duomu\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, ok, err := migrateBinary(oldBin)
	if !ok || err != nil || got != newBin {
		t.Fatalf("migrateBinary: got=%q ok=%v err=%v", got, ok, err)
	}
	linkTarget, err := os.Readlink(oldBin)
	if err != nil || linkTarget != "duomu" {
		t.Fatalf("expected collie -> duomu symlink, got %q err=%v", linkTarget, err)
	}

	// Running via symlink is already migrated.
	got2, ok2, err2 := migrateBinary(oldBin)
	if !ok2 || err2 != nil || got2 != newBin {
		t.Fatalf("migrateBinary via symlink: got=%q ok=%v err=%v", got2, ok2, err2)
	}

	// Simulate kill-9 right between Rename(collie, duomu) and Symlink.
	if err := os.Remove(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, binMigrateMarker), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got3, ok3, err3 := migrateBinary(newBin)
	if !ok3 || err3 != nil || got3 != newBin {
		t.Fatalf("kill-9 recovery migrateBinary: got=%q ok=%v err=%v", got3, ok3, err3)
	}
	linkTarget, err = os.Readlink(oldBin)
	if err != nil || linkTarget != "duomu" {
		t.Fatalf("expected recovered symlink collie -> duomu, got %q err=%v", linkTarget, err)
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

	helper := launchdMigrateHelperPlist("501", "node", "/p/com.collie.node.plist", "/p/com.duomu.node.plist", "/d/helper.plist")
	for _, want := range []string{
		"<string>com.duomu.migrate.node</string>",
		"launchctl bootout 'gui/501/com.collie.node'",
		"launchctl bootstrap 'gui/501' '/p/com.duomu.node.plist'",
		".plist.migrated",
	} {
		if !strings.Contains(helper, want) {
			t.Errorf("helper plist missing %q:\n%s", want, helper)
		}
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
