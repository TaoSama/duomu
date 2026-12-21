package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// machineEpoch assigns a unique monotonic attachment generation to each Machine
// instance so reconnecting the same machine ID gets a strictly newer epoch.
var machineEpoch atomic.Uint64

// listVersion orders pane.list snapshots per machine across live RPCs and
// cached node watch frames. Epoch distinguishes machine attachments/reconnects;
// Seq increases monotonically in source sampling order within that epoch.
type listVersion struct {
	Epoch uint64
	Seq   uint64
	Live  uint64
}

func (v listVersion) zero() bool {
	return v.Epoch == 0 && v.Seq == 0 && v.Live == 0
}

func (v listVersion) before(other listVersion) bool {
	if v.Epoch != other.Epoch {
		return v.Epoch < other.Epoch
	}
	if v.Seq != other.Seq {
		return v.Seq < other.Seq
	}
	return v.Live < other.Live
}

func initMachineListStateLocked(m *Machine, freshEpoch bool) {
	if m == nil {
		return
	}
	if freshEpoch || m.epoch == 0 {
		m.epoch = machineEpoch.Add(1)
	}
	if m.snap == nil {
		m.snap = &listSnap{}
	}
}

// Each node watches its own herdr, where asking costs nothing, and sends
// its workspaces, panes and agents to the hub as they change. What the hub
// shows is then at hand, instead of a trip across the internet to every
// computer for each list, and a change reaches the browser at once.

const (
	watchEvery = 150 * time.Millisecond // how often a node looks at its herdr
	watchBeat  = 10 * time.Second       // resent unchanged this often, to show it is current
	watchStale = 3 * watchBeat / 2      // a snapshot older than this is not used
)

var (
	errNoWatch    = errors.New("node does not send its lists")
	errWatchReset = errors.New("watch reset after close")
)

// listSnap is the latest lists a node sent, with its ids suffixed.
// minGen fences out pre-close watch streams: on workspace.close / pane.close,
// invalidateWatch clears the cached lists, advances minGen, and cancels the
// active watchOnce stream so watch() immediately establishes a post-close stream.
type listSnap struct {
	mu               sync.Mutex
	at               time.Time
	seq              uint64
	nextSeq          uint64
	committedSeq     uint64
	maxNodeSeq       uint64
	maxAgentSeq      uint64
	hasNodeLists     bool
	noNodeLists      bool
	noNodeAgentLists bool
	lists            map[string]json.RawMessage
	methodAt         map[string]time.Time // per-method freshness override; falls back to at
	methodSeq        map[string]uint64    // per-method sequence/floor override; falls back to seq
	minGen           uint64
	cancel           context.CancelFunc
	cancelGen        uint64
	paneGate         chan struct{}
	agentGate        chan struct{}
	liveAgentSeq     uint64
}

func (s *listSnap) get(method string) (json.RawMessage, bool) {
	raw, _, _, ok := s.getWithMeta(method)
	return raw, ok
}

func (s *listSnap) getWithAt(method string) (json.RawMessage, time.Time, bool) {
	raw, at, _, ok := s.getWithMeta(method)
	return raw, at, ok
}

func (s *listSnap) methodSeqLocked(method string) uint64 {
	if seq, ok := s.methodSeq[method]; ok {
		return seq
	}
	return s.seq
}

func (s *listSnap) entryLocked(method string) (json.RawMessage, time.Time, uint64, bool) {
	raw, ok := s.lists[method]
	if !ok {
		return nil, time.Time{}, 0, false
	}
	at := s.at
	if overrideAt, ok := s.methodAt[method]; ok {
		at = overrideAt
	}
	seq := s.methodSeqLocked(method)
	fresh := !s.at.IsZero() && time.Since(s.at) < watchStale && time.Since(at) < watchStale
	return raw, at, seq, fresh
}

func (s *listSnap) getWithMeta(method string) (json.RawMessage, time.Time, uint64, bool) {
	if s == nil {
		return nil, time.Time{}, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entryLocked(method)
}

func (s *listSnap) clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.clearCacheLocked()
	s.mu.Unlock()
}

func (s *listSnap) acquireGate(ctx context.Context, agent bool) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	s.mu.Lock()
	slot := &s.paneGate
	if agent {
		slot = &s.agentGate
	}
	if *slot == nil {
		*slot = make(chan struct{}, 1)
	}
	gate := *slot
	s.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *listSnap) acquirePaneGate(ctx context.Context) (func(), error) {
	return s.acquireGate(ctx, false)
}

// beginLivePaneList reserves the next per-machine snapshot sequence before a
// live pane.list RPC executes (while paneGate is held). Any watch frame
// delivered while the RPC is in flight receives a strictly higher sequence.
func (s *listSnap) beginLivePaneList() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	s.nextSeq++
	seq := s.nextSeq
	s.mu.Unlock()
	return seq
}

// abortLivePaneList rolls back an uncommitted live pane.list sequence when the
// RPC fails before returning a valid list and no watch frame superseded it.
func (s *listSnap) abortLivePaneList(startSeq uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.nextSeq == startSeq && startSeq > s.committedSeq {
		s.nextSeq--
	}
	s.mu.Unlock()
}

// finishLivePaneList reconciles a completed live pane.list RPC stamped with
// startSeq against any watch frames that arrived while the RPC was in flight.
//
//   - If a watch frame arrived during the RPC (s.nextSeq > startSeq), the
//     active watch stream stays intact; when fenceWatch is true and that newer
//     watch frame is still fresh, it is returned so the caller does not commit
//     a superseded live sample.
//   - Otherwise, when fenceWatch is true, it advances minGen and cancels any
//     pre-RPC watch stream so delayed frames sampled before this live RPC are
//     rejected and subsequent watch streams open strictly after it.
func (s *listSnap) finishLivePaneList(startSeq uint64, method string, fenceWatch bool) (newer json.RawMessage, newerAt time.Time, newerSeq uint64, superseded bool) {
	if s == nil {
		return nil, time.Time{}, 0, false
	}
	s.mu.Lock()
	if startSeq > 0 {
		s.committedSeq = max(s.committedSeq, startSeq)
		s.nextSeq = max(s.nextSeq, startSeq)
	}
	if s.nextSeq > startSeq {
		if fenceWatch {
			if raw, at, seq, fresh := s.entryLocked(method); fresh {
				s.mu.Unlock()
				return raw, at, seq, true
			}
		}
		s.mu.Unlock()
		return nil, time.Time{}, 0, false
	}
	var cancel context.CancelFunc
	if fenceWatch {
		s.minGen++
		s.clearCacheLocked()
		cancel = s.cancel
		s.cancel = nil
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil, time.Time{}, 0, false
}

func (s *listSnap) beginWatch(cancel context.CancelFunc) uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gen := s.minGen
	s.cancel = cancel
	s.cancelGen = gen
	return gen
}

func (s *listSnap) endWatch(gen uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.cancelGen == gen {
		s.cancel = nil
	}
	s.mu.Unlock()
}

func (s *listSnap) wasReset(gen uint64) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return gen < s.minGen
}

func (s *listSnap) invalidateWatch() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.minGen++
	s.clearCacheLocked()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// set stores a line at the current watch generation and reports whether the lists changed.
func (s *listSnap) set(lists map[string]json.RawMessage) bool {
	s.mu.Lock()
	gen := s.minGen
	s.mu.Unlock()
	changed, _ := s.setFor(gen, lists)
	return changed
}

// setFor stores a line from a watch stream opened at connGen. Frames from a stream
// opened before invalidateWatch (connGen < minGen) are rejected regardless of delay or IDs.
func (s *listSnap) setFor(connGen uint64, lists map[string]json.RawMessage) (changed, accepted bool) {
	return s.setForSeq(connGen, lists, 0)
}

// watchLists (node): the three lists as one JSON line now, and again on each
// change (or beat). {"error": …} when herdr can't be read.
func (s *Server) watchLists(w http.ResponseWriter, r *http.Request) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	setDualHeader(w.Header(), nodeListSeqHeader, "1")
	w.WriteHeader(200)
	f.Flush()
	var (
		last []byte
		sent time.Time
	)
	for {
		key, line := s.herdr.listsFrame(r.Context())
		if !bytes.Equal(key, last) || time.Since(sent) >= watchBeat {
			if _, err := w.Write(line); err != nil {
				return
			}
			f.Flush()
			last, sent = key, time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(watchEvery):
		}
	}
}

// listsFrame reads the lists, keeping only what the hub shows: a pane's
// output revision, scrollback and focus change all the time and would make
// every look a change to send. key excludes the monotonic sample seq so
// unchanged polls do not resend every tick.
func (h *Herdr) listsFrame(ctx context.Context) (key, line []byte) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	fail := func(err error) ([]byte, []byte) {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		b = append(b, '\n')
		return b, b
	}
	ws, err := h.Workspaces(ctx)
	if err != nil {
		return fail(err)
	}
	panes, _, sampleVer, _, err := h.PanesSnapshot(ctx, "")
	if err != nil {
		return fail(err)
	}
	agents, agentSeq, err := h.sampleLocalAgents(ctx)
	if err != nil {
		return fail(err)
	}
	for i := range ws {
		ws[i].Focused = false
	}
	for i := range panes {
		panes[i].Revision, panes[i].Focused, panes[i].Scroll = 0, false, nil
	}
	out := map[string]any{
		"workspace.list": map[string]any{"workspaces": ws},
		"pane.list":      map[string]any{"panes": panes},
		"agent.list":     map[string]any{"agents": agents},
	}
	key, _ = json.Marshal(out)
	if nodeSeq := sampleVer[""].Seq; nodeSeq > 0 {
		out["seq"] = nodeSeq
	}
	if agentSeq > 0 {
		out["agent_seq"] = agentSeq
	}
	line, _ = json.Marshal(out)
	return key, append(line, '\n')
}

// watch follows a node's lists until ctx ends (it disconnects). A node from
// before this stops it; the sidebar then asks that node as it always did.
func (h *Herdr) watch(ctx context.Context, m *Machine) {
	for {
		err := h.watchOnce(ctx, m)
		if errors.Is(err, errWatchReset) && ctx.Err() == nil && h.attached(m) {
			continue
		}
		m.snap.clear()
		h.listsChanged()
		if errors.Is(err, errNoWatch) || !h.attached(m) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (h *Herdr) attached(m *Machine) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.remote[m.ID] == m && m.Online
}

func (h *Herdr) watchOnce(ctx context.Context, m *Machine) error {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	connGen := m.snap.beginWatch(cancel)
	defer m.snap.endWatch(connGen)
	req, _ := http.NewRequestWithContext(streamCtx, "GET", "http://node/api/watch", nil)
	resp, err := m.client.Do(req)
	if err != nil {
		if m.snap.wasReset(connGen) && ctx.Err() == nil {
			return errWatchReset
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errNoWatch
	}
	if getDualHeader(resp.Header, nodeListSeqHeader) != "" {
		m.snap.markHasNodeLists()
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		var lists map[string]json.RawMessage
		if json.Unmarshal(sc.Bytes(), &lists) != nil || lists["error"] != nil {
			changed, accepted := m.snap.setFor(connGen, nil)
			if !accepted {
				return errWatchReset
			}
			if changed {
				h.listsChanged()
			}
			continue
		}
		var nodeSeq, agentSeq uint64
		if rawSeq, ok := lists["seq"]; ok {
			_ = json.Unmarshal(rawSeq, &nodeSeq)
			delete(lists, "seq")
		}
		if rawAgentSeq, ok := lists["agent_seq"]; ok {
			_ = json.Unmarshal(rawAgentSeq, &agentSeq)
			delete(lists, "agent_seq")
		}
		if nodeSeq > 0 || agentSeq > 0 {
			m.snap.markHasNodeLists()
		}
		for k, v := range lists {
			lists[k] = suffixIDs(v, m.ID)
		}
		changed, accepted := m.snap.setForSeqs(connGen, lists, nodeSeq, agentSeq)
		if !accepted {
			if m.snap.wasReset(connGen) {
				return errWatchReset
			}
			continue
		}
		if changed {
			h.listsChanged()
		}
	}
	if m.snap.wasReset(connGen) && ctx.Err() == nil {
		return errWatchReset
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("watch ended")
}

// listsChanged tells the state streams that a computer's lists changed.
func (h *Herdr) listsChanged() {
	h.listsSeq.Add(1)
	h.listWake.wake("")
}

func (h *Herdr) listsVersion() uint64 {
	if h == nil {
		return 0
	}
	return h.listsSeq.Load()
}

// listsUpdates gets a value when any computer's lists change; stop ends it.
func (h *Herdr) listsUpdates() (updates <-chan struct{}, stop func()) {
	return h.listWake.subscribe("")
}

type cachedListsKey struct{}

// withCachedLists lets list calls under ctx use the lists nodes sent instead
// of asking them: for showing state, where a quarter second old is fine. Code
// that acts on what it finds (starting the Router, naming agents) asks.
func withCachedLists(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedListsKey{}, true)
}

func cachedLists(ctx context.Context) bool {
	v, _ := ctx.Value(cachedListsKey{}).(bool)
	return v
}
