package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// readFile lets the web app show or download a file an agent mentions (a report
// it wrote, a chart it drew), read-only. Bytes go out as an opaque attachment.
// The HTML mode raises the text limit for the sandboxed file reader.
const (
	fileTextMax  = 1 << 20
	fileHTMLMax  = 20 << 20
	fileImageMax = 20 << 20
	fileMediaMax = 100 << 20
)

func isHTMLFileRequest(q url.Values) bool {
	return q.Get("as") == "html" && q.Get("download") != "1" && isHTMLPath(q.Get("path"))
}

func isHTMLPath(p string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(p)))
	return ext == ".html" || ext == ".htm"
}

// isImagePath: a picture the web app shows (IMG_EXT in app.js).
func isImagePath(p string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(p))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".bmp", ".ico":
		return true
	}
	return false
}

func setFileAttachmentHeaders(h http.Header, disposition string) {
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Cache-Control", "no-store")
}

// Old HTML links opened /api/file as a document. Keep them pointing at the
// reader so an HTML file never runs as the top-level API response.
func (s *Server) routeFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Header.Get("Sec-Fetch-Dest") == "document" && isHTMLFileRequest(q) {
		file := url.Values{"path": {q.Get("path")}}
		if q.Has("machine") {
			file.Set("machine", q.Get("machine"))
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/#/file?"+file.Encode(), http.StatusFound)
		return
	}
	s.readFile(w, r)
}

// Hash the preview bytes, including on HTTP where browsers lack Web Crypto.
func filePreviewVersion(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:4])[:7]
}

func contentDisposition(kind, p, defaultName string) string {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	if name == "" || name == "." || name == "/" {
		name = defaultName
	}
	var ascii strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 0x20 && c <= 0x7e && c != '"' && c != '\\' && c != ';' {
			ascii.WriteByte(c)
		} else {
			ascii.WriteByte('_')
		}
	}
	fallback := strings.TrimSpace(ascii.String())
	if fallback == "" {
		fallback = defaultName
	}
	return kind + `; filename="` + fallback + `"; filename*=UTF-8''` + url.PathEscape(name)
}

func attachmentDisposition(p string) string {
	return contentDisposition("attachment", p, "download")
}

func fileTiming(h http.Header, name string, since time.Time) {
	h.Add("Server-Timing", fmt.Sprintf("%s;dur=%.2f", name, time.Since(since).Seconds()*1000))
}

func (s *Server) readFile(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	q := r.URL.Query()
	rawPath := q.Get("path")
	as := q.Get("as")
	download := q.Get("download") == "1"
	p := s.expand(rawPath)
	// A restored DB can contain absolute paths under the former hub's home.
	if !s.node && s.dataDir != "" && strings.Contains(p, "/uploads/") && uploadPathRe.FindString(p) == p {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			rel := p[strings.LastIndex(p, "/uploads/")+len("/uploads/"):]
			if candidate, ok := relocatedUpload(s.dataDir, rel); ok {
				p = candidate
			}
		}
	}
	// uploads=1: only a file in this computer's uploads, for copying attachments.
	if q.Get("uploads") == "1" {
		if _, ok := hubUploadPath(p); !ok {
			writeJSON(w, 404, map[string]any{"error": "找不到这个文件"})
			return
		}
	}
	if !download && as == "html" && (!isHTMLPath(rawPath) || !isHTMLPath(p)) {
		writeJSON(w, 400, map[string]any{"error": "仅支持直接打开 .html 或 .htm 文件"})
		return
	}
	fi, err := os.Stat(p)
	switch {
	case os.IsNotExist(err):
		if !s.node && s.herdr != nil {
			if download && !q.Has("machine") && s.tryRemoteDownloadFile(w, r, rawPath) {
				return
			}
		}
		writeJSON(w, 404, map[string]any{"error": "找不到这个文件"})
		return
	case err != nil:
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	case fi.IsDir():
		writeJSON(w, 400, map[string]any{"error": "这是一个文件夹"})
		return
	case !fi.Mode().IsRegular():
		writeJSON(w, 400, map[string]any{"error": "仅支持普通文件"})
		return
	}
	if r.Method == http.MethodHead && q.Get("uploads") == "1" && as == "" && !download {
		h := w.Header()
		h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
		h.Set("X-File-Path", url.PathEscape(s.tilde(p)))
		w.WriteHeader(http.StatusOK)
		return
	}
	if !download && as == "html" && fi.Size() > fileHTMLMax {
		writeJSON(w, 413, map[string]any{"error": "HTML 文件超过 20 MB，无法预览"})
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	defer f.Close()

	if download {
		openFi, statErr := f.Stat()
		if statErr != nil {
			writeJSON(w, 400, map[string]any{"error": statErr.Error()})
			return
		}
		s.serveRangeFile(w, r, f, openFi, p, s.tilde(p))
		return
	}

	if !download && as == "structured" {
		h := w.Header()
		h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
		h.Set("X-File-Path", url.PathEscape(s.tilde(p)))
		fileTiming(h, "file_read", started)
		serveStructuredPreview(w, f, nil, fi.Size(), p)
		return
	}

	if !download && as == "media" {
		if fi.Size() > fileMediaMax {
			writeJSON(w, 413, map[string]any{"error": "媒体文件超过 100 MB 预览大小上限"})
			return
		}
		head := make([]byte, 512)
		n, readErr := io.ReadFull(f, head)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			writeJSON(w, 500, map[string]any{"error": "无法读取文件"})
			return
		}
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
			writeJSON(w, 500, map[string]any{"error": "无法读取文件"})
			return
		}
		mime, category := detectPreviewMIME(head[:n], p, "")
		if category != "video" && category != "audio" && category != "pdf" {
			writeJSON(w, 415, map[string]any{"error": "该文件不支持直接媒体预览"})
			return
		}
		h := w.Header()
		h.Set("Content-Type", mime)
		h.Set("Content-Disposition", inlineDisposition(p))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", mediaCSP(mime))
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-File-Kind", category)
		h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
		h.Set("X-File-Path", url.PathEscape(s.tilde(p)))
		fileTiming(h, "file_read", started)
		http.ServeContent(w, r, "", fi.ModTime(), f)
		return
	}

	if as == "html" {
		b, err := io.ReadAll(io.LimitReader(f, fileHTMLMax+1))
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": "无法读取 HTML 文件"})
			return
		}
		if len(b) > fileHTMLMax {
			writeJSON(w, 413, map[string]any{"error": "HTML 文件超过 20 MB，无法预览"})
			return
		}
		if isBinaryBytes(b) {
			writeJSON(w, 400, map[string]any{"error": "这个文件不是有效的 HTML 文本"})
			return
		}
		h := w.Header()
		setFileAttachmentHeaders(h, "attachment")
		h.Set("X-File-Kind", "html")
		h.Set("X-File-Version", filePreviewVersion(b))
		h.Set("X-File-Size", strconv.Itoa(len(b)))
		h.Set("Content-Length", strconv.Itoa(len(b)))
		h.Set("X-File-Path", url.PathEscape(s.tilde(p)))
		fileTiming(h, "file_read", started)
		if r.Method != http.MethodHead {
			w.Write(b)
		}
		return
	}

	isImage := as == "image" || as == "thumb"
	limit := int64(fileTextMax)
	if isImage {
		limit = fileImageMax
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "无法读取文件"})
		return
	}
	kind := "text"
	if isImage {
		kind = "image"
	} else if isBinaryBytes(b) {
		kind, b = "binary", nil
	}
	if kind == "image" && fi.Size() > limit {
		kind, b = "binary", nil
	}
	h := w.Header()
	if kind == "image" && as == "thumb" {
		if t, ok := makeThumb(b); ok {
			b = t
			h.Set("X-File-Thumb", "1")
		}
	}
	setFileAttachmentHeaders(h, "attachment")
	h.Set("X-File-Kind", kind)
	if kind == "text" {
		h.Set("X-File-Version", filePreviewVersion(b))
		h.Set("Content-Length", strconv.Itoa(len(b)))
	}
	h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
	h.Set("X-File-Path", url.PathEscape(s.tilde(p)))
	fileTiming(h, "file_read", started)
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

// tryRemoteDownloadFile looks across connected online nodes when a direct
// ?download=1 link hits the hub without a machine parameter and is not on hub.
func (s *Server) tryRemoteDownloadFile(w http.ResponseWriter, r *http.Request, rawPath string) bool {
	method := r.Method
	if method != http.MethodHead {
		method = http.MethodGet
	}
	for _, m := range s.herdr.Machines() {
		if m.Local || !m.Online {
			continue
		}
		client, err := s.herdr.Client(m.ID)
		if err != nil {
			continue
		}
		u := "http://node/api/file?download=1&path=" + url.QueryEscape(rawPath)
		if r.URL.Query().Get("sha256") == "1" {
			u += "&sha256=1"
		}
		req, err := http.NewRequestWithContext(r.Context(), method, u, nil)
		if err != nil {
			continue
		}
		for _, k := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			continue
		}
		defer resp.Body.Close()
		h := w.Header()
		for _, k := range []string{
			"Content-Type", "Content-Disposition", "Content-Security-Policy", "Cache-Control",
			"Content-Length", "Accept-Ranges", "Content-Range", "ETag", "Last-Modified",
			xferFileHashHeader, "X-File-Kind", "X-File-Size", "X-File-Path",
		} {
			if v := resp.Header.Get(k); v != "" {
				h.Set(k, v)
			}
		}
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			h.Set("Content-Type", "application/octet-stream")
			if h.Get("Content-Disposition") == "" {
				h.Set("Content-Disposition", attachmentDisposition(rawPath))
			}
			h.Set("Content-Security-Policy", "sandbox")
		}
		w.WriteHeader(resp.StatusCode)
		if method != http.MethodHead && resp.StatusCode != http.StatusNotModified {
			_, _ = io.Copy(w, resp.Body)
		}
		return true
	}
	return false
}
