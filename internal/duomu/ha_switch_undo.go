package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// Only one hub may take writes, also when a switch fails, is asked for twice, or
// has requests that arrive late. The standby settles that in one place. Each
// switch has a number and claims the standby with it first. The standby saves
// the number before it answers with its role, and from then on is promoted or
// demoted only by requests that have it. So the answer stays true until this switch itself
// asks for a change, and a hub starts to take writes again only on such an
// answer. If there is none, or the standby has an older version, both stay as
// they are until somebody tries again.
//
// Numbers only go up. A primary that lost its own, on a new machine or from a
// backup, learns the last one from the standby and goes on after it. Of two
// hubs that both claim a standby the later one counts. Of two that both take
// writes the one with the later epoch does, see twoHubsWrite.
const (
	haSwitchPath = "/api/ha/switch"
	haUndoPath   = "/api/ha/undo"

	haTransitionUndone = "demotion-undone"
	haLeaseRollback    = "rollback"

	haClaimTimeout = 10 * time.Second
	haUndoTimeout  = time.Minute
)

var (
	errHAStaleSwitch   = errors.New("this belongs to an earlier switch")
	errHANeverActive   = errors.New("this hub did not take writes before the demotion")
	errHASwitchChanged = errors.New("the state changed during the switch")
	errHAPeerTooOld    = errors.New("the standby has an older version and cannot confirm that an earlier request is void")
)

// haSwitchState is a hub answering a claim, or the undoing of its demotion.
type haSwitchState struct {
	Op    uint64 `json:"op"`
	Role  string `json:"role"`
	Epoch uint64 `json:"epoch"`
}

func (s *Server) haPeerClaimSwitch(w http.ResponseWriter, r *http.Request) {
	var body haSwitchState
	if !decode(w, r, &body) {
		return
	}
	out, err := s.ensureHA().claimSwitch(body.Op)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) haPeerUndoDemotion(w http.ResponseWriter, r *http.Request) {
	var body haSwitchState
	if !decode(w, r, &body) {
		return
	}
	m := s.ensureHA()
	var out haSwitchState
	err := m.forSwitch(body.Op, func() (err error) {
		out, err = m.undoDemotionLocked(r.Context(), body.Epoch)
		return err
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// claimSwitch gives this hub to the switch op. An op that is not later than the
// last one changes nothing, and the answer has the last one.
func (m *haManager) claimSwitch(op uint64) (haSwitchState, error) {
	m.syncCommitMu.Lock() // what an earlier switch started here ends first
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if op > m.cfg.SwitchOp {
		m.cfg.SwitchOp = op
		if err := m.saveLocalStateLocked(); err != nil {
			return haSwitchState{}, fmt.Errorf("save the switch: %w", err)
		}
	}
	return haSwitchState{Op: m.cfg.SwitchOp, Role: m.role, Epoch: m.cfg.Lease.Epoch}, nil
}

// forSwitch runs do if the switch op is the one that claimed this hub. A
// primary of an older version has no numbers, and is refused after a claim.
func (m *haManager) forSwitch(op uint64, do func() error) error {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	m.mu.RLock()
	last := m.cfg.SwitchOp
	m.mu.RUnlock()
	if op != last {
		return errHAStaleSwitch
	}
	return do()
}

// claimStandby starts a switch, or a further part of one that may have requests
// on the way. legacy: the standby has an older version. Its role is from the
// health check then, and earlier requests may still change it.
func (m *haManager) claimStandby(ctx context.Context, standby WarmStandby) (peer haSwitchState, legacy bool, err error) {
	for range 3 {
		m.mu.Lock()
		m.cfg.SwitchOp = max(m.cfg.SwitchOp, peer.Op) + 1
		op := m.cfg.SwitchOp
		err := m.saveLocalStateLocked()
		m.mu.Unlock()
		if err != nil {
			return peer, false, fmt.Errorf("save the switch: %w", err)
		}
		peer = haSwitchState{}
		err = m.callPeer(ctx, m.httpClient, standby, http.MethodPost, standby.URL+haSwitchPath, haSwitchState{Op: op}, &peer)
		if isPeerTooOld(err) {
			ph, _, err := m.queryConfirmedPeerHealth(ctx, standby)
			if err == nil && !ph.Router.Supported {
				err = errHARouterUpgrade
			}
			return haSwitchState{Op: op, Role: ph.Role, Epoch: ph.Epoch}, true, err
		}
		if err != nil {
			return peer, false, err
		}
		if peer.Op > op { // it knows of a later one
			continue
		}
		if peer.Op != op || peer.Role != "primary" && peer.Role != "standby" {
			break
		}
		return peer, false, nil
	}
	return peer, false, fmt.Errorf("unclear answer from %s", standby.Name)
}

// switchNotStarted is for a standby that could not be claimed: neither hub has
// been asked to change.
func (m *haManager) switchNotStarted(err error) error {
	m.mu.Lock()
	if m.failover.State == "uncertain" {
		m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = "", err.Error(), m.now()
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

// switchOpenLocked: the standby must stay the same until the switch is over.
func (m *haManager) switchOpenLocked() bool {
	return m.isLeaseHeldByStandbyLocked() || m.cfg.Pending != nil || m.failover.State == "switching"
}

// switchUnchanged returns a check, under m.mu, that this hub is still where the
// switch op left it.
func (m *haManager) switchUnchanged(op uint64, standby WarmStandby, stage string) func() error {
	return func() error {
		active, p := m.activeWarmLocked(), m.cfg.Pending
		if m.cfg.SwitchOp != op || m.role != "fenced" || p == nil || p.Stage != stage || p.TargetID != standby.ID ||
			active == nil || active.ID != standby.ID || active.URL != standby.URL {
			return errHASwitchChanged
		}
		return nil
	}
}

// undoDemotionLocked takes writes again after the demotion for a failback at
// epoch. The database is still the one from before: nothing was installed
// since. Needs syncCommitMu.
func (m *haManager) undoDemotionLocked(ctx context.Context, epoch uint64) (haSwitchState, error) {
	m.mu.RLock()
	last, lease, role, snap, op := m.cfg.LastTransition, m.cfg.Lease, m.role, m.standbySnapSHA, m.cfg.SwitchOp
	m.mu.RUnlock()
	next := epoch + 1
	if role == "primary" && last != nil && last.Action == haTransitionUndone && last.Epoch == next && lease.Epoch == next {
		return haSwitchState{Op: op, Role: role, Epoch: next}, nil // asked twice
	}
	if role != "standby" || last == nil || last.Action != "failback" || last.Epoch != epoch || lease.Epoch != epoch || snap != "" {
		return haSwitchState{}, errHAStaleSwitch
	}
	if !last.WasActive {
		return haSwitchState{}, errHANeverActive
	}
	unchanged := func() error {
		if m.role != "standby" || m.cfg.Lease != lease {
			return errHASwitchChanged
		}
		return nil
	}
	next, err := m.startWriting(ctx, next, haLeaseRollback, unchanged, func(epoch uint64) {
		m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
		m.cfg.LastTransition = &HATransition{Epoch: epoch, Action: haTransitionUndone, Holder: m.primaryName(), Stage: "committed", CommittedAt: m.now()}
	})
	if err != nil {
		return haSwitchState{}, err
	}
	return haSwitchState{Op: op, Role: "primary", Epoch: next}, nil
}

// takeWritesAgain makes this fenced primary active at epoch, for the switch op
// that has claimed the standby and found it passive.
func (m *haManager) takeWritesAgain(ctx context.Context, op uint64, standby WarmStandby, epoch uint64, cause error) error {
	m.mu.RLock()
	stage, action := "", m.failover.Action
	if m.cfg.Pending != nil {
		stage = m.cfg.Pending.Stage
	}
	m.mu.RUnlock()
	_, err := m.startWriting(ctx, epoch, haLeaseRollback, m.switchUnchanged(op, standby, stage), func(uint64) {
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
func (m *haManager) startWriting(ctx context.Context, epoch uint64, reason string, unchanged func() error, change func(epoch uint64)) (uint64, error) {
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
		grant, until, err := m.acquireArbiterLeaseBounded(ctx, epoch, m.effectiveLeaseTTL(graceMin), reason, 0)
		if err != nil {
			return 0, fmt.Errorf("acquire the exclusive lease: %w", err)
		}
		epoch, deadline = grant.Epoch, until
	}
	if err := m.commitWriting(epoch, deadline, unchanged, change); err != nil {
		if !deadline.IsZero() {
			_ = m.releaseArbiterLease(ctx, epoch)
		}
		return 0, err
	}
	m.wakeLeaseLoop()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return epoch, nil
}

func (m *haManager) commitWriting(epoch uint64, deadline time.Time, unchanged func() error, change func(epoch uint64)) error {
	if m.srv != nil {
		m.srv.haWriteMu.Lock()
		defer m.srv.haWriteMu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := unchanged(); err != nil {
		return err
	}
	role, cfg, failover := m.role, m.cfg, m.failover
	m.role, m.cfg.PersistedRole = "primary", "primary"
	m.cfg.Lease = HALease{Epoch: epoch, Holder: m.primaryName(), HolderID: "primary", HolderURL: m.opts.AdvertiseURL, UpdatedAt: m.now()}
	if role == "fenced" {
		m.cfg.Lease.HolderURL = m.primaryURL()
	}
	m.cfg.Pending = nil
	m.needsBootArbitration = false
	m.primaryDownSince = time.Time{}
	m.setLeaseDeadlineLocked(deadline)
	change(epoch)
	if err := m.saveConfigLocked(); err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.failover = role, cfg, failover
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), haUndoTimeout)
	defer cancel()
	peer, legacy, err := m.claimStandby(ctx, standby)
	if err == nil && legacy && peer.Role != "primary" {
		return m.stayUncertain("failback", standby, step, peer.Role, fmt.Errorf("%w; %v", cause, errHAPeerTooOld))
	}
	if err != nil {
		return m.stayUncertain("failback", standby, step, "", fmt.Errorf("%w; %v", cause, err))
	}
	epoch := peer.Epoch
	if peer.Role != "primary" {
		// From here on it may take writes at any time, even if its answer gets
		// lost, so what was installed here from it is no longer good.
		m.mu.Lock()
		m.cfg.Pending = &HATransition{Epoch: epoch, Action: "failback", TargetID: standby.ID, TargetURL: standby.URL, Holder: m.primaryName(), Stage: "failback_uncertain", StartedAt: m.now()}
		err := m.saveLocalStateLocked()
		m.mu.Unlock()
		if err != nil {
			return m.stayUncertain("failback", standby, step, peer.Role, fmt.Errorf("%w; save the state: %v", cause, err))
		}
		if err := m.releaseArbiterLease(ctx, epoch); err != nil {
			log.Printf("ha: release the exclusive lease: %v", err)
		}
		var out haSwitchState
		err = m.callPeer(ctx, m.httpClient, standby, http.MethodPut, standby.URL+haUndoPath, haSwitchState{Op: peer.Op, Epoch: epoch}, &out)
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
	m.failover = HAFailoverState{State: "standby", Action: "failback", TargetID: standby.ID, Error: cause.Error(), UpdatedAt: m.now()}
	err = m.saveLocalStateLocked()
	m.mu.Unlock()
	if err != nil {
		log.Printf("ha: save that %s takes writes again: %v", standby.Name, err) // the saved state is as safe
	}
	return fmt.Errorf("not switched, %s takes writes again: %w", standby.Name, cause)
}
