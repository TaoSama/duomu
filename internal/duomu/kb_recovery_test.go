package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestKBPlacementRecoverySourcesFollowAcknowledgedLease(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	p, err := newKBPlacement(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	activation := make(chan kbOwnerActivation, 1)
	release := make(chan struct{})
	var reply atomic.Int32
	reply.Store(http.StatusOK)
	hub, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != kbOwnerPath+"activate" {
			writeJSON(w, http.StatusOK, struct{}{})
			return
		}
		var request kbOwnerActivation
		if !decode(w, r, &request) {
			return
		}
		switch reply.Load() {
		case http.StatusOK:
			activation <- request
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			writeJSON(w, http.StatusOK, kbOwnerView{Status: kbStatusStarting})
		case 0:
			panic(http.ErrAbortHandler)
		default:
			http.Error(w, "activation rejected", int(reply.Load()))
		}
	}), false)
	sp.s.herdr = hub
	const token = "fixture-node-token"
	sp.s.auths = newAuth(sp.db, "test-tok")
	sp.s.auths.devices[hashToken(token)] = &Device{ID: machine.ID, Kind: "machine"}
	p.record = kbPlacementRecord{Machine: machine.ID, Epoch: kbPlacementTestEpoch, Stage: kbPlacementReady}
	p.publish(kbStatusStarting, kbOwnerView{})
	sp.s.kbPlacement, sp.s.kbResourceHop = p, p.serveResource
	routes := http.NewServeMux()
	p.registerSources(routes)
	sp.s.kbRoutes(routes)
	source := func(cfg kbOwnerConfig, status int) {
		t.Helper()
		req := kbTokenRequest(http.MethodPost, kbSourcesPath+"workbench", token, "", "{}")
		req.Header.Set(kbEpochHeader, strconv.FormatUint(cfg.Epoch, 10))
		req.Header.Set(kbSourceGrantHeader, cfg.SourceGrant)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("source response = %d %s, want %d", rec.Code, rec.Body, status)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.refreshReady(ctx)
		done <- err
	}()
	var cfg kbOwnerConfig
	select {
	case request := <-activation:
		if !request.AsyncRefresh || request.Config.SourceGrant == "" {
			t.Fatalf("bad recovery activation: %+v", request)
		}
		cfg = request.Config
	case <-ctx.Done():
		t.Fatal("activation did not reach the node")
	}
	source(cfg, http.StatusNotFound)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if view := p.view.Load(); view.Status != kbStatusStarting || !view.hasSourceLease() {
		t.Fatalf("recovery view = %+v", view)
	}
	source(cfg, http.StatusOK)

	// Simulate the next healthy view, then lose a heartbeat while keep-alive
	// traffic and the node's resources are still available.
	p.publish(kbStatusOn, kbOwnerView{Status: kbStatusOn, leaseUntil: p.view.Load().LeaseUntil})
	before := p.view.Load()
	reply.Store(0)
	if _, err := p.refreshReady(ctx); err == nil || p.view.Load() != before {
		t.Fatalf("heartbeat should preserve the existing view: err=%v view=%+v", err, p.view.Load())
	}
	source(cfg, http.StatusOK)
	if rec := callKBPlacement(routes, http.MethodGet, "/api/kb/entries", "test-tok", ""); rec.Code != http.StatusOK {
		t.Fatalf("healthy resource during heartbeat failure: %d %s", rec.Code, rec.Body)
	}

	for _, failure := range []string{"expired", "node rejection", "disconnected"} {
		t.Run(failure, func(t *testing.T) {
			want := "offline"
			view := *before
			switch failure {
			case "expired":
				view.LeaseUntil = time.Now().Add(-time.Second)
			case "node rejection":
				reply.Store(http.StatusConflict)
				want = kbStatusError
			case "disconnected":
				hub.detach(machine.ID, machine)
			}
			p.view.Store(&view)
			if _, err := p.refreshReady(ctx); err == nil || p.view.Load().Status != want {
				t.Fatalf("%s: err=%v view=%+v, want %s", failure, err, p.view.Load(), want)
			}
			source(cfg, http.StatusNotFound)
		})
	}
}

func TestKBRemoteWorkbenchRetriesWithoutReplayingPages(t *testing.T) {
	var attempts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ After string }
		if !decode(w, r, &input) {
			return
		}
		switch attempt := attempts.Add(1); attempt {
		case 1:
			if input.After != "" {
				t.Errorf("initial cursor = %q", input.After)
			}
			writeJSON(w, http.StatusOK, kbWorkbenchPage{Events: []kbEvent{{MsgID: "first"}}, Next: "first"})
		case 3:
			if input.After != "first" {
				t.Errorf("retried cursor = %q", input.After)
			}
			writeJSON(w, http.StatusOK, kbWorkbenchPage{Events: []kbEvent{{MsgID: "second"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()
	sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL}}
	grant := "fixture"
	sources.grant.Store(&grant)
	var seen []string
	consume := func(event kbEvent) error {
		seen = append(seen, event.MsgID)
		return nil
	}
	if err := sources.workbenchDocs(t.Context(), consume); err != nil || !slices.Equal(seen, []string{"first", "second"}) || attempts.Load() != 3 {
		t.Fatalf("scan after transient 404 = %v, attempts = %d, events = %v", err, attempts.Load(), seen)
	}

	sources.workbenchNext.Store(0)
	if err := sources.workbenchDocs(t.Context(), consume); err != errKBSourceNotFound || attempts.Load() != 5 {
		t.Fatalf("scan after persistent 404 = %v, attempts = %d", err, attempts.Load())
	}
	if err := sources.workbenchDocs(t.Context(), consume); err != nil || attempts.Load() != 5 {
		t.Fatalf("scan during backoff = %v, attempts = %d", err, attempts.Load())
	}
}
