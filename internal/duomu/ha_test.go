package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testHAHub struct {
	srv    *Server
	ha     *haManager
	mux    *http.ServeMux
	ts     *httptest.Server
	dir    string
	token  string
	nowVal time.Time
}

func newTestHAHub(t *testing.T, name, token string, opts HAOptions) *testHAHub {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	h := &Herdr{
		local:  &Machine{ID: "", Name: name, Local: true, Online: true},
		remote: map[string]*Machine{},
	}
	auths := newAuth(db, token)
	srv := &Server{
		herdr:   h,
		auths:   auths,
		token:   token,
		dataDir: dir,
		home:    dir,
	}
	ha := newHAManager(srv, db, dir, opts)
	baseNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	th := &testHAHub{
		srv:    srv,
		ha:     ha,
		dir:    dir,
		token:  token,
		nowVal: baseNow,
	}
	ha.nowFn = func() time.Time { return th.nowVal }
	srv.ha = ha
	mux := http.NewServeMux()
	srv.haRoutes(mux)
	th.mux = mux
	th.ts = httptest.NewServer(mux)
	t.Cleanup(th.ts.Close)
	srv.publicURLs = []string{th.ts.URL}
	return th
}

func (h *testHAHub) doJSON(t *testing.T, method, path string, body any) (int, map[string]any) {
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
	req.Header.Set("Authorization", "Bearer "+h.token)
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

func (h *testHAHub) addWorkingMachine(id, name, osName string, online bool, nodeClient *http.Client) {
	hash := hashToken("node-tok-" + id)
	h.srv.auths.mu.Lock()
	h.srv.auths.devices[hash] = &Device{
		ID:        id,
		Kind:      "machine",
		Name:      name,
		OS:        osName,
		Hash:      hash,
		CreatedAt: h.nowVal,
		LastSeen:  h.nowVal,
	}
	h.srv.auths.mu.Unlock()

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
}

func TestHASingleHubCompatibility(t *testing.T) {
	tok := "secret-master-token-never-expose"
	hub := newTestHAHub(t, "hub-single", tok, HAOptions{})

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
	if strings.Contains(tpl, tok) {
		t.Fatalf("command_template leaked live master token!")
	}
}

func TestHAWarmProbeCancelAndBlockSave(t *testing.T) {
	hub := newTestHAHub(t, "hub-primary", "shared-tok", HAOptions{})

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
	tok := "shared-ha-token"
	primary := newTestHAHub(t, "hub-primary", tok, HAOptions{})
	standby := newTestHAHub(t, "standby-vps", tok, HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-a.example.com",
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

func TestHAPrimaryStandbyE2EFailoverAndSplitBrain(t *testing.T) {
	tok := "ha-cluster-secret"
	primary := newTestHAHub(t, "hub-primary", tok, HAOptions{})
	standby := newTestHAHub(t, "standby-east", tok, HAOptions{
		Standby:      true,
		PrimaryURL:   primary.ts.URL,
		AdvertiseURL: "https://standby-east.example.com",
	})
	primary.addWorkingMachine("work-a", "work-a", "darwin/arm64", true, nil)

	// Peer endpoints reject unauthorized callers
	unauthReq, _ := http.NewRequest(http.MethodGet, standby.ts.URL+"/api/ha/health", nil)
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth health req: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /api/ha/health = %d, want 401", unauthResp.StatusCode)
	}

	// Probe & add warm standby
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
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code != http.StatusConflict {
		t.Fatalf("drill while lagging = %d, want 409", code)
	}

	// Health check pushes consistent SQLite snapshot & clears lag
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/health-check", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("health-check = %d, want 200", code)
	}
	if primary.ha.Status().Sys != "healthy" {
		t.Fatalf("expected sys=healthy after catchup, got %s", primary.ha.Status().Sys)
	}
	if _, err := os.Stat(filepath.Join(standby.dir, haStandbySubdir, "herd.db.snap")); err != nil {
		t.Fatalf("expected standby snapshot file on disk: %v", err)
	}

	// Drill failover: primary -> standby
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code != http.StatusOK {
		t.Fatalf("drill failover = %d, want 200", code)
	}
	st = primary.ha.Status()
	if st.Sys != "standby" || st.Role != "fenced" || st.Lease.Epoch != 2 || st.Lease.HolderID != wsID {
		t.Fatalf("after drill: sys=%s role=%s lease=%+v", st.Sys, st.Role, st.Lease)
	}
	if standby.ha.Status().Role != "primary" || standby.ha.Status().Lease.Epoch != 2 {
		t.Fatalf("standby not promoted: %+v", standby.ha.Status())
	}

	// Split-brain protections while standby holds lease:
	// 1. Editing/deleting active standby is blocked with 409
	if code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/warm/"+wsID, map[string]any{"name": "renamed", "url": standby.ts.URL}); code != http.StatusConflict {
		t.Fatalf("edit active standby under lease = %d, want 409", code)
	}
	if code, _ = primary.doJSON(t, http.MethodDelete, "/api/ha/warm/"+wsID, nil); code != http.StatusConflict {
		t.Fatalf("delete active standby under lease = %d, want 409", code)
	}
	if code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/warm/active", map[string]any{"id": ""}); code != http.StatusConflict {
		t.Fatalf("disable active standby under lease = %d, want 409", code)
	}
	// 2. Stale epoch promote/push is rejected with 409
	if _, err := standby.ha.PromoteLocal(1, "stale-hub", ""); err == nil {
		t.Fatalf("expected stale epoch promote rejection")
	}

	// Failback: standby -> primary
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "failback"})
	if code != http.StatusOK {
		t.Fatalf("failback = %d, want 200", code)
	}
	st = primary.ha.Status()
	if st.Sys != "healthy" || st.Role != "primary" || st.Lease.Epoch != 3 || st.Lease.HolderID != "primary" {
		t.Fatalf("after failback: sys=%s role=%s lease=%+v", st.Sys, st.Role, st.Lease)
	}
	if standby.ha.Status().Role != "standby" || standby.ha.Status().Lease.Epoch != 3 {
		t.Fatalf("standby not demoted: %+v", standby.ha.Status())
	}

	// Reload from SQLite verifies persistence
	reloaded := newHAManager(primary.srv, primary.ha.db, primary.dir, HAOptions{})
	rst := reloaded.Status()
	if rst.ActiveWarmID != wsID || rst.Lease.Epoch != 3 || len(rst.WarmStandbys) != 1 {
		t.Fatalf("reloaded HA config mismatch: active=%s epoch=%d count=%d", rst.ActiveWarmID, rst.Lease.Epoch, len(rst.WarmStandbys))
	}
}

func TestHAColdBackupScheduleHistorySymlinkAndLatency(t *testing.T) {
	primary := newTestHAHub(t, "hub-primary", "tok-cold", HAOptions{})

	// Set up a symlinked home directory (simulating /home/user -> /data00/home/user)
	outer := t.TempDir()
	realHome := filepath.Join(outer, "real-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}
	symHome := filepath.Join(outer, "sym-home")
	if err := os.Symlink(realHome, symHome); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Verify resolveSafeSubpath allows symlinked root and blocks traversal
	resolved, err := resolveSafeSubpath(filepath.Join(symHome, haColdBackupDirName), "herd.db")
	if err != nil {
		t.Fatalf("resolveSafeSubpath symlinked root failed: %v", err)
	}
	realHomeEval, _ := filepath.EvalSymlinks(realHome)
	if !strings.HasPrefix(resolved, realHomeEval) {
		t.Fatalf("resolved path %q outside EvalSymlinks root %q", resolved, realHomeEval)
	}
	if _, err := resolveSafeSubpath(filepath.Join(symHome, haColdBackupDirName), "../escape.db"); err == nil {
		t.Fatalf("expected traversal rejection for ../escape.db")
	}

	// Mock node server serving NodeRoutes (ping + cold-snapshot) backed by symlinked home
	nodeSrv := &Server{home: symHome}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()

	// HTTP client that rewrites http://node/... to nodeTS.URL/...
	nodeClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			target := nodeTS.URL + req.URL.RequestURI()
			var err error
			clone.URL, err = clone.URL.Parse(target)
			if err != nil {
				return nil, err
			}
			clone.RequestURI = ""
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}

	primary.addWorkingMachine("work-online", "work-online", "darwin/arm64", true, nodeClient)
	primary.addWorkingMachine("work-offline", "work-offline", "linux/amd64", false, nil)

	// Refresh live latencies via node ping
	primary.ha.RefreshNodeLatencies(context.Background())
	st := primary.ha.Status()
	var onlineMC, offlineMC *HAMachineLatency
	for i := range st.Machines {
		switch st.Machines[i].ID {
		case "work-online":
			onlineMC = &st.Machines[i]
		case "work-offline":
			offlineMC = &st.Machines[i]
		}
	}
	if onlineMC == nil || !onlineMC.Online || onlineMC.LatencyMS < 1 {
		t.Fatalf("expected positive live RTT for online node, got %+v", onlineMC)
	}
	if offlineMC == nil || offlineMC.Online || offlineMC.LatencyMS != 0 {
		t.Fatalf("expected 0 RTT for offline node, got %+v", offlineMC)
	}

	// Select work-online for daily cold backup and run snapshot push
	code, _ := primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-online",
		"schedule":   "daily",
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/ha/cold = %d, want 200", code)
	}
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/cold/snapshot", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("POST /api/ha/cold/snapshot = %d, want 200", code)
	}
	snapOnNode := filepath.Join(realHome, haColdBackupDirName, "herd.db")
	if info, err := os.Stat(snapOnNode); err != nil || info.Size() == 0 {
		t.Fatalf("cold snapshot missing on node: err=%v info=%v", err, info)
	}
	st = primary.ha.Status()
	if st.Cold.LastOKAt == nil || st.Cold.Overdue {
		t.Fatalf("expected fresh non-overdue cold record, got %+v", st.Cold)
	}
	origLastOK := *st.Cold.LastOKAt

	// Advance clock by 3 days: daily becomes overdue; switching to weekly preserves last_ok_at & clears overdue!
	primary.nowVal = primary.nowVal.Add(72 * time.Hour)
	st = primary.ha.Status()
	if !st.Cold.Overdue {
		t.Fatalf("expected daily cold backup overdue after 72h")
	}

	code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-online",
		"schedule":   "weekly",
	})
	if code != http.StatusOK {
		t.Fatalf("switch cold schedule to weekly = %d, want 200", code)
	}
	st = primary.ha.Status()
	if st.Cold.LastOKAt == nil || !st.Cold.LastOKAt.Equal(origLastOK) {
		t.Fatalf("switching schedule lost historical last_ok_at: got %v want %v", st.Cold.LastOKAt, origLastOK)
	}
	if st.Cold.Overdue {
		t.Fatalf("expected 72h-old snapshot NOT overdue under weekly schedule")
	}

	// Switch back to daily -> overdue recomputed true with same historical last_ok_at
	code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-online",
		"schedule":   "daily",
	})
	if code != http.StatusOK {
		t.Fatalf("switch back to daily = %d, want 200", code)
	}
	st = primary.ha.Status()
	if !st.Cold.Overdue || st.Cold.LastOKAt == nil || !st.Cold.LastOKAt.Equal(origLastOK) {
		t.Fatalf("re-check daily overdue failed: %+v", st.Cold)
	}

	// Offline cold target returns 503 without clobbering online target's history
	code, _ = primary.doJSON(t, http.MethodPut, "/api/ha/cold", map[string]any{
		"machine_id": "work-offline",
		"schedule":   "daily",
	})
	if code != http.StatusOK {
		t.Fatalf("select offline machine = %d, want 200", code)
	}
	code, _ = primary.doJSON(t, http.MethodPost, "/api/ha/cold/snapshot", map[string]any{})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("snapshot to offline machine = %d, want 503", code)
	}
	if rec, ok := primary.ha.Status().Cold.History["work-online"]; !ok || !rec.LastOKAt.Equal(origLastOK) {
		t.Fatalf("work-online cold history was clobbered: %+v", primary.ha.Status().Cold.History)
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
	tok := "pull-loop-token"
	primary := newTestHAHub(t, "hub-primary", tok, HAOptions{})
	standby := newTestHAHub(t, "standby-pull", tok, HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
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

