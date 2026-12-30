package duomu

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Releases and extension packages arrive in the data folder's staging area,
// where the next attempt goes on, even after a restart. What nobody comes
// back for expires with the other staged transfers.

const packagePullScope = "packages"

var packagePulls xferUploadManager

func packageStageDir(home string) string { return filepath.Join(home, ".xfer", packagePullScope) }

// pullPackage downloads src, whose digest is known, and returns the verified
// file. It is the caller's until release, and stays for the next attempt
// unless dropped with dropXferPull.
func pullPackage(ctx context.Context, home string, src xferPullSource, most int64) (part string, size int64, release func(), err error) {
	src.sha = strings.ToLower(src.sha)
	part, size, _, release, err = packagePulls.pullHeld(ctx, http.DefaultClient, src, packageStageDir(home), packagePullScope, most)
	return part, size, release, err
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
