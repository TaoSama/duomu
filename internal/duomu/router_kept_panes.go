package duomu

import (
	"cmp"
	"context"
	"log"
	"maps"
	"sync"
	"time"
)

const (
	// keptPaneIdle is how long a pane that a switch left open stays once its
	// work is done.
	keptPaneIdle = 30 * time.Minute
	keptPaneLook = time.Minute
)

// keptPaneRest is since when a kept pane has had nothing to do. A turn changes
// seq, even one too short for a look to see.
type keptPaneRest struct {
	since time.Time
	seq   uint64
}

// closeFinishedKeptPanes closes the panes that switches left open, once their
// work is done and they have been idle for a while. The next look drops the
// record of a closed pane.
func (sp *Super) closeFinishedKeptPanes(ctx context.Context, answered map[string]bool) {
	if !sp.s.ha.AcceptsBusinessWrites() {
		return // a standby closes nothing
	}
	sp.mu.Lock()
	now := sp.now()
	if len(sp.routerFallback.KeptPanes) == 0 || now.Sub(sp.keptPanesLookedAt) < keptPaneLook {
		sp.mu.Unlock()
		return
	}
	sp.keptPanesLookedAt = now
	var machines []string
	for pane := range sp.routerFallback.KeptPanes {
		if machine := machineOf(pane); answered[machine] {
			machines = append(machines, machine)
		}
	}
	rest := sp.keptPaneRests
	sp.mu.Unlock()
	if len(machines) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, keptPaneLook)
	defer cancel()
	all, err := sp.listRouterWorkspaces(withRawAgentNames(ctx), machines...)
	if err != nil {
		log.Printf("list kept Router panes: %v", err)
		return
	}
	sp.prunePreservedRouterWorkspaces(all)
	sp.mu.Lock()
	kept := sp.routerFallback.KeptPanes
	sp.mu.Unlock()
	next := map[string]keptPaneRest{}
	for pane, wsID := range kept {
		lists, ok := all[machineOf(pane)]
		if !ok {
			if r, seen := rest[pane]; seen {
				next[pane] = r
			}
			continue
		}
		agent := lists.agents[pane]
		if lists.panes[pane].WorkspaceID != wsID || !sp.keptPaneIsOurs(ctx, pane, lists) || agent.AgentStatus == "unknown" ||
			sp.routerPaneHolds(ctx, pane, *agent.Agent, agent.AgentStatus) {
			continue
		}
		r, seen := rest[pane]
		if !seen || r.seq != agent.StateSeq {
			r = keptPaneRest{since: now, seq: agent.StateSeq}
		}
		next[pane] = r
		if now.Sub(r.since) < keptPaneIdle {
			continue
		}
		if !sp.s.ha.AcceptsBusinessWrites() {
			return
		}
		sp.rememberOldRouter(externalKinds[*agent.Agent], machineOf(pane), sp.agentSession(ctx, agent))
		if _, err := sp.closeRouterWorkspaceSafely(ctx, lists.workspaces[wsID], lists.byWS[wsID], pane); err != nil {
			log.Printf("close finished Router pane %s: %v", pane, err)
		}
	}
	sp.mu.Lock()
	sp.keptPaneRests = next
	sp.mu.Unlock()
}

// keptPaneIsOurs reports whether pane still holds the session a switch left
// there. herdr numbers panes from 1 again once its own record is lost, so the
// ID alone may name a terminal of the user's: then only the record goes.
func (sp *Super) keptPaneIsOurs(ctx context.Context, pane string, lists routerWorkspaceLists) bool {
	agent, machine := lists.agents[pane], machineOf(pane)
	ws := lists.workspaces[lists.panes[pane].WorkspaceID]
	sp.mu.Lock()
	rt := sp.routerFallback
	sp.mu.Unlock()
	want, cwd := rt.KeptSessions[pane].Session, sp.routerCwd(machine)
	if !rt.keptHere(pane) || cwd == "" {
		return false
	}
	session := ""
	if agent.Agent != nil {
		session = sp.agentSession(ctx, agent)
	}
	same := session != "" && session == want
	label := ws.Label != "" && rt.PreservedWorkspaces[ws.ID] == ws.Label
	place := label && sp.routerWorkspaceCwdMatches(machine, deref(cmp.Or(agent.Cwd, lists.panes[pane].Cwd)), cwd)
	switch {
	case same:
		// Its own session under a name the user gave the workspace: it stays
		// open, and on record so that no launch takes it back.
		return place && validRouterName(deref(agent.Name))
	case place && (session == "" || want == "" || isOwnRouterGenLabel(ws.Label, rt.HubInstanceID)):
		return false // no session to compare, or the user began a new one there
	}
	sp.forgetKeptPane(pane)
	return false
}

func (sp *Super) forgetKeptPane(pane string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	next := sp.routerFallback
	next.KeptPanes, next.KeptSessions = maps.Clone(next.KeptPanes), maps.Clone(next.KeptSessions)
	delete(next.KeptPanes, pane)
	delete(next.KeptSessions, pane)
	if err := sp.commitRouterFallbackLocked(next); err != nil {
		log.Printf("forget kept Router pane %s: %v", pane, err)
	}
}

func (sp *Super) agentSession(ctx context.Context, agent Agent) string {
	if id := workerAgentSession(agent); id != "" {
		return id
	}
	local, machine := split(agent.PaneID)
	return sp.s.titlesFor(machine, ctx)[local].Session
}

// keptSession tells a kept pane from another one with the same ID.
type keptSession struct {
	Session string `json:"session,omitempty"`
	Hub     string `json:"hub,omitempty"` // the computer the hub ran on
}

// hubMachineID is "" if this computer cannot be told from others.
var hubMachineID = sync.OnceValue(func() string {
	id, err := machineID()
	if err != nil {
		log.Printf("identify this machine: %v", err)
		return ""
	}
	return id
})

// keptHere reports whether the record of a kept pane is about this computer's
// panes or a node's. After a takeover the hub's own ones are on the other hub.
func (rt routerFallbackRuntime) keptHere(pane string) bool {
	hub := rt.KeptSessions[pane].Hub
	return machineOf(pane) != "" || hub == "" || hub == hubMachineID()
}

// routerPaneHolds reports whether closing pane would lose work or text that is
// typed but not sent. Only an input box that is seen to be empty, a menu about
// the quota or a login, or an empty shell holds nothing.
func (sp *Super) routerPaneHolds(ctx context.Context, pane, kind, status string) bool {
	if sp.routerPaneWork(ctx, pane, kind, status) != paneFree {
		return true
	}
	res, err := sp.s.herdr.ReadFresh(ctx, pane, "visible", "ansi", 0)
	if err != nil {
		return !notFound(err)
	}
	if kind == "" {
		_, bare, err := sp.s.herdr.paneGen(ctx, pane)
		return err != nil || !bare || !shellPromptEmpty(res.Text)
	}
	if dialog, visible := visibleApproval(plainClaudeEffort(res.Text)); visible {
		return !channelDialog(dialog, kind)
	}
	return !leaderEmptyInput(res.Text, kinds[kind])
}
