package duomu

import (
	"bytes"
	"cmp"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
		held  int     // ticks a herdr server keeps the socket open
		check error   // looking for that server failed
		want  int
	}{
		{name: "running herdr is left alone", dials: []error{nil, nil, nil, nil, nil}},
		{name: "socket missing during a handoff", dials: []error{nil, syscall.ENOENT, syscall.ENOENT, nil, nil}},
		{name: "slow handoff", dials: append(slices.Repeat([]error{syscall.ENOENT}, 15), nil), held: 15},
		{name: "server gone after a failed handoff", dials: slices.Repeat([]error{gone}, 12), held: 10, want: 1},
		{name: "can't look for the server", dials: slices.Repeat([]error{gone}, 6), check: errors.New("lsof failed")},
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
				held:    func() (bool, error) { return i < tc.held, tc.check },
				start:   func() error { starts++; return nil },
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
		start:   func() error { t.Fatal("started a second herdr"); return nil },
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
	was := herdrHostInstalled
	t.Cleanup(func() { herdrHostInstalled = was })
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no systemd-run: Linux falls back to a direct start
	started := filepath.Join(dir, "herdr.args")
	bin := writeHerdrTestCommand(t, dir, "herdr", "printf '%s\\n' \"$@\" > herdr.args\n")

	wasGrace := herdrHostGrace
	t.Cleanup(func() { herdrHostGrace = wasGrace })
	herdrHostGrace = time.Hour // never reach the real launchctl
	herdrHostInstalled = func(string) bool { return true }
	if !launchHerdrServer(bin, dir) {
		t.Fatal("caller must wait for the herdr that herdr-host starts")
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(started); !os.IsNotExist(err) {
		t.Fatalf("started a second herdr next to herdr-host: %v", err)
	}

	herdrHostInstalled = func(string) bool { return false }
	if !launchHerdrServer(bin, dir) {
		t.Fatal("herdr server did not start")
	}
	waitUntil(t, 5*time.Second, func() bool {
		args, err := os.ReadFile(started)
		return err == nil && string(args) == "server\n"
	})
}

// The old server of a live handoff: its socket file is gone, the socket isn't.
func TestHerdrHoldsHelper(t *testing.T) {
	socket := os.Getenv("DUOMU_TEST_HELD_SOCKET")
	if socket == "" {
		t.Skip("run by TestHerdrHoldsSeesServerWithoutSocketFile")
	}
	if _, err := net.Listen("unix", socket); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket+".ready", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

func TestHerdrHoldsSeesServerWithoutSocketFile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("herdr-host is macOS-only")
	}
	dir, err := os.MkdirTemp("/private/tmp", "herdr-host") // short: socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, socket := filepath.Join(dir, "herdr"), filepath.Join(dir, "herdr.sock")
	if err := os.Link(self, bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestHerdrHoldsHelper$")
	cmd.Env = append(os.Environ(), "DUOMU_TEST_HELD_SOCKET="+socket)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() { cmd.Process.Kill(); cmd.Wait() }
	t.Cleanup(stop)
	waitUntil(t, 20*time.Second, func() bool { _, err := os.Stat(socket + ".ready"); return err == nil })

	check := func(path string, want bool) {
		t.Helper()
		if held, err := herdrHolds(path); err != nil || held != want {
			t.Fatalf("herdrHolds(%s) = %v, %v, want %v", path, held, err, want)
		}
	}
	check(socket, true)
	check(strings.TrimPrefix(socket, "/private"), true)
	check(filepath.Join(dir, "other.sock"), false)
	stop()
	check(socket, false)
}

func TestHerdrHostOwnsHerdrWhileItsPlistExists(t *testing.T) {
	home := t.TempDir()
	if herdrHostPlistExists(home) {
		t.Fatal("counted as set up without a plist")
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", herdrHostLabel+".plist")
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plist, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !herdrHostPlistExists(home) { // however long launchd takes to load it
		t.Fatal("not counted as set up")
	}
	if err := os.Remove(plist); err != nil {
		t.Fatal(err)
	}
	if herdrHostPlistExists(home) {
		t.Fatal("still counted as set up after removal")
	}
}

func TestReviveHerdrHost(t *testing.T) {
	was := launchctl
	t.Cleanup(func() { launchctl = was; herdrHostTrouble.Store("") })
	failed := errors.New("exit status 5")
	for _, tc := range []struct {
		name      string
		dial      error
		loaded    []bool // at each `launchctl print`
		bootstrap error
		want      string // launchctl commands
		trouble   bool
	}{
		{name: "herdr came up", want: ""},
		{name: "not loaded", dial: syscall.ENOENT, loaded: []bool{false}, want: "print bootstrap"},
		{name: "disabled", dial: syscall.ENOENT, loaded: []bool{false, false}, bootstrap: failed, want: "print bootstrap print", trouble: true},
		{name: "loaded late at login", dial: syscall.ENOENT, loaded: []bool{true}, want: "print"},
		{name: "loaded in between", dial: syscall.ECONNREFUSED, loaded: []bool{false, true}, bootstrap: failed, want: "print bootstrap print"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			prints := 0
			launchctl = func(args ...string) error {
				calls = append(calls, args[0])
				if args[0] == "bootstrap" {
					return tc.bootstrap
				}
				prints++
				if !tc.loaded[prints-1] {
					return errors.New("exit status 113")
				}
				return nil
			}
			herdrHostTrouble.Store("from before")
			reviveHerdrHost("/home/user", func() error { return tc.dial })
			if got := strings.Join(calls, " "); got != tc.want {
				t.Fatalf("launchctl %q, want %q", got, tc.want)
			}
			err := withHerdrHostTrouble(syscall.ENOENT)
			if !herdrNotListening(err) || strings.Contains(err.Error(), "登录项") != tc.trouble || strings.Contains(err.Error(), "Login Items") != tc.trouble || strings.Contains(err.Error(), "from before") {
				t.Fatalf("dial error = %v, want a hint: %v", err, tc.trouble)
			}
		})
	}
}

func TestMacInstallerSetsUpHerdrHostWithoutTouchingHerdr(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		hostLoaded string // exit status of `launchctl print` for herdr-host
		bootstrap  string // exit status of `launchctl bootstrap` for it
		args       []string
		oldDuomu   bool // the given duomu has no herdr-host
		herdrDown  bool
		hadPlist   bool
		wantLoad   bool
		wantPlist  bool
	}{
		{name: "first install", mode: "node", hostLoaded: "113", wantLoad: true, wantPlist: true},
		{name: "hub", mode: "hub", hostLoaded: "113", wantLoad: true, wantPlist: true},
		{name: "reinstall keeps the running host", mode: "node", hostLoaded: "0", hadPlist: true, wantPlist: true},
		{name: "unknown state", mode: "node", hostLoaded: "5"},
		{name: "host can't be loaded", mode: "node", hostLoaded: "113", bootstrap: "5", wantLoad: true},
		{name: "herdr on another socket", mode: "node", hostLoaded: "113", args: []string{"--socket", "/tmp/other.sock"}, herdrDown: true},
		{name: "back to an older duomu", mode: "node", hostLoaded: "0", oldDuomu: true, hadPlist: true},
		{name: "binary only", hostLoaded: "113"},
		{name: "binary only keeps the running host", hostLoaded: "0", herdrDown: true, hadPlist: true, wantPlist: true},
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
			build := writeHerdrTestCommand(t, home, "duomu-build", "[ \"$1\" != herdr-host ] || exit "+map[bool]string{false: "0", true: "2"}[tc.oldDuomu]+"\nprintf 'duomu test\\n'\n")
			plistPath := filepath.Join(home, "Library", "LaunchAgents", herdrHostLabel+".plist")
			if tc.hadPlist {
				if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(plistPath, []byte("old"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeHerdrTestCommand(t, bin, "uname", "case \"$1\" in -m) echo arm64 ;; *) echo Darwin ;; esac\n")
			writeHerdrTestCommand(t, bin, "herdr", "printf 'herdr %s\\n' \"$*\" >> \"$HOME/launchctl.log\"\nprintf 'status: "+map[bool]string{false: "running", true: "not running"}[tc.herdrDown]+"\\n'\n")
			writeHerdrTestCommand(t, bin, "launchctl", `
printf '%s\n' "$*" >> "$HOME/launchctl.log"
[ "$1" != print ] || exit `+tc.hostLoaded+`
case "$*" in bootstrap*herdr-host*) exit `+cmp.Or(tc.bootstrap, "0")+" ;; esac\n")
			writeHerdrTestCommand(t, bin, "go", "touch \"$HOME/built\"\nexit 1\n") // a given binary is never rebuilt

			args := []string{"../../docs/install.sh"}
			if tc.mode != "" {
				args = append(append(args, tc.mode), tc.args...)
			}
			cmd := exec.Command("/bin/sh", args...)
			cmd.Env = append(os.Environ(),
				"HOME="+home, "PATH="+bin+":/usr/bin:/bin", "TMPDIR="+home,
				"DUOMU_BINARY="+build, "DUOMU_BIN_DIR="+bin,
				"DUOMU_NO_HERDR=", "DUOMU_NO_INTEGRATION=1", "DUOMU_NO_OPEN=1", "DUOMU_DRY_SERVICE=",
			)
			if out, err := cmd.CombinedOutput(); err != nil { // node and hub install whatever happens to herdr-host
				t.Fatalf("install: %v\n%s", err, out)
			}
			want, _ := os.ReadFile(build)
			if got, err := os.ReadFile(filepath.Join(bin, "duomu")); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("installed another binary than the given one: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, "built")); err == nil {
				t.Fatal("rebuilt the given binary")
			}

			calls, _ := os.ReadFile(filepath.Join(home, "launchctl.log"))
			loaded := regexp.MustCompile(`bootstrap .*herdr-host`).Match(calls)
			if loaded != tc.wantLoad {
				t.Fatalf("herdr-host loaded = %v, want %v:\n%s", loaded, tc.wantLoad, calls)
			}
			if regexp.MustCompile(`bootout .*herdr-host`).Match(calls) {
				t.Fatalf("unloaded herdr-host:\n%s", calls)
			}
			if tc.mode != "" {
				host, main := strings.Index(string(calls), herdrHostLabel), regexp.MustCompile(`bootstrap .*com\.duomu\.`+tc.mode).FindIndex(calls)
				if main == nil || host > main[0] {
					t.Fatalf("%s must start, after herdr-host:\n%s", tc.mode, calls)
				}
				if herdr := strings.Index(string(calls), "herdr status"); herdr >= 0 && herdr < main[0] { // it may hang
					t.Fatalf("%s waited for herdr:\n%s", tc.mode, calls)
				}
			}
			plist, err := os.ReadFile(plistPath)
			if (err == nil) != tc.wantPlist {
				t.Fatalf("herdr-host plist: err = %v, want one = %v", err, tc.wantPlist)
			}
			if tc.wantPlist && tc.mode != "" {
				for _, want := range []string{
					"<string>" + filepath.Join(bin, "duomu") + "</string>\n    <string>herdr-host</string>",
					"<key>KeepAlive</key><true/>",
					"<key>ProcessType</key><string>Interactive</string>",
				} {
					if !strings.Contains(string(plist), want) {
						t.Fatalf("plist lacks %q:\n%s", want, plist)
					}
				}
				node, err := os.ReadFile(filepath.Join(home, "Library", "LaunchAgents", "com.duomu."+tc.mode+".plist"))
				if err != nil || !strings.Contains(string(node), "<string>Background</string>") {
					t.Fatalf("main service changed: %v\n%s", err, node)
				}
			}
			if strings.Contains(string(calls), "herdr server") {
				t.Fatalf("installer started or stopped herdr itself:\n%s", calls)
			}
		})
	}
}
