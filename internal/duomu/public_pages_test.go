package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicPrivacyAndSupportPages(t *testing.T) {
	privacyBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "privacy", "index.html"))
	if err != nil {
		t.Fatalf("read docs/privacy/index.html: %v", err)
	}
	supportBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "support", "index.html"))
	if err != nil {
		t.Fatalf("read docs/support/index.html: %v", err)
	}
	prevP, prevS := publicPrivacyHTML, publicSupportHTML
	t.Cleanup(func() { SetPublicPages(prevP, prevS) })
	SetPublicPages(privacyBytes, supportBytes)

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.auths = newAuth(sp.db, "master")
	routes := sp.s.Routes()

	for _, tc := range []struct {
		path   string
		method string
		want   []string
	}{
		{"/privacy/", http.MethodGet, []string{"Duomu", "简体中文", "English", "Keychain", "APNs"}},
		{"/privacy/", http.MethodHead, nil},
		{"/privacy", http.MethodGet, []string{"Privacy Policy"}},
		{"/support/", http.MethodGet, []string{"Duomu", "简体中文", "English", "MIT License", "github.com/TaoSama/duomu/issues"}},
		{"/support/", http.MethodHead, nil},
		{"/support", http.MethodGet, []string{"Support"}},
	} {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200", tc.method, tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s %s Content-Type = %q", tc.method, tc.path, ct)
		}
		if tc.method == http.MethodHead {
			if rec.Body.Len() != 0 {
				t.Fatalf("HEAD %s returned non-empty body (%d bytes)", tc.path, rec.Body.Len())
			}
			continue
		}
		body := rec.Body.String()
		for _, needle := range tc.want {
			if !strings.Contains(body, needle) {
				t.Errorf("%s missing %q", tc.path, needle)
			}
		}
		if strings.Contains(body, "TODO") || strings.Contains(body, "PLACEHOLDER") {
			t.Errorf("%s contains unfinished placeholder", tc.path)
		}
	}
}
