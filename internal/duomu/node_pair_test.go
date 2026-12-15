package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
)

func TestPairNodeProxy(t *testing.T) {
	newEndpoint := func(token string, proxy bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/pair" || r.URL.IsAbs() != proxy {
				t.Errorf("unexpected pairing request at %s: %s %s", token, r.Method, r.URL)
			}
			if err := json.NewEncoder(w).Encode(nodeConfig{ID: "node-id", Token: token}); err != nil {
				t.Errorf("write pairing response: %v", err)
			}
		}))
	}
	hub := newEndpoint("direct", false)
	defer hub.Close()
	hubURL, err := url.Parse(hub.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newEndpoint("proxied", true)
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)

	oldProxy := hubProxy
	t.Cleanup(func() { hubProxy = oldProxy })
	// The standard proxy selector always bypasses loopback. Let NO_PROXY
	// control that choice so both routes can use local HTTP servers.
	hubProxy = func(r *http.Request) (*url.URL, error) {
		if r.URL.Hostname() == os.Getenv("NO_PROXY") {
			return nil, nil
		}
		return url.Parse(os.Getenv("HTTP_PROXY"))
	}

	for _, tc := range []struct{ name, noProxy, token string }{
		{"HTTP_PROXY", "", "proxied"},
		{"NO_PROXY", hubURL.Hostname(), "direct"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("COLLIE_HOME", t.TempDir())
			t.Setenv("NO_PROXY", tc.noProxy)
			cfg, err := pairNode(hub.URL, "pair-code", "test-node")
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Token != tc.token {
				t.Fatalf("pairing response token = %q, want %q", cfg.Token, tc.token)
			}
		})
	}
}
