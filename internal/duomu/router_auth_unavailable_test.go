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
