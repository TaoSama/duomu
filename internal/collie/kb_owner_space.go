package collie

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
)

var errKBTargetSpace = errors.New("目标电脑空间不足，无法迁移知识库")

type kbOwnerDiskSpace struct {
	Available uint64 `json:"available"`
	Bytes     uint64 `json:"bytes"`
}

func (o *kbOwnerRuntime) diskSpace(measure bool) (kbOwnerDiskSpace, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var space kbOwnerDiskSpace
	for dir := o.root; ; dir = filepath.Dir(dir) {
		var stats syscall.Statfs_t
		err := syscall.Statfs(dir, &stats)
		if err == nil {
			space.Available = uint64(stats.Bavail) * uint64(stats.Bsize)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return space, err
		}
	}
	if !measure {
		return space, nil
	}
	err := filepath.WalkDir(o.livePath(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == o.livePath() && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if entry.IsDir() || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		space.Bytes += uint64(info.Size())
		return nil
	})
	return space, err
}
