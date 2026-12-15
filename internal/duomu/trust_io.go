package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var (
	trustFileMu                 sync.Mutex
	errClaudeTrustDeferToDialog = errors.New("existing claude state file cannot be coordinated safely; deferring to interactive trust confirmation")
)

// resolveTrustFileTarget follows symlinks so atomic updates write to the
// underlying target file without replacing the symlink itself.
func resolveTrustFileTarget(file string) (string, error) {
	cur := filepath.Clean(file)
	for range 16 {
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return cur, nil
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return cur, nil
		}
		link, err := os.Readlink(cur)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(cur), link)
		}
		cur = filepath.Clean(link)
	}
	return "", fmt.Errorf("%s: too many symlink levels", file)
}

// acquireTrustLock coordinates cross-process updates using a sibling .lock
// directory. An active lock is never stolen: callers fall back to the
// interactive trust dialog.
func acquireTrustLock(target string) (func(), error) {
	lockDir := target + ".lock"
	for attempt := range 5 {
		err := os.Mkdir(lockDir, 0o700)
		if err == nil {
			return func() { _ = os.Remove(lockDir) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if attempt < 4 {
			time.Sleep(40 * time.Millisecond)
		}
	}
	return nil, fmt.Errorf("%s: lock busy", lockDir)
}

func sameFileSnapshot(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func writeTempFile0600(dir string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".collie-trust-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

func unmarshalJSONObject(label string, b []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%s: expected JSON object", label)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("%s: expected JSON object", label)
	}
	return obj, nil
}

// updateTrustJSON merges edits into a JSON object config file while preserving
// symlinks, respecting cross-process locks, rejecting non-object/null JSON, and
// detecting concurrent external modifications before commit.
func updateTrustJSON(file string, mutate func(cfg map[string]json.RawMessage) (bool, error)) error {
	trustFileMu.Lock()
	defer trustFileMu.Unlock()

	target, err := resolveTrustFileTarget(file)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	unlock, err := acquireTrustLock(target)
	if err != nil {
		return err
	}
	defer unlock()

	for range 3 {
		curTarget, err := resolveTrustFileTarget(file)
		if err != nil {
			return err
		}
		if curTarget != target {
			return fmt.Errorf("%s: target changed concurrently", file)
		}
		beforeStat, beforeErr := os.Lstat(target)
		cfg := map[string]json.RawMessage{}
		var beforeBytes []byte
		if beforeErr == nil {
			if beforeStat.IsDir() {
				return fmt.Errorf("%s: is a directory", target)
			}
			if beforeStat.Mode()&os.ModeSymlink != 0 {
				continue
			}
			b, err := os.ReadFile(target)
			if err != nil {
				return err
			}
			beforeBytes = b
			cfg, err = unmarshalJSONObject(target, b)
			if err != nil {
				return err
			}
		} else if !errors.Is(beforeErr, os.ErrNotExist) {
			return beforeErr
		}

		changed, err := mutate(cfg)
		if err != nil || !changed {
			return err
		}
		out, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		out = append(out, '\n')

		afterStat, afterErr := os.Lstat(target)
		if errors.Is(beforeErr, os.ErrNotExist) {
			if afterErr == nil {
				continue
			}
			if !errors.Is(afterErr, os.ErrNotExist) {
				return afterErr
			}
			tmpName, err := writeTempFile0600(filepath.Dir(target), out)
			if err != nil {
				return err
			}
			linkErr := os.Link(tmpName, target)
			_ = os.Remove(tmpName)
			if linkErr == nil {
				return nil
			}
			if errors.Is(linkErr, os.ErrExist) {
				continue
			}
			return linkErr
		}

		if afterErr != nil {
			continue
		}
		if afterStat.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: replaced with symlink concurrently", target)
		}
		if !afterStat.Mode().IsRegular() {
			return fmt.Errorf("%s: refusing to overwrite non-regular file", target)
		}
		if !beforeStat.Mode().IsRegular() || !sameFileSnapshot(beforeStat, afterStat) {
			continue
		}
		curBytes, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(curBytes, beforeBytes) {
			continue
		}
		tmpName, err := writeTempFile0600(filepath.Dir(target), out)
		if err != nil {
			return err
		}
		finalStat, err := os.Lstat(target)
		if err != nil || !sameFileSnapshot(beforeStat, finalStat) {
			_ = os.Remove(tmpName)
			continue
		}
		if err := os.Rename(tmpName, target); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		return nil
	}
	return fmt.Errorf("%s: modified concurrently", target)
}

func isBlankOrNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}
