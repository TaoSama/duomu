package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blackholeConn wraps a real net.Conn and, once blackholed, silently stalls
// reads (blocking until Close or deadline) and discards writes with no FIN/RST,
// simulating a half-open dead connection with zero response from the peer.
type blackholeConn struct {
	net.Conn
	blackholed atomic.Bool
	closed     chan struct{}
	closeOnce  sync.Once
	mu         sync.Mutex
	readDL     time.Time
}

func newBlackholeConn(c net.Conn) *blackholeConn {
	return &blackholeConn{Conn: c, closed: make(chan struct{})}
}

func (c *blackholeConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDL = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *blackholeConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDL = t
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *blackholeConn) Read(p []byte) (int, error) {
	if !c.blackholed.Load() {
		return c.Conn.Read(p)
	}
	c.mu.Lock()
	dl := c.readDL
	c.mu.Unlock()
	if !dl.IsZero() {
		wait := time.Until(dl)
		if wait <= 0 {
			return 0, context.DeadlineExceeded
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-c.closed:
			return 0, net.ErrClosed
		case <-timer.C:
			return 0, context.DeadlineExceeded
		}
	}
	<-c.closed
	return 0, net.ErrClosed
}

func (c *blackholeConn) Write(p []byte) (int, error) {
	if !c.blackholed.Load() {
		return c.Conn.Write(p)
	}
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
		// Pretend kernel accepted bytes into Send-Q; peer never sees/ACKs them.
		return len(p), nil
	}
}

func (c *blackholeConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type blackholeDialer struct {
	mu    sync.Mutex
	conns []*blackholeConn
}

func (d *blackholeDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	raw, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	bc := newBlackholeConn(raw)
	d.mu.Lock()
	d.conns = append(d.conns, bc)
	d.mu.Unlock()
	return bc, nil
}

func (d *blackholeDialer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.conns)
}

func (d *blackholeDialer) blackholeFirst() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.conns) > 0 {
		d.conns[0].blackholed.Store(true)
	}
}

func newTestH2Hub(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestLocalUIUsesDedicatedTransportAndProductionDefaults(t *testing.T) {
	opts := defaultLocalUIProxyOptions()
	if opts.sendPingTimeout != 5*time.Second || opts.pingTimeout != 5*time.Second {
		t.Fatalf("unexpected H2 ping defaults: send=%s ping=%s, want 5s/5s (~10s detect)", opts.sendPingTimeout, opts.pingTimeout)
	}
	if opts.writeByteTimeout != 10*time.Second {
		t.Fatalf("writeByteTimeout = %s, want 10s", opts.writeByteTimeout)
	}
	if opts.tcpUserTimeout != 10*time.Second {
		t.Fatalf("tcpUserTimeout = %s, want 10s", opts.tcpUserTimeout)
	}
	if opts.keepAliveIdle != 5*time.Second || opts.keepAliveInterval != 2*time.Second || opts.keepAliveCount != 3 {
		t.Fatalf("unexpected TCP keepalive defaults: %+v", opts)
	}
	tr := newLocalUIProxyTransport(opts)
	if tr.base == http.DefaultTransport {
		t.Fatal("local UI transport must not share http.DefaultTransport")
	}
	if tr.base.HTTP2 == nil || tr.base.HTTP2.SendPingTimeout != 5*time.Second || tr.base.HTTP2.PingTimeout != 5*time.Second {
		t.Fatalf("unexpected HTTP2 config on local UI transport: %+v", tr.base.HTTP2)
	}
}

func TestLocalUIResetConnectionsOnTunnelDisconnectAndReconnect(t *testing.T) {
	hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proto": r.Proto})
	}))
	bd := &blackholeDialer{}
	nodeSrv := &Server{node: true}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	opts := defaultLocalUIProxyOptions()
	opts.tlsConfig = hub.Client().Transport.(*http.Transport).TLSClientConfig
	opts.dialContext = bd.dial
	local := startLocalUIWithOptions(ctx, "127.0.0.1:0", hub.URL, nodeSrv, http.NotFoundHandler(), opts)
	if local == "" {
		t.Fatal("startLocalUIWithOptions failed to bind")
	}

	client := &http.Client{Timeout: 3 * time.Second}
	// Request 1 warms up connection #1 in the pool.
	resp, err := client.Get(local + "/api/ping")
	if err != nil {
		t.Fatalf("warmup request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("warmup status = %d, want 200", resp.StatusCode)
	}
	if got := bd.count(); got != 1 {
		t.Fatalf("dial count after warmup = %d, want 1", got)
	}

	// Blackhole connection #1, then trigger tunnel disconnect/reconnect pool reset.
	bd.blackholeFirst()
	nodeSrv.resetLocalUIConns()

	start := time.Now()
	resp2, err := client.Get(local + "/api/ping")
	if err != nil {
		t.Fatalf("post-reset request failed: %v", err)
	}
	resp2.Body.Close()
	elapsed := time.Since(start)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("post-reset status = %d, want 200", resp2.StatusCode)
	}
	if got := bd.count(); got < 2 {
		t.Fatalf("expected fresh connection after resetLocalUIConns, dials = %d", got)
	}
	if elapsed > time.Second {
		t.Fatalf("expected immediate recovery after pool reset, took %s", elapsed)
	}

	// Verify runNodeSessionAttempt wires tunnel connect and disconnect into resetLocalUIConns.
	tunnelHub := testTunnelHub(t)
	tunnelSrv := httptest.NewServer(http.HandlerFunc(tunnelHub.nodeConnect))
	defer tunnelSrv.Close()

	var resetCalls atomic.Int32
	wiredSrv := &Server{node: true}
	wiredSrv.setLocalUIReset(func() { resetCalls.Add(1) })
	tctx, tcancel := context.WithCancel(t.Context())
	defer tcancel()
	cfg := nodeConfig{Hub: tunnelSrv.URL, Token: tunnelTestToken}
	_ = runNodeSessionAttempt(tctx, cfg, tunnelSrv.URL, "test-node-host", t.TempDir(), "", "", wiredSrv, http.NotFoundHandler(), func() {
		tcancel()
	})
	if got := resetCalls.Load(); got < 2 {
		t.Fatalf("runNodeSessionAttempt resetLocalUIConns calls = %d, want >= 2 (connect + disconnect)", got)
	}
}

func TestLocalUIStaleH2ConnRecoversViaPingAndRetriesReadOnce(t *testing.T) {
	hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proto": r.Proto})
	}))

	// 1. Verify old behavior (no HTTP/2 ping on transport): hangs until caller timeout.
	oldDialer := &blackholeDialer{}
	oldBase := hub.Client().Transport.(*http.Transport).Clone()
	oldBase.DialContext = oldDialer.dial
	oldBase.ForceAttemptHTTP2 = true
	oldBase.HTTP2 = nil
	oldClient := &http.Client{Transport: oldBase, Timeout: 900 * time.Millisecond}
	resp, err := oldClient.Get(hub.URL + "/api/ping")
	if err != nil {
		t.Fatalf("old warmup failed: %v", err)
	}
	resp.Body.Close()
	oldDialer.blackholeFirst()
	if resp2, err := oldClient.Get(hub.URL + "/api/ping"); err == nil {
		resp2.Body.Close()
		t.Fatal("expected old transport without H2 ping to hang on blackholed conn")
	}

	// 2. Verify new local UI transport: detects dead H2 conn via ping, drops it,
	//    retries the GET once on a fresh conn, and returns 200 OK transparently.
	newDialer := &blackholeDialer{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := defaultLocalUIProxyOptions()
	opts.tlsConfig = hub.Client().Transport.(*http.Transport).TLSClientConfig
	opts.dialContext = newDialer.dial
	opts.sendPingTimeout = 150 * time.Millisecond
	opts.pingTimeout = 150 * time.Millisecond
	opts.writeByteTimeout = 500 * time.Millisecond

	local := startLocalUIWithOptions(ctx, "127.0.0.1:0", hub.URL, &Server{node: true}, http.NotFoundHandler(), opts)
	if local == "" {
		t.Fatal("startLocalUIWithOptions failed")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err = client.Get(local + "/api/ping")
	if err != nil {
		t.Fatalf("new warmup failed: %v", err)
	}
	resp.Body.Close()
	if newDialer.count() != 1 {
		t.Fatalf("dials = %d, want 1", newDialer.count())
	}

	// Blackhole connection #1 WITHOUT calling resetLocalUIConns.
	newDialer.blackholeFirst()
	start := time.Now()
	resp2, err := client.Get(local + "/api/ping")
	if err != nil {
		t.Fatalf("read over stale H2 conn failed: %v", err)
	}
	resp2.Body.Close()
	elapsed := time.Since(start)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("read recovery status = %d, want 200", resp2.StatusCode)
	}
	if newDialer.count() != 2 {
		t.Fatalf("expected 1 fresh redial (total 2), got %d", newDialer.count())
	}
	if elapsed > 2*time.Second {
		t.Fatalf("stale H2 read recovery took too long: %s", elapsed)
	}
}

func TestLocalUIWriteRequestNotRetriedOnStaleConn(t *testing.T) {
	for _, path := range []string{"/api/write-action", "/api/super/report"} {
		t.Run(path, func(t *testing.T) {
			var writeHits atomic.Int32
			bd := &blackholeDialer{}
			block := make(chan struct{})
			defer close(block)

			hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
					return
				}
				_, _ = io.ReadAll(r.Body)
				if writeHits.Add(1) == 1 {
					// Request already arrived on upstream; now blackhole conn #1 with no response.
					bd.blackholeFirst()
					<-block
					return
				}
				writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			}))

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opts := defaultLocalUIProxyOptions()
			opts.tlsConfig = hub.Client().Transport.(*http.Transport).TLSClientConfig
			opts.dialContext = bd.dial
			opts.sendPingTimeout = 150 * time.Millisecond
			opts.pingTimeout = 150 * time.Millisecond
			opts.writeByteTimeout = 500 * time.Millisecond

			local := startLocalUIWithOptions(ctx, "127.0.0.1:0", hub.URL, &Server{node: true}, http.NotFoundHandler(), opts)
			client := &http.Client{Timeout: 3 * time.Second}

			// Warm up H2 conn #1.
			resp, err := client.Get(local + "/api/ping")
			if err != nil {
				t.Fatalf("warmup failed: %v", err)
			}
			resp.Body.Close()

			// Send write request: must reach upstream exactly once and return 502 with proxy error header.
			body := `{"text":"once","request_id":"req-once-1"}`
			postResp, err := client.Post(local+path, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("POST failed at client transport: %v", err)
			}
			postBody, _ := io.ReadAll(postResp.Body)
			postResp.Body.Close()
			if postResp.StatusCode != http.StatusBadGateway {
				t.Fatalf("POST status = %d (%s), want 502", postResp.StatusCode, string(postBody))
			}
			if postResp.Header.Get(localProxyErrorHeader) != "1" {
				t.Fatalf("missing %s header on 502 response", localProxyErrorHeader)
			}
			if got := writeHits.Load(); got != 1 {
				t.Fatalf("write request arrived %d times, want 1 (must never auto-retry sent writes)", got)
			}

			// Following request immediately recovers on fresh connection #2.
			okResp, err := client.Get(local + "/api/ping")
			if err != nil {
				t.Fatalf("subsequent GET after write failure failed: %v", err)
			}
			okResp.Body.Close()
			if okResp.StatusCode != http.StatusOK {
				t.Fatalf("subsequent GET status = %d, want 200", okResp.StatusCode)
			}
		})
	}
}

func TestLocalUILongSSEAndSlowLargeFileTransfersSurvivePingAndPoolReset(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 16*1024) // 256 KiB
	wantSum := sha256.Sum256(payload)

	hub := newTestH2Hub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			for i := 1; i <= 4; i++ {
				fmt.Fprintf(w, "data: evt-%d\n\n", i)
				if fl != nil {
					fl.Flush()
				}
				if i < 4 {
					time.Sleep(250 * time.Millisecond) // longer than sendPingTimeout + pingTimeout
				}
			}
		case "/api/upload":
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			sum := sha256.Sum256(data)
			writeJSON(w, http.StatusOK, map[string]any{"size": len(data), "sha256": fmt.Sprintf("%x", sum)})
		case "/api/download":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			chunk := 32 * 1024
			for off := 0; off < len(payload); off += chunk {
				end := min(off+chunk, len(payload))
				if _, err := w.Write(payload[off:end]); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(70 * time.Millisecond) // >500ms total slow stream
			}
		default:
			http.NotFound(w, r)
		}
	}))

	nodeSrv := &Server{node: true}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := defaultLocalUIProxyOptions()
	opts.tlsConfig = hub.Client().Transport.(*http.Transport).TLSClientConfig
	// Aggressive ping/write thresholds so any false disconnect would trigger immediately.
	opts.sendPingTimeout = 100 * time.Millisecond
	opts.pingTimeout = 100 * time.Millisecond
	opts.writeByteTimeout = 250 * time.Millisecond

	local := startLocalUIWithOptions(ctx, "127.0.0.1:0", hub.URL, nodeSrv, http.NotFoundHandler(), opts)
	client := &http.Client{Timeout: 10 * time.Second}

	t.Run("long_lived_SSE_survives_silence_and_pool_reset", func(t *testing.T) {
		resp, err := client.Get(local + "/api/events")
		if err != nil {
			t.Fatalf("SSE request failed: %v", err)
		}
		defer resp.Body.Close()
		// Calling resetLocalUIConns mid-stream must NOT drop active SSE streams.
		go func() {
			time.Sleep(300 * time.Millisecond)
			nodeSrv.resetLocalUIConns()
		}()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("SSE read failed: %v", err)
		}
		for i := 1; i <= 4; i++ {
			if !strings.Contains(string(raw), fmt.Sprintf("data: evt-%d", i)) {
				t.Fatalf("SSE missing evt-%d in %q", i, string(raw))
			}
		}
	})

	t.Run("slow_large_upload_completes_intact", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() {
			chunk := 32 * 1024
			for off := 0; off < len(payload); off += chunk {
				end := min(off+chunk, len(payload))
				if _, err := pw.Write(payload[off:end]); err != nil {
					pw.CloseWithError(err)
					return
				}
				time.Sleep(70 * time.Millisecond)
			}
			pw.Close()
		}()
		resp, err := client.Post(local+"/api/upload", "application/octet-stream", pr)
		if err != nil {
			t.Fatalf("slow upload failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), fmt.Sprintf("%x", wantSum)) {
			t.Fatalf("slow upload status=%d body=%s, want sha256=%x", resp.StatusCode, string(body), wantSum)
		}
	})

	t.Run("slow_large_download_completes_intact", func(t *testing.T) {
		resp, err := client.Get(local + "/api/download")
		if err != nil {
			t.Fatalf("slow download failed: %v", err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("slow download read failed: %v", err)
		}
		if sha256.Sum256(data) != wantSum {
			t.Fatalf("slow download checksum mismatch: got %d bytes", len(data))
		}
	})
}
