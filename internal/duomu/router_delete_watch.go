package duomu

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

type routerDeletionWatch struct {
	dir     string
	watch   *routerDeleteBackend
	mu      sync.Mutex
	journal routerRemovalJournal
	dirs    map[string]routerDirectoryID
	pins    map[string]*os.File
	known   map[string]string
	changed chan struct{}
	err     error
}

var routerDeletionWatches = struct {
	sync.Mutex
	watches map[string]*routerDeletionWatch
}{watches: make(map[string]*routerDeletionWatch)}

// The registry serializes snapshot/reset/stop for a directory. The watcher
// only needs its own mutex to persist events while the node is disconnected.
func routerDeletionWatcher(dir string, reset bool) (*routerDeletionWatch, error) {
	id, err := routerDirectoryIdentity(dir)
	if err != nil {
		return nil, err
	}
	if prev := routerDeletionWatches.watches[dir]; prev != nil {
		if !reset && prev.journal.Root == id {
			prev.mu.Lock()
			if prev.err == nil {
				prev.mu.Unlock()
				return prev, nil
			}
			// Preserve witnessed removals whose journal commit failed. Only
			// replace the failed observer once its last evidence is durable.
			err := prev.save()
			prev.err = err
			prev.mu.Unlock()
			if err != nil {
				return nil, err
			}
		}
		if err := closeRouterDeletionWatch(prev); err != nil {
			return nil, err
		}
	}
	w := &routerDeletionWatch{
		dir: dir, journal: routerRemovalJournal{Root: id, Deleted: map[string]routerRemoval{}},
		dirs: map[string]routerDirectoryID{}, pins: map[string]*os.File{}, known: map[string]string{}, changed: make(chan struct{}, 1),
	}
	if !reset {
		if err := w.load(); err != nil {
			return nil, err
		}
	}
	w.watch, err = newRouterDeleteBackend(dir)
	if err != nil {
		return nil, err
	}
	if err := w.pin(dir, id); err != nil {
		return nil, errors.Join(err, w.watch.Close())
	}
	w.dirs[dir] = id
	routerDeletionWatches.watches[dir] = w
	go w.run()
	return w, nil
}

// Keep a handle on each active directory. On some filesystems mkdir can
// immediately reuse both the inode and the birth timestamp after rmdir.
func (w *routerDeletionWatch) pin(dir string, id routerDirectoryID) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := addRouterDeleteWatch(w.watch, f); err != nil {
		return errors.Join(err, f.Close())
	}
	if current, err := routerDirectoryIdentity(dir); err != nil || current != id {
		return errors.Join(fmt.Errorf("router directory changed: %q", dir), err, f.Close())
	}
	if prev := w.pins[dir]; prev != nil {
		if err := prev.Close(); err != nil {
			return errors.Join(err, f.Close())
		}
	}
	w.pins[dir] = f
	return nil
}

func closeRouterDeletionWatch(w *routerDeletionWatch) error {
	delete(routerDeletionWatches.watches, w.dir)
	w.mu.Lock()
	defer w.mu.Unlock()
	// Invalidate queued notifications before another generation is installed.
	w.known = nil
	err := w.watch.Close()
	for _, pin := range w.pins {
		err = errors.Join(err, pin.Close())
	}
	return err
}

// Arm the local observer before the first network connection. A missing
// directory on a new or passive machine has no files to observe yet.
func startRouterDeletionWatch(dir string) {
	files, err := readRouterFiles(dir)
	if err == nil {
		_, err = routerDeletionSnapshot(dir, files)
	}
	if err != nil {
		log.Printf("router deletion watcher: %v", err)
	}
}

var routerUpgradeFlushTimeout = 500 * time.Millisecond

func stopRouterDeletionWatch(dir string) {
	routerDeletionWatches.Lock()
	defer routerDeletionWatches.Unlock()
	if w := routerDeletionWatches.watches[routerWatchKey(dir)]; w != nil {
		// Drain removals and invalidate any tombstones whose paths have
		// reappeared on disk before graceful shutdown or self-update exec.
		w.mu.Lock()
		recreated, dirty := w.sweepRecreatedLocked()
		if dirty || w.err != nil {
			w.err = w.save()
		}
		if err := w.waitForRemovals(nil); err != nil {
			log.Printf("router deletion watcher: %v", err)
		}
		if more, moreDirty := w.sweepRecreatedLocked(); moreDirty {
			recreated = append(recreated, more...)
			if err := w.save(); err != nil {
				log.Printf("router deletion watcher: %v", err)
			}
		}
		w.mu.Unlock()
		if len(recreated) > 0 {
			if err := republishRecreatedHARouterFiles(filepath.Dir(w.dir), w.dir, recreated); err != nil {
				log.Printf("router deletion watcher: %v", err)
			}
		}
		if err := closeRouterDeletionWatch(w); err != nil {
			log.Printf("router deletion watcher: %v", err)
		}
	}
}

// Drain and persist witnessed deletions before self-update exec without
// allowing a slow or stuck filesystem to delay or block the upgrade.
func stopRouterDeletionWatchWithTimeout(dir string, timeout time.Duration) bool {
	if dir == "" {
		return true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		stopRouterDeletionWatch(dir)
	}()
	if timeout <= 0 {
		<-done
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		log.Printf("router deletion watcher: flush timed out after %v before upgrade; continuing", timeout)
		return false
	}
}

func (w *routerDeletionWatch) run() {
	events, errs := w.watch.Events, w.watch.Errors
	for events != nil || errs != nil {
		var err error
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if !event.Has(fsnotify.Remove) && !event.Has(fsnotify.Rename) && !event.Has(fsnotify.Create) && !event.Has(fsnotify.Write) {
				continue
			}
			if w.handleRemovals(event) {
				return
			}
		case e, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			err = e
		}
		if err != nil {
			w.mu.Lock()
			w.err = err
			w.mu.Unlock()
			log.Printf("router deletion watcher: %v", err)
		}
		select {
		case w.changed <- struct{}{}:
		default:
		}
	}
}

// Drain any pending events into the same durable write. A large directory
// removal must not serialize and fsync the growing journal once per child.
func (w *routerDeletionWatch) handleRemovals(first fsnotify.Event) bool {
	w.mu.Lock()
	if w.known == nil {
		w.mu.Unlock()
		return true
	}
	rootRemoved, dirty := false, false
	var recreated []string
	event := first
	for n := len(w.watch.Events); ; n-- {
		if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
			if event.Name == w.dir {
				rootRemoved = true
				break
			}
			changed, err := w.removed(event.Name)
			if err != nil {
				w.err = err
				break
			}
			dirty = dirty || changed
		} else if event.Has(fsnotify.Create) || event.Has(fsnotify.Write) {
			paths, changed := w.recreated(event.Name, event.Has(fsnotify.Create))
			if changed {
				dirty = true
				recreated = append(recreated, paths...)
			}
		}
		if n == 0 {
			break
		}
		event = <-w.watch.Events
	}
	if dirty && !rootRemoved && w.err == nil {
		w.err = w.save()
	}
	if w.err != nil {
		log.Printf("router deletion watcher: %v", w.err)
	}
	w.mu.Unlock()
	if len(recreated) > 0 && !rootRemoved {
		if err := republishRecreatedHARouterFiles(filepath.Dir(w.dir), w.dir, recreated); err != nil {
			log.Printf("router deletion watcher: %v", err)
		}
	}
	if rootRemoved {
		routerDeletionWatches.Lock()
		defer routerDeletionWatches.Unlock()
		if routerDeletionWatches.watches[w.dir] == w {
			if err := closeRouterDeletionWatch(w); err != nil {
				log.Printf("router deletion watcher: %v", err)
			}
		}
	}
	return rootRemoved
}

func (w *routerDeletionWatch) removed(full string) (bool, error) {
	p, err := filepath.Rel(w.dir, full)
	if err != nil {
		return false, err
	}
	p = filepath.ToSlash(p)
	if _, ok := w.dirs[full]; ok {
		// Moving an observed directory produces no per-file events. Only
		// the witnessed subtree, never an absent root, can be retired.
		if p == "memory" {
			return false, nil
		}
		if _, err := os.Lstat(full); !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		changed := false
		for name, hash := range w.known {
			if strings.HasPrefix(name, p+"/") {
				parent := filepath.Dir(filepath.Join(w.dir, name))
				changed = w.record(name, hash, w.dirs[parent]) || changed
			}
		}
		return changed, nil
	}
	old := w.known[p]
	if old == "" {
		return false, nil
	}
	parent := filepath.Dir(full)
	id, err := routerDirectoryIdentity(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if id != w.dirs[parent] {
		return false, nil
	}
	if _, err := os.Lstat(full); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return w.record(p, old, id), nil
}

// Invalidate a stale deletion record immediately when its path reappears on
// disk so an unwitnessed loss before the next scan can never reuse it.
func (w *routerDeletionWatch) recreated(full string, isCreate bool) ([]string, bool) {
	if len(w.journal.Deleted) == 0 {
		return nil, false
	}
	p, err := filepath.Rel(w.dir, full)
	if err != nil {
		return nil, false
	}
	p = filepath.ToSlash(p)
	if _, ok := w.journal.Deleted[p]; ok {
		if fi, err := os.Lstat(full); err == nil {
			delete(w.journal.Deleted, p)
			if fi.Mode().IsRegular() {
				if b, rErr := os.ReadFile(full); rErr == nil {
					w.known[p] = uploadDigest(b)
				}
				if pin := w.pins[filepath.Dir(full)]; pin != nil {
					rememberRouterDeleteEntry(w.watch, pin, filepath.Base(full))
				}
			}
			return []string{p}, true
		}
		return nil, false
	}
	if !isCreate {
		return nil, false
	}
	fi, err := os.Lstat(full)
	if err != nil || !fi.IsDir() {
		return nil, false
	}
	prefix := p + "/"
	var out []string
	for delPath := range w.journal.Deleted {
		if !strings.HasPrefix(delPath, prefix) {
			continue
		}
		target := filepath.Join(w.dir, filepath.FromSlash(delPath))
		if tfi, tErr := os.Lstat(target); tErr == nil {
			delete(w.journal.Deleted, delPath)
			if tfi.Mode().IsRegular() {
				if b, rErr := os.ReadFile(target); rErr == nil {
					w.known[delPath] = uploadDigest(b)
				}
			}
			out = append(out, delPath)
		}
	}
	return out, len(out) > 0
}

func (w *routerDeletionWatch) sweepRecreatedLocked() ([]string, bool) {
	if len(w.journal.Deleted) == 0 {
		return nil, false
	}
	var out []string
	for p := range w.journal.Deleted {
		full := filepath.Join(w.dir, filepath.FromSlash(p))
		if fi, err := os.Lstat(full); err == nil {
			delete(w.journal.Deleted, p)
			if fi.Mode().IsRegular() {
				if b, rErr := os.ReadFile(full); rErr == nil {
					w.known[p] = uploadDigest(b)
				}
			}
			out = append(out, p)
		}
	}
	return out, len(out) > 0
}

func republishRecreatedHARouterFiles(dataDir, routerDir string, recreated []string) error {
	if len(recreated) == 0 {
		return nil
	}
	pub, err := readHARouterState(dataDir, haRouterPublishedName)
	if err != nil || pub == nil {
		return err
	}
	m, body, err := readHARouterManifest(pub)
	if err != nil || len(body) != 0 {
		return err
	}
	changed := false
	for _, p := range recreated {
		if !validHARouterPath(p) {
			continue
		}
		if _, hadDel := m.Deleted[p]; hadDel {
			delete(m.Deleted, p)
			changed = true
		}
		if _, hasFile := m.Files[p]; !hasFile {
			entry := haRouterEntry{SHA: uploadDigest(nil)}
			full := filepath.Join(routerDir, filepath.FromSlash(p))
			if fi, err := os.Lstat(full); err == nil && fi.Mode().IsRegular() {
				if b, rErr := os.ReadFile(full); rErr == nil {
					entry = haRouterEntry{SHA: uploadDigest(b), Size: len(b), Mod: fi.ModTime().UTC()}
				}
			}
			m.Files[p] = entry
			changed = true
		}
	}
	if !changed {
		return nil
	}
	header, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data := make([]byte, 0, len(header)+sha256.Size*2+2)
	data = append(data, uploadDigest(header)...)
	data = append(data, '\n')
	data = append(data, header...)
	data = append(data, '\n')
	return saveHARouterState(dataDir, haRouterPublishedName, data)
}

// Wait only for actual filesystem notifications that can be racing this
// scan. A timeout never manufactures a deletion.
func (w *routerDeletionWatch) waitForRemovals(files map[string]routerFile) error {
	const drainLimit = 250 * time.Millisecond
	deadline := time.Now().Add(drainLimit)
	for {
		if w.err != nil {
			return w.err
		}
		var missing string
		for p := range w.known {
			if _, ok := files[p]; ok {
				continue
			}
			full := filepath.Join(w.dir, p)
			if _, err := os.Lstat(full); !errors.Is(err, fs.ErrNotExist) {
				if err != nil {
					return err
				}
				continue
			}
			parent := filepath.Dir(full)
			id, err := routerDirectoryIdentity(parent)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if errors.Is(err, fs.ErrNotExist) && strings.HasPrefix(p, "memory/") {
				memory := filepath.Join(w.dir, "memory")
				current, err := routerDirectoryIdentity(memory)
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if current != w.dirs[memory] {
					continue
				}
			}
			if id == w.dirs[parent] || errors.Is(err, fs.ErrNotExist) {
				missing = p
				break
			}
		}
		if missing == "" {
			return nil
		}
		if time.Now().After(deadline) {
			// A slow observer may still have the removal queued. Retain the
			// old hash and retry instead of restoring the file over that event.
			return fmt.Errorf("waiting for router removal notification: %s", missing)
		}
		w.mu.Unlock()
		select {
		case <-w.changed:
		case <-time.After(time.Until(deadline)):
		}
		w.mu.Lock()
	}
}
