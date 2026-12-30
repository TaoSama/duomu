package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
)

// Only a witnessed removal from the same directory can create a tombstone.
// In particular, neither a remote omission nor a difference between directory
// scans is a removal. The witness lives outside router/ and never mirrors its
// local inode identities to another machine.
type routerDirectoryID struct {
	Dev   uint64 `json:"dev"`
	Ino   uint64 `json:"ino"`
	Birth int64  `json:"birth,omitempty"`
}

type routerRemoval struct {
	Previous string            `json:"previous"`
	Parent   routerDirectoryID `json:"parent"`
	Memory   routerDirectoryID `json:"memory"`
}

type routerRemovalJournal struct {
	Root    routerDirectoryID        `json:"root"`
	Deleted map[string]routerRemoval `json:"deleted"`
}

// Resolve aliases of the home directory without accepting a symlink in
// place of router/ itself.
func routerWatchKey(dir string) string {
	return filepath.Join(canonicalPath(filepath.Dir(dir)), filepath.Base(dir))
}

func routerDeletionFile(dir string) string {
	return filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-deletions.json")
}

func (w *routerDeletionWatch) save() error {
	if id, err := routerDirectoryIdentity(w.dir); err != nil || id != w.journal.Root {
		return errors.Join(errors.New("router directory changed before journal commit"), err)
	}
	data, err := json.Marshal(w.journal)
	if err != nil {
		return err
	}
	return saveHARouterState(filepath.Dir(w.dir), filepath.Base(routerDeletionFile(w.dir)), data)
}

func validRouterRemoval(dir, p, hash string) error {
	if _, err := routerCheckedPath(dir, p); err != nil {
		return err
	}
	if b, err := hex.DecodeString(hash); err != nil || len(b) != sha256.Size {
		return fmt.Errorf("invalid router deletion digest for %q", p)
	}
	return nil
}

var errRouterDeletionJournal = errors.New("corrupt router deletion journal")

func (w *routerDeletionWatch) load() error {
	data, err := readHARouterState(filepath.Dir(w.dir), filepath.Base(routerDeletionFile(w.dir)))
	if err != nil {
		return fmt.Errorf("%w: %v", errRouterDeletionJournal, err)
	}
	if data == nil {
		return nil
	}
	var saved routerRemovalJournal
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("%w: decode router deletion journal: %v", errRouterDeletionJournal, err)
	}
	if saved.Deleted == nil || saved.Root.Ino == 0 {
		return fmt.Errorf("%w: invalid router deletion journal", errRouterDeletionJournal)
	}
	if saved.Root != w.journal.Root {
		return nil
	}
	for p, d := range saved.Deleted {
		if err := validRouterRemoval(w.dir, p, d.Previous); err != nil {
			return fmt.Errorf("%w: %v", errRouterDeletionJournal, err)
		}
	}
	w.journal = saved
	return nil
}

func (w *routerDeletionWatch) record(p, hash string, parent routerDirectoryID) bool {
	d := routerRemoval{Previous: hash, Parent: parent}
	if parent.Ino != 0 && strings.HasPrefix(p, "memory/") {
		d.Memory = w.dirs[filepath.Join(w.dir, "memory")]
	}
	if w.journal.Deleted[p] == d {
		return false
	}
	w.journal.Deleted[p] = d
	delete(w.known, p)
	return true
}

// Called only after a successful checked unlink. Keep the same evidence even
// when the kernel notification arrives late or the first receipt is lost.
func recordRouterDeletion(dir, p, hash string) error {
	dir = routerWatchKey(dir)
	if err := validRouterRemoval(dir, p, hash); err != nil {
		return err
	}
	routerDeletionWatches.Lock()
	defer routerDeletionWatches.Unlock()
	w, err := routerDeletionWatcher(dir, false)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	full := filepath.Join(dir, p)
	id, err := routerDirectoryIdentity(filepath.Dir(full))
	if err != nil {
		return err
	}
	if _, err := os.Lstat(full); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(fmt.Errorf("router deletion raced with another edit of %q", p), err)
	}
	if w.record(p, hash, id) {
		w.err = w.save()
	}
	return w.err
}

// A fresh directory on passive HA hosts can legitimately be absent.
func routerDeletionSnapshot(dir string, files map[string]routerFile) (map[string]string, error) {
	routerDeletionWatches.Lock()
	defer routerDeletionWatches.Unlock()
	w, err := routerDeletionWatcher(routerWatchKey(dir), false)
	if errors.Is(err, fs.ErrNotExist) && len(files) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.waitForRemovals(files); err != nil {
		return nil, err
	}
	return w.observe(files, false)
}

// Imported tombstones are already verified by the HA generation digest.
// Register them under this root, without trusting a foreign directory inode.
func resetRouterDeletionSnapshot(dir string, files map[string]routerFile, deleted map[string]string) error {
	routerDeletionWatches.Lock()
	defer routerDeletionWatches.Unlock()
	for p, hash := range deleted {
		if err := validRouterRemoval(dir, p, hash); err != nil {
			return err
		}
		if _, exists := files[p]; exists {
			return fmt.Errorf("router path %q is both live and deleted", p)
		}
	}
	w, err := routerDeletionWatcher(routerWatchKey(dir), true)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for p, hash := range deleted {
		w.journal.Deleted[p] = routerRemoval{Previous: hash}
	}
	_, err = w.observe(files, true)
	return err
}

func (w *routerDeletionWatch) observe(files map[string]routerFile, dirty bool) (map[string]string, error) {
	dirs := map[string]routerDirectoryID{w.dir: w.journal.Root}
	known := make(map[string]string, len(files))
	for p, f := range files {
		full, err := routerPath(w.dir, p)
		if err != nil {
			return nil, err
		}
		// A subtree rename is only reported to its parent. Watch each
		// ancestor once, even if it contains no regular files itself.
		for parent := filepath.Dir(full); ; parent = filepath.Dir(parent) {
			if _, ok := dirs[parent]; ok {
				break
			}
			id, err := routerDirectoryIdentity(parent)
			if err != nil {
				return nil, err
			}
			if w.dirs[parent] != id {
				if err := w.pin(parent, id); err != nil {
					return nil, err
				}
			}
			dirs[parent] = id
		}
		if _, wasKnown := w.known[p]; !wasKnown {
			rememberRouterDeleteEntry(w.watch, w.pins[filepath.Dir(full)], filepath.Base(full))
		}
		if _, ok := w.journal.Deleted[p]; ok {
			if _, err := os.Lstat(full); err != nil {
				return nil, fmt.Errorf("router changed during deletion scan: %w", err)
			}
			delete(w.journal.Deleted, p)
			dirty = true
		}
		if !f.Big {
			known[p] = hashOf(f, true)
		}
	}
	out := make(map[string]string, len(w.journal.Deleted))
	for p, d := range w.journal.Deleted {
		full, err := routerPath(w.dir, p)
		if err != nil {
			return nil, err
		}
		if d.Memory.Ino != 0 {
			id, err := routerDirectoryIdentity(filepath.Join(w.dir, "memory"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if id != d.Memory {
				delete(w.journal.Deleted, p)
				dirty = true
				continue
			}
		}
		if d.Parent.Ino != 0 {
			parent, err := routerDirectoryIdentity(filepath.Dir(full))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if errors.Is(err, fs.ErrNotExist) {
				// A witnessed deletion survives removal of its former folder.
				// A replacement already present at this scan is a different tree.
				d.Parent = routerDirectoryID{}
				w.journal.Deleted[p] = d
				dirty = true
			} else if d.Parent != parent {
				delete(w.journal.Deleted, p)
				dirty = true
				continue
			}
		}
		if _, err := os.Lstat(full); err == nil {
			delete(w.journal.Deleted, p)
			dirty = true
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		// Keep existing ancestor folders of tombstones watched so recreating a
		// deleted path inside an otherwise empty folder still invalidates it.
		for parent := filepath.Dir(full); ; parent = filepath.Dir(parent) {
			if _, ok := dirs[parent]; ok {
				break
			}
			id, err := routerDirectoryIdentity(parent)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return nil, err
			}
			if w.dirs[parent] != id {
				if err := w.pin(parent, id); err != nil {
					return nil, err
				}
			}
			dirs[parent] = id
			if parent == w.dir {
				break
			}
		}
		out[p] = d.Previous
	}
	if id, err := routerDirectoryIdentity(w.dir); err != nil || id != w.journal.Root {
		return nil, errors.Join(errors.New("router directory changed during deletion scan"), err)
	}
	if dirty {
		if err := w.save(); err != nil {
			w.err = err
			return nil, err
		}
	}
	for path, pin := range w.pins {
		if _, ok := dirs[path]; !ok {
			delete(w.pins, path)
			err := w.watch.Remove(path)
			if errors.Is(err, fsnotify.ErrNonExistentWatch) {
				err = nil
			}
			if err := errors.Join(err, pin.Close()); err != nil {
				return nil, err
			}
		}
	}
	w.dirs, w.known = dirs, known
	return out, nil
}

func purgeRouterTree(dir, tree string) error {
	return purgeRouterPath(dir, tree, os.RemoveAll)
}

func purgeRouterFile(dir, file string) error {
	return purgeRouterPath(dir, file, os.Remove)
}

// Record explicit local deletions even between watcher sessions. Keep a
// failed journal in memory until a later snapshot can retry the commit.
func purgeRouterPath(dir, target string, remove func(string) error) error {
	rel, err := filepath.Rel(dir, target)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return errors.Join(errors.New("invalid Router purge path"), err)
	}
	dir = routerWatchKey(dir)
	target = filepath.Join(dir, rel)
	for parent := filepath.Dir(target); ; parent = filepath.Dir(parent) {
		if _, err := routerDirectoryIdentity(parent); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return remove(target)
			}
			return err
		}
		if parent == dir {
			break
		}
	}
	files, err := readRouterFiles(target)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return remove(target)
	}
	routerDeletionWatches.Lock()
	defer routerDeletionWatches.Unlock()
	active := routerDeletionWatches.watches[dir] != nil
	w, err := routerDeletionWatcher(dir, false)
	if err != nil {
		return err
	}
	w.mu.Lock()
	if err = remove(target); err == nil {
		for p, f := range files {
			w.record(filepath.ToSlash(filepath.Join(rel, p)), hashOf(f, true), routerDirectoryID{})
		}
		w.err = w.save()
		err = w.err
	}
	closeAfter := !active && w.err == nil
	w.mu.Unlock()
	if closeAfter {
		return errors.Join(err, closeRouterDeletionWatch(w))
	}
	return err
}
