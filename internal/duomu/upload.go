package duomu

import (
	"errors"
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
	return os.OpenFile(filepath.Join(dir, randomToken()[:6]+"-"+uploadName(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
	return filepath.Join(dir, randomToken()[:6]+"-"+uploadName(name)), nil
}

func publishStagedUpload(partPath, name string) (string, error) {
	dst, err := newUploadDest(name)
	if err != nil {
		return "", err
	}
	if err := os.Rename(partPath, dst); err != nil {
		return "", err
	}
	syncDir(filepath.Dir(dst))
	return dst, nil
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	name := uploadName(r.URL.Query().Get("name"))
	stageDir, err := uploadStageDir()
	if err != nil {
		fail(w, err)
		return
	}
	dst, err := newUploadDest(name)
	if err != nil {
		fail(w, err)
		return
	}
	n, err := writeAtomicFromReader(w, stageDir, dst, r.Body, maxUpload)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, 413, map[string]any{"error": "文件太大了（最多 25 MB）"})
			return
		}
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"path": dst, "name": name, "size": n})
}

func (s *Server) uploadXfer(w http.ResponseWriter, r *http.Request) {
	s.serveXferUpload(w, r, uploadXferPath, xferUploadConfig{
		scope:    "uploads",
		stageDir: uploadStageDir,
		limit:    func() int64 { return xferUploadMax },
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
