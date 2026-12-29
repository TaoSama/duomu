package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Keep the policy for the embedded report aligned with the static demo's meta CSP.
const htmlViewerCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
	"img-src data:; font-src data:; connect-src 'none'; frame-src 'none'; worker-src 'none'; " +
	"object-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

const manifestContentType = "application/manifest+json; charset=utf-8"

type webBuildCache struct {
	once    sync.Once
	v       string
	page    []byte
	bundles map[string][]byte
	err     error
}

// These on-demand assets are kept alongside the page's linked startup files.
var deferredShellFiles = []string{
	"/rich-diagram.js", "/vendor/mermaid/mermaid.min.js",
	"/vendor/mermaid/LICENSE", "/vendor/mermaid/THIRD_PARTY_NOTICES",
	// Share-card export assets load on first use instead of blocking first paint;
	// precaching them here keeps offline exports working.
	"/share-card.css", "/i18n-share-card.js", "/share-card.js",
}

var (
	localShellRef = regexp.MustCompile(`(?i)<(?:script|link)\b[^>]*\s(?:src|href)\s*=\s*["'](/[^/"'?#][^"'?#]*)(?:[?#][^"']*)?["']`)
	iconLinkTag   = regexp.MustCompile(`(?i)<link\b[^>]*>`)
	iconLinkRel   = regexp.MustCompile(`(?i)\brel\s*=\s*["'](?:icon|apple-touch-icon)["']`)
	linkHrefAttr  = regexp.MustCompile(`(?i)(\bhref\s*=\s*["'])([^"']+)(["'])`)
)

func shellFiles(page []byte) []string {
	files := []string{"/"}
	for _, match := range localShellRef.FindAllSubmatch(page, -1) {
		files = append(files, string(match[1]))
	}
	return append(files, deferredShellFiles...)
}

func parseLocalWebAsset(raw string) (*url.URL, bool) {
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") || len(u.Path) <= 1 {
		return nil, false
	}
	return u, true
}

func webAssetHash(fsys fs.FS, name string) string {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:4])
}

func versionedAssetURL(fsys fs.FS, raw string) string {
	u, ok := parseLocalWebAsset(raw)
	if !ok {
		return raw
	}
	h := webAssetHash(fsys, u.Path[1:])
	if h == "" {
		return raw
	}
	q := u.Query()
	q.Set("v", h)
	u.RawQuery = q.Encode()
	return u.String()
}

// manifestIconFiles returns the local icon paths referenced by manifest.webmanifest.
func manifestIconFiles(fsys fs.FS) []string {
	raw, err := fs.ReadFile(fsys, "manifest.webmanifest")
	if err != nil {
		return nil
	}
	var doc struct {
		Icons []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var icons []string
	for _, icon := range doc.Icons {
		if u, ok := parseLocalWebAsset(icon.Src); ok {
			icons = append(icons, u.Path)
		}
	}
	return icons
}

func versionedManifest(fsys fs.FS) ([]byte, error) {
	raw, err := fs.ReadFile(fsys, "manifest.webmanifest")
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw, nil
	}
	if icons, ok := doc["icons"].([]any); ok {
		for _, item := range icons {
			icon, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if src, ok := icon["src"].(string); ok {
				icon["src"] = versionedAssetURL(fsys, src)
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return raw, nil
	}
	return buf.Bytes(), nil
}

func versionedIndex(fsys fs.FS) ([]byte, error) {
	raw, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		return nil, err
	}
	return iconLinkTag.ReplaceAllFunc(raw, func(tag []byte) []byte {
		if !iconLinkRel.Match(tag) {
			return tag
		}
		return linkHrefAttr.ReplaceAllFunc(tag, func(attr []byte) []byte {
			m := linkHrefAttr.FindSubmatch(attr)
			if len(m) != 4 {
				return attr
			}
			next := versionedAssetURL(fsys, string(m[2]))
			if next == string(m[2]) {
				return attr
			}
			var out []byte
			out = append(out, m[1]...)
			out = append(out, next...)
			out = append(out, m[3]...)
			return out
		})
	}), nil
}

// xterm loads on the first visit to a terminal. The worker caches vendor
// requests on demand and the hash still invalidates that cached copy.
const xtermScript = "/vendor/xterm.js"

// webBuild fingerprints the web app's files, the service worker's and PWA icons included.
func (s *Server) webBuild() string {
	s.webBuildCache.once.Do(func() {
		if s.web == nil {
			return
		}
		page, err := versionedIndex(s.web)
		if err != nil {
			s.webBuildCache.err = err
			log.Printf("fingerprinting web shell: %v", err)
			return
		}
		s.webBuildCache.page, s.webBuildCache.bundles = bundleWebShell(s.web, page)
		s.webBuildCache.page = prioritizeScripts(s.webBuildCache.page)
		h := sha256.New()
		h.Write(s.webBuildCache.page)
		files := append([]string{"/sw.js", "/html-viewer.html", xtermScript}, shellFiles(page)...)
		files = append(files, manifestIconFiles(s.web)...)
		for _, p := range files {
			if p == "/" {
				p = "/index.html"
			}
			b, _ := fs.ReadFile(s.web, p[1:])
			h.Write(b)
		}
		s.webBuildCache.v = hex.EncodeToString(h.Sum(nil)[:6])
	})
	return s.webBuildCache.v
}

func init() {
	_ = mime.AddExtensionType(".woff2", "font/woff2")
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

type renderedStatic struct {
	once        sync.Once
	body        []byte
	tag         string
	contentType string
	ok          bool
}

func (c *renderedStatic) serve(w http.ResponseWriter, r *http.Request, name, contentType string, build func() ([]byte, error)) bool {
	c.once.Do(func() {
		b, err := build()
		if err != nil {
			return
		}
		sum := sha256.Sum256(b)
		c.body = b
		c.tag = `"` + hex.EncodeToString(sum[:8]) + `"`
		c.contentType = contentType
		c.ok = true
	})
	if !c.ok {
		return false
	}
	w.Header().Set("Content-Type", c.contentType)
	w.Header().Set("ETag", c.tag)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(c.body))
	return true
}

func (s *Server) static() http.Handler {
	files := http.FileServerFS(s.web)
	// Embedded files have no modification time, so browsers would guess how
	// long to keep them and run an old app.js after an upgrade. Tag each file
	// by its content and have the browser revalidate every time.
	var etags sync.Map
	var index, manifest renderedStatic
	etag := func(p string) string {
		if v, ok := etags.Load(p); ok {
			return v.(string)
		}
		b, err := fs.ReadFile(s.web, p)
		if err != nil {
			return ""
		}
		sum := sha256.Sum256(b)
		tag := `"` + hex.EncodeToString(sum[:8]) + `"`
		etags.Store(p, tag)
		return tag
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(p, "_shell-") {
			s.webBuild()
			if body, ok := s.webBuildCache.bundles[p]; ok {
				serveWebBundle(w, r, p, body)
				return
			}
		}
		if p == "" || p == "index.html" {
			build := s.webBuild()
			if expected := r.URL.Query().Get("__shell"); expected != "" && expected != build {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "web build changed", http.StatusConflict)
				return
			}
			if index.serve(w, r, "index.html", "text/html; charset=utf-8", func() ([]byte, error) {
				return s.webBuildCache.page, s.webBuildCache.err
			}) {
				return
			}
			p = "index.html"
		}
		if p == "manifest.webmanifest" {
			if manifest.serve(w, r, "manifest.webmanifest", manifestContentType, func() ([]byte, error) { return versionedManifest(s.web) }) {
				return
			}
		}
		if p == "sw.js" {
			s.serviceWorker(w, r)
			return
		}
		if p == "html-viewer.html" {
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Content-Security-Policy", htmlViewerCSP)
		}
		if p != "index.html" {
			if tag := etag(p); tag != "" {
				w.Header().Set("ETag", tag)
				w.Header().Set("Cache-Control", "no-cache")
				// Compressed responses carry the tag as weak (W/"…").
				if strings.TrimPrefix(r.Header.Get("If-None-Match"), "W/") == tag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
		files.ServeHTTP(w, r)
	})
}

// serviceWorker serves web/sw.js stamped with this build and its file list.
// A new build changes the script's bytes, which is how the browser learns to
// fetch the new app shell.
func (s *Server) serviceWorker(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(s.web, "sw.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	build := s.webBuild()
	if s.webBuildCache.err != nil {
		http.Error(w, s.webBuildCache.err.Error(), 500)
		return
	}
	list, err := json.Marshal(shellFiles(s.webBuildCache.page))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	b = bytes.Replace(b, []byte(`"__BUILD__"`), []byte(`"`+build+`"`), 1)
	b = bytes.Replace(b, []byte(`["__SHELL__"]`), list, 1)
	sum := sha256.Sum256(b)
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	http.ServeContent(w, r, "sw.js", time.Time{}, bytes.NewReader(b))
}
