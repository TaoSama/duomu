package duomu

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	previewTTL       = 10 * time.Minute
	previewMaxLeases = 128
)

type previewScope struct {
	root           *os.Root
	machine        string
	ticket         string
	origin         string
	reader         readerCacheWrite
	file, filePath string
}

type previewLease struct {
	previewScope
	expires time.Time
	timer   *time.Timer
}

type previewStore struct {
	mu     sync.Mutex
	leases map[string]previewLease
	closed bool
}

func (s *previewStore) issue(scope previewScope) string {
	token := randomToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		if scope.root != nil {
			closePreviewRoot(scope.root)
		}
		return ""
	}
	if s.leases == nil {
		s.leases = make(map[string]previewLease)
	}
	if len(s.leases) >= previewMaxLeases {
		var oldest string
		for key, lease := range s.leases {
			if oldest == "" || lease.expires.Before(s.leases[oldest].expires) {
				oldest = key
			}
		}
		s.remove(oldest)
	}
	s.leases[token] = previewLease{
		previewScope: scope,
		expires:      time.Now().Add(previewTTL),
		timer: time.AfterFunc(previewTTL, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.remove(token)
		}),
	}
	return token
}

func (s *previewStore) open(token, rel string, origin string) (previewScope, *os.File, int) {
	s.mu.Lock()
	lease, ok := s.leases[token]
	if !ok || lease.origin != origin {
		s.mu.Unlock()
		return previewScope{}, nil, http.StatusNotFound
	}
	if !time.Now().Before(lease.expires) {
		s.remove(token)
		s.mu.Unlock()
		return previewScope{}, nil, http.StatusNotFound
	}
	s.mu.Unlock()

	scope, root := lease.previewScope, lease.root
	scope.root = nil
	if root == nil {
		return scope, nil, http.StatusOK
	}
	// os.Root supports concurrent closes. An eviction may make the lookup
	// fail, while a file already opened has its own descriptor.
	file, status := openPreviewAsset(root, rel)
	return scope, file, status
}

func (s *previewStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for token := range s.leases {
		s.remove(token)
	}
}

func (s *previewStore) remove(token string) {
	lease, ok := s.leases[token]
	if !ok {
		return
	}
	delete(s.leases, token)
	lease.timer.Stop()
	if lease.root != nil {
		closePreviewRoot(lease.root)
	}
}

func closePreviewRoot(root *os.Root) {
	if err := root.Close(); err != nil {
		log.Printf("close preview directory: %v", err)
	}
}

var previewTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8",
	".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".json": "application/json", ".map": "application/json", ".txt": "text/plain; charset=utf-8",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif", ".bmp": "image/bmp", ".ico": "image/x-icon",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".mp4": "video/mp4", ".webm": "video/webm",
}

func previewType(rel string) string { return previewTypes[strings.ToLower(path.Ext(rel))] }

// Residual escapes are not decoded again. Reject encoded path syntax
// and nested encodings as well, including paths from the node query API.
var previewPathEscape = regexp.MustCompile(`(?i)%(?:00|25|2e|2f|3a|5c)`)

func validPreviewPath(rel string) bool {
	return fs.ValidPath(rel) && !hasHiddenPreviewPath(rel) &&
		!strings.ContainsAny(rel, "\\:\x00") && !previewPathEscape.MatchString(rel)
}

func hasHiddenPreviewPath(name string) bool {
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func openPreviewAsset(root *os.Root, rel string) (*os.File, int) {
	if !validPreviewPath(rel) || previewType(rel) == "" {
		return nil, http.StatusNotFound
	}
	file, err := openVisiblePreviewFile(root, rel)
	if err != nil {
		return nil, http.StatusNotFound
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		closePreviewFile(file)
		return nil, http.StatusNotFound
	}
	if info.Size() > fileHTMLMax {
		closePreviewFile(file)
		return nil, http.StatusRequestEntityTooLarge
	}
	return file, http.StatusOK
}

// Walk from the pinned root without following kernel symlinks. Resolve
// relative links explicitly so a visible alias cannot hide a dot component.
func openVisiblePreviewFile(root *os.Root, rel string) (*os.File, error) {
	base, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer closePreviewFile(base)
	const maxLinks = 16
	for links := 0; links <= maxLinks; links++ {
		dir, parent := base, "."
		for tail := rel; ; {
			name, rest, subdir := strings.Cut(tail, "/")
			flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
			if subdir {
				flags |= unix.O_DIRECTORY
			}
			fd, err := unix.Openat(int(dir.Fd()), name, flags, 0)
			if err != nil {
				var target [4096]byte
				n, linkErr := unix.Readlinkat(int(dir.Fd()), name, target[:])
				if dir != base {
					closePreviewFile(dir)
				}
				if linkErr != nil || n == len(target) {
					return nil, err
				}
				name := string(target[:n])
				for _, part := range strings.Split(name, "/") {
					if part != "." && part != ".." && strings.HasPrefix(part, ".") {
						return nil, fs.ErrPermission
					}
				}
				rel = path.Join(parent, name, rest)
				if path.IsAbs(name) || !validPreviewPath(rel) {
					return nil, fs.ErrPermission
				}
				break
			}
			if dir != base {
				closePreviewFile(dir)
			}
			dir = os.NewFile(uintptr(fd), name)
			if !subdir {
				return dir, nil
			}
			parent, tail = path.Join(parent, name), rest
		}
	}
	return nil, unix.ELOOP
}

func closePreviewFile(file *os.File) {
	if err := file.Close(); err != nil {
		log.Printf("close preview file: %v", err)
	}
}

func readPreviewBytes(r io.Reader) ([]byte, int) {
	body, err := io.ReadAll(io.LimitReader(r, fileHTMLMax+1))
	if err != nil {
		return nil, http.StatusBadGateway
	}
	if len(body) > fileHTMLMax {
		return nil, http.StatusRequestEntityTooLarge
	}
	return body, http.StatusOK
}

func (s *Server) openPreviewRoot(raw string) (*os.Root, previewResult, int) {
	p := s.expand(raw)
	rel := path.Base(p)
	if !isHTMLPath(raw) || !isHTMLPath(p) || !validPreviewPath(rel) || strings.ContainsRune(p, 0) {
		return nil, previewResult{}, http.StatusBadRequest
	}
	dir := path.Dir(p)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, previewResult{}, http.StatusNotFound
	}
	if hasHiddenPreviewPath(dir) || hasHiddenPreviewPath(resolved) {
		return nil, previewResult{}, http.StatusNotImplemented
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, previewResult{}, http.StatusNotFound
	}
	info, err := root.Stat(".")
	if err != nil {
		closePreviewRoot(root)
		return nil, previewResult{}, http.StatusNotFound
	}
	// Compare the pinned directory with the shared roots to catch aliases
	// such as /private/tmp, even if the configured home is itself a link.
	for _, broad := range []string{"/", "/tmp", "/var/tmp", "/dev/shm", os.TempDir(), s.home, path.Dir(s.home)} {
		if broad == "" {
			continue
		}
		if shared, err := os.Stat(broad); err == nil && os.SameFile(info, shared) {
			closePreviewRoot(root)
			return nil, previewResult{}, http.StatusNotImplemented
		}
	}
	f, status := openPreviewAsset(root, rel)
	if status != http.StatusOK {
		closePreviewRoot(root)
		if status == http.StatusNotFound && isDir(p) {
			status = previewDirectory
		}
		return nil, previewResult{}, status
	}
	defer closePreviewFile(f)
	body, status := readPreviewBytes(f)
	if status != http.StatusOK || bytes.IndexByte(body, 0) >= 0 {
		closePreviewRoot(root)
		if status == http.StatusOK {
			status = http.StatusBadRequest
		}
		return nil, previewResult{}, status
	}
	return root, previewResult{Path: s.tilde(p), Size: len(body), File: rel}, http.StatusOK
}

// Use the close result on response bodies, since a failed node stream should
// leave a diagnostic without logging its ticket or local paths.
func closePreviewBody(body io.Closer) {
	if err := body.Close(); err != nil && !errors.Is(err, fs.ErrClosed) {
		log.Printf("close preview response: %v", err)
	}
}
