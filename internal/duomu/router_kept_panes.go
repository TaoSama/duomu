package duomu

import (
	"context"
	"log"
	"time"
)

const (
	// keptPaneIdle is how long a pane that a switch left open stays once its
	// work is done. At most four switches an hour leaves the names of later
	// main sessions (maxRouterNames) free.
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
		if lists.panes[pane].WorkspaceID != wsID || !sp.keptPaneFinished(ctx, pane, agent) {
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
		sp.rememberOldRouter(externalKinds[deref(agent.Agent)], machineOf(pane), workerAgentSession(agent))
		if _, err := sp.closeRouterWorkspaceSafely(ctx, lists.workspaces[wsID], lists.byWS[wsID], pane); err != nil {
			log.Printf("close finished Router pane %s: %v", pane, err)
		}
	}
	sp.mu.Lock()
	sp.keptPaneRests = next
	sp.mu.Unlock()
}

// keptPaneFinished reports whether a kept pane has nothing left to do and still
// holds what Duomu started: that main session, or the empty shell it left.
func (sp *Super) keptPaneFinished(ctx context.Context, pane string, agent Agent) bool {
	if agent.Agent != nil {
		return validRouterName(deref(agent.Name)) && agent.AgentStatus != "unknown" &&
			!sp.routerPaneHolds(ctx, pane, *agent.Agent, agent.AgentStatus)
	}
	if _, bare, err := sp.s.herdr.paneGen(ctx, pane); err != nil || !bare {
		return false
	}
	res, err := sp.s.herdr.ReadFresh(ctx, pane, "visible", "ansi", 0)
	return err == nil && shellPromptEmpty(res.Text)
}

// routerPaneHolds reports whether closing pane would lose work or text that is
// typed but not sent. A screen that cannot be read counts as holding some.
func (sp *Super) routerPaneHolds(ctx context.Context, pane, kind, status string) bool {
	if sp.routerPaneWork(ctx, pane, kind, status) != paneFree {
		return true
	}
	res, err := sp.s.herdr.ReadFresh(ctx, pane, "visible", "ansi", 0)
	if err != nil {
		return !notFound(err)
	}
	return workerHasDraft(res.Text, kinds[kind], status)
}
