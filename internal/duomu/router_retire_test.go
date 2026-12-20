package duomu

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRetiredRouterCloseDoesNotHoldSchedulerLock(t *testing.T) {
	remote, _, dir := remoteRig(t)
	hub, old := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	hub.add("active", routerLabel, routerName, "claude", sp.routerDir())
	old.add("retired", routerLabel, routerName, "claude", dir)
	node := remote.s.herdr.remote["mac"]
	node.conn = &herdrConn{dial: old.dial}
	sp.s.herdr.attach(node)
	retired := &retiredRouter{Name: routerName, Cwd: dir}
	sp.st.retiredRouters = map[string]*retiredRouter{"mac": retired}
	list, answered, ok := sp.agentsListed(t.Context())
	if !ok || !answered["mac"] {
		t.Fatal("could not list the retired computer")
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var dials atomic.Int32
	node.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if dials.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return old.dial(ctx)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		<-done
	}()
	pending := map[string]*retiredRouter{"mac": retired}
	go func() {
		defer close(done)
		sp.closeRetiredRouters(ctx, pending, list, answered)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("workspace close did not start")
	}

	check := make(chan struct{})
	go func() {
		defer close(check)
		sp.Ingest("chat", mainThread, "you", "while remote close is pending", "", routerName, "")
		sp.closeRetiredRouters(ctx, pending, list, answered)
		if old.count("workspace.close") != 0 {
			t.Error("a second cleanup closed the same workspace")
		}
		if w := requestTestRouterSwitch(sp, "mac"); w.Code != http.StatusConflict {
			t.Errorf("switch back during cleanup returned %d: %s", w.Code, w.Body)
		}
		sp.mu.Lock()
		sp.st.Settings.RouterMachine = "mac"
		sp.mu.Unlock()
		sp.ensureRouter(ctx)
		if err := sp.RestartRouter(ctx); err == nil {
			t.Error("restart bypassed cleanup of the configured computer")
		}
		if err := sp.StartDream(ctx, "test"); err == nil {
			t.Error("dream bypassed cleanup of the configured computer")
		}
	}()
	select {
	case <-check:
	case <-time.After(time.Second):
		cancel()
		<-check
		t.Fatal("scheduler operations waited for the remote close")
	}
	close(release)
	<-done
	if old.count("workspace.close") != 1 || sp.st.retiredRouters["mac"] != nil || sp.closingRetiredRouters["mac"] != nil || sp.routerOn() != "" {
		t.Fatal("cleanup did not close and clear only the retired Router")
	}
}

func TestRetiredRouterPreservesUnconfirmedRetirement(t *testing.T) {
	remote, _, dir := remoteRig(t)
	hub, old := newFakeHerdr(t), newFakeHerdr(t)
	sp := newRouterTestSuper(t, hub)
	old.add("retired", routerLabel, routerName, "claude", dir)
	node := remote.s.herdr.remote["mac"]
	node.conn = &herdrConn{dial: old.dial}
	sp.s.herdr.attach(node)
	record := &retiredRouter{Name: routerName}
	sp.st.retiredRouters = map[string]*retiredRouter{"mac": record}
	list, answered, ok := sp.agentsListed(t.Context())
	if !ok || !answered["mac"] {
		t.Fatal("could not list the retired computer")
	}
	pending := map[string]*retiredRouter{"mac": record}
	transport := node.client.Transport
	node.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	sp.closeRetiredRouters(t.Context(), pending, list, answered)
	if old.count("workspace.close") != 0 || sp.st.retiredRouters["mac"] != record {
		t.Fatal("an empty directory response should keep the retirement pending")
	}

	node.client.Transport = transport
	replacement := *record
	sp.st.retiredRouters["mac"] = &replacement
	sp.closeRetiredRouters(t.Context(), pending, list, answered)
	if old.count("workspace.close") != 0 || sp.st.retiredRouters["mac"] != &replacement {
		t.Fatal("an agent list collected for the prior retirement was reused")
	}

	pending["mac"] = &replacement
	sp.routerSwitch = &routerSelection{Machine: "mac"}
	sp.closeRetiredRouters(t.Context(), pending, list, answered)
	if old.count("workspace.close") != 0 || sp.st.retiredRouters["mac"] != &replacement {
		t.Fatal("cleanup entered the pending switch's destination")
	}
	sp.routerSwitch = nil
	sp.closeRetiredRouters(t.Context(), pending, list, answered)
	if old.count("workspace.close") != 1 || sp.st.retiredRouters["mac"] != nil {
		t.Fatal("cleanup failed to discover the directory and close the retired Router")
	}
}
func TestRetiredRouterWaitsForDirectoryAndClosesWithoutSchedulerLock(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	dir := t.TempDir()
	name, kind := "old-router", "claude"
	pane := f.add("old", routerLabel, name, kind, dir)
	discovered := ""
	h, m := remoteNode(t, f, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeListsPath {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"dir": discovered})
	}), true)
	sp.s.herdr = h
	var unlocked bool
	m.conn.dial = func(ctx context.Context) (net.Conn, error) {
		unlocked = sp.mu.TryLock()
		if unlocked {
			sp.mu.Unlock()
		}
		return f.dial(ctx)
	}
	agents := []Agent{{Name: &name, Cwd: &dir, Agent: &kind, PaneID: pane + "@" + m.ID, WorkspaceID: "old@" + m.ID}}
	answered := map[string]bool{m.ID: true}
	pending := map[string]*retiredRouter{m.ID: {Name: name}}
	sp.st.retiredRouters = map[string]*retiredRouter{m.ID: pending[m.ID]}

	sp.closeRetiredRouters(t.Context(), pending, agents, answered)
	if _, ok := sp.st.retiredRouters[m.ID]; !ok || f.count("workspace.close") != 0 {
		t.Fatal("missing directory should leave the cleanup record and the workspace intact")
	}

	discovered = dir
	sp.closeRetiredRouters(t.Context(), pending, agents, answered)
	if _, ok := sp.st.retiredRouters[m.ID]; ok || f.count("workspace.close") != 1 || !unlocked {
		t.Fatalf("expected cleanup without the scheduler lock, unlocked=%v", unlocked)
	}
}
