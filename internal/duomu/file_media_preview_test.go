package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestDetectPreviewMIME(t *testing.T) {
	mp4 := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, make([]byte, 16)...)
	m4a := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'M', '4', 'A', ' '}, make([]byte, 16)...)
	mov := append([]byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'q', 't', ' ', ' '}, make([]byte, 16)...)
	webm := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x01, 0x00, 0x00, 0x00}
	ogg := []byte("OggS\x00\x02\x00\x00OpusHead")
	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	mp3 := []byte("ID3\x03\x00\x00\x00\x00\x00\x00")
	pdf := []byte("%PDF-1.7\n1 0 obj\n")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`)
	html := []byte("<!doctype html><html><script>alert(1)</script></html>")
	bin := []byte{0x50, 0x4b, 0x03, 0x04, 0x00, 0x00}

	cases := []struct {
		name     string
		data     []byte
		file     string
		hint     string
		wantMIME string
		wantCat  string
	}{
		{"mp4", mp4, "clip.mp4", "video/mp4", "video/mp4", "video"},
		{"m4a", m4a, "note.m4a", "", "audio/mp4", "audio"},
		{"mov", mov, "clip.mov", "video/quicktime", "video/quicktime", "video"},
		{"webm", webm, "clip.webm", "", "video/webm", "video"},
		{"ogg voice", ogg, "voice", "", "audio/ogg", "audio"},
		{"ogv video", ogg, "clip.ogv", "", "video/ogg", "video"},
		{"wav", wav, "sound.wav", "", "audio/wav", "audio"},
		{"mp3", mp3, "track.mp3", "", "audio/mpeg", "audio"},
		{"pdf", pdf, "spec.pdf", "", "application/pdf", "pdf"},
		{"svg", svg, "icon.svg", "", "image/svg+xml", "image"},
		{"html never text/html", html, "page.html", "text/html", "text/plain; charset=utf-8", "html"},
		{"plain text", []byte("hello world\n"), "notes.txt", "", "text/plain; charset=utf-8", "text"},
		{"zip binary", bin, "bundle.zip", "application/zip", "application/octet-stream", "binary"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mime, cat := detectPreviewMIME(tc.data, tc.file, tc.hint)
			if mime != tc.wantMIME || cat != tc.wantCat {
				t.Fatalf("detectPreviewMIME(%q) = (%q, %q), want (%q, %q)", tc.file, mime, cat, tc.wantMIME, tc.wantCat)
			}
		})
	}
}

func TestInboxMediaURLsSignsVideoAudioAndPoster(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	m := InboxMsg{
		ID: "m99",
		View: &extproto.MessageView{
			Kind: "media",
			Nodes: []extproto.MessageNode{
				{
					Kind: "video", Text: "demo.mp4", Key: "file_v3_vid", Tone: "12345", Meta: "video/mp4", Value: "8000",
					Children: []extproto.MessageNode{{Kind: "image", Text: "demo.mp4", Key: "img_v3_poster", Tone: "poster"}},
				},
				{Kind: "audio", Text: "语音", Key: "file_v3_aud", Tone: "4096", Value: "3000"},
			},
		},
	}
	sp.s.inboxMediaURLs("larkx:c1", &m)
	vid := m.View.Nodes[0]
	if vid.Key != "" || !strings.HasPrefix(vid.URL, "/api/inbox/media?") {
		t.Fatalf("video node not signed: %+v", vid)
	}
	vq, _ := url.ParseQuery(strings.TrimPrefix(vid.URL, "/api/inbox/media?"))
	if vq.Get("kind") != "video" || vq.Get("mime") != "video/mp4" || vq.Get("sig") != sp.s.inboxMediaSig("larkx:c1", "m99", "file_v3_vid", "video") {
		t.Fatalf("unexpected video query: %v", vq)
	}
	poster := vid.Children[0]
	if poster.Key != "" || !strings.HasPrefix(poster.URL, "/api/inbox/media?") {
		t.Fatalf("poster child not signed: %+v", poster)
	}
	aud := m.View.Nodes[1]
	if aud.Key != "" || !strings.HasPrefix(aud.URL, "/api/inbox/media?") {
		t.Fatalf("audio node not signed: %+v", aud)
	}
}

func TestInboxMediaInlineAndRange(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "c1", ID: "setup", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	mp4 := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{'A'}, 32)...)
	pdf := []byte("%PDF-1.7\nhello pdf\n")
	html := []byte("<html><script>alert(1)</script></html>")

	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		switch req.Key {
		case "k_mp4":
			return extproto.Blob{Mime: "video/mp4", Data: base64.StdEncoding.EncodeToString(mp4)}, nil
		case "k_pdf":
			return extproto.Blob{Mime: "application/pdf", Data: base64.StdEncoding.EncodeToString(pdf)}, nil
		case "k_html":
			return extproto.Blob{Mime: "text/html", Data: base64.StdEncoding.EncodeToString(html)}, nil
		case "k_big":
			return nil, extproto.Errorf("media_too_large", "too big")
		}
		return nil, extproto.Errorf("media_unavailable", "gone")
	}, nil)
	hostPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	go srvPeer.Serve(t.Context())
	go hostPeer.Serve(t.Context())

	run := &extRun{h: h, man: man, peer: hostPeer, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = run
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	call := func(kind, key, name, extra, rng string) *httptest.ResponseRecorder {
		q := url.Values{"id": {c.ID}, "message": {"m1"}, "key": {key}, "kind": {kind}, "name": {name},
			"sig": {sp.s.inboxMediaSig(c.ID, "m1", key, kind)}}
		target := "/api/inbox/media?" + q.Encode()
		if extra != "" {
			target += "&" + extra
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, req)
		return w
	}

	// Video serves video/mp4 inline and supports Range 206.
	w := call("video", "k_mp4", "clip.mp4", "", "bytes=0-11")
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Type") != "video/mp4" || w.Body.Len() != 12 {
		t.Fatalf("video range: code=%d ct=%q len=%d", w.Code, w.Header().Get("Content-Type"), w.Body.Len())
	}
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline;") {
		t.Fatalf("expected inline disposition, got %q", w.Header().Get("Content-Disposition"))
	}

	// Video with download=1 forces attachment.
	w = call("video", "k_mp4", "clip.mp4", "download=1", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("video download: code=%d ct=%q cd=%q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Content-Disposition"))
	}

	// File with inline=1 for PDF serves application/pdf with PDF-safe CSP.
	w = call("file", "k_pdf", "doc.pdf", "inline=1", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/pdf" || w.Header().Get("X-File-Kind") != "pdf" {
		t.Fatalf("pdf inline: code=%d ct=%q kind=%q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("X-File-Kind"))
	}

	// File with inline=1 for HTML never serves text/html.
	w = call("file", "k_html", "index.html", "inline=1", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" ||
		w.Header().Get("X-File-Kind") != "html" || w.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("html inline: code=%d ct=%q kind=%q csp=%q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("X-File-Kind"), w.Header().Get("Content-Security-Policy"))
	}

	// media_too_large maps to 413.
	w = call("video", "k_big", "huge.mp4", "", "")
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for media_too_large, got %d", w.Code)
	}
}

func TestReadFileAsMediaRangeAndGuard(t *testing.T) {
	dir := t.TempDir()
	mp4Path := filepath.Join(dir, "sample.mp4")
	mp4 := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{'B'}, 32)...)
	if err := os.WriteFile(mp4Path, mp4, 0o600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("plain text"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/file?as=media&path="+url.QueryEscape(mp4Path), nil)
	req.Header.Set("Range", "bytes=0-15")
	w := httptest.NewRecorder()
	s.readFile(w, req)
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Type") != "video/mp4" ||
		w.Header().Get("X-File-Kind") != "video" || w.Body.Len() != 16 {
		t.Fatalf("readFile media range: code=%d ct=%q kind=%q len=%d", w.Code, w.Header().Get("Content-Type"), w.Header().Get("X-File-Kind"), w.Body.Len())
	}

	// Text file rejected by as=media (415).
	req2 := httptest.NewRequest(http.MethodGet, "/api/file?as=media&path="+url.QueryEscape(txtPath), nil)
	w2 := httptest.NewRecorder()
	s.readFile(w2, req2)
	if w2.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text as=media, got %d", w2.Code)
	}
}

func TestInboxMediaDiskCacheAndStructuredPreview(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "c1", ID: "setup", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	extCache := filepath.Join(extDir(h.home, "fake"), "data", "media-cache")
	if err := os.MkdirAll(extCache, 0o700); err != nil {
		t.Fatal(err)
	}
	mp4 := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, bytes.Repeat([]byte{'Z'}, 64)...)
	mp4Path := filepath.Join(extCache, "cached-video")
	if err := os.WriteFile(mp4Path, mp4, 0o600); err != nil {
		t.Fatal(err)
	}
	zipBytes := buildTestZip(t, map[string]string{"notes.txt": "inside zip"})
	zipPath := filepath.Join(extCache, "cached-zip")
	if err := os.WriteFile(zipPath, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	outsidePath := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		calls.Add(1)
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		if !req.PreferPath {
			t.Errorf("expected PreferPath=true")
		}
		switch req.Key {
		case "k_vid":
			return extproto.Blob{Path: mp4Path, Size: int64(len(mp4)), Mime: "video/mp4"}, nil
		case "k_zip":
			return extproto.Blob{Path: zipPath, Size: int64(len(zipBytes)), Mime: "application/zip"}, nil
		case "k_escape":
			return extproto.Blob{Path: outsidePath, Size: 6, Mime: "text/plain"}, nil
		}
		return nil, extproto.Errorf("media_unavailable", "gone")
	}, nil)
	hostPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	go srvPeer.Serve(t.Context())
	go hostPeer.Serve(t.Context())

	run := &extRun{h: h, man: man, peer: hostPeer, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = run
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	reqMedia := func(kind, key, name, extra, rng string) *httptest.ResponseRecorder {
		q := url.Values{"id": {c.ID}, "message": {"m2"}, "key": {key}, "kind": {kind}, "name": {name},
			"sig": {sp.s.inboxMediaSig(c.ID, "m2", key, kind)}}
		target := "/api/inbox/media?" + q.Encode()
		if extra != "" {
			target += "&" + extra
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, req)
		return w
	}

	// First Range request populates Hub disk cache.
	w1 := reqMedia("video", "k_vid", "demo.mp4", "", "bytes=0-15")
	if w1.Code != http.StatusPartialContent || w1.Body.Len() != 16 || w1.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("first range: code=%d len=%d ct=%q", w1.Code, w1.Body.Len(), w1.Header().Get("Content-Type"))
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call, got %d", calls.Load())
	}

	// Second Range request serves directly from Hub disk cache without hitting extension!
	w2 := reqMedia("video", "k_vid", "demo.mp4", "", "bytes=16-31")
	if w2.Code != http.StatusPartialContent || w2.Body.Len() != 16 {
		t.Fatalf("second range: code=%d len=%d", w2.Code, w2.Body.Len())
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cache hit (still 1 RPC), got %d", calls.Load())
	}

	// Structured preview over cached zip file.
	w3 := reqMedia("file", "k_zip", "pack.zip", "structured=1", "")
	if w3.Code != http.StatusOK {
		t.Fatalf("structured zip: code=%d body=%s", w3.Code, w3.Body.String())
	}
	var spv structuredPreview
	_ = json.Unmarshal(w3.Body.Bytes(), &spv)
	if spv.Kind != "archive" || len(spv.Entries) != 1 || spv.Entries[0].Path != "notes.txt" {
		t.Fatalf("unexpected structured zip: %+v", spv)
	}

	// Path outside extension media-cache is rejected.
	w4 := reqMedia("file", "k_escape", "secret.txt", "inline=1", "")
	if w4.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for escaped path, got %d", w4.Code)
	}
}

func TestValidateRemoteExtMediaPath(t *testing.T) {
	hex64 := strings.Repeat("a", 64)
	valid := "/home/user/.collie/ext/larkx/data/media-cache/" + hex64
	if err := validateRemoteExtMediaPath("larkx", valid); err != nil {
		t.Fatalf("expected valid path to pass, got %v", err)
	}
	bad := []string{
		"/home/user/.collie/node.json",
		"/home/user/.collie/ext/larkx/data/media-cache/../../../node.json",
		"/home/user/.collie/ext/other/data/media-cache/" + hex64,
		"/home/user/.collie/ext/larkx/data/media-cache/not-a-sha256",
		"relative/larkx/data/media-cache/" + hex64,
		"/etc/passwd",
	}
	for _, p := range bad {
		if err := validateRemoteExtMediaPath("larkx", p); err == nil {
			t.Fatalf("expected remote path %q to be rejected", p)
		}
	}
}

func TestPruneInboxMediaCacheLRU(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	writeEntry := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
		return p
	}
	expired := writeEntry("expired", 100, inboxMediaCacheTTL+time.Hour)
	oldest := writeEntry("oldest", 300, 3*time.Hour)
	middle := writeEntry("middle", 300, 2*time.Hour)
	newest := writeEntry("newest", 300, 1*time.Hour)

	pruneInboxMediaCacheLimit(dir, 650)

	if _, err := os.Stat(expired); !os.IsNotExist(err) {
		t.Fatalf("expected expired cache file to be evicted")
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatalf("expected oldest cache file to be evicted by LRU size cap")
	}
	if _, err := os.Stat(middle); err != nil {
		t.Fatalf("expected middle cache file to remain: %v", err)
	}
	if _, err := os.Stat(newest); err != nil {
		t.Fatalf("expected newest cache file to remain: %v", err)
	}
}

func TestInboxMediaPathModeImageRevalidates304(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "c_img", ID: "m1", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	extCache := filepath.Join(extDir(h.home, "fake"), "data", "media-cache")
	if err := os.MkdirAll(extCache, 0o700); err != nil {
		t.Fatal(err)
	}
	pngBytes := []byte("\x89PNG\r\n\x1a\npath-mode-image-fixture")
	imgPath := filepath.Join(extCache, "cached-img")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	var sawImagePreferPath atomic.Bool
	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		if req.Key == "k_img" && req.PreferPath {
			sawImagePreferPath.Store(true)
		}
		// Simulate an extension returning Path with a freshly updated file each call.
		future := time.Now().Add(time.Second)
		_ = os.Chtimes(imgPath, future, future)
		return extproto.Blob{Path: imgPath, Size: int64(len(pngBytes))}, nil
	}, nil)
	go srvPeer.Serve(t.Context())
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = &extRun{h: h, man: man, peer: extproto.NewPeer(hubConn, hubConn, "h", nil, nil), proc: extProcState{State: extRunning}}
	go h.runs["fake"].peer.Serve(t.Context())
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	get := func(etag string) *httptest.ResponseRecorder {
		q := url.Values{
			"id": {c.ID}, "message": {"m1"}, "key": {"k_img"}, "kind": {"image"},
			"sig": {sp.s.inboxMediaSig(c.ID, "m1", "k_img", "image")},
		}
		req := httptest.NewRequest(http.MethodGet, "/api/inbox/media?"+q.Encode(), nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, req)
		return w
	}

	w1 := get("")
	tag := w1.Header().Get("ETag")
	if w1.Code != http.StatusOK || tag == "" {
		t.Fatalf("first path-mode image: code=%d etag=%q", w1.Code, tag)
	}
	if sawImagePreferPath.Load() {
		t.Fatalf("expected Hub not to send PreferPath=true for kind=image")
	}
	w2 := get(tag)
	if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
		t.Fatalf("expected 304 for path-mode image revalidation, got code=%d body=%d etag2=%q",
			w2.Code, w2.Body.Len(), w2.Header().Get("ETag"))
	}
	sp.s.inboxMediaPrune.wg.Wait()
}

func TestInboxMediaImageCacheSkipsRewriteAndPrunesAsyncWithCooldown(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "c_img_opt", ID: "m1", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	pngA := []byte("\x89PNG\r\n\x1a\ninline-image-alpha")
	pngB := []byte("\x89PNG\r\n\x1a\ninline-image-beta-longer")
	pngC := []byte("\x89PNG\r\n\x1a\ninline-image-gamma")

	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		data := pngA
		if req.Key == "k_b" {
			data = pngB
		} else if req.Key == "k_c" {
			data = pngC
		}
		return extproto.Blob{Data: base64.StdEncoding.EncodeToString(data), Mime: "image/png"}, nil
	}, nil)
	go srvPeer.Serve(t.Context())
	run := &extRun{h: h, man: man, peer: extproto.NewPeer(hubConn, hubConn, "h", nil, nil), proc: extProcState{State: extRunning}}
	go run.peer.Serve(t.Context())
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = run
	h.mu.Unlock()
	t.Cleanup(func() {
		sp.s.inboxMediaPrune.wg.Wait()
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	var pruneCalls atomic.Int32
	sp.s.inboxMediaPrune.pruneFn = func(dir string) {
		pruneCalls.Add(1)
		pruneInboxMediaCache(dir)
	}

	get := func(key, etag string) *httptest.ResponseRecorder {
		q := url.Values{
			"id": {c.ID}, "message": {"m1"}, "key": {key}, "kind": {"image"},
			"sig": {sp.s.inboxMediaSig(c.ID, "m1", key, "image")},
		}
		req := httptest.NewRequest(http.MethodGet, "/api/inbox/media?"+q.Encode(), nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, req)
		return w
	}

	// First request populates cache and schedules one async prune.
	w1 := get("k_a", "")
	tag := w1.Header().Get("ETag")
	if w1.Code != http.StatusOK || tag == "" || !bytes.Equal(w1.Body.Bytes(), pngA) {
		t.Fatalf("first image: code=%d etag=%q len=%d", w1.Code, tag, w1.Body.Len())
	}
	sp.s.inboxMediaPrune.wg.Wait()
	if got := pruneCalls.Load(); got != 1 {
		t.Fatalf("prune calls after first write = %d, want 1", got)
	}

	cachePath := filepath.Join(sp.s.inboxMediaCacheDir(), inboxMediaCacheKey(c.ID, "m1", inboxMediaCacheResource("image", "k_a")))
	fi1, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("cached file missing: %v", err)
	}
	oldTime := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(cachePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Revalidation (304) must not rewrite the temp file/inode or re-prune, while refreshing mtime.
	w2 := get("k_a", tag)
	if w2.Code != http.StatusNotModified || w2.Body.Len() != 0 {
		t.Fatalf("expected 304 on revalidation, got code=%d body=%d", w2.Code, w2.Body.Len())
	}
	sp.s.inboxMediaPrune.wg.Wait()
	fi2, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(fi1, fi2) {
		t.Fatalf("expected cache hit to reuse existing file inode without temp rewrite")
	}
	if !fi2.ModTime().After(oldTime) {
		t.Fatalf("expected cache hit mtime to refresh beyond %v, got %v", oldTime, fi2.ModTime())
	}
	if got := pruneCalls.Load(); got != 1 {
		t.Fatalf("prune calls after cache hit = %d, want 1", got)
	}

	// Online inline image returns memory bytes directly without reopening the disk file.
	f, mem, _, status, msg := sp.s.inboxMediaOpen(context.Background(), c, run, "m1", "k_a", "image")
	if status != http.StatusOK || f != nil || !bytes.Equal(mem, pngA) {
		t.Fatalf("online inline open = file:%v memLen:%d status:%d msg:%s", f, len(mem), status, msg)
	}
	// Offline mode still reads from the persisted disk cache.
	f, mem, _, status, msg = sp.s.inboxMediaOpen(context.Background(), c, nil, "m1", "k_a", "image")
	if status != http.StatusOK || f == nil || mem != nil {
		t.Fatalf("offline open = file:%v memLen:%d status:%d msg:%s", f, len(mem), status, msg)
	}
	_ = f.Close()

	// Another distinct write inside the cooldown window does not trigger another prune scan.
	if w := get("k_b", ""); w.Code != http.StatusOK {
		t.Fatalf("second distinct image: %d", w.Code)
	}
	sp.s.inboxMediaPrune.wg.Wait()
	if got := pruneCalls.Load(); got != 1 {
		t.Fatalf("prune calls within cooldown = %d, want 1", got)
	}

	// After cooldown elapses, the next write schedules a new prune pass.
	sp.s.inboxMediaPrune.mu.Lock()
	sp.s.inboxMediaPrune.lastAt = time.Now().Add(-inboxMediaPruneCooldown - time.Second)
	sp.s.inboxMediaPrune.mu.Unlock()
	if w := get("k_c", ""); w.Code != http.StatusOK {
		t.Fatalf("third distinct image: %d", w.Code)
	}
	sp.s.inboxMediaPrune.wg.Wait()
	if got := pruneCalls.Load(); got != 2 {
		t.Fatalf("prune calls after cooldown = %d, want 2", got)
	}
}

func TestInboxPosterErrorsAreLoggedWithoutSecrets(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "c1", ID: "setup", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		switch req.Key {
		case "k_forbidden_secret":
			return nil, extproto.Errorf("media_forbidden", "no permission")
		case "k_gone_secret":
			return nil, extproto.Errorf("media_unavailable", "removed")
		case "k_not_image_secret":
			return extproto.Blob{Mime: "application/octet-stream", Data: base64.StdEncoding.EncodeToString([]byte("plain text not an image"))}, nil
		}
		return nil, extproto.Errorf("media_too_large", "too big")
	}, nil)
	hostPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	go srvPeer.Serve(t.Context())
	go hostPeer.Serve(t.Context())

	run := &extRun{h: h, man: man, peer: hostPeer, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = run
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	for _, tc := range []struct {
		key      string
		wantCode int
		wantLog  string
	}{
		{"k_forbidden_secret", http.StatusForbidden, "inbox media (image): forbidden"},
		{"k_gone_secret", http.StatusGone, "inbox media (image): unavailable"},
		{"k_not_image_secret", http.StatusUnsupportedMediaType, "inbox media (image): unsupported image mime"},
	} {
		sig := sp.s.inboxMediaSig(c.ID, "m1", tc.key, "image")
		q := url.Values{"id": {c.ID}, "message": {"m1"}, "key": {tc.key}, "kind": {"image"}, "name": {"private_clip.mp4"}, "sig": {sig}}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, httptest.NewRequest(http.MethodGet, "/api/inbox/media?"+q.Encode(), nil))
		if w.Code != tc.wantCode {
			t.Fatalf("key=%s status=%d, want %d", tc.key, w.Code, tc.wantCode)
		}
		logs := logBuf.String()
		if !strings.Contains(logs, tc.wantLog) {
			t.Fatalf("key=%s expected log containing %q, got %q", tc.key, tc.wantLog, logs)
		}
		if strings.Contains(logs, sig) || strings.Contains(logs, tc.key) || strings.Contains(logs, "private_clip") {
			t.Fatalf("key=%s leaked sensitive data in logs: %q", tc.key, logs)
		}
	}
}

func TestInboxMediaDefaultErrorLogsRedactURLKeysAndIDs(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fake", "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(man, incomingMsg{Chat: "998877", ID: "setup", At: time.Now(), Live: true, Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	const secretURL = "https://files.example.test/download/messages/42999/keys/img_v3_SECRETKEY?chat_id=998877"
	hubConn, sourceConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); sourceConn.Close() })
	srvPeer := extproto.NewPeer(sourceConn, sourceConn, "p", func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		_ = json.Unmarshal(params, &req)
		switch req.Key {
		case "k_400_raw":
			return nil, extproto.Errorf("internal", "HTTPError: 400 Client Error: Bad Request for url: %s", secretURL)
		case "k_conn_raw":
			return nil, extproto.Errorf("not_ready", "飞书附件下载失败：ConnectionError(%s)", secretURL)
		case "k_http_clean":
			return nil, extproto.Errorf("media_http_error", "飞书附件请求失败（HTTP 400）")
		}
		return nil, extproto.Errorf("media_unavailable", "removed %s", secretURL)
	}, nil)
	hostPeer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	go srvPeer.Serve(t.Context())
	go hostPeer.Serve(t.Context())

	run := &extRun{h: h, man: man, peer: hostPeer, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat["fake"] = man
	h.runs["fake"] = run
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		delete(h.runs, "fake")
		h.mu.Unlock()
	})

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	for _, tc := range []struct {
		key      string
		wantCode int
		wantLog  string
	}{
		{"k_400_raw", http.StatusBadGateway, "code=internal"},
		{"k_conn_raw", http.StatusBadGateway, "code=not_ready"},
		{"k_http_clean", http.StatusBadGateway, "code=media_http_error"},
		{"k_gone_raw", http.StatusGone, "inbox media (image): unavailable"},
	} {
		logBuf.Reset()
		sig := sp.s.inboxMediaSig(c.ID, "42999", tc.key, "image")
		q := url.Values{"id": {c.ID}, "message": {"42999"}, "key": {tc.key}, "kind": {"image"}, "name": {"secret.mp4"}, "sig": {sig}}
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, httptest.NewRequest(http.MethodGet, "/api/inbox/media?"+q.Encode(), nil))
		if w.Code != tc.wantCode {
			t.Fatalf("key=%s status=%d, want %d", tc.key, w.Code, tc.wantCode)
		}
		logs := logBuf.String()
		if !strings.Contains(logs, tc.wantLog) {
			t.Fatalf("key=%s expected log containing %q, got %q", tc.key, tc.wantLog, logs)
		}
		for _, secret := range []string{"img_v3_SECRETKEY", "42999", "998877", "download/messages", "chat_id", "https://", sig, tc.key} {
			if strings.Contains(logs, secret) {
				t.Fatalf("key=%s leaked %q in Hub log: %q", tc.key, secret, logs)
			}
		}
	}
}
