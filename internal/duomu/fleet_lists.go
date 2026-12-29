package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, yamux.ErrConnectionWriteTimeout) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// fanOut runs a list call on every online machine and merges the results.
// The hub's machine failing is reported only when nothing else answered.
func (h *Herdr) fanOut(ctx context.Context, method string) (json.RawMessage, error) {
	raw, _, err := h.fanOutFrom(ctx, method)
	return raw, err
}

// AgentsListed is Agents with the machines that answered: an agent missing
// from the list may still run on the others.
// A scoped query restores remembered names without replacing the fleet index.
func (h *Herdr) AgentsListed(ctx context.Context, only ...string) ([]Agent, map[string]bool, error) {
	agents, answered, _, _, err := h.agentsListedDetailed(ctx, only...)
	return agents, answered, err
}

func (h *Herdr) agentsListedDetailed(ctx context.Context, only ...string) ([]Agent, map[string]bool, map[string]bool, map[string]time.Time, error) {
	raw, answered, timedOut, sampledAt, err := h.fanOutDetailed(ctx, "agent.list", only...)
	if err != nil {
		return nil, nil, timedOut, sampledAt, err
	}
	var r struct {
		Agents []Agent `json:"agents"`
	}
	err = json.Unmarshal(raw, &r)
	return r.Agents, answered, timedOut, sampledAt, err
}

// AgentsSnapshot is Agents plus each answering machine's snapshot version.
func (h *Herdr) AgentsSnapshot(ctx context.Context, only ...string) ([]Agent, map[string]listVersion, error) {
	raw, _, _, _, sampleVer, _, err := h.fanOutSnapshot(ctx, "agent.list", only...)
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Agents []Agent `json:"agents"`
	}
	err = json.Unmarshal(raw, &r)
	return r.Agents, sampleVer, err
}

// WorkspacesListed is Workspaces with the machines that answered.
func (h *Herdr) WorkspacesListed(ctx context.Context, only ...string) ([]Workspace, map[string]bool, error) {
	raw, answered, err := h.fanOutFrom(ctx, "workspace.list", only...)
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	err = json.Unmarshal(raw, &r)
	return r.Workspaces, answered, err
}

// PanesListed is Panes with the machines that returned a valid pane list:
// a pane missing from the list may still live on machines that failed or
// were offline during this pass.
func (h *Herdr) PanesListed(ctx context.Context, only ...string) ([]Pane, map[string]bool, error) {
	panes, answered, _, _, err := h.PanesSnapshot(ctx, only...)
	return panes, answered, err
}

// PanesSnapshot is PanesListed plus each answering machine's causal snapshot
// version (attachment epoch + source-ordered sample sequence) and the pass-start
// machine epoch, so concurrent or cross-path callers cannot let an older
// snapshot overwrite or prune state observed by a newer one.
func (h *Herdr) PanesSnapshot(ctx context.Context, only ...string) ([]Pane, map[string]bool, map[string]listVersion, uint64, error) {
	panes, answered, _, sampleVer, passEpoch, err := h.panesSnapshotTimed(ctx, only...)
	return panes, answered, sampleVer, passEpoch, err
}

func (h *Herdr) panesSnapshotTimed(ctx context.Context, only ...string) ([]Pane, map[string]bool, map[string]time.Time, map[string]listVersion, uint64, error) {
	raw, answered, _, sampledAt, sampleVer, passEpoch, err := h.fanOutSnapshot(ctx, "pane.list", only...)
	if err != nil {
		return nil, nil, nil, nil, 0, err
	}
	var r struct {
		Panes []Pane `json:"panes"`
	}
	err = json.Unmarshal(raw, &r)
	return r.Panes, answered, sampledAt, sampleVer, passEpoch, err
}

// skipListMachine omits the unavailable Router source during a recovery launch.
type skipListMachine struct{}

// rawAgentNamesKey skips Herdr.named fallback so ownership verification sees
// only the raw name returned by herdr on this call.
type rawAgentNamesKey struct{}

// A scoped live read may refresh locations on its own machine. A watch
// snapshot never writes routing indexes, even when the caller opts in.
type scopedAgentRoutesKey struct{}

func withScopedAgentRoutes(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopedAgentRoutesKey{}, true)
}

func withRawAgentNames(ctx context.Context) context.Context {
	return context.WithValue(ctx, rawAgentNamesKey{}, true)
}

func (h *Herdr) fanOutFrom(ctx context.Context, method string, only ...string) (json.RawMessage, map[string]bool, error) {
	raw, answered, _, _, err := h.fanOutDetailed(ctx, method, only...)
	return raw, answered, err
}

func (h *Herdr) fanOutDetailed(ctx context.Context, method string, only ...string) (json.RawMessage, map[string]bool, map[string]bool, map[string]time.Time, error) {
	raw, answered, timedOut, sampledAt, _, _, err := h.fanOutSnapshot(ctx, method, only...)
	return raw, answered, timedOut, sampledAt, err
}

func decodeListItems(raw json.RawMessage, key, method string) ([]json.RawMessage, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	rawItems, ok := body[key]
	if !ok {
		return nil, fmt.Errorf("missing %q in %s response", key, method)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(rawItems, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (h *Herdr) fanOutSnapshot(ctx context.Context, method string, only ...string) (json.RawMessage, map[string]bool, map[string]bool, map[string]time.Time, map[string]listVersion, uint64, error) {
	raw, answered, _, timedOut, sampledAt, sampleVer, passEpoch, err := h.fanOutSnapshotWithCached(ctx, method, only...)
	return raw, answered, timedOut, sampledAt, sampleVer, passEpoch, err
}

func (h *Herdr) fanOutSnapshotWithCached(ctx context.Context, method string, only ...string) (json.RawMessage, map[string]bool, map[string]bool, map[string]bool, map[string]time.Time, map[string]listVersion, uint64, error) {
	key := map[string]string{"workspace.list": "workspaces", "pane.list": "panes", "agent.list": "agents"}[method]
	passEpoch := machineEpoch.Load()
	var startNameSeq uint64
	if method == "agent.list" {
		h.mu.RLock()
		startNameSeq = h.nameSeq
		h.mu.RUnlock()
	}
	var ms []Machine
	if len(only) == 1 {
		h.mu.RLock()
		m := h.local
		if only[0] != "" {
			m = h.remote[only[0]]
		}
		if m != nil {
			ms = append(ms, *m)
		}
		h.mu.RUnlock()
	} else {
		ms = h.Machines()
	}
	type res struct {
		id        string
		items     []json.RawMessage
		sampledAt time.Time
		ver       listVersion
		cached    bool
		timedOut  bool
		err       error
	}
	ch := make(chan res, len(ms))
	n := 0
	skip, skipping := ctx.Value(skipListMachine{}).(string)
	for _, m := range ms {
		if (len(only) > 0 && !slices.Contains(only, m.ID)) || (skipping && m.ID == skip) || (!m.Local && !m.Online) {
			continue
		}
		n++
		go func(m Machine) {
			mc, err := h.machine(m.ID)
			if err != nil {
				ch <- res{id: m.ID, err: err}
				return
			}
			// A node's own lists already carry the corrected statuses.
			raw, sampledAt, seq, fresh := json.RawMessage(nil), time.Time{}, uint64(0), false
			var liveSub uint64
			if cachedLists(ctx) {
				raw, sampledAt, seq, fresh = mc.snap.getWithMeta(method)
			}
			var items []json.RawMessage
			var release func()
			var nodeFixed bool
			if !fresh && method == "pane.list" {
				release, err = mc.snap.acquirePaneGate(ctx)
				if err != nil {
					ch <- res{id: m.ID, err: err, timedOut: isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)}
					return
				}
				if cachedLists(ctx) {
					raw, sampledAt, seq, fresh = mc.snap.getWithMeta(method)
					if fresh {
						release()
						release = nil
					}
				}
			}
			if !fresh {
				usedNodeList := false
				if method == "pane.list" && m.ID != "" && mc.client != nil && !mc.snap.noNodeList() {
					sampledAt = time.Now()
					var nodeSeq uint64
					var notFound bool
					raw, nodeSeq, notFound, err = callNodeList(ctx, mc.client, method)
					if notFound {
						mc.snap.markNoNodeList()
					} else if err != nil {
						release()
						ch <- res{id: m.ID, err: err, timedOut: isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)}
						return
					} else {
						usedNodeList = true
						mc.snap.markHasNodeLists()
						raw = suffixIDs(raw, m.ID)
						items, err = decodeListItems(raw, key, method)
						if err != nil {
							release()
							ch <- res{id: m.ID, err: err}
							return
						}
						seq = nodeSeq
						nodeFixed = true
						if nodeSeq > 0 {
							if newer, newerAt, newerSeq, superseded := mc.snap.reconcileLiveNodeSeq(nodeSeq, method, raw, sampledAt, cachedLists(ctx)); superseded {
								if newerItems, derr := decodeListItems(newer, key, method); derr == nil {
									items, sampledAt, seq, fresh = newerItems, newerAt, newerSeq, true
								}
							}
						}
						release()
					}
				} else if method == "agent.list" && cachedLists(ctx) && m.ID != "" && mc.client != nil && mc.snap.supportsNodeAgentList() {
					sampledAt = time.Now()
					var nodeSeq uint64
					var notSupported bool
					raw, nodeSeq, notSupported, err = callNodeList(ctx, mc.client, method)
					if notSupported {
						mc.snap.markNoNodeAgentList()
					} else if err != nil {
						ch <- res{id: m.ID, err: err, timedOut: isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)}
						return
					} else {
						usedNodeList = true
						raw = suffixIDs(raw, m.ID)
						items, err = decodeListItems(raw, key, method)
						if err != nil {
							ch <- res{id: m.ID, err: err}
							return
						}
						seq = nodeSeq
						nodeFixed = true
						if nodeSeq > 0 {
							if newer, newerAt, newerSeq, superseded := mc.snap.reconcileLiveNodeSeq(nodeSeq, method, nil, sampledAt, true); superseded {
								if newerItems, derr := decodeListItems(newer, key, method); derr == nil {
									items, sampledAt, seq, fresh = newerItems, newerAt, newerSeq, true
								}
							}
						}
					}
				}
				if !usedNodeList {
					if method == "pane.list" && m.ID != "" {
						seq = mc.snap.beginLivePaneList()
					} else if method == "agent.list" {
						seq, liveSub = mc.snap.beginLiveAgentList()
					}
					sampledAt = time.Now()
					if raw, err = mc.conn.call(ctx, method, nil); err != nil {
						if release != nil {
							if seq > 0 {
								mc.snap.abortLivePaneList(seq)
							}
							release()
						}
						ch <- res{id: m.ID, err: err, timedOut: isTimeoutErr(err) || errors.Is(ctx.Err(), context.DeadlineExceeded)}
						return
					}
					if m.ID != "" {
						raw = suffixIDs(raw, m.ID)
					}
					var nodeSeq uint64
					items, nodeSeq, err = decodeListItemsAndSeq(raw, key, method)
					if err != nil {
						if release != nil {
							if seq > 0 {
								mc.snap.abortLivePaneList(seq)
							}
							release()
						}
						ch <- res{id: m.ID, err: err}
						return
					}
					if method == "pane.list" {
						if m.ID == "" {
							seq = mc.snap.allocCommittedSeq()
						} else if nodeSeq > 0 {
							mc.snap.abortLivePaneList(seq)
							seq = nodeSeq
							if newer, newerAt, newerSeq, superseded := mc.snap.reconcileLiveNodeSeq(nodeSeq, method, nil, sampledAt, cachedLists(ctx)); superseded {
								if newerItems, derr := decodeListItems(newer, key, method); derr == nil {
									items, sampledAt, seq, fresh = newerItems, newerAt, newerSeq, true
								}
							}
						} else if newer, newerAt, newerSeq, superseded := mc.snap.finishLivePaneList(seq, method, cachedLists(ctx)); superseded {
							if newerItems, derr := decodeListItems(newer, key, method); derr == nil {
								items, sampledAt, seq, fresh = newerItems, newerAt, newerSeq, true
							}
						}
						release()
					}
				}
			} else {
				items, err = decodeListItems(raw, key, method)
				if err != nil {
					ch <- res{id: m.ID, err: err}
					return
				}
			}
			if !fresh && !nodeFixed && (method == "agent.list" || method == "pane.list") && len(items) > 0 {
				if len(items) == 1 {
					var a map[string]any
					if json.Unmarshal(items[0], &a) == nil && h.fixListStatus(ctx, a) {
						items[0], _ = json.Marshal(a)
					}
				} else {
					const maxFixConcurrency = 4
					sem := make(chan struct{}, maxFixConcurrency)
					var wg sync.WaitGroup
					for i := range items {
						var a map[string]any
						if json.Unmarshal(items[i], &a) != nil {
							continue
						}
						idx := i
						item := a
						wg.Add(1)
						go func() {
							defer wg.Done()
							select {
							case sem <- struct{}{}:
								defer func() { <-sem }()
							case <-ctx.Done():
								return
							}
							if h.fixListStatus(ctx, item) {
								if b, err := json.Marshal(item); err == nil {
									items[idx] = b
								}
							}
						}()
					}
					wg.Wait()
				}
			}
			var ver listVersion
			if seq > 0 || liveSub > 0 {
				ver = listVersion{Epoch: mc.epoch, Seq: seq, Live: liveSub}
			}
			ch <- res{id: m.ID, items: items, sampledAt: sampledAt, ver: ver, cached: fresh}
		}(m)
	}
	merged := []json.RawMessage{}
	var localErr error
	ok := 0
	byMachine := map[string][]json.RawMessage{}
	liveMachines := map[string]bool{}
	cachedMachines := map[string]bool{}
	timedOut := map[string]bool{}
	sampledAt := map[string]time.Time{}
	sampleVer := map[string]listVersion{}
	for i := 0; i < n; i++ {
		r := <-ch
		if r.err != nil {
			if r.timedOut {
				timedOut[r.id] = true
			}
			if r.id == "" {
				localErr = r.err
			}
			continue
		}
		ok++
		byMachine[r.id] = r.items
		if r.cached {
			cachedMachines[r.id] = true
		} else {
			liveMachines[r.id] = true
		}
		sampledAt[r.id] = r.sampledAt
		sampleVer[r.id] = r.ver
	}
	if (len(only) == 0 || slices.Contains(only, "")) && (!skipping || skip != "") {
		h.mu.Lock()
		h.local.Online = localErr == nil
		h.mu.Unlock()
	}
	if ok == 0 && localErr != nil {
		return nil, nil, nil, timedOut, sampledAt, nil, passEpoch, localErr
	}
	for _, m := range ms { // stable order: hub machine first
		merged = append(merged, byMachine[m.ID]...)
	}
	if method == "agent.list" {
		rawNames := rawAgentNames(ctx)
		fullLive := !rawNames && len(only) == 0 && len(cachedMachines) == 0
		scopedRoutes, _ := ctx.Value(scopedAgentRoutesKey{}).(bool)
		partialLive := !rawNames && len(liveMachines) > 0 && (scopedRoutes || (len(only) == 0 && len(cachedMachines) > 0))
		h.applyAgentListRoutes(merged, rawNames, fullLive, partialLive, liveMachines, startNameSeq)
	}
	if method == "pane.list" {
		// Forget names of panes that are gone, on machines with a current snapshot.
		live := map[string]bool{}
		for _, it := range merged {
			var p struct {
				ID string `json:"pane_id"`
			}
			if json.Unmarshal(it, &p) == nil {
				live[p.ID] = true
			}
		}
		h.mu.Lock()
		ensureMap(&h.listVer)
		freshNamed := make(map[string]bool, len(byMachine))
		for id := range byMachine {
			ver := sampleVer[id]
			if !ver.zero() && ver.before(h.listVer[id]) {
				continue
			}
			if h.listVer[id].before(ver) {
				h.listVer[id] = ver
			}
			freshNamed[id] = true
		}
		changed := false
		for pane := range h.named {
			if freshNamed[machineOf(pane)] && !live[pane] {
				delete(h.named, pane)
				changed = true
			}
		}
		if changed {
			h.persistNamesLocked()
		}
		h.mu.Unlock()
	}
	answered := make(map[string]bool, len(byMachine))
	for id := range byMachine {
		answered[id] = true
	}
	raw, err := json.Marshal(map[string]any{key: merged})
	return raw, answered, cachedMachines, timedOut, sampledAt, sampleVer, passEpoch, err
}
