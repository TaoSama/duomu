package duomu

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	diskReadBatch  = 128
	diskWorkerTick = 150 * time.Millisecond
)

var diskCategories = [...]string{"personal", "cache", "appdata", "apps"}

type diskScanScope struct {
	dir    *os.File
	dev    uint64
	roots  map[string]bool
	mounts diskScanMounts

	mu     sync.Mutex
	inodes map[uint64]struct{}
	ctx    context.Context
	// Each running walker holds a slot. Free slots take forked subdirectories.
	slots   chan struct{}
	opening chan struct{} // helpers for slow opens that have not finished
	forkOff atomic.Bool
}

type diskJob struct {
	path      string
	category  int
	homeChild bool
}

type diskUpdate struct {
	worker int
	job    diskJob
	entry  diskEntry
	counts diskReport
	done   bool
}

func scanDisk(ctx context.Context, home string, roots []diskRoot, progress func(diskReport)) (diskReport, error) {
	home = filepath.Clean(home)
	report := diskReport{At: time.Now(), Home: home}
	points, err := diskMountPoints()
	if err != nil {
		log.Printf("duomu: read disk mount points: %v", err)
	}
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return report, err
	}
	mounts := diskScanMounts{home: home, realHome: realHome, points: points}
	mounts.homeMount = mounts.volume(home)

	var st syscall.Statfs_t
	if err := syscall.Statfs(home, &st); err != nil {
		return report, err
	}
	block := uint64(st.Bsize)
	report.Total = st.Blocks * block
	report.Used = (st.Blocks - st.Bfree) * block
	if st.Bavail > 0 {
		report.Writable = uint64(st.Bavail) * block
	}
	progress(report)
	if ctx.Err() != nil {
		report.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		return report, nil
	}

	root, err := os.OpenRoot(home)
	if err != nil {
		return report, err
	}
	defer closeDiskDir(root)
	dir, err := root.Open(".")
	if err != nil {
		return report, err
	}
	defer closeDiskDir(dir)
	var info unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &info); err != nil {
		return report, err
	}
	scope := diskScanScope{
		dir: dir, dev: uint64(info.Dev), mounts: mounts,
		roots: make(map[string]bool, len(roots)), inodes: make(map[uint64]struct{}),
	}
	for _, root := range roots {
		scope.roots[root.path] = true
	}
	return scope.scan(ctx, report, diskEntryForStat(home, &info), roots, progress), nil
}

func (s *diskScanScope) scan(ctx context.Context, report diskReport, home diskEntry, roots []diskRoot, progress func(diskReport)) diskReport {
	limit := diskDescriptorLimit()
	s.ctx, s.slots, s.opening = ctx, make(chan struct{}, diskSlotsForLimit(limit)), make(chan struct{}, diskPendingForLimit(limit))
	jobs := make(chan diskJob)
	updates := make(chan diskUpdate, diskScanJobs)
	var workers sync.WaitGroup
	workers.Go(func() {
		defer close(jobs)
		s.schedule(ctx, home.Path, roots, jobs, updates)
	})
	for worker := range diskScanJobs {
		workers.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				s.runJob(ctx, worker, job, updates)
			}
		})
	}
	go func() {
		workers.Wait()
		close(updates)
	}()

	aggregate := diskAggregate{report: report}
	if s.roots[home.Path] {
		aggregate.personal.diskEntry = home
	}
	for i, category := range diskCategories {
		aggregate.groups[i].Category = category
	}
	ticker := time.NewTicker(diskScanTick)
	defer ticker.Stop()
	ticks, canceled := ticker.C, ctx.Done()
	firstDirectory := false
	for {
		select {
		case update, ok := <-updates:
			if !ok {
				out := aggregate.snapshot(true)
				out.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
				return out
			}
			aggregate.accept(update)
			if ticks != nil && !firstDirectory && update.entry.Dir && update.entry.Path != "" && update.entry.Bytes > 0 {
				firstDirectory = true
				progress(aggregate.snapshot(false))
			}
		case <-ticks:
			progress(aggregate.snapshot(false))
		case <-canceled:
			ticker.Stop()
			ticks, canceled = nil, nil
		}
	}
}

type diskWalk struct {
	ctx     context.Context
	scope   *diskScanScope
	job     diskJob
	rootDir *os.File
	base    string
	folder  *diskFolder
	bulk    bool
	task    *diskTask
	entry   diskEntry
	counts  diskReport
	next    time.Time
	sample  func()
}

func (w *diskWalk) update(worker int, done bool) diskUpdate {
	entry := w.entry
	if w.folder != nil {
		entry = w.folder.entry()
	}
	return diskUpdate{worker: worker, job: w.job, entry: entry, counts: w.progress(), done: done}
}

func diskRelativePath(path, root string) (string, bool) {
	if path == root {
		return "", false
	}
	return strings.CutPrefix(path, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

func (w *diskWalk) run() {
	path := w.job.path
	private := privateDiskPath(path)
	if diskPathStalled(path) {
		w.counts.skip(path, errDiskStalled, private)
		return
	}
	w.base = w.scope.mounts.home
	if rel, inside := diskRelativePath(path, w.base); inside {
		parent, name := filepath.Split(rel)
		dir, err := openDiskParent(w.rootDir, strings.TrimSuffix(parent, string(filepath.Separator)), w.scope.dev, w.openWaiting)
		if err != nil {
			// A link or regular file in a named root's ancestry is outside
			// the directory tree we traverse.
			if !errors.Is(err, unix.ELOOP) && !errors.Is(err, unix.ENOTDIR) {
				w.counts.skip(path, err, private)
			}
			return
		}
		if dir != w.rootDir {
			defer closeDiskDir(dir)
		}
		w.visit(dir, name, path, private)
		return
	}
	if w.job.homeChild {
		return
	}
	var info unix.Stat_t
	err := unix.Lstat(path, &info)
	if err != nil || !diskIsDir(&info) || uint64(info.Dev) != w.scope.dev {
		w.counts.skip(path, err, private)
		return
	}
	anchor, err := os.OpenRoot(path)
	if err != nil {
		w.counts.skip(path, err, private)
		return
	}
	defer closeDiskDir(anchor)
	dir, err := anchor.Open(".")
	if err != nil {
		w.counts.skip(path, err, private)
		return
	}
	defer closeDiskDir(dir)
	w.base, w.rootDir = path, dir
	w.scanDir(dir, path, private, &info)
}

func (w *diskWalk) visit(parent *os.File, name, path string, private bool) {
	var info unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		w.counts.skip(path, err, private)
		return
	}
	if uint64(info.Dev) != w.scope.dev {
		return
	}
	if diskIsDir(&info) {
		dir, err := w.openWaiting(parent, name)
		if err != nil {
			w.counts.skip(path, err, private)
			return
		}
		defer closeDiskDir(dir)
		w.scanDir(dir, path, private, &info)
	} else if w.job.homeChild && info.Mode&unix.S_IFMT == unix.S_IFREG {
		w.entry = w.fileEntry(path, &info, private)
	}
}

func (w *diskWalk) scanDir(dir *os.File, path string, private bool, info *unix.Stat_t) {
	stat := diskEntryForStat(path, info)
	w.folder = &diskFolder{diskEntry: stat, private: private}
	depth := 0
	if w.job.homeChild {
		depth = 1
	}
	w.bulk = diskCanReadBulk(dir)
	w.walk(dir, w.folder, depth, uint64(info.Ino))
}

func (w *diskWalk) walk(dir *os.File, folder *diskFolder, depth int, inode uint64) {
	w.walkUnder(dir, nil, folder, depth, inode)
}

// walkUnder lists folder and joins its forks. Below a parent, unfinished
// forks are detached instead and it reports true; the parent joins them.
func (w *diskWalk) walkUnder(dir *os.File, parent, folder *diskFolder, depth int, inode uint64) bool {
	if !w.matchDir(dir, folder, inode) {
		return false
	}
	w.readDir(dir, folder, depth, inode)
	if parent != nil && w.detach(parent, folder, depth) {
		return true
	}
	w.join(folder, depth)
	return false
}

func (w *diskWalk) readDirNames(dir *os.File, folder *diskFolder, depth int, inode uint64) {
	for w.ctx.Err() == nil {
		// Refresh the anchoring once per batch. A descriptor for a directory
		// moved out of the tree must not keep contributing under its old name.
		if !w.verifyDir(dir, folder, inode) {
			return
		}
		names, readErr := dir.Readdirnames(diskReadBatch)
		for _, name := range names {
			if !w.collectChild(dir, folder, depth, name, nil) {
				return
			}
		}
		if readErr != nil {
			w.counts.skip(folder.Path, readErr, folder.private)
			return
		}
	}
}

func (w *diskWalk) collectChild(dir *os.File, folder *diskFolder, depth int, name string, info *unix.Stat_t) bool {
	if w.ctx.Err() != nil {
		return false
	}
	now := time.Now()
	w.alive(now)
	if now.After(w.next) {
		w.tick()
	}
	path := filepath.Join(folder.Path, name)
	if w.scope.roots[path] || w.scope.mounts.contains(path) {
		return true
	}
	private := folder.private || privateDiskPath(path)
	if info == nil {
		var stat unix.Stat_t
		if err := unix.Fstatat(int(dir.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			w.counts.skip(path, err, private)
			return true
		}
		info = &stat
	}
	if uint64(info.Dev) != w.scope.dev {
		return true
	}
	var entry diskEntry
	switch info.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		var walked bool
		if entry, walked = w.walkChild(dir, name, path, folder, private, info, depth); !walked {
			return true // Forked; the folder joins it later.
		}
	case unix.S_IFREG:
		entry = w.fileEntry(path, info, private)
	default:
		return true
	}
	folder.collect(entry, private, depth)
	return true
}

func (w *diskWalk) walkChild(parent *os.File, name, path string, folder *diskFolder, private bool, info *unix.Stat_t, depth int) (diskEntry, bool) {
	next := &diskFolder{diskEntry: diskEntryForStat(path, info), private: private}
	if diskDataless(info) {
		return next.entry(), true
	}
	if diskPathStalled(path) {
		w.counts.skip(path, errDiskStalled, private)
		return next.entry(), true
	}
	w.at(path, private)
	defer w.at(folder.Path, folder.private)
	opened, pending := openDiskChildWithin(parent, name, diskOpenWait)
	if pending != nil {
		if w.forkOpening(pending, folder, next, depth+1, uint64(info.Ino)) {
			return diskEntry{}, false
		}
		opened = <-pending
	}
	dir, err := opened.dir, opened.err
	if errors.Is(err, unix.EMFILE) {
		// Out of descriptors: stop forking and finish this folder's forks
		// to free theirs, then retry.
		w.scope.forkOff.Store(true)
		if len(folder.forks) > 0 {
			w.join(folder, depth)
			dir, err = openDiskChild(parent, name)
		}
	}
	if err != nil {
		w.counts.skip(path, err, private)
		return next.entry(), true
	}
	if w.fork(dir, folder, next, depth+1, uint64(info.Ino)) {
		return diskEntry{}, false
	}
	defer closeDiskDir(dir)
	folder.active = next
	detached := w.walkUnder(dir, folder, next, depth+1, uint64(info.Ino))
	folder.active = nil
	if detached {
		return diskEntry{}, false
	}
	return next.entry(), true
}

func (w *diskWalk) matchDir(dir *os.File, folder *diskFolder, inode uint64) bool {
	var info unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &info); err != nil {
		w.counts.skip(folder.Path, err, folder.private)
		return false
	}
	return uint64(info.Dev) == w.scope.dev && info.Ino == inode
}

func (w *diskWalk) verifyDir(dir *os.File, folder *diskFolder, inode uint64) bool {
	rel, descendant := diskRelativePath(folder.Path, w.base)
	if !descendant {
		return folder.Path == w.base // Already matched the opened root itself.
	}
	if diskDirAtPath(w.rootDir, dir, rel) {
		return true
	}
	current, err := openDiskParent(w.rootDir, rel, w.scope.dev, openDiskChild)
	if err != nil {
		w.counts.skip(folder.Path, err, folder.private)
		return false
	}
	defer closeDiskDir(current)
	return w.matchDir(current, folder, inode)
}

func (w *diskWalk) fileEntry(path string, info *unix.Stat_t, private bool) diskEntry {
	if !private {
		w.counts.Files++
	}
	if info.Nlink > 1 {
		count, limit := w.scope.countDiskInode(info.Ino)
		w.counts.InodeLimit = w.counts.InodeLimit || limit
		if !count {
			return diskEntry{}
		}
	}
	entry := diskEntryForStat(path, info)
	if private {
		return diskEntry{Bytes: entry.Bytes}
	}
	return entry
}

func (s *diskScanScope) countDiskInode(inode uint64) (count, limit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, seen := s.inodes[inode]; seen {
		return false, false
	}
	if len(s.inodes) == diskInodeLimit {
		return false, true
	}
	s.inodes[inode] = struct{}{}
	return true, false
}

func (r *diskReport) skip(path string, err error, private bool) {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, fs.ErrNotExist) {
		return
	}
	r.Skipped++
	if !private && len(r.Unreadable) < diskErrorPaths {
		r.Unreadable = append(r.Unreadable, path)
	}
}

func diskIsDir(info *unix.Stat_t) bool {
	return info.Mode&unix.S_IFMT == unix.S_IFDIR
}

func diskEntryForStat(path string, info *unix.Stat_t) diskEntry {
	return diskEntry{Name: filepath.Base(path), Path: path, Bytes: uint64(info.Blocks) * 512, Modified: info.Mtim.Sec, Dir: diskIsDir(info)}
}
