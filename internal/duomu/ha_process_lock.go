package duomu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	hubProcessLockFile = ".hub-process.lock"
	hubProcessLockWait = 15 * time.Second // the hub from before a restart may still be on its way out
)

// lockHubProcess makes this the only hub process on dir. It holds until the
// returned file is closed, or the process ends in whatever way.
func lockHubProcess(dir string, wait time.Duration) (*os.File, error) {
	path := filepath.Join(dir, hubProcessLockFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("another hub runs on %s: %w", dir, err)
		}
	}
}

// sinceBoot goes on while the machine sleeps, unlike the clock of time.Since.
func sinceBoot() time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(haClock, &ts); err != nil {
		panic(fmt.Sprintf("read the clock: %v", err)) // both systems have it
	}
	return time.Duration(ts.Nano())
}
