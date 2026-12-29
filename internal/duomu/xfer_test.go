package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func xferTestSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func xferTestOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestXferPart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	first := bytes.Repeat([]byte{'a'}, xferChunk)
	all := append(bytes.Clone(first), 'z')
	testLimit := xferUploadMax
	p, err := newXferPart(dir, "one", "a", xferTestSHA(all), int64(len(all)), testLimit)
	xferTestOK(t, err)
	for _, off := range []int64{-1, 1, xferChunk, int64(len(all))} {
		if err := p.appendChunk(ctx, off, xferTestSHA(first), bytes.NewReader(first)); err == nil {
			t.Fatalf("accepted offset %d", off)
		}
	}
	offset := func(want int64) {
		t.Helper()
		got, err := p.offset()
		xferTestOK(t, err)
		if got != want {
			t.Fatalf("offset %d want %d", got, want)
		}
	}
	for _, body := range [][]byte{all, first[:4], bytes.Repeat([]byte{'b'}, xferChunk)} {
		if err := p.appendChunk(ctx, 0, xferTestSHA(first), bytes.NewReader(body)); err == nil {
			t.Fatal("accepted damaged chunk")
		}
		offset(0)
	}
	for range 2 {
		xferTestOK(t, p.appendChunk(ctx, 0, xferTestSHA(first), bytes.NewReader(first)))
		offset(xferChunk)
	}
	if err := p.verify(ctx); err == nil {
		t.Fatal("accepted partial file")
	}
	xferTestOK(t, p.appendChunk(ctx, xferChunk, xferTestSHA([]byte("x")), strings.NewReader("x")))
	if err := p.appendChunk(ctx, xferChunk, xferTestSHA([]byte("z")), strings.NewReader("z")); err == nil {
		t.Fatal("accepted conflicting duplicate")
	}
	if err := p.verify(ctx); err == nil {
		t.Fatal("accepted corrupt file")
	}
	offset(0)
	xferTestOK(t, os.WriteFile(p.path, all[:1234], 0600))
	offset(0)
	xferTestOK(t, os.WriteFile(p.path, all, 0600))
	xferTestOK(t, p.verify(ctx))
	other, err := newXferPart(dir, "two", "a", p.sha, p.size, testLimit)
	xferTestOK(t, err)
	if other.path == p.path {
		t.Fatal("resume point shared between owners")
	}
	if _, err := newXferPart(dir, "two", "a", p.sha, testLimit+1, testLimit); err == nil {
		t.Fatal("accepted oversize")
	}
	xferTestOK(t, os.Symlink(p.path, other.path))
	if _, err := other.offset(); err == nil {
		t.Fatal("followed symlink")
	}
	now := time.Now()
	xferTestOK(t, cleanXferParts(dir, now))
	offset(p.size)
	xferTestOK(t, cleanXferParts(dir, now.Add(2*xferTTL)))
	if _, err := os.Stat(p.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale part: %v", err)
	}
	if _, err := os.Lstat(other.path); err != nil {
		t.Fatal(err)
	}
}

func TestXferWriteFailure(t *testing.T) {
	// Restrict only the child process. The kernel rejects the second byte.
	if os.Getenv("DUOMU_TEST_XFER_LIMIT") == "1" {
		dir := t.TempDir()
		p := xferPart{path: filepath.Join(dir, "part"), size: 2}
		signal.Ignore(syscall.SIGXFSZ)
		xferTestOK(t, unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 1, Max: 1}))
		err := p.appendChunk(t.Context(), 0, xferTestSHA([]byte("ab")), strings.NewReader("ab"))
		if !errors.Is(err, unix.EFBIG) && !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("write error: %v", err)
		}
		st, err := os.Stat(p.path)
		xferTestOK(t, err)
		if st.Size() != 0 {
			t.Fatal("partial write survived")
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestXferWriteFailure$")
	cmd.Env = append(os.Environ(), "DUOMU_TEST_XFER_LIMIT=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestXferRetryCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	count := 0
	err := xferRetry(ctx, func(context.Context) error { count++; cancel(); return &xferNetworkError{io.EOF} })
	if !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatalf("cancel: %v after %d attempts", err, count)
	}
	err = xferRetry(t.Context(), func(context.Context) error { count++; return unix.ENOSPC })
	if !errors.Is(err, unix.ENOSPC) || count != 2 {
		t.Fatalf("disk full: %v after %d attempts", err, count)
	}
}
