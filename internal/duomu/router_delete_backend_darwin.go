package duomu

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"
)

// fsnotify's kqueue backend opens every file in each directory. Subscribe
// directly to the already pinned directory handles instead. NOTE_WRITE on a
// directory means a name changed. Compare only names on that same open vnode,
// never the contents of a replacement directory or an offline inventory.
type routerDeleteBackend struct {
	Events chan fsnotify.Event
	Errors chan error
	done   chan struct{}
	closed chan struct{}
	queue  int
	mu     sync.Mutex
	dirs   map[uint64]*routerWatchedDir
}

type routerWatchedDir struct {
	file  *os.File
	names map[string]bool
}

func newRouterDeleteBackend(_ string) (*routerDeleteBackend, error) {
	q, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(q)
	w := &routerDeleteBackend{
		queue: q, dirs: map[uint64]*routerWatchedDir{},
		Events: make(chan fsnotify.Event, 256), Errors: make(chan error, 1),
		done: make(chan struct{}), closed: make(chan struct{}),
	}
	if err = w.change(unix.Kevent_t{Filter: unix.EVFILT_USER, Flags: unix.EV_ADD | unix.EV_CLEAR}); err != nil {
		return nil, errors.Join(err, unix.Close(q))
	}
	go w.run()
	return w, nil
}

func (w *routerDeleteBackend) change(e unix.Kevent_t) error {
	for {
		_, err := unix.Kevent(w.queue, []unix.Kevent_t{e}, nil, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func addRouterDeleteWatch(w *routerDeleteBackend, dir *os.File) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	fd := uint64(dir.Fd())
	if err := w.change(unix.Kevent_t{Ident: fd, Filter: unix.EVFILT_VNODE, Flags: unix.EV_ADD | unix.EV_CLEAR, Fflags: unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_WRITE | unix.NOTE_REVOKE}); err != nil {
		return err
	}
	d := &routerWatchedDir{file: dir}
	if _, err := d.changes(); err != nil {
		return err
	}
	w.forget(dir.Name())
	w.dirs[fd] = d
	return nil
}

// Closing the directory pin removes its knote from the queue.
func (w *routerDeleteBackend) forget(path string) {
	for fd, d := range w.dirs {
		if d.file.Name() == path {
			delete(w.dirs, fd)
			return
		}
	}
}

func (w *routerDeleteBackend) Remove(path string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.forget(path)
	return nil
}

func (w *routerDeleteBackend) Close() error {
	close(w.done)
	if err := w.change(unix.Kevent_t{Filter: unix.EVFILT_USER, Fflags: unix.NOTE_TRIGGER}); err != nil {
		return errors.Join(err, unix.Close(w.queue))
	}
	<-w.closed
	return unix.Close(w.queue)
}

func (d *routerWatchedDir) diff() (removed, created []string, err error) {
	entries, readErr := d.file.Readdirnames(-1)
	// On Darwin os.File uses fdopendir(dup(fd)). Rewind now to release
	// that extra descriptor even when this directory stays idle.
	_, seekErr := d.file.Seek(0, 0)
	if err := errors.Join(readErr, seekErr); err != nil {
		return nil, nil, err
	}
	next := make(map[string]bool, len(entries))
	for _, name := range entries {
		next[name] = true
	}
	for name := range d.names {
		if !next[name] {
			removed = append(removed, filepath.Join(d.file.Name(), name))
		}
	}
	if d.names != nil {
		for name := range next {
			if !d.names[name] {
				created = append(created, filepath.Join(d.file.Name(), name))
			}
		}
	}
	d.names = next
	return removed, created, nil
}

func (d *routerWatchedDir) changes() ([]string, error) {
	removed, _, err := d.diff()
	return removed, err
}

func (w *routerDeleteBackend) removed(e unix.Kevent_t) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.dirs[e.Ident]
	if d == nil {
		return nil, nil
	}
	if e.Flags&unix.EV_ERROR != 0 {
		return nil, unix.Errno(e.Data)
	}
	if e.Fflags&unix.NOTE_REVOKE != 0 {
		return nil, unix.ESTALE
	}
	if e.Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME) != 0 {
		return []string{d.file.Name()}, nil
	}
	if e.Fflags&unix.NOTE_WRITE != 0 {
		return d.changes()
	}
	return nil, nil
}

func (w *routerDeleteBackend) events(e unix.Kevent_t) ([]fsnotify.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.dirs[e.Ident]
	if d == nil {
		return nil, nil
	}
	if e.Flags&unix.EV_ERROR != 0 {
		return nil, unix.Errno(e.Data)
	}
	if e.Fflags&unix.NOTE_REVOKE != 0 {
		return nil, unix.ESTALE
	}
	if e.Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME) != 0 {
		return []fsnotify.Event{{Name: d.file.Name(), Op: fsnotify.Remove}}, nil
	}
	if e.Fflags&unix.NOTE_WRITE != 0 {
		removed, created, err := d.diff()
		if err != nil {
			return nil, err
		}
		out := make([]fsnotify.Event, 0, len(removed)+len(created))
		for _, name := range removed {
			out = append(out, fsnotify.Event{Name: name, Op: fsnotify.Remove})
		}
		for _, name := range created {
			out = append(out, fsnotify.Event{Name: name, Op: fsnotify.Create})
		}
		return out, nil
	}
	return nil, nil
}

func (w *routerDeleteBackend) run() {
	defer close(w.closed)
	defer close(w.Events)
	defer close(w.Errors)
	var events [16]unix.Kevent_t
	for {
		n, err := unix.Kevent(w.queue, nil, events[:], nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			w.Errors <- err
			return
		}
		for _, e := range events[:n] {
			if e.Filter == unix.EVFILT_USER {
				return
			}
			changes, err := w.events(e)
			if err != nil {
				w.Errors <- err
				return
			}
			for _, ev := range changes {
				select {
				case w.Events <- ev:
				case <-w.done:
					return
				}
			}
		}
	}
}

// A sync can observe a newly created file before kqueue delivers the
// corresponding NOTE_WRITE. Remember it even if a following removal is
// coalesced into the same notification.
func rememberRouterDeleteEntry(w *routerDeleteBackend, dir *os.File, name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.dirs[uint64(dir.Fd())]
	if d == nil || d.names[name] {
		return
	}
	// An offline inventory may predate registration. Only seed names
	// positively observed on this same directory after it was armed.
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("router deletion watcher: cannot confirm %q in %q: %v", name, dir.Name(), err)
		}
		return
	}
	d.names[name] = true
}
