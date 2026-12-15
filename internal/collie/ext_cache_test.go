package collie

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestExtensionViewRevalidatesAfterChangeAndRequiresAuth(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.s.token, sp.s.web = "fixture", fstest.MapFS{}
	mux := http.NewServeMux()
	sp.s.extRoutes(mux)
	get := func(path, tag string, signedIn bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if signedIn {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: "fixture"})
		}
		req.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	first := get("/api/ext", "", true)
	tag := first.Header().Get("ETag")
	vary := strings.Join(first.Header().Values("Vary"), ",")
	if first.Code != http.StatusOK || !strings.HasPrefix(tag, `W/"`) || first.Header().Get("Cache-Control") != privateRevalidate ||
		!strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Authorization") || !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("initial extension view: %d %v", first.Code, first.Header())
	}
	if w := get("/api/ext", tag, true); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("unchanged extension view: %d with %d bytes", w.Code, w.Body.Len())
	}
	h.mu.Lock()
	h.sets["fake"] = ExtSetting{ID: "fake", NoWrites: true}
	h.mu.Unlock()
	if w := get("/api/ext", tag, true); w.Code != http.StatusOK || w.Header().Get("ETag") == tag ||
		bytes.Equal(w.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("changed extension view: %d %v", w.Code, w.Header())
	}
	if w := get("/api/ext", tag, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized extension request: %d", w.Code)
	}
}

func TestColdAvatarFetchesCanRunTogether(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	const timeout = 3 * time.Second
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var once sync.Once
	var hits atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		started <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "image/png")
		if _, err := io.WriteString(w, "fixture image"); err != nil {
			t.Error(err)
		}
	}))
	defer cdn.Close()
	defer once.Do(func() { close(release) })
	client := avatarClient
	avatarClient = cdn.Client()
	manifest := fakeManifest(larkxID, "receive")
	manifest.Permissions.Network = []string{"127.0.0.1"}
	defer func() { avatarClient = client }()
	paths := make([]string, 0, 4)
	used := map[byte]bool{}
	for n := 0; len(paths) < cap(paths); n++ {
		url := fmt.Sprintf("%s/%d.png", cdn.URL, n)
		shard := avatarBucket(avatarKey(url))
		if !used[shard] {
			used[shard] = true
			paths = append(paths, url)
		}
	}
	results := make(chan error, len(paths)+1)
	for _, url := range append(paths, paths[0]) {
		go func() {
			_, err := avatarFile(manifest, url)
			results <- err
		}()
	}
	deadline := time.After(timeout)
	for range paths {
		select {
		case <-started:
		case <-deadline:
			t.Error("distinct cold avatars waited behind each other")
			once.Do(func() { close(release) })
		}
		if t.Failed() {
			break
		}
	}
	once.Do(func() { close(release) })
	for range len(paths) + 1 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if n := hits.Load(); n != int32(len(paths)) {
		t.Errorf("avatar requests = %d, want %d", n, len(paths))
	}
}

func TestExtensionImagesRevalidateWhileDownloadsStayPrivate(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	h.home = t.TempDir()
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "preview", ID: "m1", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	hubConn, sourceConn := net.Pipe()
	defer hubConn.Close()
	defer sourceConn.Close()
	var gone atomic.Bool
	peer := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	source := extproto.NewPeer(sourceConn, sourceConn, "extension", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxMedia {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "unexpected fixture call")
		}
		if gone.Load() {
			return nil, &extproto.Error{Code: "media_unavailable"}
		}
		return extproto.Blob{Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfixture"))}, nil
	}, nil)
	go peer.Serve(t.Context())
	go source.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	get := func(kind, etag string) *httptest.ResponseRecorder {
		query := url.Values{"id": {c.ID}, "message": {"m1"}, "key": {"fixture"}, "kind": {kind},
			"sig": {sp.s.inboxMediaSig(c.ID, "m1", "fixture", kind)}}
		req := httptest.NewRequest(http.MethodGet, "/api/inbox/media?"+query.Encode(), nil)
		req.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		sp.s.inboxMedia(w, req)
		return w
	}
	image := get("image", "")
	tag := image.Header().Get("ETag")
	if image.Code != http.StatusOK || tag == "" || image.Header().Get("Cache-Control") != privateRevalidate {
		t.Fatalf("first image: %d %v", image.Code, image.Header())
	}
	if w := get("image", tag); w.Code != http.StatusNotModified || w.Body.Len() > 0 {
		t.Fatalf("revalidated image: %d with %d bytes", w.Code, w.Body.Len())
	}
	if entries, err := os.ReadDir(filepath.Join(h.home, "inbox-media-cache")); err == nil && len(entries) > 0 {
		t.Fatalf("expected image requests not to populate disk media cache, got %d files", len(entries))
	}
	if w := get("file", tag); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("attachment: %d %v", w.Code, w.Header())
	}
	gone.Store(true)
	if w := get("image", tag); w.Code != http.StatusGone {
		t.Fatalf("removed image: %d", w.Code)
	}
}
