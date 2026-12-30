package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Files added in a composer are saved on the machine where the work happens
// (the hub, or the node the request is forwarded to), and their paths are
// put into the message: agents read files by path.

const maxUpload = 25 << 20

var unsafeName = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

// uploadPrefix produces the 6-hex prefix used by uploadPathRe; overridable in
// tests to force deterministic name collisions.
var uploadPrefix = func() string { return randomToken()[:6] }

func uploadName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	ext := filepath.Ext(name)
	stem := strings.Trim(unsafeName.ReplaceAllString(strings.TrimSuffix(name, ext), "-"), "-.")
	ext = unsafeName.ReplaceAllString(ext, "")
	if r := []rune(stem); len(r) > 60 {
		stem = string(r[:60])
	}
	if stem == "" {
		stem = "file"
	}
	return stem + ext
}

// newUpload makes a fresh file in today's uploads folder for name.
func newUpload(name string) (*os.File, error) {
	dir, err := filepath.Abs(filepath.Join(collieDir(), "uploads", time.Now().Format("20060102")))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, uploadPrefix()+"-"+uploadName(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func uploadStageDir() (string, error) {
	return filepath.Abs(filepath.Join(collieDir(), ".xfer", "uploads"))
}

func newUploadDest(name string) (string, error) {
	dir, err := filepath.Abs(filepath.Join(collieDir(), "uploads", time.Now().Format("20060102")))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, uploadPrefix()+"-"+uploadName(name)), nil
}

// publishFileExclusive atomically publishes srcPath to dstPath without ever
// replacing an existing file or exposing a partially written destination file.
// It returns os.ErrExist when dstPath already exists.
func publishFileExclusive(srcPath, dstPath string) error {
	if err := os.Link(srcPath, dstPath); err == nil {
		_ = os.Remove(srcPath)
		syncDir(filepath.Dir(dstPath))
		return nil
	} else if errors.Is(err, os.ErrExist) {
		return os.ErrExist
	}
	// Cross-device fallback (e.g. EXDEV): stage a hidden temp file in the
	// destination directory, copy + verify size + fsync, then atomically link
	// onto dstPath on the destination volume so dstPath is never visible as a
	// partial file and existing files are never overwritten.
	dstDir := filepath.Dir(dstPath)
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	srcInfo, statErr := src.Stat()
	if statErr != nil {
		src.Close()
		return statErr
	}
	tmp, err := os.CreateTemp(dstDir, ".duomu-pub-*")
	if err != nil {
		src.Close()
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() { _ = os.Remove(tmpPath) }
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		src.Close()
		tmp.Close()
		cleanupTmp()
		return err
	}
	n, copyErr := io.Copy(tmp, src)
	src.Close()
	if copyErr == nil && n != srcInfo.Size() {
		copyErr = io.ErrShortWrite
	}
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	if cerr := tmp.Close(); copyErr == nil {
		copyErr = cerr
	}
	if copyErr != nil {
		cleanupTmp()
		return copyErr
	}
	if err := os.Link(tmpPath, dstPath); err != nil {
		cleanupTmp()
		return err
	}
	cleanupTmp()
	_ = os.Remove(srcPath)
	syncDir(dstDir)
	return nil
}

func publishStagedUpload(partPath, name string) (string, error) {
	const maxTries = 16
	var lastErr error
	for range maxTries {
		dst, err := newUploadDest(name)
		if err != nil {
			return "", err
		}
		err = publishFileExclusive(partPath, dst)
		if err == nil {
			return dst, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		lastErr = err
	}
	return "", lastErr
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	name := uploadName(r.URL.Query().Get("name"))
	stageDir, err := uploadStageDir()
	if err != nil {
		writeXferUploadError(w, err, nil)
		return
	}
	dst, n, err := writeAtomicToUniqueDest(w, stageDir, func() (string, error) {
		return newUploadDest(name)
	}, r.Body, r.ContentLength, maxUpload)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, 413, map[string]any{"error": "文件太大了（最多 25 MB）"})
			return
		}
		writeXferUploadError(w, err, nil)
		return
	}
	writeJSON(w, 200, map[string]any{"path": dst, "name": name, "size": n})
}

func (s *Server) uploadXfer(w http.ResponseWriter, r *http.Request) {
	s.serveXferUpload(w, r, uploadXferPath, xferUploadConfig{
		scope:    "uploads",
		stageDir: uploadStageDir,
		limit:    func() int64 { return xferUploadMax },
		stillValid: func(ctx context.Context, meta xferSessionMeta) bool {
			p, _ := meta.Result["path"].(string)
			return xferPublishedFileValid(ctx, p, meta)
		},
		publish: func(partPath string, meta xferSessionMeta, finalSHA string) (map[string]any, error) {
			dst, err := publishStagedUpload(partPath, meta.Name)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"path":   dst,
				"name":   meta.Name,
				"size":   meta.Size,
				"sha256": finalSHA,
			}, nil
		},
	})
}
