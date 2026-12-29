package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// Replacements exchange names so a writer racing preflight cannot lose its
// file. The displaced inode is checked *after* the exchange, before commit.
func (op routerEdit) publish(dir string, work *os.File, slot string) (err error) {
	parent, err := routerEditParent(dir, op.Path, !op.HadOld)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	if op.staged != nil {
		fi, err := os.Lstat(filepath.Join(work.Name(), slot))
		if err != nil {
			return err
		}
		if !os.SameFile(fi, op.staged) || fi.Size() != op.staged.Size() || !fi.ModTime().Equal(op.Mod) {
			return errors.New("verified router file changed before publication")
		}
	}
	from, to, name := int(work.Fd()), int(parent.Fd()), filepath.Base(op.Path)
	switch {
	case !op.HadOld:
		err = createRouterFile(from, slot, to, name)
	case op.SHA == "":
		err = unix.Renameat(to, name, from, slot)
	default:
		err = swapRouterFiles(from, slot, to, name)
	}
	if err != nil {
		return err
	}
	if op.HadOld {
		old, err := os.Lstat(filepath.Join(work.Name(), slot))
		if err != nil {
			return err
		}
		if !os.SameFile(old, op.prior) || old.Size() != op.prior.Size() || !old.ModTime().Equal(op.prior.ModTime()) {
			return errors.New("router target changed during publication")
		}
	}
	return parent.Sync()
}

// No journal means a crash before preflight completed or after commit. With
// a journal, undo in reverse order; repeated recovery is safe after a crash.
func recoverRouterBatch(dir string) (err error) {
	lock, err := lockRouterBatch(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	return recoverRouterBatchLocked(dir)
}

func recoverRouterBatchLocked(dir string) (err error) {
	txn := routerTxnDir(dir)
	fi, err := os.Lstat(txn)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("invalid router transaction directory %q", txn)
	}
	journal := filepath.Join(txn, routerUndo)
	body, err := os.ReadFile(journal)
	if errors.Is(err, os.ErrNotExist) {
		return os.RemoveAll(txn)
	}
	if err != nil {
		return err
	}
	var ops []routerEdit
	if err = json.Unmarshal(body, &ops); err != nil {
		return fmt.Errorf("read router journal: %w", err)
	}
	work, err := os.Open(txn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, work.Close()) }()
	for i := len(ops) - 1; i >= 0; i-- {
		if e := ops[i].undo(dir, work, strconv.Itoa(i)); e != nil {
			err = errors.Join(err, fmt.Errorf("undo %q: %w", ops[i].Path, e))
		}
	}
	if err != nil {
		return err
	}
	if err = work.Sync(); err != nil {
		return err
	}
	if err = os.Remove(journal); err != nil {
		return err
	}
	if err = work.Sync(); err != nil {
		return err
	}
	return os.RemoveAll(txn)
}

func (op routerEdit) undo(dir string, work *os.File, slot string) (err error) {
	path := filepath.Join(work.Name(), slot)
	saved, err := os.Lstat(path)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	// Either the original has not been displaced, or the creation still sits in its slot.
	if (op.HadOld && missing) || (!op.HadOld && !missing) {
		return nil
	}
	if op.SHA == "" {
		if !op.HadOld {
			return errors.New("invalid router deletion record")
		}
		parent, err := routerEditParent(dir, op.Path, false)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, parent.Close()) }()
		err = createRouterFile(int(work.Fd()), slot, int(parent.Fd()), filepath.Base(op.Path))
		if errors.Is(err, unix.EEXIST) {
			return nil
		} // newer file recreated by the agent
		if err != nil {
			return err
		}
		return parent.Sync()
	}
	witness, err := os.Lstat(path + ".new")
	if err != nil {
		return err
	}
	if !missing && os.SameFile(witness, saved) {
		return nil
	} // exchange never ran
	parent, err := routerEditParent(dir, op.Path, false)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	f, err := openRouterLeaf(parent, op.Path)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	cur, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(witness, cur) || !cur.ModTime().Equal(op.Mod) {
		return nil
	}
	sum, err := xferDigest(context.Background(), f)
	if err != nil {
		return err
	}
	if sum != op.SHA {
		return nil // in-place edit with a restored timestamp
	}
	// Hashing a large file may take seconds. Recheck its live name before undo.
	live, err := openRouterLeaf(parent, op.Path)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
		return nil
	}
	if err != nil {
		return err
	}
	latest, err := live.Stat()
	if err = errors.Join(err, live.Close()); err != nil {
		return err
	}
	if !os.SameFile(cur, latest) || latest.Size() != cur.Size() || !latest.ModTime().Equal(op.Mod) {
		return nil
	}
	to, name := int(parent.Fd()), filepath.Base(op.Path)
	if op.HadOld {
		err = unix.Renameat(int(work.Fd()), slot, to, name)
	} else {
		err = unix.Unlinkat(to, name, 0)
	}
	if err != nil {
		return err
	}
	return parent.Sync()
}
