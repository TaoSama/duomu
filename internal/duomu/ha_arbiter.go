package duomu

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const arbiterStateFile = "ha_arbiter.json"

// NewHALeaseArbiterHandler returns a reference HTTP exclusive lease arbiter
// implementing monotonic epoch CAS with time-bounded leases and versioned
// auto-failover authorization. Production deployments may run this on an
// independent 3rd host/witness (or any service implementing the same
// POST /acquire, /renew, /release, /policy, GET /status contract).
func NewHALeaseArbiterHandler(peerToken string, nowFn func() time.Time, stateDir string) http.Handler {
	if nowFn == nil {
		nowFn = time.Now
	}
	var mu sync.Mutex
	// One independent witness owns this directory. Never serve grants from
	// unreadable state or acknowledge a mutation before its rename is durable.
	var state HALeaseGrant
	dir, loadErr := evalExistingOrCreateDir(stateDir)
	if loadErr == nil {
		data, err := os.ReadFile(filepath.Join(dir, arbiterStateFile))
		if err == nil {
			loadErr = json.Unmarshal(data, &state)
			if !state.OK {
				loadErr = fmt.Errorf("invalid witness journal")
			}
		} else if !os.IsNotExist(err) {
			loadErr = err
		}
	}
	if loadErr != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "arbiter journal unavailable", 503) })
	}
	persist := func(w http.ResponseWriter, next HALeaseGrant) bool {
		next.OK = true
		data, err := json.Marshal(next)
		if err == nil {
			err = writeAtomicVerifiedFile(dir, arbiterStateFile, data, 0600, nil)
		}
		if err != nil {
			http.Error(w, "arbiter journal write failed", 503)
			return false
		}
		state = next
		if err := syncArbiterDir(dir); err != nil {
			http.Error(w, "arbiter journal sync failed", 503)
			return false
		}
		return true
	}

	checkAuth := func(r *http.Request) bool {
		if strings.TrimSpace(peerToken) == "" {
			return true
		}
		got := strings.TrimSpace(r.Header.Get(haPeerTokenHeader))
		if got == "" {
			if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
				got = strings.TrimSpace(strings.TrimPrefix(a, "Bearer "))
			}
		}
		x, y := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(strings.TrimSpace(peerToken)))
		return subtle.ConstantTimeCompare(x[:], y[:]) == 1
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		mu.Lock()
		g := state
		now := nowFn()
		exp := g.ExpiresAt.IsZero() || !now.Before(g.ExpiresAt) || g.Released
		grant := HALeaseGrant{
			OK:         true,
			Epoch:      g.Epoch,
			HolderID:   g.HolderID,
			HolderName: g.HolderName,
			HolderURL:  g.HolderURL,
			ExpiresAt:  g.ExpiresAt,
			Expired:    exp,
			Released:   g.Released,
			AutoPolicy: g.AutoPolicy,
		}
		mu.Unlock()
		writeJSON(w, http.StatusOK, grant)
	})

	mux.HandleFunc("POST /policy", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID string       `json:"holder_id"`
			Epoch    uint64       `json:"epoch"`
			Policy   HAAutoPolicy `json:"policy"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
			return
		}
		req.HolderID = strings.TrimSpace(req.HolderID)
		mu.Lock()
		g := state
		defer mu.Unlock()
		now := nowFn()
		if req.HolderID == "" || g.HolderID != req.HolderID || g.Released || !now.Before(g.ExpiresAt) {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      g.Epoch,
				HolderID:   g.HolderID,
				HolderName: g.HolderName,
				HolderURL:  g.HolderURL,
				ExpiresAt:  g.ExpiresAt,
				AutoPolicy: g.AutoPolicy,
				Error:      "policy update rejected: lease held by another hub",
			})
			return
		}
		if req.Epoch != g.Epoch {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      g.Epoch,
				HolderID:   g.HolderID,
				HolderName: g.HolderName,
				HolderURL:  g.HolderURL,
				ExpiresAt:  g.ExpiresAt,
				AutoPolicy: g.AutoPolicy,
				Error:      fmt.Sprintf("policy epoch %d != %d", req.Epoch, g.Epoch),
			})
			return
		}
		if g.AutoPolicy == nil || req.Policy.PolicyVersion > g.AutoPolicy.PolicyVersion {
			g.AutoPolicy = &req.Policy
			g.AutoPolicy.UpdatedAt = now
		}
		if !persist(w, g) {
			return
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      g.Epoch,
			HolderID:   g.HolderID,
			HolderName: g.HolderName,
			HolderURL:  g.HolderURL,
			ExpiresAt:  g.ExpiresAt,
			AutoPolicy: g.AutoPolicy,
		})
	})

	mux.HandleFunc("POST /acquire", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID      string        `json:"holder_id"`
			HolderName    string        `json:"holder_name"`
			HolderURL     string        `json:"holder_url"`
			MinEpoch      uint64        `json:"min_epoch"`
			TTLMS         int64         `json:"ttl_ms"`
			Reason        string        `json:"reason"`
			PolicyVersion uint64        `json:"policy_version"`
			AutoPolicy    *HAAutoPolicy `json:"auto_policy"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
			return
		}
		req.HolderID = strings.TrimSpace(req.HolderID)
		if req.HolderID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "holder_id required"})
			return
		}
		ttl := time.Duration(req.TTLMS) * time.Millisecond
		if ttl <= 0 {
			ttl = 30 * time.Second
		}

		mu.Lock()
		g := state
		defer mu.Unlock()
		now := nowFn()
		activeOther := g.HolderID != "" && g.HolderID != req.HolderID && !g.Released && now.Before(g.ExpiresAt)
		if activeOther {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      g.Epoch,
				HolderID:   g.HolderID,
				HolderName: g.HolderName,
				HolderURL:  g.HolderURL,
				ExpiresAt:  g.ExpiresAt,
				AutoPolicy: g.AutoPolicy,
				Error:      "lease held by active primary",
			})
			return
		}
		if req.Reason == "auto_failover" {
			if g.AutoPolicy == nil || !g.AutoPolicy.Enabled || g.AutoPolicy.GraceMin <= 0 || g.AutoPolicy.PolicyVersion == 0 || (g.AutoPolicy.AllowedName == "" && g.AutoPolicy.AllowedURL == "") {
				writeJSON(w, http.StatusConflict, HALeaseGrant{
					OK:         false,
					Epoch:      g.Epoch,
					HolderID:   g.HolderID,
					HolderName: g.HolderName,
					HolderURL:  g.HolderURL,
					ExpiresAt:  g.ExpiresAt,
					AutoPolicy: g.AutoPolicy,
					Code:       "auto_policy_revoked",
					Error:      "auto-failover revoked or set to manual by primary",
				})
				return
			}
			if req.PolicyVersion != g.AutoPolicy.PolicyVersion {
				writeJSON(w, http.StatusConflict, HALeaseGrant{
					OK:         false,
					Epoch:      g.Epoch,
					HolderID:   g.HolderID,
					HolderName: g.HolderName,
					HolderURL:  g.HolderURL,
					ExpiresAt:  g.ExpiresAt,
					AutoPolicy: g.AutoPolicy,
					Code:       "stale_policy",
					Error:      fmt.Sprintf("stale standby auto-failover policy version %d != %d", req.PolicyVersion, g.AutoPolicy.PolicyVersion),
				})
				return
			}
			if !g.AutoPolicy.allows(req.HolderName, req.HolderURL) {
				writeJSON(w, http.StatusConflict, HALeaseGrant{
					OK:         false,
					Epoch:      g.Epoch,
					HolderID:   g.HolderID,
					HolderName: g.HolderName,
					HolderURL:  g.HolderURL,
					ExpiresAt:  g.ExpiresAt,
					AutoPolicy: g.AutoPolicy,
					Code:       "standby_not_authorized",
					Error:      "standby is not authorized for automatic failover",
				})
				return
			}
		}
		if req.MinEpoch > 0 && req.MinEpoch < g.Epoch {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      g.Epoch,
				HolderID:   g.HolderID,
				HolderName: g.HolderName,
				HolderURL:  g.HolderURL,
				ExpiresAt:  g.ExpiresAt,
				AutoPolicy: g.AutoPolicy,
				Error:      fmt.Sprintf("stale epoch %d < %d", req.MinEpoch, g.Epoch),
			})
			return
		}
		if g.HolderID != req.HolderID || g.Released || !now.Before(g.ExpiresAt) || g.Epoch == 0 {
			g.Epoch++
			if req.MinEpoch > g.Epoch {
				g.Epoch = req.MinEpoch
			}
		} else if req.MinEpoch > g.Epoch {
			g.Epoch = req.MinEpoch
		}
		g.HolderID = req.HolderID
		g.HolderName = req.HolderName
		g.HolderURL = req.HolderURL
		g.ExpiresAt = now.Add(ttl)
		g.Released = false
		if req.Reason != "auto_failover" && req.AutoPolicy != nil && (g.AutoPolicy == nil || req.AutoPolicy.PolicyVersion > g.AutoPolicy.PolicyVersion) {
			g.AutoPolicy = req.AutoPolicy
			g.AutoPolicy.UpdatedAt = now
		}
		if !persist(w, g) {
			return
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      g.Epoch,
			HolderID:   g.HolderID,
			HolderName: g.HolderName,
			HolderURL:  g.HolderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  g.ExpiresAt,
			AutoPolicy: g.AutoPolicy,
		})
	})

	mux.HandleFunc("POST /renew", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID   string        `json:"holder_id"`
			Epoch      uint64        `json:"epoch"`
			TTLMS      int64         `json:"ttl_ms"`
			AutoPolicy *HAAutoPolicy `json:"auto_policy"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request"})
			return
		}
		ttl := time.Duration(req.TTLMS) * time.Millisecond
		if ttl <= 0 {
			ttl = 30 * time.Second
		}
		mu.Lock()
		g := state
		defer mu.Unlock()
		now := nowFn()
		if g.HolderID != req.HolderID || g.Epoch != req.Epoch || g.Released || !now.Before(g.ExpiresAt) {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      g.Epoch,
				HolderID:   g.HolderID,
				HolderName: g.HolderName,
				HolderURL:  g.HolderURL,
				ExpiresAt:  g.ExpiresAt,
				Expired:    !now.Before(g.ExpiresAt),
				Released:   g.Released,
				AutoPolicy: g.AutoPolicy,
				Error:      "lease lost or superseded",
			})
			return
		}
		g.ExpiresAt = now.Add(ttl)
		if req.AutoPolicy != nil && (g.AutoPolicy == nil || req.AutoPolicy.PolicyVersion > g.AutoPolicy.PolicyVersion) {
			g.AutoPolicy = req.AutoPolicy
			g.AutoPolicy.UpdatedAt = now
		}
		if !persist(w, g) {
			return
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      g.Epoch,
			HolderID:   g.HolderID,
			HolderName: g.HolderName,
			HolderURL:  g.HolderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  g.ExpiresAt,
			AutoPolicy: g.AutoPolicy,
		})
	})

	mux.HandleFunc("POST /release", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID string `json:"holder_id"`
			Epoch    uint64 `json:"epoch"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			http.Error(w, "invalid release", 400)
			return
		}
		mu.Lock()
		g := state
		defer mu.Unlock()
		if g.HolderID == req.HolderID && (req.Epoch == 0 || req.Epoch == g.Epoch) {
			g.Released = true
			g.ExpiresAt = nowFn()
		}
		if !persist(w, g) {
			return
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      g.Epoch,
			HolderID:   g.HolderID,
			Released:   g.Released,
			AutoPolicy: g.AutoPolicy,
		})
	})

	return mux
}

func syncArbiterDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (p *HAAutoPolicy) allows(name, rawURL string) bool {
	if p == nil || !p.Enabled || p.PolicyVersion == 0 || !isValidGraceMin(p.GraceMin) || p.GraceMin == 0 {
		return false
	}
	if strings.TrimSpace(name) != "" && strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(p.AllowedName)) {
		return true
	}
	u, err := normalizeHAURL(rawURL)
	if err != nil || u == "" {
		return false
	}
	allowed, err := normalizeHAURL(p.AllowedURL)
	return err == nil && strings.EqualFold(u, allowed)
}
