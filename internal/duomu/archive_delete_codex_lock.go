package duomu

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"syscall"
)

const codexWriterDirectory = "thread-writer-locks"

func acquireCodexArchiveWriter(root *os.Root, id string) (func(), error) {
	if err := root.Mkdir(codexWriterDirectory, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if err := codexDeleteDirectory(root, codexWriterDirectory); err != nil {
		return nil, err
	}
	coord, err := openCodexDeleteLock(root, ".coordination.lock")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(coord.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		closeCodexFile(coord)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, archiveUserError("Codex 正在更新会话锁，请重试")
		}
		return nil, err
	}
	writerName := id + ".lock"
	writer, err := openCodexDeleteLock(root, writerName)
	if err == nil {
		err = syscall.Flock(int(writer.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			closeCodexFile(writer)
		}
	}
	closeCodexFile(coord)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, errArchiveOccupied
	}
	if err != nil {
		return nil, err
	}
	return func() {
		// Only remove a lock file while holding exclusive directory
		// coordination. Otherwise Codex can reclaim the released lock.
		coord, err := openCodexDeleteLock(root, ".coordination.lock")
		if err != nil {
			closeCodexFile(writer)
			log.Printf("open Codex writer coordination for cleanup: %v", err)
			return
		}
		defer closeCodexFile(coord)
		err = syscall.Flock(int(coord.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		closeCodexFile(writer)
		if err != nil {
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				log.Printf("lock Codex writer coordination for cleanup: %v", err)
			}
			return
		}
		if err := root.Remove(filepath.Join(codexWriterDirectory, writerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("clean up Codex writer lock: %v", err)
		}
	}, nil
}

func openCodexDeleteLock(root *os.Root, name string) (*os.File, error) {
	path := filepath.Join(codexWriterDirectory, name)
	if err := regularCodexDeleteFile(root, path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return root.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
}
