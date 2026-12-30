package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// One verified generation owns this index. It contains no file bodies or
// slices into the transfer BLOB. It is discarded with the generation.
type haRouterPoll struct {
	haRouterManifest
	mu           sync.Mutex
	stamps       map[string]uploadStamp
	buf          []byte
	stableBefore int64
}

func newHARouterPoll(data []byte) (*haRouterPoll, error) {
	m, _, err := readHARouterManifest(data)
	if err != nil {
		return nil, err
	}
	return &haRouterPoll{haRouterManifest: m, stamps: make(map[string]uploadStamp, len(m.Files)), buf: make([]byte, 32<<10)}, nil
}

var errRouterChanged = errors.New("Router directory changed")

// Compare identity before reading. Like the upload cache, rehash recent
// files even when the timestamps appear equal on a coarse filesystem.
func (p *haRouterPoll) checkFile(root *os.Root, name string, info os.FileInfo) (routerFile, error) {
	want, ok := p.Files[name]
	if !ok || int64(want.Size) != info.Size() {
		return routerFile{}, errRouterChanged
	}
	path := filepath.Join(root.Name(), name)
	before, err := routerPollStamp(path)
	if err != nil {
		return routerFile{}, err
	}
	if st, hit := p.stamps[name]; !hit || st != before || before.ctime >= p.stableBefore {
		f, err := root.Open(name)
		if err != nil {
			return routerFile{}, err
		}
		h := sha256.New()
		n, copyErr := io.CopyBuffer(h, io.LimitReader(f, info.Size()+1), p.buf)
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return routerFile{}, err
		}
		after, err := routerPollStamp(path)
		if err != nil {
			return routerFile{}, err
		}
		if before != after || n != info.Size() || hex.EncodeToString(h.Sum(nil)) != want.SHA {
			return routerFile{}, errRouterChanged
		}
		if before.ctime < p.stableBefore {
			p.stamps[name] = before
		} else {
			delete(p.stamps, name)
		}
	}
	return routerFile{Mod: info.ModTime(), Size: info.Size(), SHA: want.SHA}, nil
}

func routerStampSettled(st uploadStamp) bool {
	return st.ctime < time.Now().Add(-haTimestampWindow).UnixNano()
}

func routerPollStamp(path string) (uploadStamp, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return uploadStamp{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return uploadStamp{}, fmt.Errorf("not a regular Router file: %s", path)
	}
	return haFileStamp(&st), nil
}

func (p *haRouterPoll) check(ctx context.Context, dir string, source bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil {
		return errRouterChanged
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stableBefore = time.Now().Add(-haTimestampWindow).UnixNano()
	if source {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), haRouterIntentName)); !os.IsNotExist(err) {
			return errRouterChanged
		}
		if _, err := os.Lstat(dir); os.IsNotExist(err) && len(p.Files) == 0 && len(p.Deleted) == 0 {
			return nil
		}
	}
	files, err := walkHARouterTree(ctx, dir, p)
	if err != nil {
		return err
	}
	if len(files) != len(p.Files) {
		return errRouterChanged
	}
	if !source {
		return nil
	}
	for name, f := range files {
		if !p.Files[name].Mod.Equal(f.Mod) {
			return errRouterChanged
		}
	}
	deleted, err := routerDeletionSnapshot(dir, files)
	if err != nil {
		return err
	}
	if !maps.Equal(deleted, p.Deleted) {
		return errRouterChanged
	}
	return nil
}

func (s HARouterStatus) checkReplica(ctx context.Context, path string, epoch, seq uint64) error {
	if !s.Verified || s.Epoch != epoch || s.Seq != seq || !validHARouterDigest(s.Digest) {
		return errRouterChanged
	}
	return s.poll.check(ctx, filepath.Join(filepath.Dir(path), "router", s.Digest), false)
}
