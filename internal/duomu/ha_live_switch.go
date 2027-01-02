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

type haSwitchCopy struct {
	ready    bool
	sourceID string // only the outbound copy acknowledged by the standby
}

// Even when a copy fails we must check for a standby that has already
// taken over. A newer writer fences this hub independently of the switch.
func (m *haManager) prepareAndClaim(ctx context.Context, action string, standby WarmStandby, primaryWrites, standbyWrites bool, mayStop <-chan struct{}) (haSwitchState, haSwitchCopy, error) {
	var copied haSwitchCopy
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
			return peer, copied, m.switchNotStarted(err)
		}
		if peer.Role != "primary" {
			return peer, copied, nil
		}
	}
	var copyErr error
	if action == "failback" || primaryWrites {
		copied, copyErr = m.copyBeforeSwitch(ctx, action, standby)
		if copyErr != nil {
			m.closeLive("")
			copyErr = haPrepareError{copyErr}
		}
	}
	// Let the drill verify the standby and finish its stay before acquiring
	// the short-lived claim. Copying can run concurrently with both.
	if mayStop != nil {
		select {
		case <-mayStop:
		case <-ctx.Done():
		}
		if err := ctx.Err(); err != nil {
			return haSwitchState{}, copied, err
		}
	}
	peer, err := claim()
	if err == nil && primaryWrites && peer.Role == "primary" {
		return peer, copied, m.twoHubsWrite(standby, peer.Epoch)
	}
	if err = errors.Join(err, copyErr); err != nil {
		return peer, copied, m.switchNotStarted(err)
	}
	return peer, copied, nil
}

func (m *haManager) copyBeforeSwitch(ctx context.Context, action string, standby WarmStandby) (haSwitchCopy, error) {
	now := m.now()
	m.mu.Lock()
	m.preparing = &HAFailoverState{State: "preparing", Action: action, TargetID: standby.ID, StartedAt: now, UpdatedAt: now}
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.preparing = nil; m.mu.Unlock() }()

	var out haLiveAnswer
	var err error
	if action == "failback" {
		err = m.prepareLive(ctx, standby.URL, m.peerTokenFor(standby))
	} else {
		out, err = m.callLive(ctx, standby, haLivePreparePath)
		if isPeerTooOld(err) {
			err = errHALiveUnsupported
		}
	}
	if errors.Is(err, errHALiveUnsupported) {
		log.Printf("ha: %s without a copy made before: %v", action, err)
		return haSwitchCopy{}, nil
	}
	return haSwitchCopy{ready: err == nil, sourceID: out.SourceID}, err
}
