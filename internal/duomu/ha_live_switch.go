package duomu

import (
	"context"
	"errors"
	"log"
)

var errHALiveUnsupported = errors.New("the peer does not support pre-transfer")

type haPrepareError struct{ cause error }

func (e haPrepareError) Error() string {
	return "pre-transfer failed, writes continue; please try again: " + e.cause.Error()
}

// Even when a copy fails we must check for a standby that has already
// taken over. A newer writer fences this hub independently of the switch.
func (m *haManager) prepareAndClaim(ctx context.Context, action string, standby WarmStandby, primaryWrites, standbyWrites bool) (haSwitchState, bool, error) {
	claim := func() (haSwitchState, error) {
		cctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
		defer cancel()
		return m.claimStandby(cctx, standby)
	}
	if action == "failback" && !standbyWrites {
		// A recovery can have two stopped hubs. If the standby still writes,
		// copy first and renew the short-lived claim afterwards.
		peer, err := claim()
		if err != nil {
			return peer, false, m.switchNotStarted(err)
		}
		if peer.Role != "primary" {
			return peer, false, nil
		}
	}
	var copied bool
	var copyErr error
	if action == "failback" || primaryWrites {
		copied, copyErr = m.copyBeforeSwitch(ctx, action, standby)
		if copyErr != nil {
			m.closeLive("")
			copyErr = haPrepareError{copyErr}
		}
	}
	peer, err := claim()
	if err == nil && primaryWrites && peer.Role == "primary" {
		return peer, false, m.twoHubsWrite(standby, peer.Epoch)
	}
	if err = errors.Join(err, copyErr); err != nil {
		return peer, false, m.switchNotStarted(err)
	}
	return peer, copied, nil
}

func (m *haManager) copyBeforeSwitch(ctx context.Context, action string, standby WarmStandby) (bool, error) {
	now := m.now()
	m.mu.Lock()
	m.preparing = &HAFailoverState{State: "preparing", Action: action, TargetID: standby.ID, StartedAt: now, UpdatedAt: now}
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.preparing = nil; m.mu.Unlock() }()

	var err error
	if action == "failback" {
		err = m.prepareLive(ctx, standby.URL, m.peerTokenFor(standby))
	} else {
		_, err = m.callLive(ctx, standby, haLivePreparePath)
		if isPeerTooOld(err) {
			err = errHALiveUnsupported
		}
	}
	if errors.Is(err, errHALiveUnsupported) {
		log.Printf("ha: %s without a copy made before: %v", action, err)
		return false, nil
	}
	return err == nil, err
}
