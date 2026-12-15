//go:build !darwin

package duomu

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const diskScanWorkers = 4

func diskCanReadBulk(*os.File) bool { return false }

func diskDataless(*unix.Stat_t) bool { return false }

func diskPlatformRoots(string) []diskRoot { return nil }

func diskDirAtPath(_, _ *os.File, _ string) bool { return false }

func (w *diskWalk) readDir(dir *os.File, folder *diskFolder, depth int, inode uint64) {
	w.readDirNames(dir, folder, depth, inode)
}

// Only macOS privacy checks keep an open waiting, so other systems open
// directly instead of paying for a helper goroutine on every directory.
func openDiskChildWithin(parent *os.File, name string, _ time.Duration) (diskOpened, <-chan diskOpened) {
	dir, err := openDiskChild(parent, name)
	return diskOpened{dir, err}, nil
}
