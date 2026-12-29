package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Preflight is read-only with respect to the live tree. Completed parts stay
// at their resume paths until their individual names are published.
type routerBatch struct {
	dir string
	ops []routerEdit
}

type routerEdit struct {
	path, part    string
	mod           time.Time
	parent        fs.FileInfo
	prior, staged uploadStamp
}

func commitRouterBatch(ctx context.Context, dir string, changes routerChanges, before map[string]routerFile, staged map[string]string) error {
	batch, err := prepareRouterBatch(ctx, dir, changes, before, staged)
	if err != nil {
		return err
	}
	return batch.publish(ctx, nil, nil, nil)
}

func prepareRouterBatch(ctx context.Context, dir string, c routerChanges, before map[string]routerFile, staged map[string]string) (*routerBatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
		op := routerEdit{path: p}
		next, put := c.Put[p]
		expected, conditional := c.DelIfHash[p]
		if f, ok := c.Replace[p]; ok {
			next, put, expected, conditional = f, true, f.Replace, true
		}
		if conditional && (expected == "" || !exists || expected != old.SHA || isRemoteGeminiRulePath(p)) {
			return nil, fmt.Errorf("router condition failed for %q", p)
		}
		head, err := op.inspect(ctx, dir, old, exists)
		if err != nil {
			return nil, fmt.Errorf("check target %q: %w", p, err)
		}
		if exists && isRemoteGeminiRulePath(p) && p != "GEMINI.md" && !bytes.HasPrefix(head, []byte(geminiRuleHeader)) {
			return nil, fmt.Errorf("unmanaged router rule %q", p)
		}
		if put {
			if j := sort.SearchStrings(names, p+"/"); j < len(names) && strings.HasPrefix(names[j], p+"/") {
				return nil, fmt.Errorf("router edit uses %q as both file and directory", p)
			}
			op.part, op.mod = staged[p], next.Mod
			if op.part == "" || !xferHashValid(next.SHA) || next.Size < 0 || next.Size > routerBlobLimit {
				return nil, fmt.Errorf("invalid staged router file %q", p)
			}
			part := xferPart{path: op.part, sha: next.SHA, size: next.Size}
			prefix, err := op.verify(ctx, part)
			if err != nil {
				return nil, fmt.Errorf("verify staged router file %q: %w", p, err)
			}
			if p == routerTaskIndexPath && generatedTaskIndex(prefix) && (taskIndexNameConflict(before) || exists && !generatedTaskIndex(head) && next.Replace != old.SHA) {
				return nil, fmt.Errorf("router task index conflicts with user file %q", p)
			}
		}
		if put || exists {
			ops = append(ops, op)
		}
	}
	return &routerBatch{dir: dir, ops: ops}, nil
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

func (op *routerEdit) inspect(ctx context.Context, dir string, old routerFile, exists bool) (header []byte, err error) {
	parent, err := routerEditParent(dir, op.path, false)
	if !exists && errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	op.parent, err = parent.Stat()
	if err != nil {
		return nil, err
	}
	f, err := openRouterLeaf(parent, op.path)
	if !exists && errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !exists || !info.Mode().IsRegular() || info.Size() != old.Size || !old.Mod.IsZero() && !info.ModTime().Equal(old.Mod) {
		return nil, errors.New("router target changed")
	}
	op.prior, err = routerStamp(f)
	if err != nil {
		return nil, err
	}
	header, err = readRouterHeader(f)
	if err != nil {
		return nil, err
	}
	sum, err := xferDigest(ctx, io.MultiReader(bytes.NewReader(header), f))
	if err != nil {
		return nil, err
	}
	after, err := routerStamp(f)
	if err != nil {
		return nil, err
	}
	if sum != old.SHA || after != op.prior {
		return nil, errors.New("router target changed while hashing")
	}
	return header, nil
}

// Bind verification and metadata to one descriptor, even if the resume name
// is replaced while hashing. Empty files have no chunks and are created here.
func (op *routerEdit) verify(ctx context.Context, part xferPart) (prefix []byte, err error) {
	f, err := part.open()
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	op.staged, err = routerStamp(f)
	if err != nil {
		return nil, err
	}
	if err = part.verifyFile(ctx, f); err != nil {
		return nil, err
	}
	if op.path == routerTaskIndexPath {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		prefix, err = readRouterHeader(f)
		if err != nil {
			return nil, err
		}
	}
	after, err := routerStamp(f)
	if err != nil {
		return nil, err
	}
	if after != op.staged {
		return nil, errors.New("staged router file changed while hashing")
	}
	return prefix, nil
}
