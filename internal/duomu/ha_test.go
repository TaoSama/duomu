package duomu

import (
	"bytes"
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
	srv            *Server
	ha             *haManager
	mux            *http.ServeMux
	ts             *httptest.Server
	dir            string
	token          string
	peerToken      string
	nowVal         time.Time
	runtimeStarts  atomic.Int32
	runtimeStops   atomic.Int32
	runtimeRunning atomic.Bool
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

func newTestHAHub(t *testing.T, name, masterToken string, opts HAOptions) *testHAHub {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() {
		// Close whichever DB is currently active on haManager.
		if db != nil {
			_ = db.Close()
		}
	})

	h := &Herdr{
		local:  &Machine{ID: "", Name: name, Local: true, Online: true},
		remote: map[string]*Machine{},
	}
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
		srv:       srv,
		ha:        ha,
		dir:       dir,
		token:     masterToken,
		peerToken: ha.PeerToken(),
		nowVal:    baseNow,
	}
	t.Cleanup(func() {
		ha.mu.RLock()
		curDB := ha.db
		ha.mu.RUnlock()
		if curDB != nil && curDB != db {
			_ = curDB.Close()
		}
	})
	ha.nowFn = func() time.Time { return th.nowVal }
	srv.ha = ha
	srv.setHARuntimeFactory(context.Background(), func(rctx context.Context) {
		th.runtimeStarts.Add(1)
		th.runtimeRunning.Store(true)
		go func() {
			<-rctx.Done()
			th.runtimeRunning.Store(false)
			th.runtimeStops.Add(1)
		}()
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
		ha.mu.RLock()
		curDB := ha.db
		ha.mu.RUnlock()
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
		CreatedAt: h.nowVal,
		LastSeen:  h.nowVal,
	}
	h.srv.auths.mu.Lock()
	h.srv.auths.devices[hash] = dev
	h.srv.auths.dirty = true
	h.srv.auths.rev++
	h.srv.auths.mu.Unlock()
	h.srv.auths.save()

	h.srv.herdr.mu.Lock()
	h.srv.herdr.remote[id] = &Machine{
		ID:      id,
		Name:    name,
		OS:      osName,
		Online:  online,
		Version: version,
		client:  nodeClient,
	}
	h.srv.herdr.mu.Unlock()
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
	primary.ha.cfg.WarmStandbys[0].SyncLagSec = 25
	primary.ha.mu.Unlock()
	if primary.ha.Status().Sys != "lagging" {
		t.Fatalf("expected sys=lagging when sync_lag_sec=25, got %s", primary.ha.Status().Sys)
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
	if !standby.runtimeRunning.Load() {
		t.Fatalf("promoted standby did not start active runtime")
	}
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
	if !primary.runtimeRunning.Load() {
		t.Fatalf("reclaimed primary did not restart active runtime")
	}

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
		if r.URL.Path == "/api/ha/health" && failHealth.Load() {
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
		if r.URL.Path == "/api/ha/sync/snapshot" && failSnapshot.Load() {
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

	// 1. Concurrent ReceiveSyncSnapshot under -race: no shared temp collisions, no leftover .tmp-* files
	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(seq uint64) {
			defer wg.Done()
			_, err := standby.ha.ReceiveSyncSnapshot(context.Background(), 1, 0, snapSHA, snapBytes)
			if err != nil {
				errCh <- err
			}
		}(uint64(i + 1))
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent ReceiveSyncSnapshot failed: %v", err)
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

	// 2. Concurrent commitColdBackupOnNode (bundle-v1) under -race: serialized atomic commit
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
	coldEntries, _ := os.ReadDir(coldDir)
	for _, e := range coldEntries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leftover temp file in cold backup dir: %s", e.Name())
		}
	}
	if err := verifySQLiteQuickCheck(context.Background(), filepath.Join(coldDir, "herd.db")); err != nil {
		t.Fatalf("cold herd.db failed quick_check: %v", err)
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

	// 3. Shut down primary -> direct standby outage-promote succeeds (200) & loads DB!
	primary.ts.Close()
	reqOK, _ := http.NewRequest(http.MethodPost, standby.ts.URL+"/api/ha/outage-promote", strings.NewReader("{}"))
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
	if standby.ha.Role() != "primary" || !standby.runtimeRunning.Load() {
		t.Fatalf("standby did not become active primary after outage-promote: role=%s running=%v", standby.ha.Role(), standby.runtimeRunning.Load())
	}

	// 4. Standby background auto-failover after grace_min minutes when primary stays down
	primary2 := newTestHAHub(t, "hub-primary-2", "p2", HAOptions{PeerToken: peerTok})
	standby2 := newTestHAHub(t, "standby-2", "s2", HAOptions{
		Standby:    true,
		PrimaryURL: primary2.ts.URL,
		PeerToken:  peerTok,
	})
	if code, _ := primary2.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name":   "standby-2",
		"url":    standby2.ts.URL,
		"enable": true,
	}); code != http.StatusOK {
		t.Fatalf("add standby2 = %d", code)
	}
	standby2.ha.mu.Lock()
	standby2.ha.cfg.GraceMin = 5
	standby2.ha.mu.Unlock()
	primary2.ts.Close()

	// First failed tick starts outage timer, does not promote yet
	standby2.ha.standbyTickOnce(context.Background(), primary2.ts.URL)
	if standby2.ha.Role() != "standby" {
		t.Fatalf("standby2 promoted immediately before grace_min elapsed")
	}
	// Advance clock by 6 minutes (> grace_min=5) -> next tick auto-promotes!
	standby2.nowVal = standby2.nowVal.Add(6 * time.Minute)
	standby2.ha.standbyTickOnce(context.Background(), primary2.ts.URL)
	if standby2.ha.Role() != "primary" || !standby2.runtimeRunning.Load() {
		t.Fatalf("standby2 did not auto-promote after grace_min: role=%s running=%v", standby2.ha.Role(), standby2.runtimeRunning.Load())
	}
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

	// Verify complete restorable bundle files + 0600 permissions + manifest.json on node
	backupDir := filepath.Join(realHome, haColdBackupDirName)
	for _, rel := range []string{"herd.db", "token", "ha_token", "router/handbook.md", "router/memory/note.md", "ext/demo/config-secrets.json", "manifest.json"} {
		fi, err := os.Stat(filepath.Join(backupDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("cold backup missing %s: %v", rel, err)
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

	// Advance clock by 3 days: daily becomes overdue; switching to weekly preserves last_ok_at & clears overdue!
	primary.nowVal = primary.nowVal.Add(72 * time.Hour)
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
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "standby", "synced": true, "sync_lag_sec": 0})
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
