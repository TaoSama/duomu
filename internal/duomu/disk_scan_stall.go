package duomu

import (
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// A walk that reports no progress for this long (in nanoseconds) is stuck
// in a system call, usually one waiting for the person to answer a macOS
// privacy prompt. The call cannot be interrupted, so the scan gives up on
// that subtree. Tests shorten it while abandoned walkers still read it.
var diskStallLimit atomic.Int64

func init() { diskStallLimit.Store(int64(10 * time.Second)) }

// After the deadline the results are partial anyway; a walk still silent
// after this long is left behind without being reported as unreadable.
const diskCanceledStallLimit = time.Second

var errDiskStalled = errors.New("disk read did not return")

var (
	// Paths where an abandoned walk is still blocked. Later scans skip them,
	// so a prompt nobody answers holds at most one walker per path.
	diskStalledPaths diskPathSet
	// Paths whose abandoned walk stalled before the deadline and has not
	// returned yet. Jobs containing one are scheduled last, so a repeated
	// prompt holds back only their results.
	diskDeferredPaths diskPathSet
)

// diskPathSet counts registrations per path: walks from different scans
// can block on the same directory, and the first to return must not clear
// the path while another is still stuck.
type diskPathSet struct {
	mu     sync.Mutex
	counts map[string]int
}

func (s *diskPathSet) add(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = make(map[string]int)
	}
	s.counts[path]++
}

func (s *diskPathSet) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts[path]--; s.counts[path] <= 0 {
		delete(s.counts, path)
	}
}

func (s *diskPathSet) has(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[path] > 0
}

func (s *diskPathSet) any(match func(string) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for path := range s.counts {
		if match(path) {
			return true
		}
	}
	return false
}

type diskWhere struct {
	path    string
	private bool
}

// diskTask is a walk running on its own goroutine: a scan job or a forked
// subdirectory. The walker publishes partial totals, a heartbeat and the
// directory it is working on; its owner abandons it when the heartbeat stops.
type diskTask struct {
	path   string
	cancel context.CancelFunc
	slots  chan struct{}
	beat   atomic.Int64
	where  atomic.Pointer[diskWhere]

	mu        sync.Mutex
	entry     diskEntry
	counts    diskReport
	holding   bool // whether the walker holds a slot
	finished  bool
	abandoned string // the registered stalled path
	deferred  bool   // whether abandoned is also in diskDeferredPaths

	// Forks only.
	folder *diskFolder
	done   chan diskReport
	job    *diskTask

	// Jobs only: unfinished forks anywhere below the job.
	treeMu sync.Mutex
	tree   map[*diskTask]struct{}
}

func newDiskTask(parent context.Context, slots chan struct{}, path string, private bool) (context.Context, *diskTask) {
	ctx, cancel := context.WithCancel(parent)
	task := &diskTask{path: path, cancel: cancel, slots: slots, holding: slots != nil}
	task.beat.Store(time.Now().UnixNano())
	task.where.Store(&diskWhere{path, private})
	return ctx, task
}

func (t *diskTask) publish(entry diskEntry, counts diskReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.abandoned == "" { // Keep the totals the owner already took.
		t.entry, t.counts = entry, counts
	}
}

func (t *diskTask) latest() (diskEntry, diskReport) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entry, t.counts
}

// abandonStalled gives up on a walk whose heartbeat stopped and returns its
// partial totals. Before the deadline the directory it is stuck in is
// reported unreadable. The walk's slot goes back to the scan. It reports
// false if the walk is healthy or finished in the meantime.
// A walk already abandoned by another owner reports true with its totals
// frozen at that point, so a parent still joining it can move on.
func (t *diskTask) abandonStalled(canceled bool) (diskEntry, diskReport, bool) {
	limit := time.Duration(diskStallLimit.Load())
	if canceled {
		limit = diskCanceledStallLimit
	}
	silent := time.Since(time.Unix(0, t.beat.Load()))
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.abandoned != "" {
		return t.entry, t.counts, true
	}
	if t.finished || silent <= limit {
		return diskEntry{}, diskReport{}, false
	}
	where := t.where.Load()
	t.abandoned = where.path
	diskStalledPaths.add(where.path)
	t.cancel()
	t.dropSlotLocked()
	if !canceled {
		diskDeferredPaths.add(where.path)
		t.deferred = true
		t.counts.skip(where.path, errDiskStalled, where.private)
	}
	t.untrack()
	label := where.path
	if where.private {
		label = "a private folder"
	}
	log.Printf("duomu: disk scan left %s after %v without progress", label, silent.Round(time.Millisecond))
	return t.entry, t.counts, true
}

func (t *diskTask) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finished = true
	if t.abandoned != "" {
		// The call returned, usually because the prompt was answered, so
		// later scans can treat the path normally again.
		diskStalledPaths.remove(t.abandoned)
		if t.deferred {
			diskDeferredPaths.remove(t.abandoned)
		}
	}
	t.untrack()
	t.cancel()
}

func (t *diskTask) track(fork *diskTask) {
	t.treeMu.Lock()
	defer t.treeMu.Unlock()
	if t.tree == nil {
		t.tree = make(map[*diskTask]struct{})
	}
	t.tree[fork] = struct{}{}
	fork.job = t
}

func (t *diskTask) untrack() {
	if t.job != nil {
		t.job.treeMu.Lock()
		defer t.job.treeMu.Unlock()
		delete(t.job.tree, t)
	}
}

func (t *diskTask) pending() []*diskTask {
	t.treeMu.Lock()
	defer t.treeMu.Unlock()
	forks := make([]*diskTask, 0, len(t.tree))
	for fork := range t.tree {
		forks = append(forks, fork)
	}
	return forks
}

// watchOrphans keeps checking forks nobody joins any more, those below an
// abandoned walker, so a blocked one still returns its slot and registers
// the directory it is stuck in.
func (s *diskScanScope) watchOrphans(job *diskTask) {
	ticker := time.NewTicker(diskWorkerTick)
	defer ticker.Stop()
	for range ticker.C {
		if s.abandonStalledForks(job) == 0 {
			return
		}
	}
}

// abandonStalledForks checks every unfinished fork below job and returns how
// many there were.
func (s *diskScanScope) abandonStalledForks(job *diskTask) int {
	forks := job.pending()
	for _, fork := range forks {
		fork.abandonStalled(s.canceled())
	}
	return len(forks)
}

func (s *diskScanScope) canceled() bool {
	return s.ctx != nil && s.ctx.Err() != nil
}

func diskPathStalled(path string) bool {
	return diskStalledPaths.has(path)
}

// diskPathDeferred reports whether path or a directory below it holds a
// walk that stalled before the deadline and has not returned.
func diskPathDeferred(path string) bool {
	return diskDeferredPaths.any(func(stalled string) bool {
		_, inside := diskRelativePath(stalled, path)
		return stalled == path || inside
	})
}

// runJob walks one job on its own goroutine and forwards its samples. Only
// this goroutine sends updates, so an abandoned walk never touches the
// channel after the scan closes it.
func (s *diskScanScope) runJob(ctx context.Context, worker int, job diskJob, updates chan<- diskUpdate) {
	select {
	case s.slots <- struct{}{}:
	case <-ctx.Done():
		return
	}
	// The walk gets its own home descriptor: once abandoned, it may outlive
	// the scan, which closes the shared one.
	home, err := diskDupDir(s.dir)
	if err != nil {
		<-s.slots
		var counts diskReport
		counts.skip(job.path, err, privateDiskPath(job.path))
		updates <- diskUpdate{worker: worker, job: job, counts: counts, done: true}
		return
	}
	jobCtx, task := newDiskTask(ctx, s.slots, job.path, privateDiskPath(job.path))
	defer func() {
		if len(task.pending()) > 0 {
			go s.watchOrphans(task)
		}
	}()
	walk := &diskWalk{ctx: jobCtx, scope: s, job: job, task: task, rootDir: home, next: time.Now().Add(diskWorkerTick)}
	walk.sample = func() {
		update := walk.update(worker, false)
		task.publish(update.entry, update.counts)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		walk.run()
		closeDiskDir(home)
		walk.release()
		task.finish()
	}()
	ticker := time.NewTicker(diskWorkerTick)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			updates <- walk.update(worker, true)
			return
		case <-ticker.C:
			// Joins check their own forks; this also covers forks below an
			// abandoned fork, which nobody joins any more.
			s.abandonStalledForks(task)
			if entry, counts, ok := task.abandonStalled(s.canceled()); ok {
				updates <- diskUpdate{worker: worker, job: job, entry: entry, counts: counts, done: true}
				return
			}
			entry, counts := task.latest()
			updates <- diskUpdate{worker: worker, job: job, entry: entry, counts: counts}
		}
	}
}

func (w *diskWalk) alive(now time.Time) {
	if w.task != nil {
		w.task.beat.Store(now.UnixNano())
	}
}

// at records the directory the walker is about to work in, which is what a
// stall registers.
func (w *diskWalk) at(path string, private bool) {
	if w.task != nil {
		w.task.where.Store(&diskWhere{path, private})
	}
}

func (w *diskWalk) tick() {
	now := time.Now()
	w.alive(now)
	w.sample()
	w.next = now.Add(diskWorkerTick)
}

// acquire waits for a slot and keeps the heartbeat going meanwhile. It gives
// up once the walk is canceled, and an abandoned walk hands any slot back.
func (w *diskWalk) acquire() {
	t := w.task
	if t == nil || t.slots == nil || t.held() {
		return
	}
	for {
		select {
		case t.slots <- struct{}{}:
			t.mu.Lock()
			if t.abandoned != "" {
				<-t.slots
			} else {
				t.holding = true
			}
			t.mu.Unlock()
			return
		case <-w.ctx.Done():
			return
		case now := <-time.After(diskWorkerTick):
			w.alive(now)
		}
	}
}

func (w *diskWalk) release() {
	t := w.task
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dropSlotLocked()
}

func (t *diskTask) held() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.holding
}

func (t *diskTask) dropSlotLocked() {
	if t.holding {
		<-t.slots
		t.holding = false
	}
}
