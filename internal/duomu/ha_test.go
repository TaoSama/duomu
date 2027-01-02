package duomu

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testHAHub struct {
	t              *testing.T
	srv            *Server
	ha             *haManager
	mux            *http.ServeMux
	ts             *httptest.Server
	dir            string
	token          string
	peerToken      string
	clockMu        sync.Mutex // work in the background reads the clock while a test moves it
	clock          time.Time
	runtimeStarts  atomic.Int32
	runtimeStops   atomic.Int32
	runtimeRunning atomic.Bool
}

func (h *testHAHub) now() time.Time {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	return h.clock
}

func (h *testHAHub) advance(d time.Duration) {
	h.clockMu.Lock()
	defer h.clockMu.Unlock()
	h.clock = h.clock.Add(d)
}

func testKVSet(db *sql.DB, k, v string) error {
	_, err := db.Exec(`INSERT OR REPLACE INTO kv(k, v) VALUES(?, ?)`, k, v)
	return err
}

func testKVGet(db *sql.DB, k string) string {
	var v string
	_ = db.QueryRow(`SELECT v FROM kv WHERE k = ?`, k).Scan(&v)
	return v
}

// A promoted hub can list agents even when the test only drives HTTP routes.
func newHAHerdr(t *testing.T, name string) *Herdr {
	return &Herdr{
		local:  &Machine{Name: name, Local: true, Online: true, conn: &herdrConn{dial: newFakeHerdr(t).dial}},
		remote: map[string]*Machine{},
	}
}

func (h *testHAHub) setWorkingMachine(m *Machine) {
	m.conn = &herdrConn{dial: newFakeHerdr(h.t).dial}
	fleet := h.srv.herdr
	fleet.mu.Lock()
	fleet.remote[m.ID] = m
	fleet.mu.Unlock()
}

func newTestHAHub(t *testing.T, name, masterToken string, opts HAOptions) *testHAHub {
	t.Helper()
	dir := t.TempDir()
	db, err := openFreshTestDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() {
		// Close whichever DB is currently active on haManager.
		if db != nil {
			_ = db.Close()
		}
	})

	h := newHAHerdr(t, name)
	auths := newAuth(db, masterToken)
	srv := &Server{
		herdr:   h,
		auths:   auths,
		token:   masterToken,
		dataDir: dir,
		home:    dir,
	}
	ha := newHAManager(srv, db, dir, opts)
	baseNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	th := &testHAHub{
		t:         t,
		srv:       srv,
		ha:        ha,
		dir:       dir,
		token:     masterToken,
		peerToken: ha.PeerToken(),
		clock:     baseNow,
	}
	t.Cleanup(func() {
		ha.mu.Lock()
		ha.stopLeaseTimerLocked()
		curDB := ha.db
		ha.mu.Unlock()
		srv.stopActiveRuntime()
		if sp := srv.currentSuper(); sp != nil {
			waitSearchBackfillEnd(t, sp)
		}
		stopRouterDeletionWatch(filepath.Join(dir, "router"))
		if curDB != nil && curDB != db {
			_ = curDB.Close()
		}
	})
	ha.nowFn = th.now
	srv.ha = ha
	srv.setHARuntimeFactory(context.Background(), func(rctx context.Context) {
		th.runtimeStarts.Add(1)
		th.runtimeRunning.Store(true)
		<-rctx.Done()
		th.runtimeRunning.Store(false)
		th.runtimeStops.Add(1)
	})
	if ha.ShouldRunActiveRuntime() {
		srv.startActiveRuntime()
	}

	mux := http.NewServeMux()
	srv.haRoutes(mux)
	mux.HandleFunc("GET /api/node/connect", srv.nodeConnect)
	mux.HandleFunc("POST /api/test/biz-write", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key string `json:"key"`
			Val string `json:"val"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		curHA := srv.ensureHA()
		curHA.mu.RLock()
		curDB := curHA.db
		curHA.mu.RUnlock()
		if err := testKVSet(curDB, body.Key, body.Val); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	th.mux = mux
	th.ts = httptest.NewServer(srv.haLeaseGate(mux))
	t.Cleanup(func() {
		srv.stopActiveRuntime()
		th.ts.Close()
	})
	srv.publicURLs = []string{th.ts.URL}
	return th
}

func (h *testHAHub) waitRuntimeRunning(t *testing.T, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.runtimeRunning.Load() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("runtimeRunning = %v, want %v", h.runtimeRunning.Load(), want)
}

func (h *testHAHub) doJSON(t *testing.T, method, path string, body any) (int, map[string]any) {
	t.Helper()
	return h.doJSONWithBearer(t, method, path, h.token, body)
}

func (h *testHAHub) doJSONWithBearer(t *testing.T, method, path, bearer string, body any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode %s: %v", path, err)
		}
	}
	req, err := http.NewRequest(method, h.ts.URL+path, &buf)
	if err != nil {
		t.Fatalf("new req %s: %v", path, err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (h *testHAHub) addWorkingMachine(id, name, osName string, online bool, nodeClient *http.Client) string {
	nodeTok := "node-tok-" + id
	hash := hashToken(nodeTok)
	dev := &Device{
		ID:        id,
		Kind:      "machine",
		Name:      name,
		OS:        osName,
		Hash:      hash,
		CreatedAt: h.now(),
		LastSeen:  h.now(),
	}
	h.srv.auths.mu.Lock()
	h.srv.auths.devices[hash] = dev
	h.srv.auths.dirty = true
	h.srv.auths.rev++
	h.srv.auths.mu.Unlock()
	h.srv.auths.save()

	h.setWorkingMachine(&Machine{
		ID:      id,
		Name:    name,
		OS:      osName,
		Online:  online,
		Version: version,
		client:  nodeClient,
	})
	return nodeTok
}

func TestHASingleHubCompatibility(t *testing.T) {
	tok := "secret-master-token-never-expose"
	peerTok := "secret-ha-peer-token-never-expose"
	hub := newTestHAHub(t, "hub-single", tok, HAOptions{PeerToken: peerTok})

	code, body := hub.doJSON(t, http.MethodGet, "/api/ha/status", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/ha/status = %d, want 200", code)
	}
	if body["mode"] != "single" {
		t.Fatalf("mode = %v, want single", body["mode"])
	}
	if body["sys"] != "single" {
		t.Fatalf("sys = %v, want single", body["sys"])
	}
	if int(body["grace_min"].(float64)) != 10 {
		t.Fatalf("grace_min = %v, want 10", body["grace_min"])
	}
	tpl, _ := body["command_template"].(string)
	if !strings.Contains(tpl, haSanitizedTokenHolder) {
		t.Fatalf("command_template missing sanitized placeholder: %q", tpl)
	}
	if strings.Contains(tpl, tok) || strings.Contains(tpl, peerTok) {
		t.Fatalf("command_template leaked live secret token!")
	}
}

func TestHAWarmProbeNoCredentialLeakAndTLSGuard(t *testing.T) {
	masterTok := "primary-master-secret-never-sent"
	peerTok := "dedicated-ha-peer-secret"
	hub := newTestHAHub(t, "hub-primary", masterTok, HAOptions{PeerToken: peerTok})
	nodeTok := hub.addWorkingMachine("work-node-1", "work-node-1", "linux/amd64", true, nil)

	// 1. ProbeStandby MUST send ZERO Authorization / X-Duomu-HA-Token / Cookie headers
	var gotAuth, gotHATok, gotCookie, gotPath string
	probeTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotHATok = r.Header.Get(haPeerTokenHeader)
		gotCookie = r.Header.Get("Cookie")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"ready":    true,
			"protocol": haProtocolVersion,
			"version":  version,
			"role":     "standby",
			"name":     "probe-target",
		})
	}))
	defer probeTarget.Close()

	res, err := hub.ha.ProbeStandby(context.Background(), probeTarget.URL)
	if err != nil || !res.Reachable {
		t.Fatalf("ProbeStandby failed: res=%+v err=%v", res, err)
	}
	if gotPath != "/api/ha/probe" {
		t.Fatalf("ProbeStandby hit %q, want /api/ha/probe", gotPath)
	}
	if gotAuth != "" || gotHATok != "" || gotCookie != "" {
		t.Fatalf("ProbeStandby leaked credentials! auth=%q haTok=%q cookie=%q", gotAuth, gotHATok, gotCookie)
	}

	// 2. Non-loopback plaintext http:// MUST be rejected by default
	if _, err := hub.ha.ProbeStandby(context.Background(), "http://standby-remote.example.com:7789"); err == nil {
		t.Fatalf("expected non-loopback plaintext http:// standby URL to be rejected")
	}

	// 3. Dedicated HA peer auth rejects primary master token (401) and accepts dedicated peer token (200)
	standby := newTestHAHub(t, "standby-sec", "standby-different-master", HAOptions{
		Standby:    true,
		PrimaryURL: hub.ts.URL,
		PeerToken:  peerTok,
	})
	reqMaster, _ := http.NewRequest(http.MethodGet, standby.ts.URL+"/api/ha/health", nil)
	reqMaster.Header.Set("Authorization", "Bearer "+masterTok)
	respMaster, err := http.DefaultClient.Do(reqMaster)
	if err != nil {
		t.Fatalf("reqMaster: %v", err)
	}
	respMaster.Body.Close()
	if respMaster.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/api/ha/health accepted primary master token (%d), want 401", respMaster.StatusCode)
	}

	reqPeer, _ := http.NewRequest(http.MethodGet, standby.ts.URL+"/api/ha/health", nil)
	reqPeer.Header.Set(haPeerTokenHeader, peerTok)
	respPeer, err := http.DefaultClient.Do(reqPeer)
	if err != nil {
		t.Fatalf("reqPeer: %v", err)
	}
	respPeer.Body.Close()
	if respPeer.StatusCode != http.StatusOK {
		t.Fatalf("/api/ha/health with dedicated peer token = %d, want 200", respPeer.StatusCode)
	}

	// 4. Mutating UI HA endpoints reject machine node bearer token (401/403)
	code, _ := hub.doJSONWithBearer(t, http.MethodPut, "/api/ha/grace", nodeTok, map[string]any{"grace_min": 5})
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("PUT /api/ha/grace with node machine token = %d, want 401 or 403", code)
	}
	code, _ = hub.doJSONWithBearer(t, http.MethodPost, "/api/ha/failover", nodeTok, map[string]any{"action": "drill"})
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("POST /api/ha/failover with node machine token = %d, want 401 or 403", code)
	}
}

func TestHAWarmProbeCancelAndBlockSave(t *testing.T) {
	hub := newTestHAHub(t, "hub-primary", "master-tok", HAOptions{PeerToken: "peer-tok"})

	// 1. Slow server to verify context cancellation aborts in-flight probe cleanly
	unblock := make(chan struct{})
	defer close(unblock)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer slow.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, err := hub.ha.ProbeStandby(ctx, slow.URL)
	if err == nil {
		t.Fatalf("expected cancelled probe error, got nil")
	}
	if !errors.Is(err, errHAProbeFailed) {
		t.Fatalf("expected errHAProbeFailed wrapping cancel, got %v", err)
	}

	// 2. Unreachable standby blocks POST /api/ha/warm with 422 and never persists
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer dead.Close()

	code, res := hub.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-bad",
		"url":    dead.URL,
		"enable": true,
	})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("POST /api/ha/warm unreachable = %d (%v), want 422", code, res)
	}
	st := hub.ha.Status()
	if len(st.WarmStandbys) != 0 || st.ActiveWarmID != "" {
		t.Fatalf("unreachable standby was persisted: %+v", st.WarmStandbys)
	}

	// 3. Invalid URL scheme/credentials rejected
	code, _ = hub.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "bad-url",
		"url":    "https://user:pass@standby.example.com",
		"enable": true,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("URL with embedded credentials = %d, want 400", code)
	}
}

func TestHAWarmStandbyHardIsolation(t *testing.T) {
	peerTok := "shared-ha-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "primary-master", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-vps", "standby-master", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-a.example.com",
		PeerToken:    peerTok,
	})
	primary.addWorkingMachine("work-laptop", "work-laptop", "darwin/arm64", true, nil)

	code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-vps",
		"url":    standby.ts.URL,
		"enable": true,
	})
	if code != http.StatusOK {
		t.Fatalf("add warm standby = %d (%v), want 200", code, res)
	}
	st := primary.ha.Status()
	if len(st.WarmStandbys) != 1 {
		t.Fatalf("warm standbys = %d, want 1", len(st.WarmStandbys))
	}
	wsID := st.WarmStandbys[0].ID

	// Hard isolation: warm standby VPS MUST NEVER appear in connected working machines
	for _, mc := range st.Machines {
		if mc.ID == wsID || mc.Name == "standby-vps" {
			t.Fatalf("warm standby VPS leaked into working machines list: %+v", st.Machines)
		}
	}
	if len(st.Machines) != 1 || st.Machines[0].ID != "work-laptop" {
		t.Fatalf("unexpected working machines: %+v", st.Machines)
	}

	// Cold backup MUST reject warm standby ID and unknown IDs
	code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": wsID,
		"schedule":   "daily",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("selecting warm standby as cold backup = %d, want 400", code)
	}
	code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "nonexistent-machine",
		"schedule":   "daily",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("selecting unknown machine as cold backup = %d, want 400", code)
	}
}

func TestHAPrimaryStandbyE2EFailoverRuntimeAndSplitBrain(t *testing.T) {
	peerTok := "ha-cluster-peer-secret"
	primary := newTestHAHub(t, "hub-primary", "primary-master-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-east", "standby-master-tok", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-east.example.com",
		PeerToken:    peerTok,
	})
	primary.addWorkingMachine("work-a", "work-a", "darwin/arm64", true, nil)

	// Write business data on primary BEFORE drill failover
	code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{
		"key": "biz_before_drill",
		"val": "primary_v1",
	})
	if code != http.StatusOK {
		t.Fatalf("primary business write = %d, want 200", code)
	}

	// Standby MUST NOT start active runtime, MUST report unsynced (-1 lag), and MUST reject promote without snapshot
	if standby.runtimeRunning.Load() {
		t.Fatalf("standby should not run active runtime before promotion")
	}
	if ph, _, err := primary.ha.queryConfirmedPeerHealth(context.Background(), WarmStandby{URL: standby.ts.URL, PeerToken: peerTok}); err != nil {
		t.Fatalf("query standby health: %v", err)
	} else if ph.Synced || ph.SyncLagSec != -1 {
		t.Fatalf("unsynced standby reported synced=%v lag=%d, want false/-1", ph.Synced, ph.SyncLagSec)
	}
	if _, err := standby.ha.PromoteLocal(2, "drill", "standby-east", standby.ts.URL); !errors.Is(err, errHANoVerifiedSnap) {
		t.Fatalf("promote without verified snapshot returned %v, want errHANoVerifiedSnap", err)
	}
	// Standby MUST reject business writes before promotion (503 ha_fenced)
	if code, body := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"}); code != http.StatusServiceUnavailable || body["code"] != "ha_fenced" {
		t.Fatalf("standby pre-promote write = %d (%v), want 503 ha_fenced", code, body)
	}

	// Probe & add warm standby (pushes initial verified snapshot)
	code, probeRes := primary.doJSON(t, http.MethodPost, "/api/ha/warm/probe", map[string]any{"url": standby.ts.URL})
	if code != http.StatusOK || probeRes["reachable"] != true {
		t.Fatalf("probe standby = %d (%v), want reachable=true", code, probeRes)
	}
	code, addRes := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-east",
		"url":    standby.ts.URL,
		"enable": true,
	})
	if code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, addRes)
	}
	st := primary.ha.Status()
	wsID := st.ActiveWarmID
	if st.Mode != "ha" || st.Sys != "healthy" {
		t.Fatalf("after add: mode=%s sys=%s, want ha/healthy", st.Mode, st.Sys)
	}

	// Grace period validation (0/5/10/15 allowed, 7 rejected)
	for _, g := range []int{0, 5, 15, 10} {
		if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": g}); code != http.StatusOK {
			t.Fatalf("set grace_min=%d got %d, want 200", g, code)
		}
	}
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 7}); code != http.StatusBadRequest {
		t.Fatalf("set grace_min=7 got %d, want 400", code)
	}

	// Simulate replication lag -> blocks drill failover until health-check catches up
	primary.ha.mu.Lock()
	primary.ha.cfg.WarmStandbys[0].SyncLagSec = haLagThresholdSec + 10
	primary.ha.mu.Unlock()
	if primary.ha.Status().Sys != "lagging" {
		t.Fatalf("expected sys=lagging when sync_lag_sec=%d, got %s", haLagThresholdSec+10, primary.ha.Status().Sys)
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code != http.StatusConflict {
		t.Fatalf("drill while lagging = %d, want 409", code)
	}

	// Health check pushes consistent SQLite snapshot & clears lag
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/health-check", map[string]any{}); code != http.StatusOK {
		t.Fatalf("health-check = %d, want 200", code)
	}
	if primary.ha.Status().Sys != "healthy" {
		t.Fatalf("expected sys=healthy after catchup, got %s", primary.ha.Status().Sys)
	}

	// Drill failover: primary -> standby
	code, drillBody := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code != http.StatusOK {
		t.Fatalf("drill failover = %d (%v), want 200", code, drillBody)
	}
	st = primary.ha.Status()
	if st.Sys != "standby" || st.Role != "fenced" || st.Lease.Epoch != 2 || st.Lease.HolderID != wsID {
		t.Fatalf("after drill: sys=%s role=%s lease=%+v", st.Sys, st.Role, st.Lease)
	}
	// Step 4 MUST report standby's REAL connected nodes (0, NOT primary's stale 1!)
	if st.Failover.ReconnectedNodes != 0 {
		t.Fatalf("drill Step 4 fabricated reconnected_nodes=%d, want 0 (real standby count)", st.Failover.ReconnectedNodes)
	}

	// P0-1: Old primary MUST stop active runtime, disconnect remote tunnels, reject writes & nodeConnect with 503
	if primary.runtimeRunning.Load() {
		t.Fatalf("fenced old primary still running active runtime")
	}
	if primary.srv.herdr.OnlineRemoteCount() != 0 {
		t.Fatalf("fenced old primary did not disconnect remote nodes")
	}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split", "val": "bad"}); code != http.StatusServiceUnavailable || body["code"] != "ha_fenced" {
		t.Fatalf("fenced primary accepted business write: %d (%v), want 503 ha_fenced", code, body)
	}
	if code, _ := primary.doJSON(t, http.MethodGet, "/api/node/connect", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("fenced primary accepted nodeConnect: %d, want 503", code)
	}

	// P0-1: Promoted standby MUST have reloaded herd.db + auths devices, started runtime, and accept writes
	if standby.ha.Status().Role != "primary" || standby.ha.Status().Lease.Epoch != 2 {
		t.Fatalf("standby not promoted: %+v", standby.ha.Status())
	}
	standby.waitRuntimeRunning(t, true)
	standby.ha.mu.RLock()
	gotBefore := testKVGet(standby.ha.db, "biz_before_drill")
	standby.ha.mu.RUnlock()
	if gotBefore != "primary_v1" {
		t.Fatalf("promoted standby missing restored DB record: got %q, want primary_v1", gotBefore)
	}
	if standby.srv.auths.machineCount() != 1 {
		t.Fatalf("promoted standby did not reload paired devices from snapshot: count=%d, want 1", standby.srv.auths.machineCount())
	}

	// Write NEW business data on promoted standby (must survive failback!)
	if code, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{
		"key": "biz_on_standby",
		"val": "preserved_across_failback",
	}); code != http.StatusOK {
		t.Fatalf("promoted standby rejected business write: %d, want 200", code)
	}

	// Split-brain protections while standby holds lease:
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/warm/"+wsID, map[string]any{"name": "renamed", "url": standby.ts.URL}); code != http.StatusConflict {
		t.Fatalf("edit active standby under lease = %d, want 409", code)
	}
	if code, _ := primary.doJSON(t, http.MethodDelete, "/api/ha/warm/"+wsID, nil); code != http.StatusConflict {
		t.Fatalf("delete active standby under lease = %d, want 409", code)
	}
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/warm/active", map[string]any{"id": ""}); code != http.StatusConflict {
		t.Fatalf("disable active standby under lease = %d, want 409", code)
	}
	// Stale epoch & conflicting same-epoch action rejected; identical same-epoch replay is idempotent
	if _, err := standby.ha.PromoteLocal(1, "drill", "stale-hub", ""); err == nil {
		t.Fatalf("expected stale epoch promote rejection")
	}
	if _, err := standby.ha.PromoteLocal(2, "different-action", "standby-east", standby.ts.URL); err == nil {
		t.Fatalf("expected conflicting same-epoch action rejection")
	}
	if _, err := standby.ha.PromoteLocal(2, "drill", "standby-east", standby.ts.URL); err != nil {
		t.Fatalf("identical same-epoch promote replay failed: %v", err)
	}

	// P0-2: Restart role persistence — restarting standby with --standby MUST keep persisted "primary" role;
	// restarting fenced primary MUST stay "fenced" (NOT accept writes!).
	standby.ha.mu.RLock()
	standbyDB := standby.ha.db
	standby.ha.mu.RUnlock()
	restartedStandby := newHAManager(nil, standbyDB, standby.dir, HAOptions{Standby: true, PeerToken: peerTok})
	if restartedStandby.Role() != "primary" || !restartedStandby.ShouldRunActiveRuntime() {
		t.Fatalf("restarted promoted standby lost persisted primary role: role=%s", restartedStandby.Role())
	}
	primary.ha.mu.RLock()
	primaryDB := primary.ha.db
	primary.ha.mu.RUnlock()
	restartedPrimary := newHAManager(nil, primaryDB, primary.dir, HAOptions{PeerToken: peerTok})
	if restartedPrimary.Role() != "fenced" || restartedPrimary.AcceptsBusinessWrites() {
		t.Fatalf("restarted fenced primary wrongly reopened writes: role=%s", restartedPrimary.Role())
	}

	// P0-2: Failback (standby -> primary) with reverse snapshot sync preserves standby-era writes!
	code, fbBody := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
	if code != http.StatusOK {
		t.Fatalf("failback = %d (%v), want 200", code, fbBody)
	}
	st = primary.ha.Status()
	if st.Sys != "healthy" || st.Role != "primary" || st.Lease.Epoch != 3 || st.Lease.HolderID != "primary" {
		t.Fatalf("after failback: sys=%s role=%s lease=%+v", st.Sys, st.Role, st.Lease)
	}
	if standby.ha.Status().Role != "standby" || standby.ha.Status().Lease.Epoch != 3 {
		t.Fatalf("standby not demoted: %+v", standby.ha.Status())
	}
	if standby.runtimeRunning.Load() {
		t.Fatalf("demoted standby still running active runtime")
	}
	primary.waitRuntimeRunning(t, true)

	// Verify standby-era write was reverse-synced back into primary DB!
	primary.ha.mu.RLock()
	gotBack := testKVGet(primary.ha.db, "biz_on_standby")
	primary.ha.mu.RUnlock()
	if gotBack != "preserved_across_failback" {
		t.Fatalf("failback LOST standby-era write: got %q, want preserved_across_failback", gotBack)
	}
	// Primary accepts business writes again
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "post_fb", "val": "ok"}); code != http.StatusOK {
		t.Fatalf("primary post-failback write = %d, want 200", code)
	}
}

func TestHADrillLostPromoteResponseStaysFenced(t *testing.T) {
	peerTok := "lost-resp-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "primary-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-proxy", "standby-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	// Reverse proxy in front of standby that lets /api/ha/promote commit on standby,
	// then hijacks & drops the TCP response AND temporarily fails /api/ha/health!
	targetURL, _ := url.Parse(standby.ts.URL)
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	var dropPromoteResp atomic.Bool
	var failHealth atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/api/ha/health" || r.URL.Path == haSwitchPath && !dropPromoteResp.Load()) && failHealth.Load() {
			http.Error(w, "transient network partition", http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/api/ha/promote" && dropPromoteResp.CompareAndSwap(true, false) {
			// Forward to real standby so promotion ACTUALLY commits on standby.
			bodyBytes, _ := io.ReadAll(r.Body)
			fwd, _ := http.NewRequest(r.Method, standby.ts.URL+r.URL.RequestURI(), bytes.NewReader(bodyBytes))
			fwd.Header = r.Header.Clone()
			resp, err := http.DefaultClient.Do(fwd)
			if err == nil {
				resp.Body.Close()
			}
			// Now simulate response packet loss by hijacking & closing socket without writing response.
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, herr := hj.Hijack()
				if herr == nil {
					_ = conn.Close()
					return
				}
			}
			http.Error(w, "dropped", http.StatusBadGateway)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-proxy",
		"url":    proxy.URL,
		"enable": true,
	})
	if code != http.StatusOK {
		t.Fatalf("add standby via proxy = %d (%v)", code, res)
	}

	dropPromoteResp.Store(true)
	failHealth.Store(true)

	// Drill failover: promote commits on standby, response is lost, reconcile health also fails.
	// P0-2: Primary MUST stay fenced/uncertain and NEVER revert to active primary!
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code == http.StatusOK {
		t.Fatalf("expected error on lost promote response + failed reconcile, got 200")
	}
	if primary.ha.Role() != "fenced" || primary.ha.AcceptsBusinessWrites() {
		t.Fatalf("old primary UN-FENCED after lost promote response! role=%s accepts=%v", primary.ha.Role(), primary.ha.AcceptsBusinessWrites())
	}
	if standby.ha.Role() != "primary" {
		t.Fatalf("expected standby to have committed promotion, got role=%s", standby.ha.Role())
	}
	if wcode, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split", "val": "no"}); wcode != http.StatusServiceUnavailable {
		t.Fatalf("old primary accepted write after lost promote response: %d, want 503", wcode)
	}

	// Restore health channel -> idempotent retry reconciles cleanly to standby without bumping epoch!
	failHealth.Store(false)
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code != http.StatusOK {
		t.Fatalf("idempotent reconcile retry failed: %d", code)
	}
	st := primary.ha.Status()
	if st.Sys != "standby" || st.Role != "fenced" || st.Lease.Epoch != 2 {
		t.Fatalf("after reconcile: sys=%s role=%s epoch=%d", st.Sys, st.Role, st.Lease.Epoch)
	}
}

func TestHAFailbackReverseSyncFailureStaysFenced(t *testing.T) {
	peerTok := "fb-fail-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "primary-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-fb", "standby-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	targetURL, _ := url.Parse(standby.ts.URL)
	rp := httputil.NewSingleHostReverseProxy(targetURL)
	var failSnapshot atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sendsLastData(r) && failSnapshot.Load() {
			http.Error(w, "snapshot unavailable", http.StatusInternalServerError)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-fb",
		"url":    proxy.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code != http.StatusOK {
		t.Fatalf("drill = %d, want 200", code)
	}

	// Fail reverse snapshot pull during failback: primary MUST stay fenced (never drop standby writes)
	failSnapshot.Store(true)
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"}); code == http.StatusOK {
		t.Fatalf("failback succeeded despite failed reverse snapshot pull")
	}
	if primary.ha.Role() != "fenced" || primary.ha.AcceptsBusinessWrites() {
		t.Fatalf("primary reopened writes despite failed reverse sync! role=%s", primary.ha.Role())
	}
}

func TestHAConcurrentSnapshotAtomicityAndSymlinkRejection(t *testing.T) {
	peerTok := "atom-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-atom", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})
	snapBytes, err := primary.ha.buildConsistentDBSnapshot(context.Background())
	if err != nil {
		t.Fatalf("buildConsistentDBSnapshot: %v", err)
	}
	sum := sha256.Sum256(snapBytes)
	snapSHA := hex.EncodeToString(sum[:])

	if _, err := standby.ha.ReceiveSyncSnapshot(t.Context(), 1, 1, snapSHA, snapBytes); err == nil {
		t.Fatal("accepted a database-only snapshot without a Router generation")
	}

	// 1. Concurrent ReceiveSyncSnapshot under -race: strict monotonic seq, no shared temp collisions, no leftover .tmp-* files
	const workers = 8
	var wg sync.WaitGroup
	var okCount atomic.Int32
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		snap, _, err := primary.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(snap.path)
		snap.cleanup()
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := standby.ha.ReceiveSyncSnapshot(context.Background(), snap.epoch, snap.seq, snap.sha256, body)
			if err == nil {
				okCount.Add(1)
			} else if !strings.Contains(err.Error(), "stale snapshot sequence") {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent ReceiveSyncSnapshot unexpected error: %v", err)
	}
	if okCount.Load() < 1 {
		t.Fatalf("expected at least 1 concurrent ReceiveSyncSnapshot commit")
	}
	entries, err := os.ReadDir(filepath.Join(standby.dir, haStandbySubdir))
	if err != nil {
		t.Fatalf("readdir ha-standby: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file in ha-standby: %s", e.Name())
		}
	}
	if err := verifySQLiteQuickCheck(context.Background(), filepath.Join(standby.dir, haStandbySubdir, "herd.db.snap")); err != nil {
		t.Fatalf("final herd.db.snap failed quick_check: %v", err)
	}

	// 2. Concurrent commitColdBackupOnNode (bundle-v1) under -race: isolated generation atomic commit
	bundleBytes, _, err := primary.ha.buildColdBackupBundle(context.Background())
	if err != nil {
		t.Fatalf("buildColdBackupBundle: %v", err)
	}
	bSum := sha256.Sum256(bundleBytes)
	bSHA := hex.EncodeToString(bSum[:])
	nodeHome := t.TempDir()
	nodeSrv := &Server{home: nodeHome}

	errCh2 := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), nodeHome, haColdBundleFormat, bSHA, "hub-primary", bundleBytes); err != nil {
				errCh2 <- err
			}
		}()
	}
	wg.Wait()
	close(errCh2)
	for err := range errCh2 {
		t.Fatalf("concurrent commitColdBackupOnNode failed: %v", err)
	}
	coldDir := filepath.Join(nodeHome, haColdBackupDirName)
	coldEntries, _ := os.ReadDir(filepath.Join(coldDir, haColdGenerationsDirName))
	for _, e := range coldEntries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file in cold generations dir: %s", e.Name())
		}
	}
	restoreCheck := t.TempDir()
	if _, err := RestoreColdBackupDir(coldDir, restoreCheck); err != nil {
		t.Fatalf("RestoreColdBackupDir after concurrent commits failed: %v", err)
	}

	// 3. Symlinked ha-standby / .duomu-cold-backup target directory MUST be rejected
	evilBase := t.TempDir()
	evilTarget := t.TempDir()
	if err := os.Symlink(evilTarget, filepath.Join(evilBase, haColdBackupDirName)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), evilBase, haColdBundleFormat, bSHA, "hub-primary", bundleBytes); err == nil {
		t.Fatalf("commitColdBackupOnNode accepted symlinked .duomu-cold-backup directory")
	}

	// 4. Symlinked system HOME (/home -> /real-home) with real .duomu-cold-backup subdir MUST succeed
	outer := t.TempDir()
	realHome := filepath.Join(outer, "real-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}
	symHome := filepath.Join(outer, "sym-home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Fatalf("symlink symHome: %v", err)
	}
	if _, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), symHome, haColdBundleFormat, bSHA, "hub-primary", bundleBytes); err != nil {
		t.Fatalf("commitColdBackupOnNode failed under symlinked system HOME: %v", err)
	}
}

func TestHAOutagePromoteStandbyAutoFailoverAndNodeHubSync(t *testing.T) {
	peerTok := "outage-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-auto", "s-tok", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-auto.example.com",
		PeerToken:    peerTok,
	})

	// Pair a mock working node with NodeRoutes to test POST /api/node/ha/hubs push
	nodeDir := t.TempDir()
	nodeCfgPath := filepath.Join(nodeDir, "node.json")
	initCfgBytes, _ := json.Marshal(nodeConfig{
		Hub:   primary.ts.URL,
		Hubs:  []string{primary.ts.URL},
		Token: "node-tok-work-1",
	})
	if err := os.WriteFile(nodeCfgPath, initCfgBytes, 0o600); err != nil {
		t.Fatalf("write node.json: %v", err)
	}
	nodeSrv := &Server{
		home:          nodeDir,
		nodeConfigDir: nodeDir,
		nodeHubs:      []string{primary.ts.URL},
	}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()
	nodeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			var err error
			clone.URL, err = clone.URL.Parse(nodeTS.URL + req.URL.RequestURI())
			if err != nil {
				return nil, err
			}
			clone.RequestURI = ""
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	primary.addWorkingMachine("work-1", "work-1", "linux/amd64", true, nodeClient)

	// Add warm standby (pushes snapshot & distributes hub candidates to node)
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-auto",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}
	// Explicitly call PushHubCandidatesToNodes synchronously and verify node.json & live hubs updated!
	primary.ha.PushHubCandidatesToNodes(context.Background())
	gotHubs := nodeSrv.getNodeHubs()
	if len(gotHubs) != 2 || gotHubs[1] != standby.ts.URL {
		t.Fatalf("node live hubs not updated with standby: %v", gotHubs)
	}
	persistedBytes, err := os.ReadFile(nodeCfgPath)
	if err != nil {
		t.Fatalf("read node.json: %v", err)
	}
	var persistedNodeCfg nodeConfig
	if err := json.Unmarshal(persistedBytes, &persistedNodeCfg); err != nil {
		t.Fatalf("unmarshal node.json: %v", err)
	}
	if len(persistedNodeCfg.Hubs) != 2 || persistedNodeCfg.Hubs[1] != standby.ts.URL {
		t.Fatalf("node.json Hubs not persisted: %v", persistedNodeCfg.Hubs)
	}

	// Capture outage_promote_token from primary status while primary is still alive
	st := primary.ha.Status()
	if st.OutagePromoteToken == "" || st.StandbyURL != standby.ts.URL {
		t.Fatalf("missing outage_promote_token or standby_url in status: tok=%q url=%q", st.OutagePromoteToken, st.StandbyURL)
	}

	// 1. Outage promote rejects missing/wrong token (401)
	reqBad, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
	reqBad.Header.Set("X-Duomu-Outage-Token", "wrong-token")
	respBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("outage-promote bad tok: %v", err)
	}
	respBad.Body.Close()
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("outage-promote bad token = %d, want 401", respBad.StatusCode)
	}

	// 2. Outage promote rejects while primary is STILL ALIVE (409 primary_still_alive)
	reqAlive, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
	reqAlive.Header.Set("X-Duomu-Outage-Token", st.OutagePromoteToken)
	respAlive, err := http.DefaultClient.Do(reqAlive)
	if err != nil {
		t.Fatalf("outage-promote primary alive: %v", err)
	}
	respAlive.Body.Close()
	if respAlive.StatusCode != http.StatusConflict {
		t.Fatalf("outage-promote while primary alive = %d, want 409", respAlive.StatusCode)
	}

	// 3. Shut down primary -> without arbiter, outage-promote requires out_of_band_fenced: true
	primary.ts.Close()
	reqNoOOB, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
	reqNoOOB.Header.Set("X-Duomu-Outage-Token", st.OutagePromoteToken)
	respNoOOB, err := http.DefaultClient.Do(reqNoOOB)
	if err != nil {
		t.Fatalf("outage-promote without oob: %v", err)
	}
	respNoOOB.Body.Close()
	if respNoOOB.StatusCode != http.StatusConflict {
		t.Fatalf("outage-promote without arbiter or out_of_band_fenced = %d, want 409", respNoOOB.StatusCode)
	}

	standby.ha.claim.at -= haClaimQuiet // the primary was there long ago
	reqOK, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader(confirmed(takeoverTicket(t, standby.ts.URL, st.OutagePromoteToken))))
	reqOK.Header.Set("X-Duomu-Outage-Token", st.OutagePromoteToken)
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("outage-promote after primary down: %v", err)
	}
	var promoteOut map[string]any
	_ = json.NewDecoder(respOK.Body).Decode(&promoteOut)
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK || promoteOut["ok"] != true {
		t.Fatalf("outage-promote after primary down = %d (%v), want 200 ok=true", respOK.StatusCode, promoteOut)
	}
	if standby.ha.Role() != "primary" {
		t.Fatalf("standby did not become active primary after outage-promote: role=%s", standby.ha.Role())
	}
	standby.waitRuntimeRunning(t, true)

	// 4. Standby background auto-failover with exclusive lease arbiter & propagated grace_min=5
	var clockMu sync.Mutex
	sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return sharedNow
	}
	arbiterTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arbiterTS.Close()

	primary2 := newTestHAHub(t, "hub-primary-2", "p2", HAOptions{PeerToken: peerTok, LeaseURL: arbiterTS.URL})
	primary2.ha.nowFn = getNow
	if err := primary2.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary2 bootstrap arbiter lease: %v", err)
	}
	standby2 := newTestHAHub(t, "standby-2", "s2", HAOptions{
		Standby:    true,
		PrimaryURL: primary2.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbiterTS.URL,
	})
	standby2.ha.nowFn = getNow
	if code, _ := primary2.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 5}); code != http.StatusOK {
		t.Fatalf("set grace_min=5 = %d", code)
	}
	if code, _ := primary2.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-2",
		"url":    standby2.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby2 = %d", code)
	}
	primary2.ts.Close()

	// First failed tick starts outage timer, does not promote yet
	standby2.ha.standbyTickOnce(context.Background(), primary2.ts.URL)
	if standby2.ha.Role() != "standby" {
		t.Fatalf("standby2 promoted immediately before grace_min elapsed")
	}
	// Advance shared clock by 6 minutes (> grace_min=5 and > 2.5m lease TTL) -> next tick acquires arbiter lease & auto-promotes!
	clockMu.Lock()
	sharedNow = sharedNow.Add(6 * time.Minute)
	clockMu.Unlock()
	standby2.ha.standbyTickOnce(context.Background(), primary2.ts.URL)
	if standby2.ha.Role() != "primary" {
		t.Fatalf("standby2 did not auto-promote after grace_min: role=%s", standby2.ha.Role())
	}
	standby2.waitRuntimeRunning(t, true)
}

func TestHAColdBackupInitialScheduleBundleAndEmptyDirRestore(t *testing.T) {
	primary := newTestHAHub(t, "hub-primary", "tok-cold", HAOptions{PeerToken: "cold-peer-tok"})

	// Populate primary dataDir with token, ha_token, router/**, and ext/demo/config-secrets.json
	if err := os.WriteFile(filepath.Join(primary.dir, "token"), []byte("tok-cold\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "ha_token"), []byte("cold-peer-tok\n"), 0o600); err != nil {
		t.Fatalf("write ha_token: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(primary.dir, "router", "memory"), 0o700); err != nil {
		t.Fatalf("mkdir router: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "router", "handbook.md"), []byte("# Handbook\n"), 0o600); err != nil {
		t.Fatalf("write handbook: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "router", "memory", "note.md"), []byte("remember me\n"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(primary.dir, "ext", "demo"), 0o700); err != nil {
		t.Fatalf("mkdir ext: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "ext", "demo", "config-secrets.json"), []byte(`{"api_key":"demo"}`), 0o600); err != nil {
		t.Fatalf("write ext secret: %v", err)
	}
	must(t, writePrivate(filepath.Join(primary.dir, "ext", "small-model", "provider-secrets.json"), map[string]string{"prov": "key"}))
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "cold_k", "val": "cold_v"}); code != http.StatusOK {
		t.Fatalf("biz-write = %d", code)
	}

	// Set up symlinked HOME on cold backup node
	outer := t.TempDir()
	realHome := filepath.Join(outer, "real-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}
	symHome := filepath.Join(outer, "sym-home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	nodeSrv := &Server{home: symHome}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()

	nodeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			var err error
			clone.URL, err = clone.URL.Parse(nodeTS.URL + req.URL.RequestURI())
			if err != nil {
				return nil, err
			}
			clone.RequestURI = ""
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	// Bad node that returns HTTP 500 on /api/node/ping (must NOT record positive latency!)
	badNodeTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer badNodeTS.Close()
	badNodeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			var err error
			clone.URL, err = clone.URL.Parse(badNodeTS.URL + req.URL.RequestURI())
			if err != nil {
				return nil, err
			}
			clone.RequestURI = ""
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}

	primary.addWorkingMachine("work-online", "work-online", "darwin/arm64", true, nodeClient)
	primary.addWorkingMachine("work-500", "work-500", "linux/amd64", true, badNodeClient)
	primary.addWorkingMachine("work-offline", "work-offline", "linux/amd64", false, nil)

	// P1-7: RefreshNodeLatencies rejects 500 responses and evicts offline/revoked nodes
	primary.ha.RefreshNodeLatencies(context.Background())
	st := primary.ha.Status()
	var onlineMC, badMC, offlineMC *HAMachineLatency
	for i := range st.Machines {
		switch st.Machines[i].ID {
		case "work-online":
			onlineMC = &st.Machines[i]
		case "work-500":
			badMC = &st.Machines[i]
		case "work-offline":
			offlineMC = &st.Machines[i]
		}
	}
	if onlineMC == nil || !onlineMC.Online || onlineMC.LatencyMS < 1 {
		t.Fatalf("expected positive live RTT for online node, got %+v", onlineMC)
	}
	if badMC == nil || badMC.LatencyMS != 0 {
		t.Fatalf("HTTP 500 node must NOT report positive latency, got %+v", badMC)
	}
	if offlineMC == nil || offlineMC.Online || offlineMC.LatencyMS != 0 {
		t.Fatalf("expected 0 RTT for offline node, got %+v", offlineMC)
	}

	// P1-6: First-time PUT /api/ha/cold automatically triggers initial cold backup (no waiting 24h!)
	code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-online",
		"schedule":   "daily",
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/ha/cold = %d, want 200", code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if primary.ha.Status().Cold.LastOKAt != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	st = primary.ha.Status()
	if st.Cold.LastOKAt == nil || st.Cold.Overdue {
		t.Fatalf("first-time cold backup did not trigger initial snapshot automatically: %+v", st.Cold)
	}
	origLastOK := *st.Cold.LastOKAt

	// Verify complete restorable bundle files + 0600 permissions + current.json + generation manifest on node
	backupDir := filepath.Join(realHome, haColdBackupDirName)
	ptrBytes, err := os.ReadFile(filepath.Join(backupDir, haColdCurrentPointerName))
	if err != nil {
		t.Fatalf("read cold current.json: %v", err)
	}
	var ptr coldCurrentPointer
	if err := json.Unmarshal(ptrBytes, &ptr); err != nil || ptr.Generation == "" {
		t.Fatalf("invalid cold current.json: %v %+v", err, ptr)
	}
	genDir := filepath.Join(backupDir, haColdGenerationsDirName, ptr.Generation)
	for _, rel := range []string{"herd.db", "token", "ha_token", "router/handbook.md", "router/memory/note.md", "ext/demo/config-secrets.json", "manifest.json"} {
		fi, err := os.Stat(filepath.Join(genDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("cold backup generation missing %s: %v", rel, err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("cold backup file %s has overly broad permissions %o", rel, fi.Mode().Perm())
		}
	}

	// RestoreColdBackupDir into a brand-new empty directory and verify full Hub recovery!
	emptyRestoreDir := t.TempDir()
	if _, err := RestoreColdBackupDir(backupDir, emptyRestoreDir); err != nil {
		t.Fatalf("RestoreColdBackupDir: %v", err)
	}
	restoredDB, err := openDB(filepath.Join(emptyRestoreDir, "herd.db"))
	if err != nil {
		t.Fatalf("open restored herd.db: %v", err)
	}
	defer restoredDB.Close()
	if got := testKVGet(restoredDB, "cold_k"); got != "cold_v" {
		t.Fatalf("restored DB missing cold_k: got %q, want cold_v", got)
	}
	if b, err := os.ReadFile(filepath.Join(emptyRestoreDir, "router", "memory", "note.md")); err != nil || string(b) != "remember me\n" {
		t.Fatalf("restored router/memory/note.md mismatch: err=%v val=%q", err, string(b))
	}
	if b, err := os.ReadFile(filepath.Join(emptyRestoreDir, "ext", "demo", "config-secrets.json")); err != nil || string(b) != `{"api_key":"demo"}` {
		t.Fatalf("restored ext secret mismatch: err=%v val=%q", err, string(b))
	}

	keys := filepath.Join(emptyRestoreDir, "ext", "small-model", "provider-secrets.json")
	if b, err := os.ReadFile(keys); err != nil || string(b) != `{"prov":"key"}` {
		t.Errorf("restored small-model keys: %q %v", b, err)
	} else if fi, err := os.Stat(keys); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("restored small-model keys: %v %v", fi, err)
	}

	// Advance clock by 3 days: daily becomes overdue; switching to weekly preserves last_ok_at & clears overdue!
	primary.advance(72 * time.Hour)
	if !primary.ha.Status().Cold.Overdue {
		t.Fatalf("expected daily cold backup overdue after 72h")
	}
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-online",
		"schedule":   "weekly",
	}); code != http.StatusOK {
		t.Fatalf("switch cold schedule to weekly = %d, want 200", code)
	}
	st = primary.ha.Status()
	if st.Cold.LastOKAt == nil || !st.Cold.LastOKAt.Equal(origLastOK) {
		t.Fatalf("switching schedule lost historical last_ok_at: got %v want %v", st.Cold.LastOKAt, origLastOK)
	}
	if st.Cold.Overdue {
		t.Fatalf("expected 72h-old snapshot NOT overdue under weekly schedule")
	}

	// Offline cold target returns 503 without clobbering work-online history
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-offline",
		"schedule":   "daily",
	}); code != http.StatusOK {
		t.Fatalf("select offline machine = %d, want 200", code)
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/cold/snapshot", map[string]any{}); code != http.StatusServiceUnavailable {
		t.Fatalf("snapshot to offline machine = %d, want 503", code)
	}
	if rec, ok := primary.ha.Status().Cold.History["work-online"]; !ok || !rec.LastOKAt.Equal(origLastOK) {
		t.Fatalf("work-online cold history was clobbered: %+v", primary.ha.Status().Cold.History)
	}
}

func TestHAConcurrentPollEditCAS(t *testing.T) {
	peerTok := "cas-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})

	// Standby A: healthy initially, then blocks on health poll to simulate slow in-flight poll.
	pollStarted := make(chan struct{}, 1)
	releasePoll := make(chan struct{})
	var slowHealth atomic.Bool
	standbyA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ha/probe":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ready": true, "protocol": haProtocolVersion, "role": "standby", "name": "standby-a"})
		case haSwitchPath:
			writeJSON(w, http.StatusOK, haSwitchState{ID: "claim", Role: "standby", Epoch: 1})
		case haReleasePath:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case "/api/ha/sync/push":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case "/api/ha/health":
			if slowHealth.Load() {
				select {
				case pollStarted <- struct{}{}:
				default:
				}
				<-releasePoll
				http.Error(w, "stale-A-error", http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "standby", "synced": true, "sync_lag_sec": 0, "router": HARouterStatus{Supported: true, Verified: true}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer standbyA.Close()

	standbyB := newTestHAHub(t, "standby-b", "sb-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-a",
		"url":    standbyA.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standbyA = %d (%v)", code, res)
	}
	wsID := primary.ha.Status().ActiveWarmID

	// Start slow poll against standbyA
	slowHealth.Store(true)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		primary.ha.pollActiveStandbyOnce(context.Background())
	}()
	<-pollStarted

	// While poll is in-flight, update standby entry URL -> standbyB (bumps configVersion)
	if code, res := primary.doJSON(t, http.MethodPut, "/api/ha/warm/"+wsID, map[string]any{
		"name": "standby-b",
		"url":  standbyB.ts.URL,
	}); code != http.StatusOK {
		t.Fatalf("update standby -> standbyB = %d (%v)", code, res)
	}

	// Release slow poll -> its stale failure for standbyA MUST be discarded and NEVER taint standbyB!
	close(releasePoll)
	<-pollDone

	st := primary.ha.Status()
	if len(st.WarmStandbys) != 1 || st.WarmStandbys[0].URL != standbyB.ts.URL {
		t.Fatalf("standby URL lost: %+v", st.WarmStandbys)
	}
	if !st.WarmStandbys[0].Reachable || st.WarmStandbys[0].LastError != "" {
		t.Fatalf("stale poll from standbyA corrupted standbyB state: %+v", st.WarmStandbys[0])
	}
}

func TestHANodeFailoverHubCandidates(t *testing.T) {
	single := nodeConfig{Hub: "https://hub-a.example.com/"}
	got := single.hubCandidates()
	if len(got) != 1 || got[0] != "https://hub-a.example.com" {
		t.Fatalf("single hubCandidates = %v", got)
	}

	multi := nodeConfig{
		Hub:  "https://hub-a.example.com/",
		Hubs: []string{"https://hub-a.example.com", "https://hub-b.example.com/", "", "https://hub-b.example.com"},
	}
	got = multi.hubCandidates()
	if len(got) != 2 || got[0] != "https://hub-a.example.com" || got[1] != "https://hub-b.example.com" {
		t.Fatalf("multi hubCandidates = %v", got)
	}
}

func TestHAStandbyPullReplicationLoop(t *testing.T) {
	peerTok := "pull-loop-peer-token"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-pull", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		standby.ha.Run(ctx)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		standby.ha.mu.RLock()
		synced := !standby.ha.standbySyncAt.IsZero() && standby.ha.standbySnapPath != ""
		standby.ha.mu.RUnlock()
		if synced {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("standby Run loop did not exit on cancel")
	}

	standby.ha.mu.RLock()
	snapPath := standby.ha.standbySnapPath
	syncAt := standby.ha.standbySyncAt
	standby.ha.mu.RUnlock()
	if syncAt.IsZero() || snapPath == "" {
		t.Fatalf("standby failed to pull initial snapshot from primary")
	}
	if _, err := os.Stat(snapPath); err != nil {
		t.Fatalf("pulled snapshot file missing: %v", err)
	}
}

// ---------------------------------------------------------------- R2 Fault-Injection & Production Integration Regressions

func TestHAR2PartitionAndExclusiveLeaseNoSplitBrain(t *testing.T) {
	t.Run("partitionNoArbiterNeverSplitBrains", func(t *testing.T) {
		peerTok := "r2-part-no-arb"
		primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})

		// Proxy that simulates a network partition cutting standby -> primary reachability
		// while primary itself remains alive and serving clients.
		pURL, _ := url.Parse(primary.ts.URL)
		rp := httputil.NewSingleHostReverseProxy(pURL)
		var severed atomic.Bool
		partProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if severed.Load() {
				http.Error(w, "partition", http.StatusBadGateway)
				return
			}
			rp.ServeHTTP(w, r)
		}))
		defer partProxy.Close()

		standby := newTestHAHub(t, "standby-part", "s-tok", HAOptions{
			Standby:    true,
			PrimaryURL: partProxy.URL,
			PeerToken:  peerTok,
		})
		if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
			"name":   "standby-part",
			"url":    standby.ts.URL,
			"enable": true,
		}); code != http.StatusOK {
			t.Fatalf("add standby = %d (%v)", code, res)
		}
		outageTok := primary.ha.Status().OutagePromoteToken

		// Sever standby -> primary connectivity while keeping primary alive; advance standby clock 11m.
		severed.Store(true)
		standby.ha.standbyTickOnce(context.Background(), partProxy.URL)
		standby.advance(11 * time.Minute)
		standby.ha.standbyTickOnce(context.Background(), partProxy.URL)

		// Standby MUST NOT unilaterally auto-promote without an exclusive lease arbiter.
		if standby.ha.Role() != "standby" {
			t.Fatalf("standby split-brained without arbiter during partition: role=%s", standby.ha.Role())
		}
		// Unconfirmed outage-promote without out_of_band_fenced MUST also be rejected (409).
		req, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
		req.Header.Set("X-Duomu-Outage-Token", outageTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("outage-promote: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("unconfirmed outage-promote during partition = %d, want 409", resp.StatusCode)
		}

		// Verify NEVER two writers (primary accepts 200, standby rejects 503).
		pCode, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "p"})
		sCode, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "s"})
		if pCode == http.StatusOK && sCode == http.StatusOK {
			t.Fatalf("split-brain: both primary and standby accepted writes (200/200)")
		}
	})

	t.Run("partitionWithArbiterFencesOldPrimaryAndGuardsReentry", func(t *testing.T) {
		peerTok := "r2-part-arb"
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

		arbiterTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
		defer arbiterTS.Close()

		// Separate arbiter proxy for primary so we can simulate primary losing arbiter connectivity.
		arbURL, _ := url.Parse(arbiterTS.URL)
		arbRP := httputil.NewSingleHostReverseProxy(arbURL)
		var primaryCutFromArbiter atomic.Bool
		primaryArbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if primaryCutFromArbiter.Load() {
				http.Error(w, "arbiter unreachable", http.StatusBadGateway)
				return
			}
			arbRP.ServeHTTP(w, r)
		}))
		defer primaryArbProxy.Close()

		primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: primaryArbProxy.URL})
		primary.ha.nowFn = getNow
		// Before startup lease acquisition, primary MUST refuse business writes!
		if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "boot", "val": "no"}); code != http.StatusServiceUnavailable {
			t.Fatalf("primary accepted write before acquiring arbiter lease: %d, want 503", code)
		}
		if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
			t.Fatalf("primary initial arbiter acquire: %v", err)
		}
		if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "boot", "val": "ok"}); code != http.StatusOK {
			t.Fatalf("primary write after lease acquire = %d, want 200", code)
		}

		// Proxy between standby and primary so we can cut standby -> primary.
		pURL, _ := url.Parse(primary.ts.URL)
		pRP := httputil.NewSingleHostReverseProxy(pURL)
		var cutStandbyFromPrimary atomic.Bool
		standbyPrimaryProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cutStandbyFromPrimary.Load() {
				http.Error(w, "partition", http.StatusBadGateway)
				return
			}
			pRP.ServeHTTP(w, r)
		}))
		defer standbyPrimaryProxy.Close()

		standby := newTestHAHub(t, "standby-arb", "s-tok", HAOptions{
			Standby:    true,
			PrimaryURL: standbyPrimaryProxy.URL,
			PeerToken:  peerTok,
			LeaseURL:   arbiterTS.URL,
		})
		standby.ha.nowFn = getNow

		if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
			"name":   "standby-arb",
			"url":    standby.ts.URL,
			"enable": true,
		}); code != http.StatusOK {
			t.Fatalf("add standby = %d (%v)", code, res)
		}

		// Phase A: One-way partition cuts standby -> primary, but primary keeps renewing on arbiter.
		cutStandbyFromPrimary.Store(true)
		standby.ha.standbyTickOnce(context.Background(), standbyPrimaryProxy.URL)
		for i := 0; i < 4; i++ {
			advance(3 * time.Minute)
			if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
				t.Fatalf("primary lease renew step %d failed: %v", i, err)
			}
		}
		// 12 minutes passed (> 10m grace), but primary still holds arbiter lease -> standby MUST NOT promote!
		standby.ha.standbyTickOnce(context.Background(), standbyPrimaryProxy.URL)
		if standby.ha.Role() != "standby" {
			t.Fatalf("standby promoted while primary still held arbiter lease: role=%s", standby.ha.Role())
		}

		// Phase B: Primary now loses arbiter connectivity -> primary's 5m lease expires -> primary self-fences!
		primaryCutFromArbiter.Store(true)
		advance(6 * time.Minute)
		if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split", "val": "no"}); code != http.StatusServiceUnavailable {
			t.Fatalf("primary accepted write after lease TTL expired: %d, want 503", code)
		}
		_ = primary.ha.ArbitrateLeaseOnce(context.Background())
		if primary.ha.Role() != "fenced" || primary.runtimeRunning.Load() {
			t.Fatalf("primary did not self-fence after lease loss: role=%s running=%v", primary.ha.Role(), primary.runtimeRunning.Load())
		}

		// Because Phase A's auto-promote attempt failed arbitration while primary
		// still held the lease, P1-D one-strike rule keeps auto-promote paused on
		// this same snapshot copy rather than silently retrying on the next tick.
		standby.ha.standbyTickOnce(context.Background(), standbyPrimaryProxy.URL)
		if standby.ha.Role() != "standby" || standby.ha.Status().AutoWaitReason == "" {
			t.Fatalf("expected standby to stay paused after failed auto-promote attempt, got role=%s wait=%q", standby.ha.Role(), standby.ha.Status().AutoWaitReason)
		}

		// Manual outage-promote (backed by the exclusive lease arbiter, no OOB flag
		// needed) now acquires the expired arbiter lease and promotes cleanly!
		outageTok := primary.ha.OutagePromoteToken(peerTok)
		ticket := takeoverTicket(t, standby.ts.URL, outageTok)
		reqProm, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader(`{"action":"promote","ticket":"`+ticket+`"}`))
		reqProm.Header.Set("Content-Type", "application/json")
		reqProm.Header.Set("X-Duomu-Outage-Token", outageTok)
		respProm, err := http.DefaultClient.Do(reqProm)
		if err != nil {
			t.Fatalf("outage-promote after primary lease expired: %v", err)
		}
		_ = respProm.Body.Close()
		if respProm.StatusCode != http.StatusOK || standby.ha.Role() != "primary" || !standby.ha.AcceptsBusinessWrites() {
			t.Fatalf("standby failed to acquire lease & promote after primary lease expired: status=%d role=%s", respProm.StatusCode, standby.ha.Role())
		}
		if code, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "after_failover", "val": "standby_wins"}); code != http.StatusOK {
			t.Fatalf("promoted standby write = %d, want 200", code)
		}

		// Phase C: Old primary reconnects to arbiter and reboots (re-entry) -> MUST stay fenced!
		primaryCutFromArbiter.Store(false)
		primary.ha.mu.RLock()
		pDB := primary.ha.db
		primary.ha.mu.RUnlock()
		reentered := newHAManager(nil, pDB, primary.dir, HAOptions{PeerToken: peerTok, LeaseURL: primaryArbProxy.URL})
		reentered.nowFn = getNow
		if reentered.AcceptsBusinessWrites() {
			t.Fatalf("re-entered old primary accepted writes before arbitration")
		}
		_ = reentered.ArbitrateLeaseOnce(context.Background())
		if reentered.Role() != "fenced" || reentered.AcceptsBusinessWrites() {
			t.Fatalf("re-entered old primary failed to stay fenced: role=%s", reentered.Role())
		}
	})

	t.Run("oldPrimaryReentryWithoutArbiterArbitratesAgainstStandby", func(t *testing.T) {
		peerTok := "r2-reentry-2node"
		primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
		standby := newTestHAHub(t, "standby-2n", "s-tok", HAOptions{
			Standby:    true,
			PrimaryURL: primary.ts.URL,
			PeerToken:  peerTok,
		})
		if code, _ := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
			"name":   "standby-2n",
			"url":    standby.ts.URL,
			"enable": true,
		}); code != http.StatusOK {
			t.Fatalf("add standby = %d", code)
		}
		outageTok := primary.ha.Status().OutagePromoteToken

		// Simulate sudden power-off of primary (without running graceful fence!) and out-of-band standby promotion.
		primary.ts.Close()
		standby.ha.claim.at -= haClaimQuiet // the primary was there long ago
		req, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader(confirmed(takeoverTicket(t, standby.ts.URL, outageTok))))
		req.Header.Set("X-Duomu-Outage-Token", outageTok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("outage-promote: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("outage-promote = %d, want 200", resp.StatusCode)
		}

		// Old primary powers back on (reconstructs haManager from its disk state, which still said "primary"):
		// MUST boot requiring arbitration (AcceptsBusinessWrites() == false), then detect standby is primary and fence!
		primary.ha.mu.RLock()
		pDB := primary.ha.db
		primary.ha.mu.RUnlock()
		rebooted := newHAManager(nil, pDB, primary.dir, HAOptions{PeerToken: peerTok})
		if rebooted.AcceptsBusinessWrites() {
			t.Fatalf("rebooted old primary accepted writes before boot arbitration with standby!")
		}
		err = rebooted.ArbitrateLeaseOnce(context.Background())
		if !errors.Is(err, errHALeaseHeld) {
			t.Fatalf("boot arbitration expected errHALeaseHeld, got %v", err)
		}
		if rebooted.Role() != "fenced" || rebooted.AcceptsBusinessWrites() {
			t.Fatalf("rebooted old primary did not permanently fence after detecting promoted standby: role=%s", rebooted.Role())
		}
	})
}

func TestHAR2LatePullCannotOverwriteFinalPush(t *testing.T) {
	peerTok := "r2-late-pull-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-pull", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	// 1. Write "old" on primary and capture an in-flight pull response (seq=S1).
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "old"}); code != http.StatusOK {
		t.Fatalf("write old = %d", code)
	}
	stalePull, err := standby.ha.pullSnapshotFromPeer(context.Background(), primary.ts.URL, peerTok)
	if err != nil {
		t.Fatalf("pullSnapshotFromPeer: %v", err)
	}
	if stalePull.Seq == 0 {
		t.Fatalf("pull snapshot returned seq=0, expected monotonic positive seq")
	}

	// 2. Write "final" on primary and push final snapshot to standby (seq=S2 > S1).
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "final"}); code != http.StatusOK {
		t.Fatalf("write final = %d", code)
	}
	_, _, finalSeq, finalSHA, err := primary.ha.pushSnapshotToStandby(context.Background(), WarmStandby{
		ID:        "ws-1",
		Name:      "standby-pull",
		URL:       standby.ts.URL,
		PeerToken: peerTok,
	}, 1)
	if err != nil {
		t.Fatalf("pushSnapshotToStandby: %v", err)
	}
	if finalSeq <= stalePull.Seq {
		t.Fatalf("final push seq %d not > earlier pull seq %d", finalSeq, stalePull.Seq)
	}

	// 3. Deliver the late earlier pull (same epoch, lower seq) -> MUST be rejected!
	if _, err := standby.ha.ReceiveSyncSnapshot(context.Background(), stalePull.Epoch, stalePull.Seq, stalePull.SHA256, stalePull.Data); err == nil {
		t.Fatalf("late pull with older seq %d overwrote final push seq %d!", stalePull.Seq, finalSeq)
	}
	// Seq 0 MUST also be rejected!
	if _, err := standby.ha.ReceiveSyncSnapshot(context.Background(), stalePull.Epoch, 0, stalePull.SHA256, stalePull.Data); err == nil {
		t.Fatalf("seq=0 snapshot was not rejected!")
	}

	// 4. Promote with mismatched expectedSnapSHA MUST be rejected, while matching finalSHA succeeds and reads "final"!
	if _, err := standby.ha.PromoteLocalWithExpect(2, "drill", "standby-pull", standby.ts.URL, stalePull.SHA256, stalePull.Seq); !errors.Is(err, errHASnapMismatch) {
		t.Fatalf("promote with mismatched snapshot SHA returned %v, want errHASnapMismatch", err)
	}
	if _, err := standby.ha.PromoteLocalWithExpect(2, "drill", "standby-pull", standby.ts.URL, finalSHA, finalSeq); err != nil {
		t.Fatalf("promote with matching final snapshot failed: %v", err)
	}
	standby.ha.mu.RLock()
	got := testKVGet(standby.ha.db, "k")
	standby.ha.mu.RUnlock()
	if got != "final" {
		t.Fatalf("promoted standby read %q, want final (late pull corrupted snapshot!)", got)
	}
}

func TestHAR2FailbackCrashAfterReverseInstallResumesCleanly(t *testing.T) {
	peerTok := "r2-fb-crash-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "standby-fb", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-fb",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code != http.StatusOK {
		t.Fatalf("drill = %d (%v)", code, res)
	}
	if code, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{
		"key": "standby_tx",
		"val": "must_survive_crash",
	}); code != http.StatusOK {
		t.Fatalf("standby write = %d", code)
	}

	// Simulate failback Steps 1 & 2 right up to reverse DB install, then crash BEFORE Step 3 commits "primary"!
	ws := primary.ha.Status().WarmStandbys[0]
	nextEpoch := primary.ha.Status().Lease.Epoch + 1
	if err := primary.ha.callPeerJSONWithClient(context.Background(), primary.ha.httpClient, ws, http.MethodPut, ws.URL+"/api/ha/demote", map[string]any{
		"switch_id": standby.ha.claim.id,
		"epoch":     nextEpoch,
		"action":    "failback",
		"holder":    "hub-primary",
	}); err != nil {
		t.Fatalf("demote standby: %v", err)
	}
	pulled, err := primary.ha.pullSnapshotFromPeer(context.Background(), ws.URL, peerTok)
	if err != nil {
		t.Fatalf("pull reverse snapshot: %v", err)
	}
	revPath := filepath.Join(primary.dir, haStandbySubdir, "crash-rev.db")
	_ = os.MkdirAll(filepath.Dir(revPath), 0o700)
	if err := os.WriteFile(revPath, pulled.Data, 0o600); err != nil {
		t.Fatalf("write revPath: %v", err)
	}

	// Persist failback_installing in local journal, install standby's DB (which has standby's role="standby" in kv!),
	// then persist failback_installed and crash before Step 3!
	primary.ha.mu.Lock()
	primary.ha.cfg.Pending = &HATransition{
		Epoch:     nextEpoch,
		Action:    "failback",
		TargetID:  ws.ID,
		TargetURL: ws.URL,
		Holder:    "hub-primary",
		Stage:     "failback_installing",
	}
	if err := primary.ha.saveLocalStateLocked(); err != nil {
		primary.ha.mu.Unlock()
		t.Fatalf("saveLocalStateLocked installing: %v", err)
	}
	primary.ha.mu.Unlock()

	router, err := readHARouterSnapshot(t.Context(), revPath, pulled.Epoch, pulled.Seq)
	if err != nil {
		t.Fatal(err)
	}
	if err := router.loadOrigin(t.Context(), revPath); err != nil {
		t.Fatal(err)
	}
	if err := primary.srv.reloadWithRouterSnapshot(revPath, pulled.SHA256, router); err != nil {
		t.Fatalf("reloadWithRouterSnapshot: %v", err)
	}
	primary.ha.mu.Lock()
	primary.ha.cfg.Pending.Stage = "failback_installed"
	if err := primary.ha.saveLocalStateLocked(); err != nil {
		primary.ha.mu.Unlock()
		t.Fatalf("saveLocalStateLocked installed: %v", err)
	}
	reopenedDB := primary.ha.db
	primary.ha.mu.Unlock()

	// CRASH & RESTART: construct brand-new haManager on primary's dir + restored DB!
	restarted := newHAManager(primary.srv, reopenedDB, primary.dir, HAOptions{PeerToken: peerTok})
	restarted.nowFn = primary.ha.nowFn
	primary.srv.ha = restarted
	primary.ha = restarted

	if restarted.Role() != "fenced" {
		t.Fatalf("after crash post-reverse-install: role=%s, want fenced (MUST NOT revert to standby!)", restarted.Role())
	}
	restarted.mu.RLock()
	pend := restarted.cfg.Pending
	warmCount := len(restarted.cfg.WarmStandbys)
	restarted.mu.RUnlock()
	if pend == nil || pend.Action != "failback" || pend.Stage != "failback_installed" {
		t.Fatalf("after crash post-reverse-install: pending=%+v, want failback/failback_installed", pend)
	}
	if warmCount != 1 {
		t.Fatalf("after crash post-reverse-install: warm standbys lost (count=%d)", warmCount)
	}

	// Resuming failback completes cleanly from failback_installed -> primary, preserving standby_tx!
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"}); code != http.StatusOK {
		t.Fatalf("resume failback after crash = %d (%v), want 200", code, res)
	}
	if st := restarted.Status().Router; !st.Verified || st.ReadOnly || st.Digest != router.status.Digest {
		t.Fatalf("restored Router generation: %+v", st)
	}
	if restarted.Role() != "primary" || !restarted.AcceptsBusinessWrites() {
		t.Fatalf("resumed primary not active: role=%s accepts=%v", restarted.Role(), restarted.AcceptsBusinessWrites())
	}
	restarted.mu.RLock()
	got := testKVGet(restarted.db, "standby_tx")
	restarted.mu.RUnlock()
	if got != "must_survive_crash" {
		t.Fatalf("resumed primary lost standby_tx: got %q, want must_survive_crash", got)
	}
}

func TestHAR2FailedColdGenerationDoesNotPollutePrevious(t *testing.T) {
	primary := newTestHAHub(t, "hub-primary", "tok-cold-r2", HAOptions{PeerToken: "cold-r2-peer"})
	if err := os.MkdirAll(filepath.Join(primary.dir, "router"), 0o700); err != nil {
		t.Fatalf("mkdir router: %v", err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "router", "note.md"), []byte("gen1-note"), 0o600); err != nil {
		t.Fatalf("write note: %v", err)
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "gen_key", "val": "gen1_old"}); code != http.StatusOK {
		t.Fatalf("write gen1 = %d", code)
	}

	nodeHome := t.TempDir()
	nodeSrv := &Server{home: nodeHome}

	// Commit Generation 1 successfully.
	b1, _, err := primary.ha.buildColdBackupBundle(context.Background())
	if err != nil {
		t.Fatalf("build gen1 bundle: %v", err)
	}
	m1, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), nodeHome, haColdBundleFormat, "", "hub-primary", b1)
	if err != nil {
		t.Fatalf("commit gen1: %v", err)
	}

	// Mutate DB to gen2_new and build a Generation 2 bundle that contains valid herd.db ("gen2_new")
	// followed by a failing second entry (path traversal / conflict) so commit fails mid-generation!
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "gen_key", "val": "gen2_new"}); code != http.StatusOK {
		t.Fatalf("write gen2 = %d", code)
	}
	db2, err := primary.ha.buildConsistentDBSnapshot(context.Background())
	if err != nil {
		t.Fatalf("build db2: %v", err)
	}
	var badBuf bytes.Buffer
	gz := gzip.NewWriter(&badBuf)
	tw := tar.NewWriter(gz)
	// First entry: valid herd.db with "gen2_new"
	_ = tw.WriteHeader(&tar.Header{Name: "herd.db", Mode: 0o600, Size: int64(len(db2))})
	_, _ = tw.Write(db2)
	// Second entry: collides file "router/sub" with directory "router/sub/child.md" (simulates mid-commit failure!)
	_ = tw.WriteHeader(&tar.Header{Name: "router/sub", Mode: 0o600, Size: 3})
	_, _ = tw.Write([]byte("xxx"))
	_ = tw.WriteHeader(&tar.Header{Name: "router/sub/child.md", Mode: 0o600, Size: 3})
	_, _ = tw.Write([]byte("yyy"))
	_ = tw.Close()
	_ = gz.Close()

	if _, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), nodeHome, haColdBundleFormat, "", "hub-primary", badBuf.Bytes()); err == nil {
		t.Fatalf("expected mid-generation commit failure, got nil")
	}

	// Restore into an empty directory -> MUST still restore clean Generation 1 ("gen1_old", "gen1-note"),
	// NEVER leaking "gen2_new"!
	backupDir := filepath.Join(nodeHome, haColdBackupDirName)
	restoreDir := t.TempDir()
	restoredManifest, err := RestoreColdBackupDir(backupDir, restoreDir)
	if err != nil {
		t.Fatalf("RestoreColdBackupDir after failed gen2: %v", err)
	}
	if restoredManifest.Generation != m1.Generation {
		t.Fatalf("restored generation = %s, want %s", restoredManifest.Generation, m1.Generation)
	}
	rdb, err := openDB(filepath.Join(restoreDir, "herd.db"))
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer rdb.Close()
	if got := testKVGet(rdb, "gen_key"); got != "gen1_old" {
		t.Fatalf("failed gen2 polluted previous cold backup! restored gen_key=%q, want gen1_old", got)
	}
	if b, err := os.ReadFile(filepath.Join(restoreDir, "router", "note.md")); err != nil || string(b) != "gen1-note" {
		t.Fatalf("restored note.md mismatch: err=%v val=%q", err, string(b))
	}
}

func TestHAR2ProductionExtHostReloadAndNodeTunnelFenceRace(t *testing.T) {
	peerTok := "r2-exthost-tok"
	// Build real Super + real extHost on BOTH primary and standby!
	newProdHub := func(name, master string, opts HAOptions) (*Server, *haManager, *httptest.Server, string) {
		dir := t.TempDir()
		h := newHAHerdr(t, name)
		srv := &Server{herdr: h, token: master, dataDir: dir, home: dir}
		sup, err := openTestSuper(t, srv, dir)
		if err != nil {
			t.Fatalf("newSuper(%s): %v", name, err)
		}
		srv.setSuper(sup)
		srv.ext = newExtHost(srv, sup, dir)
		sup.wb.ext = srv.ext
		srv.auths = newAuth(sup.db, master)
		ha := newHAManager(srv, sup.db, dir, opts)
		srv.ha = ha
		mux := http.NewServeMux()
		srv.haRoutes(mux)
		ts := httptest.NewServer(srv.haLeaseGate(mux))
		t.Cleanup(func() {
			srv.stopActiveRuntime()
			ts.Close()
			if srv.sup != nil && srv.sup.db != nil {
				waitSearchBackfillEnd(t, srv.sup) // a snapshot may have replaced the Super opened above
				_ = srv.sup.db.Close()
			}
		})
		srv.publicURLs = []string{ts.URL}
		return srv, ha, ts, dir
	}

	pSrv, pHA, pTS, _ := newProdHub("hub-primary", "p-master", HAOptions{PeerToken: peerTok})
	sSrv, sHA, sTS, _ := newProdHub("standby-ext", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: pTS.URL,
		PeerToken:  peerTok,
	})

	// Enable workbench feature in primary's extHost (persisted in ext_settings kv).
	pSrv.ext.mu.Lock()
	pSrv.ext.sets[featureWorkbench] = ExtSetting{ID: featureWorkbench, Enabled: true}
	pSrv.ext.saveSetsLocked()
	pSrv.ext.mu.Unlock()

	if sSrv.ext.featureOn(featureWorkbench) {
		t.Fatalf("standby should initially have featureWorkbench disabled")
	}

	// Push snapshot from primary to standby and promote standby.
	_, _, seq, sha, err := pHA.pushSnapshotToStandby(context.Background(), WarmStandby{
		ID:        "ws-ext",
		Name:      "standby-ext",
		URL:       sTS.URL,
		PeerToken: peerTok,
	}, 1)
	if err != nil {
		t.Fatalf("push snapshot: %v", err)
	}
	if _, err := sHA.PromoteLocalWithExpect(2, "drill", "standby-ext", sTS.URL, sha, seq); err != nil {
		t.Fatalf("promote standby: %v", err)
	}

	// P1-1: Promoted standby's extHost in-memory sets MUST reflect enabled featureWorkbench!
	if !sSrv.ext.featureOn(featureWorkbench) {
		t.Fatalf("promoted standby extHost.sets was NOT reloaded from restored SQLite DB (featureWorkbench still disabled)")
	}

	// P1-1: Node tunnel attach race — simulate attach racing with fenceSelf under haWriteMu.
	pSrv.haWriteMu.RLock()
	// Hold RLock briefly while fenceSelf tries to acquire haWriteMu.Lock(); after fenceSelf completes,
	// any late attach checking AcceptsBusinessWrites() under haWriteMu.RLock() MUST see false and refuse attach.
	fenceDone := make(chan struct{})
	go func() {
		defer close(fenceDone)
		pHA.fenceSelf(3, "ws-ext", "standby-ext", "race test")
	}()
	time.Sleep(30 * time.Millisecond)
	pSrv.haWriteMu.RUnlock()
	<-fenceDone

	pSrv.haWriteMu.RLock()
	canAttach := pHA.AcceptsBusinessWrites()
	pSrv.haWriteMu.RUnlock()
	if canAttach {
		t.Fatalf("late nodeConnect check saw AcceptsBusinessWrites()=true after fenceSelf")
	}
	if pSrv.herdr.OnlineRemoteCount() != 0 {
		t.Fatalf("fenced primary still has attached remotes: %d", pSrv.herdr.OnlineRemoteCount())
	}
}

func TestHAR2InactiveStandbyAndManualGracePropagation(t *testing.T) {
	peerTok := "r2-policy-tok"
	var clockMu sync.Mutex
	sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return sharedNow
	}
	arbiterTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arbiterTS.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: arbiterTS.URL})
	primary.ha.nowFn = getNow
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary acquire arbiter lease: %v", err)
	}
	// Set primary to MANUAL (grace_min = 0) and add standbyA DISABLED (enable = false).
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 0}); code != http.StatusOK {
		t.Fatalf("set grace_min=0 = %d", code)
	}

	standbyA := newTestHAHub(t, "standby-a", "sa-tok", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-a.example.com",
		PeerToken:    peerTok,
		LeaseURL:     arbiterTS.URL,
	})
	standbyA.ha.nowFn = getNow
	standbyB := newTestHAHub(t, "standby-b", "sb-tok", HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-b.example.com",
		PeerToken:    peerTok,
		LeaseURL:     arbiterTS.URL,
	})
	standbyB.ha.nowFn = getNow

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-a",
		"url":    standbyA.ts.URL,
		"enable": false,
	}); code != http.StatusOK {
		t.Fatalf("add inactive standbyA = %d (%v)", code, res)
	}
	// StandbyA pulls from primary -> must see autoEligible=false and grace=0 (NOT default 10!).
	standbyA.ha.standbyTickOnce(context.Background(), primary.ts.URL)
	standbyA.ha.mu.RLock()
	aElig, aGrace := standbyA.ha.autoEligible, standbyA.ha.cfg.GraceMin
	standbyA.ha.mu.RUnlock()
	if aElig || aGrace != 0 {
		t.Fatalf("inactive standbyA got autoEligible=%v grace=%d, want false/0", aElig, aGrace)
	}

	// Now enable standbyA with grace=5 -> standbyA becomes eligible; then switch active to standbyB -> standbyA revoked!
	wsAID := primary.ha.Status().WarmStandbys[0].ID
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 5}); code != http.StatusOK {
		t.Fatalf("set grace=5 = %d", code)
	}
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/warm/active", map[string]any{"id": wsAID}); code != http.StatusOK {
		t.Fatalf("activate standbyA = %d", code)
	}
	standbyA.ha.mu.RLock()
	aElig, aGrace = standbyA.ha.autoEligible, standbyA.ha.cfg.GraceMin
	standbyA.ha.mu.RUnlock()
	if !aElig || aGrace != 5 {
		t.Fatalf("activated standbyA got autoEligible=%v grace=%d, want true/5", aElig, aGrace)
	}

	// Add & activate standbyB -> standbyA MUST be revoked (autoEligible=false, grace=0)!
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-b",
		"url":    standbyB.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add & enable standbyB = %d (%v)", code, res)
	}
	standbyA.ha.mu.RLock()
	aElig, aGrace = standbyA.ha.autoEligible, standbyA.ha.cfg.GraceMin
	standbyA.ha.mu.RUnlock()
	if aElig || aGrace != 0 {
		t.Fatalf("replaced standbyA was NOT revoked: autoEligible=%v grace=%d", aElig, aGrace)
	}
	standbyB.ha.mu.RLock()
	bElig, bGrace := standbyB.ha.autoEligible, standbyB.ha.cfg.GraceMin
	standbyB.ha.mu.RUnlock()
	if !bElig || bGrace != 5 {
		t.Fatalf("active standbyB got autoEligible=%v grace=%d, want true/5", bElig, bGrace)
	}

	// Shut down primary, advance clock 15 minutes -> revoked standbyA MUST NOT promote!
	primary.ts.Close()
	standbyA.ha.standbyTickOnce(context.Background(), primary.ts.URL)
	clockMu.Lock()
	sharedNow = sharedNow.Add(15 * time.Minute)
	clockMu.Unlock()
	standbyA.ha.standbyTickOnce(context.Background(), primary.ts.URL)
	if standbyA.ha.Role() != "standby" {
		t.Fatalf("revoked standbyA wrongly auto-promoted: role=%s", standbyA.ha.Role())
	}
}

func TestHAR2ProductionRoutesTwoOriginCORSPreflight(t *testing.T) {
	peerTok := "r2-cors-peer-tok"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})

	// Build standby mounted via REAL production Server.Routes() (with outer securityHeaders/compress/cors/haLeaseGate)!
	sDir := t.TempDir()
	sDB, err := openDB(filepath.Join(sDir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer sDB.Close()
	sSrv := &Server{
		herdr:   newHAHerdr(t, "standby-cors"),
		auths:   newAuth(sDB, "s-tok"),
		token:   "s-tok",
		dataDir: sDir,
		home:    sDir,
	}
	sHA := newHAManager(sSrv, sDB, sDir, HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-cors.example.com",
		PeerToken:    peerTok,
	})
	sSrv.ha = sHA
	sTS := httptest.NewServer(sSrv.Routes())
	defer sTS.Close()

	// Push initial snapshot so standby is promotable.
	if _, _, _, _, err := primary.ha.pushSnapshotToStandby(context.Background(), WarmStandby{
		ID:        "ws-cors",
		Name:      "standby-cors",
		URL:       sTS.URL,
		PeerToken: peerTok,
	}, 1); err != nil {
		t.Fatalf("push snapshot: %v", err)
	}
	outageTok := primary.ha.OutagePromoteToken(peerTok)
	primary.ts.Close()

	// 1. Cross-origin OPTIONS preflight from primary origin to standby origin through REAL Server.Routes()!
	primaryOrigin := "https://primary.example.com"
	optReq, _ := http.NewRequest(http.MethodOptions, sTS.URL+"/api/ha/outage-promote", nil)
	optReq.Header.Set("Origin", primaryOrigin)
	optReq.Header.Set("Access-Control-Request-Method", "POST")
	optReq.Header.Set("Access-Control-Request-Headers", "content-type, x-duomu-outage-token")
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("OPTIONS preflight: %v", err)
	}
	optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("OPTIONS /api/ha/outage-promote = %d, want 204", optResp.StatusCode)
	}
	if gotOrigin := optResp.Header.Get("Access-Control-Allow-Origin"); gotOrigin != primaryOrigin {
		t.Fatalf("preflight ACAO = %q, want %q", gotOrigin, primaryOrigin)
	}
	allowHdrs := strings.ToLower(optResp.Header.Get("Access-Control-Allow-Headers"))
	if !strings.Contains(allowHdrs, "x-duomu-outage-token") || !strings.Contains(allowHdrs, "content-type") {
		t.Fatalf("preflight Access-Control-Allow-Headers = %q, missing x-duomu-outage-token or content-type", allowHdrs)
	}

	// 2. Follow with actual cross-origin POST /api/ha/outage-promote carrying X-Duomu-Outage-Token!
	postReq, _ := http.NewRequest(http.MethodPost, sTS.URL+"/api/ha/outage-promote", strings.NewReader(confirmed(takeoverTicket(t, sTS.URL, outageTok))))
	postReq.Header.Set("Origin", primaryOrigin)
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("X-Duomu-Outage-Token", outageTok)
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("POST outage-promote: %v", err)
	}
	var out map[string]any
	_ = json.NewDecoder(postResp.Body).Decode(&out)
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK || out["ok"] != true {
		t.Fatalf("cross-origin POST /api/ha/outage-promote = %d (%v), want 200 ok=true", postResp.StatusCode, out)
	}
	if gotOrigin := postResp.Header.Get("Access-Control-Allow-Origin"); gotOrigin != primaryOrigin {
		t.Fatalf("POST ACAO = %q, want %q", gotOrigin, primaryOrigin)
	}
}

// ---------------------------------------------------------------- R3 Fault-Injection Regressions

func TestHAR3LeaseReplyDelayNoDualWrite(t *testing.T) {
	peerTok := "r3-delay-lease-tok"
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

	arbiterTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arbiterTS.Close()

	// Proxy in front of arbiter for primary: when delayNextReply is set, forwards
	// the request to arbiter (so arbiter grants TTL at T0), then advances clock
	// past arbiter's TTL BEFORE returning the HTTP 200 reply to old primary.
	arbURL, _ := url.Parse(arbiterTS.URL)
	var delayReplyBy atomic.Int64 // nanoseconds
	primaryArbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, arbURL.String()+r.URL.RequestURI(), bytes.NewReader(body))
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		if d := time.Duration(delayReplyBy.Swap(0)); d > 0 {
			advance(d)
		}
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBody)
	}))
	defer primaryArbProxy.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: primaryArbProxy.URL})
	primary.ha.nowFn = getNow
	// Use grace=0 -> TTL=30s on arbiter.
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary initial acquire: %v", err)
	}
	if code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/grace", map[string]any{"grace_min": 0}); code != http.StatusOK {
		t.Fatalf("set grace=0 = %d", code)
	}

	standby := newTestHAHub(t, "standby-delay", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbiterTS.URL,
	})
	standby.ha.nowFn = getNow
	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-delay",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}

	// Simulate delayed /renew reply: arbiter grants 30s TTL at T0, reply is delayed
	// by 31s (1s past arbiter expiry).
	delayReplyBy.Store(int64(31 * time.Second))
	_ = primary.ha.ArbitrateLeaseOnce(context.Background())

	// Arbiter lease expired 1s ago -> standby acquires lease and promotes to primary!
	if _, err := standby.ha.PromoteLocalWithExpect(2, "outage-promote", "standby-delay", standby.ts.URL, "", 0); err != nil {
		t.Fatalf("standby promote after arbiter lease expired: %v", err)
	}

	// Both hubs attempt business writes: old primary MUST be fenced (503), ONLY standby returns 200!
	pCode, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split", "val": "old"})
	sCode, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split", "val": "new"})
	if pCode == http.StatusOK && sCode == http.StatusOK {
		t.Fatalf("R3 P0-1 split-brain: delayed lease reply allowed dual writes (old=%d, new=%d)", pCode, sCode)
	}
	if pCode != http.StatusServiceUnavailable {
		t.Fatalf("old primary after delayed expired lease reply = %d, want 503", pCode)
	}
	if sCode != http.StatusOK {
		t.Fatalf("new primary write = %d, want 200", sCode)
	}
	if primary.ha.Role() != "fenced" || primary.runtimeRunning.Load() {
		t.Fatalf("old primary did not fence runtime on expired reply: role=%s running=%v", primary.ha.Role(), primary.runtimeRunning.Load())
	}

	// The old primary stops on its own before the arbiter gives the lease away.
	t.Run("stopsBeforeTheArbiterExpiresTheLease", func(t *testing.T) {
		p := newTestHAHub(t, "hub-margin", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: startLeaseArbiter(t, peerTok, getNow)})
		p.ha.nowFn = getNow
		ttl := p.ha.effectiveLeaseTTL(p.ha.cfg.GraceMin)
		if err := p.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		const lastMoment = time.Second // of the lease, as the arbiter counts it
		advance(ttl - leaseGuardMargin(ttl) - lastMoment)
		if code, _ := p.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "m", "val": "ok"}); code != http.StatusOK {
			t.Fatalf("write within the lease = %d, want 200", code)
		}
		advance(leaseGuardMargin(ttl)) // still a moment before the arbiter's end
		if code, _ := p.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "m", "val": "late"}); code != http.StatusServiceUnavailable {
			t.Fatalf("write just before the arbiter expires the lease = %d, want 503", code)
		}
	})

	// The next case renews its lease, which sets the timer anew, so it cannot tell.
	t.Run("theFirstLeaseSetsATimer", func(t *testing.T) {
		p := newTestHAHub(t, "hub-first", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: startLeaseArbiter(t, peerTok, nil)})
		if err := p.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		p.ha.mu.Lock()
		defer p.ha.mu.Unlock()
		if p.ha.leaseFenceTimer == nil || !p.ha.leaseFenceTimer.Stop() { // stopping it is the only way to ask
			t.Fatal("no timer is running after the first lease")
		}
	})

	// Without any request, a timer on the real clock does it. How long that takes
	// says more about the computer than about the hub, so only its result counts.
	t.Run("realTimerFencesRuntime", func(t *testing.T) {
		p := newTestHAHub(t, "hub-mono", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: startLeaseArbiter(t, peerTok, nil)})
		p.ha.nowFn = nil // real time.Now() with Go monotonic clock
		if err := p.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatalf("initial monotonic acquire: %v", err)
		}
		p.waitRuntimeRunning(t, true)
		if code, _ := p.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "m", "val": "ok"}); code != http.StatusOK {
			t.Fatalf("write while lease valid = %d, want 200", code)
		}

		p.ha.mu.Lock()
		p.ha.leaseTTLOverride = 250 * time.Millisecond
		p.ha.mu.Unlock()
		if err := p.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Logf("the short lease was over before its reply: %v", err)
		}
		waitFor(t, "the timer to fence the primary", func() bool { return p.ha.Role() == "fenced" })
		waitFor(t, "the runtime to stop", func() bool { return !p.runtimeRunning.Load() })
		if code, _ := p.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "m", "val": "late"}); code != http.StatusServiceUnavailable {
			t.Fatalf("write after pre-expiry timer = %d, want 503", code)
		}
	})
}

func startLeaseArbiter(t *testing.T, peerTok string, now func() time.Time) string {
	t.Helper()
	ts := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, now, t.TempDir()))
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestHAR3OutagePromoteServerGate(t *testing.T) {
	// Verifies real production Server.Routes() outage-promote gating in BOTH
	// no-arbiter (one-way partition) and arbiter modes.
	peerTok := "r3-oob-server-gate"
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok})

	// One-way partition proxy cutting standby -> primary while primary stays alive.
	pURL, _ := url.Parse(primary.ts.URL)
	pRP := httputil.NewSingleHostReverseProxy(pURL)
	var severed atomic.Bool
	partProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if severed.Load() {
			http.Error(w, "partition", http.StatusBadGateway)
			return
		}
		pRP.ServeHTTP(w, r)
	}))
	defer partProxy.Close()

	// Real production Server.Routes() standby WITHOUT arbiter.
	sDir := t.TempDir()
	sDB, err := openDB(filepath.Join(sDir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer sDB.Close()
	sSrv := &Server{
		herdr:   newHAHerdr(t, "standby-oob"),
		auths:   newAuth(sDB, "s-tok"),
		token:   "s-tok",
		dataDir: sDir,
		home:    sDir,
	}
	sHA := newHAManager(sSrv, sDB, sDir, HAOptions{
		Standby:      true,
		PrimaryURL:   partProxy.URL,
		AdvertiseURL: "https://standby-oob.example.com",
		PeerToken:    peerTok,
	})
	sSrv.ha = sHA
	sTS := httptest.NewServer(sSrv.Routes())
	defer sTS.Close()

	if _, _, _, _, err := primary.ha.pushSnapshotToStandby(context.Background(), WarmStandby{
		ID:        "ws-oob",
		Name:      "standby-oob",
		URL:       sTS.URL,
		PeerToken: peerTok,
	}, 1); err != nil {
		t.Fatalf("push snapshot: %v", err)
	}
	outageTok := primary.ha.OutagePromoteToken(peerTok)
	severed.Store(true)

	// 1. No-arbiter mode: request WITHOUT out_of_band_fenced:true MUST be rejected (409) -> no split-brain!
	req, _ := http.NewRequest(http.MethodPost, sTS.URL+"/api/ha/outage-promote", strings.NewReader(`{"action":"promote"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Duomu-Outage-Token", outageTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST outage-promote: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("no-arbiter outage-promote without out_of_band_fenced = %d, want 409", resp.StatusCode)
	}
	if sHA.AcceptsBusinessWrites() {
		t.Fatalf("standby opened writes despite 409 rejection")
	}

	// 2. Arbiter mode: while primary holds valid lease, outage-promote (even with out_of_band_fenced:true)
	// MUST be rejected by arbiter; once primary lease expires, request WITHOUT out_of_band_fenced succeeds!
	var clockMu sync.Mutex
	sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return sharedNow }
	arbTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arbTS.Close()

	pArb := newTestHAHub(t, "hub-arb-p", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: arbTS.URL})
	pArb.ha.nowFn = getNow
	if err := pArb.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("pArb acquire: %v", err)
	}
	if !pArb.ha.Status().HasArbiter {
		t.Fatalf("expected Status().HasArbiter=true when LeaseURL is configured")
	}

	sDir2 := t.TempDir()
	sDB2, err := openDB(filepath.Join(sDir2, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer sDB2.Close()
	sSrv2 := &Server{
		herdr:   newHAHerdr(t, "standby-arb-oob"),
		auths:   newAuth(sDB2, "s-tok"),
		token:   "s-tok",
		dataDir: sDir2,
		home:    sDir2,
	}
	sHA2 := newHAManager(sSrv2, sDB2, sDir2, HAOptions{
		Standby:      true,
		PrimaryURL:   partProxy.URL,
		AdvertiseURL: "https://standby-arb-oob.example.com",
		PeerToken:    peerTok,
		LeaseURL:     arbTS.URL,
	})
	sHA2.nowFn = getNow
	sSrv2.ha = sHA2
	sTS2 := httptest.NewServer(sSrv2.Routes())
	defer sTS2.Close()

	if _, _, _, _, err := pArb.ha.pushSnapshotToStandby(context.Background(), WarmStandby{
		ID:        "ws-arb2",
		Name:      "standby-arb-oob",
		URL:       sTS2.URL,
		PeerToken: peerTok,
	}, 1); err != nil {
		t.Fatalf("push snapshot to sTS2: %v", err)
	}

	// Primary still holds lease -> arbiter MUST reject outage-promote even if out_of_band_fenced:true!
	outageTok2 := pArb.ha.OutagePromoteToken(peerTok)
	req2, _ := http.NewRequest(http.MethodPost, sTS2.URL+"/api/ha/outage-promote", strings.NewReader(confirmed(takeoverTicket(t, sTS2.URL, outageTok2))))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Duomu-Outage-Token", pArb.ha.OutagePromoteToken(peerTok))
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("arbiter outage-promote while held: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode == http.StatusOK {
		t.Fatalf("arbiter standby promoted while primary still held lease (HTTP 200)")
	}

	// Advance clock past primary's 5m lease -> arbiter grants lease WITHOUT out_of_band_fenced!
	clockMu.Lock()
	sharedNow = sharedNow.Add(6 * time.Minute)
	clockMu.Unlock()
	req3, _ := http.NewRequest(http.MethodPost, sTS2.URL+"/api/ha/outage-promote", strings.NewReader(`{"action":"promote","ticket":"`+takeoverTicket(t, sTS2.URL, outageTok2)+`"}`))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("X-Duomu-Outage-Token", pArb.ha.OutagePromoteToken(peerTok))
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("arbiter outage-promote after expiry: %v", err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("arbiter outage-promote after expiry without out_of_band_fenced = %d, want 200", resp3.StatusCode)
	}
	// A retry after a lost response must leave the arbiter and local epochs aligned.
	before := sHA2.Status().Lease
	retry, err := http.NewRequest(http.MethodPost, sTS2.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	retry.Header = req3.Header.Clone()
	retryResp, err := http.DefaultClient.Do(retry)
	if err != nil {
		t.Fatal(err)
	}
	defer retryResp.Body.Close()
	var result struct {
		OK    bool    `json:"ok"`
		Lease HALease `json:"lease"`
	}
	if err := json.NewDecoder(retryResp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if retryResp.StatusCode != http.StatusOK || !result.OK || result.Lease != before || sHA2.Status().Lease != before {
		t.Fatalf("retry status=%d response=%+v lease=%+v want %+v", retryResp.StatusCode, result, sHA2.Status().Lease, before)
	}
	if err := sHA2.ArbitrateLeaseOnce(context.Background()); err != nil || !sHA2.AcceptsBusinessWrites() {
		t.Fatalf("lease renewal after retry: %v, role=%s", err, sHA2.Role())
	}
}

func TestHAPromotionRequiresStandby(t *testing.T) {
	h := newTestHAHub(t, "local", "master", HAOptions{PeerToken: "peer"})
	for _, role := range []string{"primary", "fenced"} {
		if role == "fenced" {
			h.ha.fenceSelf(2, "other", "other", "test")
		}
		before := h.ha.Status().Lease
		if _, err := h.ha.PromoteLocal(before.Epoch+1, "promote", "local", h.ts.URL); err == nil {
			t.Fatalf("%s accepted higher epoch", role)
		}
		if role == "fenced" {
			req := httptest.NewRequest(http.MethodPost, "/api/ha/outage-promote", strings.NewReader(`{"out_of_band_fenced":true}`))
			req.Header.Set("X-Duomu-Outage-Token", h.ha.OutagePromoteToken(h.peerToken))
			w := httptest.NewRecorder()
			h.srv.haOutagePromote(w, req)
			if w.Code != http.StatusConflict {
				t.Fatalf("fenced outage promotion returned %d, want 409", w.Code)
			}
		}
		if h.ha.Role() != role || h.ha.Status().Lease != before {
			t.Fatalf("promotion changed %s lease: %+v", role, h.ha.Status().Lease)
		}
	}
}

func TestHAR3RevokingUnreachableStandbyBlocksAutoPromote(t *testing.T) {
	testRevoke(t, "standby")
}

func TestHAR3ColdBackupMirrorFailureConsistentCommit(t *testing.T) {
	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{})
	nodeHome := t.TempDir()
	nodeSrv := &Server{home: nodeHome}

	// Generation 1 succeeds cleanly.
	testKVSet(primary.ha.db, "cold_gen", "v1")
	b1, _, err := primary.ha.buildColdBackupBundle(context.Background())
	if err != nil {
		t.Fatalf("build bundle v1: %v", err)
	}
	m1, _, err := nodeSrv.commitColdBackupOnNode(context.Background(), nodeHome, haColdBundleFormat, "", "hub-primary", b1)
	if err != nil {
		t.Fatalf("commit v1: %v", err)
	}

	// Replace top-level mirror manifest.json with a directory to force mirror write failure.
	backupDir := filepath.Join(nodeHome, haColdBackupDirName)
	mirrorPath := filepath.Join(backupDir, "manifest.json")
	if err := os.Remove(mirrorPath); err != nil {
		t.Fatalf("remove mirror manifest: %v", err)
	}
	if err := os.Mkdir(mirrorPath, 0o700); err != nil {
		t.Fatalf("mkdir mirror path: %v", err)
	}

	// Generation 2 commit: caller receipt and RestoreColdBackupDir MUST agree!
	testKVSet(primary.ha.db, "cold_gen", "v2")
	b2, _, err := primary.ha.buildColdBackupBundle(context.Background())
	if err != nil {
		t.Fatalf("build bundle v2: %v", err)
	}
	m2, _, commitErr := nodeSrv.commitColdBackupOnNode(context.Background(), nodeHome, haColdBundleFormat, "", "hub-primary", b2)

	restoreDir := t.TempDir()
	restoredManifest, rerr := RestoreColdBackupDir(backupDir, restoreDir)
	if rerr != nil {
		t.Fatalf("RestoreColdBackupDir: %v", rerr)
	}
	rdb, err := openDB(filepath.Join(restoreDir, "herd.db"))
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer rdb.Close()
	gotVal := testKVGet(rdb, "cold_gen")

	if commitErr != nil {
		if gotVal != "v1" || restoredManifest.Generation != m1.Generation {
			t.Fatalf("R3 P1-2 divergence: commit returned error (%v) yet restore loaded generation %s (val=%q) instead of %s (v1)",
				commitErr, restoredManifest.Generation, gotVal, m1.Generation)
		}
	} else {
		if gotVal != "v2" || restoredManifest.Generation != m2.Generation {
			t.Fatalf("R3 P1-2 divergence: commit succeeded (%s) yet restore loaded %s (val=%q)",
				m2.Generation, restoredManifest.Generation, gotVal)
		}
		if m2.MirrorWarning == "" {
			t.Fatalf("expected non-empty MirrorWarning when top-level manifest.json mirror failed")
		}
	}
}

func TestHAR3FailbackAfterOutageAutoFailover(t *testing.T) {
	peerTok := "r3-failback-outage-tok"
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

	arbiterTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
	defer arbiterTS.Close()

	arbURL, _ := url.Parse(arbiterTS.URL)
	arbRP := httputil.NewSingleHostReverseProxy(arbURL)
	var cutPrimaryFromArbiter atomic.Bool
	primaryArbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cutPrimaryFromArbiter.Load() {
			http.Error(w, "arbiter unreachable", http.StatusBadGateway)
			return
		}
		arbRP.ServeHTTP(w, r)
	}))
	defer primaryArbProxy.Close()

	primary := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: peerTok, LeaseURL: primaryArbProxy.URL})
	primary.ha.nowFn = getNow
	if err := primary.ha.ArbitrateLeaseOnce(context.Background()); err != nil {
		t.Fatalf("primary acquire lease: %v", err)
	}

	pURL, _ := url.Parse(primary.ts.URL)
	pRP := httputil.NewSingleHostReverseProxy(pURL)
	var cutStandbyFromPrimary atomic.Bool
	sbPrimaryProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cutStandbyFromPrimary.Load() {
			http.Error(w, "partition", http.StatusBadGateway)
			return
		}
		pRP.ServeHTTP(w, r)
	}))
	defer sbPrimaryProxy.Close()

	standby := newTestHAHub(t, "standby-fb", "s-tok", HAOptions{
		Standby:    true,
		PrimaryURL: sbPrimaryProxy.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbiterTS.URL,
	})
	standby.ha.nowFn = getNow
	const note = "router/memory/note.md"
	const conflict = "router/memory/conflict.md"
	writeTestFile(t, primary.dir, note, []byte("initial"))
	writeTestFile(t, primary.dir, conflict, []byte("shared"))

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-fb",
		"url":    standby.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby = %d (%v)", code, res)
	}

	// Simulate outage: primary loses arbiter & self-fences (remains at epoch 1),
	// standby observes 11m outage and auto-promotes via arbiter to epoch 2.
	cutPrimaryFromArbiter.Store(true)
	cutStandbyFromPrimary.Store(true)
	standby.ha.standbyTickOnce(context.Background(), sbPrimaryProxy.URL)
	advance(6 * time.Minute)
	_ = primary.ha.ArbitrateLeaseOnce(context.Background())
	if primary.ha.Role() != "fenced" {
		t.Fatalf("expected primary fenced after arbiter outage, got %s", primary.ha.Role())
	}
	advance(5 * time.Minute)
	standby.ha.standbyTickOnce(context.Background(), sbPrimaryProxy.URL)
	if standby.ha.Role() != "primary" {
		t.Fatalf("expected standby auto-promoted to primary, got %s", standby.ha.Role())
	}

	// There was no orderly checkpoint on the old primary. Failback must
	// use the exact manifest that the standby actually installed.
	if err := os.Remove(filepath.Join(standby.dir, note)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, primary.dir, conflict, []byte("offline-primary"))
	writeTestFile(t, standby.dir, conflict, []byte("standby-edit"))
	// Standby accepts business writes during outage takeover.
	if code, _ := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{
		"key": "outage_write",
		"val": "from_standby_epoch2",
	}); code != http.StatusOK {
		t.Fatalf("standby write during takeover = %d, want 200", code)
	}

	// Network recovers! Also inject a pre-existing stale conflicting Pending{Epoch: 2}
	// to verify retry reconciliation never loops on a conflicting epoch.
	cutPrimaryFromArbiter.Store(false)
	cutStandbyFromPrimary.Store(false)
	primary.ha.mu.Lock()
	target := primary.ha.activeWarmLocked()
	primary.ha.cfg.Pending = &HATransition{
		Epoch:     2,
		Action:    "failback",
		TargetID:  target.ID,
		TargetURL: target.URL,
		Stage:     "failback_uncertain",
	}
	_ = primary.ha.saveLocalStateLocked()
	primary.ha.mu.Unlock()

	if code, res := primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"}); code != http.StatusOK {
		t.Fatalf("R3 P1-3: failback after outage auto-failover failed = %d (%v)", code, res)
	}
	if primary.ha.Role() != "primary" || !primary.ha.AcceptsBusinessWrites() {
		t.Fatalf("primary did not reclaim active role: role=%s writes=%v", primary.ha.Role(), primary.ha.AcceptsBusinessWrites())
	}
	if standby.ha.Role() != "standby" {
		t.Fatalf("standby did not demote on failback: role=%s", standby.ha.Role())
	}
	primary.ha.mu.RLock()
	pDB := primary.ha.db
	pEpoch := primary.ha.cfg.Lease.Epoch
	primary.ha.mu.RUnlock()
	if pEpoch < 3 {
		t.Fatalf("expected failback epoch >= 3, got %d", pEpoch)
	}
	if _, err := os.Stat(filepath.Join(primary.dir, note)); !os.IsNotExist(err) {
		t.Fatalf("resurrected a deletion on failback: %v", err)
	}
	checkHandoverFile(t, primary.dir, conflict, []byte("standby-edit"))
	checkHandoverFile(t, primary.dir, "router/"+routerConflictPath("memory/conflict.md", uploadDigest([]byte("offline-primary"))), []byte("offline-primary"))
	if got := testKVGet(pDB, "outage_write"); got != "from_standby_epoch2" {
		t.Fatalf("failback lost standby-era write: got %q, want from_standby_epoch2", got)
	}
}
