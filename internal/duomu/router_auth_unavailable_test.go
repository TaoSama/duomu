package duomu

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newRemoteRouterCaller(t *testing.T) (*Super, *fakeHerdr, string, string) {
	t.Helper()
	const machine, workspace = "node-a", "w123"
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.rsync.machine, sp.rsync.dir = machine, t.TempDir()
	f := newFakeHerdr(t)
	pane := f.add(workspace, "Router", routerName, "claude", sp.routerCwd(machine))
	sp.mu.Lock()
	id, token, err := sp.issueRouterCallerTokenWithIDLocked(machine)
	if err == nil {
		err = sp.commitRouterCallerLaunchLocked(&routerLaunch{Machine: machine}, id, join(pane, machine), join(workspace, machine))
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return sp, f, id, token
}

func TestRouterCallerSupersededLiveProbe(t *testing.T) {
	sp, f, _, token := newRemoteRouterCaller(t)
	addOnlineRemoteMachine(sp.s.herdr, sp.rsync.machine, sp.rsync.dir, f.dial)
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	check := func(want int, interleave func()) {
		t.Helper()
		// The list already contains the matching pane, but recordRouterLive
		// has not received it yet. Run the competing write at this boundary.
		f.mu.Lock()
		f.afterList = interleave
		f.mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want || (want == 503 && !strings.Contains(w.Body.String(), "router_node_unavailable")) {
			t.Fatalf("want %d, got %d %s", want, w.Code, w.Body.String())
		}
	}
	check(http.StatusServiceUnavailable, func() {
		// refreshRouterView failed after the auth read started.
		sp.mu.Lock()
		sp.lastRouterLive, sp.routerLiveKnown = nil, false
		sp.routerLiveSampleAt = time.Now()
		sp.mu.Unlock()
	})
	id := sp.routerCacheIdentity()
	pane := sp.routerCallerTokens[0].Pane
	check(http.StatusUnauthorized, func() {
		sp.recordRouterLive(id, nil, map[string]bool{id.machine: true}, map[string]time.Time{id.machine: time.Now()})
	})
	check(http.StatusUnauthorized, func() {
		sp.s.herdr.recordClose(id.machine, "pane.close", pane)
	})
	check(http.StatusOK, nil)
}

func TestRouterCallerNodeAvailability(t *testing.T) {
	sp, f, _, token := newRemoteRouterCaller(t)
	machine := sp.rsync.machine
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	const path = "/api/super/triggers"
	check := func(path, credential string, want int) {
		t.Helper()
		_, err := cliDoTo(server.URL, credential, http.MethodGet, path, nil, 0, "", 10*time.Second, nil)
		if want == http.StatusOK && err == nil {
			return
		}
		var e *cliHTTPError
		if !errors.As(err, &e) || e.Status != want {
			t.Fatalf("%s: want %d, got %#v", path, want, err)
		}
		if want == 503 && (e.Code != "router_node_unavailable" || !strings.Contains(e.Error(), "稍后重试")) {
			t.Fatalf("transient CLI error: %+v", *e)
		}
		if want == 401 && e.Message != "unauthorized" {
			t.Fatalf("unexpected rejection: %+v", *e)
		}
	}
	check(path, token, 503)
	check("/api/super/search", token, 503)
	check(path, token+"x", 401)
	check(path, "rct.unknown.secret", 401)
	sp.mu.Lock()
	sp.routerCallerTokens[0].Active = false
	sp.mu.Unlock()
	check(path, token, 401)
	sp.mu.Lock()
	sp.routerCallerTokens[0].Active = true
	sp.mu.Unlock()
	h := sp.s.herdr
	addOnlineRemoteMachine(h, machine, sp.rsync.dir, func(context.Context) (net.Conn, error) {
		return nil, context.DeadlineExceeded
	})
	check(path, token, 503)
	addOnlineRemoteMachine(h, machine, sp.rsync.dir, f.dial)
	check(path, token, 200)
	h.detach(machine, nil)
	check(path, token, 503)
	addOnlineRemoteMachine(h, machine, sp.rsync.dir, newFakeHerdr(t).dial)
	check(path, token, 401)
	changed := newFakeHerdr(t)
	changed.add("w456", "Router", routerName, "claude", sp.routerCwd(machine))
	addOnlineRemoteMachine(h, machine, sp.rsync.dir, changed.dial)
	check(path, token, 401)
}

func TestRouterCallerRevokedWhileOffline(t *testing.T) {
	sp, _, id, token := newRemoteRouterCaller(t)
	req := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if got := sp.s.authorizeRequest(req); got != http.StatusServiceUnavailable {
		t.Fatalf("before revocation: got %d, want 503", got)
	}
	sp.mu.Lock()
	sp.revokeRouterCallerTokenByIDLocked(id)
	sp.mu.Unlock()
	if got := sp.s.authorizeRequest(req); got != http.StatusUnauthorized {
		t.Fatalf("after revocation: got %d, want 401", got)
	}
}

func TestRouterCallerRestartReadiness(t *testing.T) {
	sp, f, _, token := newRemoteRouterCaller(t)
	machine, dir := sp.rsync.machine, sp.rsync.dir
	sp.startedAt = sp.now()
	sp.rsync.dir = ""
	rec := &sp.routerCallerTokens[0]
	rec.Session = "original"
	addOnlineRemoteMachine(sp.s.herdr, machine, dir, f.dial)
	check := func(tok string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		if got := sp.s.authorizeRequest(req); got != want {
			t.Errorf("got %d, want %d", got, want)
		}
	}
	check(token+"x", 401)
	rec.Active, rec.GraceUntil = false, sp.now().Add(-time.Second)
	check(token, 401)
	rec.Active = true
	check(token, 503)
	sp.startedAt = sp.now().Add(-awayGrace)
	check(token, 401)
	sp.startedAt = sp.now()
	sp.rsync.dir = t.TempDir()
	check(token, 401)
	sp.rsync.dir = dir
	check(token, 503)
	sp.startedAt = sp.now().Add(-awayGrace)
	check(token, 401)
	sp.startedAt = sp.now()
	f.mu.Lock()
	for _, pane := range f.panes {
		pane.session = rec.Session
	}
	f.mu.Unlock()
	check(token, 0)
	check(token+"x", 401)
}

func TestRouterCallerRestartDifferentSession(t *testing.T) {
	sp, f, _, token := newRemoteRouterCaller(t)
	sp.startedAt = sp.now()
	sp.routerCallerTokens[0].Session = "original"
	for _, pane := range f.panes {
		pane.session = "replacement"
	}
	addOnlineRemoteMachine(sp.s.herdr, sp.rsync.machine, sp.rsync.dir, f.dial)
	dir := sp.rsync.dir
	for _, cwd := range []string{"", dir} {
		sp.rsync.dir = cwd
		req := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if got := sp.s.authorizeRequest(req); got != http.StatusUnauthorized {
			t.Fatalf("different session: got %d, want 401", got)
		}
	}
}

func TestRouterCallerRestartAbsent(t *testing.T) {
	sp, _, _, token := newRemoteRouterCaller(t)
	sp.startedAt = sp.now()
	addOnlineRemoteMachine(sp.s.herdr, sp.rsync.machine, sp.rsync.dir, newFakeHerdr(t).dial)
	sp.rsync.dir = ""
	req := httptest.NewRequest(http.MethodGet, "/api/super/triggers", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if got := sp.s.authorizeRequest(req); got != http.StatusUnauthorized {
		t.Fatalf("empty list: got %d, want 401", got)
	}
}

func TestCLIRouterAuthRetry(t *testing.T) {
	for _, tc := range []struct {
		code              string
		attempts, handled int
	}{
		{"router_node_unavailable", 2, 1},
		{"other", 1, 0},
		{"persistent", 2, 0},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var attempts, handled int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				if attempts == 1 || tc.code == "persistent" {
					if tc.code == "other" {
						writeJSON(w, 503, map[string]string{"code": "other", "error": "busy"})
					} else {
						writeRouterAuthUnavailable(w)
					}
					return
				}
				if err := r.ParseForm(); err != nil || r.Form.Get("text") != "once" {
					t.Errorf("retry body: %v, %v", r.Form, err)
				}
				handled++
			}))
			_, err := cliDoTo(server.URL, "rct.test.secret", http.MethodPost, "/api/super/reply",
				strings.NewReader("text=once"), -1, "application/x-www-form-urlencoded", 5*time.Second, nil)
			server.Close()
			if attempts != tc.attempts || handled != tc.handled || (err == nil) != (handled == 1) {
				t.Fatalf("attempts=%d handled=%d err=%v", attempts, handled, err)
			}
		})
	}
}
