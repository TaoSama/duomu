package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Releases and extension packages arrive in a staging folder of their own,
// where the next attempt goes on, even after a restart. What nobody comes
// back for expires as other staged transfers do.

const packagePullScope = ".packages"

// packagePullWait bounds one package, and one extension with all its files,
// however steadily they arrive.
var packagePullWait = 30 * time.Minute

var packagePulls xferUploadManager

func packageStageDir(home string) string { return filepath.Join(home, packagePullScope) }

var errPackageDigest = errors.New("the package does not match its sha256")

// pullPackage downloads src and has use read it. An error, also use's own,
// means that what use made of it is not to be kept: the digest is checked on
// the very bytes use got. The part stays for the next attempt until it is
// dropped with dropXferPull.
func pullPackage(ctx context.Context, home string, src xferPullSource, most int64, use func(io.Reader) error) (part string, err error) {
	src.sha = strings.ToLower(src.sha)
	if !xferHashValid(src.sha) {
		return "", fmt.Errorf("%q is not a sha256", src.sha)
	}
	ctx, cancel := context.WithTimeout(ctx, packagePullWait)
	defer cancel()
	dir, owner := packageStageDir(home), packagePullScope
	part, _ = xferPullKeys(dir, owner, src.url)
	unlock, err := lockPackage(part + ".lock")
	if errors.Is(err, syscall.EWOULDBLOCK) {
		owner += strconv.Itoa(os.Getpid()) // someone else is at it: stay out of their way
	} else if err != nil {
		return "", err
	} else {
		defer unlock()
	}
	part, _, _, release, err := packagePulls.pullHeld(ctx, http.DefaultClient, src, dir, owner, most)
	if errors.Is(err, errXferPullVerifyRetry) {
		return "", errPackageDigest
	}
	if err != nil {
		return "", err
	}
	defer release()
	f, err := os.Open(part)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := useVerified(f, src.sha, use); err != nil {
		return "", err
	}
	return part, nil
}

// useVerified fails unless what use read, and what it left unread, matches want.
func useVerified(r io.Reader, want string, use func(io.Reader) error) error {
	h := sha256.New()
	r = io.TeeReader(r, h)
	if err := use(r); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(want) {
		return errPackageDigest
	}
	return nil
}

func lockPackage(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() {
		_ = os.Remove(path)
		_ = f.Close()
	}, nil
}

// spoolPackage keeps on disk what fetch writes, not in memory, while use reads it.
func spoolPackage(home string, fetch func(io.Writer) error, use func(*os.File) error) error {
	dir := packageStageDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, xferTmpPrefix+"*.part")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := fetch(f); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return use(f)
}
