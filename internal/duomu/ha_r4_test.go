package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHAInFlightLeaseExpiry(t *testing.T) {
	const token = "inflight"
	a := httptest.NewServer(NewHALeaseArbiterHandler(token, nil, t.TempDir()))
	defer a.Close()
	p := newTestHAHub(t, "old", "p", HAOptions{PeerToken: token, LeaseURL: a.URL})
	p.ha.nowFn = nil
	if err := p.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := newTestHAHub(t, "new", "s", HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: token, LeaseURL: a.URL})
	s.ha.nowFn = nil
	if code, res := p.doJSON(t, "POST", "/api/ha/warm", map[string]any{"name": "new", "url": s.ts.URL, "enable": true}); code != 200 {
		t.Fatal(code, res)
	}
	p.ha.mu.Lock()
	p.ha.leaseTTLOverride = time.Second
	p.ha.mu.Unlock()
	if err := p.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer writer.Close()
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		p.srv.haLeaseGate(p.mux).ServeHTTP(w, httptest.NewRequest("POST", "/api/test/biz-write", reader))
		done <- w.Code
	}()
	if _, err := io.WriteString(writer, `{"key":"split",`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := s.ha.PromoteLocalWithExpect(2, "outage-promote", "new", s.ts.URL, "", 0); err != nil {
		t.Fatal(err)
	}
	code, _ := s.doJSON(t, "POST", "/api/test/biz-write", map[string]any{"key": "split", "val": "new"})
	running := p.runtimeRunning.Load()
	if _, err := io.WriteString(writer, `"val":"old"}`); err != nil && err != io.ErrClosedPipe {
		t.Fatal(err)
	}
	old := <-done
	before, after := testKVGet(p.ha.db, "split"), testKVGet(s.ha.db, "split")
	t.Logf("runtime=%v new=%d old=%d oldDB=%s newDB=%s", running, code, old, before, after)
	if running || code != 200 || old == 200 || before != "" || after != "new" {
		t.Fatal("late write or runtime survived takeover")
	}
}

func TestHARevokeBothUnavailable(t *testing.T) { testRevoke(t, "both") }
func TestHARevokeArbiterRestart(t *testing.T)  { testRevoke(t, "restart") }
func TestHARevokeDelete(t *testing.T)          { testRevoke(t, "delete") }

func testRevoke(t *testing.T, fault string) {
	t.Helper()
	peerTok := "r3-revoke-503-tok"
	var clockMu sync.Mutex
	sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return sharedNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		sharedNow = sharedNow.Add(d)
		clockMu.Unlock()
	}

	var failArbiter atomic.Bool
	stateDir := t.TempDir()
	var arb atomic.Value
	arb.Store(NewHALeaseArbiterHandler(peerTok, getNow, stateDir))
	arbiterTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failArbiter.Load() && r.URL.Path == "/policy" {
			http.Error(w, "offline", 503)
			return
		}
		arb.Load().(http.Handler).ServeHTTP(w, r)
	}))
	defer arbiterTS.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: arbiterTS.URL})
	primary.ha.nowFn = getNow
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary acquire lease: %v", err)
	}

	standby := newTestHAHub(t, "standby-revoke", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbiterTS.URL,
	})
	standby.ha.nowFn = getNow

	// Wrap standby behind a proxy so we can inject 503 on /api/ha/policy during revocation.
	sbURL, err := url.Parse(standby.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	sbRP := httputil.NewSingleHostReverseProxy(sbURL)
	var failPolicy503 atomic.Bool
	sbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPolicy503.Load() && r.URL.Path == "/api/ha/policy" {
			http.Error(w, "standby policy endpoint unavailable", http.StatusServiceUnavailable)
			return
		}
		sbRP.ServeHTTP(w, r)
	}))
	defer sbProxy.Close()

	// Activate standby with default grace=10 -> standby receives autoEligible=true, grace=10.
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-revoke",
		"url":    sbProxy.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}
	standby.ha.mu.RLock()
	if !standby.ha.autoEligible || standby.ha.cfg.GraceMin != 10 {
		standby.ha.mu.RUnlock()
		t.Fatalf("expected standby activated with autoEligible=true grace=10")
	}
	standby.ha.mu.RUnlock()

	// Inject 503 on standby /api/ha/policy, then switch primary to Manual (grace_min=0).
	failPolicy503.Store(true)
	failArbiter.Store(fault == "both" || fault == "delete")
	if fault == "delete" {
		if code, res := primary.doJSON(t, "DELETE", "/api/ha/warm/"+primary.ha.cfg.ActiveWarmID, nil); code != 200 {
			t.Fatal(code, res)
		}
	} else {
		if code, res := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 0}); code != http.StatusOK {
			t.Fatalf("set grace=0 returned %d (%v)", code, res)
		}
		if !primary.ha.Status().PolicySyncPending {
			t.Fatalf("expected primary Status().PolicySyncPending=true after standby 503 on policy push")
		}

	}
	// Shut down primary and advance clock by 11 minutes (> stale 10m grace and > 5m lease TTL).
	primary.ts.Close()
	failArbiter.Store(false)
	if fault == "restart" {
		arb.Store(NewHALeaseArbiterHandler(peerTok, getNow, stateDir))
	}
	grant, err := standby.ha.queryArbiterStatus(context.Background())
	if err != nil || grant.AutoPolicy == nil || grant.AutoPolicy.Enabled || grant.AutoPolicy.PolicyVersion <= standby.ha.policyVersion || grant.Epoch != 1 || grant.Expired || grant.HolderID != primary.ha.leaseHolderID() {
		t.Fatalf("lost lease or revocation: %+v %v", grant, err)
	}
	standby.ha.standbyTickOnce(context.Background(), primary.ts.URL)
	advance(11 * time.Minute)
	standby.ha.standbyTickOnce(context.Background(), primary.ts.URL)

	// Standby MUST NOT auto-promote using stale autoEligible=true/grace=10 after primary revoked to manual!
	if standby.ha.Role() != "standby" {
		t.Fatalf("unreachable standby auto-promoted with stale policy after revocation (role=%s)", standby.ha.Role())
	}
}

func TestHACommitFence(t *testing.T) {
	for _, mode := range []string{"deadline", "epoch", "renew", "fence"} {
		t.Run(mode, func(t *testing.T) {
			a := httptest.NewServer(NewHALeaseArbiterHandler("token", nil, t.TempDir()))
			defer a.Close()
			p := newTestHAHub(t, "primary", "p", HAOptions{PeerToken: "token", LeaseURL: a.URL})
			if err := p.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			db := p.ha.db
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec("INSERT INTO kv(k,v) VALUES('late','old')"); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "deadline":
				p.advance(time.Hour)
			case "epoch", "renew":
				p.ha.mu.Lock()
				if mode == "epoch" {
					p.ha.cfg.Lease.Epoch++
				}
				p.ha.setLeaseDeadlineLocked(p.now().Add(time.Minute))
				p.ha.mu.Unlock()
			case "fence":
				p.ha.fenceSelf(2, "other", "other", "superseded")
			}
			err = tx.Commit()
			if mode == "renew" {
				if err != nil || testKVGet(db, "late") != "old" {
					t.Fatalf("valid renewal failed: %v", err)
				}
				return
			}
			if err == nil || testKVGet(db, "late") != "" {
				t.Fatalf("late commit survived: %v", err)
			}
			if mode == "deadline" && testKVSet(db, "late", "old") == nil {
				t.Fatal("expired autocommit succeeded")
			}
		})
	}
}

func TestHAArbiterRequiresAuthorization(t *testing.T) {
	dir := t.TempDir()
	a := httptest.NewServer(NewHALeaseArbiterHandler("token", nil, dir))
	defer a.Close()
	s := newTestHAHub(t, "s", "s", HAOptions{Standby: true, PeerToken: "token", LeaseURL: a.URL})
	if err := s.ha.ApplyStandbyPolicy(1, true, 10); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ha.acquireArbiterLeaseBounded(context.Background(), 2, time.Minute, "auto_failover", 1); !errors.Is(err, errHAPolicyRevoked) {
		t.Fatalf("empty witness accepted auto acquisition: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, arbiterStateFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	NewHALeaseArbiterHandler("token", nil, dir).ServeHTTP(w, httptest.NewRequest("GET", "/status", nil))
	if w.Code != 503 {
		t.Fatalf("corrupt witness served status %d", w.Code)
	}
}

func TestHAPolicyUnconfirmed(t *testing.T) {
	var offline atomic.Bool
	witness := NewHALeaseArbiterHandler("token", nil, t.TempDir())
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			http.Error(w, "offline", 503)
			return
		}
		witness.ServeHTTP(w, r)
	}))
	defer a.Close()
	p := newTestHAHub(t, "primary", "p", HAOptions{PeerToken: "token", LeaseURL: a.URL})
	if err := p.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	offline.Store(true)
	code, res := p.doJSON(t, "PUT", "/api/ha/grace", map[string]any{"grace_min": 0})
	if code != 503 || res["ok"] == true || !p.ha.Status().PolicySyncPending {
		t.Fatalf("unconfirmed policy %d %v", code, res)
	}
	restored := newHAManager(p.srv, p.ha.db, p.dir, p.ha.opts)
	if !restored.arbiterPolicyPending || restored.cfg.GraceMin != 0 {
		t.Fatal("lost pending revocation on restart")
	}
	offline.Store(false)
	if err := restored.pushPolicyToStandbys(context.Background()); err != nil || restored.arbiterPolicyPending {
		t.Fatalf("retry: %v", err)
	}
}

func TestHAStandbyPromotedRunLoopImmediateLeaseArbitration(t *testing.T) {
	const token = "boot-lease"
	arb := httptest.NewServer(NewHALeaseArbiterHandler(token, nil, t.TempDir()))
	defer arb.Close()

	// Seed a promoted standby's local state on disk as if it just restarted
	// while holding primary role with an exclusive lease arbiter configured.
	s := newTestHAHub(t, "standby", "s-tok", HAOptions{
		Standby:      true,
		PrimaryURL:   "http://127.0.0.1:1",
		AdvertiseURL: "http://127.0.0.1:19999",
		PeerToken:    token,
		LeaseURL:     arb.URL,
	})
	s.ha.mu.Lock()
	s.ha.role = "primary"
	s.ha.cfg.PersistedRole = "primary"
	s.ha.cfg.Lease = HALease{Epoch: 2, Holder: "standby", HolderID: "primary", HolderURL: s.ha.opts.AdvertiseURL, UpdatedAt: time.Now()}
	if err := s.ha.saveLocalStateLocked(); err != nil {
		s.ha.mu.Unlock()
		t.Fatal(err)
	}
	s.ha.mu.Unlock()

	restarted := newHAManager(s.srv, s.ha.db, s.dir, s.ha.opts)
	if !restarted.needsBootArbitration {
		t.Fatalf("expected needsBootArbitration=true on restarted promoted standby")
	}
	if restarted.AcceptsBusinessWrites() {
		t.Fatalf("restarted promoted standby must not accept writes before lease arbitration")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		restarted.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !restarted.AcceptsBusinessWrites() {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("restarted promoted standby waited too long to open writes (%s; likely sleeping haLeaseRenewMaxInterval)", time.Since(start))
		}
		time.Sleep(15 * time.Millisecond)
	}
	elapsed := time.Since(start)
	cancel()
	<-done
	if elapsed >= 2*time.Second {
		t.Fatalf("expected immediate lease arbitration, took %s", elapsed)
	}
}
