package duomu

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Endpoint security agents make each open and directory read wait on a
// user-space client, so throughput on Macs scales with outstanding requests.
const diskScanWorkers = 8

// diskDirAtPath confirms that dir still sits at rel below root by asking the
// kernel for both current paths. Any mismatch, including aliases the kernel
// spells differently, falls back to reopening the chain from root.
func diskDirAtPath(root, dir *os.File, rel string) bool {
	rootPath, ok := diskFilePath(root)
	if !ok {
		return false
	}
	dirPath, ok := diskFilePath(dir)
	return ok && dirPath == filepath.Join(rootPath, rel)
}

// Reading these asks the person for permission the first time. Scanning
// them as their own roots keeps a prompt from stalling all of ~/Library.
var diskPrivacyRoots = []diskRoot{
	{"Library/Mobile Documents", "personal"}, {"Library/CloudStorage", "personal"},
	{"Library/Group Containers", "appdata"},
	{"Library/Containers/com.apple.CloudPhotosConfiguration", "appdata"},
}

func diskPlatformRoots(home string) []diskRoot {
	roots := make([]diskRoot, 0, len(diskPrivacyRoots))
	for _, root := range diskPrivacyRoots {
		roots = append(roots, diskRoot{filepath.Join(home, root.path), root.category})
	}
	return roots
}

// File providers evict directories as dataless placeholders. Reading their
// entries asks the provider to materialize them.
func diskDataless(info *unix.Stat_t) bool { return info.Flags&unix.SF_DATALESS != 0 }

func diskFilePath(file *os.File) (string, bool) {
	var buf [unix.PathMax]byte
	_, _, errno := syscall.Syscall(unix.SYS_FCNTL, file.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	return unix.ByteSliceToString(buf[:]), errno == 0
}

func diskCanReadBulk(dir *os.File) bool {
	var fs unix.Statfs_t
	return unix.Fstatfs(int(dir.Fd()), &fs) == nil && unix.ByteSliceToString(fs.Fstypename[:]) == "apfs"
}

var diskBulkBuffers = sync.Pool{New: func() any { return new([diskBulkBufferSize]byte) }}

func (w *diskWalk) readDir(dir *os.File, folder *diskFolder, depth int, inode uint64) {
	if !w.bulk {
		w.readDirNames(dir, folder, depth, inode)
		return
	}
	buf := diskBulkBuffers.Get().(*[diskBulkBufferSize]byte)
	defer diskBulkBuffers.Put(buf)

	first := true
	fail := func(err error) {
		if first {
			w.readDirFallback(dir, folder, depth, inode)
		} else {
			w.counts.skip(folder.Path, err, folder.private)
		}
	}
	for w.ctx.Err() == nil {
		count, err := readDiskBulk(int(dir.Fd()), buf[:])
		if err != nil {
			fail(err)
			return
		}
		// Check the anchoring after the read so an empty last batch costs nothing.
		if count == 0 || !w.verifyDir(dir, folder, inode) {
			return
		}
		data := buf[:]
		for range count {
			name, info, valid, rest, err := nextDiskBulk(data)
			if err != nil {
				fail(err)
				return
			}
			first = false
			data = rest
			var stat *unix.Stat_t
			if valid {
				stat = &info
			}
			if !w.collectChild(dir, folder, depth, name, stat) {
				return
			}
		}
	}
}

// readDirFallback reopens the directory for a fresh cursor. Mixing
// getattrlistbulk and readdir on an open directory description has undefined
// behavior.
func (w *diskWalk) readDirFallback(dir *os.File, folder *diskFolder, depth int, inode uint64) {
	if w.ctx.Err() != nil {
		return
	}
	fallback, err := openDiskChild(dir, ".")
	if err != nil {
		w.counts.skip(folder.Path, err, folder.private)
		return
	}
	defer closeDiskDir(fallback)
	w.readDirNames(fallback, folder, depth, inode)
}

// openDiskChildWithin opens name below parent and waits up to wait. If the
// open is still pending, usually on a privacy check, it returns the channel
// that delivers the result.
// The open uses its own copy of parent, which the caller may close meanwhile.
func openDiskChildWithin(parent *os.File, name string, wait time.Duration) (diskOpened, <-chan diskOpened) {
	dup, err := diskDupDir(parent)
	if err != nil {
		return diskOpened{err: err}, nil
	}
	result := make(chan diskOpened, 1)
	go func() {
		dir, err := openDiskChild(dup, name)
		closeDiskDir(dup)
		result <- diskOpened{dir, err}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case opened := <-result:
		return opened, nil
	case <-timer.C:
		return diskOpened{}, result
	}
}
