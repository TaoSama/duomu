package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"time"
)

const (
	haLocalStateFileName = "ha_local_state.json"
	haLocalStateVersion  = 2 // 2 has the owner
)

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
	Version              int                   `json:"version"`
	Role                 string                `json:"role"` // "primary" | "standby" | "fenced"
	Lease                HALease               `json:"lease"`
	LeaseExpiresAt       time.Time             `json:"lease_expires_at,omitempty"`
	Pending              *HATransition         `json:"pending,omitempty"`
	LastTransition       *HATransition         `json:"last_transition,omitempty"`
	Owner                *haOwner              `json:"owner,omitempty"`
	PrimarySyncSeq       uint64                `json:"primary_sync_seq,omitempty"`
	StandbySnapEpoch     uint64                `json:"standby_snap_epoch,omitempty"`
	StandbySyncSeq       uint64                `json:"standby_sync_seq,omitempty"`
	KBSnapshotOwner      *kbHAOwner            `json:"kb_snapshot_owner,omitempty"`
	StandbySnapSHA       string                `json:"standby_snap_sha,omitempty"`
	StandbySnapPath      string                `json:"standby_snap_path,omitempty"`
	StandbySnapFrom      string                `json:"standby_snap_from,omitempty"`
	StandbySyncAt        time.Time             `json:"standby_sync_at,omitempty"`
	StandbySyncBytes     int64                 `json:"standby_sync_bytes,omitempty"`
	WarmStandbys         []WarmStandby         `json:"warm_standbys,omitempty"`
	ActiveWarmID         string                `json:"active_warm_id,omitempty"`
	GraceMin             int                   `json:"grace_min"`
	GraceSet             bool                  `json:"grace_set,omitempty"`
	ColdMachineID        string                `json:"cold_machine_id,omitempty"`
	ColdSchedule         string                `json:"cold_schedule,omitempty"`
	ColdHistory          map[string]ColdRecord `json:"cold_history,omitempty"`
	ArbiterPolicyPending bool                  `json:"arbiter_policy_pending,omitempty"`
	PolicyVersion        uint64                `json:"policy_version,omitempty"`
	// Never let an older binary inherit permission to activate a DB-only
	// generation. The old auto_eligible key is deliberately not written/read.
	AutoEligible  bool                      `json:"router_auto_eligible_v1,omitempty"`
	Voter         string                    `json:"voter,omitempty"`
	VotesOn       bool                      `json:"votes_on,omitempty"`
	PrimaryVotes  bool                      `json:"primary_votes,omitempty"`
	SwitchTimings     map[string]HASwitchTiming `json:"switch_timings,omitempty"`
	Drill             *HADrill                  `json:"drill,omitempty"`
	Installed         *HAInstalledReceipt       `json:"installed,omitempty"`
	ProvenEpoch       uint64                    `json:"proven_epoch,omitempty"`
	InstanceID        string                    `json:"instance_id,omitempty"`
	LastOp            *HALastOp                 `json:"last_op,omitempty"`
	ContactGen        uint64                    `json:"contact_gen,omitempty"`
	LastClaimAt       time.Time                 `json:"last_claim_at,omitzero"`
	LastClaimBootNS   int64                     `json:"last_claim_boot_ns,omitempty"`
	AutoFailedSnapSHA string                    `json:"auto_failed_snap_sha,omitempty"`
	AutoWaitReason    string                    `json:"auto_wait_reason,omitempty"`
	UpdatedAt         time.Time                 `json:"updated_at,omitempty"`
}

func (m *haManager) localStatePath() string {
	if strings.TrimSpace(m.dataDir) == "" {
		return ""
	}
	return filepath.Join(m.dataDir, haLocalStateFileName)
}

func (m *haManager) dbHasInstallSeal() bool {
	if m.db == nil {
		return false
	}
	var one int
	return m.db.QueryRow(`SELECT 1 FROM kv WHERE k = ?`, haInstalledSealKVKey).Scan(&one) == nil
}

func (m *haManager) hasPreSwapDBs() bool {
	if strings.TrimSpace(m.dataDir) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(m.dataDir, haPrevDBDir))
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "herd-") && strings.HasSuffix(name, ".db") {
			return true
		}
	}
	return false
}

func (m *haManager) markConfigLostLocked(reason string) {
	m.configLost = true
	m.configLostReason = reason
	m.role = "unknown"
	m.cfg.PersistedRole = ""
	if m.cfg.Owner != nil {
		m.cfg.Owner = &haOwner{Lost: true}
	}
	m.needsBootArbitration = true
	m.bootWait = &HABootWait{Reason: "config", Error: reason}
	m.failover = HAFailoverState{
		State:       "uncertain",
		StandbyRole: "unknown",
		Error:       reason,
		UpdatedAt:   m.now(),
	}
}

func (m *haManager) loadLocalState() bool {
	p := m.localStatePath()
	if p == "" {
		return false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.markConfigLostLocked(fmt.Sprintf("unreadable %s: %v", haLocalStateFileName, err))
			log.Printf("ha: read %s: %s", p, m.configLostReason)
			return false
		}
		// Local state file is absent. Distinguish a brand-new Hub from one whose
		// local switch record was deleted (e.g. during promote/failback or on a
		// previously paired/switched Hub). Never infer our local role from an
		// incoming peer database.
		hasSeal := m.dbHasInstallSeal()
		hasPrev := m.hasPreSwapDBs()
		roleConflict := (!m.opts.Standby && m.cfg.PersistedRole == "standby") ||
			(m.opts.Standby && m.cfg.PersistedRole != "" && m.cfg.PersistedRole != "standby")
		hasPairedStandby := m.opts.Standby && (m.cfg.Owner != nil || m.cfg.PersistedRole == "primary" || m.cfg.LastTransition != nil || m.cfg.Lease.Epoch > 1)
		hasSwitchedPrimary := !m.opts.Standby && (m.cfg.Pending != nil || m.cfg.LastTransition != nil || m.cfg.Lease.Epoch > 1 || m.cfg.PersistedRole == "fenced")
		if hasSeal || hasPrev || roleConflict || hasPairedStandby || hasSwitchedPrimary {
			m.markConfigLostLocked(fmt.Sprintf("missing %s on a configured or switched hub", haLocalStateFileName))
			log.Printf("ha: read %s: %s", p, m.configLostReason)
		} else if m.cfg.Owner != nil {
			m.cfg.Owner = &haOwner{Lost: true}
		}
		return false
	}
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || !bytes.HasPrefix(trimmed, []byte("{")) {
		m.markConfigLostLocked(fmt.Sprintf("unreadable %s: expected JSON object", haLocalStateFileName))
		log.Printf("ha: read %s: %s", p, m.configLostReason)
		return false
	}
	var st HALocalState
	if err := json.Unmarshal(trimmed, &st); err != nil {
		m.markConfigLostLocked(fmt.Sprintf("unreadable %s: %v", haLocalStateFileName, err))
		log.Printf("ha: read %s: %s", p, m.configLostReason)
		return false
	}
	if st.Role == "primary" || st.Role == "standby" || st.Role == "fenced" {
		m.role = st.Role
		m.cfg.PersistedRole = st.Role
	} else {
		m.markConfigLostLocked(fmt.Sprintf("missing or invalid role %q in %s", st.Role, haLocalStateFileName))
		log.Printf("ha: %s", m.configLostReason)
		return false
	}
	if st.Lease.Epoch > 0 {
		m.cfg.Lease = st.Lease
	}
	m.leaseExpiresAt = st.LeaseExpiresAt
	m.cfg.Pending = st.Pending
	m.cfg.LastTransition = st.LastTransition
	// Derive the monotonic proven-epoch floor cleanly even from v2027.0103.x
	// state files that have no proven_epoch field. Never inflate provenEpoch
	// on promote_sent (sent, not proven — guarded by isPromoteSentPending),
	// and re-anchor to Lease.Epoch after explicit runbook released-by-hand
	// recovery on an unpaired primary so an abandoned pairing cannot block a
	// new one.
	if m.role == "primary" && st.ActiveWarmID == "" && m.cfg.Pending == nil &&
		m.cfg.LastTransition != nil && m.cfg.LastTransition.Action == haTransitionByHand {
		m.provenEpoch = m.cfg.Lease.Epoch
	} else {
		m.provenEpoch = max(st.ProvenEpoch, m.cfg.Lease.Epoch)
		if m.cfg.Pending != nil && isFailbackDemotedPending(m.cfg.Pending) && m.cfg.Pending.Epoch > m.provenEpoch {
			m.provenEpoch = m.cfg.Pending.Epoch
		}
		if m.cfg.LastTransition != nil && m.cfg.LastTransition.Stage == "committed" && m.cfg.LastTransition.Epoch > m.provenEpoch {
			m.provenEpoch = m.cfg.LastTransition.Epoch
		}
	}
	if st.Owner != nil || m.cfg.Owner == nil || st.Version < haLocalStateVersion { // an older version drops it
		m.cfg.Owner = st.Owner
	} else {
		m.cfg.Owner = &haOwner{Lost: true} // the copy in the database has one
	}
	if st.PrimarySyncSeq > m.primarySyncSeq {
		m.primarySyncSeq = st.PrimarySyncSeq
	}
	if st.StandbySnapEpoch > 0 {
		m.standbySnapEpoch = st.StandbySnapEpoch
	}
	if st.StandbySyncSeq > 0 {
		m.standbySyncSeq = st.StandbySyncSeq
	}
	m.kbSnapshotOwner = st.KBSnapshotOwner
	if st.StandbySnapSHA != "" {
		m.standbySnapSHA = st.StandbySnapSHA
	}
	if st.StandbySnapPath != "" {
		m.standbySnapPath = st.StandbySnapPath
	}
	m.standbySnapFrom = st.StandbySnapFrom
	if !st.StandbySyncAt.IsZero() {
		m.standbySyncAt = st.StandbySyncAt
	}
	if st.StandbySyncBytes > 0 {
		m.standbySyncBytes = st.StandbySyncBytes
	}
	if st.WarmStandbys != nil || st.Version > 0 {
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
	m.arbiterPolicyPending = st.ArbiterPolicyPending
	m.autoEligible = st.AutoEligible
	m.votes = HAVoteStatus{MachineID: st.Voter, On: st.VotesOn}
	m.primaryVotes = st.PrimaryVotes
	m.timings = st.SwitchTimings
	m.drill = st.Drill
	if st.InstanceID != "" {
		m.instanceID = st.InstanceID
	}
	if st.Installed != nil && st.Installed.State == "installed" {
		cp := *st.Installed
		cp.Warnings = append([]string(nil), st.Installed.Warnings...)
		m.installed = &cp
	} else {
		// Incomplete "installing" receipt (or nil) never vouches for herd.db.
		m.installed = nil
	}
	if st.LastOp != nil {
		cp := *st.LastOp
		cp.Warnings = append([]string(nil), st.LastOp.Warnings...)
		m.lastOp = &cp
	}
	m.contactGen = st.ContactGen
	m.lastClaimAt = st.LastClaimAt
	m.lastClaimBoot = time.Duration(st.LastClaimBootNS)
	m.autoFailedSnapSHA = st.AutoFailedSnapSHA
	m.autoWaitReason = st.AutoWaitReason
	// The arbiter rejects a changed policy at the same version. Invalidate an
	// old grant on first boot before a DB-only standby can be re-authorized.
	if active := m.activeWarmLocked(); !m.opts.Standby && active != nil && !active.Router.Supported && m.cfg.GraceMin > 0 {
		m.bumpPolicyLocked()
		active.PolicySyncPending = true
	}
	m.failover = HAFailoverState{State: "idle"} // not what the copy in the database says
	if m.lastOp != nil {
		m.failover.OpID = m.lastOp.ID
		m.failover.Warnings = append([]string(nil), m.lastOp.Warnings...)
	}
	if m.role == "fenced" {
		if m.cfg.Pending != nil && m.cfg.Pending.Stage != "" {
			m.failover.State = "uncertain"
			m.failover.Action = m.cfg.Pending.Action
			m.failover.TargetID = m.cfg.Pending.TargetID
			m.failover.OpID = m.cfg.Pending.OpID
			if m.cfg.Pending.Stage == "promote_sent" || m.cfg.Pending.Stage == "promote_uncertain" {
				m.failover.Error = "promotion outcome unknown: reconnect with standby to settle"
			} else {
				m.failover.Error = "unfinished failover transition: " + m.cfg.Pending.Stage
			}
		} else if m.cfg.Lease.HolderID != "" && m.cfg.Lease.HolderID != "primary" {
			m.failover.State = "standby"
			m.failover.TargetID = m.cfg.Lease.HolderID
		}
	} else if m.role == "standby" && m.autoWaitReason != "" {
		m.failover.State = "uncertain"
		m.failover.Action = "auto-promote"
		m.failover.Error = m.autoWaitReason
	}
	return true
}

func (m *haManager) raiseProvenEpochLocked(epoch uint64) {
	if epoch > m.provenEpoch {
		m.provenEpoch = epoch
	}
}

func (m *haManager) provenEpochLocked() uint64 {
	return minProvenPeerEpoch(m.cfg.Lease, m.cfg.Pending, m.provenEpoch)
}

func (m *haManager) saveLocalStateLocked() error {
	if m.configLost {
		return errHAConfigLost
	}
	if strings.TrimSpace(m.dataDir) == "" {
		return nil
	}
	realDir, err := evalExistingOrCreateDir(m.dataDir)
	if err != nil {
		return err
	}
	if m.instanceID == "" {
		m.instanceID = randomToken()
	}
	m.raiseProvenEpochLocked(m.cfg.Lease.Epoch)
	if m.cfg.Pending != nil && isFailbackDemotedPending(m.cfg.Pending) {
		m.raiseProvenEpochLocked(m.cfg.Pending.Epoch)
	}
	if m.cfg.LastTransition != nil && m.cfg.LastTransition.Stage == "committed" {
		m.raiseProvenEpochLocked(m.cfg.LastTransition.Epoch)
	}
	st := HALocalState{
		Version:              haLocalStateVersion,
		Role:                 m.role,
		InstanceID:           m.instanceID,
		Lease:                m.cfg.Lease,
		LeaseExpiresAt:       m.leaseExpiresAt,
		Pending:              m.cfg.Pending,
		LastTransition:       m.cfg.LastTransition,
		Owner:                m.cfg.Owner,
		PrimarySyncSeq:       m.primarySyncSeq,
		StandbySnapEpoch:     m.standbySnapEpoch,
		StandbySyncSeq:       m.standbySyncSeq,
		KBSnapshotOwner:      m.kbSnapshotOwner,
		StandbySnapSHA:       m.standbySnapSHA,
		StandbySnapPath:      m.standbySnapPath,
		StandbySnapFrom:      m.standbySnapFrom,
		StandbySyncAt:        m.standbySyncAt,
		StandbySyncBytes:     m.standbySyncBytes,
		WarmStandbys:         m.cfg.WarmStandbys,
		ActiveWarmID:         m.cfg.ActiveWarmID,
		GraceMin:             m.cfg.GraceMin,
		GraceSet:             true,
		ColdMachineID:        m.cfg.ColdMachineID,
		ColdSchedule:         m.cfg.ColdSchedule,
		ColdHistory:          m.cfg.ColdHistory,
		PolicyVersion:        m.policyVersion,
		AutoEligible:         m.autoEligible,
		Voter:                m.votes.MachineID,
		VotesOn:              m.votes.On,
		PrimaryVotes:         m.primaryVotes,
		SwitchTimings:        m.timings,
		Drill:                m.drill,
		Installed:            m.cloneInstalledLocked(),
		ProvenEpoch:          m.provenEpoch,
		LastOp:               func() *HALastOp { if m.lastOp == nil { return nil }; cp := *m.lastOp; return &cp }(),
		ContactGen:           m.contactGen,
		LastClaimAt:          m.lastClaimAt,
		LastClaimBootNS:      int64(m.lastClaimBoot),
		AutoFailedSnapSHA:    m.autoFailedSnapSHA,
		AutoWaitReason:       m.autoWaitReason,
		ArbiterPolicyPending: m.arbiterPolicyPending,
		UpdatedAt:            m.now(),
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

// computeLeaseTTL returns a lease duration strictly shorter than grace_min
// so the old primary always self-fences before standby's grace_min elapses.
func computeLeaseTTL(graceMin int) time.Duration {
	if graceMin <= 0 {
		return 30 * time.Second
	}
	return time.Duration(graceMin) * time.Minute / 2
}

func (m *haManager) effectiveLeaseTTLLocked(graceMin int) time.Duration {
	if m.leaseTTLOverride > 0 {
		return m.leaseTTLOverride
	}
	return computeLeaseTTL(graceMin)
}

func (m *haManager) effectiveLeaseTTL(graceMin int) time.Duration {
	m.mu.RLock()
	ttl := m.effectiveLeaseTTLLocked(graceMin)
	m.mu.RUnlock()
	return ttl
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
	m.leaseRenewGen++
	if !deadline.IsZero() && (m.leaseExpiresAt.IsZero() || leaseOver(m.now(), m.leaseExpiresAt)) {
		m.writingSince = m.clock() // renewed too late, so there was a break
	}
	m.leaseExpiresAt = deadline
	if m.role != "primary" {
		return
	}
	if !m.leasedLocked() {
		m.endCommitLeaseLocked() // there may be one from before the votes were turned off
		return
	}
	if deadline.IsZero() {
		return
	}
	m.setCommitLeaseLocked(deadline)
	wait := deadline.Sub(m.now())
	if wait <= 0 {
		go m.fenceIfLeaseExpired()
		return
	}
	m.leaseFenceTimer = time.AfterFunc(wait, func() {
		m.fenceIfLeaseExpired()
	})
	m.wakeLeaseLoop()
}

func (m *haManager) lockLeaseOp(ctx context.Context) error {
	if m == nil || m.leaseOpSem == nil {
		return nil
	}
	select {
	case m.leaseOpSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *haManager) unlockLeaseOp() {
	if m == nil || m.leaseOpSem == nil {
		return
	}
	<-m.leaseOpSem
}

func (m *haManager) wakeLeaseLoop() {
	if m == nil || m.leaseWakeCh == nil {
		return
	}
	select {
	case m.leaseWakeCh <- struct{}{}:
	default:
	}
}

func (m *haManager) cancelActiveStandbyPullLocked() {
	if m.standbyPullCancel != nil {
		m.standbyPullCancel()
		m.standbyPullCancel = nil
	}
}

func (m *haManager) fenceIfLeaseExpired() {
	m.mu.Lock()
	role := m.role
	exp := m.leaseExpiresAt
	epoch := m.cfg.Lease.Epoch
	expired := role == "primary" && m.leasedLocked() && !exp.IsZero() && leaseOver(m.now(), exp)
	if !expired {
		m.mu.Unlock()
		return
	}
	if m.votes.On {
		m.mu.Unlock()
		m.pauseWriting()
		return
	}
	m.fenceSelfLocked(epoch, "", "", "local lease deadline reached before renewal")
	m.mu.Unlock()
	m.stopRuntimeAndDisconnect()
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
	if active != nil && active.Router.Supported && m.cfg.GraceMin > 0 && m.leasedLocked() {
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
	client, header := m.httpClient, http.Header{haPeerTokenHeader: {m.PeerToken()}}
	if err == nil && base == "" {
		base, client, header, err = m.voterRoute()
	}
	if err != nil {
		return HALeaseGrant{}, 0, fmt.Errorf("%w: %v", errHALeaseUnavailable, err)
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
	req.Header = header
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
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
	grant, _, err := m.callLeaseArbiter(pctx, "/policy", map[string]any{
		"holder_id": m.leaseHolderID(),
		"epoch":     epoch,
		"policy":    pol,
	})
	if errors.Is(err, errHALeaseUnavailable) {
		// A witness can still accept the policy via the lease owner's CAS renewal.
		// Keep the original local deadline, even if this extends the remote lease.
		if lerr := m.lockLeaseOp(ctx); lerr != nil {
			return fmt.Errorf("%w: %v", errHALeaseUnavailable, lerr)
		}
		m.mu.RLock()
		epoch = m.cfg.Lease.Epoch
		remaining := m.leaseExpiresAt.Sub(m.now())
		m.mu.RUnlock()
		ttl := max(m.effectiveLeaseTTL(pol.GraceMin), remaining+leaseGuardMargin(remaining)+time.Second)
		grant, _, err = m.renewArbiterLeaseBounded(ctx, epoch, ttl)
		m.unlockLeaseOp()
	}
	if err != nil || !sameAutoPolicy(grant.AutoPolicy, pol) {
		return fmt.Errorf("%w: policy change not confirmed, previous authorization may remain active", errHALeaseUnavailable)
	}
	return nil
}

func sameAutoPolicy(a, b *HAAutoPolicy) bool {
	return a != nil && b != nil && a.PolicyVersion == b.PolicyVersion && a.Enabled == b.Enabled && a.GraceMin == b.GraceMin && a.AllowedName == b.AllowedName && a.AllowedURL == b.AllowedURL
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
	if reason == "auto_failover" {
		pol := grant.AutoPolicy
		m.mu.RLock()
		eligible := m.autoEligible && m.policyVersion == policyVer && policyVer > 0 && pol != nil && pol.Enabled && pol.PolicyVersion == policyVer && pol.GraceMin == m.cfg.GraceMin && pol.GraceMin > 0
		m.mu.RUnlock()
		if !eligible || !pol.allows(m.primaryName(), m.selfURL()) || grant.HolderID != m.leaseHolderID() {
			return grant, time.Time{}, errHAPolicyRevoked
		}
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
