package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const haLocalStateFileName = "ha_local_state.json"

var (
	errHALeaseHeld        = errors.New("exclusive HA lease is currently held by another hub")
	errHALeaseUnavailable = errors.New("exclusive HA lease arbiter unavailable")
	errHAOutOfBandReq     = errors.New("out-of-band isolation confirmation is required when no exclusive lease arbiter is configured")
	errHASnapMismatch     = errors.New("standby snapshot does not match expected final failover snapshot")
)

// HALocalState is persisted locally in <dataDir>/ha_local_state.json OUTSIDE
// herd.db so swapping or reverse-installing herd.db during promotion/failback
// can NEVER clobber this Hub's local role, pending failover journal, sequence
// counters, or standby auto-failover policy.
type HALocalState struct {
	Version          int                   `json:"version"`
	Role             string                `json:"role"` // "primary" | "standby" | "fenced"
	Lease            HALease               `json:"lease"`
	LeaseExpiresAt   time.Time             `json:"lease_expires_at,omitempty"`
	Pending          *HATransition         `json:"pending,omitempty"`
	LastTransition   *HATransition         `json:"last_transition,omitempty"`
	PrimarySyncSeq   uint64                `json:"primary_sync_seq,omitempty"`
	StandbySnapEpoch uint64                `json:"standby_snap_epoch,omitempty"`
	StandbySyncSeq   uint64                `json:"standby_sync_seq,omitempty"`
	StandbySnapSHA   string                `json:"standby_snap_sha,omitempty"`
	StandbySnapPath  string                `json:"standby_snap_path,omitempty"`
	StandbySyncAt    time.Time             `json:"standby_sync_at,omitempty"`
	StandbySyncBytes int64                 `json:"standby_sync_bytes,omitempty"`
	WarmStandbys     []WarmStandby         `json:"warm_standbys,omitempty"`
	ActiveWarmID     string                `json:"active_warm_id,omitempty"`
	GraceMin         int                   `json:"grace_min"`
	GraceSet         bool                  `json:"grace_set,omitempty"`
	ColdMachineID    string                `json:"cold_machine_id,omitempty"`
	ColdSchedule     string                `json:"cold_schedule,omitempty"`
	ColdHistory      map[string]ColdRecord `json:"cold_history,omitempty"`
	PolicyVersion    uint64                `json:"policy_version,omitempty"`
	AutoEligible     bool                  `json:"auto_eligible,omitempty"`
	UpdatedAt        time.Time             `json:"updated_at,omitempty"`
}

func (m *haManager) localStatePath() string {
	if strings.TrimSpace(m.dataDir) == "" {
		return ""
	}
	return filepath.Join(m.dataDir, haLocalStateFileName)
}

func (m *haManager) loadLocalState() bool {
	p := m.localStatePath()
	if p == "" {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return false
	}
	var st HALocalState
	if err := json.Unmarshal(b, &st); err != nil {
		return false
	}
	if st.Role == "primary" || st.Role == "standby" || st.Role == "fenced" {
		m.role = st.Role
		m.cfg.PersistedRole = st.Role
	}
	if st.Lease.Epoch > 0 {
		m.cfg.Lease = st.Lease
	}
	m.leaseExpiresAt = st.LeaseExpiresAt
	m.cfg.Pending = st.Pending
	m.cfg.LastTransition = st.LastTransition
	if st.PrimarySyncSeq > m.primarySyncSeq {
		m.primarySyncSeq = st.PrimarySyncSeq
	}
	if st.StandbySnapEpoch > 0 {
		m.standbySnapEpoch = st.StandbySnapEpoch
	}
	if st.StandbySyncSeq > 0 {
		m.standbySyncSeq = st.StandbySyncSeq
	}
	if st.StandbySnapSHA != "" {
		m.standbySnapSHA = st.StandbySnapSHA
	}
	if st.StandbySnapPath != "" {
		m.standbySnapPath = st.StandbySnapPath
	}
	if !st.StandbySyncAt.IsZero() {
		m.standbySyncAt = st.StandbySyncAt
	}
	if st.StandbySyncBytes > 0 {
		m.standbySyncBytes = st.StandbySyncBytes
	}
	if st.WarmStandbys != nil {
		m.cfg.WarmStandbys = st.WarmStandbys
	}
	if st.ActiveWarmID != "" || st.Version > 0 {
		m.cfg.ActiveWarmID = st.ActiveWarmID
	}
	if st.GraceSet && isValidGraceMin(st.GraceMin) {
		m.cfg.GraceMin = st.GraceMin
	}
	if st.ColdMachineID != "" || st.Version > 0 {
		m.cfg.ColdMachineID = st.ColdMachineID
	}
	if st.ColdSchedule == "daily" || st.ColdSchedule == "weekly" {
		m.cfg.ColdSchedule = st.ColdSchedule
	}
	if st.ColdHistory != nil {
		m.cfg.ColdHistory = st.ColdHistory
	}
	if st.PolicyVersion > m.policyVersion {
		m.policyVersion = st.PolicyVersion
	}
	m.autoEligible = st.AutoEligible
	if m.role == "fenced" {
		if m.cfg.Pending != nil && m.cfg.Pending.Stage != "" {
			m.failover.State = "uncertain"
			m.failover.Action = m.cfg.Pending.Action
			m.failover.TargetID = m.cfg.Pending.TargetID
		} else if m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary" {
			m.failover.State = "standby"
			m.failover.TargetID = m.cfg.Lease.HolderID
		}
	}
	return true
}

func (m *haManager) saveLocalStateLocked() error {
	if strings.TrimSpace(m.dataDir) == "" {
		return nil
	}
	realDir, err := evalExistingOrCreateDir(m.dataDir)
	if err != nil {
		return err
	}
	st := HALocalState{
		Version:          1,
		Role:             m.role,
		Lease:            m.cfg.Lease,
		LeaseExpiresAt:   m.leaseExpiresAt,
		Pending:          m.cfg.Pending,
		LastTransition:   m.cfg.LastTransition,
		PrimarySyncSeq:   m.primarySyncSeq,
		StandbySnapEpoch: m.standbySnapEpoch,
		StandbySyncSeq:   m.standbySyncSeq,
		StandbySnapSHA:   m.standbySnapSHA,
		StandbySnapPath:  m.standbySnapPath,
		StandbySyncAt:    m.standbySyncAt,
		StandbySyncBytes: m.standbySyncBytes,
		WarmStandbys:     m.cfg.WarmStandbys,
		ActiveWarmID:     m.cfg.ActiveWarmID,
		GraceMin:         m.cfg.GraceMin,
		GraceSet:         true,
		ColdMachineID:    m.cfg.ColdMachineID,
		ColdSchedule:     m.cfg.ColdSchedule,
		ColdHistory:      m.cfg.ColdHistory,
		PolicyVersion:    m.policyVersion,
		AutoEligible:     m.autoEligible,
		UpdatedAt:        m.now(),
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicVerifiedFile(realDir, haLocalStateFileName, b, 0o600, nil)
}

// ---------------------------------------------------------------- exclusive lease arbiter

// HALeaseGrant represents an authoritative time-bounded lease grant from an
// external exclusive lease arbiter (--lease-url).
type HALeaseGrant struct {
	OK         bool      `json:"ok"`
	Epoch      uint64    `json:"epoch"`
	HolderID   string    `json:"holder_id"`
	HolderName string    `json:"holder_name,omitempty"`
	HolderURL  string    `json:"holder_url,omitempty"`
	TTLMS      int64     `json:"ttl_ms"`
	ExpiresAt  time.Time `json:"expires_at"`
	Expired    bool      `json:"expired,omitempty"`
	Released   bool      `json:"released,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// NewHALeaseArbiterHandler returns a reference HTTP exclusive lease arbiter
// implementing monotonic epoch CAS with time-bounded leases. Production
// deployments may run this on an independent 3rd host/witness (or any service
// implementing the same POST /acquire, /renew, /release, GET /status contract).
func NewHALeaseArbiterHandler(peerToken string, nowFn func() time.Time) http.Handler {
	if nowFn == nil {
		nowFn = time.Now
	}
	var mu sync.Mutex
	var (
		epoch      uint64
		holderID   string
		holderName string
		holderURL  string
		expiresAt  time.Time
		released   bool
	)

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
		now := nowFn()
		exp := expiresAt.IsZero() || !now.Before(expiresAt) || released
		grant := HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			ExpiresAt:  expiresAt,
			Expired:    exp,
			Released:   released,
		}
		mu.Unlock()
		writeJSON(w, http.StatusOK, grant)
	})

	mux.HandleFunc("POST /acquire", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID   string `json:"holder_id"`
			HolderName string `json:"holder_name"`
			HolderURL  string `json:"holder_url"`
			MinEpoch   uint64 `json:"min_epoch"`
			TTLMS      int64  `json:"ttl_ms"`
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
		defer mu.Unlock()
		now := nowFn()
		activeOther := holderID != "" && holderID != req.HolderID && !released && now.Before(expiresAt)
		if activeOther {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				Error:      "lease held by active primary",
			})
			return
		}
		if req.MinEpoch > 0 && req.MinEpoch < epoch {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				Error:      fmt.Sprintf("stale epoch %d < %d", req.MinEpoch, epoch),
			})
			return
		}
		if holderID != req.HolderID || released || !now.Before(expiresAt) || epoch == 0 {
			epoch++
			if req.MinEpoch > epoch {
				epoch = req.MinEpoch
			}
		} else if req.MinEpoch > epoch {
			epoch = req.MinEpoch
		}
		holderID = req.HolderID
		holderName = req.HolderName
		holderURL = req.HolderURL
		expiresAt = now.Add(ttl)
		released = false
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  expiresAt,
		})
	})

	mux.HandleFunc("POST /renew", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		var req struct {
			HolderID string `json:"holder_id"`
			Epoch    uint64 `json:"epoch"`
			TTLMS    int64  `json:"ttl_ms"`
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
		defer mu.Unlock()
		now := nowFn()
		if holderID != req.HolderID || epoch != req.Epoch || released || !now.Before(expiresAt) {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				Expired:    !now.Before(expiresAt),
				Released:   released,
				Error:      "lease lost or superseded",
			})
			return
		}
		expiresAt = now.Add(ttl)
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  expiresAt,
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
		_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
		mu.Lock()
		defer mu.Unlock()
		if holderID == req.HolderID && (req.Epoch == 0 || req.Epoch == epoch) {
			released = true
			expiresAt = nowFn()
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:       true,
			Epoch:    epoch,
			HolderID: holderID,
			Released: released,
		})
	})

	return mux
}

// computeLeaseTTL returns a lease duration strictly shorter than grace_min
// so the old primary always self-fences before standby's grace_min elapses.
func computeLeaseTTL(graceMin int) time.Duration {
	if graceMin <= 0 {
		return 30 * time.Second
	}
	return time.Duration(graceMin) * time.Minute / 2
}

func (m *haManager) leaseHolderID() string {
	if m.opts.Standby {
		if u := strings.TrimSpace(m.opts.AdvertiseURL); u != "" {
			return "standby:" + u
		}
		return "standby:" + m.primaryName()
	}
	return "primary:" + m.primaryName()
}

func (m *haManager) leaseArbiterBase() (string, error) {
	raw := strings.TrimSpace(m.opts.LeaseURL)
	if raw == "" {
		return "", nil
	}
	return m.normalizeRemoteHAURL(raw)
}

func (m *haManager) callLeaseArbiter(ctx context.Context, path string, payload any) (HALeaseGrant, int, error) {
	base, err := m.leaseArbiterBase()
	if err != nil || base == "" {
		return HALeaseGrant{}, 0, errHALeaseUnavailable
	}
	var body io.Reader
	method := http.MethodGet
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return HALeaseGrant{}, 0, err
		}
		body = bytes.NewReader(b)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return HALeaseGrant{}, 0, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(haPeerTokenHeader, m.PeerToken())
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return HALeaseGrant{}, 0, fmt.Errorf("%w: %v", errHALeaseUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	var grant HALeaseGrant
	_ = json.Unmarshal(raw, &grant)
	if resp.StatusCode == http.StatusConflict {
		return grant, resp.StatusCode, fmt.Errorf("%w: %s", errHALeaseHeld, grant.Error)
	}
	if resp.StatusCode != http.StatusOK || !grant.OK {
		msg := grant.Error
		if msg == "" {
			msg = fmt.Sprintf("lease arbiter returned HTTP %d", resp.StatusCode)
		}
		return grant, resp.StatusCode, fmt.Errorf("%w: %s", errHALeaseUnavailable, msg)
	}
	return grant, resp.StatusCode, nil
}

func (m *haManager) acquireArbiterLease(ctx context.Context, minEpoch uint64, ttl time.Duration) (HALeaseGrant, error) {
	grant, _, err := m.callLeaseArbiter(ctx, "/acquire", map[string]any{
		"holder_id":   m.leaseHolderID(),
		"holder_name": m.primaryName(),
		"holder_url":  m.primaryURL(),
		"min_epoch":   minEpoch,
		"ttl_ms":      ttl.Milliseconds(),
	})
	return grant, err
}

func (m *haManager) renewArbiterLease(ctx context.Context, epoch uint64, ttl time.Duration) (HALeaseGrant, error) {
	grant, _, err := m.callLeaseArbiter(ctx, "/renew", map[string]any{
		"holder_id": m.leaseHolderID(),
		"epoch":     epoch,
		"ttl_ms":    ttl.Milliseconds(),
	})
	return grant, err
}

func (m *haManager) releaseArbiterLease(ctx context.Context, epoch uint64) error {
	if strings.TrimSpace(m.opts.LeaseURL) == "" {
		return nil
	}
	_, _, err := m.callLeaseArbiter(ctx, "/release", map[string]any{
		"holder_id": m.leaseHolderID(),
		"epoch":     epoch,
	})
	return err
}
