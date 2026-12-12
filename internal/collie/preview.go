package collie

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/collie/web"
)

const (
	previewPrefix     = "/preview/"
	previewMintPath   = "/api/file/preview"
	nodePreviewPath   = "/api/preview-source"
	previewTimeout    = 15 * time.Second
	previewDirectory  = http.StatusConflict // internal status for a directory at an HTML path
	previewTokenChars = 48                  // randomToken encodes 24 bytes in lowercase hex.
)

type previewResult struct {
	Path  string `json:"path"`
	Size  int    `json:"size"`
	File  string `json:"file,omitempty"`
	Token string `json:"token,omitempty"`
	URL   string `json:"url,omitempty"`
}

type previewRequest struct {
	Path    string `json:"path"`
	Machine string `json:"machine,omitempty"`
	Reader  bool   `json:"reader,omitempty"`
}

func isPreviewText(rel string) bool {
	kind := previewType(rel)
	return strings.HasPrefix(kind, "text/") || strings.HasPrefix(kind, "application/json") ||
		strings.HasPrefix(kind, "application/javascript") || strings.HasPrefix(kind, "image/svg+xml")
}

func validPreviewToken(token string) bool {
	return len(token) == previewTokenChars && strings.Trim(token, "0123456789abcdef") == ""
}

var previewHost = regexp.MustCompile(`^[a-zA-Z0-9.:[\]-]+$`)

func parsePreviewOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		!previewHost.MatchString(u.Host) || u.Hostname() == "" || raw != u.Scheme+"://"+u.Host {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

func (s *Server) previewOrigin(r *http.Request) string {
	return parsePreviewOrigin(s.requestScheme(r) + "://" + r.Host)
}

func previewError(w http.ResponseWriter, status int) {
	if status == previewDirectory {
		w.Header().Set("X-File-Kind", "directory")
		status = http.StatusNotFound
	}
	messages := map[int]string{
		http.StatusNotFound:              "找不到这个文件",
		http.StatusBadRequest:            "仅支持有效的 .html 或 .htm 文件",
		http.StatusRequestEntityTooLarge: "文件超过 20 MB，无法预览",
		http.StatusServiceUnavailable:    "文件所在的电脑不在线",
		http.StatusNotImplemented:        "文件所在的电脑暂不支持多文件 HTML 预览",
	}
	message := messages[status]
	if message == "" {
		message = "无法读取 HTML 预览"
	}
	writeJSON(w, status, map[string]string{"error": message})
}

func (s *Server) mintPreview(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	w.Header().Set("Cache-Control", "private, no-store")
	origin := s.previewOrigin(r)
	if r.Header.Get("Origin") == "null" || origin == "" {
		previewError(w, http.StatusForbidden)
		return
	}
	var req previewRequest
	if !decode(w, r, &req) {
		return
	}
	if !isHTMLPath(req.Path) {
		previewError(w, http.StatusBadRequest)
		return
	}

	scope := previewScope{machine: req.Machine, origin: origin}
	var out previewResult
	var status int
	if req.Machine == "" {
		scope.root, out, status = s.openPreviewRoot(req.Path)
	} else {
		if req.Reader {
			scope.reader = s.readerCacheWrite(r, req.Machine, req.Path, "html")
		}
		out, status = s.mintRemotePreview(r.Context(), req)
		scope.ticket, scope.file, scope.filePath = out.Token, out.File, out.Path
		fileTiming(w.Header(), "preview_relay", started)
	}
	fileTiming(w.Header(), "preview_mint", started)
	if status != http.StatusOK {
		if scope.reader.key.device != "" {
			switch status {
			case http.StatusServiceUnavailable, http.StatusBadGateway:
				if r.Context().Err() == nil && s.serveCachedReaderFile(w, scope.reader.key) {
					return
				}
			case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, previewDirectory:
				s.readerFiles.forget(scope.reader.key)
			}
		}
		previewError(w, status)
		return
	}
	token := s.previews.issue(scope)
	if token == "" {
		previewError(w, http.StatusServiceUnavailable)
		return
	}
	out.URL = (&url.URL{Path: previewPrefix + token + "/" + out.File}).EscapedPath()
	out.File, out.Token = "", ""
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) servePreview(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Connection-Allowlist", "()")
	h.Set("X-DNS-Prefetch-Control", "off")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token, rel := splitPreviewPath(r.URL.EscapedPath())
	origin := s.previewOrigin(r)
	if token == "" || origin == "" || previewType(rel) == "" {
		http.NotFound(w, r)
		return
	}
	scope, f, status := s.previews.open(token, rel, origin)
	if scope.origin != "" {
		h.Set("Access-Control-Allow-Origin", "*")
	}
	if status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}
	started := time.Now()
	var body []byte
	if f == nil {
		body, status = s.readRemotePreview(r.Context(), scope, rel, h)
		fileTiming(h, "preview_relay", started)
	} else {
		defer closePreviewFile(f)
		body, status = readPreviewBytes(f)
		fileTiming(h, "file_read", started)
	}
	if status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}

	contentType := previewType(rel)
	isHTML := strings.HasPrefix(contentType, "text/html;")
	if isHTML {
		if bytes.IndexByte(body, 0) >= 0 {
			http.Error(w, "invalid HTML", http.StatusBadRequest)
			return
		}
		setPreviewPolicy(h, origin+previewPrefix+token+"/")
		h.Del("X-Frame-Options") // The Collie app can also frame a preview on a linked hub.
	}
	h.Set("Content-Type", contentType)
	if isHTML {
		// The reader and srcdoc share a base URL. Escaping the attribute keeps
		// every byte of the prototype in the opaque child. Inherited CSP
		// governs its resources and the reader's frame-src limits navigation.
		if r.Method == http.MethodGet {
			if scope.reader.key.device != "" && rel == scope.file {
				s.cacheReaderHTML(scope.reader, scope.filePath, body)
			}
			writePreviewReader(w, body)
		}
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodGet {
		writePreviewBytes(w, body)
	}
}

// Parse before ServeMux can normalize or redirect a request. Decoding each
// segment separately also distinguishes a separator from an encoded slash.
func splitPreviewPath(escaped string) (token, rel string) {
	if !strings.HasPrefix(escaped, previewPrefix) {
		return "", ""
	}
	token, encoded, ok := strings.Cut(strings.TrimPrefix(escaped, previewPrefix), "/")
	if !ok || !validPreviewToken(token) {
		return "", ""
	}
	parts := strings.Split(encoded, "/")
	for i, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil || strings.ContainsRune(decoded, '/') {
			return "", ""
		}
		parts[i] = decoded
	}
	rel = strings.Join(parts, "/")
	if !validPreviewPath(rel) {
		return "", ""
	}
	return token, rel
}

func setPreviewPolicy(h http.Header, prefix string) {
	h.Set("Content-Security-Policy", previewPolicy(prefix))
	// This header also limits WebRTC on browsers that support it.
	h.Set("Connection-Allowlist", previewConnectionPolicy(prefix))
}

func previewConnectionPolicy(prefix string) string {
	return "(" + strconv.Quote(prefix+"*") + "); webrtc=block"
}

func previewPolicy(prefix string) string {
	return "sandbox allow-scripts; default-src 'none'; " +
		"script-src 'unsafe-inline' " + prefix + "; style-src 'unsafe-inline' " + prefix + "; " +
		"img-src data: blob: " + prefix + "; font-src data: " + prefix + "; media-src data: blob: " + prefix + "; " +
		"connect-src " + prefix + "; frame-src " + prefix + "; form-action 'none'; base-uri " + prefix
}

func writePreviewReader(w http.ResponseWriter, body []byte) {
	const start = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="icon" href="data:,"><title>HTML 报告</title><style>html,body,iframe{display:block;width:100%;height:100%;margin:0;border:0}</style></head><body><template data-version="`
	const frame = `"><iframe sandbox="allow-scripts" title="HTML 报告" srcdoc="`
	const bridge = `"></iframe></template><script>`
	const end = `collieHTMLSelection.startScopedReader();</script></body></html>`
	for _, part := range []string{start, filePreviewVersion(body), frame, html.EscapeString(string(body)), bridge, web.HTMLSelection, end} {
		if _, err := io.WriteString(w, part); err != nil {
			log.Printf("write preview reader: %v", err)
			return
		}
	}
}

func writePreviewBytes(w http.ResponseWriter, body []byte) {
	if _, err := w.Write(body); err != nil {
		log.Printf("write preview response: %v", err)
	}
}

func (s *Server) nodeMintPreview(w http.ResponseWriter, r *http.Request) {
	var req previewRequest
	if !decode(w, r, &req) {
		return
	}
	root, out, status := s.openPreviewRoot(req.Path)
	if status != http.StatusOK {
		previewError(w, status)
		return
	}
	out.Token = s.previews.issue(previewScope{root: root})
	if out.Token == "" {
		previewError(w, http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) nodePreviewBytes(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	token, rel := r.PathValue("ticket"), r.URL.Query().Get("file")
	if !validPreviewToken(token) {
		http.NotFound(w, r)
		return
	}
	_, f, status := s.previews.open(token, rel, "")
	if status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer closePreviewFile(f)
	body, status := readPreviewBytes(f)
	if status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}
	h := w.Header()
	setFileAttachmentHeaders(h, "attachment")
	if isPreviewText(rel) {
		h.Set("X-File-Kind", "text")
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	fileTiming(h, "file_read", started)
	if r.Method == http.MethodGet {
		writePreviewBytes(w, body)
	}
}

func (s *Server) previewNodeClient(machine string) (*http.Client, error) {
	if s.herdr == nil {
		return nil, errors.New("missing machine registry")
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: client.Transport,
		Timeout:   previewTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func (s *Server) mintRemotePreview(ctx context.Context, req previewRequest) (previewResult, int) {
	client, err := s.previewNodeClient(req.Machine)
	if err != nil {
		return previewResult{}, http.StatusServiceUnavailable
	}
	var out previewResult
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, nodePreviewPath, previewRequest{Path: req.Path}, &out, func(resp *http.Response) error {
		status := resp.StatusCode
		if status == http.StatusNotFound {
			switch {
			case resp.Header.Get("X-File-Kind") == "directory":
				status = previewDirectory
			case !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json"):
				status = http.StatusNotImplemented
			}
		}
		return &nodeStatusError{Code: status, msg: http.StatusText(status)}
	})
	if err != nil {
		var reply *nodeStatusError
		if errors.As(err, &reply) {
			switch reply.Code {
			case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusNotImplemented, previewDirectory:
				return previewResult{}, reply.Code
			}
		}
		return previewResult{}, http.StatusBadGateway
	}
	if !validPreviewToken(out.Token) || !validPreviewPath(out.File) || strings.ContainsRune(out.File, '/') ||
		!strings.HasPrefix(previewType(out.File), "text/html;") || out.Size < 0 || out.Size > fileHTMLMax {
		return previewResult{}, http.StatusBadGateway
	}
	return out, http.StatusOK
}

var nodeFileReadTiming = regexp.MustCompile(`^file_read;dur=[0-9]+(\.[0-9]+)?$`)

func (s *Server) readRemotePreview(ctx context.Context, scope previewScope, rel string, timings http.Header) ([]byte, int) {
	client, err := s.previewNodeClient(scope.machine)
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	target := "http://node" + nodePreviewPath + "/" + scope.ticket + "?file=" + url.QueryEscape(rel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, http.StatusBadGateway
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway
	}
	defer closePreviewBody(resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		for _, timing := range resp.Header.Values("Server-Timing") {
			if nodeFileReadTiming.MatchString(timing) {
				timings.Add("Server-Timing", timing)
				break
			}
		}
		return readPreviewBytes(resp.Body)
	case http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return nil, resp.StatusCode
	default:
		return nil, http.StatusBadGateway
	}
}
