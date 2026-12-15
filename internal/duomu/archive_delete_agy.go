package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const agyDeleteIndex = "conversation_summaries.db"

var agyConversationSuffixes = []string{".db", ".db-wal", ".db-shm", ".db-journal", ".pb"}

func (s *Server) archivedAgySize(ctx context.Context, target sessionLifecycle) (int64, error) {
	var bytes int64
	err := withAgyDeleteRoots(s.home, target.Session, func(roots []agyDeleteRoot) error {
		for _, root := range roots {
			paths, err := agyDeleteFiles(root.Root, target.Session)
			if err != nil {
				return err
			}
			for _, path := range paths {
				err := fs.WalkDir(root.FS(), path, func(path string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if err := ctx.Err(); err != nil {
						return err
					}
					if entry.Type().IsRegular() {
						info, err := root.Lstat(path)
						if err != nil {
							return err
						}
						bytes += info.Size()
					}
					return nil
				})
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	return bytes, err
}

func (s *Server) deleteArchivedAgy(ctx context.Context, target sessionLifecycle) error {
	return deleteAgyArchive(ctx, s.home, target, checkAgyDeleteWriters)
}

// Every CLI or desktop backend with an in-memory summary can put the deleted
// record back, even when it is working on another conversation.
func checkAgyDeleteWriters(ctx context.Context) error {
	procs, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "comm=").Output()
	if err != nil {
		return err
	}
	for _, p := range strings.Split(string(procs), "\n") {
		name := strings.ToLower(filepath.Base(strings.TrimSpace(p)))
		if externalKinds[name] == "agy" || strings.HasPrefix(name, "language_server") ||
			strings.HasPrefix(name, "antigravity-") || strings.HasPrefix(name, "antigravity ") {
			return fmt.Errorf("%w：请退出这台电脑上的 Antigravity 和 CLI 后重试", errArchiveOccupied)
		}
	}
	return nil
}

type agyDeleteRoot struct {
	*os.Root
	path string
}

func withAgyDeleteRoots(home, id string, run func([]agyDeleteRoot) error) error {
	if !conversationRe.MatchString(id) || !validLifecycleSession(id) {
		return errors.New("无效的 Antigravity 会话 ID")
	}
	dir, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer dir.Close()
	var roots []agyDeleteRoot
	for _, name := range []string{".gemini", ".gemini/antigravity", ".gemini/antigravity-cli"} {
		info, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("Antigravity 数据目录不是普通目录")
		}
		if name == ".gemini" {
			continue
		}
		root, err := dir.OpenRoot(name)
		if err != nil {
			return err
		}
		defer root.Close()
		for _, subdir := range []string{"conversations", "brain", "annotations", "presence", "cache"} {
			info, err := root.Lstat(subdir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return errors.New("Antigravity 会话目录不是普通目录")
			}
		}
		roots = append(roots, agyDeleteRoot{root, filepath.Join(home, name)})
	}
	return run(roots)
}

type agyDeleteStore struct {
	root   *os.Root
	files  []string
	caches []agyDeleteCache
	tx     *sql.Tx
}

func deleteAgyArchive(ctx context.Context, home string, target sessionLifecycle, checkWriters func(context.Context) error) error {
	if !validDeleteArchive(target) || target.Kind != "agy" {
		return errArchiveIdentity
	}
	id := target.Session
	return withAgyDeleteRoots(home, id, func(roots []agyDeleteRoot) (err error) {
		if err := checkWriters(ctx); err != nil {
			return err
		}

		var stores []agyDeleteStore
		var native, present bool
		deleted := false
		for _, root := range roots {
			files, err := agyDeleteFiles(root.Root, id)
			if err != nil {
				return err
			}
			caches, err := planAgyDeleteCaches(root.Root, id)
			if err != nil {
				return err
			}
			present = present || len(files) != 0 || len(caches) != 0

			store := agyDeleteStore{root: root.Root, files: files, caches: caches}
			lock, err := lockAgyDelete(root.Root, id)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, lock.release(deleted)) }()

			db, err := openAgyDeleteIndex(root)
			if err != nil {
				return err
			}
			if db != nil {
				defer db.Close()
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer tx.Rollback()
				store.tx = tx
				archived, err := checkAgyDeleteIndex(ctx, tx, id)
				if err != nil {
					return err
				}
				native = native || archived
				hadIndex, err := deleteAgyIndexRows(ctx, tx, id)
				if err != nil {
					return err
				}
				present = present || hadIndex
			}
			stores = append(stores, store)
		}
		if !target.NativeAt.IsZero() && !native && present {
			return errArchiveVersion
		}
		if err := checkWriters(ctx); err != nil {
			return err
		}
		for _, store := range stores {
			for _, cache := range store.caches {
				if err := cache.replace(store.root); err != nil {
					return err
				}
			}
			for _, path := range store.files {
				if path == filepath.Join("presence", id+".lock") {
					continue
				}
				if err := store.root.RemoveAll(path); err != nil {
					return err
				}
			}
		}
		for _, store := range stores {
			if store.tx != nil {
				if err := store.tx.Commit(); err != nil {
					return err
				}
			}
		}
		deleted = true
		return nil
	})
}

func agyDeleteFiles(root *os.Root, id string) ([]string, error) {
	paths := []string{filepath.Join("brain", id), filepath.Join("annotations", id+".pbtxt"), filepath.Join("presence", id+".lock")}
	for _, suffix := range agyConversationSuffixes {
		paths = append(paths, filepath.Join("conversations", id+suffix))
	}
	var found []string
	for _, path := range paths {
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if path == paths[0] && info.IsDir() || path != paths[0] && info.Mode().IsRegular() {
			found = append(found, path)
			continue
		}
		return nil, errors.New("Antigravity 会话文件类型与预期不同")
	}
	return found, nil
}

type agyDeleteLock struct {
	root    *os.Root
	path    string
	file    *os.File
	created bool
}

func lockAgyDelete(root *os.Root, id string) (agyDeleteLock, error) {
	if err := root.Mkdir("presence", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return agyDeleteLock{}, err
	}
	path := filepath.Join("presence", id+".lock")
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	created := err == nil
	if errors.Is(err, os.ErrExist) {
		f, err = root.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	}
	if err != nil {
		return agyDeleteLock{}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errArchiveOccupied
		}
		return agyDeleteLock{}, errors.Join(err, f.Close())
	}
	return agyDeleteLock{root, path, f, created}, nil
}

func (l agyDeleteLock) release(deleted bool) (err error) {
	defer func() { err = errors.Join(err, l.file.Close()) }()
	if !deleted && !l.created {
		return nil
	}
	held, err := l.file.Stat()
	if err != nil {
		return err
	}
	current, err := l.root.Lstat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(held, current) {
		return errArchiveIdentity
	}
	err = l.root.Remove(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func openAgyDeleteIndex(root agyDeleteRoot) (*sql.DB, error) {
	for _, name := range []string{agyDeleteIndex, agyDeleteIndex + "-wal", agyDeleteIndex + "-shm", agyDeleteIndex + "-journal"} {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			if name == agyDeleteIndex {
				return nil, nil
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return nil, errors.New("Antigravity 会话索引不是独立的普通文件")
		}
	}
	// SQLite opens by absolute pathname. Confirm it still resolves to the
	// directory already held by the confined root before passing it over.
	dir, err := os.Lstat(root.path)
	if err != nil {
		return nil, err
	}
	pinned, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(dir, pinned) {
		return nil, errArchiveIdentity
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(root.path, agyDeleteIndex), RawQuery: "mode=rw&_txlock=immediate&_pragma=busy_timeout(2000)"}
	return sql.Open("sqlite", dsn.String())
}

func agyDeleteHasTable(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", name).Scan(&exists)
	return exists, err
}

func checkAgyDeleteIndex(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	hasSummary, err := agyDeleteHasTable(ctx, tx, "conversation_summaries")
	if err != nil {
		return false, err
	}
	if hasSummary {
		var status string
		var pending bool
		err := tx.QueryRowContext(ctx, `SELECT status, not_fully_idle FROM conversation_summaries WHERE conversation_id=?`, id).Scan(&status, &pending)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil && (pending || status == "CASCADE_RUN_STATUS_RUNNING") {
			return false, errArchiveOccupied
		}
	}
	hasFTS, err := agyDeleteHasTable(ctx, tx, "conversations_fts")
	if err != nil || !hasFTS {
		return false, err
	}
	var archived bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM conversations_fts WHERE conversation_id=? AND chunk_index=-1 AND archived=1)`, id).Scan(&archived)
	return archived, err
}

func deleteAgyIndexRows(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var present bool
	for _, query := range []struct {
		table, sql string
		args       []any
	}{
		{"conversations_fts", "DELETE FROM conversations_fts WHERE conversation_id=?", []any{id}},
		{"conversation_parents", "DELETE FROM conversation_parents WHERE conversation_id=? OR parent_id=?", []any{id, id}},
		{"conversation_summaries", "DELETE FROM conversation_summaries WHERE conversation_id=?", []any{id}},
	} {
		exists, err := agyDeleteHasTable(ctx, tx, query.table)
		if err != nil {
			return false, err
		}
		if exists {
			result, err := tx.ExecContext(ctx, query.sql, query.args...)
			if err != nil {
				return false, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return false, err
			}
			present = present || n != 0
		}
	}
	return present, nil
}
