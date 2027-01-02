package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// A standby that a primary no longer uses must not take over any more, or both
// it and the primary could take writes. So before the primary changes to
// another standby or to none, it has the old one drop its owner. Without one a
// standby refuses to take over until a primary claims it again.
const haReleasePath = "/api/ha/release"

var errHAUnpaired = errors.New("this standby belongs to no primary now, so it cannot take over: pair it again first")

// haStillThereError is for a standby that cannot be released. A person has to
// make sure that it is off.
type haStillThereError struct {
	standby string
	cause   error
}

func (e haStillThereError) Error() string {
	return fmt.Sprintf("standby %s did not confirm that it will not take over (%v): shut it down or cut its network, then confirm that it is off", e.standby, e.cause)
}

// unpairedLocked: a new standby has no record at all.
func (m *haManager) unpairedLocked() bool {
	return m.cfg.Owner != nil && m.cfg.Owner.ID == ""
}

func (s *Server) haPeerRelease(w http.ResponseWriter, r *http.Request) {
	var primary haOwner
	if !decode(w, r, &primary) {
		return
	}
	if err := s.ensureHA().dropOwner(primary); err != nil {
		writeHAError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// dropOwner is asked for by primary, which has to be the owner if there is one.
func (m *haManager) dropOwner(primary haOwner) error {
	m.syncCommitMu.Lock() // a takeover that has started ends first
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := m.cfg.Owner
	if m.role != "standby" {
		return errHANotStandby
	}
	if owner != nil && owner.ID != "" && owner.ID != primary.ID {
		return haOwnedError{owner.Name}
	}
	prevProven := m.provenEpoch
	m.cfg.Owner = &haOwner{}
	m.provenEpoch = m.cfg.Lease.Epoch
	if err := m.saveConfigLocked(); err != nil {
		m.cfg.Owner = owner
		m.provenEpoch = prevProven
		return fmt.Errorf("save the state: %w", err)
	}
	m.claim.id = randomToken()
	return nil
}

func (m *haManager) releaseStandby(ctx context.Context, standby WarmStandby) error {
	ctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
	defer cancel()
	err := m.askAsPrimary(ctx, standby, haReleasePath, nil)
	var status haPeerStatusError
	if errors.As(err, &status) && status.owner != "" {
		return nil // it is another hub's, and takes over for that one only
	}
	return err
}

// changeStandby comes right before next, nil for none, replaces the standby in
// use. oldOff: a person has made sure that the old one is off. With an arbiter
// that is not needed, as the old one gets no lease.
func (m *haManager) changeStandby(ctx context.Context, next *WarmStandby, oldOff bool) error {
	old, ok := m.activeWarm()
	if !ok || next != nil && (next.URL == old.URL || next.HubID != "" && next.HubID == old.HubID) {
		return nil // or only its address is another
	}
	if err := m.releaseStandby(ctx, old); err != nil {
		if !oldOff && strings.TrimSpace(m.opts.LeaseURL) == "" {
			return haStillThereError{old.Name, err}
		}
		log.Printf("ha: %s was not released: %v", old.Name, err)
	}
	m.mu.Lock()
	m.stopVotesLocked() // the next one has not shown that it can vote
	m.mu.Unlock()
	if next != nil { // it may be the same hub after all
		return m.claimToEnable(ctx, next)
	}
	return nil
}
