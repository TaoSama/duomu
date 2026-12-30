package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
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
	haSwitchPath = "/api/ha/switch"

	haClaimTimeout = 10 * time.Second
	haClaimValid   = 30 * time.Second
	haClaimQuiet   = time.Minute
)

var (
	errHAStaleSwitch = errors.New("this belongs to an earlier switch")
	errHAPeerTooOld  = errors.New("the standby has an older version and cannot confirm that an earlier request is void: update the standby first")
	errHAOwnerLost   = errors.New("this standby was paired before, but the record of its primary is gone: see the runbook")
	errHAConfigLost  = errors.New("the record of the standby is missing or unreadable")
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

// haTakeoverEarly says how many seconds are left.
type haTakeoverEarly int

func (e haTakeoverEarly) Error() string {
	return fmt.Sprintf("the primary may have been in contact just now: try again in %d s", int(e))
}

// haClaim is the latest claim, on the standby with the time it came, on the
// primary with the time it was sent.
type haClaim struct {
	id string
	at time.Duration
}

// haSwitchState is a hub answering a claim, or the undoing of its demotion.
type haSwitchState struct {
	ID    string `json:"id"`
	Role  string `json:"role"`
	Epoch uint64 `json:"epoch"`
	// It took writes until it was demoted, and nothing has replaced its data.
	Latest bool `json:"latest,omitempty"`
}

// HABootWait is why a primary does not take writes since its restart.
type HABootWait struct {
	Reason  string `json:"reason"` // "unreachable" | "owned" | "refused" | "config"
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
	var primary haOwner
	if !decode(w, r, &primary) {
		return
	}
	out, err := s.ensureHA().claimSwitch(primary)
	var owned haOwnedError
	switch {
	case errors.As(err, &owned):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "owner": owned.owner})
	case errors.Is(err, errHAOwnerLost):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

// claimSwitch gives this hub to a new switch of its primary. The first primary
// to claim it becomes its owner. What it answers is saved.
func (m *haManager) claimSwitch(primary haOwner) (haSwitchState, error) {
	if primary.ID == "" {
		return haSwitchState{}, errors.New("the primary did not say which it is")
	}
	m.syncCommitMu.Lock() // what an earlier switch started here ends first
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := m.cfg.Owner
	switch {
	case owner != nil && owner.Lost:
		return haSwitchState{}, errHAOwnerLost
	case owner != nil && owner.ID != "" && owner.ID != primary.ID:
		return haSwitchState{}, haOwnedError{owner.Name}
	}
	m.cfg.Owner = &haOwner{ID: primary.ID, Name: primary.Name}
	if err := m.saveConfigLocked(); err != nil {
		m.cfg.Owner = owner
		return haSwitchState{}, fmt.Errorf("save the state: %w", err)
	}
	m.claim = haClaim{randomToken(), m.clock()}
	return haSwitchState{ID: m.claim.id, Role: m.role, Epoch: m.cfg.Lease.Epoch, Latest: m.hasLatestLocked()}, nil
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
	last, owner := m.claim.id, m.cfg.Owner
	m.mu.RUnlock()
	if id != last || id == "" && owner != nil {
		return errHAStaleSwitch
	}
	return do()
}

// takeoverWaitLocked is how long a person has to wait before this hub can take over,
// because its primary was there just now. An arbiter settles that by itself.
func (m *haManager) takeoverWaitLocked() time.Duration {
	if m.cfg.Owner == nil || strings.TrimSpace(m.opts.LeaseURL) != "" {
		return 0
	}
	return max(0, m.claim.at+haClaimQuiet-m.clock())
}

// takeOver promotes this hub because a person said that the primary is off. That
// was about the epoch and claim seen, so a claim in between makes it void.
func (m *haManager) takeOver(seen haClaim, epoch uint64) (HALease, error) {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	m.mu.RLock()
	same, wait := m.claim == seen, m.takeoverWaitLocked()
	if m.role == "primary" { // maybe asked twice, which promoteLocalLocked can tell
		same, wait = true, 0
	}
	m.mu.RUnlock()
	if wait > 0 {
		return HALease{}, haTakeoverEarly(math.Ceil(wait.Seconds()))
	}
	if !same {
		return HALease{}, errHAStaleSwitch
	}
	return m.promoteUnasked(epoch+1, "outage-promote", m.primaryName(), m.opts.AdvertiseURL, "", 0)
}

// claimStandby starts a switch, or a further part of one that may have requests
// on the way. legacy: the standby has an older version. Its role is from the
// health check then, and earlier requests may still change it.
func (m *haManager) claimStandby(ctx context.Context, standby WarmStandby) (peer haSwitchState, legacy bool, err error) {
	self, err := m.identity()
	if err != nil {
		return haSwitchState{}, false, err
	}
	sent := m.clock()
	err = m.callPeer(ctx, m.httpClient, standby, http.MethodPost, standby.URL+haSwitchPath, self, &peer)
	if legacy = isPeerTooOld(err); legacy {
		var ph peerHealthPayload
		if ph, _, err = m.queryConfirmedPeerHealth(ctx, standby); err == nil && !ph.Router.Supported {
			err = errHARouterUpgrade
		}
		peer = haSwitchState{Role: ph.Role, Epoch: ph.Epoch}
	}
	if err != nil {
		return haSwitchState{}, legacy, err
	}
	if peer.ID == "" && !legacy || peer.Epoch == 0 || peer.Role != "primary" && peer.Role != "standby" {
		return haSwitchState{}, legacy, fmt.Errorf("unclear answer from %s", standby.Name)
	}
	m.mu.Lock()
	m.standbyClaim = haClaim{peer.ID, sent}
	m.mu.Unlock()
	return peer, legacy, nil
}

// claimUntil is when the answer to the latest claim is too old to act on.
func (m *haManager) claimUntil() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.standbyClaim.at + haClaimValid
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
	active, configured, lost, epoch := m.activeWarmLocked(), m.cfg.ActiveWarmID != "", m.configLost, m.cfg.Lease.Epoch
	var standby WarmStandby
	if active != nil {
		standby = *active
	}
	m.mu.RUnlock()

	if lost || configured && active == nil {
		m.waitAtBoot(HABootWait{Reason: "config", Error: errHAConfigLost.Error()})
		return errHAConfigLost
	}
	var until time.Duration
	if configured {
		cctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
		peer, _, err := m.claimStandby(cctx, standby)
		cancel()
		if err != nil {
			wait := HABootWait{Reason: "unreachable", Standby: standby.Name, Error: err.Error()}
			var status haPeerStatusError
			if errors.As(err, &status) && status.code == http.StatusConflict {
				wait.Reason, wait.Owner = "refused", status.owner
				if status.owner != "" {
					wait.Reason = "owned"
				}
			}
			m.waitAtBoot(wait)
			return fmt.Errorf("%s has not said that it is on standby: %w", standby.Name, err)
		}
		if peer.Role != "standby" || peer.Epoch > epoch {
			m.fenceSelf(peer.Epoch, standby.ID, standby.Name, "standby already promoted at higher epoch")
			return errHALeaseHeld
		}
		until = m.claimUntil()
	}
	m.mu.Lock()
	err := m.saveLocalStateLocked()
	if err == nil && (m.role != "primary" || until > 0 && m.clock() > until) {
		err = errHASwitchChanged
	}
	if err != nil {
		m.mu.Unlock()
		return err
	}
	m.needsBootArbitration, m.bootWait = false, nil
	m.mu.Unlock()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return nil
}

func (m *haManager) waitAtBoot(wait HABootWait) {
	m.mu.Lock()
	m.bootWait = &wait
	m.mu.Unlock()
}
