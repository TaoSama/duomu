//go:build !linux

package duomu

import (
	"fmt"
	"os"
	"syscall"
)

func routerDirectoryIdentity(dir string) (routerDirectoryID, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return routerDirectoryID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return routerDirectoryID{}, fmt.Errorf("invalid router directory %q", dir)
	}
	return routerDirectoryID{Dev: uint64(st.Dev), Ino: uint64(st.Ino), Birth: birthTime(info).UnixNano()}, nil
}

func routerFileBirth(path string) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	return birthTime(info).UnixNano(), nil
}
