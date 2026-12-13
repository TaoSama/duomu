package collie

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/TaoSama/collie/web"
)

func shortSHA256(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:4])
}

func TestManifestVersionedIconsAndMIME(t *testing.T) {
	if got := mime.TypeByExtension(".webmanifest"); got != "application/manifest+json" {
		t.Fatalf("mime.TypeByExtension(.webmanifest) = %q, want application/manifest+json", got)
	}

	h := (&Server{token: "tok", home: t.TempDir(), web: web.FS}).Routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest = %d, want 200", rec.Code)
	}
	mt, _, err := mime.ParseMediaType(rec.Header().Get("Content-Type"))
	if err != nil || mt != "application/manifest+json" {
		t.Fatalf("Content-Type = %q (parsed %q, err %v), want application/manifest+json", rec.Header().Get("Content-Type"), mt, err)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	tag := rec.Header().Get("ETag")
	if tag == "" {
		t.Fatal("missing ETag on /manifest.webmanifest")
	}

	var doc struct {
		ID    string `json:"id"`
		Icons []struct {
			Src string `json:"src"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if doc.ID != "/" {
		t.Fatalf("manifest id = %q, want /", doc.ID)
	}
	wantIcons := []string{
		"/app-icon-192.png",
		"/app-icon-512.png",
		"/app-icon-maskable-192.png",
		"/app-icon-maskable-512.png",
	}
	if len(doc.Icons) != len(wantIcons) {
		t.Fatalf("manifest icons count = %d, want %d", len(doc.Icons), len(wantIcons))
	}
	for i, wantPath := range wantIcons {
		u, err := url.Parse(doc.Icons[i].Src)
		if err != nil {
			t.Fatalf("parse icon src %q: %v", doc.Icons[i].Src, err)
		}
		wantHash := shortSHA256(t, web.FS, wantPath[1:])
		if u.Path != wantPath || u.Query().Get("v") != wantHash {
			t.Fatalf("icons[%d].src = %q, want %s?v=%s", i, doc.Icons[i].Src, wantPath, wantHash)
		}
		iconRec := httptest.NewRecorder()
		h.ServeHTTP(iconRec, httptest.NewRequest(http.MethodGet, doc.Icons[i].Src, nil))
		if iconRec.Code != http.StatusOK || iconRec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("GET %s = %d %q, want 200 image/png", doc.Icons[i].Src, iconRec.Code, iconRec.Header().Get("Content-Type"))
		}
	}

	for _, inm := range []string{tag, "W/" + tag} {
		reval := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil)
		req.Header.Set("If-None-Match", inm)
		h.ServeHTTP(reval, req)
		if reval.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%s returned %d, want 304", inm, reval.Code)
		}
	}
}

func TestIndexVersionedIconLinks(t *testing.T) {
	h := (&Server{token: "tok", home: t.TempDir(), web: web.FS}).Routes()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	tag := rec.Header().Get("ETag")
	if !strings.HasPrefix(tag, `W/"`) {
		t.Fatalf("gzipped / ETag = %q, want weak tag", tag)
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	bodyBytes, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzipped body: %v", err)
	}
	body := string(bodyBytes)

	for _, p := range []string{"/icon.svg", "/icon-dark.svg", "/icon-512.png"} {
		want := `href="` + p + `?v=` + shortSHA256(t, web.FS, p[1:]) + `"`
		if !strings.Contains(body, want) {
			t.Errorf("GET / missing versioned icon link %s", want)
		}
	}
	if !strings.Contains(body, `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Error("manifest link must remain unversioned at /manifest.webmanifest")
	}
	if !strings.Contains(body, `<link rel="stylesheet" href="/app.css">`) {
		t.Error("stylesheet links must remain unversioned")
	}

	swRaw, err := fs.ReadFile(web.FS, "sw.js")
	if err != nil {
		t.Fatalf("read sw.js: %v", err)
	}
	m := regexp.MustCompile(`const VERSIONED_ICONS = (\[[^\]]*\]);`).FindSubmatch(swRaw)
	if m == nil {
		t.Fatal("sw.js missing VERSIONED_ICONS list")
	}
	var swIcons []string
	if err := json.Unmarshal(m[1], &swIcons); err != nil {
		t.Fatalf("unmarshal VERSIONED_ICONS: %v", err)
	}
	for _, p := range []string{"/icon.svg", "/icon-dark.svg", "/icon-512.png"} {
		if !slices.Contains(swIcons, p) {
			t.Errorf("sw.js VERSIONED_ICONS missing %s", p)
		}
	}

	reval := httptest.NewRecorder()
	revalReq := httptest.NewRequest(http.MethodGet, "/", nil)
	revalReq.Header.Set("Accept-Encoding", "gzip")
	revalReq.Header.Set("If-None-Match", tag)
	h.ServeHTTP(reval, revalReq)
	if reval.Code != http.StatusNotModified {
		t.Fatalf("GET / revalidate = %d, want 304", reval.Code)
	}
}

func TestDynamicStaticConditionalAndRange(t *testing.T) {
	h := (&Server{token: "tok", home: t.TempDir(), web: web.FS}).Routes()

	for _, target := range []string{"/", "/manifest.webmanifest"} {
		t.Run(target, func(t *testing.T) {
			full := httptest.NewRecorder()
			h.ServeHTTP(full, httptest.NewRequest(http.MethodGet, target, nil))
			if full.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200", target, full.Code)
			}
			body := full.Body.Bytes()
			tag := full.Header().Get("ETag")
			if len(body) < 4 || tag == "" {
				t.Fatalf("GET %s body len=%d tag=%q", target, len(body), tag)
			}

			// Range request (even with Accept-Encoding: gzip) returns 206 and exact 4 bytes.
			rangeRec := httptest.NewRecorder()
			rangeReq := httptest.NewRequest(http.MethodGet, target, nil)
			rangeReq.Header.Set("Range", "bytes=0-3")
			rangeReq.Header.Set("Accept-Encoding", "gzip")
			h.ServeHTTP(rangeRec, rangeReq)
			if rangeRec.Code != http.StatusPartialContent {
				t.Fatalf("Range GET %s = %d, want 206", target, rangeRec.Code)
			}
			if got := rangeRec.Body.Bytes(); string(got) != string(body[:4]) {
				t.Fatalf("Range body = %q, want %q", got, body[:4])
			}
			wantCR := "bytes 0-3/" + strconv.Itoa(len(body))
			if got := rangeRec.Header().Get("Content-Range"); got != wantCR {
				t.Fatalf("Content-Range = %q, want %q", got, wantCR)
			}

			// If-Match mismatch returns 412.
			ifMatchRec := httptest.NewRecorder()
			ifMatchReq := httptest.NewRequest(http.MethodGet, target, nil)
			ifMatchReq.Header.Set("If-Match", `"wrong"`)
			h.ServeHTTP(ifMatchRec, ifMatchReq)
			if ifMatchRec.Code != http.StatusPreconditionFailed {
				t.Fatalf("If-Match wrong GET %s = %d, want 412", target, ifMatchRec.Code)
			}

			// If-None-Match wildcard and multi-ETag list return 304.
			for _, inm := range []string{"*", `"other", W/` + tag} {
				inmRec := httptest.NewRecorder()
				inmReq := httptest.NewRequest(http.MethodGet, target, nil)
				inmReq.Header.Set("If-None-Match", inm)
				h.ServeHTTP(inmRec, inmReq)
				if inmRec.Code != http.StatusNotModified {
					t.Fatalf("If-None-Match=%s GET %s = %d, want 304", inm, target, inmRec.Code)
				}
			}

			// HEAD returns 200 with Content-Length and empty body.
			headRec := httptest.NewRecorder()
			h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, target, nil))
			if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
				t.Fatalf("HEAD %s = %d len=%d, want 200 len=0", target, headRec.Code, headRec.Body.Len())
			}
			if got := headRec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
				t.Fatalf("HEAD Content-Length = %q, want %d", got, len(body))
			}
		})
	}
}

func TestWebBuildIncludesManifestIcons(t *testing.T) {
	baseFS := fstest.MapFS{
		"index.html": {Data: []byte(`<!doctype html><head>
<link rel="icon" href="/icon.svg">
<link rel="apple-touch-icon" href="/icon-512.png">
<link rel="manifest" href="/manifest.webmanifest">
</head>`)},
		"sw.js":                     {Data: []byte(`const BUILD = "__BUILD__"; const SHELL = ["__SHELL__"];`)},
		"html-viewer.html":          {Data: []byte("<html></html>")},
		"vendor/xterm.js":           {Data: []byte("xterm")},
		"icon.svg":                  {Data: []byte("<svg>v1</svg>")},
		"icon-512.png":              {Data: []byte("icon512-v1")},
		"app-icon-192.png":          {Data: []byte("app192-v1")},
		"app-icon-512.png":          {Data: []byte("app512-v1")},
		"app-icon-maskable-192.png": {Data: []byte("mask192-v1")},
		"app-icon-maskable-512.png": {Data: []byte("mask512-v1")},
		"manifest.webmanifest": {Data: []byte(`{
  "id": "/",
  "icons": [
    {"src": "/app-icon-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
    {"src": "/app-icon-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any"},
    {"src": "/app-icon-maskable-192.png", "sizes": "192x192", "type": "image/png", "purpose": "maskable"},
    {"src": "/app-icon-maskable-512.png", "sizes": "512x512", "type": "image/png", "purpose": "maskable"}
  ]
}`)},
	}

	clone := func(overrideName string, overrideData []byte) fstest.MapFS {
		cp := make(fstest.MapFS, len(baseFS))
		maps.Copy(cp, baseFS)
		if overrideName != "" {
			cp[overrideName] = &fstest.MapFile{Data: overrideData}
		}
		return cp
	}

	baseSrv := &Server{token: "tok", home: t.TempDir(), web: clone("", nil)}
	baseBuild := baseSrv.webBuild()
	if baseBuild == "" {
		t.Fatal("base webBuild is empty")
	}

	baseHandler := baseSrv.Routes()
	baseManifestRec := httptest.NewRecorder()
	baseHandler.ServeHTTP(baseManifestRec, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
	baseManifestETag := baseManifestRec.Header().Get("ETag")
	baseSWRec := httptest.NewRecorder()
	baseHandler.ServeHTTP(baseSWRec, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	baseSWETag := baseSWRec.Header().Get("ETag")
	if baseSWETag == "" {
		t.Fatal("sw.js response missing ETag")
	}
	conditionalSW := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	conditionalSW.Header.Set("If-None-Match", "W/"+baseSWETag)
	notModified := httptest.NewRecorder()
	baseHandler.ServeHTTP(notModified, conditionalSW)
	if notModified.Code != http.StatusNotModified || notModified.Body.Len() != 0 {
		t.Fatalf("unchanged sw.js returned status %d and %d bytes", notModified.Code, notModified.Body.Len())
	}

	// Exercise concurrent requests under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, p := range []string{"/", "/manifest.webmanifest", "/sw.js"} {
				r := httptest.NewRecorder()
				baseHandler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, p, nil))
				if r.Code != http.StatusOK {
					t.Errorf("concurrent GET %s = %d", p, r.Code)
				}
			}
		}()
	}
	wg.Wait()

	for _, iconName := range []string{
		"app-icon-192.png",
		"app-icon-512.png",
		"app-icon-maskable-192.png",
		"app-icon-maskable-512.png",
	} {
		t.Run(iconName, func(t *testing.T) {
			mutFS := clone(iconName, []byte(iconName+"-v2"))
			mutSrv := &Server{token: "tok", home: t.TempDir(), web: mutFS}
			mutBuild := mutSrv.webBuild()
			if mutBuild == baseBuild {
				t.Fatalf("changing %s did not change webBuild (%s)", iconName, mutBuild)
			}

			mutHandler := mutSrv.Routes()
			swRec := httptest.NewRecorder()
			mutHandler.ServeHTTP(swRec, conditionalSW.Clone(t.Context()))
			if swRec.Code != http.StatusOK || swRec.Header().Get("ETag") == baseSWETag {
				t.Fatalf("changed sw.js returned status %d and ETag %q", swRec.Code, swRec.Header().Get("ETag"))
			}
			if !strings.Contains(swRec.Body.String(), `const BUILD = "`+mutBuild+`"`) {
				t.Fatalf("sw.js did not embed updated BUILD %s", mutBuild)
			}

			mRec := httptest.NewRecorder()
			mutHandler.ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/manifest.webmanifest", nil))
			if mRec.Header().Get("ETag") == baseManifestETag {
				t.Fatalf("changing %s did not change manifest ETag (%s)", iconName, baseManifestETag)
			}
			wantHash := shortSHA256(t, mutFS, iconName)
			if !strings.Contains(mRec.Body.String(), "/"+iconName+"?v="+wantHash) {
				t.Fatalf("manifest missing updated icon URL /%s?v=%s: %s", iconName, wantHash, mRec.Body.String())
			}
		})
	}
}
