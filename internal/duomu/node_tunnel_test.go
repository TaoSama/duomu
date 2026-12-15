package duomu

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"
)

const tunnelTestToken = "test-node-token"

func testTunnelHub(t *testing.T) *Server {
	t.Helper()
	hash := hashToken(tunnelTestToken)
	return &Server{
		auths: &Auth{devices: map[string]*Device{hash: {ID: "test-node", Kind: "machine", LastSeen: time.Now()}}},
		herdr: newHerdr("", "hub", t.TempDir()),
	}
}

func TestNodeTunnelThroughWebSocketOnlyProxy(t *testing.T) {
	hub := testTunnelHub(t)
	server := httptest.NewServer(http.HandlerFunc(hub.nodeConnect))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
		if err != nil || len(key) != 16 || r.Header.Get("Sec-WebSocket-Version") != "13" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer gateway.Close()

	checkNodeTunnel(t, hub, gateway.URL)
}

func TestNodeTunnelFallbackToOldHub(t *testing.T) {
	hub := testTunnelHub(t)
	upgrades := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrade := r.Header.Get("Upgrade")
		upgrades <- upgrade
		// Reproduce the old hub's protocol check.
		if upgrade != "collie-node" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "upgrade required"})
			return
		}
		hub.nodeConnect(w, r)
	}))
	defer server.Close()

	checkNodeTunnel(t, hub, server.URL)
	if len(upgrades) != 2 {
		t.Fatalf("got %d upgrade requests, want 2", len(upgrades))
	}
	if first, second := <-upgrades, <-upgrades; first != "websocket" || second != "collie-node" {
		t.Fatalf("got upgrades %q, %q", first, second)
	}
}

func TestNodeTunnelDoesNotFallbackOnDenial(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantErr    error
	}{
		{"hub revoked", `{"error":"unauthorized"}`, http.StatusUnauthorized, errRevoked},
		{"proxy HTML", "<h1>Unauthorized</h1>", http.StatusUnauthorized, errors.New("hub answered 401 Unauthorized")},
		{"proxy JSON", `{"error":"sign in required"}`, http.StatusUnauthorized, errors.New("hub answered 401 Unauthorized")},
		{"forbidden", "", http.StatusForbidden, errors.New("hub answered 403 Forbidden")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upgrades := make(chan string, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upgrades <- r.Header.Get("Upgrade")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()

			err := nodeSession(t.Context(), nodeConfig{Hub: server.URL, Token: tunnelTestToken}, "node", t.TempDir(), "", "", http.NotFoundHandler())
			if err == nil || err.Error() != tc.wantErr.Error() || errors.Is(err, errRevoked) != (tc.wantErr == errRevoked) {
				t.Fatalf("nodeSession returned %v, want %v", err, tc.wantErr)
			}
			if len(upgrades) != 1 {
				t.Fatalf("got %d upgrade requests, want 1", len(upgrades))
			}
			if got := <-upgrades; got != "websocket" {
				t.Fatalf("got upgrade %q, want websocket", got)
			}
		})
	}
}

func TestNodeTunnelHandshakeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(testTunnelHub(t).nodeConnect))
	defer server.Close()
	for _, tc := range []struct{ upgrade, accept string }{
		{"collie-node", ""},
		{"websocket", "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="}, // RFC 6455 example
	} {
		t.Run(tc.upgrade, func(t *testing.T) {
			req, err := http.NewRequest("GET", server.URL+nodeConnectPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tunnelTestToken)
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", tc.upgrade)
			if tc.accept != "" {
				req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
				req.Header.Set("Sec-WebSocket-Version", "13")
			}
			client := &http.Client{Timeout: 5 * time.Second}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusSwitchingProtocols ||
				resp.Header.Get("Upgrade") != tc.upgrade || resp.Header.Get("Sec-WebSocket-Accept") != tc.accept {
				t.Fatalf("upgrade returned %s with headers %v", resp.Status, resp.Header)
			}
		})
	}
}

func checkNodeTunnel(t *testing.T, hub *Server, hubURL string) {
	t.Helper()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	watching := make(chan struct{}, 1)
	nodeAPI := http.NewServeMux()
	nodeAPI.HandleFunc("/api/watch", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		watching <- struct{}{}
	})
	nodeAPI.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, "node reached"); err != nil {
			t.Error(err)
		}
	})
	done := make(chan struct{})
	var sessionErr error
	go func() {
		defer close(done)
		sessionErr = nodeSession(ctx, nodeConfig{Hub: hubURL, Token: tunnelTestToken}, "node", home, "", "", nodeAPI)
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-watching:
	case <-done:
		t.Fatalf("node disconnected during upgrade: %v", sessionErr)
	case <-ctx.Done():
		t.Fatal("hub never reached the node API")
	}

	m, err := hub.herdr.machine("test-node")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://node/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != "node reached" {
		t.Fatalf("node probe returned %s, %q, %v", resp.Status, body, err)
	}
}
