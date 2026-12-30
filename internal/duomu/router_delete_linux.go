package duomu

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// A freshly recreated directory can reuse the inode of the directory it
// replaced. Include its creation time on filesystems that expose it.
func routerDirectoryIdentity(dir string) (routerDirectoryID, error) {
	var st unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, dir, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_INO|unix.STATX_BTIME|unix.STATX_TYPE, &st)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EOPNOTSUPP) {
		var s unix.Stat_t
		if err := unix.Lstat(dir, &s); err != nil {
			return routerDirectoryID{}, err
		}
		if s.Mode&unix.S_IFMT != unix.S_IFDIR {
			return routerDirectoryID{}, fmt.Errorf("invalid router directory %q", dir)
		}
		return routerDirectoryID{Dev: uint64(s.Dev), Ino: s.Ino}, nil
	}
	if err != nil {
		return routerDirectoryID{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return routerDirectoryID{}, fmt.Errorf("invalid router directory %q", dir)
	}
	return routerDirectoryID{Dev: unix.Mkdev(st.Dev_major, st.Dev_minor), Ino: st.Ino, Birth: st.Btime.Sec*1e9 + int64(st.Btime.Nsec)}, nil
}

// Zero when the filesystem does not record a birth time.
func routerFileBirth(path string) (int64, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &st); err != nil {
		return 0, err
	}
	if st.Mask&unix.STATX_BTIME == 0 {
		return 0, nil
	}
	return st.Btime.Sec*1e9 + int64(st.Btime.Nsec), nil
}
