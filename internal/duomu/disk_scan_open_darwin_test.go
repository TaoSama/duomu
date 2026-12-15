package duomu

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const diskSlowOpen = 400 * time.Millisecond

// slowDiskOpen makes opening a directory with the given name take d, like an
// open waiting on a macOS privacy check that eventually returns.
func slowDiskOpen(t *testing.T, name string, d time.Duration) {
	t.Helper()
	hookDiskOpen()
	diskOpenMu.Lock()
	diskOpenDelays[name] = d
	diskOpenMu.Unlock()
	t.Cleanup(func() {
		diskOpenMu.Lock()
		delete(diskOpenDelays, name)
		diskOpenMu.Unlock()
	})
}

// Each slow open waits on its own, so many of them cost about one wait
// instead of queueing behind the slots or behind their parent's listing.
func TestDiskScanOverlapsSlowOpens(t *testing.T) {
	for _, tc := range []struct {
		name   string
		layout func(i int) string
		slow   func(i int) string
	}{
		{"nested", func(i int) string { return fmt.Sprintf("Containers/app%02d/Data/file", i) }, func(int) string { return "Data" }},
		{"jobs", func(i int) string { return fmt.Sprintf("private%02d/file", i) }, func(i int) string { return fmt.Sprintf("private%02d", i) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			const dirs = 24
			files := []string{"plain/file"}
			for i := range dirs {
				files = append(files, tc.layout(i))
				slowDiskOpen(t, tc.slow(i), diskSlowOpen)
			}
			writeDiskFixture(t, home, files...)
			start := time.Now()
			report, err := scanDisk(t.Context(), home, []diskRoot{{home, "personal"}}, func(diskReport) {})
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			if report.Files != dirs+1 || report.Skipped != 0 {
				t.Fatalf("files=%d skipped=%d unreadable=%v", report.Files, report.Skipped, report.Unreadable)
			}
			// Waiting in turn on the slots alone would take three waits.
			if limit := 2 * diskSlowOpen; elapsed > limit {
				t.Fatalf("scan took %v for %d slow opens, want under %v", elapsed, dirs, limit)
			}
		})
	}
}

// With room for one slow open, the others wait in their parent, and every
// helper gives its place back once its walk ends.
func TestDiskScanBoundsSlowOpenHelpers(t *testing.T) {
	home := t.TempDir()
	const dirs = 4
	var files []string
	for i := range dirs {
		files = append(files, fmt.Sprintf("app%d/Data/file", i))
	}
	writeDiskFixture(t, home, files...)
	slowDiskOpen(t, "Data", 100*time.Millisecond)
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
	scope := &diskScanScope{dev: uint64(info.Dev), slots: make(chan struct{}, 2), opening: make(chan struct{}, 1)}
	scope.slots <- struct{}{}
	walk := diskWalk{ctx: t.Context(), base: home, rootDir: dir, bulk: diskCanReadBulk(dir), folder: folder,
		scope: scope, next: time.Now(), sample: func() {}}
	_, walk.task = newDiskTask(t.Context(), scope.slots, home, false)
	walk.walk(dir, folder, 0, info.Ino)
	if walk.counts.Files != dirs || walk.counts.Skipped != 0 {
		t.Fatalf("files=%d skipped=%d", walk.counts.Files, walk.counts.Skipped)
	}
	if len(scope.opening) != 0 || len(scope.slots) != 1 {
		t.Fatalf("after the walk: %d slow-open places and %d slots held", len(scope.opening), len(scope.slots))
	}
}

func TestDiskPendingOpensFollowDescriptorLimit(t *testing.T) {
	for _, tc := range []struct {
		limit uint64
		want  int
	}{{0, 0}, {128, 0}, {256, 10}, {1 << 20, diskPendingOpens}} {
		if got := diskPendingForLimit(tc.limit); got != tc.want {
			t.Errorf("limit %d: %d pending opens, want %d", tc.limit, got, tc.want)
		}
	}
}

// A slow open that ran out of descriptors stops forking and is retried, like
// one that failed inline, instead of being reported unreadable.
func TestDiskScanRetriesSlowOpenOutOfDescriptors(t *testing.T) {
	home := t.TempDir()
	writeDiskFixture(t, home, "app/Data/file", "plain/file")
	slowDiskOpen(t, "Data", diskSlowOpen)
	diskOpenMu.Lock()
	diskOpenFails["Data"] = unix.EMFILE
	diskOpenMu.Unlock()
	t.Cleanup(func() {
		diskOpenMu.Lock()
		delete(diskOpenFails, "Data")
		diskOpenMu.Unlock()
	})
	report, err := scanDisk(t.Context(), home, []diskRoot{{home, "personal"}}, func(diskReport) {})
	if err != nil {
		t.Fatal(err)
	}
	if report.Files != 2 || report.Skipped != 0 {
		t.Fatalf("files=%d skipped=%d unreadable=%v", report.Files, report.Skipped, report.Unreadable)
	}
}
