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

func TestRouterCallerNodeAvailability(t *testing.T) {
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
	h.detach(machine, nil)
	sp.mu.Lock()
	sp.revokeRouterCallerTokenByIDLocked(id)
	sp.mu.Unlock()
	check(path, token, 401)
}
