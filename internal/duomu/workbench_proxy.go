package duomu

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// A module whose 「由 hub 保管登录」 is on opens through the hub at
// https://<proxy host>.<wb domain>/ (-wb-domain), not at its own address. The hub
// keeps the cookies its site sets (workbench_jar.go) and sends them on, so a
// login made on one device holds on all of them.
//
// Each module gets a host of its own: it is a different origin from Duomu
// and from the other modules, so the site's scripts reach neither Duomu's
// API (whose cookie is for Duomu's host only) nor another module's login.
// The way in is a ticket: the Duomu page asks for one (POST /api/wb/enter),
// the frame opens /__collie/enter?t=… on the module's host, and the hub
// swaps the ticket for a session cookie of that host. The wb domain must be
// on the same site as Duomu (c.example.com and *.wb.example.com): the
// session cookie is SameSite=Lax, which an embedded frame of another site
// does not get.

const (
	wbProxyPrefixLen = 24 // Leave room for the module ID within a DNS label.
	wbEnterPath      = "/__collie/enter"
	wbSessCookie     = "collie_wb"
	wbTicketTTL      = time.Minute
	wbSessionTTL     = 12 * time.Hour
	wbUpstreamWait   = 30 * time.Second
)

type wbTicket struct {
	host, device, to, parent string
	expires                  time.Time
}

// wbSession is a device let in to one module. device is the hash of its
// token ("" for the master token): removing the device ends it.
type wbSession struct {
	host, device, parent string
	ctx                  context.Context
	cancel               context.CancelFunc
}

// wbGate holds the tickets and sessions, in memory: after a restart the page
// asks for a new ticket when it opens the module again.
type wbGate struct {
	mu       sync.Mutex
	tickets  map[string]wbTicket
	sessions map[string]wbSession
	upstream http.RoundTripper
}

func newWBGate() *wbGate {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = wbUpstreamWait
	return &wbGate{tickets: map[string]wbTicket{}, sessions: map[string]wbSession{}, upstream: t}
}

func (g *wbGate) newTicket(t wbTicket) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for k, v := range g.tickets {
		if now.After(v.expires) {
			delete(g.tickets, k)
		}
	}
	k := randomToken()
	t.expires = now.Add(wbTicketTTL)
	g.tickets[k] = t
	return k
}

// redeem consumes a ticket. Tabs on the same browser share a session.
func (g *wbGate) redeem(ticket, host, old string, stillIn func(string) bool) (string, wbTicket, time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.tickets[ticket]
	delete(g.tickets, ticket)
	now := time.Now()
	if !ok || now.After(t.expires) || t.host != host || !stillIn(t.device) {
		return "", wbTicket{}, time.Time{}
	}
	if o, ok := g.sessions[old]; ok && o.host == host && o.ctx.Err() == nil {
		if o.device == t.device {
			o.parent = t.parent
			g.sessions[old] = o
			expires, _ := o.ctx.Deadline()
			return old, t, expires
		}
		o.cancel()
		delete(g.sessions, old)
	}
	for k, v := range g.sessions {
		if v.ctx.Err() != nil {
			v.cancel()
			delete(g.sessions, k)
		}
	}
	k := randomToken()
	expires := now.Add(wbSessionTTL)
	ctx, cancel := context.WithDeadline(context.Background(), expires)
	g.sessions[k] = wbSession{host: t.host, device: t.device, parent: t.parent, ctx: ctx, cancel: cancel}
	return k, t, expires
}

func (g *wbGate) session(k, host string) (wbSession, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.sessions[k]
	if !ok || s.host != host || s.ctx.Err() != nil {
		return wbSession{}, false
	}
	return s, true
}

func (g *wbGate) revokeDevice(device string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, t := range g.tickets {
		if t.device == device {
			delete(g.tickets, k)
		}
	}
	for k, s := range g.sessions {
		if s.device == device {
			s.cancel()
			delete(g.sessions, k)
		}
	}
}

// wbProxyHost returns the proxy label for requests under the workbench domain.
func (s *Server) wbProxyHost(r *http.Request) (string, bool) {
	if s.wbDomain == "" {
		return "", false
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	label, ok := strings.CutSuffix(strings.ToLower(h), "."+s.wbDomain)
	return label, ok && label != "" && !strings.Contains(label, ".")
}

// wbProxyURL uses the scheme and port of the request to Duomu.
func (s *Server) wbProxyURL(r *http.Request, host string) string {
	port := ""
	if _, p, err := net.SplitHostPort(r.Host); err == nil {
		port = ":" + p
	}
	return s.requestScheme(r) + "://" + host + "." + s.wbDomain + port
}

func (s *Server) requestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if p := net.ParseIP(ip); p != nil && p.IsLoopback() {
		proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
		switch {
		case strings.EqualFold(strings.TrimSpace(proto), "https"):
			return "https"
		case strings.EqualFold(strings.TrimSpace(proto), "http"):
			return "http"
		}
	}
	for _, public := range s.publicURLs {
		u, err := url.Parse(strings.TrimSpace(public))
		if err == nil && strings.EqualFold(u.Host, r.Host) && (u.Scheme == "https" || u.Scheme == "http") {
			return u.Scheme
		}
	}
	return "http"
}

// wbEnter gives the page a ticket into a module kept by the hub.
func (s *Server) wbEnter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	if s.wbDomain == "" {
		writeJSON(w, 409, map[string]any{"error": "hub 没有设置工作台代理域名（-wb-domain）"})
		return
	}
	master, d := s.identity(r)
	device := ""
	if !master {
		if d == nil || d.Kind != "browser" {
			writeJSON(w, 403, map[string]any{"error": "只有已登录的浏览器能打开"})
			return
		}
		device = d.Hash
	}
	m, jar, err := s.currentSuper().wb.proxyModule(body.ID, "")
	if err != nil {
		fail(w, err)
		return
	}
	if jar == nil {
		writeJSON(w, 404, map[string]any{"error": "这个模块没有打开「由 hub 保管登录」"})
		return
	}
	u, err := url.Parse(m.URL)
	if err != nil {
		fail(w, err)
		return
	}
	parent := r.Header.Get("Origin")
	if parent == "" || parent == "null" {
		parent = s.requestScheme(r) + "://" + r.Host
	}
	t := s.wbGate.newTicket(wbTicket{host: jar.Host, device: device, to: u.RequestURI(), parent: parent})
	writeJSON(w, 200, map[string]any{"url": s.wbProxyURL(r, jar.Host) + wbEnterPath + "?t=" + t})
}

// wbStillIn: the device behind a session is still paired.
func (s *Server) wbStillIn(device string) bool {
	if device == "" || s.auths == nil {
		return device == ""
	}
	return s.auths.has(device)
}

func wbRefuse(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	w.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Duomu</title><p style="font:15px system-ui;margin:2em;color:#666">` + text + `</p>`))
}

// serveWBProxy answers every request to a module's host.
func (s *Server) serveWBProxy(w http.ResponseWriter, r *http.Request, host string) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !s.workbenchOn() {
		wbRefuse(w, 409, wbOffText)
		return
	}
	id := host
	if prefix, suffix, ok := strings.Cut(host, "-"); ok && len(prefix) == wbProxyPrefixLen {
		id = suffix
	}
	m, jar, err := s.currentSuper().wb.proxyModule(id, host)
	if err != nil {
		fail(w, err)
		return
	}
	if m.ID == "" {
		wbRefuse(w, 404, "没有这个模块，或它没有打开「由 hub 保管登录」。")
		return
	}
	if jar == nil {
		wbRefuse(w, 401, "登录已过期：回到 Duomu 的工作台重新打开这个模块。")
		return
	}
	secure := s.requestScheme(r) == "https"
	if r.URL.Path == wbEnterPath {
		old := ""
		if c, err := r.Cookie(wbSessCookie); err == nil {
			old = c.Value
		}
		k, t, expires := s.wbGate.redeem(r.URL.Query().Get("t"), host, old, s.wbStillIn)
		if k == "" {
			wbRefuse(w, 403, "链接已失效：回到 Duomu 的工作台重新打开这个模块。")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: wbSessCookie, Value: k, Path: "/", HttpOnly: true, Secure: secure,
			SameSite: http.SameSiteLaxMode, Expires: expires})
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, t.to, http.StatusSeeOther)
		return
	}
	c, err := r.Cookie(wbSessCookie)
	if err != nil {
		wbRefuse(w, 401, "请从 Duomu 的工作台打开这个模块。")
		return
	}
	sess, ok := s.wbGate.session(c.Value, host)
	if !ok || !s.wbStillIn(sess.device) {
		wbRefuse(w, 401, "登录已过期：回到 Duomu 的工作台重新打开这个模块。")
		return
	}
	self := s.wbProxyURL(r, host)
	// The jar signs whatever comes in with the session cookie, so only the
	// module's own pages may use it: not another module's scripts (same
	// site, so they get the cookie too), nor another site's form.
	if !cookieAllowed(r) || !wbOwnRequest(r, self) {
		wbRefuse(w, 403, "这个请求不是从模块自己的页面发出的。")
		return
	}
	up, err := url.Parse(m.URL)
	if err != nil {
		wbRefuse(w, 502, "模块的网址无效。")
		return
	}
	upOrigin := up.Scheme + "://" + up.Host
	rp := &httputil.ReverseProxy{
		Transport:     s.wbGate.upstream,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: up.Scheme, Host: up.Host})
			out := pr.Out.Header
			for _, h := range []string{"Forwarded", "X-Real-Ip"} {
				out.Del(h)
			}
			if o := out.Get("Origin"); o == self {
				out.Set("Origin", upOrigin)
			} else if o != "" {
				out.Del("Origin")
			}
			if ref := out.Get("Referer"); ref != "" {
				if rest, ok := strings.CutPrefix(ref, self); ok {
					out.Set("Referer", upOrigin+rest)
				} else {
					out.Del("Referer")
				}
			}
			s.wbRequestCookies(pr, jar, up.Scheme == "https")
		},
		ModifyResponse: func(resp *http.Response) error {
			s.wbResponseCookies(resp, m.ID, jar, r.URL.Path)
			h := resp.Header
			if loc := h.Get("Location"); loc != "" {
				if lu, err := url.Parse(loc); err == nil && lu.Host != "" && strings.EqualFold(lu.Host, up.Host) {
					lu.Scheme, lu.Host = "", ""
					h.Set("Location", self+lu.String())
				}
			}
			h.Del("X-Frame-Options")
			var keep []string
			for _, v := range h.Values("Content-Security-Policy") {
				if v = dropCSPDirective(v, "frame-ancestors"); v != "" {
					keep = append(keep, v)
				}
			}
			h["Content-Security-Policy"] = append(keep, "frame-ancestors "+sess.parent)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("workbench proxy %s: %v", m.ID, err)
			wbRefuse(w, 502, "打不开 "+up.Host+"。")
		},
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopSession := context.AfterFunc(sess.ctx, cancel)
	defer stopSession()
	stopJar := context.AfterFunc(jar.ctx, cancel)
	defer stopJar()
	rp.ServeHTTP(w, r.WithContext(ctx))
}

// wbOwnRequest: a request a page of the module made, or a navigation to it
// (the Duomu page opening the frame, a link). Browsers say where a request
// comes from in Sec-Fetch-Site; a WebSocket also carries its Origin.
func wbOwnRequest(r *http.Request, self string) bool {
	if r.Header.Get("Upgrade") != "" {
		if o := r.Header.Get("Origin"); o != "" && o != self {
			return false
		}
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	return r.Header.Get("Sec-Fetch-Mode") == "navigate"
}

// wbRequestCookies sends the jar's cookies, and the cookies the page's own
// scripts set, but never ours. A cookie scripts can read is the browser's
// when it has one: the page may have changed it since.
func (s *Server) wbRequestCookies(pr *httputil.ProxyRequest, j *wbJar, secure bool) {
	jar := s.currentSuper().wb.cookiesFor(j, pr.In.URL.Path, secure)
	have := map[string]bool{}
	var parts []string
	for _, c := range pr.In.Cookies() {
		if c.Name != wbSessCookie && c.Name != cookieName && c.Name != legacyCookieName {
			have[c.Name] = true
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	for _, c := range jar {
		if c.HTTPOnly || !have[c.Name] {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	pr.Out.Header.Del("Cookie")
	if len(parts) > 0 {
		pr.Out.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}

// wbResponseCookies keeps the site's cookies in the jar. Those its scripts
// may read (not HttpOnly) go on to the browser as well, for this host only.
func (s *Server) wbResponseCookies(resp *http.Response, id string, j *wbJar, reqPath string) {
	set := resp.Cookies()
	resp.Header.Del("Set-Cookie")
	if err := s.currentSuper().wb.storeCookies(id, j, reqPath, set); err != nil {
		log.Printf("workbench jar %s: %v", id, err)
	}
	for _, c := range set {
		if c.HttpOnly || c.Name == wbSessCookie {
			continue
		}
		c.Domain = ""
		if v := c.String(); v != "" {
			resp.Header.Add("Set-Cookie", v)
		}
	}
}

// dropCSPDirective removes one directive from a CSP header value.
func dropCSPDirective(csp, name string) string {
	var keep []string
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if f := strings.Fields(d); strings.EqualFold(f[0], name) {
			continue
		}
		keep = append(keep, d)
	}
	return strings.Join(keep, "; ")
}
