package duomu

import "golang.org/x/sys/unix"

func diskMountPoints() (map[string]bool, error) {
	for {
		count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		mounts := make([]unix.Statfs_t, count+1)
		n, err := unix.Getfsstat(mounts, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		if n >= len(mounts) {
			continue
		}
		points := make(map[string]bool, n)
		for _, mount := range mounts[:n] {
			points[unix.ByteSliceToString(mount.Mntonname[:])] = true
		}
		return points, nil
	}
}
