package duomu

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDiskScanKeepsSensitiveDirectoryBytesAnonymous(t *testing.T) {
	home := t.TempDir()
	sensitive := []string{
		".ssh", ".gnupg", ".credentials", ".aws", ".kube", ".password-store",
		".config/op", "Library/Keychains", "workspace/backup/.SSH",
	}
	var protectedBytes uint64
	for _, path := range sensitive {
		dir := filepath.Join(home, path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "private-filename")
		if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{file, dir} {
			var info unix.Stat_t
			if err := unix.Lstat(name, &info); err != nil {
				t.Fatal(err)
			}
			protectedBytes += diskEntryForStat(name, &info).Bytes
		}
	}

	assertAnonymous := func(v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range append(sensitive, "private-filename") {
			if strings.Contains(string(raw), name) {
				t.Fatalf("sensitive name %q was serialized", name)
			}
		}
	}
	report, err := scanDisk(t.Context(), home, []diskRoot{{home, "personal"}}, func(p diskReport) { assertAnonymous(p) })
	if err != nil {
		t.Fatal(err)
	}
	assertAnonymous(report)
	if len(report.Groups) != 1 || report.Files != 0 {
		t.Fatalf("sensitive files leaked into the public file count: %+v", report)
	}
	var anonymous func(diskEntry) uint64
	anonymous = func(entry diskEntry) uint64 {
		if entry.Name == "其他" && entry.Path == "" {
			return entry.Bytes
		}
		var total uint64
		for _, child := range entry.Children {
			total += anonymous(child)
		}
		return total
	}
	if got := anonymous(report.Groups[0].diskEntry); got < protectedBytes {
		t.Fatalf("anonymous buckets total %d, want at least %d", got, protectedBytes)
	}

	private := &diskFolder{private: true, diskEntry: diskEntry{Path: filepath.Join(home, ".ssh"), Bytes: 4096},
		active: &diskFolder{private: true, diskEntry: diskEntry{Path: "private-filename", Bytes: 8192}},
	}
	w := diskWalk{folder: private, job: diskJob{homeChild: true}}
	w.counts.skip(filepath.Join(home, ".ssh/private-filename"), fs.ErrPermission, true)
	update := w.update(0, false)
	assertAnonymous(update.entry)
	a := diskAggregate{groups: [len(diskCategories)]diskGroup{{Category: "personal"}}}
	a.accept(update)
	progress := a.snapshot(false)
	assertAnonymous(progress)
	if progress.Groups[0].Bytes != 12288 || progress.Files != 0 || progress.Skipped != 1 || len(progress.Unreadable) != 0 {
		t.Fatalf("unexpected active scan: %+v", progress)
	}
	a.accept(w.update(0, true))
	if out := a.snapshot(true); out.Groups[0].Bytes != 12288 || anonymous(out.Groups[0].diskEntry) != 12288 {
		t.Fatalf("unexpected final scan: %+v", out)
	}
}

func TestDiskScanSkipsKnownMountBeforeReading(t *testing.T) {
	realHome := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mount", "normal"} {
		dir := filepath.Join(home, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sample"), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDiskDir(root)
	dir, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer closeDiskDir(dir)
	var info unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &info); err != nil {
		t.Fatal(err)
	}
	mounts := diskScanMounts{home: home, realHome: realHome, points: map[string]bool{realHome: true, filepath.Join(realHome, "mount"): true}}
	mounts.homeMount = mounts.volume(home)
	roots := []diskRoot{{home, "personal"}, {filepath.Join(home, "mount"), "cache"}}
	scope := diskScanScope{dir: dir, dev: uint64(info.Dev), mounts: mounts, roots: map[string]bool{home: true, roots[1].path: true}}
	report := scope.scan(t.Context(), diskReport{At: time.Now(), Home: home}, diskEntryForStat(home, &info), roots, func(diskReport) {})
	var named []string
	for _, entry := range report.Groups[0].Children {
		if entry.Path != "" {
			named = append(named, entry.Name)
		}
	}
	if report.Files != 1 || len(named) != 1 || named[0] != "normal" || len(report.Groups) != 1 {
		t.Fatalf("mount contributed scan entries: %+v", report.Groups)
	}
}

func TestDiskScanDeadlinePrefersQueuedFinalSample(t *testing.T) {
	done := make(chan diskScanResult, 1)
	progress := make(chan diskReport, 1)
	progress <- diskReport{Files: 42}
	done <- diskScanResult{report: diskReport{Files: 43, TimedOut: true}}
	if got := diskResultAtDeadline(t.Context(), diskScanLimit, done, progress, diskReport{}); got.report.Files != 43 || !got.report.TimedOut {
		t.Fatalf("queued final sample was dropped: %+v", got)
	}
	if got := diskResultAtDeadline(t.Context(), diskScanLimit, done, progress, diskReport{}); got.report.Files != 42 || !got.report.TimedOut || got.report.Elapsed != diskScanLimit.Milliseconds() {
		t.Fatalf("deadline fallback did not take newest progress: %+v", got)
	}
	err := errors.New("filesystem failed")
	done <- diskScanResult{err: err}
	if got := diskResultAtDeadline(t.Context(), diskScanLimit, done, progress, diskReport{}); !errors.Is(got.err, err) {
		t.Fatalf("queued error was dropped: %v", got.err)
	}
}

func TestDiskScanBoundsHardLinkTable(t *testing.T) {
	scope := diskScanScope{inodes: make(map[uint64]struct{})}
	for i := uint64(0); i < diskInodeLimit; i++ {
		if count, limited := scope.countDiskInode(i); !count || limited {
			t.Fatalf("new inode %d was skipped before the limit", i)
		}
	}
	if count, limited := scope.countDiskInode(1); count || limited {
		t.Fatal("duplicate inode should be skipped without reaching the limit")
	}
	if count, limited := scope.countDiskInode(diskInodeLimit); count || !limited || len(scope.inodes) != diskInodeLimit {
		t.Fatal("new inode past the limit should stay uncounted and mark the sample partial")
	}
}

func TestDiskScanMapBudgetPrioritizesLargeBranches(t *testing.T) {
	makeChildren := func(n int) []diskEntry {
		return make([]diskEntry, n)
	}
	groups := []diskGroup{
		{Category: "personal", diskEntry: diskEntry{Bytes: 100, Children: []diskEntry{
			{Name: "small", Bytes: 4, Children: makeChildren(16)},
		}}},
		{Category: "cache", diskEntry: diskEntry{Bytes: 90, Children: []diskEntry{
			{Name: "big", Bytes: 90, Children: makeChildren(diskMapEntries - 2)},
		}}},
	}
	limitDiskEntries(groups)
	if len(groups[0].Children[0].Children) != 0 || len(groups[1].Children[0].Children) != diskMapEntries-2 {
		t.Fatal("the heap should retain the larger branch before the smaller one")
	}
}
