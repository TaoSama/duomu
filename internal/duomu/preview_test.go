package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const testPreviewHost = "https://hub.example:8443"

var previewTestCSS = "body { color: red }\n" + strings.Repeat(".section { display: grid; }\n", 70)

func previewCall(h http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, testPreviewHost+target, strings.NewReader(body))
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func writePreviewFixture(t *testing.T, dir string) {
	t.Helper()
	put := func(rel, content string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("prototype/report.html", `<!doctype html><script>const value = "</iframe><script>";</script>`)
	put("prototype/style.css", "body { color: red }")
	put("prototype/large.css", previewTestCSS)
	put("prototype/assets/mod.mjs", "export const report = true;")
	put("prototype/assets/sibling.htm", "<h1>nested</h1>")
	put("prototype/folder.html/notes.txt", "directory kept in the reader")
	put("prototype/assets/icon.svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>throw 0</script></svg>`)
	put("prototype/assets/data.json", `{"name":"report"}`)
	put("prototype/plain.txt", "<html>would be markup</html>")
	put("prototype/limit.html", strings.Repeat("a", fileHTMLMax-len("<!-- complete -->"))+"<!-- complete -->")
	put("prototype/oversized.html", strings.Repeat("a", fileHTMLMax+1))
	put("prototype/limit.css", strings.Repeat("c", fileHTMLMax))
	put("prototype/data.env", "private")
	put("prototype/.private.txt", "hidden")
	put("prototype/assets/.metadata/data.json", "hidden")
	put("prototype/.settings/data.json", "hidden")
	put("prototype/report 100%.html", "<p>escaped name</p>")
	put("secret.txt", "outside")
	for link, target := range map[string]string{
		"inside.css":       "style.css",
		"hidden.txt":       ".private.txt",
		"hidden":           ".settings",
		"absolute.txt":     filepath.Join(dir, "secret.txt"),
		"relative.txt":     "../secret.txt",
		"outside":          "..",
		"report-link.html": "../secret.txt",
	} {
		if err := os.Symlink(target, filepath.Join(dir, "prototype", link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(dir, "prototype", "plain.txt"), fileHTMLMax+1); err != nil {
		t.Fatal(err)
	}
}

func requestPreview(t *testing.T, h http.Handler, name, machine string, headers map[string]string, status int) previewResult {
	t.Helper()
	body, err := json.Marshal(previewRequest{Path: name, Machine: machine})
	if err != nil {
		t.Fatal(err)
	}
	w := previewCall(h, http.MethodPost, previewMintPath, string(body), headers)
	if w.Code != status {
		t.Fatalf("mint %s on %s: %d %s (want %d)", name, machine, w.Code, w.Body, status)
	}
	var out previewResult
	if status == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.URL, previewPrefix) || out.Token != "" || out.File != "" || out.Size <= 0 {
			t.Fatalf("unexpected mint result: %+v", out)
		}
		if got := w.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Fatalf("mint cache control = %q", got)
		}
	}
	return out
}

func TestScopedHTMLPreview(t *testing.T) {
	for _, machine := range []string{"", "mac"} {
		t.Run("machine="+machine, func(t *testing.T) {
			home := t.TempDir()
			s := &Server{home: home, token: "test-token", web: web.FS}
			t.Cleanup(s.previews.close)
			if machine == "" {
				writePreviewFixture(t, home)
			} else {
				node := &Server{home: t.TempDir(), node: true}
				t.Cleanup(node.previews.close)
				writePreviewFixture(t, node.home)
				nodeRoutes := node.NodeRoutes()
				s.herdr, _ = remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Server-Timing", `other;desc="private node metadata"`)
					nodeRoutes.ServeHTTP(w, r)
					if strings.HasPrefix(r.URL.Path, nodePreviewPath+"/") && r.URL.Query().Get("file") == "large.css" &&
						w.Header().Get("Content-Encoding") != "gzip" {
						t.Error("large CSS should be gzipped on the node relay")
					}
				}), false)
			}
			h := s.Routes()
			const entry = "~/prototype/report.html"
			auth := map[string]string{"Authorization": "Bearer test-token"}
			requestPreview(t, h, entry, machine, nil, http.StatusUnauthorized)
			session := previewCall(h, http.MethodGet, "/api/session", "", map[string]string{
				"Cookie": cookieName + "=test-token", "Origin": "null",
			})
			if session.Code != http.StatusUnauthorized || session.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("opaque origin authenticated to the API: %d %v", session.Code, session.Header())
			}
			requestPreview(t, h, entry, machine, map[string]string{"Authorization": auth["Authorization"], "Origin": "null"}, http.StatusForbidden)
			requestPreview(t, h, "~/prototype/report-link.html", machine, auth, http.StatusNotFound)
			requestPreview(t, h, "~/prototype/style.css", machine, auth, http.StatusBadRequest)
			folder, err := json.Marshal(previewRequest{Path: "~/prototype/folder.html", Machine: machine})
			if err != nil {
				t.Fatal(err)
			}
			folderReply := previewCall(h, http.MethodPost, previewMintPath, string(folder), auth)
			if folderReply.Code != http.StatusNotFound || folderReply.Header().Get("X-File-Kind") != "directory" {
				t.Fatalf("directory at an HTML path: %d %v", folderReply.Code, folderReply.Header())
			}
			out := requestPreview(t, h, entry, machine, auth, http.StatusOK)
			if out.Path != entry {
				t.Fatalf("display path = %q", out.Path)
			}
			limit := requestPreview(t, h, "~/prototype/limit.html", machine, auth, http.StatusOK)
			if limit.Size != fileHTMLMax {
				t.Fatalf("20 MiB mint size = %d, want %d", limit.Size, fileHTMLMax)
			}
			limitGet := previewCall(h, http.MethodGet, limit.URL, "", nil)
			if limitGet.Code != http.StatusOK || !strings.Contains(limitGet.Body.String(), "&lt;!-- complete --&gt;") {
				t.Fatalf("20 MiB preview did not reach its final bytes: %d", limitGet.Code)
			}
			requestPreview(t, h, "~/prototype/oversized.html", machine, auth, http.StatusRequestEntityTooLarge)
			escaped := requestPreview(t, h, "~/prototype/report 100%.html", machine, auth, http.StatusOK)
			if !strings.HasSuffix(escaped.URL, "/report%20100%25.html") {
				t.Fatalf("escaped path = %q", escaped.URL)
			}
			escapedGet := previewCall(h, http.MethodGet, escaped.URL, "", nil)
			if escapedGet.Code != http.StatusOK || !strings.Contains(escapedGet.Body.String(), "escaped name") {
				t.Fatalf("escaped entry GET: %d %s", escapedGet.Code, escapedGet.Body)
			}
			base := strings.TrimSuffix(out.URL, "report.html")
			other := requestPreview(t, h, entry, machine, auth, http.StatusOK)
			if out.URL == other.URL {
				t.Fatal("minted the same token twice")
			}
			css := previewCall(h, http.MethodGet, base+"large.css", "", nil)
			timings := strings.Join(css.Header().Values("Server-Timing"), ",")
			if css.Code != http.StatusOK || css.Body.String() != previewTestCSS ||
				!strings.Contains(timings, "file_read;dur=") || strings.Contains(timings, "private node metadata") {
				t.Fatalf("scoped CSS response: %d, %d bytes, timings %q", css.Code, css.Body.Len(), timings)
			}
			limitCSS := previewCall(h, http.MethodGet, base+"limit.css", "", nil)
			if limitCSS.Code != http.StatusOK || limitCSS.Body.Len() != fileHTMLMax {
				t.Fatalf("20 MiB scoped CSS response: %d, %d bytes", limitCSS.Code, limitCSS.Body.Len())
			}

			for _, asset := range []struct{ name, contentType, body string }{
				{"report.html", "text/html; charset=utf-8", `&lt;/iframe&gt;&lt;script&gt;`},
				{"style.css", "text/css; charset=utf-8", "body { color: red }"},
				{"inside.css", "text/css; charset=utf-8", "body { color: red }"},
				{"assets/mod.mjs", "text/javascript; charset=utf-8", "export const report"},
				{"assets/data.json", "application/json", `{"name":"report"}`},
				{"assets/icon.svg", "image/svg+xml", "<svg"},
				{"assets/sibling.htm", "text/html; charset=utf-8", "&lt;h1&gt;nested&lt;/h1&gt;"},
			} {
				w := previewCall(h, http.MethodGet, base+asset.name+"?v=1", "", map[string]string{"Origin": "null"})
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), asset.body) {
					t.Fatalf("read %s: %d %s", asset.name, w.Code, w.Body)
				}
				for key, expected := range map[string]string{
					"Content-Type": asset.contentType, "Cache-Control": "private, no-store",
					"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
					"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Credentials": "",
				} {
					if got := w.Header().Get(key); got != expected {
						t.Errorf("%s %s = %q, want %q", asset.name, key, got, expected)
					}
				}
				csp := w.Header().Get("Content-Security-Policy")
				if strings.HasPrefix(asset.contentType, "text/html") {
					for _, directive := range []string{"script-src 'unsafe-inline'", "frame-src", "connect-src", "base-uri"} {
						if !strings.Contains(csp, directive+" "+testPreviewHost+base) {
							t.Errorf("%s: missing scoped %s in %q", asset.name, directive, csp)
						}
					}
					if !strings.HasPrefix(csp, "sandbox allow-scripts; default-src 'none'") ||
						strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, strings.TrimSuffix(other.URL, "report.html")) ||
						!strings.Contains(w.Header().Get("Connection-Allowlist"), testPreviewHost+base+"*") ||
						!strings.Contains(w.Body.String(), `<iframe sandbox="allow-scripts"`) {
						t.Fatalf("unexpected HTML sandbox: %q %s", csp, w.Body)
					}
				} else if csp != "sandbox; default-src 'none'" {
					t.Errorf("%s: resource CSP = %q", asset.name, csp)
				}
			}

			for _, bad := range []string{
				"../secret.txt", "%2e%2e/secret.txt", "assets/%2E%2E/mod.mjs",
				"/secret.txt", "%2fsecret.txt", "assets%2Fmod.mjs", "assets%5cmod.mjs",
				"C:%5csecret.txt", "report.html%00", "%252e%252e/secret.txt",
				"absolute.txt", "relative.txt", "outside/secret.txt", "data.env", "missing.txt",
				".private.txt", "%2eprivate.txt", ".settings/data.json", "assets/.metadata/data.json", "hidden.txt", "hidden/data.json",
			} {
				w := previewCall(h, http.MethodGet, base+bad, "", nil)
				if w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
					t.Errorf("bad path %q: %d %s", bad, w.Code, w.Body)
				}
			}
			w := previewCall(h, http.MethodGet, base+"plain.txt", "", nil)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("oversized asset: %d", w.Code)
			}
			w = previewCall(h, http.MethodHead, base+"style.css", "", nil)
			if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "19" {
				t.Fatalf("HEAD: %d %v %q", w.Code, w.Header(), w.Body.String())
			}
			w = previewCall(h, http.MethodPost, out.URL, "", nil)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
				t.Fatalf("POST capability: %d %v", w.Code, w.Header())
			}
			for _, token := range []string{"invalid", strings.Repeat("f", previewTokenChars)} {
				if w := previewCall(h, http.MethodGet, previewPrefix+token+"/report.html", "", nil); w.Code != http.StatusNotFound {
					t.Fatalf("invalid token: %d", w.Code)
				}
			}
			token, _ := splitPreviewPath(out.URL)
			s.previews.mu.Lock()
			lease := s.previews.leases[token]
			lease.expires = time.Now().Add(-time.Second)
			s.previews.leases[token] = lease
			s.previews.mu.Unlock()
			if w := previewCall(h, http.MethodGet, out.URL, "", nil); w.Code != http.StatusNotFound {
				t.Fatalf("expired token: %d", w.Code)
			}
		})
	}
}

func TestNodePreviewRejectsUnscopedPaths(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	writePreviewFixture(t, node.home)
	t.Cleanup(node.previews.close)
	h := node.NodeRoutes()
	entry := previewCall(h, http.MethodPost, nodePreviewPath, `{"path":"~/prototype/report.html"}`, nil)
	var out previewResult
	if err := json.Unmarshal(entry.Body.Bytes(), &out); entry.Code != http.StatusOK || err != nil || !validPreviewToken(out.Token) {
		t.Fatalf("node mint: %d %v", entry.Code, err)
	}
	for _, rel := range []string{"../secret.txt", "/secret.txt", `assets\mod.mjs`, "assets/%2fmod.mjs",
		"%2e%2e/secret.txt", "style.css\x00", "relative.txt", "outside/secret.txt", ".settings/data.json", "hidden/data.json"} {
		w := previewCall(h, http.MethodGet, nodePreviewPath+"/"+out.Token+"?file="+url.QueryEscape(rel), "", nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("node path %q: %d", rel, w.Code)
		}
	}
}

func TestPreviewDirectoryStaysBoundAndLeaseLimitIsLimited(t *testing.T) {
	home := t.TempDir()
	writePreviewFixture(t, home)
	s := &Server{home: home, token: "test-token", web: web.FS}
	t.Cleanup(s.previews.close)
	h := s.Routes()
	auth := map[string]string{"Authorization": "Bearer test-token"}
	first := requestPreview(t, h, "~/prototype/report.html", "", auth, http.StatusOK)
	if err := os.Rename(filepath.Join(home, "prototype"), filepath.Join(home, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(home, "prototype")); err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(first.URL, "report.html")
	for _, tc := range []struct {
		file   string
		status int
	}{{"style.css", http.StatusOK}, {"secret.txt", http.StatusNotFound}} {
		if w := previewCall(h, http.MethodGet, base+tc.file, "", nil); w.Code != tc.status {
			t.Errorf("renamed root %s: %d", tc.file, w.Code)
		}
	}
	for i := 0; i < previewMaxLeases; i++ {
		s.previews.issue(previewScope{})
	}
	s.previews.mu.Lock()
	got := len(s.previews.leases)
	s.previews.mu.Unlock()
	if got != previewMaxLeases {
		t.Fatalf("leases: %d, want %d", got, previewMaxLeases)
	}
	if w := previewCall(h, http.MethodGet, first.URL, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("evicted token: %d", w.Code)
	}
}

func TestPreviewNonHTMLIsNeverRenderedAsHTML(t *testing.T) {
	s := &Server{home: t.TempDir(), token: "test-token", web: web.FS}
	t.Cleanup(s.previews.close)
	writePreviewFixture(t, s.home)
	p := filepath.Join(s.home, "prototype", "plain.txt")
	const contents = "<script>throw 0</script>"
	if err := os.WriteFile(p, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	h := s.Routes()
	out := requestPreview(t, h, "~/prototype/report.html", "", map[string]string{"Authorization": "Bearer test-token"}, http.StatusOK)
	w := previewCall(h, http.MethodGet, strings.TrimSuffix(out.URL, "report.html")+"plain.txt", "", nil)
	if w.Code != http.StatusOK || w.Body.String() != contents || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
		t.Fatalf("renderable non-HTML asset: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestPreviewReaderScriptMatchesWebGlobal(t *testing.T) {
	rec := httptest.NewRecorder()
	writePreviewReader(rec, []byte("<!doctype html><h1>Preview</h1>"))
	htmlDoc := rec.Body.String()

	const marker = "</template><script>"
	_, rest, ok := strings.Cut(htmlDoc, marker)
	if !ok {
		t.Fatalf("preview reader missing %q", marker)
	}
	script, _, ok := strings.Cut(rest, "</script>")
	if !ok {
		t.Fatal("preview reader missing closing </script>")
	}
	if !strings.HasPrefix(script, web.HTMLSelection) {
		t.Fatal("preview reader script does not embed web.HTMLSelection")
	}

	tail := strings.TrimSpace(strings.TrimPrefix(script, web.HTMLSelection))
	call := regexp.MustCompile(`^([A-Za-z_$][A-Za-z0-9_$]*)\.startScopedReader\(\);$`).FindStringSubmatch(tail)
	if len(call) != 2 {
		t.Fatalf("unexpected preview reader bootstrap tail: %q", tail)
	}
	globalName := call[1]
	exportRe := regexp.MustCompile(`\b(?:window|globalThis|self)\.` + regexp.QuoteMeta(globalName) + `\s*=`)
	if !exportRe.MatchString(web.HTMLSelection) {
		t.Fatalf("preview reader calls %s.startScopedReader(), but web/html-selection.js does not export %s", globalName, globalName)
	}
}
