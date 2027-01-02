package duomu

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Only one hub may take writes, also when a switch fails, is asked for twice, or
// has requests that arrive late. The standby settles that in one place. It obeys
// one primary, its owner, which claims it before each switch and when it starts.
// For each claim the standby makes up a new ID and answers with it, its role and
// its epoch. From then on it is promoted or demoted only by requests that have
// the latest ID. So an answer "standby" stays true until this primary itself
// asks for a change, and only on such an answer it starts to take writes.
//
// The one other way to change the standby is a person who has it take over. For
// that the primary uses an answer only for haClaimValid after it sent the claim,
// and the standby refuses to be taken over for longer than that. Each side only
// measures time on its own clock, see sinceBoot.
//
// The ID is never saved, so a restart of the standby voids it too.
const (
	haSwitchPath  = "/api/ha/switch"
	haInstallPath = "/api/ha/install"

	haClaimTimeout = 10 * time.Second
	haClaimValid   = 30 * time.Second
	haClaimQuiet   = time.Minute
)

var (
	errHAStaleSwitch  = errors.New("this belongs to an earlier switch")
	errHAPeerTooOld   = errors.New("the standby has an older version and cannot confirm that an earlier request is void: update the standby first")
	errHAOwnerLost    = errors.New("this standby was paired before, but the record of its primary is gone: see the runbook")
	errHAForeignSnap  = errors.New("the snapshot here is not from the primary of this standby: sync with that first")
	errHAConfigLost   = errors.New("the record of the standby is missing or unreadable")
	errHAStateUnknown = errors.New("the peer cannot prove its HA role because its local switch record is missing or unreadable")
	errHARestarting   = errors.New("hub is restarting after database swap")
)

// haOwner is the primary that a standby obeys. Without an ID a person has
// released the standby, or, if Lost, its record went missing.
type haOwner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Lost bool   `json:"lost,omitempty"`
}

type haOwnedError struct{ owner string }

func (e haOwnedError) Error() string {
	return "this standby belongs to primary " + e.owner
}

// haClaim is the latest claim, on the standby with the time it came, on the
// primary with the time it was sent.
type haClaim struct {
	id string
	at time.Duration
}

// haClaimRequest is a primary that claims its standby. An older version does not
// know about votes, so it does not say that it writes only with them.
type haClaimRequest struct {
	haOwner
	Votes        bool   `json:"votes"`
	ContinueOpID string `json:"continue_op_id,omitempty"`
	SettleOpID   string `json:"settle_op_id,omitempty"`
	PrimaryEpoch uint64 `json:"primary_epoch,omitempty"`
}

type haClaimOpts struct {
	ContinueOpID     string
	SettleOpID       string
	PrimaryEpoch     uint64
	ExpectedHub      string
	ExpectedInstance string
	AllowAnyHub      bool
}

// haSwitchState is a hub answering a claim, or the undoing of its demotion.
type haSwitchState struct {
	ID    string `json:"id"`
	Role  string `json:"role"`
	Epoch uint64 `json:"epoch"`
	// It took writes until it was demoted, and nothing has replaced its data.
	Latest     bool   `json:"latest,omitempty"`
	Hub        string `json:"hub,omitempty"`         // which one it is, see identity
	InstanceID string `json:"instance_id,omitempty"` // persistent random ID stored only in ha_local_state.json
	// Only with a vote: why it could not take over by itself, see blockedLocked.
	Blocked       string              `json:"blocked,omitempty"`
	BootLoadError string              `json:"boot_load_error,omitempty"`
	Warnings      []string            `json:"warnings,omitempty"`
	Error         string              `json:"error,omitempty"`
	Installed     *HAInstalledReceipt `json:"installed,omitempty"`
	HandoverOpID  string              `json:"handover_op_id,omitempty"`
	SettledOpID   string              `json:"settled_op_id,omitempty"`
}

// HABootWait is why a primary does not take writes since its restart.
type HABootWait struct {
	Reason  string `json:"reason"` // "unreachable" | "old" | "owned" | "refused" | "config"
	Standby string `json:"standby,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Error   string `json:"error,omitempty"`
}

// identity names this machine and data directory. It stays the same after a
// restart and after a backup was restored in place, and a copy elsewhere has
// another one.
func (m *haManager) identity() (haOwner, error) {
	dir, err := filepath.EvalSymlinks(m.dataDir)
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		return haOwner{}, fmt.Errorf("identify the data directory: %w", err)
	}
	machine, err := machineID()
	if err != nil {
		return haOwner{}, fmt.Errorf("identify this machine: %w", err)
	}
	sum := sha256.Sum256([]byte(machine + "\x00" + dir))
	return haOwner{ID: hex.EncodeToString(sum[:]), Name: m.primaryName()}, nil
}

func (s *Server) haPeerClaimSwitch(w http.ResponseWriter, r *http.Request) {
	var primary haClaimRequest
	if !decode(w, r, &primary) {
		return
	}
	out, err := s.ensureHA().claimSwitch(primary)
	if err != nil {
		if errors.Is(err, errHARestarting) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "ha_restarting"})
			return
		}
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// claimSwitch gives this hub to a new switch of its primary. The first primary
// to claim it becomes its owner. What it answers is saved.
func (m *haManager) claimSwitch(primary haClaimRequest) (haSwitchState, error) {
	if primary.ID == "" {
		return haSwitchState{}, errors.New("the primary did not say which it is")
	}
	m.syncCommitMu.Lock() // what an earlier switch started here ends first
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	self, err := m.identity()
	if err != nil {
		return haSwitchState{}, err
	}
	if m.restarting {
		return haSwitchState{}, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		return haSwitchState{
			Role:  "unknown",
			Epoch: m.cfg.Lease.Epoch,
			Hub:   self.ID,
			Error: cmp.Or(m.configLostReason, errHAConfigLost.Error()),
		}, nil
	}
	owner := m.cfg.Owner
	switch {
	case owner != nil && owner.Lost:
		return haSwitchState{}, errHAOwnerLost
	case owner != nil && owner.ID != "" && owner.ID != primary.ID:
		return haSwitchState{}, haOwnedError{owner.Name}
	}
	votes := m.primaryVotes
	prevInstalled := m.installed
	prevContactGen := m.contactGen
	prevClaimAt, prevClaimBoot := m.lastClaimAt, m.lastClaimBoot
	m.cfg.Owner = &haOwner{ID: primary.ID, Name: primary.Name}
	// Its answer to a probe may never get here. Only a probe sets this again, as a
	// claim may come late.
	m.primaryVotes = votes && primary.Votes
	m.lastClaimAt = m.now()
	m.lastClaimBoot = m.clock()
	m.contactGen++
	m.takeover = haTakeover{}
	m.primaryDownSince = time.Time{}
	// Durably void any installed receipt unless this claim is explicitly
	// continuing that exact unexpired operation at a non-superseded epoch.
	if m.installed != nil {
		keep := primary.ContinueOpID != "" &&
			m.installed.State == "installed" &&
			m.installed.OpID == primary.ContinueOpID &&
			!m.receiptExpiredLocked(m.installed) &&
			(primary.PrimaryEpoch == 0 || primary.PrimaryEpoch <= m.installed.Epoch)
		if !keep {
			m.installed = nil
		}
	}
	if m.instanceID == "" {
		m.instanceID = randomToken()
	}
	if err := m.saveConfigLocked(); err != nil {
		m.cfg.Owner, m.primaryVotes = owner, votes
		m.installed = prevInstalled
		m.contactGen = prevContactGen
		m.lastClaimAt, m.lastClaimBoot = prevClaimAt, prevClaimBoot
		return haSwitchState{}, fmt.Errorf("save the state: %w", err)
	}
	m.claim = haClaim{randomToken(), m.clock()}
	var handoverOpID, settledOpID string
	if m.hasLatestLocked() && m.cfg.LastTransition != nil {
		handoverOpID = m.cfg.LastTransition.OpID
	}
	if m.cfg.LastTransition != nil && m.cfg.LastTransition.Stage == "committed" {
		settledOpID = m.cfg.LastTransition.OpID
	}
	var inst *HAInstalledReceipt
	if m.installed != nil && m.installed.State == "installed" && !m.receiptExpiredLocked(m.installed) {
		inst = m.cloneInstalledLocked()
	}
	return haSwitchState{
		ID:            m.claim.id,
		Role:          m.role,
		Epoch:         m.cfg.Lease.Epoch,
		Latest:        m.hasLatestLocked(),
		Hub:           self.ID,
		InstanceID:    m.instanceID,
		BootLoadError: m.bootLoadErr,
		Warnings:      append([]string(nil), m.loadWarnings...),
		Installed:     inst,
		HandoverOpID:  handoverOpID,
		SettledOpID:   settledOpID,
	}, nil
}

func (m *haManager) hasLatestLocked() bool {
	last := m.cfg.LastTransition
	return m.role == "standby" && last != nil && last.Action == "failback" && last.WasActive && m.standbySnapSHA == ""
}

// forSwitch runs do for the switch that claimed this hub last. A primary of an
// older version has no ID, and is refused once this hub has an owner.
func (m *haManager) forSwitch(id string, do func() error) error {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	m.mu.RLock()
	last, owner, restarting := m.claim.id, m.cfg.Owner, m.restarting
	m.mu.RUnlock()
	if restarting {
		return errHARestarting
	}
	if id != last || id == "" && owner != nil {
		return errHAStaleSwitch
	}
	return do()
}

// askAsPrimary tells the standby which hub it is that asks.
func (m *haManager) askAsPrimary(ctx context.Context, standby WarmStandby, path string, out any) error {
	return m.askAsPrimaryOpts(ctx, standby, path, haClaimOpts{}, out)
}

func (m *haManager) askAsPrimaryOpts(ctx context.Context, standby WarmStandby, path string, opts haClaimOpts, out any) error {
	self, err := m.identity()
	if err != nil {
		return err
	}
	req := haClaimRequest{
		haOwner:      self,
		Votes:        m.votesOn(),
		ContinueOpID: opts.ContinueOpID,
		SettleOpID:   opts.SettleOpID,
		PrimaryEpoch: opts.PrimaryEpoch,
	}
	err = m.callPeer(ctx, m.httpClient, standby, http.MethodPost, standby.URL+path, req, out)
	if isPeerTooOld(err) {
		return errHAPeerTooOld
	}
	return err
}

// claimStandby starts a switch, or a further part of one that may have requests
// on the way. A standby of an older version cannot rule those out, so there is
// no switch with it.
func (m *haManager) claimStandby(ctx context.Context, standby WarmStandby) (peer haSwitchState, err error) {
	return m.claimStandbyWithOpts(ctx, standby, haClaimOpts{})
}

func (m *haManager) claimStandbyWithOpts(ctx context.Context, standby WarmStandby, opts haClaimOpts) (peer haSwitchState, err error) {
	sent := m.clock()
	if err := m.askAsPrimaryOpts(ctx, standby, haSwitchPath, opts, &peer); err != nil {
		return haSwitchState{}, err
	}
	if peer.Role == "unknown" {
		return peer, fmt.Errorf("%s state is unknown (%s): %w", standby.Name, cmp.Or(peer.Error, errHAConfigLost.Error()), errHAStateUnknown)
	}
	if peer.ID == "" || peer.Epoch == 0 || peer.Role != "primary" && peer.Role != "standby" {
		return haSwitchState{}, fmt.Errorf("unclear answer from %s", standby.Name)
	}
	if !opts.AllowAnyHub {
		wantHub := cmp.Or(opts.ExpectedHub, standby.HubID)
		if wantHub != "" && peer.Hub != wantHub {
			return haSwitchState{Role: "unknown", Hub: peer.Hub, InstanceID: peer.InstanceID}, fmt.Errorf("%w: standby identity changed (%q != %q)", errHAStateUnknown, peer.Hub, wantHub)
		}
		wantInst := cmp.Or(opts.ExpectedInstance, standby.InstanceID)
		if wantInst != "" && peer.InstanceID != wantInst {
			return haSwitchState{Role: "unknown", Hub: peer.Hub, InstanceID: peer.InstanceID}, fmt.Errorf("%w: standby instance changed (%q != %q)", errHAStateUnknown, peer.InstanceID, wantInst)
		}
	}
	m.mu.Lock()
	m.standbyClaim = haClaim{peer.ID, sent}
	m.mu.Unlock()
	return peer, nil
}

// recordVerifiedWarmHubLocked backfills a missing HubID/InstanceID on a warm
// standby only after the caller has verified the peer. It never overwrites an
// existing non-empty HubID or InstanceID.
func (m *haManager) recordVerifiedWarmHubLocked(standbyID, standbyURL, hubID, instanceID string) {
	idx := m.findWarmLocked(standbyID)
	if idx < 0 || m.cfg.WarmStandbys[idx].URL != standbyURL {
		return
	}
	if hubID != "" && m.cfg.WarmStandbys[idx].HubID == "" {
		m.cfg.WarmStandbys[idx].HubID = hubID
	}
	if instanceID != "" && m.cfg.WarmStandbys[idx].InstanceID == "" {
		m.cfg.WarmStandbys[idx].InstanceID = instanceID
	}
}

// claimUntil is when the answer to the latest claim is too old to act on.
func (m *haManager) claimUntil() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.standbyClaim.at + haClaimValid
}

// claimToEnable is for a standby that this primary is about to start using. It
// makes sure that it is no other hub's before it gets any data. Pairing a
// standby's identity (HubID + InstanceID) is permitted ONLY while the primary
// is clearly the sole writer and no handover is pending.
func (m *haManager) claimToEnable(ctx context.Context, standby *WarmStandby) error {
	m.mu.RLock()
	soleWriter := m.role == "primary" && m.cfg.Pending == nil && !m.configLost && !m.restarting && !m.cfg.Lease.Fenced
	epoch := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	if !soleWriter {
		return errHALeaseLocked
	}
	cctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
	defer cancel()
	peer, err := m.claimStandbyWithOpts(cctx, *standby, haClaimOpts{AllowAnyHub: true})
	if err != nil {
		return err
	}
	if peer.Role != "standby" {
		return fmt.Errorf("%s is not on standby, it takes writes", standby.Name)
	}
	if peer.Epoch > epoch {
		return fmt.Errorf("%s has data from a later epoch than this hub: see the runbook on how to set it up anew", standby.Name)
	}
	standby.HubID = peer.Hub
	standby.InstanceID = peer.InstanceID
	return nil
}

// takesDataFrom refuses the snapshot of a hub that this standby does not belong to.
func (m *haManager) takesDataFrom(primary string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.takesDataFromLocked(primary)
}

func (m *haManager) takesDataFromLocked(primary string) error {
	switch owner := m.cfg.Owner; {
	case owner == nil || owner.ID == primary && primary != "" || owner.ID == "" && !owner.Lost:
		return nil
	case owner.Lost:
		return errHAOwnerLost
	default:
		return haOwnedError{owner.Name}
	}
}

// startAfterClaim has a restarted primary take writes. While it was off the
// standby may have taken over, and a promotion may still be on its way there,
// so it needs the standby to say that it is on standby.
func (m *haManager) startAfterClaim(ctx context.Context) error {
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	defer m.switchMu.Unlock()
	m.mu.RLock()
	active, configured, lost, lease, provenEpoch := m.activeWarmLocked(), m.cfg.ActiveWarmID != "", m.configLost, m.cfg.Lease, m.provenEpoch
	var pendingCopy *HATransition
	if m.cfg.Pending != nil {
		cp := *m.cfg.Pending
		pendingCopy = &cp
	}
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()
	if lease.HolderID == "" {
		lease.HolderID = "primary"
	}
	epoch := lease.Epoch

	if lost || configured && active == nil {
		m.waitAtBoot(HABootWait{Reason: "config", Error: errHAConfigLost.Error()})
		return errHAConfigLost
	}
	if isPromoteSentPending(pendingCopy) {
		m.waitAtBoot(HABootWait{Reason: "unknown", Standby: standby.Name, Error: "promotion outcome unknown: confirm peer isolation manually"})
		return errHAStateUnknown
	}
	var until time.Duration
	var verifiedPeerHub string
	if configured {
		cctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
		peer, err := m.claimStandby(cctx, standby)
		cancel()
		if err != nil {
			wait := HABootWait{Reason: "unreachable", Standby: standby.Name, Error: err.Error()}
			var status haPeerStatusError
			if errors.As(err, &status) && status.code == http.StatusConflict {
				wait.Reason, wait.Owner = "refused", status.owner
				if status.owner != "" {
					wait.Reason = "owned"
				}
			} else if errors.Is(err, errHAPeerTooOld) {
				wait.Reason = "old"
			} else if errors.Is(err, errHAStateUnknown) {
				wait.Reason = "unknown"
			}
			m.waitAtBoot(wait)
			return fmt.Errorf("%s has not said that it is on standby: %w", standby.Name, err)
		}
		if nextOfSwitch("failback", lease, pendingCopy, provenEpoch, peer) != haNextWrite {
			floor := minProvenPeerEpoch(lease, pendingCopy, provenEpoch)
			if (peer.Role == "primary" && peer.Epoch >= floor) || peer.Epoch > max(epoch, floor) {
				m.fenceSelf(peer.Epoch, standby.ID, standby.Name, "standby already promoted at higher epoch")
				return errHALeaseHeld
			}
			_, rejectErr := nextOfSwitchReject(standby.Name, lease, pendingCopy, provenEpoch, peer)
			m.waitAtBoot(HABootWait{Reason: "unknown", Standby: standby.Name, Error: rejectErr.Error()})
			return rejectErr
		}
		verifiedPeerHub = peer.Hub
		until = m.claimUntil()
	} else {
		m.mu.Lock()
		m.stopVotesLocked() // a person has released the standby, and nobody else can take over
		m.mu.Unlock()
	}
	deadline, err := m.voteDeadline(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if verifiedPeerHub != "" {
		// Never silently backfill InstanceID on boot; InstanceID is only paired
		// explicitly via claimToEnable while primary is the sole writer.
		m.recordVerifiedWarmHubLocked(standby.ID, standby.URL, verifiedPeerHub, "")
	}
	err = m.saveLocalStateLocked()
	if err == nil && (m.role != "primary" || until > 0 && m.clock() > until) {
		err = errHASwitchChanged
	}
	if err != nil {
		m.mu.Unlock()
		return err
	}
	m.startWritingLocked()
	m.setLeaseDeadlineLocked(deadline)
	m.mu.Unlock()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return nil
}

func (m *haManager) bootWaitLocked() *HABootWait {
	if !m.needsBootArbitration {
		return nil
	}
	return m.bootWait
}

func (m *haManager) waitAtBoot(wait HABootWait) {
	m.mu.Lock()
	m.bootWait = &wait
	m.mu.Unlock()
}

// standbyGoesFirst says why this primary must not go to tag yet, "" if it may.
// After its restart it takes writes only once its standby answers a claim, and
// only a standby that is not older is sure to be able to.
func (s *Server) standbyGoesFirst(ctx context.Context, tag string) string {
	m := s.ha
	if s.node || m == nil || strings.TrimSpace(m.opts.LeaseURL) != "" {
		return ""
	}
	standby, ok := m.activeWarm()
	if !ok || !m.AcceptsBusinessWrites() { // nothing gets worse
		return ""
	}
	const wayOut = "备站修不好时，先在「设备 → 连接」关闭温备，再升级主服。"
	probe, err := m.ProbeStandby(ctx, standby.URL)
	if err != nil || !probe.Reachable {
		return fmt.Sprintf("主服没有升级：联系不上备站 %s。现在升级，主服重启后会停写，直到备站恢复。%s", standby.Name, wayOut)
	}
	if outdated(probe.Version, tag) {
		return fmt.Sprintf("主服没有升级：请先把备站 %s 从 %s 升到 %s。否则主服重启后会停写，直到备站升级。%s", standby.Name, probe.Version, tag, wayOut)
	}
	return ""
}
