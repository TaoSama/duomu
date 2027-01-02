package duomu

import (
	"context"
	"errors"
	"time"
)

const (
	kbHeartbeatTimeout    = 6 * time.Second
	kbOwnerStartupTimeout = 45 * time.Second
)

func (p *kbPlacement) refreshReady(ctx context.Context) (kbOwnerView, error) {
	if recovery := p.record.Recovery; recovery != nil && !recovery.Started {
		p.publish(kbStatusOff, kbOwnerView{Error: "接管已暂存，等待确认启动"})
		return kbOwnerView{}, nil
	}
	if !p.host.currentSuper().kb.currentSettings().Enabled {
		last := p.view.Load()
		p.publish(kbStatusOff, kbOwnerView{Status: kbStatusOff})
		// Disconnect already pauses the node and its expiring lease is a
		// fallback if the explicit pause cannot be delivered.
		if last.Status != kbStatusOff {
			ctx, cancel := context.WithTimeout(ctx, kbHeartbeatTimeout)
			defer cancel()
			if p.record.Machine == "" {
				p.local.pause()
			} else if err := p.nodeControl(ctx, p.record.Machine, "pause", p.record.Epoch, nil, nil); err != nil {
				p.log("pause disabled owner", err)
			}
		}
		return kbOwnerView{Status: kbStatusOff}, nil
	}
	if p.verifyHAOwner {
		// An inactive owner with a WAL must copy and check the whole catalog.
		// Its deadline must not consume any of the activation budget.
		checkCtx, cancel := context.WithTimeout(ctx, kbOwnerStartupTimeout)
		err := p.verifyHAReady(checkCtx)
		cancel()
		if err != nil {
			p.publish(kbStatusError, kbOwnerView{Issue: "ha_check_failed", Error: err.Error()})
			return kbOwnerView{}, err
		}
		p.verifyHAOwner = false
	}
	// A cold activation can also need schema migrations. Keep ordinary
	// renewals short so that a stalled RPC does not outlive the lease.
	timeout := kbHeartbeatTimeout
	if !p.view.Load().hasSourceLease() {
		timeout = kbOwnerStartupTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	owner, err := p.activate(ctx, p.record.Machine, kbOwnerActivation{Config: p.configuration(p.record.Epoch), AsyncRefresh: true})
	if err != nil {
		// A failed renewal does not revoke an unexpired lease on a connected node.
		last := p.view.Load()
		var statusErr *nodeStatusError
		if p.record.Machine != "" && last.Machine == p.record.Machine && last.Epoch == p.record.Epoch &&
			last.hasSourceLease() && !errors.As(err, &statusErr) {
			if _, clientErr := p.client(p.record.Machine); clientErr == nil {
				return owner, err
			}
		}
		p.publishUnavailable(p.record.Machine, err, kbOwnerView{})
		return owner, err
	}
	p.observeRemoteModelOutcomes(owner)
	p.publish(owner.Status, owner)
	return owner, nil
}
