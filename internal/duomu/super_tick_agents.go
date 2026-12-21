package duomu

import (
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

type tickAgentFence struct {
	workers  map[string]tickAgentWorker
	retired  *retiredRouter
	closeSeq uint64
	epoch    uint64
}

type tickAgentFences struct {
	routerMachine string
	routerGen     uint64
	machines      map[string]tickAgentFence
}

// These fields fence a reply that arrives after its scheduling tick. A fresh
// retry is safer than incorporating an older worker/pane or retirement.
func (sp *Super) tickAgentFencesLocked(observed map[string]*Worker) tickAgentFences {
	f := tickAgentFences{
		routerMachine: sp.routerOnLocked(), routerGen: sp.routerCacheGen,
		machines: make(map[string]tickAgentFence),
	}
	for name, w := range observed {
		m := f.machines[w.Machine]
		if m.workers == nil {
			m.workers = make(map[string]tickAgentWorker)
		}
		// A pane can be bound while its worker is still starting. A list
		// taken then cannot establish absence once the worker settles.
		m.workers[name] = tickAgentWorker{
			worker: w, pane: w.PaneID, session: w.Session, createdAt: w.CreatedAt,
			completion: w.CompletionSeq, starting: w.Status == "starting",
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
	finished time.Time
	raw      json.RawMessage
	answered bool
}

type tickAgentPolls struct {
	mu   sync.Mutex
	poll map[string]*tickAgentPoll
	wake chan struct{}
}

// Healthy nodes participate in the current tick. A slow node keeps its own
// bounded request and can contribute a reply to a subsequent tick.
func (sp *Super) pollTickAgents(parent context.Context, started time.Time, fences tickAgentFences) ([]Agent, map[string]bool, time.Time) {
	if sp.s == nil || sp.s.herdr == nil {
		return nil, nil, started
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
			// Discard work from a replaced machine even if the old tunnel
			// has not yet returned.
			if p.fence.epoch == fence.epoch {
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
	waitForTickAgents(parent, fresh, polls.wake)

	var list []Agent
	answered := make(map[string]bool, len(machines))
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
		if p.started.Before(started) {
			started = p.started
		}
	}
	if len(answered) == 0 {
		return nil, answered, started
	}
	full := len(answered) == len(active)
	h.applyAgentListRoutes(merged, false, full, !full, answered, oldestNameSeq)
	for _, raw := range merged {
		var a Agent
		if err := json.Unmarshal(raw, &a); err == nil {
			list = append(list, a)
		}
	}
	return list, answered, started
}

func (p *tickAgentPoll) run(ctx context.Context, h *Herdr, machine string, wake chan<- struct{}) {
	defer p.cancel()
	raw, answered, _, _, _, _, err := h.fanOutSnapshot(withCachedLists(ctx), "agent.list", machine)
	p.raw, p.answered, p.finished = raw, err == nil && answered[machine], time.Now()
	close(p.done)
	select {
	case wake <- struct{}{}:
	default:
	}
}

func waitForTickAgents(ctx context.Context, fresh map[string]*tickAgentPoll, wake <-chan struct{}) {
	timer := time.NewTimer(tickAgentCollectWait)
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
