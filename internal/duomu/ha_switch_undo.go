package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	haUndoPath = "/api/ha/undo"

	haTransitionUndone = "demotion-undone"
	haTransitionByHand = "released-by-hand" // by the steps in docs/runbook/ha-router.md
	haLeaseRollback    = "rollback"

	haUndoTimeout = time.Minute
)

var (
	errHANotLatest     = errors.New("this hub does not have the latest data")
	errHASwitchChanged = errors.New("the state changed during the switch")
)

func (s *Server) haPeerUndoDemotion(w http.ResponseWriter, r *http.Request) {
	var body haSwitchState
	if !decode(w, r, &body) {
		return
	}
	m := s.ensureHA()
	var out haSwitchState
	err := m.forSwitch(body.ID, func() (err error) {
		out, err = m.undoDemotionLocked(r.Context(), body)
		return err
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// haNext is how a switch goes on from a primary that was stopped earlier.
type haNext int

const (
	haNextNone    haNext = iota // nobody can tell where the latest data is
	haNextWrite                 // the primary takes writes again
	haNextPromote               // promote the standby, the primary has the latest data
	haNextDone                  // the standby was promoted
	haNextDemote                // demote the standby and get its data
	haNextPull                  // it is demoted, get its data
)

func isPromoteSentStage(stage string) bool {
	return stage == "promote_sent" || stage == "promote_uncertain"
}

func isPromoteSentPending(p *HATransition) bool {
	return p != nil && p.Action != "failback" && isPromoteSentStage(p.Stage)
}

func isFailbackDemotedPending(p *HATransition) bool {
	return p != nil && p.Action == "failback" &&
		(p.Stage == "failback_sync_pending" || p.Stage == "failback_installing" || p.Stage == "failback_installed")
}

// minProvenPeerEpoch returns the highest generation this hub has already
// served, promoted to, confirmed peer demotion at, installed during failback,
// or persisted in provenEpoch across undo/restart/retry. A hub never takes
// over data from a peer older than this floor and never clears its pending
// record until the peer proves a generation >= floor.
func minProvenPeerEpoch(lease HALease, pending *HATransition, provenEpoch uint64) uint64 {
	floor := max(lease.Epoch, provenEpoch)
	if pending != nil && pending.Epoch > floor {
		if pending.Action != "failback" || isFailbackDemotedPending(pending) {
			floor = pending.Epoch
		}
	}
	return floor
}

// nextOfSwitch is the only place that says what may follow on what. lease and
// pending are what this stopped primary saved, peer is the standby answering a
// claim. While the demoted standby has the latest data, nothing but getting it
// from there or undoing the demotion (undoFailback) may follow. Once a
// promotion has been sent and not proven (promote_sent / promote_uncertain), a
// peer answering standby at a lower epoch cannot prove it never promoted and
// rolled back, so every caller gets haNextNone ("unknown, needs the manual
// isolation check"). Likewise, a peer older than minProvenPeerEpoch (already
// served, proven, or installed) is always rejected with haNextNone.
func nextOfSwitch(action string, lease HALease, pending *HATransition, provenEpoch uint64, peer haSwitchState) haNext {
	back := action == "failback"
	toStandby := pending != nil && pending.Action != "failback"
	promoteSent := isPromoteSentPending(pending)
	floor := minProvenPeerEpoch(lease, pending, provenEpoch)

	if peer.Role == "unknown" || peer.Role == "" {
		return haNextNone
	}
	if peer.Role == "primary" {
		if peer.Epoch < floor {
			return haNextNone
		}
		switch {
		case back:
			return haNextDemote
		case toStandby:
			return haNextDone
		}
		return haNextNone
	}
	if peer.Role != "standby" {
		return haNextNone
	}
	if promoteSent {
		// Only a standby that explicitly promoted and later demoted at >= floor
		// with Latest data may be pulled back via failback. Any lower-epoch or
		// non-latest standby reply cannot prove it was not rolled back after
		// promoting, so every path stays unknown and refuses to reopen writes.
		if back && peer.Latest && pending.Epoch > 0 && peer.Epoch >= floor {
			return haNextDemote
		}
		return haNextNone
	}
	switch {
	case pending != nil && !toStandby && back && peer.Epoch == pending.Epoch && peer.Epoch >= floor:
		return haNextPull
	case peer.Latest && (lease.Fenced || lease.HolderID != "primary" || peer.Epoch > lease.Epoch):
		if back && peer.Epoch >= floor {
			return haNextDemote // once more, this hub does not know of the first time
		}
	case toStandby && peer.Epoch < pending.Epoch && (pending.OpID == "" || peer.SettledOpID != pending.OpID), // promote was never sent and standby never promoted
		pending == nil && lease.HolderID == "primary" && peer.Epoch <= lease.Epoch: // only the arbiter stopped this hub
		if back {
			return haNextWrite
		}
		return haNextPromote
	}
	return haNextNone
}

// nextOfSwitchReject builds the shared peerRole and error (wrapping
// errHAStateUnknown) whenever nextOfSwitch returns haNextNone.
func nextOfSwitchReject(standbyName string, lease HALease, pending *HATransition, provenEpoch uint64, peer haSwitchState) (string, error) {
	toStandby := pending != nil && pending.Action != "failback"
	floor := minProvenPeerEpoch(lease, pending, provenEpoch)
	if peer.Role == "primary" && peer.Epoch < floor {
		return "unknown", fmt.Errorf("%w: %s is primary at stale epoch %d < confirmed epoch %d: check which hub has the latest data, see the runbook", errHAStateUnknown, standbyName, peer.Epoch, floor)
	}
	if toStandby && peer.Role == "standby" {
		if (pending.Epoch > 0 && peer.Epoch >= pending.Epoch) || (pending.OpID != "" && peer.SettledOpID == pending.OpID) {
			return "standby", fmt.Errorf("%w: %s may have promoted (epoch=%d settled_op=%q) and later stepped down: pull back from standby before writing", errHAStateUnknown, standbyName, peer.Epoch, peer.SettledOpID)
		}
		if isPromoteSentPending(pending) {
			return "unknown", fmt.Errorf("%w: promote was already sent (op %s); %s answering standby (epoch=%d) cannot prove it was not rolled back after promoting: confirm peer isolation or recover manually", errHAStateUnknown, pending.OpID, standbyName, peer.Epoch)
		}
	}
	if peer.Epoch < floor && (pending == nil || pending.Action == "failback" || isPromoteSentPending(pending)) {
		return "unknown", fmt.Errorf("%w: %s is %s at stale epoch %d < confirmed epoch %d: check which hub has the latest data, see the runbook", errHAStateUnknown, standbyName, peer.Role, peer.Epoch, floor)
	}
	peerRole := peer.Role
	if peerRole == "" || peerRole == "unknown" || isPromoteSentPending(pending) {
		peerRole = "unknown"
	}
	return peerRole, fmt.Errorf("%w: %s is %s from epoch %d, which does not fit what is known here: check which hub has the latest data, see the runbook", errHAStateUnknown, standbyName, peer.Role, peer.Epoch)
}

// switchNotStarted is for a standby that could not be claimed: neither hub has
// been asked to change.
func (m *haManager) switchNotStarted(err error) error {
	m.mu.Lock()
	if m.failover.State == "uncertain" {
		peerRole := ""
		if errors.Is(err, errHAStateUnknown) {
			peerRole = "unknown"
		}
		m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = peerRole, err.Error(), m.now()
	}
	m.mu.Unlock()
	return fmt.Errorf("not switched: %w", err)
}

// twoHubsWrite is for a standby that takes writes while this hub does too. The
// later epoch counts, as each promotion has a later one than the hub it takes
// over from. With the same epoch nobody can tell which to keep.
func (m *haManager) twoHubsWrite(standby WarmStandby, epoch uint64) error {
	m.mu.RLock()
	own := m.cfg.Lease.Epoch
	m.mu.RUnlock()
	if epoch <= own {
		return fmt.Errorf("%s takes writes too, from epoch %d, and this hub from %d: stop %s and check its data", standby.Name, epoch, own, standby.Name)
	}
	err := fmt.Errorf("%s has taken over with epoch %d, so this hub no longer takes writes", standby.Name, epoch)
	m.fenceSelf(epoch, standby.ID, standby.Name, err.Error())
	return err
}

// switchOpenLocked: the standby must stay the same until the primary takes
// writes again. While a switch runs, switchMu sees to that.
func (m *haManager) switchOpenLocked() bool {
	return m.isLeaseHeldByStandbyLocked() || m.cfg.Pending != nil || m.needsBootArbitration && m.cfg.ActiveWarmID != ""
}

// switchUnchanged returns a check, under m.mu, that this hub is still where the
// claim left it.
func (m *haManager) switchUnchanged(claim string, standby WarmStandby, stage string) func() error {
	return func() error {
		active, p := m.activeWarmLocked(), m.cfg.Pending
		if p == nil {
			p = &HATransition{TargetID: standby.ID}
		}
		if m.standbyClaim.id != claim || m.role != "fenced" || p.Stage != stage || p.TargetID != standby.ID ||
			active == nil || active.ID != standby.ID || active.URL != standby.URL {
			return errHASwitchChanged
		}
		return nil
	}
}

// undoDemotionLocked takes writes again after the demotion for a failback at
// the epoch of ask. The database is still the one from before: nothing was installed
// since. Needs syncCommitMu.
func (m *haManager) undoDemotionLocked(ctx context.Context, ask haSwitchState) (haSwitchState, error) {
	epoch, id := ask.Epoch, ask.ID
	m.mu.RLock()
	last, lease, role, latest := m.cfg.LastTransition, m.cfg.Lease, m.role, m.hasLatestLocked()
	m.mu.RUnlock()
	next := epoch + 1
	if role == "primary" && last != nil && last.Action == haTransitionUndone && last.Epoch == next && lease.Epoch == next {
		return haSwitchState{ID: id, Role: role, Epoch: next}, nil // asked twice
	}
	if role != "standby" || last == nil || last.Epoch != epoch || lease.Epoch != epoch {
		return haSwitchState{}, errHAStaleSwitch
	}
	if !latest {
		return haSwitchState{}, errHANotLatest
	}
	unchanged := func() error {
		if m.role != "standby" || m.cfg.Lease != lease {
			return errHASwitchChanged
		}
		return nil
	}
	next, err := m.startWriting(ctx, next, haLeaseRollback, 0, unchanged, func(epoch uint64) {
		m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
		m.cfg.LastTransition = &HATransition{Epoch: epoch, Action: haTransitionUndone, Holder: m.primaryName(), Stage: "committed", CommittedAt: m.now()}
	})
	if err != nil {
		return haSwitchState{}, err
	}
	return haSwitchState{ID: id, Role: "primary", Epoch: next}, nil
}

// takeWritesAgain makes this fenced primary active at epoch, after a claim
// that found the standby passive.
func (m *haManager) takeWritesAgain(ctx context.Context, claim string, standby WarmStandby, epoch uint64, cause error) error {
	m.mu.RLock()
	stage, action := "", m.failover.Action
	if m.cfg.Pending != nil {
		stage = m.cfg.Pending.Stage
	}
	m.mu.RUnlock()
	_, err := m.startWriting(ctx, epoch, haLeaseRollback, m.claimUntil(), m.switchUnchanged(claim, standby, stage), func(uint64) {
		m.failover = HAFailoverState{State: "idle", UpdatedAt: m.now()}
		if cause != nil {
			m.failover.Error = cause.Error()
		}
	})
	if err != nil {
		return m.stayUncertain(action, standby, 3, "standby", err)
	}
	return nil
}

// startWriting is the one way back to writing for a hub that was stopped for a
// switch. It goes on at epoch, or at the later one that the arbiter grants.
// unchanged and change are called under m.mu, right before and in the change.
// With until it has to be done by that time on m.clock.
func (m *haManager) startWriting(ctx context.Context, epoch uint64, reason string, until time.Duration, unchanged func() error, change func(epoch uint64)) (uint64, error) {
	if msg := m.bootLoadError(); msg != "" {
		return 0, fmt.Errorf("%w: %s", errHABootLoadFailed, msg)
	}
	m.mu.RLock()
	lost := m.configLost
	m.mu.RUnlock()
	if lost {
		return 0, errHAConfigLost
	}
	if reason == haLeaseRollback {
		if err := m.restoreRouterBase(); err != nil {
			log.Printf("ha: restore the Router checkpoint: %v", err) // memory stays read-only until it is verified
		}
	}
	m.mu.RLock()
	graceMin := m.cfg.GraceMin
	m.mu.RUnlock()
	var deadline time.Time
	if strings.TrimSpace(m.opts.LeaseURL) != "" {
		if err := m.lockLeaseOp(ctx); err != nil {
			return 0, err
		}
		defer m.unlockLeaseOp()
		grant, leaseUntil, err := m.acquireArbiterLeaseBounded(ctx, epoch, m.effectiveLeaseTTL(graceMin), reason, 0)
		if err != nil {
			return 0, fmt.Errorf("acquire the exclusive lease: %w", err)
		}
		epoch, deadline = grant.Epoch, leaseUntil
	} else if m.votesOn() {
		if err := m.lockLeaseOp(ctx); err != nil {
			return 0, err
		}
		defer m.unlockLeaseOp()
		var err error
		if deadline, err = m.voteDeadline(ctx); err != nil {
			return 0, err
		}
	}
	if err := m.commitWriting(epoch, deadline, until, unchanged, change); err != nil {
		if !deadline.IsZero() {
			_ = m.releaseArbiterLease(ctx, epoch)
		}
		return 0, err
	}
	m.watch.writesStart("start")
	m.closeLive("")
	m.wakeLeaseLoop()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return epoch, nil
}

func (m *haManager) commitWriting(epoch uint64, deadline time.Time, until time.Duration, unchanged func() error, change func(epoch uint64)) error {
	if m.srv != nil {
		m.srv.haWriteMu.Lock()
		defer m.srv.haWriteMu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := unchanged(); err != nil {
		return err
	}
	if isPromoteSentPending(m.cfg.Pending) {
		return fmt.Errorf("%w: cannot reopen writes while promote outcome is unproven", errHAStateUnknown)
	}
	role, cfg, failover, prevInstalled := m.role, m.cfg, m.failover, m.installed
	m.role, m.cfg.PersistedRole = "primary", "primary"
	m.cfg.Lease = HALease{Epoch: epoch, Holder: m.primaryName(), HolderID: "primary", HolderURL: m.opts.AdvertiseURL, UpdatedAt: m.now()}
	if role == "fenced" {
		m.cfg.Lease.HolderURL = m.primaryURL()
	}
	m.cfg.Pending = nil
	m.installed = nil
	m.autoFailedSnapSHA = ""
	m.autoWaitReason = ""
	m.startWritingLocked()
	m.primaryDownSince = time.Time{}
	m.setLeaseDeadlineLocked(deadline)
	change(epoch)
	err := m.saveConfigLocked()
	if err == nil && until > 0 && m.clock() > until { // nobody has seen the new role yet
		err = errHASwitchChanged
	}
	if err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.failover, m.installed = role, cfg, failover, prevInstalled
		return fmt.Errorf("save the lease: %w", errors.Join(err, m.saveLocalStateLocked()))
	}
	return nil
}

// restoreRouterBase goes back to the Router tree this hub started from. Handing
// the database over for the failback had made the current one the base.
func (m *haManager) restoreRouterBase() error {
	m.mu.RLock()
	db := m.db
	m.mu.RUnlock()
	if db == nil {
		return nil
	}
	var origin []byte
	err := db.QueryRow("SELECT v FROM kv WHERE k=?", haRouterOriginKey).Scan(&origin)
	if errors.Is(err, sql.ErrNoRows) { // it never got one from the other hub
		return removeIfThere(filepath.Join(m.dataDir, haRouterBaseName))
	}
	if err != nil {
		return err
	}
	return saveHARouterState(m.dataDir, haRouterBaseName, origin)
}

// routerAfterRelease comes after a person had this hub take writes. If they
// put another router/ here, they took the records about the last one away:
// deletion records are good for one directory only. What is there now is then
// where it starts from.
func (m *haManager) routerAfterRelease() error {
	_, err := os.Lstat(filepath.Join(m.dataDir, haRouterPublishedName))
	if err == nil {
		return m.restoreRouterBase()
	}
	if !errors.Is(err, fs.ErrNotExist) || m.db == nil {
		return err
	}
	if _, err := m.db.Exec("DELETE FROM kv WHERE k IN (?,?,?)", haRouterOriginKey, haRouterHeaderKey, haRouterTreeKey); err != nil {
		return err
	}
	return removeIfThere(filepath.Join(m.dataDir, haRouterBaseName))
}

// stayUncertain leaves this hub without writes. peer is the role of the standby,
// "" if it did not answer or may still change on a request it was sent.
func (m *haManager) stayUncertain(action string, standby WarmStandby, step int, peer string, cause error) error {
	m.mu.Lock()
	m.failover.State, m.failover.Action, m.failover.TargetID, m.failover.Step = "uncertain", action, standby.ID, step
	m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = peer, cause.Error(), m.now()
	m.mu.Unlock()
	return fmt.Errorf("%w: %w", errHAUncertainState, cause)
}

// undoFailback has the standby take writes again after a failback failed that
// had demoted it. This hub is still fenced.
func (m *haManager) undoFailback(ctx context.Context, standby WarmStandby, cause error) error {
	const step = 2
	m.mu.RLock()
	configLost := m.configLost
	lease := m.cfg.Lease
	provenEpoch := m.provenEpoch
	var pendingCopy *HATransition
	var pendingHub, pendingInst, pendingOpID, pendingStage string
	var pendingEpoch uint64
	if m.cfg.Pending != nil {
		cp := *m.cfg.Pending
		pendingCopy = &cp
		pendingHub = cp.TargetHubID
		pendingInst = cp.TargetInstanceID
		pendingEpoch = cp.Epoch
		pendingOpID = cp.OpID
		pendingStage = cp.Stage
	}
	m.mu.RUnlock()
	if configLost {
		return m.stayUncertain("failback", standby, step, "unknown", errors.Join(cause, errHAConfigLost))
	}
	expectedHub := cmp.Or(pendingHub, standby.HubID)
	expectedInst := cmp.Or(pendingInst, standby.InstanceID)
	if expectedInst == "" {
		return m.stayUncertain("failback", standby, step, "unknown", errors.Join(cause, fmt.Errorf("%w: failback undo lacks peer instance identity", errHAStateUnknown)))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), haUndoTimeout)
	defer cancel()
	peer, err := m.claimStandbyWithOpts(ctx, standby, haClaimOpts{
		SettleOpID:       pendingOpID,
		ExpectedHub:      expectedHub,
		ExpectedInstance: expectedInst,
	})
	if err != nil {
		peerRole := ""
		if errors.Is(err, errHAStateUnknown) || peer.Role == "unknown" {
			peerRole = "unknown"
		}
		return m.stayUncertain("failback", standby, step, peerRole, fmt.Errorf("%w; %v", cause, err))
	}
	if expectedHub != "" && peer.Hub != expectedHub {
		return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby identity changed (%q != %q)", cause, peer.Hub, expectedHub))
	}
	if peer.InstanceID != expectedInst {
		return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby instance changed (%q != %q)", cause, peer.InstanceID, expectedInst))
	}
	next := nextOfSwitch("failback", lease, pendingCopy, provenEpoch, peer)
	if next != haNextDemote && next != haNextPull {
		peerRole, rejectErr := nextOfSwitchReject(standby.Name, lease, pendingCopy, provenEpoch, peer)
		if peerRole != "primary" {
			peerRole = "unknown"
		}
		return m.stayUncertain("failback", standby, step, peerRole, errors.Join(cause, rejectErr))
	}
	epoch := peer.Epoch
	floor := minProvenPeerEpoch(lease, pendingCopy, provenEpoch)
	if peer.Role == "primary" {
		if peer.Epoch < floor || (pendingEpoch > 0 && peer.Epoch < pendingEpoch) {
			return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby primary at stale epoch %d < %d", cause, peer.Epoch, max(floor, pendingEpoch)))
		}
	} else {
		if next != haNextPull || peer.Role != "standby" {
			return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; unexpected standby role %q during undo", cause, peer.Role))
		}
		if pendingEpoch > 0 && peer.Epoch != pendingEpoch {
			return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby epoch %d != handover epoch %d during undo", cause, peer.Epoch, pendingEpoch))
		}
		if (pendingStage == "failback_installed" || pendingStage == "failback_installing" || pendingEpoch > 0) && !peer.Latest {
			return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby no longer holds latest failback data during undo", cause))
		}
		if pendingOpID != "" && peer.HandoverOpID != pendingOpID {
			return m.stayUncertain("failback", standby, step, "unknown", fmt.Errorf("%w; standby handover op %q != %q during undo", cause, peer.HandoverOpID, pendingOpID))
		}
		// From here on it may take writes at any time, even if its answer gets
		// lost, so what was installed here from it is no longer good. Durably
		// persist the proven demotion epoch floor AND void any installed
		// receipt BEFORE sending /api/ha/undo.
		m.mu.Lock()
		opID := pendingOpID
		if m.cfg.Pending != nil && m.cfg.Pending.OpID != "" {
			opID = m.cfg.Pending.OpID
		}
		prevInstalled := m.installed
		prevPending := m.cfg.Pending
		prevProven := m.provenEpoch
		m.raiseProvenEpochLocked(epoch)
		m.installed = nil
		m.cfg.Pending = &HATransition{Epoch: epoch, Action: "failback", OpID: opID, TargetID: standby.ID, TargetURL: standby.URL, TargetHubID: expectedHub, TargetInstanceID: expectedInst, Holder: m.primaryName(), Stage: "failback_uncertain", StartedAt: m.now()}
		err := m.saveLocalStateLocked()
		if err != nil {
			m.installed = prevInstalled
			m.cfg.Pending = prevPending
			m.provenEpoch = prevProven
		}
		m.mu.Unlock()
		if err != nil {
			return m.stayUncertain("failback", standby, step, peer.Role, fmt.Errorf("%w; save the state: %v", cause, err))
		}
		if err := m.releaseArbiterLease(ctx, epoch); err != nil {
			log.Printf("ha: release the exclusive lease: %v", err)
		}
		var out haSwitchState
		err = m.callPeer(ctx, m.httpClient, standby, http.MethodPut, standby.URL+haUndoPath, haSwitchState{ID: peer.ID, Epoch: epoch}, &out)
		if err == nil && (out.Role != "primary" || out.Epoch <= epoch) {
			err = fmt.Errorf("unclear answer from %s", standby.Name)
		}
		if err != nil {
			return m.stayUncertain("failback", standby, step, "", fmt.Errorf("%w; %v", cause, err))
		}
		epoch = out.Epoch
	}
	m.mu.Lock()
	m.cfg.Pending = nil
	m.cfg.Lease = HALease{Epoch: epoch, Holder: standby.Name, HolderID: standby.ID, HolderURL: standby.URL, Fenced: true, UpdatedAt: m.now()}
	m.failover = HAFailoverState{State: "standby", Action: "failback", OpID: pendingOpID, TargetID: standby.ID, Error: cause.Error(), UpdatedAt: m.now()}
	if pendingOpID != "" {
		m.lastOp = &HALastOp{ID: pendingOpID, Action: "failback", State: "failed", Error: cause.Error(), FinishedAt: m.now()}
	}
	err = m.saveLocalStateLocked()
	m.mu.Unlock()
	if err != nil {
		log.Printf("ha: save that %s takes writes again: %v", standby.Name, err) // the saved state is as safe
	}
	return fmt.Errorf("not switched, %s takes writes again: %w", standby.Name, cause)
}

// failoverLocked adds the switches that can lead out of the state.
func (m *haManager) failoverLocked() HAFailoverState {
	if m.preparing != nil {
		return *m.preparing
	}
	st, p := m.failover, m.cfg.Pending
	if st.State != "uncertain" {
		return st
	}
	switch {
	case p == nil || p.Action == "failback" || st.StandbyRole == "primary" || isPromoteSentPending(p):
		st.Actions = []string{"failback"}
	default:
		st.Actions = []string{"failback", "drill"}
	}
	return st
}
