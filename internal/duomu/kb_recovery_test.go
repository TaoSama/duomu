package duomu

import (
	"context"
	"errors"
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
	source(cfg, http.StatusServiceUnavailable)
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
			source(cfg, http.StatusServiceUnavailable)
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

func TestKBRemoteWorkbenchBacksOffNonCanceledFailures(t *testing.T) {
	var attempts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, kbWorkbenchPage{})
	}))
	defer hub.Close()
	grant := "fixture"
	for _, tc := range []struct {
		name string
		ctx  func(context.Context) (context.Context, context.CancelFunc)
		want error
	}{
		{"bad gateway", context.WithCancel, errKBSourceReply},
		{"deadline", func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Now().Add(-time.Second))
		}, context.DeadlineExceeded},
		{"canceled", func(ctx context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx, cancel
		}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts.Store(0)
			sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL}}
			sources.grant.Store(&grant)
			consume := func(kbEvent) error { return nil }
			ctx, cancel := tc.ctx(t.Context())
			defer cancel()
			if err := sources.workbenchDocs(ctx, consume); !errors.Is(err, tc.want) {
				t.Fatalf("scan error = %v, want %v", err, tc.want)
			}
			if tc.want == context.Canceled {
				if sources.workbenchNext.Load() != 0 || sources.workbenchFails.Load() != 0 {
					t.Fatalf("canceled scan mutated backoff state: next=%d fails=%d", sources.workbenchNext.Load(), sources.workbenchFails.Load())
				}
				return
			}
			before := attempts.Load()
			if err := sources.workbenchDocs(t.Context(), consume); err != nil || attempts.Load() != before {
				t.Fatalf("scan during backoff = %v, requests = %d, want %d", err, attempts.Load(), before)
			}
		})
	}
}

func TestKBRemoteWorkbenchBackoffEscalatesAndResets(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var attempts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		writeJSON(w, http.StatusOK, kbWorkbenchPage{})
	}))
	defer hub.Close()

	grant := "fixture"
	sources := &kbRemoteSources{node: nodeConfig{Hub: hub.URL}}
	sources.grant.Store(&grant)
	consume := func(kbEvent) error { return nil }

	assertNextDelay := func(want time.Duration, before, after time.Time, step string) {
		t.Helper()
		got := time.Unix(0, sources.workbenchNext.Load())
		if got.Before(before.Add(want-50*time.Millisecond)) || got.After(after.Add(want+50*time.Millisecond)) {
			t.Fatalf("%s: backoff delay = %v, want %v", step, got.Sub(before), want)
		}
	}

	// Consecutive failures escalate 5s -> 15s -> 30s -> 60s and cap at 60s.
	for i, want := range []time.Duration{
		5 * time.Second,
		15 * time.Second,
		30 * time.Second,
		60 * time.Second,
		60 * time.Second,
	} {
		sources.workbenchNext.Store(0)
		before := time.Now()
		err := sources.workbenchDocs(t.Context(), consume)
		after := time.Now()
		if !errors.Is(err, errKBSourceReply) {
			t.Fatalf("failure %d err = %v, want %v", i+1, err, errKBSourceReply)
		}
		assertNextDelay(want, before, after, "failure step")

		// Calls while backed off do not hit the server or reset failure count.
		beforeAttempts := attempts.Load()
		if err := sources.workbenchDocs(t.Context(), consume); err != nil || attempts.Load() != beforeAttempts {
			t.Fatalf("failure %d during backoff = %v, attempts = %d, want %d", i+1, err, attempts.Load(), beforeAttempts)
		}
	}

	// Context cancellation neither enters backoff nor changes failure count.
	sources.workbenchNext.Store(0)
	beforeCancelFails := sources.workbenchFails.Load()
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sources.workbenchDocs(canceledCtx, consume); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
	if sources.workbenchNext.Load() != 0 || sources.workbenchFails.Load() != beforeCancelFails {
		t.Fatalf("canceled scan mutated backoff state: next=%d fails=%d want fails=%d",
			sources.workbenchNext.Load(), sources.workbenchFails.Load(), beforeCancelFails)
	}

	// A successful scan resets consecutive failures and schedules normal interval.
	fail.Store(false)
	beforeOK := time.Now()
	if err := sources.workbenchDocs(t.Context(), consume); err != nil {
		t.Fatalf("recovery scan err = %v", err)
	}
	afterOK := time.Now()
	assertNextDelay(kbRemoteWorkbenchInterval, beforeOK, afterOK, "recovery")
	if got := sources.workbenchFails.Load(); got != 0 {
		t.Fatalf("workbenchFails after recovery = %d, want 0", got)
	}

	// After recovery, the next failure restarts backoff at 5s.
	fail.Store(true)
	sources.workbenchNext.Store(0)
	beforeReset := time.Now()
	if err := sources.workbenchDocs(t.Context(), consume); !errors.Is(err, errKBSourceReply) {
		t.Fatalf("post-recovery failure err = %v, want %v", err, errKBSourceReply)
	}
	afterReset := time.Now()
	assertNextDelay(5*time.Second, beforeReset, afterReset, "post-recovery failure")
}
