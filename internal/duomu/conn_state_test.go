package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type fixedConnClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fixedConnClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fixedConnClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type fakeExpirySched struct {
	mu    sync.Mutex
	fires []func()
	waits []time.Duration
}

func (f *fakeExpirySched) AfterFunc(d time.Duration, fn func()) *time.Timer {
	f.mu.Lock()
	f.waits = append(f.waits, d)
	f.fires = append(f.fires, fn)
	f.mu.Unlock()
	// Return a stopped dummy timer so Cancel/Stop calls are safe and never fire on wall clock.
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}

func (f *fakeExpirySched) FireLast() {
	f.mu.Lock()
	if len(f.fires) == 0 {
		f.mu.Unlock()
		return
	}
	fn := f.fires[len(f.fires)-1]
	f.fires = f.fires[:len(f.fires)-1]
	f.mu.Unlock()
	fn()
}

func newConnStateTestServer(t *testing.T) (*Server, *fixedConnClock, *fakeExpirySched, string, string) {
	t.Helper()
	clock := &fixedConnClock{now: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	sched := &fakeExpirySched{}
	h := newHerdr("/nonexistent-herdr.sock", "hub-test", t.TempDir())
	nodeATok := "node-a-secret-token"
	nodeBTok := "node-b-secret-token"
	browserTok := "browser-secret-token"
	hA, hB, hBr := hashToken(nodeATok), hashToken(nodeBTok), hashToken(browserTok)
	auths := &Auth{
		devices: map[string]*Device{
			hA:  {ID: "node-a", Name: "node-a", Kind: "machine", Hash: hA},
			hB:  {ID: "node-b", Name: "node-b", Kind: "machine", Hash: hB},
			hBr: {ID: "br-1", Name: "browser", Kind: "browser", Hash: hBr},
		},
	}
	srv := &Server{
		herdr: h,
		auths: auths,
		token: "hub-admin-token",
	}
	srv.connExpiry.afterFunc = sched.AfterFunc
	sp := &Super{
		s:     srv,
		nowFn: clock.Now,
		st:    &State{},
	}
	srv.setSuper(sp)
	t.Cleanup(func() { srv.connExpiry.stopAll() })

	// Attach node-a as online on epoch 1.
	mA := &Machine{ID: "node-a", Name: "node-a", Version: "v0.2.41", Online: true, snap: &listSnap{}}
	h.attach(mA)
	sp.nodeConnected(mA.ID, mA.Name, mA.epoch, clock.Now())

	return srv, clock, sched, nodeATok, browserTok
}

func postNodeRestarting(srv *Server, token string, payload any) *httptest.ResponseRecorder {
	var body bytes.Buffer
	if payload != nil {
		_ = json.NewEncoder(&body).Encode(payload)
	}
	req := httptest.NewRequest(http.MethodPost, nodeRestartNotifyPath, &body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.nodeRestarting(rec, req)
	return rec
}

func TestConnState_NormalAndLegacyNode(t *testing.T) {
	srv, clock, sched, _, _ := newConnStateTestServer(t)

	// Connected node-a is online; never-connected node-b is offline; Primary Hub is online.
	if got := srv.machineConnStatus("", true, clock.Now()).State; got != connStateOnline {
		t.Fatalf("hub conn_state = %q, want online", got)
	}
	if got := srv.machineConnStatus("node-a", true, clock.Now()).State; got != connStateOnline {
		t.Fatalf("node-a conn_state = %q, want online", got)
	}
	if got := srv.machineConnStatus("node-b", false, clock.Now()).State; got != connStateOffline {
		t.Fatalf("never-connected node-b conn_state = %q, want offline", got)
	}

	// Legacy node unexpected disconnect (no /api/node/restarting, e.g. SIGTERM):
	// must NOT show "restarting"; briefly shows "reconnecting" (15s), then expires to "offline".
	srv.herdr.mu.RLock()
	mA := srv.herdr.remote["node-a"]
	srv.herdr.mu.RUnlock()
	beforeSeq := srv.herdr.listsSeq.Load()
	srv.nodeTunnelClosed(mA, clock.Now())

	if got := srv.machineConnStatus("node-a", false, clock.Now()).State; got != connStateReconnecting {
		t.Fatalf("unexpected disconnect conn_state = %q, want reconnecting (never restarting)", got)
	}
	if srv.herdr.listsSeq.Load() <= beforeSeq {
		t.Fatalf("expected listsChanged wake on disconnect")
	}

	// At +14s still reconnecting.
	clock.Advance(14 * time.Second)
	if got := srv.machineConnStatus("node-a", false, clock.Now()).State; got != connStateReconnecting {
		t.Fatalf("at +14s conn_state = %q, want reconnecting", got)
	}

	// At +15s expiry fires -> transitions to offline and actively wakes SSE listsChanged.
	clock.Advance(1 * time.Second)
	seqBeforeExpiry := srv.herdr.listsSeq.Load()
	sched.FireLast()
	if got := srv.machineConnStatus("node-a", false, clock.Now()).State; got != connStateOffline {
		t.Fatalf("after 15s reconnect expiry conn_state = %q, want offline", got)
	}
	if srv.herdr.listsSeq.Load() <= seqBeforeExpiry {
		t.Fatalf("expected active SSE listsChanged refresh when reconnect grace expired")
	}
}

func TestConnState_PlannedRestartReconnectAndTimeout(t *testing.T) {
	srv, clock, sched, nodeATok, _ := newConnStateTestServer(t)

	// Authenticated node reports planned upgrade restart.
	rec := postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade"})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/node/restarting status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := srv.machineConnStatus("node-a", true, clock.Now()); got.State != connStateRestarting || got.Reason != "upgrade" {
		t.Fatalf("pre-drop connStatus = %+v, want restarting/upgrade", got)
	}

	// Tunnel drops 1s later during planned restart -> stays restarting for 90s
	// AND suppresses top-bar node disconnect alerts (zero bottom-bar vs top-bar contradiction).
	clock.Advance(1 * time.Second)
	srv.herdr.mu.RLock()
	mA := srv.herdr.remote["node-a"]
	srv.herdr.mu.RUnlock()
	srv.currentSuper().st.Workers = map[string]*Worker{"w1": {Name: "w1", PaneID: "node-a/p1", Machine: "node-a"}}
	srv.nodeTunnelClosed(mA, clock.Now())

	clock.Advance(89 * time.Second)
	if got := srv.machineConnStatus("node-a", false, clock.Now()).State; got != connStateRestarting {
		t.Fatalf("at +89s conn_state = %q, want restarting", got)
	}
	if alerts := srv.currentSuper().nodeAlertViews(clock.Now()); len(alerts) != 0 {
		t.Fatalf("top-bar nodeAlertViews during planned restart grace = %+v, want empty", alerts)
	}

	// Reconnect within grace (at +89s) -> immediately online!
	mA2 := &Machine{ID: "node-a", Name: "node-a", Version: "v0.2.42", Online: true, snap: &listSnap{}}
	srv.herdr.attach(mA2)
	srv.currentSuper().nodeConnected(mA2.ID, mA2.Name, mA2.epoch, clock.Now())
	if got := srv.machineConnStatus("node-a", true, clock.Now()).State; got != connStateOnline {
		t.Fatalf("after reconnect within grace conn_state = %q, want online", got)
	}

	// Second planned restart that times out past 90s -> active expiry refresh transitions to offline.
	rec = postNodeRestarting(srv, nodeATok, map[string]string{"reason": "restart"})
	if rec.Code != http.StatusOK {
		t.Fatalf("second restart notify status = %d", rec.Code)
	}
	srv.nodeTunnelClosed(mA2, clock.Now())
	clock.Advance(nodeUpgradeGrace)
	seqBefore := srv.herdr.listsSeq.Load()
	sched.FireLast()
	if got := srv.machineConnStatus("node-a", false, clock.Now()).State; got != connStateOffline {
		t.Fatalf("after 90s timeout conn_state = %q, want offline", got)
	}
	if srv.herdr.listsSeq.Load() <= seqBefore {
		t.Fatalf("expected listsChanged refresh on 90s timeout")
	}
}

func TestConnState_HubRestartAndShutdown(t *testing.T) {
	srv, clock, sched, _, _ := newConnStateTestServer(t)

	// Explicit upgrade puts Primary Hub into restarting for 45s.
	srv.beginRestart("upgrade")
	if got := srv.machineConnStatus("", true, clock.Now()); got.State != connStateRestarting || got.Reason != "upgrade" {
		t.Fatalf("hub upgrade connStatus = %+v, want restarting/upgrade", got)
	}
	clock.Advance(44 * time.Second)
	if got := srv.machineConnStatus("", true, clock.Now()).State; got != connStateRestarting {
		t.Fatalf("hub at +44s conn_state = %q, want restarting", got)
	}
	clock.Advance(1 * time.Second)
	seqBefore := srv.herdr.listsSeq.Load()
	sched.FireLast()
	if got := srv.machineConnStatus("", true, clock.Now()).State; got != connStateOffline {
		t.Fatalf("hub at +45s conn_state = %q, want offline", got)
	}
	if srv.herdr.listsSeq.Load() <= seqBefore {
		t.Fatalf("expected listsChanged wake on Hub 45s expiry")
	}

	// Generic SIGTERM/shutdown must NOT mark Hub as restarting.
	srv2, clock2, _, _, _ := newConnStateTestServer(t)
	srv2.beginRestart("shutdown")
	if got := srv2.machineConnStatus("", true, clock2.Now()).State; got != connStateOffline {
		t.Fatalf("hub shutdown conn_state = %q, want offline (not restarting)", got)
	}
}

func TestConnState_DuplicateNotificationDoesNotExtendDeadline(t *testing.T) {
	srv, clock, _, nodeATok, _ := newConnStateTestServer(t)

	rec1 := postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade"})
	if rec1.Code != http.StatusOK {
		t.Fatalf("first notify status = %d", rec1.Code)
	}
	var out1 struct {
		Deduplicated bool `json:"deduplicated"`
		GraceMS      int  `json:"grace_ms"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &out1)
	if out1.Deduplicated {
		t.Fatalf("first notification should not be deduplicated")
	}

	// Advance 30s and send a duplicate notification -> deduplicated, deadline NOT extended!
	clock.Advance(30 * time.Second)
	rec2 := postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade"})
	if rec2.Code != http.StatusOK {
		t.Fatalf("duplicate notify status = %d", rec2.Code)
	}
	var out2 struct {
		Deduplicated bool `json:"deduplicated"`
		GraceMS      int  `json:"grace_ms"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
	if !out2.Deduplicated {
		t.Fatalf("second notification must be marked deduplicated")
	}
	if out2.GraceMS > 60000 {
		t.Fatalf("duplicate notification extended grace_ms to %d (> 60000)", out2.GraceMS)
	}

	// 60s later (total 90s from first notify): original deadline expires!
	clock.Advance(60 * time.Second)
	if got := srv.machineConnStatus("node-a", true, clock.Now()).State; got != connStateOnline {
		t.Fatalf("after original 90s deadline elapsed while still online, conn_state = %q, want online", got)
	}
}

func TestConnState_AuthAndForgedSourceRejection(t *testing.T) {
	srv, clock, _, nodeATok, browserTok := newConnStateTestServer(t)

	// 1. Unauthenticated request -> 401
	if rec := postNodeRestarting(srv, "", map[string]string{"reason": "upgrade"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	// 2. Browser token (non-machine) -> 401
	if rec := postNodeRestarting(srv, browserTok, map[string]string{"reason": "upgrade"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("browser token status = %d, want 401", rec.Code)
	}
	// 3. Forged machine_id (node-a trying to mark node-b as restarting) -> 403
	if rec := postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade", "machine_id": "node-b"}); rec.Code != http.StatusForbidden {
		t.Fatalf("forged machine_id status = %d, want 403", rec.Code)
	}
	if got := srv.machineConnStatus("node-b", false, clock.Now()).State; got != connStateOffline {
		t.Fatalf("forged request mutated node-b to %q", got)
	}
	// 4. Invalid/ambiguous reasons (SIGTERM, shutdown, empty) -> 400
	for _, bad := range []string{"", "shutdown", "sigterm", "crash"} {
		if rec := postNodeRestarting(srv, nodeATok, map[string]string{"reason": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("reason %q status = %d, want 400", bad, rec.Code)
		}
	}
	if got := srv.machineConnStatus("node-a", true, clock.Now()).State; got != connStateOnline {
		t.Fatalf("rejected reasons mutated node-a to %q", got)
	}
}

func TestConnState_UnifiedAcrossEndpointsAndConcurrentRace(t *testing.T) {
	srv, clock, _, nodeATok, _ := newConnStateTestServer(t)
	srv.ha = newHAManager(srv, nil, t.TempDir(), HAOptions{})

	// Put node-a in planned restart and check /api/version, /api/devices, ha.Status(), and enrichMachinesConnState all agree.
	if rec := postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade"}); rec.Code != http.StatusOK {
		t.Fatalf("notify status = %d", rec.Code)
	}
	machines := srv.herdr.Machines()
	srv.enrichMachinesConnState(machines, clock.Now())
	var stateNodeA string
	for _, m := range machines {
		if m.ID == "node-a" {
			stateNodeA = m.ConnState
		}
	}
	if stateNodeA != connStateRestarting {
		t.Fatalf("SSE Machines() node-a conn_state = %q, want restarting", stateNodeA)
	}

	haSt := srv.ha.Status()
	var haNodeA string
	for _, m := range haSt.Machines {
		if m.ID == "node-a" {
			haNodeA = m.ConnState
		}
	}
	if haNodeA != connStateRestarting {
		t.Fatalf("ha.Status() node-a conn_state = %q, want restarting", haNodeA)
	}
	if haSt.Primary.ConnState != connStateOnline {
		t.Fatalf("ha.Status() primary conn_state = %q, want online", haSt.Primary.ConnState)
	}

	// GET /api/version agrees as well.
	req := httptest.NewRequest(http.MethodGet, "/api/version", nil)
	rec := httptest.NewRecorder()
	srv.getVersion(rec, req)
	var verResp struct {
		Machines []versionMachine `json:"machines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &verResp); err != nil {
		t.Fatalf("decode /api/version: %v", err)
	}
	var verNodeA string
	for _, m := range verResp.Machines {
		if m.ID == "node-a" {
			verNodeA = m.ConnState
		}
	}
	if verNodeA != connStateRestarting {
		t.Fatalf("/api/version node-a conn_state = %q, want restarting", verNodeA)
	}

	// Concurrent -race stress test across notify, status read, connect/disconnect, and expiry.
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_ = postNodeRestarting(srv, nodeATok, map[string]string{"reason": "upgrade"})
				_ = srv.machineConnStatus("node-a", i%2 == 0, clock.Now())
				_ = srv.machineConnStatus("", true, clock.Now())
				if id%2 == 0 {
					srv.onConnStateExpired("node-a")
				}
			}
		}(g)
	}
	wg.Wait()
}
