package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"sync"
	"time"
)

const (
	tickAgentCollectWait = 150 * time.Millisecond
	tickAgentResultAge   = 3 * time.Second
)

type tickAgentWorker struct {
	worker        *Worker
	pane, session string
	createdAt     time.Time
	completion    uint64
	starting      bool
}

type tickAgentSample struct {
	ver             listVersion
	sampledAt       time.Time
	cached          bool
	epoch, closeSeq uint64
}

func (prev tickAgentSample) sameOrOlder(next tickAgentSample) bool {
	if !prev.ver.zero() && !next.ver.zero() {
		return !prev.ver.before(next.ver)
	}
	if !prev.sampledAt.IsZero() && !next.sampledAt.IsZero() {
		return !next.sampledAt.After(prev.sampledAt)
	}
	return (!prev.ver.zero() || !prev.sampledAt.IsZero()) && next.ver.zero() && next.sampledAt.IsZero()
}

type tickAgentFence struct {
	workers  map[string]tickAgentWorker
	retired  *retiredRouter
	closeSeq uint64
	epoch    uint64
	needLive bool
}

type tickAgentFences struct {
	routerMachine string
	routerName    string
	routerGen     uint64
	machines      map[string]tickAgentFence
}

// These fields fence a reply that arrives after its scheduling tick. A fresh
// retry is safer than incorporating an older worker/pane or retirement.
func (sp *Super) tickAgentFencesLocked(observed map[string]*Worker) tickAgentFences {
	f := tickAgentFences{
		routerMachine: sp.routerOnLocked(), routerName: sp.routerAgentLocked(), routerGen: sp.routerCacheGen,
		machines: make(map[string]tickAgentFence),
	}
	for name, w := range observed {
		m := f.machines[w.Machine]
		ensureMap(&m.workers)
		// A pane can be bound while its worker is still starting. A list
		// taken then cannot establish absence once the worker settles.
		m.workers[name] = tickAgentWorker{
			worker: w, pane: w.PaneID, session: w.Session, createdAt: w.CreatedAt,
			completion: w.CompletionSeq, starting: w.Status == "starting",
		}
		if !w.Ended && w.Status != "starting" && w.Status != "failed" && sp.workerMissed[name] > 0 {
			m.needLive = true
		}
		f.machines[w.Machine] = m
	}
	for id, retired := range sp.st.retiredRouters {
		m := f.machines[id]
		m.retired = retired
		f.machines[id] = m
	}
	return f
}

type tickAgentPoll struct {
	cancel    context.CancelFunc
	done      chan struct{}
	fence     tickAgentFence
	routerGen uint64
	isRouter  bool
	started   time.Time
	nameSeq   uint64

	// Only read these after done closes.
	finished  time.Time
	raw       json.RawMessage
	answered  bool
	sampledAt time.Time
	sampleVer listVersion
	cached    bool
}

type tickAgentPolls struct {
	mu   sync.Mutex
	poll map[string]*tickAgentPoll
	wake chan struct{}
	wait time.Duration // for the lists of one tick; tickAgentCollectWait when 0
}

// Healthy nodes participate in the current tick. A slow node keeps its own
// bounded request and can contribute a reply to a subsequent tick.
func (sp *Super) pollTickAgents(parent context.Context, started time.Time, fences tickAgentFences) ([]Agent, map[string]bool, map[string]tickAgentSample, time.Time) {
	if sp.s == nil || sp.s.herdr == nil {
		return nil, nil, nil, started
	}
	h := sp.s.herdr
	machines := h.Machines()
	polls := &sp.tickAgentPolls
	polls.mu.Lock()
	defer polls.mu.Unlock()
	if polls.poll == nil {
		polls.poll = make(map[string]*tickAgentPoll)
		polls.wake = make(chan struct{}, 1)
	}

	active := make(map[string]bool, len(machines))
	fresh := make(map[string]*tickAgentPoll, len(machines))
	for _, m := range machines {
		if !m.Local && !m.Online {
			continue
		}
		if _, err := h.machine(m.ID); err != nil {
			continue
		}
		active[m.ID] = true
		fence := fences.machines[m.ID]
		fence.epoch = sp.herdrMachineEpoch(m.ID)
		fence.closeSeq = h.machineCloseSeq(m.ID)
		fences.machines[m.ID] = fence
		p := polls.poll[m.ID]
		if p != nil {
			// Discard work from a replaced machine or an older cached poll when
			// a missing worker now requires a live verification RPC.
			if p.fence.epoch == fence.epoch && (!fence.needLive || p.fence.needLive) {
				continue
			}
			p.cancel()
		}
		ctx, cancel := context.WithTimeout(parent, tickListWait)
		h.mu.RLock()
		nameSeq := h.nameSeq
		h.mu.RUnlock()
		p = &tickAgentPoll{
			cancel: cancel, done: make(chan struct{}), started: started,
			fence: fence, routerGen: fences.routerGen, isRouter: m.ID == fences.routerMachine, nameSeq: nameSeq,
		}
		polls.poll[m.ID], fresh[m.ID] = p, p
		go p.run(ctx, h, m.ID, polls.wake)
	}
	for id, p := range polls.poll {
		if !active[id] {
			p.cancel()
			delete(polls.poll, id)
		}
	}
	waitForTickAgents(parent, fresh, polls.wake, polls.wait)

	var list []Agent
	answered := make(map[string]bool, len(machines))
	samples := make(map[string]tickAgentSample, len(machines))
	var merged []json.RawMessage
	var oldestNameSeq uint64
	for _, m := range machines {
		p := polls.poll[m.ID]
		if p == nil {
			continue
		}
		select {
		case <-p.done:
			delete(polls.poll, m.ID)
		default:
			continue
		}
		fence := fences.machines[m.ID]
		isRouter := m.ID == fences.routerMachine
		if !p.answered || time.Since(p.finished) > tickAgentResultAge ||
			p.fence.epoch != sp.herdrMachineEpoch(m.ID) || p.fence.closeSeq != h.machineCloseSeq(m.ID) ||
			p.fence.needLive != fence.needLive ||
			p.isRouter != isRouter || (isRouter && p.routerGen != fences.routerGen) ||
			p.fence.retired != fence.retired || !maps.Equal(p.fence.workers, fence.workers) {
			continue
		}
		var result struct {
			Agents []json.RawMessage `json:"agents"`
		}
		if err := json.Unmarshal(p.raw, &result); err != nil {
			continue
		}
		merged = append(merged, result.Agents...)
		if len(answered) == 0 || p.nameSeq < oldestNameSeq {
			oldestNameSeq = p.nameSeq
		}
		answered[m.ID] = true
		samples[m.ID] = tickAgentSample{
			ver:       p.sampleVer,
			sampledAt: p.sampledAt,
			cached:    p.cached,
			epoch:     p.fence.epoch, closeSeq: p.fence.closeSeq,
		}
		sampleStart := p.started
		if !p.sampledAt.IsZero() && p.sampledAt.Before(sampleStart) {
			sampleStart = p.sampledAt
		}
		if sampleStart.Before(started) {
			started = sampleStart
		}
	}
	if len(answered) == 0 {
		return nil, answered, samples, started
	}
	full := len(answered) == len(active)
	h.applyAgentListRoutes(merged, false, full, !full, answered, oldestNameSeq)
	for _, raw := range merged {
		var a Agent
		if err := json.Unmarshal(raw, &a); err == nil {
			list = append(list, a)
		}
	}
	return list, answered, samples, started
}

func (p *tickAgentPoll) run(ctx context.Context, h *Herdr, machine string, wake chan<- struct{}) {
	defer p.cancel()
	pollCtx := ctx
	if !p.fence.needLive {
		pollCtx = withCachedLists(ctx)
	}
	raw, answered, cachedMachines, _, sampledAt, sampleVer, _, err := h.fanOutSnapshotWithCached(pollCtx, "agent.list", machine)
	p.raw, p.answered, p.finished = raw, err == nil && answered[machine], time.Now()
	if p.answered {
		p.sampledAt = sampledAt[machine]
		p.sampleVer = sampleVer[machine]
		p.cached = cachedMachines[machine]
	}
	close(p.done)
	select {
	case wake <- struct{}{}:
	default:
	}
}

func waitForTickAgents(ctx context.Context, fresh map[string]*tickAgentPoll, wake <-chan struct{}, wait time.Duration) {
	timer := time.NewTimer(cmp.Or(wait, tickAgentCollectWait))
	defer timer.Stop()
	for len(fresh) > 0 {
		for id, p := range fresh {
			select {
			case <-p.done:
				delete(fresh, id)
			default:
			}
		}
		if len(fresh) == 0 {
			return
		}
		select {
		case <-wake:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}
