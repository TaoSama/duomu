package duomu

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// A different process must see SQLite's shared lock. F_GETLK ignores the
// calling process's own locks, so an in-process reader cannot catch the bug.
func TestHALiveFailbackLocks(t *testing.T) {
	if path := os.Getenv("DUOMU_TEST_LOCK_PATH"); path != "" {
		f, err := os.Open(path)
		must(t, err)
		defer f.Close()
		lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
		must(t, syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lock))
		if lock.Type == syscall.F_UNLCK {
			t.Fatal("no SQLite lock on herd.db")
		}
		return
	}
	r := newKeysRig(t)
	r.sync(t)
	check := func() {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHALiveFailbackLocks$")
		cmd.Env = append(os.Environ(), "DUOMU_TEST_LOCK_PATH="+filepath.Join(r.primary.dir, "herd.db"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("external lock probe: %v %s", err, out)
		}
	}
	check()
	r.failover(t, "drill")
	r.failover(t, "failback")
	check()
}
