package duomu

import (
	"errors"
	"log"
	"os"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// A walker holds one descriptor per level and may briefly reopen the
	// ancestor chain. The reserve covers the rest of the process.
	diskWalkerDescriptors   = 64
	diskReservedDescriptors = 128
)

// diskDescriptorLimit returns the soft descriptor limit, or 0 if it cannot
// be read, which leaves a scan with the fewest walkers.
func diskDescriptorLimit() uint64 {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		log.Printf("duomu: read descriptor limit: %v", err)
		return 0
	}
	return limit.Cur
}

// diskSlotsForLimit bounds running walkers by the descriptor limit, so a
// process started with a low limit scans with fewer walkers instead of
// failing opens.
func diskSlotsForLimit(limit uint64) int {
	if limit <= diskReservedDescriptors+diskWalkerDescriptors {
		return 1
	}
	return int(min((limit-diskReservedDescriptors)/diskWalkerDescriptors, diskScanWorkers))
}

// fork walks a subdirectory on a free slot so one large root does not leave
// the other slots idle. The parent joins it after its own listing, so the
// tree, depth limits and privacy are the same as a sequential walk. Until
// then the helper publishes partial totals that the parent's samples include.
// The helper gets its own root descriptor because an abandoned helper can
// outlive the job that opened the root.
func (w *diskWalk) fork(dir *os.File, parent, folder *diskFolder, depth int, inode uint64) bool {
	if w.scope.forkOff.Load() || w.ctx.Err() != nil || w.task == nil {
		return false
	}
	select {
	case w.scope.slots <- struct{}{}:
	default:
		return false
	}
	root, ok := w.dupRoot()
	if !ok {
		<-w.scope.slots
		return false
	}
	w.spawn(parent, folder, w.scope.slots, true, root, func(helper *diskWalk) {
		helper.walk(dir, folder, depth, inode)
		closeDiskDir(dir)
	})
	return true
}

// detach hands a listed folder whose forks are still running to a helper
// that joins them, so the parent goes on to the folder's siblings instead of
// waiting, for example, on an open stuck behind a privacy check. The helper
// holds no slot and is joined by the parent like a fork.
func (w *diskWalk) detach(parent, folder *diskFolder, depth int) bool {
	if len(folder.forks) == 0 || w.ctx.Err() != nil || w.task == nil {
		return false
	}
	w.spawn(parent, folder, nil, false, nil, func(helper *diskWalk) { helper.join(folder, depth) })
	return true
}

// spawn runs body as a fork of folder that parent joins later. held says
// whether the caller already took a slot for it. A non-nil root is the
// helper's own root descriptor, closed when body returns.
func (w *diskWalk) spawn(parent, folder *diskFolder, slots chan struct{}, held bool, root *os.File, body func(helper *diskWalk)) {
	ctx, task := newDiskTask(w.ctx, slots, folder.Path, folder.private)
	task.holding = held
	task.folder, task.done = folder, make(chan diskReport, 1)
	helper := &diskWalk{
		ctx: ctx, scope: w.scope, job: w.job, rootDir: root, base: w.base, bulk: w.bulk,
		folder: folder, task: task, next: time.Now().Add(diskWorkerTick),
	}
	helper.sample = func() { task.publish(helper.folder.entry(), helper.progress()) }
	helper.sample()
	w.jobTask().track(task)
	parent.forks = append(parent.forks, task)
	go func() {
		body(helper)
		if root != nil {
			closeDiskDir(root)
		}
		helper.release()
		task.finish()
		task.done <- helper.counts
	}()
}

// dupRoot gives a helper its own root descriptor. Running out of
// descriptors turns forking off for the rest of the scan.
func (w *diskWalk) dupRoot() (*os.File, bool) {
	root, err := diskDupDir(w.rootDir)
	if err != nil {
		if errors.Is(err, unix.EMFILE) {
			w.scope.forkOff.Store(true)
		}
		return nil, false
	}
	return root, true
}

func (w *diskWalk) jobTask() *diskTask {
	if w.task.job != nil {
		return w.task.job
	}
	return w.task
}

func diskDupDir(dir *os.File) (*os.File, error) {
	fd, err := unix.Dup(int(dir.Fd()))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), dir.Name()), nil
}

// join collects the forked children of folder. The caller gives up its slot
// while it waits, which keeps the number of running walkers bounded, and
// keeps sampling so progress does not stall behind a large fork. A fork that
// stops making progress is abandoned with its partial totals.
func (w *diskWalk) join(folder *diskFolder, depth int) {
	if len(folder.forks) == 0 {
		return
	}
	w.release()
	for len(folder.forks) > 0 {
		select {
		case counts := <-folder.forks[0].done:
			fork := folder.forks[0]
			folder.forks = folder.forks[1:]
			w.counts.merge(counts)
			folder.collect(fork.folder.entry(), fork.folder.private, depth)
		case <-time.After(time.Until(w.next)):
			w.tick()
			folder.forks = slices.DeleteFunc(folder.forks, func(fork *diskTask) bool {
				entry, counts, ok := fork.abandonStalled(w.scope.canceled())
				if ok {
					w.counts.merge(counts)
					folder.collect(entry, fork.folder.private, depth)
				}
				return ok
			})
		}
	}
	w.acquire()
}

// progress adds the partial counts of unjoined forks along the active chain.
func (w *diskWalk) progress() diskReport {
	counts := w.counts
	counts.Unreadable = slices.Clone(counts.Unreadable)
	for folder := w.folder; folder != nil; folder = folder.active {
		for _, fork := range folder.forks {
			_, partial := fork.latest()
			counts.merge(partial)
		}
	}
	return counts
}
