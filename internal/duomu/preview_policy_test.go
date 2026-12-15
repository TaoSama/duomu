package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/web"
)

func TestPreviewSharedDirectoriesUseSingleFile(t *testing.T) {
	for _, machine := range []string{"", "mac"} {
		t.Run("machine="+machine, func(t *testing.T) {
			home := t.TempDir()
			s := &Server{home: home, token: "test-token", web: web.FS}
			t.Cleanup(s.previews.close)
			if machine != "" {
				node := &Server{home: t.TempDir(), node: true}
				t.Cleanup(node.previews.close)
				home = node.home
				s.herdr, _ = remoteNode(t, nil, node.NodeRoutes(), false)
			}
			const html = "<p>single file</p>"
			if err := os.WriteFile(filepath.Join(home, "report.html"), []byte(html), 0o600); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(t.TempDir(), "home-alias")
			if err := os.Symlink(home, alias); err != nil {
				t.Fatal(err)
			}
			tmpAlias := filepath.Join(t.TempDir(), "tmp-alias")
			if err := os.Symlink("/tmp", tmpAlias); err != nil {
				t.Fatal(err)
			}
			hidden := filepath.Join(home, ".settings")
			if err := os.Mkdir(hidden, 0o700); err != nil {
				t.Fatal(err)
			}
			h, auth := s.Routes(), map[string]string{"Authorization": "Bearer test-token"}
			for _, p := range []string{"~/report.html", filepath.Join(alias, "report.html"),
				filepath.Join(tmpAlias, "report.html"), "/tmp/report.html", "/report.html",
				filepath.Join(hidden, "report.html")} {
				requestPreview(t, h, p, machine, auth, http.StatusNotImplemented)
			}
			w := previewCall(h, http.MethodGet, "/api/file?"+url.Values{
				"path": {"~/report.html"}, "as": {"html"}, "machine": {machine},
			}.Encode(), "", auth)
			if w.Code != http.StatusOK || w.Header().Get("X-File-Kind") != "html" || w.Body.String() != html {
				t.Fatalf("single-file preview: %d %v %s", w.Code, w.Header(), w.Body)
			}
		})
	}
}

func TestPreviewOldNodeUsesSingleFile(t *testing.T) {
	home := t.TempDir()
	const html = "<p>legacy report</p>"
	if err := os.WriteFile(filepath.Join(home, "report.html"), []byte(html), 0o600); err != nil {
		t.Fatal(err)
	}
	node := &Server{home: home, node: true}
	legacy := http.NewServeMux()
	legacy.HandleFunc("GET /api/file", node.routeFile)
	hub, _ := remoteNode(t, nil, legacy, false)
	s := &Server{herdr: hub, token: "test-token", web: web.FS}
	t.Cleanup(s.previews.close)
	h, auth := s.Routes(), map[string]string{"Authorization": "Bearer test-token"}
	requestPreview(t, h, "~/report.html", "mac", auth, http.StatusNotImplemented)
	w := previewCall(h, http.MethodGet, "/api/file?path=~/report.html&as=html&machine=mac", "", auth)
	if w.Code != http.StatusOK || w.Body.String() != html || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("legacy node fallback: %d %v %s", w.Code, w.Header(), w.Body)
	}
}

func TestPreviewStoreClosesPinnedRoots(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report.html"), []byte("<p>report</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	var store previewStore
	t.Cleanup(store.close)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	tok := store.issue(previewScope{root: root})
	scope, file, status := store.open(tok, "report.html", "")
	if status != http.StatusOK || file == nil || scope.root != nil {
		t.Fatalf("store exposed root or failed: %d %+v", status, scope)
	}
	defer closePreviewFile(file)
	store.close()
	if _, err := root.Stat("."); err == nil {
		t.Fatal("directory handle still open")
	}
	if _, f, status := store.open(tok, "report.html", ""); status != http.StatusNotFound || f != nil {
		t.Fatalf("lease still open: %d", status)
	}
	if data, err := io.ReadAll(file); err != nil || string(data) != "<p>report</p>" {
		t.Fatalf("already-open file: %q %v", data, err)
	}
}

func TestPreviewRequestScheme(t *testing.T) {
	for _, tc := range []struct {
		name, addr, forwarded, public, want string
		tls                                 bool
	}{
		{"TLS", "192.0.2.1:9000", "http", "", "https", true},
		{"uppercase", "127.0.0.1:9000", " HTTPS ", "", "https", false},
		{"multiple hops", "[::1]:9000", " https, http", "", "https", false},
		{"remote header ignored", "192.0.2.1:9000", "https", "", "http", false},
		{"remote header ignored with public URL", "192.0.2.1:9000", "http", "https://hub.example:8443/", "https", false},
		{"invalid proxy scheme", "[::1]:9000", "file", "https://hub.example:8443/", "https", false},
		{"trusted HTTP wins", "127.0.0.1:9000", "http", "https://hub.example:8443", "http", false},
		{"unmatched public URL", "127.0.0.1:9000", "", "https://hub.example:443", "http", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{publicURLs: []string{tc.public}}
			addr := "http://hub.example:8443"
			if tc.tls {
				addr = testPreviewHost
			}
			r := httptest.NewRequest(http.MethodGet, addr, nil)
			r.RemoteAddr = tc.addr
			r.Header.Set("X-Forwarded-Proto", tc.forwarded)
			if got := s.requestScheme(r); got != tc.want {
				t.Fatalf("scheme = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestPreviewCSPUsesServingHubOrigin(t *testing.T) {
	for _, site := range []string{"cross-site", "same-origin"} {
		t.Run(site, func(t *testing.T) {
			s := &Server{home: t.TempDir(), token: "test-token", web: web.FS, publicURLs: []string{testPreviewHost}}
			t.Cleanup(s.previews.close)
			writePreviewFixture(t, s.home)
			h := s.Routes()
			do := func(method, target, body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "http://hub.example:8443"+target, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer test-token")
				r.Header.Set("Origin", "https://linked.example")
				r.Header.Set("Sec-Fetch-Site", site)
				r.Header.Set("X-Forwarded-Proto", "http")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			w := do(http.MethodPost, previewMintPath, `{"path":"~/prototype/report.html"}`)
			var out previewResult
			if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || out.URL == "" {
				t.Fatalf("mint: %d %s", w.Code, w.Body)
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "https://linked.example" {
				t.Fatalf("cross-hub API CORS: %v", w.Header())
			}
			w = do(http.MethodGet, out.URL, "")
			prefix := testPreviewHost + strings.TrimSuffix(out.URL, "report.html")
			if got := w.Header().Get("Content-Security-Policy"); w.Code != http.StatusOK || got != previewPolicy(prefix) {
				t.Fatalf("serving hub CSP: %d %q", w.Code, got)
			}
		})
	}
}

func TestPreviewLocalUIRebasesTrustedPolicy(t *testing.T) {
	s := &Server{home: t.TempDir(), token: "test-token", web: web.FS}
	t.Cleanup(s.previews.close)
	writePreviewFixture(t, s.home)
	hub := httptest.NewServer(s.Routes())
	t.Cleanup(hub.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	node := &Server{node: true}
	local := startLocalUI(ctx, "127.0.0.1:0", hub.URL, node, node.NodeRoutes())
	if local == "" {
		t.Fatal("local UI failed to start")
	}
	client := hub.Client()
	req, err := http.NewRequest(http.MethodPost, local+previewMintPath, strings.NewReader(`{"path":"~/prototype/report.html"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Origin", local)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer closePreviewBody(resp.Body)
	var out previewResult
	if err := json.NewDecoder(resp.Body).Decode(&out); resp.StatusCode != http.StatusOK || err != nil || out.URL == "" {
		t.Fatalf("mint over local UI: %d %v", resp.StatusCode, err)
	}
	for _, origin := range []string{local, hub.URL} {
		resp, err := client.Get(origin + out.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		closePreviewBody(resp.Body)
		prefix := origin + strings.TrimSuffix(out.URL, "report.html")
		if got := resp.Header.Get("Content-Security-Policy"); resp.StatusCode != http.StatusOK || got != previewPolicy(prefix) ||
			err != nil || !bytes.Contains(body, []byte(`<iframe sandbox="allow-scripts"`)) {
			t.Fatalf("reader through %s: %d %q (%v)", origin, resp.StatusCode, got, err)
		}
	}
}
