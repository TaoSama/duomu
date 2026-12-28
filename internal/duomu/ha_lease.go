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
	errHALeaseExpired     = errors.New("exclusive HA lease reply arrived after conservative local deadline")
	errHAPolicyRevoked    = errors.New("standby auto-failover policy revoked or stale")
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

// HAAutoPolicy records the primary's authoritative versioned auto-failover
// authorization enforced by the exclusive lease arbiter.
type HAAutoPolicy struct {
	PolicyVersion uint64    `json:"policy_version"`
	Enabled       bool      `json:"enabled"`
	GraceMin      int       `json:"grace_min"`
	AllowedName   string    `json:"allowed_name,omitempty"`
	AllowedURL    string    `json:"allowed_url,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

// HALeaseGrant represents an authoritative time-bounded lease grant from an
// external exclusive lease arbiter (--lease-url).
type HALeaseGrant struct {
	OK         bool          `json:"ok"`
	Epoch      uint64        `json:"epoch"`
	HolderID   string        `json:"holder_id"`
	HolderName string        `json:"holder_name,omitempty"`
	HolderURL  string        `json:"holder_url,omitempty"`
	TTLMS      int64         `json:"ttl_ms"`
	ExpiresAt  time.Time     `json:"expires_at"`
	Expired    bool          `json:"expired,omitempty"`
	Released   bool          `json:"released,omitempty"`
	AutoPolicy *HAAutoPolicy `json:"auto_policy,omitempty"`
	Code       string        `json:"code,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// NewHALeaseArbiterHandler returns a reference HTTP exclusive lease arbiter
// implementing monotonic epoch CAS with time-bounded leases and versioned
// auto-failover authorization. Production deployments may run this on an
// independent 3rd host/witness (or any service implementing the same
// POST /acquire, /renew, /release, /policy, GET /status contract).
func NewHALeaseArbiterHandler(peerToken string, nowFn func() time.Time) http.Handler {
	if nowFn == nil {
		nowFn = time.Now
	}
	var mu sync.Mutex
	var (
		epoch         uint64
		holderID      string
		holderName    string
		holderURL     string
		expiresAt     time.Time
		released      bool
		autoPolicy    HAAutoPolicy
		hasAutoPolicy bool
	)

	copyPolicy := func() *HAAutoPolicy {
		if !hasAutoPolicy {
			return nil
		}
		cp := autoPolicy
		return &cp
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
			AutoPolicy: copyPolicy(),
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
		defer mu.Unlock()
		now := nowFn()
		activeOther := holderID != "" && req.HolderID != "" && holderID != req.HolderID && !released && now.Before(expiresAt)
		if activeOther {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				AutoPolicy: copyPolicy(),
				Error:      "policy update rejected: lease held by another hub",
			})
			return
		}
		if req.Epoch > 0 && req.Epoch < epoch {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				AutoPolicy: copyPolicy(),
				Error:      fmt.Sprintf("stale policy epoch %d < %d", req.Epoch, epoch),
			})
			return
		}
		if !hasAutoPolicy || req.Policy.PolicyVersion >= autoPolicy.PolicyVersion {
			autoPolicy = req.Policy
			autoPolicy.UpdatedAt = now
			hasAutoPolicy = true
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			ExpiresAt:  expiresAt,
			AutoPolicy: copyPolicy(),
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
				AutoPolicy: copyPolicy(),
				Error:      "lease held by active primary",
			})
			return
		}
		if req.Reason == "auto_failover" && hasAutoPolicy {
			if !autoPolicy.Enabled || autoPolicy.GraceMin <= 0 {
				writeJSON(w, http.StatusConflict, HALeaseGrant{
					OK:         false,
					Epoch:      epoch,
					HolderID:   holderID,
					HolderName: holderName,
					HolderURL:  holderURL,
					ExpiresAt:  expiresAt,
					AutoPolicy: copyPolicy(),
					Code:       "auto_policy_revoked",
					Error:      "auto-failover revoked or set to manual by primary",
				})
				return
			}
			if req.PolicyVersion < autoPolicy.PolicyVersion {
				writeJSON(w, http.StatusConflict, HALeaseGrant{
					OK:         false,
					Epoch:      epoch,
					HolderID:   holderID,
					HolderName: holderName,
					HolderURL:  holderURL,
					ExpiresAt:  expiresAt,
					AutoPolicy: copyPolicy(),
					Code:       "stale_policy",
					Error:      fmt.Sprintf("stale standby auto-failover policy version %d < %d", req.PolicyVersion, autoPolicy.PolicyVersion),
				})
				return
			}
			if autoPolicy.AllowedURL != "" || autoPolicy.AllowedName != "" {
				normReqURL, _ := normalizeHAURL(req.HolderURL)
				normAllowURL, _ := normalizeHAURL(autoPolicy.AllowedURL)
				urlMatch := normReqURL != "" && normAllowURL != "" && strings.EqualFold(normReqURL, normAllowURL)
				nameMatch := strings.TrimSpace(req.HolderName) != "" && strings.TrimSpace(autoPolicy.AllowedName) != "" &&
					strings.EqualFold(strings.TrimSpace(req.HolderName), strings.TrimSpace(autoPolicy.AllowedName))
				if !urlMatch && !nameMatch {
					writeJSON(w, http.StatusConflict, HALeaseGrant{
						OK:         false,
						Epoch:      epoch,
						HolderID:   holderID,
						HolderName: holderName,
						HolderURL:  holderURL,
						ExpiresAt:  expiresAt,
						AutoPolicy: copyPolicy(),
						Code:       "standby_not_authorized",
						Error:      "standby is not authorized for automatic failover",
					})
					return
				}
			}
		}
		if req.MinEpoch > 0 && req.MinEpoch < epoch {
			writeJSON(w, http.StatusConflict, HALeaseGrant{
				OK:         false,
				Epoch:      epoch,
				HolderID:   holderID,
				HolderName: holderName,
				HolderURL:  holderURL,
				ExpiresAt:  expiresAt,
				AutoPolicy: copyPolicy(),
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
		if req.AutoPolicy != nil && (!hasAutoPolicy || req.AutoPolicy.PolicyVersion >= autoPolicy.PolicyVersion) {
			autoPolicy = *req.AutoPolicy
			autoPolicy.UpdatedAt = now
			hasAutoPolicy = true
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  expiresAt,
			AutoPolicy: copyPolicy(),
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
				AutoPolicy: copyPolicy(),
				Error:      "lease lost or superseded",
			})
			return
		}
		expiresAt = now.Add(ttl)
		if req.AutoPolicy != nil && (!hasAutoPolicy || req.AutoPolicy.PolicyVersion >= autoPolicy.PolicyVersion) {
			autoPolicy = *req.AutoPolicy
			autoPolicy.UpdatedAt = now
			hasAutoPolicy = true
		}
		writeJSON(w, http.StatusOK, HALeaseGrant{
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			HolderName: holderName,
			HolderURL:  holderURL,
			TTLMS:      ttl.Milliseconds(),
			ExpiresAt:  expiresAt,
			AutoPolicy: copyPolicy(),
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
			OK:         true,
			Epoch:      epoch,
			HolderID:   holderID,
			Released:   released,
			AutoPolicy: copyPolicy(),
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

func (m *haManager) effectiveLeaseTTL(graceMin int) time.Duration {
	m.mu.RLock()
	ov := m.leaseTTLOverride
	m.mu.RUnlock()
	if ov > 0 {
		return ov
	}
	return computeLeaseTTL(graceMin)
}

// leaseGuardMargin returns a conservative pre-expiry safety buffer so local
// write & runtime fencing always completes strictly BEFORE the arbiter's TTL expires.
func leaseGuardMargin(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return 0
	}
	guard := ttl / 10
	if guard > 2*time.Second {
		guard = 2 * time.Second
	}
	if guard < 20*time.Millisecond && ttl >= 100*time.Millisecond {
		guard = 20 * time.Millisecond
	}
	if guard >= ttl {
		guard = ttl / 2
	}
	return guard
}

// computeLocalLeaseDeadline computes the conservative upper bound for local
// lease validity anchored at sentAt (captured BEFORE sending the HTTP request)
// so delayed replies can NEVER extend local validity past the arbiter's expiry.
func computeLocalLeaseDeadline(sentAt time.Time, requestedTTL time.Duration, grantedTTLMS int64) time.Time {
	effective := requestedTTL
	if grantedTTLMS > 0 {
		granted := time.Duration(grantedTTLMS) * time.Millisecond
		if granted < effective {
			effective = granted
		}
	}
	return sentAt.Add(effective - leaseGuardMargin(effective))
}

func (m *haManager) stopLeaseTimerLocked() {
	if m.leaseFenceTimer != nil {
		m.leaseFenceTimer.Stop()
		m.leaseFenceTimer = nil
	}
}

func (m *haManager) setLeaseDeadlineLocked(deadline time.Time) {
	m.stopLeaseTimerLocked()
	m.leaseExpiresAt = deadline
	if deadline.IsZero() || strings.TrimSpace(m.opts.LeaseURL) == "" || m.role != "primary" {
		return
	}
	wait := deadline.Sub(m.now())
	if wait <= 0 {
		go m.fenceIfLeaseExpired()
		return
	}
	m.leaseFenceTimer = time.AfterFunc(wait, func() {
		m.fenceIfLeaseExpired()
	})
}

func (m *haManager) fenceIfLeaseExpired() {
	m.mu.RLock()
	role := m.role
	leaseURL := strings.TrimSpace(m.opts.LeaseURL)
	exp := m.leaseExpiresAt
	epoch := m.cfg.Lease.Epoch
	expired := role == "primary" && leaseURL != "" && !exp.IsZero() && !m.now().Before(exp)
	m.mu.RUnlock()
	if !expired {
		return
	}
	m.fenceSelf(epoch, "", "", "local lease deadline reached before renewal")
}

func (m *haManager) currentAutoPolicy() *HAAutoPolicy {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.opts.Standby {
		return nil
	}
	active := m.activeWarmLocked()
	p := HAAutoPolicy{
		PolicyVersion: m.policyVersion,
		GraceMin:      m.cfg.GraceMin,
	}
	if active != nil && m.cfg.GraceMin > 0 {
		p.Enabled = true
		p.AllowedName = active.Name
		p.AllowedURL = active.URL
	} else {
		p.Enabled = false
		p.GraceMin = 0
	}
	return &p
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
		if grant.Code == "auto_policy_revoked" || grant.Code == "stale_policy" || grant.Code == "standby_not_authorized" {
			return grant, resp.StatusCode, fmt.Errorf("%w: %s", errHAPolicyRevoked, grant.Error)
		}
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

func (m *haManager) queryArbiterStatus(ctx context.Context) (HALeaseGrant, error) {
	if strings.TrimSpace(m.opts.LeaseURL) == "" {
		return HALeaseGrant{}, errHALeaseUnavailable
	}
	grant, _, err := m.callLeaseArbiter(ctx, "/status", nil)
	return grant, err
}

func (m *haManager) publishArbiterPolicy(ctx context.Context) error {
	if strings.TrimSpace(m.opts.LeaseURL) == "" {
		return nil
	}
	pol := m.currentAutoPolicy()
	if pol == nil {
		return nil
	}
	m.mu.RLock()
	epoch := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, _, err := m.callLeaseArbiter(pctx, "/policy", map[string]any{
		"holder_id": m.leaseHolderID(),
		"epoch":     epoch,
		"policy":    pol,
	})
	return err
}

func (m *haManager) acquireArbiterLeaseBounded(ctx context.Context, minEpoch uint64, ttl time.Duration, reason string, policyVer uint64) (HALeaseGrant, time.Time, error) {
	sentAt := m.now()
	payload := map[string]any{
		"holder_id":      m.leaseHolderID(),
		"holder_name":    m.primaryName(),
		"holder_url":     m.selfURL(),
		"min_epoch":      minEpoch,
		"ttl_ms":         ttl.Milliseconds(),
		"reason":         reason,
		"policy_version": policyVer,
	}
	if pol := m.currentAutoPolicy(); pol != nil {
		payload["auto_policy"] = pol
	}
	grant, _, err := m.callLeaseArbiter(ctx, "/acquire", payload)
	if err != nil {
		return grant, time.Time{}, err
	}
	deadline := computeLocalLeaseDeadline(sentAt, ttl, grant.TTLMS)
	if !m.now().Before(deadline) {
		return grant, time.Time{}, fmt.Errorf("%w: acquire reply exceeded local deadline", errHALeaseExpired)
	}
	return grant, deadline, nil
}

func (m *haManager) renewArbiterLeaseBounded(ctx context.Context, epoch uint64, ttl time.Duration) (HALeaseGrant, time.Time, error) {
	sentAt := m.now()
	payload := map[string]any{
		"holder_id": m.leaseHolderID(),
		"epoch":     epoch,
		"ttl_ms":    ttl.Milliseconds(),
	}
	if pol := m.currentAutoPolicy(); pol != nil {
		payload["auto_policy"] = pol
	}
	grant, _, err := m.callLeaseArbiter(ctx, "/renew", payload)
	if err != nil {
		return grant, time.Time{}, err
	}
	deadline := computeLocalLeaseDeadline(sentAt, ttl, grant.TTLMS)
	if !m.now().Before(deadline) {
		return grant, time.Time{}, fmt.Errorf("%w: renew reply exceeded local deadline", errHALeaseExpired)
	}
	return grant, deadline, nil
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
