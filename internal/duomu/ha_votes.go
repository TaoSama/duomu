package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

// Automatic takeover without an arbiter of its own: the primary, the standby
// and one paired computer, the voter, have a vote each, and only two votes let
// a hub write. The primary has its own, so it needs one of the other two. The
// standby needs the voter's, and its own only once its last promise is over.
//
//   - The vote of the standby is a promise not to take over by itself for the
//     length of a lease. A restart need not remember it: the standby then has to
//     miss the primary for the whole grace period again, which is longer.
//   - The voter runs the arbiter, which saves the term, the holder and the lease
//     before it answers, see ha_voter.go.
//
// The primary measures each vote from before it asked, so its lease ends before
// the promise. Without votes it stops writing, and starts again the way it does
// after a restart: only when the standby says that it is on standby.
//
// All of it is off until a person has chosen the voter and then a grace period.
const (
	haVotePath    = "/api/ha/vote"
	haVoteTimeout = 4 * time.Second
)

var (
	errHANoVotes     = errors.New("neither the standby nor the voting computer has agreed that this hub may write")
	errHAVotesNotSet = errors.New("automatic takeover was not turned on: the standby and the voting computer both have to agree first, so check that they are online and updated")
	errHAVoterInUse  = errors.New("set the takeover to manual before you change the voting computer")
	errHAVoterGone   = errors.New("the voting computer is offline")
)

type haVoteRequest struct {
	haOwner
	TTLMS int64  `json:"ttl_ms"`
	URL   string `json:"url"` // where the primary has the standby
}

// Why the standby could not take over by itself, although it votes.
const (
	haBlockedByAddress = "address" // the primary has it under another one, so it gets no policy
	haBlockedByVoter   = "voter"   // the voter does not come to it
)

// haVotes is what one round of asking has brought.
type haVotes struct {
	until      time.Time // zero without a vote
	standbyErr error     // nil with its vote
	blocked    string    // what that one says, see haBlockedByVoter
	voterErr   error
	replaced   bool // the standby says that it takes writes
	refused    bool // the voter's vote is with the standby
}

// HAVoteStatus says who voted last, for the status.
type HAVoteStatus struct {
	MachineID string    `json:"machine_id"`
	On        bool      `json:"on"`
	Blocked   string    `json:"blocked,omitempty"` // no takeover by itself, although it is on
	StandbyAt time.Time `json:"standby_at,omitzero"`
	MachineAt time.Time `json:"machine_at,omitzero"`
}

// leasedLocked: this hub may write only while it has a lease.
func (m *haManager) leasedLocked() bool {
	return strings.TrimSpace(m.opts.LeaseURL) != "" || m.votes.On
}

// leaseOver also looks at the wall clock. The other one can stand still while
// the machine is suspended.
func leaseOver(now, deadline time.Time) bool {
	return !now.Before(deadline) || !now.Round(0).Before(deadline.Round(0))
}

func (s *Server) haPeerVote(w http.ResponseWriter, r *http.Request) {
	var ask haVoteRequest
	if !decode(w, r, &ask) {
		return
	}
	out, err := s.ensureHA().promiseTo(ask)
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

// promiseTo gives this standby's vote to its primary.
func (m *haManager) promiseTo(ask haVoteRequest) (haSwitchState, error) {
	m.syncCommitMu.Lock() // a takeover that has started ends first
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.restarting {
		return haSwitchState{}, errHARestarting
	}
	if m.configLost || m.role == "unknown" {
		return haSwitchState{}, errHAStateUnknown
	}
	if owner := m.cfg.Owner; owner == nil || owner.ID == "" || owner.ID != ask.ID {
		return haSwitchState{}, errHAStaleSwitch
	}
	if m.role == "standby" {
		prevInstalled := m.installed
		prevContactGen := m.contactGen
		prevClaimAt, prevClaimBoot := m.lastClaimAt, m.lastClaimBoot
		prevClaim := m.claim
		m.notePrimaryContactLocked()
		if err := m.saveLocalStateLocked(); err != nil {
			m.installed = prevInstalled
			m.contactGen = prevContactGen
			m.lastClaimAt, m.lastClaimBoot = prevClaimAt, prevClaimBoot
			m.claim = prevClaim
			return haSwitchState{}, fmt.Errorf("persist primary contact before vote: %w", err)
		}
		m.promised = m.clock() + time.Duration(ask.TTLMS)*time.Millisecond
	}
	return haSwitchState{Role: m.role, Epoch: m.cfg.Lease.Epoch, Blocked: m.blockedLocked(ask.URL)}, nil
}

func (m *haManager) blockedLocked(url string) string {
	if own, err := normalizeHAURL(m.opts.AdvertiseURL); err == nil && own != "" && !strings.EqualFold(own, url) {
		return haBlockedByAddress
	}
	if !m.voterLine.there() {
		return haBlockedByVoter
	}
	return ""
}

// askVotes asks both for a new lease. Needs the lease operation lock.
func (m *haManager) askVotes(ctx context.Context) haVotes {
	m.mu.RLock()
	ttl, epoch, voterEpoch := m.effectiveLeaseTTLLocked(m.cfg.GraceMin), m.cfg.Lease.Epoch, m.voterEpoch
	if m.cfg.GraceMin == 0 { // on the way out
		ttl = computeLeaseTTL(haDefaultGraceMin)
	}
	m.mu.RUnlock()

	var out haVotes
	sent := m.now()
	var peer haSwitchState
	asked := make(chan error, 1)
	go func() {
		standby, ok := m.activeWarm()
		if !ok {
			asked <- errHANoWarmActive
			return
		}
		self, err := m.identity()
		if err == nil {
			ctx, cancel := context.WithTimeout(ctx, haVoteTimeout)
			defer cancel()
			err = m.callPeer(ctx, m.httpClient, standby, http.MethodPost, standby.URL+haVotePath, haVoteRequest{self, ttl.Milliseconds(), standby.URL}, &peer)
		}
		asked <- err
	}()

	vctx, cancel := context.WithTimeout(ctx, haVoteTimeout)
	grant, until, err := m.renewArbiterLeaseBounded(vctx, voterEpoch, ttl)
	cancel()
	if out.standbyErr = <-asked; out.standbyErr == nil {
		out.replaced, out.blocked = peer.Role == "primary", peer.Blocked
		if peer.Role != "standby" {
			out.standbyErr = fmt.Errorf("its role is %q", peer.Role)
		}
	}
	if errors.Is(err, errHALeaseHeld) {
		out.refused = grant.HolderID != "" && grant.HolderID != m.leaseHolderID()
		// The standby has the voter's vote, but may have failed to take over
		// with it. Then it says so, and the vote comes back with a later term.
		if !out.refused || out.standbyErr == nil {
			vctx, cancel := context.WithTimeout(ctx, haVoteTimeout)
			grant, until, err = m.acquireArbiterLeaseBounded(vctx, max(epoch, grant.Epoch), ttl, "votes", 0)
			cancel()
		}
	}
	out.voterErr = err
	m.mu.Lock()
	defer m.mu.Unlock()
	if out.standbyErr == nil {
		out.until, m.votes.StandbyAt = computeLocalLeaseDeadline(sent, ttl, 0), sent
	}
	if err == nil {
		out.refused, m.voterEpoch, m.votes.MachineAt = false, grant.Epoch, m.now()
		if until.After(out.until) {
			out.until = until
		}
		if grant.AutoPolicy != nil {
			m.voterPolicy = grant.AutoPolicy.PolicyVersion
		}
	}
	return out
}

// voteDeadline is until when this hub may start writing, zero while it needs no
// votes for that. Needs the lease operation lock.
func (m *haManager) voteDeadline(ctx context.Context) (time.Time, error) {
	if !m.votesOn() {
		return time.Time{}, nil
	}
	until := m.askVotes(ctx).until
	if !until.After(m.now()) {
		return time.Time{}, errHANoVotes
	}
	return until, nil
}

// renewVotes keeps the primary writing. Needs the lease operation lock.
func (m *haManager) renewVotes(ctx context.Context) error {
	m.mu.RLock()
	epoch, gen := m.cfg.Lease.Epoch, m.leaseRenewGen
	m.mu.RUnlock()
	got := m.askVotes(ctx)
	m.mu.Lock()
	if !m.votes.On || m.role != "primary" || m.cfg.Lease.Epoch != epoch || m.leaseRenewGen != gen {
		m.mu.Unlock()
		return nil
	}
	if got.replaced {
		standby := m.activeWarmLocked()
		id, name := "", ""
		if standby != nil {
			id, name = standby.ID, standby.Name
		}
		m.fenceSelfLocked(epoch, id, name, "the standby has taken over")
		m.mu.Unlock()
		m.stopRuntimeAndDisconnect()
		return errHALeaseHeld
	}
	if leaseOver(m.now(), m.leaseExpiresAt) || got.refused && got.standbyErr != nil {
		m.mu.Unlock()
		log.Printf("ha: no votes: standby: %v, voting computer: %v", got.standbyErr, got.voterErr)
		m.pauseWriting()
		return errHANoVotes
	}
	if got.until.After(m.now()) {
		m.setLeaseDeadlineLocked(got.until)
	}
	if got.standbyErr == nil {
		m.votes.Blocked = got.blocked
	}
	m.settleVotesLocked()
	m.mu.Unlock()
	return nil
}

// pauseWriting is for a primary without votes. It goes on after a new claim,
// see startAfterClaim.
func (m *haManager) pauseWriting() {
	m.mu.Lock()
	if !m.votes.On || m.role != "primary" || m.needsBootArbitration {
		m.mu.Unlock()
		return
	}
	log.Printf("ha: writing stopped, there is no vote for this hub")
	m.setCommitLeaseLocked(time.Time{})
	m.setLeaseDeadlineLocked(time.Time{})
	m.needsBootArbitration = true
	m.mu.Unlock()
	m.stopRuntimeAndDisconnect()
	m.wakeLeaseLoop()
}

// startVotes makes writing depend on votes. This comes before the standby may
// take over by itself, and only once both have shown that they can vote.
func (m *haManager) startVotes(ctx context.Context) error {
	if _, ok := m.activeWarm(); !ok || m.voter() == "" || strings.TrimSpace(m.opts.LeaseURL) != "" || m.votesOn() {
		return nil
	}
	if err := m.lockLeaseOp(ctx); err != nil {
		return err
	}
	defer m.unlockLeaseOp()
	if !m.AcceptsBusinessWrites() {
		return errHALeaseLocked
	}
	got := m.askVotes(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if got.standbyErr != nil || got.voterErr != nil || !got.until.After(m.now()) {
		log.Printf("ha: automatic takeover was not turned on: standby: %v, voting computer: %v", got.standbyErr, got.voterErr)
		return errHAVotesNotSet
	}
	m.votes.On = true
	if err := m.saveLocalStateLocked(); err != nil {
		m.votes.On = false
		return err
	}
	m.setLeaseDeadlineLocked(got.until)
	return nil
}

// tellVoter gives the voter a policy that has just changed.
func (m *haManager) tellVoter(ctx context.Context) {
	m.mu.RLock()
	known := m.votes.MachineID == "" || m.voterPolicy == m.policyVersion
	m.mu.RUnlock()
	if known || strings.TrimSpace(m.opts.LeaseURL) != "" || m.lockLeaseOp(ctx) != nil {
		return
	}
	defer m.unlockLeaseOp()
	m.askVotes(ctx)
}

// settleVotesLocked ends the voting once the standby can no longer take over by
// itself: it knows, or the voter does.
func (m *haManager) settleVotesLocked() {
	active := m.activeWarmLocked()
	if m.votes.On && (active == nil || m.cfg.GraceMin == 0 && (!active.PolicySyncPending || m.voterPolicy == m.policyVersion)) {
		m.stopVotesLocked()
	}
}

func (m *haManager) stopVotesLocked() {
	if !m.votes.On {
		return
	}
	m.votes.On, m.votes.Blocked = false, ""
	if err := m.saveLocalStateLocked(); err != nil {
		m.votes.On = true // goes on needing them, which is safe
		log.Printf("ha: stop voting: %v", err)
		return
	}
	if m.role != "primary" || m.leaseExpiresAt.IsZero() {
		return
	}
	m.setLeaseDeadlineLocked(time.Time{})
}

func (m *haManager) votesOn() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.votes.On
}

func (m *haManager) voter() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.votes.MachineID
}

// SetVoter chooses the computer with the third vote, "" for none. That changes
// nothing yet: a grace period chosen after this turns the voting on.
func (m *haManager) SetVoter(id string) error {
	if id != "" && (m.opts.Standby || !m.isWorkingMachineID(id)) {
		return errHAColdNotWorker
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.votes.On {
		return errHAVoterInUse
	}
	old := m.votes
	m.votes = HAVoteStatus{MachineID: id}
	m.voterEpoch, m.voterPolicy = 0, 0
	if err := m.saveLocalStateLocked(); err != nil {
		m.votes = old
		return err
	}
	return nil
}

func (s *Server) setHAVoter(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MachineID string `json:"machine_id"`
	}
	if !decode(w, r, &body) {
		return
	}
	ha := s.ensureHA()
	if err := ha.SetVoter(strings.TrimSpace(body.MachineID)); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
}

// voteToTakeOver gets this standby the two votes for an automatic takeover and
// the epoch for it. Needs syncCommitMu, so that no new promise comes in between.
func (m *haManager) voteToTakeOver(ctx context.Context, epoch, policy uint64) (uint64, error) {
	m.mu.RLock()
	grace := time.Duration(m.cfg.GraceMin) * time.Minute
	since := m.primaryDownSince
	free := m.primaryVotes && m.clock() >= m.promised && !since.IsZero() && m.now().Sub(since) >= grace
	m.mu.RUnlock()
	if !free {
		return 0, fmt.Errorf("%w: the primary was there just now", errHALeaseHeld)
	}
	ttl := m.effectiveLeaseTTL(int(grace / time.Minute))
	grant, _, err := m.acquireArbiterLeaseBounded(ctx, epoch, ttl, "auto_failover", policy)
	if errors.Is(err, errHALeaseHeld) && grant.Epoch > epoch { // it has seen terms that this standby has not
		grant, _, err = m.acquireArbiterLeaseBounded(ctx, grant.Epoch, ttl, "auto_failover", policy)
	}
	if err != nil {
		return 0, fmt.Errorf("get the vote of the computer: %w", err)
	}
	return max(epoch, grant.Epoch), nil
}
