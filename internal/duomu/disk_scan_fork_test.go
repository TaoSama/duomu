package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDiskScanForkMatchesSequentialWalk(t *testing.T) {
	home := t.TempDir()
	for i := range 12 {
		for j := range 6 {
			dir := filepath.Join(home, fmt.Sprintf("branch-%02d", i), fmt.Sprintf("leaf-%d", j))
			if j%3 == 0 {
				dir = filepath.Join(dir, ".ssh")
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "file"), make([]byte, 4096*(i+j+1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	walk := func(slots chan struct{}) diskUpdate {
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
		walk := diskWalk{
			ctx: t.Context(), base: home, rootDir: dir, bulk: diskCanReadBulk(dir), folder: folder,
			scope: &diskScanScope{dev: uint64(info.Dev), slots: slots}, next: time.Now(), sample: func() {},
		}
		if slots != nil {
			slots <- struct{}{} // The walker's own slot.
			_, walk.task = newDiskTask(t.Context(), slots, home, false)
		}
		walk.walk(dir, folder, 0, info.Ino)
		if slots != nil && len(slots) != 1 {
			t.Fatalf("%d slots held after the walk", len(slots))
		}
		return walk.update(0, true)
	}

	sequential := walk(nil)
	for range 3 {
		if forked := walk(make(chan struct{}, 4)); !reflect.DeepEqual(forked, sequential) {
			t.Fatalf("forked walk differs\nforked:     %+v\nsequential: %+v", forked, sequential)
		}
	}
	if sequential.counts.Files != 48 {
		t.Fatalf("counted %d public files", sequential.counts.Files)
	}
}

func TestDiskScanSlotsFollowDescriptorLimit(t *testing.T) {
	for _, tc := range []struct {
		limit uint64
		want  int
	}{{0, 1}, {192, 1}, {256, 2}, {1 << 20, diskScanWorkers}} {
		if got := diskSlotsForLimit(tc.limit); got != tc.want {
			t.Errorf("limit %d: %d slots, want %d", tc.limit, got, tc.want)
		}
	}
}

func TestDiskScanSamplesIncludeUnjoinedForks(t *testing.T) {
	for _, private := range []bool{false, true} {
		parent := &diskFolder{diskEntry: diskEntry{Name: "home", Path: "/home", Dir: true}}
		child := &diskFolder{diskEntry: diskEntry{Name: "large", Path: "/home/large", Dir: true}, private: private}
		fork := &diskTask{folder: child}
		fork.publish(diskEntry{Name: "large", Path: "/home/large", Bytes: 4096, Dir: true}, diskReport{Files: 3})
		parent.forks = append(parent.forks, fork)

		entry := parent.entry()
		walk := diskWalk{folder: parent}
		if entry.Bytes != 4096 || walk.progress().Files != 3 || len(entry.Children) != 1 {
			t.Fatalf("private=%v: sample missed the fork: %+v", private, entry)
		}
		if shown := entry.Children[0].Path != ""; shown == private {
			t.Fatalf("private=%v: fork child shown as %+v", private, entry.Children[0])
		}
	}
}
