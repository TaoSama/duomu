package duomu

import (
	"context"
	"slices"
	"strings"
	"time"
)

// endingSeen remembers one pane between fleet samples.
type endingSeen struct {
	Ended
	missed          int
	emptyVersion    uint64
	hasEmptyVersion bool
}

// endingsWatch holds watchEndings' cross-tick memory. liveGen also registers
// every session whose panes are currently tracked; last keeps its latest
// snapshot so the session can still be closed after the last pane is gone.
type endingsWatch struct {
	prev    map[string]*endingSeen
	liveGen map[string]int
	last    map[string]Ended
	filled  map[string]bool // dead workers whose missing record was looked after
}

func newEndingsWatch() *endingsWatch {
	return &endingsWatch{
		prev:    map[string]*endingSeen{},
		liveGen: map[string]int{},
		last:    map[string]Ended{},
		filled:  map[string]bool{},
	}
}

func endingSessionKey(machine, kind, session string) string {
	return machine + "|" + kind + "|" + session
}

// watchEndings polls the fleet and records agents that went away.
func (s *Server) watchEndings(ctx context.Context) {
	watch := newEndingsWatch()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c, cancel := context.WithTimeout(ctx, 8*time.Second)
		st := s.state(c)
		cancel()
		if !st.OK {
			continue
		}
		s.processEndingsTick(watch, st, time.Now())
	}
}

// processEndingsTick runs one watchEndings sample against a fleet snapshot.
func (s *Server) processEndingsTick(watch *endingsWatch, st PaneState, at time.Time) {
	online := map[string]bool{"": true}
	for _, m := range st.Machines {
		if m.Online {
			online[m.ID] = true
		}
	}
	seenNow := map[string]bool{}
	for _, a := range st.Agents {
		seenNow[a.PaneID] = true
		// The managed workspace label covers a Router still starting up.
		if a.IsRouter || a.WorkspaceLabel == routerLabel || strings.HasPrefix(a.WorkspaceLabel, routerLabel+" #") || a.Name == dreamName || a.WorkspaceLabel == dreamLabel {
			delete(watch.prev, a.PaneID)
			continue
		}
		if a.Session == "" {
			// Session metadata can be missing for one sample. Count each
			// successful refresh once: a 4s title cache can otherwise feed the
			// same empty result to multiple watch ticks.
			p := watch.prev[a.PaneID]
			if p == nil {
				continue
			}
			version := st.titleVersions[a.Machine]
			if p.hasEmptyVersion && p.emptyVersion == version {
				continue
			}
			p.hasEmptyVersion, p.emptyVersion = true, version
			delete(seenNow, a.PaneID)
			continue
		}
		kind := a.Kind
		if kind == "antigravity" {
			kind = "agy"
		}
		key := endingSessionKey(a.Machine, kind, a.Session)
		previousPane := watch.prev[a.PaneID]
		if previousPane != nil && endingSessionKey(previousPane.Machine, previousPane.Kind, previousPane.Session) != key {
			// The same pane now represents another session. Let the end-of-tick
			// reconciliation close the old key if this was its last pane.
			previousPane = nil
		}
		if previousPane == nil {
			// A (re)appearing session starts a new generation and clears its
			// previous stopped state.
			watch.liveGen[key]++
			s.recordSessionRunning(kind, a.Machine, a.Session)
		}
		var previous *Ended
		if previousPane != nil {
			cp := previousPane.Ended
			previous = &cp
		}
		ended := s.endedAgent(a, kind, previous)
		watch.prev[a.PaneID] = &endingSeen{Ended: ended}
		watch.last[key] = ended
		s.forgetSession(kind, a.Machine, a.Session)
	}
	for id, p := range watch.prev {
		if seenNow[id] {
			continue
		}
		if !online[p.Machine] {
			continue // the machine went away, not the agent
		}
		// Two misses in a row: herdr can briefly drop an agent while it restarts.
		if p.missed++; p.missed < 2 {
			continue
		}
		delete(watch.prev, id)
	}
	s.reclaimEndedSessions(watch, at)
	s.fillDeadWorkerRecords(watch)
}

// fillDeadWorkerRecords writes the record of workers that died at work while the
// hub was not watching, as across a restart: nothing else would open from them.
func (s *Server) fillDeadWorkerRecords(watch *endingsWatch) {
	sup := s.currentSuper()
	if sup == nil {
		return
	}
	var missing []Ended
	sup.mu.Lock()
	for _, w := range sup.st.Workers {
		kind := w.Kind
		if kind == "antigravity" {
			kind = "agy"
		}
		key := endingSessionKey(w.Machine, kind, w.Session)
		if !w.DiedMidTurn || w.Session == "" || watch.filled[key] || watch.liveGen[key] > 0 {
			continue
		}
		watch.filled[key] = true
		e := Ended{Kind: kind, Machine: w.Machine, Cwd: w.Cwd, Name: w.Name, IsRouter: new(bool), Session: w.Session, Ended: w.EndedAt, HumanAt: w.CreatedAt, WorkerCreatedAt: w.CreatedAt, WorkerOwned: true}
		if w.RuntimeError {
			e.StopReason = "runtime_error"
		}
		missing = append(missing, e)
	}
	sup.mu.Unlock()
	for i := range missing {
		if !s.hasEndedRecord(&missing[i]) {
			s.remember(&missing[i])
		}
	}
}

func (s *Server) hasEndedRecord(e *Ended) bool {
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	return slices.ContainsFunc(history.list, func(x *Ended) bool {
		return x.Kind == e.Kind && x.Session == e.Session && x.Machine == e.Machine
	})
}

// reclaimEndedSessions closes and forgets every registered session that no
// longer has a tracked pane. This is the session-level fallback for all pane
// removal and overwrite paths: two-miss and sibling deferral only keep panes in
// prev longer, and cannot discard the last snapshot without a stop row.
func (s *Server) reclaimEndedSessions(watch *endingsWatch, at time.Time) {
	referenced := make(map[string]bool, len(watch.prev))
	for _, p := range watch.prev {
		referenced[endingSessionKey(p.Machine, p.Kind, p.Session)] = true
	}
	for key := range watch.liveGen {
		if referenced[key] {
			continue
		}
		e := watch.last[key]
		e.Ended = at
		s.remember(&e)
		delete(watch.liveGen, key)
		delete(watch.last, key)
	}
}
