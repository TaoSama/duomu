package duomu

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// A legacy peer can return a healthy, fully synced DB without any Router files.
func TestHARouterLegacyStandbyIsNotEligible(t *testing.T) {
	const peer = "compat"
	p := newTestHAHub(t, "primary", "primary-token", HAOptions{PeerToken: peer})
	var authorized atomic.Bool
	var postOnly atomic.Bool
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ha/probe", "/api/ha/health":
			writeJSON(w, 200, map[string]any{"ok": true, "ready": true, "role": "standby", "synced": true, "sync_lag_sec": 0, "version": "v2026.1229.14"})
		case "/api/ha/policy":
			var x struct {
				Eligible bool `json:"auto_eligible"`
			}
			if err := json.NewDecoder(r.Body).Decode(&x); err != nil {
				t.Errorf("policy: %v", err)
			}
			if x.Eligible {
				authorized.Store(true)
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
		case "/api/ha/sync/push", "/api/ha/promote":
			if postOnly.Load() && r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("X-Duomu-HA-Auto-Eligible") == "1" || r.URL.Path == "/api/ha/promote" {
				authorized.Store(true)
			}
			w.Header().Set("X-Duomu-HA-Uploads", "verified")
			writeJSON(w, 200, map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer legacy.Close()
	if _, err := p.ha.AddWarmStandby(t.Context(), "unsupported", legacy.URL, peer, true, false); err == nil {
		t.Error("enabled a DB-only standby")
	}
	if authorized.Load() {
		t.Error("issued automatic policy to a DB-only standby")
	}
	if p.ha.Status().ActiveWarmID != "" {
		t.Fatal("legacy standby left active")
	}
	ws, err := p.ha.AddWarmStandby(t.Context(), "registered", legacy.URL, peer, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, strict := range []bool{false, true} {
		postOnly.Store(strict)
		if err := p.ha.SetActiveWarmStandby(t.Context(), ws.ID, false); !errors.Is(err, errHAPeerTooOld) {
			t.Fatalf("selecting legacy standby (POST-only=%v): %v", strict, err)
		}
	}
	p.ha.mu.Lock()
	p.ha.cfg.ActiveWarmID = ws.ID
	p.ha.cfg.GraceMin = 10
	p.ha.cfg.WarmStandbys[0].Synced = true
	p.ha.cfg.WarmStandbys[0].SyncLagSec = 0
	p.ha.mu.Unlock()
	if p.ha.currentAutoPolicy().Enabled {
		t.Error("arbiter authorized legacy standby")
	}
	if _, eligible, _ := p.ha.standbyPolicyForRequest(legacy.URL, ""); eligible {
		t.Error("periodic pull authorized legacy standby")
	}
	for _, mode := range []string{"drill", "promote"} {
		if _, err := p.ha.TriggerFailover(t.Context(), mode); err == nil || p.ha.Role() != "primary" {
			t.Errorf("%s accepted or fenced the primary: %v", mode, err)
		}
	}
	if authorized.Load() {
		t.Error("unsafe command reached legacy standby")
	}
}

func TestHARouterLegacyControllerCannotTakeOver(t *testing.T) {
	const peer = "legacy-controller"
	p := newTestHAHub(t, "p", "p-token", HAOptions{PeerToken: peer})
	for _, command := range []struct{ method, path, body string }{
		{http.MethodGet, "sync/snapshot", ""},
		{http.MethodPost, "sync/push", ""},
		{http.MethodPost, "promote", `{"epoch":2,"action":"promote"}`},
		{http.MethodPost, "policy", `{"auto_eligible":true,"policy_version":2,"grace_min":10}`},
		{http.MethodPost, "demote", `{"epoch":2,"action":"failback"}`},
	} {
		req, err := http.NewRequestWithContext(t.Context(), command.method, p.ts.URL+"/api/ha/"+command.path, strings.NewReader(command.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(haPeerTokenHeader, peer)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := res.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode < 400 || p.ha.Role() != "primary" {
			t.Errorf("accepted legacy %s: %d", command.path, res.StatusCode)
		}
	}
}

func TestHARouterLocalPolicyUnusableAfterDowngrade(t *testing.T) {
	s := newTestHAHub(t, "s", "s-token", HAOptions{Standby: true, PeerToken: "compat"})
	if err := s.ha.ApplyStandbyPolicy(7, true, 10); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.ha.localStatePath())
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		AutoEligible bool `json:"auto_eligible"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	if old.AutoEligible {
		t.Fatal("downgraded standby can replay automatic promotion")
	}
	if again := newHAManager(nil, s.ha.db, s.dir, s.ha.opts); !again.autoEligible || again.policyVersion != 7 {
		t.Fatal("capable standby lost its own authorization after restart")
	}
	if err := os.WriteFile(s.ha.localStatePath(), []byte(`{"role":"standby","auto_eligible":true,"policy_version":7}`), 0600); err != nil {
		t.Fatal(err)
	}
	if again := newHAManager(nil, s.ha.db, s.dir, s.ha.opts); again.autoEligible {
		t.Fatal("upgraded standby inherited DB-only automatic promotion")
	}
}

func TestHARouterOldPrimaryCannotIssuePolicyOnNotModified(t *testing.T) {
	s := newTestHAHub(t, "standby", "s-token", HAOptions{Standby: true, PeerToken: "compat"})
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Duomu-HA-Policy-Ver", "12")
		w.Header().Set("X-Duomu-HA-Auto-Eligible", "1")
		w.Header().Set("X-Duomu-HA-Grace-Min", "10")
		w.WriteHeader(http.StatusNotModified)
	}))
	defer legacy.Close()
	snap, err := s.ha.pullSnapshotToFile(t.Context(), legacy.URL, "compat", "db-only", 1, t.TempDir())
	if !errors.Is(err, errHARouterUpgrade) || snap.HasPolicy {
		t.Fatalf("accepted old primary's 304: %+v, %v", snap, err)
	}
}

func TestHARouterPeerHealthReflectsVerifiedGenerationAndDowngrade(t *testing.T) {
	const peer = "upgrade-policy"
	p := newTestHAHub(t, "primary", "p-token", HAOptions{PeerToken: peer})
	s := newTestHAHub(t, "standby", "s-token", HAOptions{PeerToken: peer, Standby: true, PrimaryURL: p.ts.URL})
	var downgraded atomic.Bool
	peerURL := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if downgraded.Load() && r.URL.Path == "/api/ha/health" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": "standby", "synced": true, "sync_lag_sec": 0})
			return
		}
		s.mux.ServeHTTP(w, r)
	}))
	defer peerURL.Close()
	ws, err := p.ha.AddWarmStandby(t.Context(), "standby", peerURL.URL, peer, true, false)
	if err != nil {
		t.Fatal(err)
	}
	want := s.ha.Status().Router
	if !want.Verified || want.Digest == "" || want.Seq == 0 || ws.Router != want {
		t.Fatalf("standby generation after push: got %+v, want %+v", ws.Router, want)
	}
	downgraded.Store(true)
	p.ha.pollActiveStandbyOnce(t.Context())
	if p.ha.currentAutoPolicy().Enabled || !p.ha.Status().WarmStandbys[0].PolicySyncPending {
		t.Fatal("poll did not invalidate the downgraded standby's policy")
	}
	if _, err := p.ha.TriggerFailover(t.Context(), "drill"); !errors.Is(err, errHARouterUpgrade) {
		t.Fatalf("drill after downgrade: %v", err)
	}
}

func TestHARouterUpgradeRevokesExistingPolicy(t *testing.T) {
	p := newTestHAHub(t, "primary", "p-token", HAOptions{PeerToken: "compat"})
	var revoked atomic.Bool
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var policy struct {
			Version  uint64 `json:"policy_version"`
			Eligible bool   `json:"auto_eligible"`
		}
		if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
			t.Error(err)
		}
		revoked.Store(r.Method == http.MethodPost && r.URL.Path == "/api/ha/policy" && policy.Version > 7 && !policy.Eligible)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	defer legacy.Close()
	p.ha.mu.Lock()
	p.ha.cfg.ActiveWarmID = "old"
	p.ha.cfg.WarmStandbys = []WarmStandby{{ID: "old", URL: legacy.URL}}
	p.ha.cfg.GraceMin = 10
	p.ha.policyVersion = 7
	err := p.ha.saveLocalStateLocked()
	p.ha.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	again := newHAManager(nil, p.ha.db, p.dir, p.ha.opts)
	if again.currentAutoPolicy().Enabled || !again.cfg.WarmStandbys[0].PolicySyncPending {
		t.Fatal("existing active standby did not queue a revocation")
	}
	if err := again.pushPolicyToStandbys(t.Context()); err != nil || !revoked.Load() {
		t.Fatalf("no backward-compatible revocation: %v", err)
	}
}
