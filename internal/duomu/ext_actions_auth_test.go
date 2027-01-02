package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/web"
)

func TestMachineTokenCannotUseExtensionActionRoutes(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	code, _ := s.auths.newCode("machine")
	_, token, err := s.auths.redeem(code, "machine", "runner", "linux")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.extRoutes(mux)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/super/ext-actions", http.StatusForbidden},
		{"GET", "/api/ext-actions", http.StatusForbidden},
		{"POST", "/api/super/ext/missing/do", http.StatusForbidden},
		{"POST", "/api/ext/missing/do", http.StatusForbidden},
		{"POST", "/api/ext/missing/login", 401},
		{"POST", "/api/ext/settings", 401},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"action":"read"}`))
			r.Header.Set("Authorization", "Bearer "+token)
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, r)
			if res.Code != tc.want {
				t.Fatalf("status=%d, want %d: %s", res.Code, tc.want, res.Body)
			}
		})
	}
}

// A marketplace extension that runs on a node is installed from the hub's copy
// with that node's own token.
func TestMachineTokenFetchesMarketplacePackageFiles(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	s := sp.s
	s.web = web.FS
	s.auths = newAuth(sp.db, "master")
	code, _ := s.auths.newCode("machine")
	_, token, err := s.auths.redeem(code, "machine", "runner", "linux")
	if err != nil {
		t.Fatal(err)
	}
	s.currentExt().mu.Lock()
	s.currentExt().cat["tool"] = &ExtManifest{ID: "tool", Version: "1.0.0", Market: &ExtMarketRef{Files: map[string]string{"bin/run": "sum"}}}
	s.currentExt().mu.Unlock()
	dir := filepath.Join(marketPackagesDir(s.currentExt().home), "tool", "1.0.0", "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"run", "unlisted"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("program"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	s.extRoutes(mux)
	get := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, r)
		return res
	}
	const base = "/api/super/ext-pkg/tool/1.0.0/bin/"
	if res := get(base+"run", token); res.Code != http.StatusOK || res.Body.String() != "program" {
		t.Fatalf("status=%d body=%q", res.Code, res.Body)
	}
	if res := get(base+"unlisted", token); res.Code != http.StatusNotFound {
		t.Fatalf("unlisted file: status=%d, want 404", res.Code)
	}
	if res := get(base+"run", "wrong"); res.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status=%d, want 401", res.Code)
	}
}
