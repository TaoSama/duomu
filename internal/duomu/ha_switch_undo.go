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

// A switch that fails goes back to the hub that took writes before. At no time
// may both take writes, so a hub starts again only after the other one has
// confirmed that it does not and, for this epoch, never will: each request has
// the epoch it is about, and a hub that has seen a later one refuses it. That
// holds for requests that arrive late or twice, and after a restart, since a
// hub saves the epoch before it answers. Without a confirmation, as from an
// older version, neither takes writes until somebody tries again.
const (
	haUndoPath = "/api/ha/undo"

	haUndoPromote = "promote" // the promotion of the standby at this epoch
	haUndoDemote  = "demote"  // its demotion

	haTransitionVoid   = "promotion-void"
	haTransitionUndone = "demotion-undone"
	haStageUndoing     = "failback_undoing" // the standby may take writes again at any time

	haUndoTimeout = time.Minute
)

var (
	errHAStaleUndo   = errors.New("this belongs to an earlier switch")
	errHANeverActive = errors.New("this hub did not take writes before the demotion")
)

type haUndoRequest struct {
	What  string `json:"what"`
	Epoch uint64 `json:"epoch"`
}

type haUndoAnswer struct {
	Role  string `json:"role"`
	Epoch uint64 `json:"epoch"`
}

func (s *Server) haPeerUndo(w http.ResponseWriter, r *http.Request) {
	var body haUndoRequest
	if !decode(w, r, &body) {
		return
	}
	m := s.ensureHA()
	var (
		out haUndoAnswer
		err error
	)
	switch body.What {
	case haUndoPromote:
		out, err = m.voidPromotion(body.Epoch)
	case haUndoDemote:
		out, err = m.undoDemotion(r.Context(), body.Epoch)
	default:
		err = errors.New("unknown undo")
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// voidPromotion makes sure that this standby is never promoted at epoch, or
// answers that it already is.
func (m *haManager) voidPromotion(epoch uint64) (haUndoAnswer, error) {
	m.syncCommitMu.Lock() // not while it is being promoted
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	last := m.cfg.LastTransition
	switch {
	case m.role == "primary" && m.cfg.Lease.Epoch >= epoch:
		return haUndoAnswer{Role: m.role, Epoch: m.cfg.Lease.Epoch}, nil
	case m.role != "standby":
		return haUndoAnswer{}, errHANotStandby
	case epoch > m.cfg.Lease.Epoch:
		// The snapshot it has is from an earlier epoch now. Until the next sync
		// it cannot be promoted at a later one either.
		m.cfg.Lease.Epoch, m.cfg.Lease.UpdatedAt = epoch, m.now()
		m.cfg.LastTransition = &HATransition{Epoch: epoch, Action: haTransitionVoid, Stage: "committed", CommittedAt: m.now()}
	case epoch < m.cfg.Lease.Epoch || last == nil || last.Action != haTransitionVoid || last.Epoch != epoch:
		return haUndoAnswer{}, errHAStaleUndo
	}
	if err := m.saveLocalStateLocked(); err != nil { // again for a repeated request
		return haUndoAnswer{}, fmt.Errorf("save the void promotion: %w", err)
	}
	return haUndoAnswer{Role: m.role, Epoch: epoch}, nil
}

// undoDemotion takes writes again after the demotion for a failback at epoch.
// The database is still the one from before: nothing was installed since.
func (m *haManager) undoDemotion(ctx context.Context, epoch uint64) (haUndoAnswer, error) {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	m.mu.RLock()
	last, lease, role, snap := m.cfg.LastTransition, m.cfg.Lease, m.role, m.standbySnapSHA
	m.mu.RUnlock()
	next := epoch + 1
	if role == "primary" && last != nil && last.Action == haTransitionUndone && last.Epoch == next && lease.Epoch == next {
		return haUndoAnswer{Role: role, Epoch: next}, nil // asked twice
	}
	if role != "standby" || last == nil || last.Action != "failback" || last.Epoch != epoch || lease.Epoch != epoch || snap != "" {
		return haUndoAnswer{}, errHAStaleUndo
	}
	if !last.WasActive {
		return haUndoAnswer{}, errHANeverActive
	}
	next, err := m.startWriting(ctx, next, func(epoch uint64) {
		m.kbSnapshotOwner, m.kbPeerOwner, m.kbPeerID = nil, nil, ""
		m.cfg.LastTransition = &HATransition{Epoch: epoch, Action: haTransitionUndone, Holder: m.primaryName(), Stage: "committed", CommittedAt: m.now()}
	})
	if err != nil {
		return haUndoAnswer{}, err
	}
	return haUndoAnswer{Role: "primary", Epoch: next}, nil
}

// takeWritesAgain makes this fenced primary active at epoch. The caller has
// made sure that the standby is not.
func (m *haManager) takeWritesAgain(ctx context.Context, epoch uint64, cause error) error {
	_, err := m.startWriting(ctx, epoch, func(uint64) {
		m.failover = HAFailoverState{State: "idle", UpdatedAt: m.now()}
		if cause != nil {
			m.failover.Error = cause.Error()
		}
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errHAUncertainState, err)
	}
	return nil
}

// startWriting makes this hub, stopped for a switch, active again at epoch or
// at the later one that the arbiter grants. change is called under m.mu.
func (m *haManager) startWriting(ctx context.Context, epoch uint64, change func(epoch uint64)) (uint64, error) {
	if err := m.restoreRouterBase(); err != nil {
		log.Printf("ha: restore the Router checkpoint: %v", err) // memory stays read-only until it is verified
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
		grant, until, err := m.acquireArbiterLeaseBounded(ctx, epoch, m.effectiveLeaseTTL(graceMin), "rollback", 0)
		if err != nil {
			return 0, fmt.Errorf("acquire the exclusive lease again: %w", err)
		}
		epoch, deadline = grant.Epoch, until
	}
	m.mu.Lock()
	role, cfg, failover := m.role, m.cfg, m.failover
	m.role, m.cfg.PersistedRole = "primary", "primary"
	m.cfg.Lease = HALease{Epoch: epoch, Holder: m.primaryName(), HolderID: "primary", HolderURL: m.opts.AdvertiseURL, UpdatedAt: m.now()}
	if role == "fenced" {
		m.cfg.Lease.HolderURL = m.primaryURL()
	}
	m.cfg.Pending = nil
	m.needsBootArbitration = false
	m.primaryDownSince = time.Time{}
	if !deadline.IsZero() {
		m.setLeaseDeadlineLocked(deadline)
	}
	change(epoch)
	if err := m.saveConfigLocked(); err != nil {
		m.stopLeaseTimerLocked()
		m.setCommitLeaseLocked(time.Time{})
		m.leaseExpiresAt = time.Time{}
		m.role, m.cfg, m.failover = role, cfg, failover
		m.mu.Unlock()
		return 0, fmt.Errorf("save the lease: %w", err)
	}
	m.mu.Unlock()
	m.wakeLeaseLoop()
	if m.srv != nil {
		m.srv.startActiveRuntime()
	}
	return epoch, nil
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

func (m *haManager) askUndo(ctx context.Context, standby WarmStandby, what string, epoch uint64) (haUndoAnswer, error) {
	var out haUndoAnswer
	err := m.callPeer(ctx, m.httpClient, standby, http.MethodPut, standby.URL+haUndoPath, haUndoRequest{What: what, Epoch: epoch}, &out)
	if isPeerTooOld(err) {
		err = fmt.Errorf("%s has an older version and cannot confirm it: %w", standby.Name, err)
	}
	return out, err
}

// confirmNotPromoted asks the standby to rule out its promotion at epoch.
// active: too late, it takes writes.
func (m *haManager) confirmNotPromoted(ctx context.Context, standby WarmStandby, epoch uint64) (active bool, err error) {
	out, err := m.askUndo(ctx, standby, haUndoPromote, epoch)
	switch {
	case err != nil:
		return false, err
	case out.Role == "primary" && out.Epoch >= epoch:
		return true, nil
	case out.Role == "standby" && out.Epoch == epoch:
		return false, nil
	}
	return false, fmt.Errorf("unclear answer from %s", standby.Name)
}

// stayUncertain leaves this hub without writes. peer is the role of the standby,
// "" if it did not answer or may still change on a request it was sent.
func (m *haManager) stayUncertain(action string, standby WarmStandby, step int, peer string, cause error) error {
	m.mu.Lock()
	m.failover.State, m.failover.Action, m.failover.TargetID, m.failover.Step = "uncertain", action, standby.ID, step
	m.failover.StandbyRole, m.failover.Error, m.failover.UpdatedAt = peer, cause.Error(), m.now()
	m.mu.Unlock()
	return fmt.Errorf("%w: %v", errHAUncertainState, cause)
}

// undoFailback has the standby take writes again after a failback failed that
// had demoted it. This hub is still fenced.
func (m *haManager) undoFailback(ctx context.Context, standby WarmStandby, step int, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), haUndoTimeout)
	defer cancel()
	ph, _, err := m.queryConfirmedPeerHealth(ctx, standby)
	if err != nil {
		return m.stayUncertain("failback", standby, step, "", fmt.Errorf("%w; %v", cause, err))
	}
	epoch := ph.Epoch
	if ph.Role != "primary" {
		// From here on it may take writes at any time, even if its answer gets
		// lost. The next failback has to demote it again, at a later epoch.
		m.mu.Lock()
		m.cfg.Pending = &HATransition{Epoch: epoch, Action: "failback", TargetID: standby.ID, TargetURL: standby.URL, Holder: m.primaryName(), Stage: haStageUndoing, StartedAt: m.now()}
		err := m.saveLocalStateLocked()
		m.mu.Unlock()
		if err != nil {
			return m.stayUncertain("failback", standby, step, ph.Role, fmt.Errorf("%w; save the state: %v", cause, err))
		}
		if err := m.releaseArbiterLease(ctx, epoch); err != nil {
			log.Printf("ha: release the exclusive lease: %v", err)
		}
		out, err := m.askUndo(ctx, standby, haUndoDemote, epoch)
		if err == nil && (out.Role != "primary" || out.Epoch <= epoch) {
			err = fmt.Errorf("unclear answer from %s", standby.Name)
		}
		if err != nil {
			role := ""
			if isPeerTooOld(err) {
				role = ph.Role
			}
			return m.stayUncertain("failback", standby, step, role, fmt.Errorf("%w; %v", cause, err))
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
