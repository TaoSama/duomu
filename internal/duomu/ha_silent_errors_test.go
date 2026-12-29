package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// SE29-05: Failback Step 3 arbiter acquire failure must transition failover
// state out of "switching" (to "uncertain") so subsequent failback retries are
// not permanently deadlocked with errHASwitchBusy.
func TestHAFailoverFailbackStep3ArbiterFailureClearsSwitching(t *testing.T) {
	const peerTok = "se29-05-failback-arbiter"
	var failAcquire atomic.Bool
	arbHandler := NewHALeaseArbiterHandler(peerTok, nil, t.TempDir())
	arbTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failAcquire.Load() && r.URL.Path == "/acquire" {
			http.Error(w, "arbiter unavailable", http.StatusServiceUnavailable)
			return
		}
		arbHandler.ServeHTTP(w, r)
	}))
	defer arbTS.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  arbTS.URL,
	})
	primary.ha.nowFn = nil
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary acquire initial lease: %v", err)
	}

	standby := newTestHAHub(t, "standby-a", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbTS.URL,
	})
	standby.ha.nowFn = nil

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-a",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add warm standby = %d (%v)", code, res)
	}
	if _, err := primary.ha.TriggerFailover(context.Background(), "drill"); err != nil {
		t.Fatalf("drill failover: %v", err)
	}

	// Inject arbiter outage during failback Step 3 lease re-acquisition.
	failAcquire.Store(true)
	st, err := primary.ha.TriggerFailover(context.Background(), "failback")
	if err == nil {
		t.Fatal("expected failback Step 3 error while arbiter /acquire returns 503")
	}
	if st.Failover.State != "uncertain" {
		t.Fatalf("returned failover state = %q, want uncertain", st.Failover.State)
	}
	if st.Failover.Error == "" {
		t.Fatal("expected returned failover.Error to record Step 3 failure")
	}
	if cur := primary.ha.Status().Failover.State; cur != "uncertain" {
		t.Fatalf("stored failover state = %q, want uncertain (stuck in switching would deadlock retries)", cur)
	}

	// Once arbiter recovers, retrying failback must succeed instead of returning errHASwitchBusy.
	failAcquire.Store(false)
	st2, err := primary.ha.TriggerFailover(context.Background(), "failback")
	if err != nil {
		t.Fatalf("failback retry after arbiter recovery failed: %v", err)
	}
	if st2.Failover.State != "idle" {
		t.Fatalf("failback retry failover state = %q, want idle", st2.Failover.State)
	}
	if got := primary.ha.Role(); got != "primary" {
		t.Fatalf("primary role after failback retry = %q, want primary", got)
	}
}

// SE29-05: Drill/promote Step 2 rollback arbiter failure must clear "switching"
// to "uncertain" AND wrap the real rollback arbiter error (aerr) instead of
// swallowing it behind the earlier snapshot push error.
func TestHAFailoverDrillRollbackArbiterFailureClearsSwitchingAndPreservesAerr(t *testing.T) {
	const peerTok = "se29-05-rollback-arbiter"
	var failAcquire atomic.Bool
	arbHandler := NewHALeaseArbiterHandler(peerTok, nil, t.TempDir())
	arbTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failAcquire.Load() && r.URL.Path == "/acquire" {
			http.Error(w, "arbiter unavailable during rollback", http.StatusServiceUnavailable)
			return
		}
		arbHandler.ServeHTTP(w, r)
	}))
	defer arbTS.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  arbTS.URL,
	})
	primary.ha.nowFn = nil
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary acquire initial lease: %v", err)
	}

	standby := newTestHAHub(t, "standby-b", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbTS.URL,
	})
	standby.ha.nowFn = nil

	sbURL, err := url.Parse(standby.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	sbRP := httputil.NewSingleHostReverseProxy(sbURL)
	var failPush atomic.Bool
	sbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPush.Load() && r.URL.Path == "/api/ha/sync/push" {
			http.Error(w, "simulated push transport failure", http.StatusBadGateway)
			return
		}
		sbRP.ServeHTTP(w, r)
	}))
	defer sbProxy.Close()

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-b",
		"url":    sbProxy.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add warm standby = %d (%v)", code, res)
	}

	// Make Step 2 push fail while standby /api/ha/health stays healthy (triggering rollback),
	// and fail arbiter /acquire during that rollback.
	failPush.Store(true)
	failAcquire.Store(true)
	st, err := primary.ha.TriggerFailover(context.Background(), "drill")
	if err == nil {
		t.Fatal("expected drill rollback error when arbiter /acquire fails")
	}
	if !errors.Is(err, errHAUncertainState) {
		t.Fatalf("drill rollback error = %v, want errors.Is(_, errHAUncertainState)", err)
	}
	if !errors.Is(err, errHALeaseUnavailable) {
		t.Fatalf("drill rollback error = %v, want wrapped arbiter error errHALeaseUnavailable (not swallowed aerr)", err)
	}
	if st.Failover.State != "uncertain" {
		t.Fatalf("returned failover state = %q, want uncertain", st.Failover.State)
	}
	if cur := primary.ha.Status().Failover.State; cur != "uncertain" {
		t.Fatalf("stored failover state = %q, want uncertain", cur)
	}
}

// SE29-05 (R1 P1): Concurrent interleaving — when failover A rolls back to "idle"
// and unlocks m.mu, and failover B starts "switching" before A returns, A's defer
// MUST check failoverOpSeq so it never overwrites B's "switching" to "uncertain"
// (which would allow a third concurrent failover C to re-enter).
func TestHAFailoverConcurrentRollbackDoesNotClobberNextSwitching(t *testing.T) {
	const peerTok = "se29-05-concurrent-opseq"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-c", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	sbURL, err := url.Parse(standby.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	sbRP := httputil.NewSingleHostReverseProxy(sbURL)
	var pushCalls atomic.Int32
	bPushReached := make(chan struct{})
	releaseBPush := make(chan struct{})
	sbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ha/sync/push" {
			n := pushCalls.Add(1)
			// Call 1: initial add warm standby push (succeeds).
			// Call 2: failover A Step 2 push (fails -> triggers rollback to idle).
			// Call 3: failover B Step 2 push (blocks until A has exited and C is tested).
			switch n {
			case 2:
				http.Error(w, "simulated A push failure", http.StatusBadGateway)
				return
			case 3:
				close(bPushReached)
				<-releaseBPush
			}
		}
		sbRP.ServeHTTP(w, r)
	}))
	defer sbProxy.Close()

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-c",
		"url":    sbProxy.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add warm standby = %d (%v)", code, res)
	}

	bDone := make(chan error, 1)
	bStarted := make(chan struct{})

	// Wrap haRuntimeFactory synchronously invoked by A's startActiveRuntime() right
	// AFTER A sets m.failover.State = "idle" & unlocks m.mu, and BEFORE A's defer runs.
	origFactory := primary.srv.haRuntimeFactory
	var interleaveOnce atomic.Bool
	primary.srv.haRuntimeMu.Lock()
	primary.srv.haRuntimeFactory = func() (context.CancelFunc, <-chan struct{}) {
		cancel, done := origFactory()
		if interleaveOnce.CompareAndSwap(false, true) {
			go func() {
				close(bStarted)
				_, bErr := primary.ha.TriggerFailover(context.Background(), "drill")
				bDone <- bErr
			}()
			<-bStarted
			// Wait until B has acquired m.mu and transitioned m.failover.State to "switching"
			// (B will then block in stopActiveRuntime on haRuntimeMu until we return).
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if primary.ha.Status().Failover.State == "switching" {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
		return cancel, done
	}
	primary.srv.haRuntimeMu.Unlock()

	// Run failover A: fails Step 2 push, rolls back to primary, starts B during
	// startActiveRuntime(), then returns and runs A's defer while B is "switching".
	_, aErr := primary.ha.TriggerFailover(context.Background(), "drill")
	if aErr == nil {
		t.Fatal("expected failover A to fail at Step 2 snapshot push")
	}

	// Wait for B to reach its Step 2 push gate (confirming B is actively mid-switch).
	select {
	case <-bPushReached:
	case <-time.After(5 * time.Second):
		close(releaseBPush)
		t.Fatal("timed out waiting for failover B to reach Step 2 push")
	}

	// Verify A's defer did NOT overwrite B's "switching" state to "uncertain".
	if got := primary.ha.Status().Failover.State; got != "switching" {
		close(releaseBPush)
		t.Fatalf("failover B state after A returned = %q, want switching (A's defer clobbered B)", got)
	}

	// Verify a third concurrent failover C cannot re-enter while B is switching.
	if _, cErr := primary.ha.TriggerFailover(context.Background(), "drill"); !errors.Is(cErr, errHASwitchBusy) {
		close(releaseBPush)
		t.Fatalf("concurrent failover C error = %v, want errHASwitchBusy", cErr)
	}

	// Release B and verify it completes cleanly.
	close(releaseBPush)
	select {
	case bErr := <-bDone:
		if bErr != nil {
			t.Fatalf("failover B failed: %v", bErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for failover B to finish")
	}
	if got := primary.ha.Status().Failover.State; got != "standby" {
		t.Fatalf("failover B final state = %q, want standby", got)
	}
}

// SE29-06: When a node fails over from the primary Hub to a warm standby Hub,
// kbRemoteSources must post source requests to the currently connected active
// Hub rather than the stale primary URL from startup config.
func TestKBRemoteSourcesUsesActiveHubOnStandbyReconnect(t *testing.T) {
	var primaryHits, standbyHits atomic.Int32
	const nodeToken = "node-tok-se29-06"
	const grant = "grant-se29-06"

	newMockHub := func(hits *atomic.Int32) (*httptest.Server, *Server) {
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("openDB: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		srv := &Server{
			herdr: newHerdr("", "hub", dir),
			auths: newAuth(db, "master-tok"),
		}
		srv.auths.devices[hashToken(nodeToken)] = &Device{ID: "node-1", Name: "node-1", Kind: "machine"}
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+nodeConnectPath, srv.nodeConnect)
		mux.HandleFunc("POST "+kbSourcesPath+"{action}", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeJSON(w, http.StatusOK, map[string]any{"events": []any{}})
		})
		ts := httptest.NewServer(mux)
		t.Cleanup(ts.Close)
		return ts, srv
	}

	primaryTS, _ := newMockHub(&primaryHits)
	standbyTS, standbySrv := newMockHub(&standbyHits)

	nodeHome := t.TempDir()
	sock := filepath.Join(nodeHome, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	startupCfg := nodeConfig{Hub: primaryTS.URL, ID: "node-1", Token: nodeToken}
	sources := &kbRemoteSources{node: startupCfg}
	g := grant
	sources.grant.Store(&g)
	sources.epoch.Store(1)

	// Before switching, activeHub is unset and falls back to startup primary Hub.
	var page kbWorkbenchPage
	if err := sources.post(context.Background(), "workbench", map[string]string{"after": ""}, &page); err != nil {
		t.Fatalf("initial post to primary: %v", err)
	}
	if primaryHits.Load() != 1 || standbyHits.Load() != 0 {
		t.Fatalf("initial hits primary=%d standby=%d, want 1/0", primaryHits.Load(), standbyHits.Load())
	}

	// Simulate node failing over to standby Hub via nodeSessionForServer.
	nodeSrv := &Server{
		node:          true,
		herdr:         newHerdr(sock, "node-1", nodeHome),
		home:          nodeHome,
		kbRuntimeNode: &kbOwnerRuntime{sources: sources},
	}
	attemptCfg := startupCfg
	attemptCfg.Hub = standbyTS.URL

	sessCtx, cancel := context.WithCancel(context.Background())
	connected := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- nodeSessionForServer(sessCtx, attemptCfg, "node-1", nodeHome, os.Args[0], sock, nodeSrv, nodeSrv.NodeRoutes(), func() {
			select {
			case connected <- struct{}{}:
			default:
			}
		})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("nodeSessionForServer did not exit")
		}
	}()

	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for node tunnel to connect to standby")
	}
	waitForKBTest(t, func() bool {
		_, err := standbySrv.herdr.Client("node-1")
		return err == nil
	})

	if err := sources.post(context.Background(), "workbench", map[string]string{"after": ""}, &page); err != nil {
		t.Fatalf("post after standby switch: %v", err)
	}
	if primaryHits.Load() != 1 || standbyHits.Load() != 1 {
		t.Fatalf("hits after standby switch primary=%d standby=%d, want 1/1", primaryHits.Load(), standbyHits.Load())
	}
}

// SE29-12: Malformed JSON bodies on /api/ha/promote, /api/ha/demote, and
// /api/ha/outage-promote must fail closed with HTTP 400 without mutating role.
func TestHAPeerAndOutagePromoteDemoteMalformedJSONFailClosed(t *testing.T) {
	const peerTok = "se29-12-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-a", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-a",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add warm standby = %d (%v)", code, res)
	}
	outageTok := primary.ha.Status().OutagePromoteToken
	if outageTok == "" {
		t.Fatal("expected non-empty outage_promote_token")
	}

	// 1. POST /api/ha/promote with malformed JSON -> 400, standby stays standby.
	reqPromote, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/promote", strings.NewReader("{malformed"))
	reqPromote.Header.Set("Content-Type", "application/json")
	reqPromote.Header.Set(haPeerTokenHeader, peerTok)
	respPromote, err := http.DefaultClient.Do(reqPromote)
	if err != nil {
		t.Fatalf("POST /api/ha/promote: %v", err)
	}
	defer respPromote.Body.Close()
	if respPromote.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed /api/ha/promote status = %d, want 400", respPromote.StatusCode)
	}
	if got := standby.ha.Role(); got != "standby" {
		t.Fatalf("standby role mutated to %q on malformed /api/ha/promote", got)
	}

	// 2. POST /api/ha/demote with malformed JSON -> 400, primary stays primary.
	reqDemote, _ := http.NewRequest(http.MethodPost, primary.ts.URL+"/api/ha/demote", strings.NewReader("{malformed"))
	reqDemote.Header.Set("Content-Type", "application/json")
	reqDemote.Header.Set(haPeerTokenHeader, peerTok)
	respDemote, err := http.DefaultClient.Do(reqDemote)
	if err != nil {
		t.Fatalf("POST /api/ha/demote: %v", err)
	}
	defer respDemote.Body.Close()
	if respDemote.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed /api/ha/demote status = %d, want 400", respDemote.StatusCode)
	}
	if got := primary.ha.Role(); got != "primary" {
		t.Fatalf("primary role mutated to %q on malformed /api/ha/demote", got)
	}

	// 3. POST /api/ha/outage-promote with malformed JSON -> 400, standby stays standby.
	primary.ts.Close()
	reqOutage, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{malformed"))
	reqOutage.Header.Set("Content-Type", "application/json")
	reqOutage.Header.Set("X-Duomu-Outage-Token", outageTok)
	respOutage, err := http.DefaultClient.Do(reqOutage)
	if err != nil {
		t.Fatalf("POST /api/ha/outage-promote: %v", err)
	}
	defer respOutage.Body.Close()
	if respOutage.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed /api/ha/outage-promote status = %d, want 400", respOutage.StatusCode)
	}
	if got := standby.ha.Role(); got != "standby" {
		t.Fatalf("standby role mutated to %q on malformed /api/ha/outage-promote", got)
	}

	// 4. Empty body on /api/ha/outage-promote still parses via decodeOptional
	// and reaches the out-of-band isolation guard (409), not 400.
	reqEmpty, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", nil)
	reqEmpty.Header.Set("X-Duomu-Outage-Token", outageTok)
	respEmpty, err := http.DefaultClient.Do(reqEmpty)
	if err != nil {
		t.Fatalf("empty /api/ha/outage-promote: %v", err)
	}
	defer respEmpty.Body.Close()
	if respEmpty.StatusCode != http.StatusConflict {
		t.Fatalf("empty /api/ha/outage-promote status = %d, want 409", respEmpty.StatusCode)
	}
}

// SE29-13: nodeHAHubs must fail closed (HTTP 500) on node.json read/parse/empty-token/write
// errors and never overwrite node.json with an empty pairing token.
func TestNodeHAHubsFailClosedPreservesNodeJSON(t *testing.T) {
	payload := `{"hubs":["https://primary.example.com","https://standby.example.com"]}`

	t.Run("corrupted node.json", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "node.json")
		raw := []byte("{corrupted json")
		if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		srv := &Server{nodeConfigDir: dir, nodeHubs: []string{"https://old.example.com"}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, nodeHAHubsPath, strings.NewReader(payload))
		srv.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(after, raw) {
			t.Fatalf("corrupted node.json was overwritten: %q", string(after))
		}
		if got := srv.getNodeHubs(); len(got) != 1 || got[0] != "https://old.example.com" {
			t.Fatalf("in-memory hubs mutated on 500: %v", got)
		}
	})

	t.Run("missing node.json", func(t *testing.T) {
		dir := t.TempDir()
		srv := &Server{nodeConfigDir: dir, nodeHubs: []string{"https://old.example.com"}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, nodeHAHubsPath, strings.NewReader(payload))
		srv.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "node.json")); !os.IsNotExist(err) {
			t.Fatalf("missing node.json must not be created with empty token (stat err=%v)", err)
		}
	})

	t.Run("empty token in node.json", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "node.json")
		raw := []byte(`{"hub":"https://old.example.com","token":""}`)
		if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		srv := &Server{nodeConfigDir: dir, nodeHubs: []string{"https://old.example.com"}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, nodeHAHubsPath, strings.NewReader(payload))
		srv.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(after, raw) {
			t.Fatalf("empty-token node.json was overwritten: %q", string(after))
		}
	})

	t.Run("config dir blocked by regular file", func(t *testing.T) {
		dir := t.TempDir()
		blocker := filepath.Join(dir, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := &Server{nodeConfigDir: blocker, nodeHubs: []string{"https://old.example.com"}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, nodeHAHubsPath, strings.NewReader(payload))
		srv.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("valid node.json preserves token and updates hubs", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "node.json")
		initCfg, _ := json.Marshal(nodeConfig{
			Hub:   "https://primary.example.com",
			ID:    "node-1",
			Name:  "node-1",
			Token: "valid-pairing-token",
		})
		if err := os.WriteFile(cfgPath, initCfg, 0o600); err != nil {
			t.Fatal(err)
		}
		srv := &Server{nodeConfigDir: dir}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, nodeHAHubsPath, strings.NewReader(payload))
		srv.NodeRoutes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var saved nodeConfig
		if err := json.Unmarshal(b, &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Token != "valid-pairing-token" {
			t.Fatalf("token = %q, want valid-pairing-token", saved.Token)
		}
		if len(saved.Hubs) != 2 || saved.Hubs[1] != "https://standby.example.com" {
			t.Fatalf("saved.Hubs = %v, want 2 hubs", saved.Hubs)
		}
		if got := srv.getNodeHubs(); len(got) != 2 || got[1] != "https://standby.example.com" {
			t.Fatalf("in-memory hubs = %v, want 2 hubs", got)
		}
	})
}
