package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	nodeListsPath     = "/api/lists"
	nodeListSeqHeader = "X-Duomu-List-Seq"
)

// nodeLists serves a source-ordered live list snapshot from a node over the
// tunnel HTTP API, sharing the same local list gate and monotonic sequence
// counter as watchLists so hub can compare watch frames and live responses
// strictly by node-side sampling order.
func (s *Server) nodeLists(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("method") {
	case "pane.list":
		panes, _, sampleVer, _, err := s.herdr.PanesSnapshot(r.Context(), "")
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		if panes == nil {
			panes = []Pane{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"panes": panes,
			"seq":   sampleVer[""].Seq,
		})
	case "agent.list":
		agents, agentSeq, err := s.herdr.sampleLocalAgents(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		if agents == nil {
			agents = []Agent{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"agents": agents,
			"seq":    agentSeq,
		})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported list method"})
	}
}

// sampleLocalAgents reads the node's local agent.list under its dedicated
// agentGate (so slow agent RPCs never block pane.list) while sharing the
// monotonic nextSeq counter with local pane.list. Allocating agentSeq before
// the RPC while local pane.list allocates after its RPC guarantees any agent
// sample started before a pane change finishes gets a strictly lower sequence.
func (h *Herdr) sampleLocalAgents(ctx context.Context) ([]Agent, uint64, error) {
	mc, err := h.machine("")
	if err != nil {
		return nil, 0, err
	}
	release, err := mc.snap.acquireGate(ctx, true)
	if err != nil {
		return nil, 0, err
	}
	seq := mc.snap.beginLivePaneList()
	raw, err := mc.conn.call(ctx, "agent.list", nil)
	if err != nil {
		mc.snap.abortLivePaneList(seq)
		release()
		return nil, 0, err
	}
	mc.snap.commitLiveSeq(seq)
	release()
	items, err := decodeListItems(raw, "agents", "agent.list")
	if err != nil {
		return nil, 0, err
	}
	for i, it := range items {
		var a map[string]any
		if json.Unmarshal(it, &a) == nil && h.fixListStatus(ctx, a) {
			items[i], _ = json.Marshal(a)
		}
	}
	wrapped, err := json.Marshal(map[string]any{"agents": items})
	if err != nil {
		return nil, 0, err
	}
	var out struct {
		Agents []Agent `json:"agents"`
	}
	if err := json.Unmarshal(wrapped, &out); err != nil {
		return nil, 0, err
	}
	names := map[string]string{}
	located := map[agentLocation]string{}
	var locatedEntries map[agentLocation][]locatedPane
	h.mu.Lock()
	for i := range out.Agents {
		pane := out.Agents[i].PaneID
		name := deref(out.Agents[i].Name)
		if name == "" && h.named[pane] != "" {
			name = h.named[pane]
			out.Agents[i].Name = &name
		}
		if name != "" && pane != "" {
			names[name] = pane
			if cwd := deref(out.Agents[i].Cwd); cwd != "" && out.Agents[i].Agent != nil {
				paneMachine := machineOf(pane)
				if norm := h.normalizePathLocked(paneMachine, cwd); norm != "" {
					putLocatedEntry(located, &locatedEntries, agentLocation{name, paneMachine, norm}, pane, cwd)
				}
			}
		}
	}
	h.names, h.located, h.locatedEntries = names, located, locatedEntries
	h.mu.Unlock()
	return out.Agents, seq, nil
}

func callNodeList(ctx context.Context, client *http.Client, method string) (json.RawMessage, uint64, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node"+nodeListsPath+"?method="+method, nil)
	if err != nil {
		return nil, 0, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (method == "agent.list" && resp.StatusCode == http.StatusBadRequest) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, 0, true, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, 0, false, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return nil, 0, false, fmt.Errorf("node %s: %s", method, e.Error)
		}
		return nil, 0, false, fmt.Errorf("node %s: HTTP %d", method, resp.StatusCode)
	}
	var env struct {
		Seq uint64 `json:"seq"`
	}
	_ = json.Unmarshal(body, &env)
	return json.RawMessage(body), env.Seq, false, nil
}

func decodeListItemsAndSeq(raw json.RawMessage, key, method string) ([]json.RawMessage, uint64, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, 0, err
	}
	rawItems, ok := body[key]
	if !ok {
		return nil, 0, fmt.Errorf("missing %q in %s response", key, method)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(rawItems, &items); err != nil {
		return nil, 0, err
	}
	var nodeSeq uint64
	if rawSeq, ok := body["seq"]; ok {
		_ = json.Unmarshal(rawSeq, &nodeSeq)
	}
	return items, nodeSeq, nil
}

func (s *listSnap) noNodeList() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noNodeLists
}

func (s *listSnap) markNoNodeList() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.noNodeLists = true
	s.mu.Unlock()
}

func (s *listSnap) markHasNodeLists() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.hasNodeLists = true
	s.mu.Unlock()
}

func (s *listSnap) supportsNodeAgentList() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasNodeLists && !s.noNodeLists && !s.noNodeAgentLists
}

func (s *listSnap) markNoNodeAgentList() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.noNodeAgentLists = true
	s.mu.Unlock()
}

func (s *listSnap) allocCommittedSeq() uint64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	s.nextSeq++
	seq := s.nextSeq
	s.committedSeq = max(s.committedSeq, seq)
	s.mu.Unlock()
	return seq
}

func (s *listSnap) commitLiveSeq(seq uint64) {
	if s == nil || seq == 0 {
		return
	}
	s.mu.Lock()
	s.committedSeq = max(s.committedSeq, seq)
	s.nextSeq = max(s.nextSeq, seq)
	s.mu.Unlock()
}

// beginLiveAgentList stamps a fallback live agent.list query (legacy nodes
// without /api/lists?method=agent.list or local queries) with a monotonic
// sequence floor that survives watch cache clears, plus a Live tiebreaker so
// fallback reads never fall behind committed watch versions.
func (s *listSnap) beginLiveAgentList() (baseSeq, liveSub uint64) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.liveAgentSeq++
	if s.lists != nil {
		baseSeq = s.methodSeqLocked("agent.list")
	} else {
		baseSeq = max(s.maxAgentSeq, s.maxNodeSeq, s.committedSeq)
	}
	return baseSeq, s.liveAgentSeq
}

func (s *listSnap) clearCacheLocked() {
	s.lists = nil
	s.methodAt = nil
	s.methodSeq = nil
	s.at = time.Time{}
	s.seq = 0
}

func listsChangedMap(prev, next map[string]json.RawMessage) bool {
	if len(next) != len(prev) {
		return true
	}
	for k, v := range next {
		if !bytes.Equal(v, prev[k]) {
			return true
		}
	}
	return false
}

// setForSeq stores a watch frame whose lists share nodeSeq.
func (s *listSnap) setForSeq(connGen uint64, lists map[string]json.RawMessage, nodeSeq uint64) (changed, accepted bool) {
	return s.setForSeqs(connGen, lists, nodeSeq, 0)
}

// setForSeqs stores a watch frame from connGen. When nodeSeq > 0, pane and
// workspace lists are ordered by nodeSeq while agent.list is ordered by
// agentSeq (falling back to nodeSeq when omitted), so neither a delayed pane
// sample nor a delayed agent sample can regress a newer live snapshot.
func (s *listSnap) setForSeqs(connGen uint64, lists map[string]json.RawMessage, nodeSeq, agentSeq uint64) (changed, accepted bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if connGen < s.minGen {
		return false, false
	}
	if lists != nil && nodeSeq > 0 {
		if agentSeq == 0 {
			agentSeq = nodeSeq
		}
		if nodeSeq < s.maxNodeSeq {
			if s.lists == nil || s.at.IsZero() || time.Since(s.at) >= watchStale {
				return false, false
			}
			if s.methodAt == nil {
				s.methodAt = map[string]time.Time{}
			}
			if s.methodSeq == nil {
				s.methodSeq = map[string]uint64{}
			}
			applied := 0
			for k, v := range lists {
				inSeq, floor := nodeSeq, s.methodSeqLocked(k)
				if k == "agent.list" {
					inSeq = agentSeq
					floor = max(floor, s.maxAgentSeq)
				}
				if inSeq < floor {
					continue
				}
				applied++
				if prev, ok := s.lists[k]; !ok || !bytes.Equal(v, prev) {
					changed = true
				}
				s.lists[k] = v
				s.methodAt[k] = now
				s.methodSeq[k] = inSeq
				if k == "agent.list" {
					s.maxAgentSeq = max(s.maxAgentSeq, inSeq)
				}
				s.nextSeq = max(s.nextSeq, inSeq)
				s.committedSeq = max(s.committedSeq, inSeq)
			}
			if applied == 0 {
				return false, false
			}
			s.at = now
			return changed, true
		}
		s.maxNodeSeq = max(s.maxNodeSeq, nodeSeq)
		s.nextSeq = max(s.nextSeq, nodeSeq)
		s.committedSeq = max(s.committedSeq, nodeSeq)
		agentFloor := s.maxAgentSeq
		if s.lists != nil {
			agentFloor = max(agentFloor, s.methodSeqLocked("agent.list"))
		}
		nextLists := lists
		var nextMethodAt map[string]time.Time
		var nextMethodSeq map[string]uint64
		if agentSeq < agentFloor {
			nextLists = make(map[string]json.RawMessage, len(lists))
			for k, v := range lists {
				if k != "agent.list" {
					nextLists[k] = v
				}
			}
			nextMethodSeq = map[string]uint64{"agent.list": agentFloor}
			if prevAgent, ok := s.lists["agent.list"]; ok && !s.at.IsZero() && time.Since(s.at) < watchStale {
				nextLists["agent.list"] = prevAgent
				prevAt := s.at
				if t, ok := s.methodAt["agent.list"]; ok {
					prevAt = t
				}
				nextMethodAt = map[string]time.Time{"agent.list": prevAt}
			}
		} else {
			s.maxAgentSeq = max(s.maxAgentSeq, agentSeq)
			s.nextSeq = max(s.nextSeq, agentSeq)
			s.committedSeq = max(s.committedSeq, agentSeq)
			if agentSeq != nodeSeq {
				nextMethodSeq = map[string]uint64{"agent.list": agentSeq}
			}
		}
		changed = listsChangedMap(s.lists, nextLists)
		s.lists, s.at, s.seq = nextLists, now, nodeSeq
		s.methodAt, s.methodSeq = nextMethodAt, nextMethodSeq
		return changed, true
	}
	changed = listsChangedMap(s.lists, lists)
	s.lists, s.at = lists, now
	s.methodAt, s.methodSeq = nil, nil
	if lists != nil {
		s.nextSeq++
		s.seq = s.nextSeq
		s.committedSeq = max(s.committedSeq, s.seq)
	} else {
		s.seq = 0
	}
	return changed, true
}

func normalizePaneList(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var body struct {
		Panes []Pane `json:"panes"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return nil, false
	}
	if body.Panes == nil {
		body.Panes = []Pane{}
	}
	for i := range body.Panes {
		body.Panes[i].Revision = 0
		body.Panes[i].Focused = false
		body.Panes[i].Scroll = nil
	}
	b, err := json.Marshal(body.Panes)
	if err != nil {
		return nil, false
	}
	return b, true
}

func paneListEquivalent(a, b json.RawMessage) bool {
	na, okA := normalizePaneList(a)
	nb, okB := normalizePaneList(b)
	return okA && okB && bytes.Equal(na, nb)
}

// reconcileLiveNodeSeq compares a live node-sequenced list response against
// watch frames already received for the same machine connection.
func (s *listSnap) reconcileLiveNodeSeq(nodeSeq uint64, method string, raw json.RawMessage, sampledAt time.Time, adoptFresh bool) (newer json.RawMessage, newerAt time.Time, newerSeq uint64, superseded bool) {
	if s == nil || nodeSeq == 0 {
		return nil, time.Time{}, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maxSeq := &s.maxNodeSeq
	if method == "agent.list" {
		maxSeq = &s.maxAgentSeq
	}
	if nodeSeq < *maxSeq {
		if adoptFresh {
			if rawCached, at, seq, fresh := s.entryLocked(method); fresh && seq > nodeSeq {
				return rawCached, at, seq, true
			}
		}
		return nil, time.Time{}, 0, false
	}
	*maxSeq = nodeSeq
	s.nextSeq = max(s.nextSeq, nodeSeq)
	s.committedSeq = max(s.committedSeq, nodeSeq)
	if s.lists != nil {
		if s.at.IsZero() || time.Since(s.at) >= watchStale {
			s.clearCacheLocked()
		} else if len(raw) > 0 {
			if sampledAt.IsZero() {
				sampledAt = time.Now()
			}
			if s.methodAt == nil {
				s.methodAt = map[string]time.Time{}
			}
			if s.methodSeq == nil {
				s.methodSeq = map[string]uint64{}
			}
			prev, hadPrev := s.lists[method]
			same := hadPrev && method == "pane.list" && paneListEquivalent(prev, raw)
			if !same {
				s.lists[method] = raw
				if method == "pane.list" {
					if nodeSeq > s.methodSeqLocked("agent.list") {
						delete(s.lists, "agent.list")
						delete(s.methodAt, "agent.list")
						s.methodSeq["agent.list"] = nodeSeq
					}
					s.maxAgentSeq = max(s.maxAgentSeq, nodeSeq)
				}
			}
			s.methodAt[method] = sampledAt
			s.methodSeq[method] = nodeSeq
		} else if s.methodSeqLocked(method) < nodeSeq {
			if s.methodSeq == nil {
				s.methodSeq = map[string]uint64{}
			}
			delete(s.lists, method)
			delete(s.methodAt, method)
			s.methodSeq[method] = nodeSeq
		}
	}
	return nil, time.Time{}, 0, false
}
