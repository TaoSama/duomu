package duomu

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The real upgraded connection, both node resource routes and the hub's
// authenticated routes run on loopback against a generated test archive.
func TestKBPlacementRealTunnelPreservesScopeAndOfflineState(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	event := kbEvent{Source: "ext:larkx", Ref: "tunnel-fixture", MsgID: "welcome",
		ChatKind: "dm", Mine: true, Text: "confidential fixture archive"}
	if err := sp.kb.ingest.enqueue(event); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	sp.kb.stop()
	host := sp.s
	host.herdr = newHerdr("", "hub", sp.dir)
	host.herdr.local.conn.dial = (&fakeHerdr{ws: map[string]string{}, panes: map[string]*fakePane{}}).dial
	host.auths = newAuth(sp.db, "test-tok")
	host.auths.devices[hashToken("selected-fixture")] = &Device{ID: "test-node", Name: "Test node", Kind: "machine"}
	host.auths.devices[hashToken("restricted-fixture")] = &Device{ID: "external", Kind: "machine"}
	placement, err := newKBPlacement(host, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	host.kbPlacement, host.kbResourceHop = placement, placement.serveResource
	hubRoutes := http.NewServeMux()
	host.kbRoutes(hubRoutes)
	hubRoutes.HandleFunc("GET "+nodeConnectPath, host.nodeConnect)
	placement.registerSources(hubRoutes)
	hub := httptest.NewServer(hubRoutes)
	defer hub.Close()

	nodeHome := t.TempDir()
	socket := filepath.Join(nodeHome, "test-herdr")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	cfg := nodeConfig{Hub: hub.URL, ID: "test-node", Token: "selected-fixture"}
	o := &kbOwnerRuntime{root: kbPairedRuntimeRoot(nodeHome, cfg), sources: &kbRemoteSources{node: cfg}}
	node := &Server{node: true, herdr: newHerdr(socket, "test-node", nodeHome), home: nodeHome, kbRuntimeNode: o}

	sessionCtx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- nodeSessionWithConnect(sessionCtx, cfg, "Test node", nodeHome, os.Args[0], socket, node.NodeRoutes(), nil)
	}()
	defer func() {
		stop()
		if done != nil {
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Error("isolated node tunnel did not stop")
			}
		}
		o.mu.Lock()
		if err := o.closeLocked(); err != nil {
			t.Error(err)
		}
		o.mu.Unlock()
		placement.local.mu.Lock()
		if err := placement.local.closeLocked(); err != nil {
			t.Error(err)
		}
		placement.local.mu.Unlock()
	}()
	waitForKBTest(t, func() bool {
		_, err := host.herdr.Client("test-node")
		return err == nil
	})
	if !host.herdr.SupportsKBModelRoute("test-node") {
		t.Fatal("node did not announce model channel reports")
	}
	stepKBPlacement(t, placement)
	if err := placement.requestMove(t.Context(), "test-node"); err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, placement)
	stepKBPlacement(t, placement)
	query := "/api/super/kb/search?q=confidential"
	master := callKBPlacement(hubRoutes, http.MethodGet, query, "test-tok", "")
	if master.Code != http.StatusOK || !strings.Contains(master.Body.String(), event.Text) {
		t.Fatalf("authorized search through real tunnel: %d %s", master.Code, master.Body)
	}
	external := callKBPlacement(hubRoutes, http.MethodGet, query, "restricted-fixture", "")
	if external.Code != http.StatusOK || !strings.Contains(external.Body.String(), `"results":[]`) {
		t.Fatalf("external search crossed the public boundary: %d %s", external.Code, external.Body)
	}

	stop()
	select {
	case <-done:
		done = nil
	case <-time.After(3 * time.Second):
		t.Fatal("node did not disconnect")
	}
	waitForKBTest(t, func() bool {
		_, err := host.herdr.Client("test-node")
		return err != nil
	})
	offline := callKBPlacement(hubRoutes, http.MethodGet, query, "test-tok", "")
	if offline.Code != http.StatusServiceUnavailable || !strings.Contains(offline.Body.String(), errKBOwnerOffline.Error()) {
		t.Fatalf("disconnected owner did not report its state: %d %s", offline.Code, offline.Body)
	}
}

func waitForKBTest(t *testing.T, ready func() bool) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-timer.C:
			t.Fatal("isolated knowledge-base fixture did not reach expected state")
		}
	}
}
