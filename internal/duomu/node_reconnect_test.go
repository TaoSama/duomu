package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

func TestNodeReconnectStateShortDisconnectRetriesPrimaryOnce(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	kaErr := errors.New("keepalive timeout")

	var st nodeReconnectState
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("initial target = %q, want %q", got, primary)
	}

	// Connected for 25s (<1m) then hit keepalive timeout: stay on primary once.
	if delay := st.onDisconnect(hubs, primary, kaErr, true, 25*time.Second); delay != time.Second {
		t.Fatalf("first short disconnect delay = %s, want 1s", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after first short disconnect target = %q, want %q (must not touch standby)", got, primary)
	}

	// If it reconnects and drops again within <1m, same-hub retry budget (1) is
	// spent so it rotates to standby and preserves exponential backoff (2s).
	if delay := st.onDisconnect(hubs, primary, kaErr, true, 25*time.Second); delay != 2*time.Second {
		t.Fatalf("second short disconnect delay = %s, want 2s", delay)
	}
	if got := st.target(hubs, primary); got != standby {
		t.Fatalf("after exhausted same-hub retries target = %q, want %q", got, standby)
	}

	// Standby answers 503 ha_fenced -> rotates back to primary in 1s.
	if delay := st.onDisconnect(hubs, standby, errHubFenced, false, 100*time.Millisecond); delay != time.Second {
		t.Fatalf("standby fenced delay = %s, want 1s", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after standby fenced target = %q, want %q", got, primary)
	}

	// Once a stable (>1m) session occurs, backoff and same-hub retry budget reset.
	if delay := st.onDisconnect(hubs, primary, kaErr, true, 2*time.Minute); delay != time.Second {
		t.Fatalf("after stable session delay = %s, want 1s", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after stable session target = %q, want %q", got, primary)
	}
	// A subsequent short disconnect gets the 1 same-hub retry again.
	if delay := st.onDisconnect(hubs, primary, kaErr, true, 25*time.Second); delay != 2*time.Second {
		t.Fatalf("short disconnect after stable reset delay = %s, want 2s", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("target after reset short disconnect = %q, want %q", got, primary)
	}
}

func TestNodeReconnectStateFailoverWhenPrimaryDead(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	dialErr := errors.New("dial tcp: connection refused")

	t.Run("after short connected session primary dies", func(t *testing.T) {
		var st nodeReconnectState
		// Connected 25s then dropped: 1 quick same-hub retry.
		if delay := st.onDisconnect(hubs, primary, errors.New("EOF"), true, 25*time.Second); delay != time.Second {
			t.Fatalf("delay = %s, want 1s", delay)
		}
		if got := st.target(hubs, primary); got != primary {
			t.Fatalf("target = %q, want %q", got, primary)
		}
		// That 1 retry fails to connect -> immediately rotate to standby.
		if delay := st.onDisconnect(hubs, primary, dialErr, false, 200*time.Millisecond); delay != 2*time.Second {
			t.Fatalf("failed retry delay = %s, want 2s", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target after dead primary retry = %q, want %q", got, standby)
		}
	})

	t.Run("after stable session primary dies", func(t *testing.T) {
		var st nodeReconnectState
		if delay := st.onDisconnect(hubs, primary, errors.New("EOF"), true, 5*time.Minute); delay != time.Second {
			t.Fatalf("delay = %s, want 1s", delay)
		}
		if got := st.target(hubs, primary); got != primary {
			t.Fatalf("target = %q, want %q", got, primary)
		}
		// Single retry fails -> rotate to standby.
		if delay := st.onDisconnect(hubs, primary, dialErr, false, 200*time.Millisecond); delay != 2*time.Second {
			t.Fatalf("delay = %s, want 2s", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target = %q, want %q", got, standby)
		}
		// Standby connects stably; even if hubs list is not reordered, staying on standby works.
		if delay := st.onDisconnect(hubs, standby, errors.New("EOF"), true, 5*time.Minute); delay != time.Second {
			t.Fatalf("standby stable disconnect delay = %s, want 1s", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target after stable standby disconnect = %q, want %q", got, standby)
		}
		// If hubs list IS reordered to [standby, primary], still tracks standby accurately.
		reordered := []string{standby, primary}
		if delay := st.onDisconnect(reordered, standby, errors.New("EOF"), true, 5*time.Minute); delay != time.Second {
			t.Fatalf("reordered delay = %s, want 1s", delay)
		}
		if got := st.target(reordered, primary); got != standby {
			t.Fatalf("reordered target = %q, want %q", got, standby)
		}
	})
}

func TestNodeReconnectStateHubRestartBackoff(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	err502 := errors.New("hub answered 502 Bad Gateway")

	var st nodeReconnectState
	// Primary restarts after >1m uptime: 1st retry at 1s, then 502 -> standby fenced (1s) -> 4s -> 8s -> 16s -> 32s.
	type step struct {
		hub       string
		err       error
		connected bool
		dur       time.Duration
		wantDelay time.Duration
		wantNext  string
	}
	steps := []step{
		{primary, errors.New("EOF"), true, 10 * time.Minute, 1 * time.Second, primary},
		{primary, err502, false, 100 * time.Millisecond, 2 * time.Second, standby},
		{standby, errHubFenced, false, 50 * time.Millisecond, 1 * time.Second, primary},
		{primary, err502, false, 100 * time.Millisecond, 4 * time.Second, standby},
		{standby, errHubFenced, false, 50 * time.Millisecond, 1 * time.Second, primary},
		{primary, err502, false, 100 * time.Millisecond, 8 * time.Second, standby},
		{standby, errHubFenced, false, 50 * time.Millisecond, 1 * time.Second, primary},
		{primary, err502, false, 100 * time.Millisecond, 16 * time.Second, standby},
		{standby, errHubFenced, false, 50 * time.Millisecond, 1 * time.Second, primary},
		{primary, err502, false, 100 * time.Millisecond, 32 * time.Second, standby},
	}
	for i, tc := range steps {
		if got := st.target(hubs, primary); got != tc.hub {
			t.Fatalf("step %d: target = %q, want %q", i+1, got, tc.hub)
		}
		gotDelay := st.onDisconnect(hubs, tc.hub, tc.err, tc.connected, tc.dur)
		if gotDelay != tc.wantDelay {
			t.Fatalf("step %d: delay = %s, want %s", i+1, gotDelay, tc.wantDelay)
		}
		if next := st.target(hubs, primary); next != tc.wantNext {
			t.Fatalf("step %d: next = %q, want %q", i+1, next, tc.wantNext)
		}
	}
}

func TestNodeReconnectLogSanitizesURLAndToken(t *testing.T) {
	const secret = "tok-super-secret-12345"
	rawPrimary := "https://admin:pass123@hub.example.com:8443/base/?token=" + secret + "#frag"
	rawStandby := "https://standby.example.com?access_token=" + secret

	if got := sanitizeHubLogURL(rawPrimary); got != "https://hub.example.com:8443/base" {
		t.Fatalf("sanitizeHubLogURL = %q, want https://hub.example.com:8443/base", got)
	}
	if got := sanitizeHubLogURL("not a url://\x7f"); got != "(invalid hub url)" {
		t.Fatalf("sanitizeHubLogURL invalid = %q", got)
	}

	line1 := formatNodeReconnectLog(rawPrimary, rawPrimary, true, errors.New("keepalive timeout"), secret, 2*time.Second)
	if !strings.Contains(line1, "https://hub.example.com:8443/base") || !strings.Contains(line1, "连接断开") || strings.Contains(line1, secret) || strings.Contains(line1, "pass123") {
		t.Fatalf("unexpected same-hub disconnect log: %q", line1)
	}

	line2 := formatNodeReconnectLog(rawStandby, rawPrimary, false, fmt.Errorf("hub answered 503 ha_fenced (bearer %s)", secret), secret, time.Second)
	if !strings.Contains(line2, "https://standby.example.com") || !strings.Contains(line2, "https://hub.example.com:8443/base") || !strings.Contains(line2, "连接失败") || strings.Contains(line2, secret) || strings.Contains(line2, "pass123") {
		t.Fatalf("unexpected switch-hub failure log: %q", line2)
	}

	line3 := formatNodePausedDisconnectLog(rawPrimary, true, errors.New("EOF"), secret)
	if !strings.Contains(line3, "https://hub.example.com:8443/base") || strings.Contains(line3, secret) {
		t.Fatalf("unexpected paused disconnect log: %q", line3)
	}
}

func TestNodeReconnectLoopEndToEnd(t *testing.T) {
	t.Run("short disconnect reconnects to primary without touching standby", func(t *testing.T) {
		primaryHub := testTunnelHub(t)
		var primaryHits, standbyHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			primaryHub.nodeConnect(w, r)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"code": "ha_fenced", "error": "standby"})
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu       sync.Mutex
			logs     []string
			delays   []time.Duration
			connects atomic.Int32
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), onConnect)
				},
				onConnect: func() {
					n := connects.Add(1)
					if n == 1 {
						// Drop the first tunnel right after hub attaches it (<1m session).
						go func() {
							deadline := time.Now().Add(2 * time.Second)
							for time.Now().Before(deadline) {
								primaryHub.herdr.mu.Lock()
								m := primaryHub.herdr.remote["test-node"]
								primaryHub.herdr.mu.Unlock()
								if m != nil && m.close != nil {
									m.close()
									return
								}
								time.Sleep(5 * time.Millisecond)
							}
						}()
					} else if n == 2 {
						cancel()
					}
				},
				sleep: func(ctx context.Context, d time.Duration) bool {
					mu.Lock()
					delays = append(delays, d)
					mu.Unlock()
					return ctx.Err() == nil
				},
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("reconnect loop did not finish")
		}

		if got := connects.Load(); got != 2 {
			t.Fatalf("connects = %d, want 2", got)
		}
		if got := standbyHits.Load(); got != 0 {
			t.Fatalf("standbyHits = %d, want 0 (must retry primary first)", got)
		}
		if got := primaryHits.Load(); got != 2 {
			t.Fatalf("primaryHits = %d, want 2", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(delays) != 1 || delays[0] != time.Second {
			t.Fatalf("delays = %v, want [1s]", delays)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], primarySrv.URL) || strings.Contains(logs[0], tunnelTestToken) {
			t.Fatalf("disconnect log missing primary URL or leaked token: %v", logs)
		}
	})

	t.Run("dead primary fails over to standby after at most one retry", func(t *testing.T) {
		primaryHub := testTunnelHub(t)
		standbyHub := testTunnelHub(t)
		var primaryHits, standbyHits atomic.Int32

		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if primaryHits.Add(1) == 1 {
				primaryHub.nodeConnect(w, r)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			standbyHub.nodeConnect(w, r)
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu          sync.Mutex
			logs        []string
			connectedTo []string
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), func() {
						mu.Lock()
						connectedTo = append(connectedTo, hubURL)
						mu.Unlock()
						onConnect()
						if hubURL == primarySrv.URL {
							go func() {
								deadline := time.Now().Add(2 * time.Second)
								for time.Now().Before(deadline) {
									primaryHub.herdr.mu.Lock()
									m := primaryHub.herdr.remote["test-node"]
									primaryHub.herdr.mu.Unlock()
									if m != nil && m.close != nil {
										m.close()
										return
									}
									time.Sleep(5 * time.Millisecond)
								}
							}()
						} else {
							cancel()
						}
					})
				},
				sleep: func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("failover loop did not finish")
		}

		if got := primaryHits.Load(); got != 2 {
			t.Fatalf("primaryHits = %d, want 2 (initial connect + 1 retry)", got)
		}
		if got := standbyHits.Load(); got != 1 {
			t.Fatalf("standbyHits = %d, want 1", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(connectedTo) != 2 || connectedTo[0] != primarySrv.URL || connectedTo[1] != standbySrv.URL {
			t.Fatalf("connectedTo = %v, want [%s %s]", connectedTo, primarySrv.URL, standbySrv.URL)
		}
		if len(logs) < 2 || !strings.Contains(logs[1], primarySrv.URL) || !strings.Contains(logs[1], standbySrv.URL) {
			t.Fatalf("expected failover log to include both primary and standby URLs: %v", logs)
		}
	})

	t.Run("restarting primary preserves backoff and logs standby url on 503", func(t *testing.T) {
		var primaryHits, standbyHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"code": "ha_fenced", "error": "standby"})
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu     sync.Mutex
			delays []time.Duration
			logs   []string
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), onConnect)
				},
				sleep: func(ctx context.Context, d time.Duration) bool {
					mu.Lock()
					delays = append(delays, d)
					count := len(delays)
					mu.Unlock()
					if count >= 6 {
						cancel()
						return false
					}
					return ctx.Err() == nil
				},
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("backoff loop did not finish")
		}

		mu.Lock()
		defer mu.Unlock()
		want := []time.Duration{1 * time.Second, 1 * time.Second, 2 * time.Second, 1 * time.Second, 4 * time.Second, 1 * time.Second}
		if len(delays) != len(want) {
			t.Fatalf("delays = %v, want %v", delays, want)
		}
		for i := range want {
			if delays[i] != want[i] {
				t.Fatalf("delay[%d] = %s, want %s (all: %v)", i, delays[i], want[i], delays)
			}
		}
		sawStandbyFenced := false
		for _, line := range logs {
			if strings.Contains(line, tunnelTestToken) {
				t.Fatalf("log leaked token: %q", line)
			}
			if strings.Contains(line, standbySrv.URL) && strings.Contains(line, "503 ha_fenced") {
				sawStandbyFenced = true
			}
		}
		if !sawStandbyFenced {
			t.Fatalf("expected standby URL alongside 503 ha_fenced in logs, got %v", logs)
		}
	})
}
