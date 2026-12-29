package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebBundlesAddressContentAndPreserveTagBoundaries(t *testing.T) {
	const (
		first      = `<script src="/first.js"></script>`
		second     = `<script src="/second.js"></script>`
		explicit   = `<script defer src="/later.js"></script>`
		stylesheet = `<link rel="stylesheet" href="/one.css">`
	)
	fsys := fstest.MapFS{
		"first.js":  {Data: []byte("(() => { window.first = true })()")},
		"second.js": {Data: []byte("(() => { window.second = window.first })()")},
		"later.js":  {Data: []byte("(() => { window.later = true })()")},
		"one.css":   {Data: []byte(".one { display: block }")},
		"two.css":   {Data: []byte(".two { background: url(icon.svg) }")},
		"sw.js":     {Data: []byte(`const BUILD = "__BUILD__"; const SHELL = ["__SHELL__"];`)},
	}
	fsys["index.html"] = &fstest.MapFile{Data: []byte(strings.Join([]string{
		stylesheet, `<link rel="stylesheet" href="/two.css">`, first, second, explicit, second,
	}, "\n"))}
	get := func(h http.Handler, url string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", url, rec.Code)
		}
		return rec
	}
	s := &Server{web: fsys}
	h := s.static()
	page := get(h, "/").Body.String()
	prioritized := strings.Replace(second, "<script", `<script fetchpriority="high"`, 1)
	if !strings.Contains(page, explicit+"\n"+prioritized) || strings.Contains(page, "first.js") {
		t.Fatalf("unexpected tag boundaries: %s", page)
	}
	if strings.Contains(page, `<script src="`) {
		t.Fatalf("a script waits for the stylesheets: %s", page)
	}
	if got := get(h, "/?__shell="+s.webBuild()).Body.String(); got != page {
		t.Fatal("worker entry point differs from the navigation page")
	}
	mismatched := httptest.NewRecorder()
	h.ServeHTTP(mismatched, httptest.NewRequest(http.MethodGet, "/?__shell=previous", nil))
	if mismatched.Code != http.StatusConflict {
		t.Fatalf("worker for another build received HTTP %d", mismatched.Code)
	}
	oldSW := get(h, "/sw.js").Body.String()
	if !strings.Contains(oldSW, `"/second.js"`) {
		t.Fatalf("standalone script missing from precache: %s", oldSW)
	}
	if len(s.webBuildCache.bundles) != 2 {
		t.Fatalf("expected one CSS and one JS bundle, got %d", len(s.webBuildCache.bundles))
	}
	for name, body := range s.webBuildCache.bundles {
		hash := sha256.Sum256(body)
		if !strings.HasPrefix(name, "_shell-"+hex.EncodeToString(hash[:16])) ||
			!strings.Contains(page, "/"+name) || !strings.Contains(oldSW, `"/`+name+`"`) {
			t.Errorf("bundle %s missing from page or precache, or hash differs", name)
		}
		rec := get(h, "/"+name)
		if rec.Body.String() != string(body) || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("invalid immutable asset: %s", name)
		}
	}
	if get(h, "/first.js").Body.String() != string(fsys["first.js"].Data) {
		t.Fatal("original source URL stopped serving its bytes")
	}
	fsys["first.js"] = &fstest.MapFile{Data: []byte("(() => { window.first = false })()")}
	updated := (&Server{web: fsys}).static()
	if get(updated, "/sw.js").Body.String() == oldSW || get(updated, "/").Body.String() == page {
		t.Fatal("changing a member should change both the shell and the worker stamp")
	}
}
