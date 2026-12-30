package duomu

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const standbyPullChildEnv = "DUOMU_TEST_STANDBY_PULL_CHILD"

func standbyLeftovers(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, haStandbySubdir, ".tmp-pull-*"))
	must(t, err)
	return files
}

// A standby killed while it receives a snapshot leaves half of it behind. The
// next start removes that, but not while the snapshot is still being written.
func TestHAStandbyRemovesTheSnapshotOfAKilledPull(t *testing.T) {
	if dir := os.Getenv(standbyPullChildEnv); dir != "" {
		sp := &Super{dir: dir}
		must(t, sp.acquireHubLiveLock()) // as every running hub does
		defer sp.releaseHubLiveLock()    // keeps it, and with it the lock, from being collected
		m := newHAManager(nil, nil, dir, HAOptions{Standby: true, PeerToken: "peer"})
		to, err := ensureNoSymlinkSubdir(dir, haStandbySubdir)
		must(t, err)
		_, err = m.pullSnapshotToFile(t.Context(), os.Getenv("DUOMU_TEST_PRIMARY"), "peer", "", 0, to)
		t.Fatalf("the pull ended: %v", err)
	}
	const half = 5 << 20
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(haRouterCapabilityHeader, haRouterCapability)
		w.Write(make([]byte, half))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer s.Close()
	dir := t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestHAStandbyRemovesTheSnapshotOfAKilledPull$")
	child.Env = append(os.Environ(), standbyPullChildEnv+"="+dir, "DUOMU_TEST_PRIMARY="+s.URL)
	must(t, child.Start())
	defer child.Process.Kill()
	waitFor(t, "half a snapshot", func() bool {
		files := standbyLeftovers(t, dir)
		return len(files) == 1 && fileSizeOrZero(files[0]) == half
	})

	removeStandbyLeftovers(dir)
	if n := len(standbyLeftovers(t, dir)); n != 1 {
		t.Fatalf("%d files of the pull that is running, want 1", n)
	}
	must(t, child.Process.Kill())
	_ = child.Wait() // killed
	removeStandbyLeftovers(dir)
	if left := standbyLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("still there: %v", left)
	}
}

func TestHAStandbyKeepsWhatIsNoLeftover(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, haStandbySubdir)
	must(t, os.MkdirAll(filepath.Join(in, ".tmp-pull-77"), 0o700))
	keep := []string{
		"herd.db.snap", "herd.db.snap-wal", "uploads.json", "crash-rev.db", "tmp-pull-1", "herd.db.tmp-pull-1",
		".tmp-pull-", ".tmp-pull-12.bak", ".tmp-pull-x1", ".tmp-snap-12-journal", ".tmp-gen-12", ".tmp-pull-77/.tmp-pull-1",
	}
	gone := []string{".tmp-snap-12", ".tmp-pull-4013337531"}
	for _, name := range append(gone, keep...) {
		must(t, os.WriteFile(filepath.Join(in, name), []byte(name), 0o600))
	}
	outside := filepath.Join(dir, ".tmp-pull-5")
	must(t, os.WriteFile(outside, []byte("backup"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(in, ".tmp-pull-6")))

	removeStandbyLeftovers(dir)

	for _, name := range keep {
		if b, err := os.ReadFile(filepath.Join(in, name)); err != nil || !bytes.Equal(b, []byte(name)) {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	for _, name := range gone {
		if _, err := os.Lstat(filepath.Join(in, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(in, ".tmp-pull-6")); err != nil {
		t.Errorf("the link: %v", err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "backup" {
		t.Errorf("behind the link: %q, %v", b, err)
	}
}
