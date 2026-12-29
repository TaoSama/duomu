package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Keep the agent's working directory inode. A sibling journal holds the staged
// files, then the displaced originals, until every directory update is durable.
// Both entry points run under the caller's router sync lock.
type routerEdit struct {
	Path          string
	HadOld        bool
	SHA           string // empty for deletions
	Mod           time.Time
	prior, staged fs.FileInfo
}

const routerUndo = "undo.json"

func routerTxnDir(dir string) string {
	return filepath.Clean(dir) + ".sync-transaction"
}

func commitRouterBatch(ctx context.Context, dir string, changes routerChanges, before map[string]routerFile, staged map[string]string) (err error) {
	if err = ctx.Err(); err != nil || changes.empty() {
		return err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := lockRouterBatch(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	txn := routerTxnDir(dir)
	if err = os.Mkdir(txn, 0700); err != nil {
		return fmt.Errorf("start router transaction: %w", err)
	}
	defer func() { err = errors.Join(err, recoverRouterBatchLocked(dir)) }()
	work, err := os.Open(txn)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, work.Close()) }()
	ops, err := planRouterEdits(ctx, dir, txn, changes, before, staged)
	if err != nil {
		return err
	}
	body, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	journal := filepath.Join(txn, routerUndo)
	if err = replaceArchiveFile(journal, body, 0600); err != nil {
		return err
	}
	if err = work.Sync(); err != nil {
		return err
	}
	if err = lock.Sync(); err != nil {
		return err
	}
	for i, op := range ops {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = op.publish(dir, work, strconv.Itoa(i)); err != nil {
			return fmt.Errorf("publish %q: %w", op.Path, err)
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = work.Sync(); err != nil {
		return err
	}
	// Unlinking the undo record is the commit point. A crash during cleanup
	// can leave garbage, but cannot resurrect a partially removed backup set.
	if err = os.Remove(journal); err != nil {
		return err
	}
	return work.Sync()
}

// The parent inode survives transaction creation and cleanup. Use a separate
// open file description for each attempt so startup recovery cannot mistake
// a live writer's journal (or preflight directory) for an abandoned one.
func lockRouterBatch(dir string) (*os.File, error) {
	f, err := os.Open(filepath.Dir(filepath.Clean(dir)))
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("lock router transaction: %w", err), f.Close())
	}
	return f, nil
}

func planRouterEdits(ctx context.Context, dir, txn string, c routerChanges, before map[string]routerFile, staged map[string]string) ([]routerEdit, error) {
	names := append([]string(nil), c.Del...)
	for p := range c.DelIfHash {
		names = append(names, p)
	}
	for p := range c.Put {
		names = append(names, p)
	}
	for p := range c.Replace {
		names = append(names, p)
	}
	sort.Strings(names)
	ops := make([]routerEdit, 0, len(names))
	for i, p := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i > 0 && names[i-1] == p {
			return nil, fmt.Errorf("duplicate router edit %q", p)
		}
		old, exists := before[p]
		op := routerEdit{Path: p, HadOld: exists}
		next, put := c.Put[p]
		expected, conditional := c.DelIfHash[p]
		if f, ok := c.Replace[p]; ok {
			next, put, expected, conditional = f, true, f.Replace, true
		}
		if conditional && (expected == "" || !exists || expected != old.SHA || isRemoteGeminiRulePath(p)) {
			return nil, fmt.Errorf("router condition failed for %q", p)
		}
		info, head, err := inspectRouterEdit(ctx, dir, p, old, exists)
		if err != nil {
			return nil, fmt.Errorf("check target %q: %w", p, err)
		}
		op.prior = info
		if exists && isRemoteGeminiRulePath(p) && p != "GEMINI.md" && !bytes.HasPrefix(head, []byte(geminiRuleHeader)) {
			return nil, fmt.Errorf("unmanaged router rule %q", p)
		}
		if put {
			slot := filepath.Join(txn, strconv.Itoa(len(ops)))
			if err := os.Rename(staged[p], slot); err != nil {
				return nil, err
			}
			fi, err := os.Lstat(slot)
			if err != nil {
				return nil, err
			}
			if !fi.Mode().IsRegular() || fi.Size() != next.Size || next.SHA == "" {
				return nil, fmt.Errorf("invalid staged router file %q", p)
			}
			op.staged = fi
			// Once moved, the sender's resume path can no longer substitute a
			// different file between verification and publication.
			part := xferPart{path: slot, sha: next.SHA, size: next.Size}
			if err := part.verify(ctx); err != nil {
				return nil, fmt.Errorf("verify staged router file %q: %w", p, err)
			}
			if p == routerTaskIndexPath {
				in, err := os.Open(slot)
				if err != nil {
					return nil, err
				}
				prefix, err := readRouterHeader(in)
				if err = errors.Join(err, in.Close()); err != nil {
					return nil, err
				}
				if generatedTaskIndex(prefix) && (taskIndexNameConflict(before) || exists && !generatedTaskIndex(head) && next.Replace != old.SHA) {
					return nil, fmt.Errorf("router task index conflicts with user file %q", p)
				}
			}
			if !next.Mod.IsZero() {
				if err := os.Chtimes(slot, next.Mod, next.Mod); err != nil {
					return nil, err
				}
				fi, err = os.Stat(slot)
				if err != nil {
					return nil, err
				}
			}
			op.Mod, op.SHA = fi.ModTime(), next.SHA
			// Keep an inode witness so recovery never rolls back another writer's replacement.
			if err := os.Link(slot, slot+".new"); err != nil {
				return nil, err
			}
		}
		if put || exists {
			ops = append(ops, op)
		}
	}
	return ops, nil
}

func readRouterHeader(f *os.File) ([]byte, error) {
	n := max(len(geminiRuleHeader), len(taskIndexHeader), len(legacyTaskIndexHeader))
	return io.ReadAll(io.LimitReader(f, int64(n)))
}

// Open every path component relative to a pinned directory, never following
// symlinks, even if the agent renames a parent during validation or publication.
func routerEditParent(dir, p string, create bool) (*os.File, error) {
	if _, err := routerPath(dir, p); err != nil {
		return nil, err
	}
	if !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, "\\\x00") {
		return nil, fmt.Errorf("invalid router path %q", p)
	}
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW
	fd, err := unix.Open(filepath.Clean(dir), flags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(p, "/")
	for _, part := range parts[:len(parts)-1] {
		child, e := unix.Openat(fd, part, flags, 0)
		if errors.Is(e, unix.ENOENT) && create {
			e = unix.Mkdirat(fd, part, 0700)
			if e == nil {
				e = unix.Fsync(fd)
			}
			if e == nil {
				child, e = unix.Openat(fd, part, flags, 0)
			}
		}
		if closeErr := unix.Close(fd); e != nil || closeErr != nil {
			if e == nil {
				e = unix.Close(child)
			}
			return nil, errors.Join(e, closeErr)
		}
		fd = child
	}
	return os.NewFile(uintptr(fd), filepath.Dir(p)), nil
}

func openRouterLeaf(parent *os.File, p string) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), filepath.Base(p), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), p), nil
}

func inspectRouterEdit(ctx context.Context, dir, p string, old routerFile, exists bool) (info fs.FileInfo, header []byte, err error) {
	parent, err := routerEditParent(dir, p, false)
	if !exists && errors.Is(err, unix.ENOENT) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	f, err := openRouterLeaf(parent, p)
	if !exists && errors.Is(err, unix.ENOENT) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err = f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !exists || !info.Mode().IsRegular() || info.Size() != old.Size || !old.Mod.IsZero() && !info.ModTime().Equal(old.Mod) {
		return nil, nil, errors.New("router target changed")
	}
	header, err = readRouterHeader(f)
	if err != nil {
		return nil, nil, err
	}
	sum, err := xferDigest(ctx, io.MultiReader(bytes.NewReader(header), f))
	if err != nil {
		return nil, nil, err
	}
	if sum != old.SHA {
		return nil, nil, errors.New("router target hash changed")
	}
	return info, header, nil
}
