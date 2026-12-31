package duomu

import (
	"context"
	"time"
)

const (
	routerViewInterval   = 750 * time.Millisecond
	routerViewMaxBackoff = 6 * time.Second
)

type routerViewProbe struct {
	cancel context.CancelFunc
	id     routerCacheIdentity
	next   time.Time
	delay  time.Duration
	closed bool
}

func (sp *Super) herdrMachineEpoch(machine string) uint64 {
	if sp.s == nil || sp.s.herdr == nil {
		return 0
	}
	h := sp.s.herdr
	h.mu.RLock()
	defer h.mu.RUnlock()
	if machine == "" {
		return h.local.epoch
	}
	if m := h.remote[machine]; m != nil && m.Online {
		return m.epoch
	}
	return 0
}

func (sp *Super) routerViewTimeoutLocked() time.Duration {
	if sp.hasFreshRouterCacheLocked(time.Now()) {
		return superLiveAgentsTimeout
	}
	return superLiveAgentsColdTimeout
}

func (sp *Super) probeRouterView(ctx context.Context, id routerCacheIdentity) routerListResult {
	if sp.s == nil || sp.s.herdr == nil {
		return routerListResult{identity: id}
	}
	list, answered, timedOut, sampledAt, err := sp.s.herdr.agentsListedDetailed(withScopedAgentRoutes(ctx), id.machine)
	var byName map[string]liveAgent
	var unsynced liveAgent
	if err == nil {
		byName, unsynced = sp.byNameWithUnsyncedRouter(list)
		sp.recordRouterLive(id, byName, answered, sampledAt)
	}
	return routerListResult{identity: id, unsyncedRouter: unsynced, byName: byName, answered: answered, timedOut: timedOut, sampledAt: sampledAt, ok: err == nil}
}

func (sp *Super) routerFromProbeLocked(res routerListResult, now time.Time) (liveAgent, bool) {
	id := res.identity
	at := res.sampledAt[id.machine]
	if !sp.routerIdentityCurrentLocked(id, at) {
		return liveAgent{}, false
	}
	if a, ok := res.byName[routerName]; ok && sp.routerLiveSampleValidLocked(id, a, at) {
		return a, true
	}
	if !res.answered[id.machine] && res.timedOut[id.machine] {
		return sp.cachedRouterLiveLocked(now)
	}
	return liveAgent{}, false
}

// refreshRouterView never waits for a node. The running probe belongs to the
// shared view, so an individual HTTP/SSE cancellation does not discard it.
func (sp *Super) refreshRouterView() {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	id := sp.routerCacheIdentity()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := &sp.routerViewProbe
	if p.closed || p.cancel != nil || (p.id == id && time.Now().Before(p.next)) {
		return
	}
	if p.id != id {
		p.delay = 0
	}
	before, wasAlive := sp.cachedRouterLiveLocked(time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), sp.routerViewTimeoutLocked())
	p.id, p.cancel = id, cancel
	go func() {
		defer cancel()
		started := time.Now()
		res := sp.probeRouterView(withCachedLists(ctx), id)
		sp.mu.Lock()
		defer sp.mu.Unlock()
		p.cancel = nil
		if p.closed || !sp.routerIdentityCurrentLocked(id, res.sampledAt[id.machine]) {
			return
		}
		if res.answered[id.machine] {
			p.delay = routerViewInterval
		} else {
			p.delay = min(max(2*p.delay, routerViewInterval), routerViewMaxBackoff)
			if !res.timedOut[id.machine] && !started.Before(sp.routerLiveSampleAt) {
				sp.lastRouterLive, sp.routerLiveKnown = nil, false
				sp.routerLiveSampleAt = started
			}
		}
		now := time.Now()
		p.next = now.Add(p.delay)
		after, alive := sp.cachedRouterLiveLocked(now)
		if before != after || wasAlive != alive {
			sp.notifySubscribersLocked()
		}
	}()
}

func (sp *Super) stopRouterViewProbe() {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	p := &sp.routerViewProbe
	p.closed = true
	if p.cancel != nil {
		p.cancel()
	}
}

type routerAuthRead struct {
	done   chan struct{}
	result routerListResult
}

// refreshRouterAuth shares a bounded live read across concurrent CLI requests.
// Callers revalidate credentials and launch identity after the read completes.
func (sp *Super) refreshRouterAuth(ctx context.Context, expectedSession string) *routerListResult {
	sp.mu.Lock()
	if a, live := sp.cachedRouterLiveLocked(time.Now()); sp.routerViewProbe.closed || (live && (expectedSession == "" || a.Session != "")) {
		sp.mu.Unlock()
		return nil
	}
	read := sp.routerAuthProbe
	if read == nil {
		read = &routerAuthRead{done: make(chan struct{})}
		sp.routerAuthProbe = read
		go func() {
			probeCtx, cancel := context.WithTimeout(context.Background(), superLiveAgentsColdTimeout)
			defer cancel()
			read.result = sp.probeRouterView(probeCtx, sp.routerCacheIdentity())
			sp.mu.Lock()
			sp.routerAuthProbe = nil
			close(read.done)
			sp.mu.Unlock()
		}()
	}
	sp.mu.Unlock()
	select {
	case <-read.done:
		return &read.result
	case <-ctx.Done():
		return nil
	}
}
