package duomu

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestNodeTunnelFencedResponse(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{503, `{"error":"standby","code":"ha_fenced"}`, errHubFenced},
		{503, `{"code":"router_node_unavailable"}`, nil},
		{503, "ha_fenced", nil},
		{503, "", nil},
		{502, `{"code":"ha_fenced"}`, nil},
		{401, `{"error":"unauthorized"}`, errRevoked},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			if _, err := w.Write([]byte(tc.body)); err != nil {
				t.Error(err)
			}
		}))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = openNodeTunnel(req, nodeWebSocketUpgrade)
		server.Close()
		if err == nil || errors.Is(err, errHubFenced) != (tc.want == errHubFenced) || errors.Is(err, errRevoked) != (tc.want == errRevoked) {
			t.Errorf("%d %s: got %v, want sentinel %v", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestNodeReconnectBackoff(t *testing.T) {
	failure := errors.New("connection failed")
	for _, tc := range []struct {
		name    string
		hubs    int
		pattern []error
		seconds []int
	}{
		{"alternating", 2, []error{failure, errHubFenced}, []int{1, 1, 2, 1, 4, 1, 8, 1, 16, 1, 32, 1, 32, 1}},
		{"two standbys", 3, []error{failure, errHubFenced, errHubFenced}, []int{1, 1, 1, 2, 1, 1, 4, 1, 1}},
		{"all fenced", 2, []error{errHubFenced}, []int{1, 1, 1, 2, 1, 4, 1, 8, 1, 16, 1, 32, 1, 32}},
		{"single fenced", 1, []error{errHubFenced}, []int{1, 2, 4, 8, 16, 32, 32}},
		{"ordinary failures", 2, []error{failure}, []int{1, 2, 4, 8, 16, 32, 32}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b nodeReconnectBackoff
			for i, seconds := range tc.seconds {
				if got := b.next(tc.pattern[i%len(tc.pattern)], tc.hubs); got != time.Duration(seconds)*time.Second {
					t.Fatalf("attempt %d: got %s, want %ds", i+1, got, seconds)
				}
			}
			b = nodeReconnectBackoff{}
			if got := b.next(failure, tc.hubs); got != time.Second {
				t.Fatalf("after reset: got %s, want 1s", got)
			}
		})
	}
}
