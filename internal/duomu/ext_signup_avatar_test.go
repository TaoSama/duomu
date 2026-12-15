package duomu

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

func TestSignupAvatarLoginLifecycle(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	h.mu.Lock()
	m := h.cat["fake"]
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capSignupAvatar)
	h.mu.Unlock()
	startExt(t, h, "fake")
	s := h.s
	s.token, s.web = "fixture-hub", web.FS
	s.publicURLs = []string{"http://127.0.0.1:7788", "https://hub.example.com"}
	mux := http.NewServeMux()
	s.extRoutes(mux)
	var photo bytes.Buffer
	if err := png.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 512, 512))); err != nil {
		t.Fatal(err)
	}
	photo.WriteString("trailing-unsafe-bytes")

	call := func(method, path string, body []byte, authenticated bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		if authenticated {
			r.Header.Set("Authorization", "Bearer fixture-hub")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	const upload = "/api/ext/fake/login-avatar"
	if w := call(http.MethodPost, upload, photo.Bytes(), false); w.Code != 401 {
		t.Fatalf("upload without authorization: %d", w.Code)
	}
	validURLs := s.publicURLs
	s.publicURLs = []string{"https://localhost", "https://127.0.0.1:7788", "https://127.1", "https://[fd00::42]", "http://hub.example.com"}
	if w := call(http.MethodPost, upload, photo.Bytes(), true); w.Code != 400 || !strings.Contains(w.Body.String(), "公网 HTTPS") {
		t.Fatalf("missing public URL response: %d %s", w.Code, w.Body)
	}
	s.publicURLs = validURLs
	if w := call(http.MethodPost, upload, []byte("<svg/>"), true); w.Code != 400 {
		t.Fatalf("accepted a non-photo: %d", w.Code)
	}

	begin := func() (extproto.LoginStep, string) {
		t.Helper()
		w := call(http.MethodPost, upload, photo.Bytes(), true)
		var out struct {
			Step extproto.LoginStep
			QR   string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.QR == "" {
			t.Fatalf("upload failed: %d %s %v", w.Code, w.Body, err)
		}
		u, err := url.Parse(out.Step.URL)
		if err != nil || u.Host != "hub.example.com" || !strings.HasPrefix(u.Path, signupAvatarPath) {
			t.Fatalf("avatar URL was not passed to login: %q %v", out.Step.URL, err)
		}
		return out.Step, u.Path
	}
	step, path := begin()
	for i := 0; i < 2; i++ {
		w := call(http.MethodGet, path, nil, false)
		cfg, err := jpeg.DecodeConfig(w.Body)
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" || w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("Access-Control-Allow-Origin") != "*" || err != nil || cfg.Width != 512 || cfg.Height != 512 ||
			bytes.Contains(w.Body.Bytes(), []byte("trailing-unsafe-bytes")) {
			t.Fatalf("unexpected public image: status=%d config=%+v err=%v", w.Code, cfg, err)
		}
	}
	reqBody, err := json.Marshal(map[string]string{"step": step.Step})
	if err != nil {
		t.Fatal(err)
	}
	if w := call(http.MethodPost, "/api/ext/fake/login", reqBody, true); w.Code != 200 || !strings.Contains(w.Body.String(), "registration_complete") {
		t.Fatalf("registration completion not returned: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, path, nil, false); w.Code != 404 {
		t.Fatalf("registration-complete URL remains public: %d", w.Code)
	}

	_, superseded := begin()
	step, second := begin()
	if w := call(http.MethodGet, superseded, nil, false); w.Code != 404 {
		t.Fatalf("replaced avatar remains public: %d", w.Code)
	}
	if second == path || second == superseded {
		t.Fatal("a subsequent registration reused the image URL")
	}
	cancel := upload + "/" + step.Step
	if w := call(http.MethodDelete, cancel, nil, false); w.Code != 401 {
		t.Fatalf("unauthenticated cancellation accepted: %d", w.Code)
	}
	if w := call(http.MethodDelete, cancel, nil, true); w.Code != 200 {
		t.Fatalf("cancellation failed: %d", w.Code)
	}
	if w := call(http.MethodGet, second, nil, false); w.Code != 404 {
		t.Fatalf("cancelled avatar remains public: %d", w.Code)
	}
}

func TestSignupAvatarExpiresFromMemory(t *testing.T) {
	var store signupAvatarStore
	const token = "fixture"
	if !store.put(token, []byte("fixture"), 30*time.Millisecond) {
		t.Fatal("could not reserve an avatar")
	}
	waitFor(t, "expired avatar memory removed", func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.byToken) == 0
	})
	if len(store.get(token)) != 0 {
		t.Fatal("expired avatar is still readable")
	}
}
