package collie

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIUsesNodeProxy(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/api/test" || r.Header.Get("Authorization") != "Bearer test-node" {
			t.Errorf("proxied hub request: %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		io.WriteString(w, "proxied")
	}))
	defer hub.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if r.URL.Path != "/prefix/api/test" || err != nil || string(body) != `{"text":"report"}` {
			t.Errorf("direct hub request: %s %q %v", r.URL.Path, body, err)
		}
		io.WriteString(w, "direct")
	}))
	defer direct.Close()

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	local := startLocalUI(ctx, "127.0.0.1:0", hub.URL+"/prefix", &Server{}, nil)
	if local == "" {
		t.Fatal("node UI did not start")
	}
	paired := direct.URL + "/prefix"
	cfg, err := json.Marshal(nodeConfig{Hub: paired, Token: "test-node"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeConfigPath(), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	publishNodeUI(paired, local)

	t.Run("proxy is used", func(t *testing.T) {
		if out, err := cliCall(http.MethodGet, "/api/test", nil); err != nil || string(out) != "proxied" {
			t.Fatalf("proxy request: %q %v", out, err)
		}
	})

	t.Run("stale address falls back without losing body", func(t *testing.T) {
		stale := httptest.NewServer(http.NotFoundHandler())
		stale.Close()
		publishNodeUI(paired, stale.URL)
		if out, err := cliCall(http.MethodPost, "/api/test", map[string]string{"text": "report"}); err != nil || string(out) != "direct" {
			t.Fatalf("fallback request: %q %v", out, err)
		}
	})
}

type failFirstTLSListener struct {
	net.Listener
	failed bool
}

func (l *failFirstTLSListener) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := conn.Close(); err != nil {
			return nil, err
		}
	}
	return l.Listener.Accept()
}

func TestCLIConnectRetriesOnlyBeforeRequest(t *testing.T) {
	for _, dropResponse := range []bool{false, true} {
		name := "retry TLS handshake"
		if dropResponse {
			name = "never retry an interrupted POST response"
		}
		t.Run(name, func(t *testing.T) {
			var received atomic.Int32
			hub := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				if body, err := io.ReadAll(r.Body); string(body) != "report" || err != nil {
					t.Errorf("request body: %q, %v", body, err)
				}
				if dropResponse {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			if !dropResponse {
				hub.Listener = &failFirstTLSListener{Listener: hub.Listener}
			}
			hub.StartTLS()
			defer hub.Close()
			old := http.DefaultTransport
			http.DefaultTransport = hub.Client().Transport
			defer func() { http.DefaultTransport = old }()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/api/test", strings.NewReader("report"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := cliConnect(req, hub.URL, "", nil)
			if (err != nil) != dropResponse {
				t.Fatalf("request error: %v", err)
			}
			if resp != nil {
				resp.Body.Close()
			}
			if received.Load() != 1 {
				t.Fatalf("received %d requests", received.Load())
			}
		})
	}
}
