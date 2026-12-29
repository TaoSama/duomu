package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// defaultLocalUI is where a node serves the hub's web UI on its own computer.
const defaultLocalUI = "127.0.0.1:17788"

const localProxyErrorHeader = "X-Duomu-Proxy-Error"

// Only the report endpoints need replayable bodies, and their JSON is capped
// at 1 MiB by the hub decoder. Leave other requests streaming.
func bufferLocalReport(r *http.Request) error {
	if r.Method != http.MethodPost || r.ContentLength <= 0 || r.ContentLength > 1<<20 {
		return nil
	}
	switch r.URL.Path {
	case "/api/super/report", "/api/super/report/v2", "/api/leader/report":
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

func nodeUIPath() string { return filepath.Join(collieDir(), "node-ui") }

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
	b, err := os.ReadFile(nodeUIPath())
	target, local, found := strings.Cut(string(b), "\n")
	if err != nil || !found || target != hub {
		return ""
	}
	u, err := url.Parse(local)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		return ""
	}
	return local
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
	if addr == "" || addr == "off" {
		return ""
	}
	target, err := url.Parse(hub)
	if err != nil || target.Host == "" {
		log.Printf("本机界面：hub 地址不对（%s）", sanitizeHubLogURL(hub))
		return ""
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Del("X-Forwarded-For")
		},
		FlushInterval: -1, // event streams (SSE) pass through as they come
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(localProxyErrorHeader)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set(localProxyErrorHeader, "1")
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
	go func() {
		<-ctx.Done()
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
