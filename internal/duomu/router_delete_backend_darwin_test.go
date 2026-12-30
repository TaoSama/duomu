package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Darwin's fsnotify backend normally subscribes to every child of a
// directory. A notes folder should fit within even a small launchd FD limit.
func TestRouterDarwinWatchOpenDescriptors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "router")
	for i := range 2050 {
		writeTestFile(t, dir, fmt.Sprintf("memory/notes/%04d.md", i), []byte("note"))
	}
	t.Cleanup(func() { stopRouterDeletionWatch(dir) })
	fdCount := func() int {
		t.Helper()
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := fdCount()
	if got := readActualRemovals(t, dir); len(got) != 0 {
		t.Fatalf("unexpected initial removals: %v", got)
	}
	if diff := fdCount() - before; diff > 16 {
		t.Fatalf("watching three directories opened %d descriptors", diff)
	}
	const note = "memory/notes/1000.md"
	if err := os.Remove(filepath.Join(dir, note)); err != nil {
		t.Fatal(err)
	}
	if got := readActualRemovals(t, dir); len(got) != 1 || got[note] != uploadDigest([]byte("note")) {
		t.Fatalf("removed a single note, got %v", got)
	}
}

// Drive individual vnode notifications to exercise coalesced create/remove
// and replacement-directory races without relying on kernel scheduling.
func TestRouterDarwinWatchPinnedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "notes")
	writeTestFile(t, dir, "old.md", []byte("keep"))
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	d := &routerWatchedDir{file: f}
	if _, err := d.changes(); err != nil {
		t.Fatal(err)
	}
	fd := uint64(f.Fd())
	w := &routerDeleteBackend{dirs: map[uint64]*routerWatchedDir{fd: d}}
	// The inventory may also predate the watch. This name was never
	// present on the pinned directory and cannot become a tombstone.
	rememberRouterDeleteEntry(w, f, "stale.md")
	const name = "new.md"
	writeTestFile(t, dir, name, []byte("known"))
	rememberRouterDeleteEntry(w, f, name)
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	e := unix.Kevent_t{Ident: fd, Filter: unix.EVFILT_VNODE}
	if paths, err := w.removed(e); err != nil || len(paths) != 0 {
		t.Fatalf("no directory change: %v, %v", paths, err)
	}
	e.Fflags = unix.NOTE_WRITE
	if paths, err := w.removed(e); err != nil || len(paths) != 1 || paths[0] != filepath.Join(dir, name) {
		t.Fatalf("coalesced change: %v, %v", paths, err)
	}
	if err := os.Rename(dir, dir+"-previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if paths, err := w.removed(e); err != nil || len(paths) != 0 {
		t.Fatalf("replacement produced false removals: %v, %v", paths, err)
	}
}
