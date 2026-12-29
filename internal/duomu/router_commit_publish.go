package duomu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Each durable publication is final. A retry reconciles the live directory
// against the last recorded base, including edits by older versions.
func (b *routerBatch) publish(ctx context.Context, lock, unlock func(), applied func(string) error) (err error) {
	if err = ctx.Err(); err != nil || len(b.ops) == 0 {
		return err
	}
	if (lock == nil) != (unlock == nil) {
		return errors.New("incomplete router publication lock")
	}
	if err = os.MkdirAll(b.dir, 0700); err != nil {
		return err
	}
	guard, err := os.Open(filepath.Dir(filepath.Clean(b.dir)))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close()) }()
	if err = unix.Flock(int(guard.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("lock router publication: %w", err)
	}
	for _, op := range b.ops {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = op.publish(ctx, b.dir, lock, unlock); err != nil {
			return fmt.Errorf("publish %q: %w", op.path, err)
		}
		if applied != nil {
			if err = applied(op.path); err != nil {
				return fmt.Errorf("record publication %q: %w", op.path, err)
			}
		}
	}
	return ctx.Err()
}

func (op routerEdit) publish(ctx context.Context, dir string, lock, unlock func()) (err error) {
	// Only create parents that were absent at preflight. Directory creation
	// fsyncs each new link, so it must also stay outside the caller's lock.
	if op.parent == nil {
		created, e := routerEditParent(dir, op.path, true)
		if e != nil {
			return e
		}
		op.parent, e = created.Stat()
		if e = errors.Join(e, created.Close()); e != nil {
			return e
		}
	}
	var stage *os.File
	if op.part != "" {
		stage, err = routerEditParent(filepath.Dir(op.part), filepath.Base(op.part), false)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, stage.Close()) }()
	}
	if lock != nil {
		lock()
	}
	parent, err := op.install(ctx, dir, stage)
	if unlock != nil {
		unlock()
	}
	if err != nil {
		return err
	}
	err = errors.Join(parent.Sync(), parent.Close())
	if stage != nil {
		err = errors.Join(err, stage.Sync())
	}
	return err
}

// Re-open from the root after acquiring the caller's lock. Never publish into
// a stale descriptor after the agent has moved or removed the parent.
func (op routerEdit) install(ctx context.Context, dir string, stage *os.File) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if stage != nil {
		src, part := int(stage.Fd()), filepath.Base(op.part)
		if err := checkRouterStamp(stage, part, op.staged); err != nil {
			return nil, fmt.Errorf("part changed: %w", err)
		}
		if !op.mod.IsZero() {
			ts := unix.NsecToTimespec(op.mod.UnixNano())
			if err := unix.UtimesNanoAt(src, part, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return nil, err
			}
		}
	}
	parent, err := routerEditParent(dir, op.path, false)
	if err != nil {
		return nil, err
	}
	info, err := parent.Stat()
	if err == nil && !os.SameFile(info, op.parent) {
		err = errors.New("router parent changed")
	}
	if err == nil {
		err = op.installAt(parent, stage)
	}
	if err != nil {
		return nil, errors.Join(err, parent.Close())
	}
	return parent, nil
}

func (op routerEdit) installAt(parent, stage *os.File) error {
	dst, name := int(parent.Fd()), filepath.Base(op.path)
	if op.prior != (uploadStamp{}) {
		if err := checkRouterStamp(parent, name, op.prior); err != nil {
			return fmt.Errorf("target changed: %w", err)
		}
	}
	if stage == nil {
		// Unlinkat without AT_REMOVEDIR can never remove an arriving directory.
		return unix.Unlinkat(dst, name, 0)
	}
	src, part := int(stage.Fd()), filepath.Base(op.part)
	if op.prior == (uploadStamp{}) {
		return createRouterFile(src, part, dst, name)
	}
	// Plain rename refuses a directory at the destination. Exchanging names
	// here could move a racing directory, including user files, into staging.
	return unix.Renameat(src, part, dst, name)
}

func checkRouterStamp(parent *os.File, name string, want uploadStamp) (err error) {
	f, err := openRouterLeaf(parent, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	got, err := routerStamp(f)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("file identity or metadata changed")
	}
	return nil
}
