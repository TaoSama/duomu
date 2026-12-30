package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDualEnvPrecedenceAndExplicitEmptyOverride(t *testing.T) {
	t.Setenv("COLLIE_TEST_BRIDGE", "legacy-val")
	if err := os.Unsetenv("DUOMU_TEST_BRIDGE"); err != nil {
		t.Fatal(err)
	}
	if got := duomuEnv("TEST_BRIDGE"); got != "legacy-val" {
		t.Fatalf("fallback to COLLIE_*: got %q, want legacy-val", got)
	}

	t.Setenv("DUOMU_TEST_BRIDGE", "new-val")
	if got := duomuEnv("TEST_BRIDGE"); got != "new-val" {
		t.Fatalf("DUOMU_* precedence: got %q, want new-val", got)
	}

	// Explicit empty DUOMU_* must NOT leak inherited COLLIE_*.
	t.Setenv("DUOMU_TEST_BRIDGE", "")
	if got := duomuEnv("TEST_BRIDGE"); got != "" {
		t.Fatalf("explicit empty DUOMU_* leaked COLLIE_*: got %q, want empty", got)
	}
	if got := duomuEnvOr("TEST_BRIDGE", "def"); got != "def" {
		t.Fatalf("duomuEnvOr on explicit empty: got %q, want def", got)
	}
}

func TestDualHeadersReadWriteDelete(t *testing.T) {
	h := http.Header{}
	setDualHeader(h, "X-Duomu-Web", "abc123")
	if h.Get("X-Duomu-Web") != "abc123" || h.Get("X-Collie-Web") != "abc123" {
		t.Fatalf("setDualHeader did not populate both headers: %v", h)
	}

	// Prefer X-Duomu-* over X-Collie-*.
	h.Set("X-Collie-Web", "old")
	if got := getDualHeader(h, "X-Duomu-Web"); got != "abc123" {
		t.Fatalf("getDualHeader precedence: got %q, want abc123", got)
	}

	// Fallback to X-Collie-* when X-Duomu-* absent.
	h.Del("X-Duomu-Web")
	if got := getDualHeader(h, "X-Duomu-Web"); got != "old" {
		t.Fatalf("getDualHeader fallback: got %q, want old", got)
	}

	// Delete removes both.
	setDualHeader(h, "X-Duomu-Web", "abc123")
	delDualHeader(h, "X-Duomu-Web")
	if h.Get("X-Duomu-Web") != "" || h.Get("X-Collie-Web") != "" {
		t.Fatalf("delDualHeader left headers behind: %v", h)
	}
}

func TestAuthCookieDualReadAutoReissueAndDualLogout(t *testing.T) {
	dir := t.TempDir()
	s := &Server{
		home:  dir,
		token: "test-secret-token",
	}
	protected := s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Legacy collie_token authenticates and auto-reissues duomu_token.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/state", nil)
	req.AddCookie(&http.Cookie{Name: legacyCookieName, Value: s.token})
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy collie_token failed to authenticate: status %d", rec.Code)
	}
	var reissued *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			reissued = c
		}
	}
	if reissued == nil || reissued.Value != s.token {
		t.Fatalf("legacy collie_token did not auto-reissue %s cookie: %v", cookieName, rec.Result().Cookies())
	}

	// 2. New duomu_token authenticates without reissuing another cookie.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/state", nil)
	req2.AddCookie(&http.Cookie{Name: cookieName, Value: s.token})
	protected.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("duomu_token failed to authenticate: status %d", rec2.Code)
	}
	if len(rec2.Result().Cookies()) != 0 {
		t.Fatalf("duomu_token unexpectedly emitted Set-Cookie: %v", rec2.Result().Cookies())
	}

	// 3. Logout expires BOTH duomu_token and collie_token.
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/logout", nil)
	req3.Header.Set("Origin", "http://127.0.0.1")
	req3.AddCookie(&http.Cookie{Name: cookieName, Value: s.token})
	s.logout(rec3, req3)
	expired := map[string]bool{}
	for _, c := range rec3.Result().Cookies() {
		if c.MaxAge < 0 {
			expired[c.Name] = true
		}
	}
	if !expired[cookieName] || !expired[legacyCookieName] {
		t.Fatalf("logout must expire both %s and %s, got %v", cookieName, legacyCookieName, rec3.Result().Cookies())
	}
}

func TestScanLocalExtsSupportsDuomuAndLegacyManifests(t *testing.T) {
	home := t.TempDir()

	writeManifest := func(id, ver, fileName, title string) {
		dir := filepath.Join(home, "ext", id, "pkg", ver)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		m := map[string]any{
			"manifest_version": 1,
			"id":               id,
			"name":             title,
			"version":          ver,
			"description":      "test ext",
			"engines":          map[string]any{"collie_protocol": 1},
			"runtime":          map[string]any{"command": "bin/run"},
			"contributes": map[string]any{
				"connector": map[string]any{
					"id":           id,
					"capabilities": []string{"status", "receive", "send"},
				},
			},
		}
		b, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(dir, fileName), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// New manifest preferred when both exist in the same version dir.
	writeManifest("alpha", "1.0.0", legacyExtManifestFile, "Alpha Legacy")
	writeManifest("alpha", "1.0.0", extManifestFile, "Alpha Duomu")
	// Legacy-only extension still loads cleanly.
	writeManifest("beta", "1.0.0", legacyExtManifestFile, "Beta Legacy")

	found := scanLocalExts(home)
	byID := map[string]*ExtManifest{}
	for _, m := range found {
		byID[m.ID] = m
	}
	if byID["alpha"] == nil || byID["alpha"].Name != "Alpha Duomu" {
		t.Fatalf("alpha should prefer %s, got %#v", extManifestFile, byID["alpha"])
	}
	if byID["beta"] == nil || byID["beta"].Name != "Beta Legacy" {
		t.Fatalf("beta should fall back to %s, got %#v", legacyExtManifestFile, byID["beta"])
	}
}

func TestDownloadReleasePrefersDuomuAndFallsBackToCollie(t *testing.T) {
	tag := "v2026.1216.99"
	newScript := []byte("#!/bin/sh\necho duomu " + tag + "\n")
	legacyScript := []byte("#!/bin/sh\necho collie " + tag + "\n")
	shaHex := func(b []byte) string {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	primaryName := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	legacyName := "collie-" + runtime.GOOS + "-" + runtime.GOARCH

	for _, tc := range []struct {
		name      string
		checksums string
		wantAsset string
		body      []byte
	}{
		{
			name:      "prefers duomu asset when both exist",
			checksums: shaHex(newScript) + "  " + primaryName + "\n" + shaHex(legacyScript) + "  " + legacyName + "\n",
			wantAsset: primaryName,
			body:      newScript,
		},
		{
			name:      "falls back to legacy collie asset when duomu absent",
			checksums: shaHex(legacyScript) + "  " + legacyName + "\n",
			wantAsset: legacyName,
			body:      legacyScript,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
					_, _ = w.Write([]byte(tc.checksums))
				case strings.HasSuffix(r.URL.Path, "/"+tc.wantAsset):
					requested = tc.wantAsset
					_, _ = w.Write(tc.body)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			prevURL := releaseRepoURL
			releaseRepoURL = srv.URL
			defer func() { releaseRepoURL = prevURL }()

			t.Setenv("DUOMU_HOME", t.TempDir())
			exe := filepath.Join(t.TempDir(), "duomu")
			if err := downloadRelease(context.Background(), tag, exe); err != nil {
				t.Fatalf("downloadRelease: %v", err)
			}
			if requested != tc.wantAsset {
				t.Fatalf("downloaded %q, want %q", requested, tc.wantAsset)
			}
		})
	}
}
