package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	xferChunk      = 4 << 20
	xferTTL        = 6 * time.Hour
	xferHashHeader = "X-Duomu-Chunk-SHA256"
)

var errXferChecksumMismatch = errors.New("checksum mismatch")

type xferChecksumError struct{ msg string }

func (e xferChecksumError) Error() string        { return e.msg }
func (e xferChecksumError) Is(target error) bool { return target == errXferChecksumMismatch }

type xferReader struct {
	ctx context.Context
	src io.Reader
}

func (r xferReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

func xferDigest(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, xferReader{ctx, r}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func xferHashValid(sum string) bool {
	if len(sum) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(sum)
	return err == nil && strings.ToLower(sum) == sum
}

// Callers serialize access to a staging directory. Scope, path and content
// bind the resume point to its owner even across process restarts.
type xferPart struct {
	path, sha string
	size      int64
}

func newXferPart(dir, owner, name, sha string, size, limit int64) (xferPart, error) {
	if size < 0 || size > limit || !xferHashValid(sha) || owner == "" || name == "" {
		return xferPart{}, fmt.Errorf("invalid transfer metadata for %q (%d bytes)", name, size)
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%d:%s", owner, name, size, sha)))
	return xferPart{filepath.Join(dir, hex.EncodeToString(id[:])+".part"), sha, size}, nil
}

func (p xferPart) open() (*os.File, error) {
	return p.openPart(p.size == 0)
}

func (p xferPart) openPart(create bool) (*os.File, error) {
	flags := os.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(p.path, flags, 0600)
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &st)
	if err == nil && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1) {
		err = errors.New("unsafe partial file")
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// Drop an interrupted write's short tail. Final verification catches
// torn writes that happen to end exactly at a chunk boundary.
func (p xferPart) offset() (int64, error) {
	f, err := p.openPart(false)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := f.Seek(0, io.SeekEnd)
	if err == nil && n != p.size && (n > p.size || n%xferChunk != 0) {
		if n > p.size {
			n = 0
		}
		n -= n % xferChunk
		err = f.Truncate(n)
	}
	return n, errors.Join(err, f.Close())
}

func (p xferPart) chunkSize(off int64) (int64, error) {
	if off < 0 || off >= p.size || off%xferChunk != 0 {
		return 0, fmt.Errorf("invalid offset %d for %d bytes", off, p.size)
	}
	return min(int64(xferChunk), p.size-off), nil
}

func (p xferPart) appendChunk(ctx context.Context, off int64, sum string, r io.Reader) (err error) {
	n, err := p.chunkSize(off)
	if err != nil {
		return err
	}
	if !xferHashValid(sum) {
		return errors.New("invalid chunk checksum")
	}
	f, err := p.openPart(off == 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end != off && end != off+n {
		return fmt.Errorf("offset %d, expected %d", off, end)
	}
	duplicate := end != off
	var dst io.Writer = io.Discard
	if !duplicate {
		dst = f
		defer func() {
			if err != nil {
				err = errors.Join(err, f.Truncate(off))
			}
		}()
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(dst, h), xferReader{ctx, io.LimitReader(r, n+1)})
	if err != nil {
		return err
	}
	if written != n || hex.EncodeToString(h.Sum(nil)) != sum {
		return xferChecksumError{fmt.Sprintf("chunk size or checksum mismatch at %d", off)}
	}
	if duplicate {
		prev, e := xferDigest(ctx, io.NewSectionReader(f, off, n))
		if e != nil {
			return e
		}
		if prev != sum {
			return errors.New("conflicting duplicate chunk")
		}
	}
	return ctx.Err()
}

func (p xferPart) verify(ctx context.Context) (err error) {
	f, err := p.open()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return p.verifyFile(ctx, f)
}

func (p xferPart) verifyFile(ctx context.Context, f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != p.size {
		return fmt.Errorf("incomplete transfer: %d of %d bytes", st.Size(), p.size)
	}
	sum, err := xferDigest(ctx, f)
	if err != nil {
		return err
	}
	if sum != p.sha {
		return errors.Join(xferChecksumError{"file checksum mismatch, restarting transfer"}, f.Truncate(0))
	}
	return f.Sync()
}

func cleanXferParts(dir string, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".part")
		if !ok || !xferHashValid(id) || !e.Type().IsRegular() {
			continue
		}
		st, err := e.Info()
		if err != nil {
			return err
		}
		if now.Sub(st.ModTime()) > xferTTL {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

type xferNetworkError struct{ error }

// xferCopyError tells a failing disk here, which a retry cannot help, from a
// broken connection.
func xferCopyError(err error) error {
	if isFileError(err) {
		return err
	}
	return &xferNetworkError{err}
}

// xferStallTime is what an attempt may take, or, read through xferPaced, how
// long it may take for the next xferPace bytes.
var (
	xferStallTime       = time.Minute
	xferPace      int64 = 64 << 10
)

type xferLimitKey struct{}

type xferPaced struct {
	ctx context.Context
	src io.Reader
	got int64
}

func (r *xferPaced) Read(b []byte) (int, error) {
	n, err := r.src.Read(b)
	if r.got += int64(n); r.got >= xferPace {
		r.got = 0
		r.ctx.Value(xferLimitKey{}).(*time.Timer).Reset(xferStallTime)
	}
	return n, err
}

// Replay only idempotent chunk requests, never a commit.
func xferRetry(ctx context.Context, fn func(context.Context) error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk, cancel := context.WithCancel(ctx)
		limit := time.AfterFunc(xferStallTime, cancel)
		err := fn(context.WithValue(chunk, xferLimitKey{}, limit))
		timeout := chunk.Err() != nil
		limit.Stop()
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if timeout && err != nil {
			err = fmt.Errorf("too slow for %s: %w", xferStallTime, context.DeadlineExceeded)
		}
		var transport *xferNetworkError
		if err == nil || attempt >= 4 || (!timeout && !errors.As(err, &transport)) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond << attempt):
		}
	}
}
