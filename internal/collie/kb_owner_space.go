package collie

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

var (
	errKBSourceSpace     = errors.New("原电脑空间不足，无法创建知识库快照")
	errKBTargetSpace     = errors.New("目标电脑空间不足，无法迁移知识库")
	errKBSourcePreflight = errors.New("原电脑暂不满足迁移条件，可重试")
	errKBTargetPreflight = errors.New("目标电脑暂不满足迁移条件，可重试")
)

type kbOwnerDiskSpace struct {
	Available     uint64 `json:"available"`
	Bytes         uint64 `json:"bytes"`
	DatabaseBytes uint64 `json:"database_bytes"`
	Entries       uint64 `json:"entries"`
	BlockSize     uint64 `json:"block_size"`
}

func (o *kbOwnerRuntime) diskSpace(measure bool, epoch uint64) (kbOwnerDiskSpace, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var space kbOwnerDiskSpace
	for dir := o.root; ; dir = filepath.Dir(dir) {
		var stats syscall.Statfs_t
		err := syscall.Statfs(dir, &stats)
		if err == nil {
			space.BlockSize = uint64(stats.Bsize)
			space.Available = kbDiskMultiply(uint64(stats.Bavail), space.BlockSize)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return space, err
		}
	}
	reclaimPath := filepath.Join(o.root, kbSnapshotScratchDir)
	if !measure {
		// Import always removes a superseded stage before storing new bytes.
		// An epoch newer than the proposed destination must never be reclaimed.
		if err := o.checkImportEpoch(epoch); err != nil {
			return space, err
		}
		reclaimPath = o.stagePath()
	}
	reclaim, err := allocatedKBSpace(reclaimPath)
	if err != nil {
		return space, err
	}
	space.Available = kbDiskAdd(space.Available, reclaim)
	if !measure {
		return space, nil
	}
	live := o.livePath()
	for _, suffix := range []string{"", "-wal"} {
		dbPath := filepath.Join(live, kbRuntimeDBFile+suffix)
		info, err := os.Lstat(dbPath)
		if errors.Is(err, fs.ErrNotExist) && suffix != "" {
			continue
		}
		if err != nil {
			return space, err
		}
		if !info.Mode().IsRegular() {
			return space, errors.New("knowledge-base database is not a regular file")
		}
		space.DatabaseBytes = kbDiskAdd(space.DatabaseBytes, uint64(info.Size()))
	}
	space.Bytes, space.Entries = space.DatabaseBytes, 1
	err = walkKBArchive(filepath.Join(live, kbRuntimeArchiveDir), func(local, _ string) error {
		info, err := os.Lstat(local)
		if err != nil {
			return err
		}
		space.Entries = kbDiskAdd(space.Entries, 1)
		if !info.IsDir() {
			space.Bytes = kbDiskAdd(space.Bytes, uint64(info.Size()))
		}
		return nil
	})
	return space, err
}

// Allocated blocks count real disk reclaimed by removing a partial copy.
// Directory accounting is included and sparse files do not inflate capacity.
func allocatedKBSpace(root string) (uint64, error) {
	var used uint64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == root {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			used = kbDiskAdd(used, kbDiskMultiply(uint64(stat.Blocks), 512))
		}
		return nil
	})
	return used, err
}

func kbDiskAdd(a, b uint64) uint64 {
	if b > math.MaxUint64-a {
		return math.MaxUint64
	}
	return a + b
}

func kbDiskMultiply(a, b uint64) uint64 {
	if b != 0 && a > math.MaxUint64/b {
		return math.MaxUint64
	}
	return a * b
}

func kbDiskRequired(bytes uint64) uint64 {
	return kbDiskAdd(bytes, max(16<<20, bytes/10))
}
