package duomu

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHerdrHostStartsOnlyWhenHerdrIsGone(t *testing.T) {
	gone, late := error(syscall.ECONNREFUSED), errors.New("i/o timeout")
	for _, tc := range []struct {
		name  string
		dials []error // one per tick, herdrHostPoll apart
		want  int
	}{
		{name: "running herdr is left alone", dials: []error{nil, nil, nil, nil, nil}},
		{name: "socket missing during a handoff", dials: []error{nil, syscall.ENOENT, syscall.ENOENT, nil, nil}},
		{name: "slow herdr is not gone", dials: []error{late, late, late, late, late}},
		{name: "not running", dials: []error{gone, gone, gone}, want: 1},
		{name: "one start while it comes up", dials: []error{gone, gone, gone, gone, gone, gone, gone, nil}, want: 1},
		{name: "stopped again right after a start", dials: []error{gone, gone, gone, nil, gone, gone, gone, gone}, want: 1},
		{name: "never comes up", dials: slices.Repeat([]error{gone}, 20), want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, starts, i := time.Unix(1e9, 0), 0, 0
			h := &herdrHost{
				dial:    func() error { return tc.dials[i] },
				start:   func() { starts++ },
				changed: func() bool { return false },
				now:     func() time.Time { return now },
			}
			for i = range tc.dials {
				h.tick()
				now = now.Add(herdrHostPoll)
			}
			if starts != tc.want {
				t.Fatalf("started herdr %d times, want %d", starts, tc.want)
			}
		})
	}
}

func TestHerdrHostFollowsEachUpdateOnce(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "duomu")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(exe+".new", []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(exe+".new", exe); err != nil {
			t.Fatal(err)
		}
	}
	write("v1")
	updates := 0
	h := &herdrHost{
		dial:    func() error { return nil },
		start:   func() { t.Fatal("started a second herdr") },
		changed: binaryChanged(exe),
		update:  func() { updates++ },
		now:     time.Now,
	}
	h.tick()
	if updates != 0 {
		t.Fatal("updated without a new duomu")
	}
	write("v2")
	h.tick()
	h.tick()
	if updates != 1 {
		t.Fatalf("updated %d times, want 1", updates)
	}
	if err := os.Remove(exe); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if updates != 1 {
		t.Fatal("updated while the file was missing")
	}
}

func TestHerdrHostRejectsUnusableBinary(t *testing.T) {
	dir := t.TempDir()
	good := writeHerdrTestCommand(t, dir, "good", "[ \"$1 $2\" = 'herdr-host --help' ]\n")
	if err := checkHerdrHostBinary(good); err != nil {
		t.Fatalf("good duomu rejected: %v", err)
	}
	old := writeHerdrTestCommand(t, dir, "old", "echo 'duomu: unknown command \"herdr-host\"' >&2\nexit 2\n")
	if err := checkHerdrHostBinary(old); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("older duomu accepted: %v", err)
	}
	if err := checkHerdrHostBinary(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing duomu accepted")
	}
}

func TestLaunchHerdrServerLeavesItToHerdrHost(t *testing.T) {
	was := herdrHostRunning
	t.Cleanup(func() { herdrHostRunning = was })
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no systemd-run: Linux falls back to a direct start
	started := filepath.Join(dir, "herdr.args")
	bin := writeHerdrTestCommand(t, dir, "herdr", "printf '%s\\n' \"$@\" > herdr.args\n")

	herdrHostRunning = func() bool { return true }
	if !launchHerdrServer(bin, dir) {
		t.Fatal("caller must wait for the herdr that herdr-host starts")
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(started); !os.IsNotExist(err) {
		t.Fatalf("started a second herdr next to herdr-host: %v", err)
	}

	herdrHostRunning = func() bool { return false }
	if !launchHerdrServer(bin, dir) {
		t.Fatal("herdr server did not start")
	}
	waitUntil(t, 5*time.Second, func() bool {
		args, err := os.ReadFile(started)
		return err == nil && string(args) == "server\n"
	})
}

func TestMacInstallerSetsUpHerdrHostWithoutTouchingHerdr(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		hostLoaded string // exit status of `launchctl print` for herdr-host
		wantLoad   bool
	}{
		{name: "first install", mode: "node", hostLoaded: "1", wantLoad: true},
		{name: "reinstall keeps the running host", mode: "node", hostLoaded: "0"},
		{name: "binary only", hostLoaded: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			bin := filepath.Join(home, "bin")
			for _, dir := range []string{bin, filepath.Join(home, ".duomu")} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(home, ".duomu", "node.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			build := writeHerdrTestCommand(t, home, "duomu-build", "printf 'duomu test\\n'\n")
			writeHerdrTestCommand(t, bin, "uname", "case \"$1\" in -m) echo arm64 ;; *) echo Darwin ;; esac\n")
			writeHerdrTestCommand(t, bin, "herdr", "printf '%s\\n' \"$*\" >> \"$HOME/herdr.log\"\nprintf 'status: running\\n'\n")
			writeHerdrTestCommand(t, bin, "launchctl", `
printf '%s\n' "$*" >> "$HOME/launchctl.log"
[ "$1" != print ] || exit `+tc.hostLoaded+"\n")

			args := []string{"../../docs/install.sh"}
			if tc.mode != "" {
				args = append(args, tc.mode)
			}
			cmd := exec.Command("/bin/sh", args...)
			cmd.Env = append(os.Environ(),
				"HOME="+home, "PATH="+bin+":/usr/bin:/bin", "TMPDIR="+home,
				"DUOMU_BINARY="+build, "DUOMU_BIN_DIR="+bin,
				"DUOMU_NO_HERDR=", "DUOMU_NO_INTEGRATION=1", "DUOMU_NO_OPEN=1", "DUOMU_DRY_SERVICE=",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("install: %v\n%s", err, out)
			}

			calls, _ := os.ReadFile(filepath.Join(home, "launchctl.log"))
			loaded := strings.Contains(string(calls), "bootstrap") && strings.Contains(string(calls), herdrHostLabel+".plist")
			if loaded != tc.wantLoad {
				t.Fatalf("herdr-host loaded = %v, want %v:\n%s", loaded, tc.wantLoad, calls)
			}
			if tc.hostLoaded == "0" && strings.Contains(string(calls), "bootout gui/"+strconv.Itoa(os.Getuid())+"/"+herdrHostLabel) {
				t.Fatalf("restarted a running herdr-host:\n%s", calls)
			}
			plist, err := os.ReadFile(filepath.Join(home, "Library", "LaunchAgents", herdrHostLabel+".plist"))
			if wantPlist := tc.mode != ""; (err == nil) != wantPlist {
				t.Fatalf("herdr-host plist: err = %v, want one = %v", err, wantPlist)
			}
			if tc.mode != "" {
				for _, want := range []string{
					"<string>" + filepath.Join(bin, "duomu") + "</string>\n    <string>herdr-host</string>",
					"<key>KeepAlive</key><true/>",
					"<key>ProcessType</key><string>Interactive</string>",
				} {
					if !strings.Contains(string(plist), want) {
						t.Fatalf("plist lacks %q:\n%s", want, plist)
					}
				}
				node, err := os.ReadFile(filepath.Join(home, "Library", "LaunchAgents", "com.duomu.node.plist"))
				if err != nil || !strings.Contains(string(node), "<string>Background</string>") {
					t.Fatalf("node service changed: %v\n%s", err, node)
				}
			}
			herdrCalls, _ := os.ReadFile(filepath.Join(home, "herdr.log"))
			for _, call := range strings.Split(strings.TrimSpace(string(herdrCalls)), "\n") {
				if call == "server" || strings.HasPrefix(call, "server ") {
					t.Fatalf("installer touched a running herdr:\n%s", herdrCalls)
				}
			}
		})
	}
}
