package duomu

import (
	"context"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Each hub owns one cache. Serialize only inventory builders, never DB sync
// or lease operations. Replacing the map drops vanished paths after each walk.
type haUploadCache struct {
	mu    sync.Mutex
	files map[string]cachedHAUpload
}

type uploadStamp struct {
	dev, ino           uint64
	size, mtime, ctime int64
}

// A timestamp may still alias another write on coarse filesystems.
const haTimestampWindow = 2 * time.Second

func haFileStamp(st *unix.Stat_t) uploadStamp {
	return uploadStamp{dev: uint64(st.Dev), ino: uint64(st.Ino), size: st.Size, mtime: st.Mtim.Nano(), ctime: st.Ctim.Nano()}
}

type cachedHAUpload struct {
	stamp  uploadStamp
	digest string
}

func (c *haUploadCache) index(ctx context.Context, dir string, now time.Time, hash func(string, string) (string, error)) (string, uploadInventory, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	root, err := ensureNoSymlinkSubdir(dir, "uploads")
	if err != nil {
		return "", nil, err
	}
	files, err := walkUploadFiles(ctx, root)
	if err != nil {
		return "", nil, err
	}
	next := make(map[string]cachedHAUpload, len(files))
	inv := make(uploadInventory, len(files))
	// Don't cache entries while coarse filesystem timestamps could mask a rewrite.
	stableBefore := now.Add(-haTimestampWindow).UnixNano()
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		var st unix.Stat_t
		if err := unix.Lstat(f.absPath, &st); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", nil, err
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		stamp := haFileStamp(&st)
		entry, ok := c.files[f.relPath]
		if !ok || entry.stamp != stamp || stamp.ctime >= stableBefore {
			digest, err := hash(root, f.relPath)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return "", nil, err
			}
			entry = cachedHAUpload{stamp: stamp, digest: digest}
		}
		if stamp.ctime < stableBefore {
			next[f.relPath] = entry
		}
		inv[f.relPath] = entry.digest
	}
	c.files = next
	return root, inv, nil
}
