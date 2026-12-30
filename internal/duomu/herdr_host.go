package duomu

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// macOS files a folder permission under the process at the top of the launch
// chain, for as long as that process lives. herdr-host is that process: it
// starts herdr and never leaves, so one permission given to duomu covers every
// pane, whichever tool runs there. When it exits, each tool asks for itself.

const (
	herdrHostCommand  = "herdr-host"
	herdrHostLabel    = "com.duomu.herdr-host"
	herdrHostPoll     = 2 * time.Second
	herdrHostMisses   = 3
	herdrHostCooldown = 30 * time.Second
	herdrHostTimeout  = 10 * time.Second
)

type herdrHost struct {
	dial    func() error
	held    func() (bool, error) // a herdr server still has the socket open
	start   func() error
	changed func() bool // a new duomu is in place of the running one
	update  func()      // becomes that duomu; returns only on failure
	now     func() time.Time

	misses    int
	lastStart time.Time
	trouble   string // last one logged
}

func runHerdrHost(args []string) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("herdr-host: %v", err)
	}
	fs := flag.NewFlagSet(herdrHostCommand, flag.ExitOnError)
	socket := fs.String("socket", defaultHerdrSocket(home), "herdr API socket to keep served")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: duomu herdr-host [flags]   start herdr and stay its parent (macOS background service)\n\n")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "duomu herdr-host: unexpected argument %q\n", fs.Arg(0))
		os.Exit(2)
	}
	if runtime.GOOS != "darwin" {
		fmt.Fprintln(os.Stderr, "duomu herdr-host: only needed on macOS")
		os.Exit(2)
	}
	if *socket != defaultHerdrSocket(home) {
		os.Setenv("HERDR_SOCKET_PATH", *socket)
	}
	exe, err := executablePath()
	if err != nil {
		log.Fatalf("herdr-host: %v", err)
	}
	h := &herdrHost{
		dial: func() error { return dialHerdrOnce(*socket) },
		held: func() (bool, error) { return herdrHolds(*socket) },
		start: func() error {
			bin := findBin("herdr", home)
			if bin == "" {
				return errors.New("not installed")
			}
			startHerdrDirectly(bin, home) // logs why it couldn't
			return nil
		},
		changed: binaryChanged(exe),
		update:  func() { execHerdrHost(exe) },
		now:     time.Now,
	}
	if h.dial() == nil {
		log.Print("herdr-host: herdr is already running, leaving it as it is")
	}
	for {
		h.tick()
		time.Sleep(herdrHostPoll)
	}
}

func (h *herdrHost) tick() {
	// macOS checks the running program against its file, so follow each update.
	if h.changed() {
		h.update()
	}
	if err := h.dial(); !herdrNotListening(err) {
		h.misses = 0
		h.note(err)
		return
	}
	h.misses++
	if h.misses < herdrHostMisses || h.now().Sub(h.lastStart) < herdrHostCooldown {
		return
	}
	held, err := h.held()
	if held {
		err = errors.New("its socket is gone but the server is still there, not starting another")
	}
	if err == nil {
		h.lastStart = h.now()
		err = h.start()
	}
	h.note(err)
}

// note logs what keeps herdr from being reached or started, once per change.
func (h *herdrHost) note(err error) {
	trouble := ""
	if err != nil {
		trouble = err.Error()
	}
	if trouble != "" && trouble != h.trouble {
		log.Printf("herdr-host: herdr: %s", trouble)
	}
	h.trouble = trouble
}

func dialHerdrOnce(socket string) error {
	c, err := net.DialTimeout("unix", socket, herdrHostPoll)
	if err == nil {
		c.Close()
	}
	return err
}

// herdrNotListening: the socket isn't there, or nobody listens on it. Other
// errors, such as a timeout, don't mean herdr is gone.
func herdrNotListening(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// binaryChanged reports each replacement of exe once.
func binaryChanged(exe string) func() bool {
	last, err := os.Stat(exe)
	if err != nil {
		log.Printf("herdr-host: %v", err)
	}
	return func() bool {
		fi, err := os.Stat(exe)
		if err != nil {
			return false // between two versions
		}
		same := sameFileSnapshot(last, fi)
		last = fi
		return !same
	}
}

// execHerdrHost keeps the process ID, and with it herdr and its permission. A
// duomu that can't run herdr-host (damaged, or older) would end this process.
func execHerdrHost(exe string) {
	if err := checkHerdrHostBinary(exe); err != nil {
		log.Printf("herdr-host: staying on %s, new duomu can't take over: %v", version, err)
		return
	}
	log.Printf("herdr-host: duomu was updated, switching from %s", version)
	err := syscall.Exec(exe, os.Args, append(os.Environ(), updatedEnv+"=1"))
	log.Printf("herdr-host: switch after update: %v", err) // only reached if exec failed
}

func checkHerdrHostBinary(exe string) error {
	ctx, cancel := context.WithTimeout(context.Background(), herdrHostTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, herdrHostCommand, "--help").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, firstLine(string(out)))
	}
	return nil
}

// herdrHolds reports whether a herdr server still has socket open. In a live
// handoff the old server deletes the file, then waits up to 30 seconds for the
// new one; a herdr started in between takes the socket from both.
func herdrHolds(socket string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), herdrHostTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-U", "-c", "herdr", "-Fn").Output()
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0) { // 1: nothing matched
		return false, fmt.Errorf("lsof: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if name, ok := strings.CutPrefix(line, "n"); ok && sameSocketPath(decodeLsofPath(name), socket) {
			return true, nil
		}
	}
	return false, nil
}

func sameSocketPath(a, b string) bool {
	if a == b {
		return true
	}
	if filepath.Base(a) != filepath.Base(b) {
		return false
	}
	da, errA := os.Stat(filepath.Dir(a))
	db, errB := os.Stat(filepath.Dir(b))
	return errA == nil && errB == nil && os.SameFile(da, db)
}

// herdrHostInstalled reports whether herdr-host is set up on this Mac. It then
// starts herdr; herdr started by anyone else would miss the permission. The
// file counts, not launchd's state: at login node may run well before launchd
// gets to herdr-host. Removing the file hands herdr back to node and hub.
var herdrHostInstalled = func(home string) bool {
	return runtime.GOOS == "darwin" && herdrHostPlistExists(home)
}

func herdrHostPlist(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", herdrHostLabel+".plist")
}

func herdrHostPlistExists(home string) bool {
	_, err := os.Stat(herdrHostPlist(home))
	return err == nil
}

// launchd may load herdr-host seconds after node at login.
var herdrHostGrace = 10 * time.Second

// herdrHostTrouble says why herdr-host isn't there to start herdr ("" if fine).
var herdrHostTrouble atomic.Value

func withHerdrHostTrouble(err error) error {
	if trouble, _ := herdrHostTrouble.Load().(string); trouble != "" {
		return fmt.Errorf("%w（%s）", err, trouble)
	}
	return err
}

var launchctl = func(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), herdrHostTimeout)
	defer cancel()
	return exec.CommandContext(ctx, "/bin/launchctl", args...).Run()
}

// reviveHerdrHost loads herdr-host when herdr is still down after launchd had
// time to do so. It never starts herdr itself: that would miss the permission.
func reviveHerdrHost(home string, dial func() error) {
	trouble := ""
	domain, plist := "gui/"+strconv.Itoa(os.Getuid()), herdrHostPlist(home)
	loaded := func() bool { return launchctl("print", domain+"/"+herdrHostLabel) == nil }
	if herdrNotListening(dial()) && !loaded() {
		// Fails when it is disabled, or when launchd got to it just now.
		if err := launchctl("bootstrap", domain, plist); err == nil {
			log.Print("herdr-host was not loaded: loaded it")
		} else if !loaded() {
			trouble = "herdr-host 没有运行，也加载不了，可能在系统设置的「登录项」里被停用。请重新允许它并重跑安装脚本，或删除 " + plist + " 改由 Duomu 直接启动 herdr" +
				" / herdr-host is not running and could not be loaded; it may be turned off in System Settings > Login Items. Allow it again and rerun the install script, or delete " + plist + " to have Duomu start herdr directly"
			log.Printf("herdr-host: %v: %s", err, trouble)
		}
	}
	herdrHostTrouble.Store(trouble)
}
