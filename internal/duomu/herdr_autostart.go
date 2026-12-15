package duomu

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const maxHerdrSymlinkHops = 40

func defaultHerdrSocket(home string) string {
	return filepath.Join(home, ".config/herdr/herdr.sock")
}

func canAutoStartHerdr(socket string) bool {
	if socket == "" || os.Getenv("COLLIE_NO_AUTO_HERDR") == "1" {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	got, ok := resolveHerdrSocketPath(socket)
	if !ok {
		return false
	}
	want, ok := resolveHerdrSocketPath(defaultHerdrSocket(home))
	if !ok {
		return false
	}
	return got == want
}

// resolveHerdrSocketPath resolves a Unix socket filesystem path with kernel
// lookup semantics: Linux abstract addresses and paths requiring the target to
// be a directory (trailing "/", ".", or "..") are rejected, while symlinks
// (including a final symlink pointing to a not-yet-created default socket) are
// expanded before handling "..".
func resolveHerdrSocketPath(path string) (string, bool) {
	sep := string(filepath.Separator)
	if path == "" || strings.ContainsRune(path, 0) || strings.HasSuffix(path, sep) {
		return "", false
	}
	if runtime.GOOS == "linux" && strings.HasPrefix(path, "@") {
		return "", false
	}

	var cur, rest string
	if filepath.IsAbs(path) {
		vol := filepath.VolumeName(path)
		cur = vol + sep
		rest = strings.TrimPrefix(path[len(vol):], sep)
	} else {
		wd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		if resolved, err := filepath.EvalSymlinks(wd); err == nil {
			wd = resolved
		}
		cur = wd
		rest = path
	}

	segs := strings.Split(rest, sep)
	hops := 0
	missing := false
	for len(segs) > 0 {
		seg := segs[0]
		segs = segs[1:]
		isLast := len(segs) == 0

		switch seg {
		case "", ".":
			if isLast {
				return "", false
			}
			continue
		case "..":
			if isLast || missing {
				return "", false
			}
			fi, err := os.Stat(cur)
			if err != nil || !fi.IsDir() {
				return "", false
			}
			cur = filepath.Dir(cur)
		default:
			next := filepath.Join(cur, seg)
			if missing {
				cur = next
				continue
			}
			fi, err := os.Lstat(next)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					missing = true
					cur = next
					continue
				}
				return "", false
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				hops++
				if hops > maxHerdrSymlinkHops {
					return "", false
				}
				target, err := os.Readlink(next)
				if err != nil || target == "" {
					return "", false
				}
				if isLast && strings.HasSuffix(target, sep) {
					return "", false
				}
				var targetRest string
				if filepath.IsAbs(target) {
					vol := filepath.VolumeName(target)
					cur = vol + sep
					targetRest = strings.TrimPrefix(target[len(vol):], sep)
				} else {
					targetRest = target
				}
				segs = append(strings.Split(targetRest, sep), segs...)
				continue
			}
			cur = next
		}
	}
	return filepath.Clean(cur), true
}
