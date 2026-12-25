package duomu

import (
	"net/http"
	"net/http/httptest"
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
