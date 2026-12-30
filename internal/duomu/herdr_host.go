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
	"runtime"
	"strconv"
	"strings"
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
	herdrHostMisses   = 3 // a live handoff leaves the socket missing for a moment
	herdrHostCooldown = 30 * time.Second
	herdrHostTimeout  = 10 * time.Second
)

type herdrHost struct {
	dial    func() error
	start   func()
	changed func() bool // a new duomu is in place of the running one
	update  func()      // becomes that duomu; returns only on failure
	now     func() time.Time

	misses    int
	lastStart time.Time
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
		start: func() {
			bin := findBin("herdr", home)
			if bin == "" {
				log.Print("herdr-host: herdr is not installed")
				return
			}
			startHerdrDirectly(bin, home)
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
	if !herdrNotListening(h.dial()) {
		h.misses = 0
		return
	}
	h.misses++
	if h.misses < herdrHostMisses || h.now().Sub(h.lastStart) < herdrHostCooldown {
		return
	}
	h.lastStart = h.now()
	h.start()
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

// herdrHostRunning reports whether launchd runs herdr-host on this Mac. It
// then starts herdr; herdr started by anyone else would miss the permission.
var herdrHostRunning = func() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), herdrHostTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+herdrHostLabel).Output()
	return err == nil && strings.Contains(string(out), "state = running")
}
