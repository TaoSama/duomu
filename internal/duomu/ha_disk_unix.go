//go:build unix

package duomu

import "syscall"

func diskFreeGB(path string) int64 {
	if path == "" {
		return 0
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	avail := uint64(st.Bavail) * uint64(st.Bsize)
	return int64(avail / (1024 * 1024 * 1024))
}
