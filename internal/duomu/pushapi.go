package duomu

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// The page's side of Web Push: the hub's public key to subscribe with, and
// this browser's subscription (sw.js shows what is pushed to it).

func (s *Server) pushRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	api("GET /api/push", s.pushStatus)
	api("POST /api/push/subscribe", s.pushSubscribe)
	api("POST /api/push/unsubscribe", s.pushUnsubscribe)
	api("POST /api/push/test", s.pushTest)
	s.apnsRoutes(mux)
}

// pushDevice is the paired browser a request comes from ("" for the master token).
func (s *Server) pushDevice(r *http.Request) string {
	if _, d := s.identity(r); d != nil {
		return d.ID
	}
	return ""
}

// pushStatus: the key to subscribe with, whether the hub has this browser's
// subscription (?endpoint=), and how the latest push to it went.
func (s *Server) pushStatus(w http.ResponseWriter, r *http.Request) {
	wp := s.currentSuper().push
	ep := r.URL.Query().Get("endpoint")
	sub := wp.get(ep)
	out := map[string]any{"key": wp.key.publicKey(), "subscribed": sub != nil && sub.Device == s.pushDevice(r)}
	if sub != nil {
		out["lang"] = sub.Lang
	}
	if last := wp.lastResult(ep); last != nil {
		out["last"] = last
	}
	writeJSON(w, 200, out)
}

// pushTestDelay gives you time to lock the phone or leave the app first.
var pushTestDelay = 5 * time.Second

type pushSubBody struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Lang string `json:"lang"`
}

// pushSubscribe keeps this browser's PushSubscription (its toJSON(), and the page's language).
func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	var body pushSubBody
	if !decode(w, r, &body) {
		return
	}
	u, err := url.Parse(body.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(body.Endpoint) > 1024 {
		writeJSON(w, 400, map[string]any{"error": "endpoint?"})
		return
	}
	if k, err := b64.DecodeString(body.Keys.P256dh); err != nil || len(k) != 65 {
		writeJSON(w, 400, map[string]any{"error": "keys.p256dh?"})
		return
	}
	if a, err := b64.DecodeString(body.Keys.Auth); err != nil || len(a) != 16 {
		writeJSON(w, 400, map[string]any{"error": "keys.auth?"})
		return
	}
	sub := pushSub{Endpoint: body.Endpoint, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth, Device: s.pushDevice(r), At: time.Now()}
	if validInboxLanguage(body.Lang) {
		sub.Lang = body.Lang
	}
	if err := s.currentSuper().push.add(sub); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pushUnsubscribe: notifications were turned off on this browser.
func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if !decode(w, r, &body) {
		return
	}
	s.currentSuper().push.remove(body.Endpoint)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pushTest pushes one notification to this browser, to see that they arrive.
func (s *Server) pushTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if !decode(w, r, &body) {
		return
	}
	wp := s.currentSuper().push
	sub := wp.get(body.Endpoint)
	if sub == nil {
		writeJSON(w, 404, map[string]any{"error": "hub 上没有这个浏览器的推送订阅，重新打开一次通知开关"})
		return
	}
	sup := s.currentSuper()
	sup.mu.Lock()
	subject := sup.pushSubjectLocked()
	sup.mu.Unlock()
	// Not tied to the request: a phone locked meanwhile may drop it.
	ctx, cancel := context.WithTimeout(context.Background(), pushTestDelay+pushTimeout)
	defer cancel()
	time.Sleep(pushTestDelay)
	n := pushNote{Title: pushTitle, Body: "推送通知可以用了：页面关掉也能收到需要你处理的事", Tag: "push-test", Hash: "#/prefs", Always: true}
	if err := wp.deliver(ctx, subject, *sub, n); err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error(), "gone": wp.get(body.Endpoint) == nil, "last": wp.lastResult(body.Endpoint)})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "last": wp.lastResult(body.Endpoint)})
}
