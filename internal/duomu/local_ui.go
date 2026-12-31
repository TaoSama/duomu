package duomu

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// defaultLocalUI is where a node serves the hub's web UI on its own computer.
const defaultLocalUI = "127.0.0.1:17788"

const (
	localProxyErrorHeader  = "X-Duomu-Proxy-Error"
	localProxyUnsentHeader = "X-Duomu-Proxy-Unsent" // the hub was never reached
)

// Only the report endpoints need replayable bodies, and their JSON is capped
// at 1 MiB by the hub decoder. Leave other requests streaming.
func bufferLocalReport(r *http.Request) error {
	if r.Method != http.MethodPost || r.ContentLength <= 0 || r.ContentLength > 1<<20 {
		return nil
	}
	switch r.URL.Path {
	case "/api/super/report", reportV2Path, "/api/leader/report":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		r.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	return nil
}

// nodeUI is this node's local UI address, told to the hub when connecting.
var nodeUI string

const nodeUIFile = "node-ui"

func nodeUIPath() string { return filepath.Join(collieDir(), nodeUIFile) }

// workerProcessEnv already supplies <node>/worker-homes/<instance> to both
// shell and shared app-server workers. Only discover the live address there;
// credentials and the report outbox must stay scoped to the worker.
func isolatedNodeDir() string {
	id := workerInstanceIDFromCallerToken(duomuEnv("CALLER_TOKEN"))
	if id == "" {
		return ""
	}
	home := filepath.Clean(duomuEnv("HOME"))
	homes := filepath.Dir(home)
	if !filepath.IsAbs(home) || filepath.Base(home) != id || filepath.Base(homes) != "worker-homes" {
		return ""
	}
	return filepath.Dir(homes)
}

// cliNodeDir is where the node of this computer keeps what a command needs.
func cliNodeDir() string { return cmp.Or(isolatedNodeDir(), collieDir()) }

func publishNodeUI(hub, local string) {
	if local == "" {
		if err := os.Remove(nodeUIPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("remove node UI address: %v", err)
		}
		return
	}
	if err := os.WriteFile(nodeUIPath(), []byte(hub+"\n"+local), 0o600); err != nil {
		log.Printf("publish node UI address: %v", err)
	}
}

func localNodeProxy(hub string) string {
	b, err := os.ReadFile(filepath.Join(cliNodeDir(), nodeUIFile))
	target, local, found := strings.Cut(string(b), "\n")
	if err != nil || !found || target != hub {
		return ""
	}
	u, err := url.Parse(local)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || local != "http://127.0.0.1:"+u.Port() {
		return ""
	}
	return local
}

// localUIProxyOptions configures the dedicated HTTP transport used by local_ui.
// Production defaults detect silent/half-open HTTPS connections in ~15–20s via
// HTTP/2 PING (5s idle + 15s ping timeout), while giving slow/paused large file
// transfers and brief link stalls (e.g. 9s freeze or 15s server read pause)
// generous write and TCP user timeouts (60s) so healthy streams are never cut.
type localUIProxyOptions struct {
	dialTimeout       time.Duration
	keepAliveIdle     time.Duration
	keepAliveInterval time.Duration
	keepAliveCount    int
	tcpUserTimeout    time.Duration
	sendPingTimeout   time.Duration
	pingTimeout       time.Duration
	writeByteTimeout  time.Duration
	tlsConfig         *tls.Config
	dialContext       func(ctx context.Context, network, addr string) (net.Conn, error)
}

func defaultLocalUIProxyOptions() localUIProxyOptions {
	return localUIProxyOptions{
		dialTimeout:       10 * time.Second,
		keepAliveIdle:     15 * time.Second,
		keepAliveInterval: 5 * time.Second,
		keepAliveCount:    3,
		tcpUserTimeout:    60 * time.Second,
		sendPingTimeout:   5 * time.Second,
		pingTimeout:       15 * time.Second,
		writeByteTimeout:  60 * time.Second,
	}
}

type localUIProxyTransport struct {
	mu   sync.RWMutex
	base *http.Transport
}

func (t *localUIProxyTransport) current() *http.Transport {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.base
}

func newLocalUIProxyTransport(opts localUIProxyOptions) *localUIProxyTransport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = func(req *http.Request) (*url.URL, error) { return hubProxy(req) }
	if opts.dialContext != nil {
		base.DialContext = opts.dialContext
	} else {
		dialer := &net.Dialer{
			Timeout:   opts.dialTimeout,
			KeepAlive: -1,
			KeepAliveConfig: net.KeepAliveConfig{
				Enable:   true,
				Idle:     opts.keepAliveIdle,
				Interval: opts.keepAliveInterval,
				Count:    opts.keepAliveCount,
			},
			Control: setLocalUITCPTimeout(opts.tcpUserTimeout),
		}
		base.DialContext = dialer.DialContext
	}
	if opts.tlsConfig != nil {
		base.TLSClientConfig = opts.tlsConfig.Clone()
	}
	base.ForceAttemptHTTP2 = true
	base.TLSHandshakeTimeout = 10 * time.Second
	base.IdleConnTimeout = 60 * time.Second
	base.HTTP2 = &http.HTTP2Config{
		SendPingTimeout:  opts.sendPingTimeout,
		PingTimeout:      opts.pingTimeout,
		WriteByteTimeout: opts.writeByteTimeout,
	}
	return &localUIProxyTransport{base: base}
}

// resetConnections makes every later request dial anew. Closing idle connections
// is not enough: one that still carries a stream, such as the page's event
// stream, stays in the pool, and requests would hang on it until a ping fails.
func (t *localUIProxyTransport) resetConnections() {
	t.mu.Lock()
	old := t.base
	t.base = old.Clone()
	t.mu.Unlock()
	old.CloseIdleConnections()
}

func canRetryLocalUIRead(req *http.Request) bool {
	if req == nil || hasConnectionUpgrade(req.Header) {
		return false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return false
	}
	return req.Body == nil || req.Body == http.NoBody || req.ContentLength == 0
}

// errHubNotReached is on a request of which nothing was sent.
var errHubNotReached = errors.New("no connection to the hub")

func (t *localUIProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var reached, reused atomic.Bool
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			reached.Store(true)
			if info.Reused {
				reused.Store(true)
			}
		},
	}
	tracedReq := req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	base := t.current()
	resp, err := base.RoundTrip(tracedReq)
	if err == nil || req.Context().Err() != nil {
		return resp, err
	}
	// Evict any other stale idle connections left over from the same outage.
	base.CloseIdleConnections()
	if !reached.Load() {
		return nil, fmt.Errorf("%w: %w", errHubNotReached, err)
	}
	// Only retry safe read requests that failed on a reused pooled connection;
	// never double-dial when the hub itself is unreachable.
	if !reused.Load() || !canRetryLocalUIRead(req) {
		return nil, err
	}
	retryReq := req.Clone(req.Context())
	retryReq.Body = http.NoBody
	return t.current().RoundTrip(retryReq)
}

func (s *Server) setLocalUIReset(fn func()) {
	if s == nil {
		return
	}
	s.localUIResetMu.Lock()
	s.localUIReset = fn
	s.localUIResetMu.Unlock()
}

func (s *Server) resetLocalUIConns() {
	if s == nil {
		return
	}
	s.localUIResetMu.RLock()
	fn := s.localUIReset
	s.localUIResetMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// startLocalUI makes the hub's web UI available at http://127.0.0.1:<port> on
// this computer, and returns that address ("" if it isn't serving). Browsers
// treat 127.0.0.1 as a secure origin, so Chrome offers "Install Duomu" (a
// Dock app) and notifications work, which they don't on the hub's plain-HTTP
// LAN address. Each browser still signs in on its own; this only forwards.
//
// /direct/… is not forwarded: it is this node's own terminal routes, for a
// browser on this computer (see direct.go).
func startLocalUI(ctx context.Context, addr, hub string, srv *Server, api http.Handler) string {
	return startLocalUIWithOptions(ctx, addr, hub, srv, api, defaultLocalUIProxyOptions())
}

func startLocalUIWithOptions(ctx context.Context, addr, hub string, srv *Server, api http.Handler, opts localUIProxyOptions) string {
	if addr == "" || addr == "off" {
		return ""
	}
	target, err := url.Parse(hub)
	if err != nil || target.Host == "" {
		log.Printf("本机界面：hub 地址不对（%s）", sanitizeHubLogURL(hub))
		return ""
	}
	transport := newLocalUIProxyTransport(opts)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Del("X-Forwarded-For")
		},
		Transport:     transport,
		FlushInterval: -1, // event streams (SSE) pass through as they come
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(localProxyErrorHeader)
			resp.Header.Del(localProxyUnsentHeader)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set(localProxyErrorHeader, "1")
			if errors.Is(err, errHubNotReached) {
				w.Header().Set(localProxyUnsentHeader, "1")
			}
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte("连不上 hub（" + sanitizeHubLogURL(hub) + "）：" + sanitizeNodeErrForLog(err, "") + "\n"))
		},
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("本机界面没有启动（%s）：%v", addr, err)
		return ""
	}
	port := ln.Addr().(*net.TCPAddr).Port
	local := fmt.Sprintf("http://127.0.0.1:%d", port)
	log.Printf("本机界面：%s （转发到 %s；在 Chrome 里可以安装成 app）", local, sanitizeHubLogURL(hub))
	mux := http.NewServeMux()
	mux.Handle("/", proxy)
	mux.Handle("/direct/", srv.directHandler(hub, local, api))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, previewPrefix) {
			// The hub validates the unnormalized capability path.
			token, rel := splitPreviewPath(r.URL.EscapedPath())
			origin := parsePreviewOrigin("http://" + r.Host)
			if token != "" && isHTMLPath(rel) && origin != "" {
				reader := *proxy
				reader.ModifyResponse = func(resp *http.Response) error {
					if resp.StatusCode == http.StatusOK {
						rebaseLocalPreview(resp.Header, origin, previewPrefix+token+"/")
					}
					return nil
				}
				reader.ServeHTTP(w, r)
				return
			}
			proxy.ServeHTTP(w, r)
			return
		}
		if err := bufferLocalReport(r); err != nil {
			http.Error(w, "无法读取汇报内容", http.StatusBadRequest)
			return
		}
		mux.ServeHTTP(w, r)
	})
	hs := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	srv.setLocalUIReset(transport.resetConnections)
	go func() {
		<-ctx.Done()
		srv.setLocalUIReset(nil)
		transport.resetConnections()
		sc, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		hs.Shutdown(sc)
	}()
	go func() {
		if err := hs.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("本机界面停止：%v", err)
		}
	}()
	return local
}

// Only rebase Duomu's generated policy, leaving any other proxy policy
// in place. The hub still checks the lease against its own origin.
func rebaseLocalPreview(h http.Header, origin, scope string) {
	policies := h.Values("Content-Security-Policy")
	for i, csp := range policies {
		_, prefix, _ := strings.Cut(csp, "; base-uri ")
		upstream, ok := strings.CutSuffix(prefix, scope)
		if !ok || parsePreviewOrigin(upstream) == "" || csp != previewPolicy(prefix) {
			continue
		}
		policies[i] = previewPolicy(origin + scope)
		allows := h.Values("Connection-Allowlist")
		for j, allow := range allows {
			if allow == previewConnectionPolicy(prefix) {
				allows[j] = previewConnectionPolicy(origin + scope)
			}
		}
	}
}

// localApp: if the browser asking runs on a computer with a local UI (a node
// that connects from the same address, or the hub's own machine), where it is.
// A page on the LAN address can't look at 127.0.0.1 itself.
func (s *Server) localApp(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip == "" || net.ParseIP(ip).IsLoopback() {
		writeJSON(w, 200, map[string]any{})
		return
	}
	ms := s.herdr.Machines()
	for _, m := range ms {
		if !m.Local && m.Online && m.ui != "" && m.ip == ip {
			writeJSON(w, 200, map[string]any{"url": m.ui, "machine": m.Name})
			return
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil && s.port != 0 {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.String() == ip {
				writeJSON(w, 200, map[string]any{"url": fmt.Sprintf("http://127.0.0.1:%d", s.port), "machine": ms[0].Name})
				return
			}
		}
	}
	writeJSON(w, 200, map[string]any{})
}
