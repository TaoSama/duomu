package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

func TestReaderFileCache(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	s := &Server{token: "master-test", web: web.FS, auths: &Auth{
		master: "master-test",
		devices: map[string]*Device{
			hashToken("first"):  {ID: "first", Kind: "browser", Hash: hashToken("first")},
			hashToken("second"): {ID: "second", Kind: "browser", Hash: hashToken("second")},
		},
	}}
	hub, machine := remoteNode(t, nil, node.NodeRoutes(), false)
	s.herdr = hub
	routes := s.Routes()
	file := filepath.Join(node.home, "report.md")
	save := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := "/api/file?machine=mac&path=~/report.md"
	call := func(method, target, browser string, status int, content string, cached bool) {
		t.Helper()
		h := map[string]string{"Accept-Encoding": "gzip", "Sec-Fetch-Site": "same-origin"}
		if browser != "" {
			h["Cookie"] = cookieName + "=" + browser
		}
		w := previewCall(routes, method, target, "", h)
		if w.Code != status || (w.Header().Get(readerCachedHeader) == "1") != cached ||
			(content != "" && w.Body.String() != content) {
			t.Fatalf("%s %s: code %d, headers %v, body %q", method, target, w.Code, w.Header(), w.Body.String())
		}
	}
	save("original")
	call("GET", target+"&reader=1", "first", 200, "original", false)
	hub.detach(machine.ID, nil)
	call("GET", target+"&reader=1", "first", 200, "original", true)
	call("GET", target+"&reader=1", "second", 503, "", false)
	call("GET", target+"&reader=1", "", 401, "", false)
	call("GET", target, "first", 503, "", false)
	call("GET", target+"&reader=1&download=1", "first", 503, "", false)
	call("HEAD", target+"&reader=1", "first", 503, "", false)

	save("updated")
	machine.Online = true
	hub.attach(machine)
	call("GET", target+"&reader=1", "first", 200, "updated", false)
	hub.detach(machine.ID, nil)
	call("GET", target+"&reader=1", "first", 200, "updated", true)

	call("POST", "/api/logout", "first", 200, "", false)
	call("GET", target+"&reader=1", "first", 503, "", false)
	machine.Online = true
	hub.attach(machine)
	call("GET", target+"&reader=1", "first", 200, "updated", false)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	call("GET", target+"&reader=1", "first", 404, "", false)
	hub.detach(machine.ID, nil)
	call("GET", target+"&reader=1", "first", 503, "", false)
}

func TestReaderHTMLCacheUsesFetchedDocument(t *testing.T) {
	node := &Server{home: t.TempDir(), node: true}
	s := &Server{token: "master-test", web: web.FS}
	t.Cleanup(node.previews.close)
	t.Cleanup(s.previews.close)
	writePreviewFixture(t, node.home)
	s.herdr, _ = remoteNode(t, nil, node.NodeRoutes(), false)
	routes := s.Routes()
	auth := map[string]string{"Authorization": "Bearer master-test"}
	mint := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(previewRequest{Path: path, Machine: "mac", Reader: true})
		if err != nil {
			t.Fatal(err)
		}
		return previewCall(routes, http.MethodPost, previewMintPath, string(payload), auth)
	}
	const path = "~/prototype/report.html"
	lease := mint(path)
	if lease.Code != 200 {
		t.Fatalf("mint: %+v", lease)
	}
	var preview previewResult
	if err := json.Unmarshal(lease.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	body := previewCall(routes, http.MethodGet, preview.URL, "", nil)
	if body.Code != 200 {
		t.Fatalf("load preview: %d %s", body.Code, body.Body)
	}

	unopened := "~/prototype/report 100%.html"
	if w := mint(unopened); w.Code != 200 {
		t.Fatalf("mint unopened: %+v", w)
	}
	s.herdr.detach("mac", nil)
	if w := mint(unopened); w.Code != 503 {
		t.Fatalf("mint alone populated the cache: %+v", w)
	}
	cached := mint(path)
	original, err := os.ReadFile(filepath.Join(node.home, "prototype", "report.html"))
	if err != nil {
		t.Fatal(err)
	}
	if cached.Code != 200 || cached.Header().Get(readerCachedHeader) != "1" ||
		cached.Header().Get("Content-Security-Policy") != "sandbox" || !bytes.Equal(cached.Body.Bytes(), original) {
		t.Fatalf("HTML fallback: %+v", cached)
	}
	get := "/api/file?machine=mac&reader=1&as=html&path=" + url.QueryEscape(path)
	w := previewCall(routes, "GET", get, "", auth)
	if w.Code != 200 || w.Body.String() != cached.Body.String() {
		t.Fatalf("single-file path did not reuse the HTML: %d %s", w.Code, w.Body)
	}
}

func TestReaderCacheTTLAndCapacity(t *testing.T) {
	now := time.Now()
	cache := &readerCache{}
	key := readerCacheKey{device: "browser", machine: "mac", path: "a"}
	cache.put(readerCacheWrite{key: key}, readerCacheEntry{body: []byte("v1"), at: now})
	if _, ok := cache.get(key, now.Add(readerCacheTTL-time.Nanosecond)); !ok {
		t.Fatal("entry expired too soon")
	}
	if _, ok := cache.get(key, now.Add(readerCacheTTL)); ok {
		t.Fatal("entry survived its original TTL after a read")
	}

	body := make([]byte, fileImageMax)
	for i := range 4 {
		key.path = string(rune('a' + i))
		cache.put(readerCacheWrite{key: key}, readerCacheEntry{body: body, at: now.Add(time.Duration(i))})
	}
	key.path = "a"
	if _, ok := cache.get(key, now); ok || cache.bytes > readerCacheBytes {
		t.Fatalf("capacity failed: oldest present=%t, bytes=%d", ok, cache.bytes)
	}

	write := readerCacheWrite{key: key}
	cache.discard("browser", "")
	cache.put(write, readerCacheEntry{body: body, at: now})
	if cache.bytes != 0 {
		t.Fatal("a request started before logout repopulated the cache")
	}
}

func TestReaderCachePairingAndRemoval(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	const masterToken = "master-test"
	node := &Server{home: t.TempDir(), node: true}
	hub, machine := remoteNode(t, nil, node.NodeRoutes(), false)
	s := &Server{token: masterToken, web: web.FS, herdr: hub, auths: newAuth(db, masterToken)}
	pair := func(kind, name string) (*Device, string) {
		t.Helper()
		code, _ := s.auths.newCode(kind)
		device, token, err := s.auths.redeem(code, kind, name, "")
		if err != nil {
			t.Fatal(err)
		}
		return device, token
	}
	browser, browserToken := pair("browser", "Master")
	_, nodeToken := pair("machine", machine.ID)
	if browser.ID != "master" {
		t.Fatalf("fixture did not use the colliding ID: %s", browser.ID)
	}
	h := s.Routes()
	do := func(method, path, token string, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := previewCall(h, method, path, "", map[string]string{
			"Authorization": "Bearer " + token, "Sec-Fetch-Site": "same-origin",
		})
		if res.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, res.Code, status, res.Body)
		}
		return res
	}
	save := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(node.home, "report.md"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := "/api/file?reader=1&path=~/report.md&machine=" + machine.ID
	assertCached := func(token, content string) {
		t.Helper()
		res := do(http.MethodGet, target, token, http.StatusOK)
		if res.Header().Get(readerCachedHeader) != "1" || res.Body.String() != content {
			t.Fatalf("expected cached %q, got headers %v body %q", content, res.Header(), res.Body.String())
		}
	}

	save("master copy")
	do(http.MethodGet, target, masterToken, http.StatusOK)
	save("paired browser copy")
	do(http.MethodGet, target, browserToken, http.StatusOK)
	hub.detach(machine.ID, nil)
	assertCached(masterToken, "master copy")
	assertCached(browserToken, "paired browser copy")

	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+browserToken)
	write := s.readerCacheWrite(req, machine.ID, "~/report.md", "")
	do(http.MethodPost, "/api/logout", nodeToken, http.StatusOK)
	if after := s.readerCacheWrite(req, machine.ID, "~/report.md", ""); after != write {
		t.Fatal("logging out a machine token changed the browser cache epoch")
	}
	do(http.MethodPost, "/api/logout", browserToken, http.StatusOK)
	do(http.MethodGet, target, browserToken, http.StatusServiceUnavailable)
	assertCached(masterToken, "master copy")

	machine.Online = true
	hub.attach(machine)
	do(http.MethodGet, target, browserToken, http.StatusOK)
	do(http.MethodPost, "/api/devices/"+browser.ID+"/delete", masterToken, http.StatusOK)
	do(http.MethodGet, target, browserToken, http.StatusUnauthorized)
	if _, ok := s.readerFiles.get(write.key, time.Now()); ok {
		t.Fatal("unpairing left cached content for the browser")
	}
	hub.detach(machine.ID, nil)
	assertCached(masterToken, "master copy")
	replacement, replacementToken := pair("browser", browser.Name)
	if replacement.ID != browser.ID {
		t.Fatalf("re-pairing did not reuse ID %q", browser.ID)
	}
	do(http.MethodGet, target, replacementToken, http.StatusServiceUnavailable)

	do(http.MethodPost, "/api/devices/"+machine.ID+"/delete", masterToken, http.StatusOK)
	do(http.MethodGet, target, masterToken, http.StatusServiceUnavailable)
}

func TestReaderCacheAuthoritativeMissAfterOtherBrowserLogout(t *testing.T) {
	var s Server
	key := readerCacheKey{device: "browser:first", machine: "mac", path: "~/report.md"}
	write := readerCacheWrite{key: key}
	now := time.Now()
	s.readerFiles.put(write, readerCacheEntry{body: []byte("original"), at: now})
	s.readerFiles.discard("browser:second", "")
	if err := s.cacheReaderResponse(write, &http.Response{StatusCode: http.StatusNotFound}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.readerFiles.get(key, now); ok {
		t.Fatal("another browser's logout prevented invalidation of a deleted file")
	}
}
