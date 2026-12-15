package duomu

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// Directory opens take well under a millisecond, while one waiting on a
	// macOS privacy check takes seconds and uses no disk. Past this wait the
	// walker moves on and the open finishes without holding a slot.
	diskOpenWait = 20 * time.Millisecond
	// Jobs waiting on such an open hold no slot, so more jobs than slots run
	// and the free slots keep reading.
	diskScanJobs = 4 * diskScanWorkers
	// A helper for a slow open holds a thread and up to diskOpenDescriptors
	// descriptors until its walk ends. Past this many, or past a quarter of
	// the descriptors left, the parent waits for the open itself. A Mac home
	// can have over 400 of them at once.
	diskPendingOpens    = 1024
	diskOpenDescriptors = 3
)

func diskPendingForLimit(limit uint64) int {
	if limit <= diskReservedDescriptors {
		return 0
	}
	return int(min((limit-diskReservedDescriptors)/4/diskOpenDescriptors, diskPendingOpens))
}

type diskOpened struct {
	dir *os.File
	err error
}

// openWaiting opens a job's root and gives the slot back while a slow open
// is pending. The heartbeat stops meanwhile, so an open that never returns
// is abandoned like any other stuck call.
func (w *diskWalk) openWaiting(parent *os.File, name string) (*os.File, error) {
	opened, pending := openDiskChildWithin(parent, name, diskOpenWait)
	if pending != nil {
		w.release()
		opened = <-pending
		w.acquire()
	}
	return opened.dir, opened.err
}

// forkOpening hands a directory whose open is still pending to a helper, so
// the parent keeps listing its siblings. The helper waits without a slot,
// takes one once the directory is open, and is joined like any other fork.
// It reports false when the parent has to wait for the open itself.
func (w *diskWalk) forkOpening(pending <-chan diskOpened, parent, folder *diskFolder, depth int, inode uint64) bool {
	if w.scope.forkOff.Load() || w.ctx.Err() != nil || w.task == nil {
		return false
	}
	select {
	case w.scope.opening <- struct{}{}:
	default:
		return false
	}
	root, ok := w.dupRoot()
	if !ok {
		<-w.scope.opening
		return false
	}
	w.spawn(parent, folder, w.scope.slots, false, root, func(helper *diskWalk) {
		defer func() { <-w.scope.opening }()
		opened := <-pending
		if errors.Is(opened.err, unix.EMFILE) {
			// Out of descriptors: stop forking and retry once a slot frees,
			// which means another walker finished and closed its own.
			w.scope.forkOff.Store(true)
			helper.acquire()
			opened.dir, opened.err = helper.reopen(folder)
		}
		if opened.err != nil {
			helper.counts.skip(folder.Path, opened.err, folder.private)
			return
		}
		defer closeDiskDir(opened.dir)
		helper.acquire()
		if helper.ctx.Err() == nil {
			helper.walk(opened.dir, folder, depth, inode)
		}
	})
	return true
}

// reopen opens folder again from the walk's root.
func (w *diskWalk) reopen(folder *diskFolder) (*os.File, error) {
	rel, inside := diskRelativePath(folder.Path, w.base)
	if !inside {
		return nil, unix.EMFILE
	}
	return openDiskParent(w.rootDir, rel, w.scope.dev, openDiskChild)
}

var diskOpenat = unix.Openat // Replaced in tests to simulate a blocked open.

// Only names from ReadDir or the fixed root list reach this function.
func openDiskChild(parent *os.File, name string) (*os.File, error) {
	fd, err := diskOpenat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func openDiskParent(home *os.File, rel string, device uint64, open func(*os.File, string) (*os.File, error)) (*os.File, error) {
	parent := home
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		child, err := open(parent, part)
		if parent != home {
			closeDiskDir(parent)
		}
		if err != nil {
			return nil, err
		}
		var info unix.Stat_t
		if err := unix.Fstat(int(child.Fd()), &info); err != nil || uint64(info.Dev) != device {
			closeDiskDir(child)
			if err != nil {
				return nil, err
			}
			return nil, unix.EXDEV
		}
		parent = child
	}
	return parent, nil
}
