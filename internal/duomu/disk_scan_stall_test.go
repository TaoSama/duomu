package duomu

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var (
	diskOpenHook   sync.Once
	diskOpenMu     sync.Mutex
	diskOpenGates  = map[string]chan struct{}{}
	diskOpenDelays = map[string]time.Duration{}
	diskOpenFails  = map[string]error{} // returned once, after any delay
)

// Abandoned walkers outlive the test, so the hook stays installed and only
// the gates and delays change.
func hookDiskOpen() {
	diskOpenHook.Do(func() {
		open := diskOpenat
		diskOpenat = func(dirfd int, path string, flags int, mode uint32) (int, error) {
			diskOpenMu.Lock()
			gate, delay := diskOpenGates[path], diskOpenDelays[path]
			diskOpenMu.Unlock()
			if gate != nil {
				<-gate
			}
			if delay > 0 {
				time.Sleep(delay)
			}
			diskOpenMu.Lock()
			fail := diskOpenFails[path]
			delete(diskOpenFails, path)
			diskOpenMu.Unlock()
			if fail != nil {
				return -1, fail
			}
			return open(dirfd, path, flags, mode)
		}
	})
}

// blockDiskOpen makes opening a directory with the given name hang until the
// returned function is called, like an open waiting on a privacy prompt.
func blockDiskOpen(t *testing.T, name string) (release func()) {
	t.Helper()
	hookDiskOpen()
	gate := make(chan struct{})
	diskOpenMu.Lock()
	diskOpenGates[name] = gate
	diskOpenMu.Unlock()
	limit := diskStallLimit.Swap(int64(300 * time.Millisecond))
	var once sync.Once
	release = func() {
		once.Do(func() {
			diskOpenMu.Lock()
			delete(diskOpenGates, name)
			diskOpenMu.Unlock()
			close(gate)
		})
	}
	t.Cleanup(func() {
		release()
		diskStallLimit.Store(limit)
	})
	return release
}

func writeDiskFixture(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, file := range files {
		path := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("allocated"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func waitDiskPathReleased(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); diskPathStalled(path); {
		if time.Now().After(deadline) {
			t.Fatalf("%s still marked as stalled", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDiskScanAbandonsBlockedJob(t *testing.T) {
	home := t.TempDir()
	writeDiskFixture(t, home, "a/one", "b/two", "stuck/three")
	release := blockDiskOpen(t, "stuck")
	stuck := filepath.Join(home, "stuck")
	scan := func() diskReport {
		start := time.Now()
		report, err := scanDisk(t.Context(), home, []diskRoot{{home, "personal"}}, func(diskReport) {})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("scan waited %v on a blocked open", elapsed)
		}
		return report
	}

	report := scan()
	if report.Files != 2 || !slices.Contains(report.Unreadable, stuck) {
		t.Fatalf("blocked job: files=%d unreadable=%v", report.Files, report.Unreadable)
	}
	if !diskPathStalled(stuck) {
		t.Fatal("blocked job not remembered")
	}
	// The next scan skips the path at once instead of adding another walker.
	if report := scan(); report.Files != 2 || !slices.Contains(report.Unreadable, stuck) {
		t.Fatalf("repeat scan: files=%d unreadable=%v", report.Files, report.Unreadable)
	}
	release()
	waitDiskPathReleased(t, stuck)
	if report := scan(); report.Files != 3 || len(report.Unreadable) != 0 {
		t.Fatalf("after the prompt: files=%d unreadable=%v", report.Files, report.Unreadable)
	}
}

func TestDiskScanRemembersTheDirectoryThatBlocked(t *testing.T) {
	home := t.TempDir()
	writeDiskFixture(t, home, "Library/a/one", "Library/Group/two", "other/three")
	release := blockDiskOpen(t, "Group")
	group := filepath.Join(home, "Library", "Group")
	report, err := scanDisk(t.Context(), home, []diskRoot{{home, "personal"}}, func(diskReport) {})
	if err != nil {
		t.Fatal(err)
	}
	// Whether the job or a fork blocked, only the directory it blocked on is
	// reported and skipped next time, not the whole of Library.
	if !slices.Equal(report.Unreadable, []string{group}) || !diskPathStalled(group) || diskPathStalled(filepath.Join(home, "Library")) {
		t.Fatalf("unreadable=%v", report.Unreadable)
	}
	release()
	waitDiskPathReleased(t, group)
	if diskPathDeferred(filepath.Join(home, "Library")) {
		t.Fatal("Library stays deferred after the open returned")
	}
}

func TestDiskScanStalledPathsCountEachWalk(t *testing.T) {
	var paths diskPathSet
	paths.add("/home/x")
	paths.add("/home/x")
	paths.remove("/home/x")
	if !paths.has("/home/x") {
		t.Fatal("the first walk to return cleared a path another walk is stuck in")
	}
	paths.remove("/home/x")
	if paths.has("/home/x") || paths.any(func(string) bool { return true }) {
		t.Fatal("path stayed after every walk returned")
	}
}

func TestDiskScanAbandonsBlockedFork(t *testing.T) {
	home := t.TempDir()
	writeDiskFixture(t, home, "ok/one", "slow/inner/two", "slow/three")
	release := blockDiskOpen(t, "inner")
	dir, err := os.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDiskDir(dir)
	var info unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	folder := &diskFolder{diskEntry: diskEntryForStat(home, &info)}
	scope := &diskScanScope{dev: uint64(info.Dev), slots: make(chan struct{}, 8)}
	scope.slots <- struct{}{}
	walk := diskWalk{ctx: t.Context(), base: home, rootDir: dir, bulk: diskCanReadBulk(dir), folder: folder,
		scope: scope, next: time.Now(), sample: func() {}}
	_, walk.task = newDiskTask(t.Context(), scope.slots, home, false)
	start := time.Now()
	walk.walk(dir, folder, 0, info.Ino)
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("walk waited %v on a blocked fork", elapsed)
	}
	inner := filepath.Join(home, "slow", "inner")
	// Both subdirectories fork onto free slots. The blocked one keeps what it
	// counted before the open hung, and only the directory it hung on is
	// reported and remembered.
	if walk.counts.Files < 1 || walk.counts.Files > 2 || !slices.Equal(walk.counts.Unreadable, []string{inner}) {
		t.Fatalf("files=%d unreadable=%v", walk.counts.Files, walk.counts.Unreadable)
	}
	if !diskPathStalled(inner) || !diskPathDeferred(filepath.Join(home, "slow")) {
		t.Fatal("blocked directory not remembered")
	}
	if len(scope.slots) != 1 {
		t.Fatalf("%d slots held, want only the walker's: the blocked fork gives its slot back", len(scope.slots))
	}
	release()
	waitDiskPathReleased(t, inner)
	if len(scope.slots) != 1 || diskPathDeferred(inner) {
		t.Fatalf("%d slots held after the open returned", len(scope.slots))
	}
}

func TestDiskScanSchedulesStalledRootsLast(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"Pictures", "projects", "zeta"} {
		if err := os.Mkdir(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDiskDir(dir)
	cache := filepath.Join(home, ".cache")
	roots := []diskRoot{{home, "personal"}, {cache, "cache"}, {filepath.Join(home, ".npm"), "cache"}}
	scope := diskScanScope{dir: dir, roots: map[string]bool{}}
	for _, root := range roots {
		scope.roots[root.path] = true
	}
	scope.mounts.homeMount = scope.mounts.volume(home)
	stalled := []string{filepath.Join(home, "Pictures", "Photos Library"), cache}
	for _, path := range stalled {
		diskDeferredPaths.add(path)
	}
	t.Cleanup(func() {
		for _, path := range stalled {
			diskDeferredPaths.remove(path)
		}
	})
	jobs := make(chan diskJob)
	go func() {
		defer close(jobs)
		scope.schedule(t.Context(), home, roots, jobs, make(chan diskUpdate, 1))
	}()
	var order []string
	for job := range jobs {
		order = append(order, filepath.Base(job.path))
	}
	if len(order) != 5 || !slices.Contains(order[3:], "Pictures") || !slices.Contains(order[3:], ".cache") {
		t.Fatalf("stalled roots are not last: %v", order)
	}
}

func TestDiskScanWatchesForksOfAnAbandonedWalk(t *testing.T) {
	slots := make(chan struct{}, 2)
	slots <- struct{}{}
	_, job := newDiskTask(t.Context(), slots, "/home/lib", false)
	slots <- struct{}{}
	_, fork := newDiskTask(t.Context(), slots, "/home/lib/a", false)
	job.track(fork)
	stuck := "/home/lib/a/deep"
	fork.where.Store(&diskWhere{stuck, false})
	fork.beat.Store(time.Now().Add(-time.Hour).UnixNano())
	t.Cleanup(func() {
		if diskStalledPaths.has(stuck) {
			diskStalledPaths.remove(stuck)
			diskDeferredPaths.remove(stuck)
		}
	})

	// The job walker itself is stuck, so no join checks the fork.
	(&diskScanScope{}).watchOrphans(job)
	if len(slots) != 1 || !diskPathStalled(stuck) || !diskPathDeferred("/home/lib") {
		t.Fatalf("orphan fork: %d slots held, stalled=%v", len(slots), diskPathStalled(stuck))
	}
	if _, counts, ok := fork.abandonStalled(false); !ok || !slices.Equal(counts.Unreadable, []string{stuck}) {
		t.Fatalf("abandoned fork reports %v, %v", ok, counts.Unreadable)
	}
	fork.finish()
	if diskPathStalled(stuck) || diskPathDeferred("/home/lib") {
		t.Fatal("a fork that returned stayed registered")
	}
}
