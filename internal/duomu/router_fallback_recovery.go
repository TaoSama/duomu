package duomu

import (
	"context"
	"log"
	"maps"
)

func (rt routerFallbackRuntime) recoveryInterrupted() bool {
	return rt.Intent != nil && rt.Intent.State == coldSwitchInterrupted
}

func (it *routerSwitchIntent) recoveryUnlaunched() bool {
	return (it.OldPane == "" || it.State == coldSwitchLaunching) && it.NewPane == "" && it.NewWorkspace == "" && it.ClosingPaneID == ""
}

// routerRecoveryRetryableLocked allows manual replacement once the recovery
// runner has stopped, even when it left a workspace on a disconnected node.
func (sp *Super) routerRecoveryRetryableLocked() bool {
	it := sp.routerFallback.Intent
	return !sp.routerLaunching && it != nil && it.Recovery && it.State != coldSwitchAwaitingReceipt &&
		(it.State == coldSwitchInterrupted || it.recoveryUnlaunched())
}

func (sp *Super) failColdRecovery(gen uint64, reason string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	cur := sp.routerFallback.Intent
	if cur == nil || cur.Gen != gen || !cur.Recovery ||
		cur.State == coldSwitchAwaitingReceipt || cur.State == coldSwitchInterrupted {
		return
	}
	next := sp.routerFallback
	switch {
	case cur.recoveryUnlaunched():
		next.Intent, next.Phase = nil, ""
		next.CascadeProbe, next.CascadePane, next.CascadeSession = false, "", ""
	case cur.State == coldSwitchLaunching && cur.NewPane != "" && cur.NewWorkspace != "":
		interrupted := *cur
		interrupted.State = coldSwitchInterrupted
		interrupted.UpdatedAt = sp.now()
		next.Intent, next.Phase = &interrupted, ""
	default:
		return
	}
	// Keep PendingTail and any created target anchors until the next manual choice.
	if err := sp.commitRouterFallbackLocked(next); err != nil {
		log.Printf("record interrupted Router recovery: %v", err)
		return
	}
	sp.routerStartupCancelled = true
	sp.invalidateRouterLiveLocked()
	sp.routerProblem = routerLaunchProblem
	e := sp.addEntryLocked("event", mainThread, "Duomu 启动失败："+reason, routerName, "error")
	sp.setRouterLaunchAlert(sp.routerMachineLocked(), "Duomu 启动失败："+reason, e.ID, sp.now())
	sp.changed()
}

type retiredRecoveryPane struct {
	Workspace string `json:"workspace"`
	Gen       uint64 `json:"gen"`
	Kind      string `json:"kind"`
	Cwd       string `json:"cwd,omitempty"`
}

func (rt routerFallbackRuntime) retireInterruptedRecovery() map[string]retiredRecoveryPane {
	it := rt.Intent
	if it == nil || it.State != coldSwitchInterrupted {
		return rt.RetiredRecoveryPanes
	}
	retired := maps.Clone(rt.RetiredRecoveryPanes)
	ensureMap(&retired)
	retired[it.NewPane] = retiredRecoveryPane{Workspace: it.NewWorkspace, Gen: it.Gen, Kind: kinds[it.Target.Kind], Cwd: it.NewCwd}
	return retired
}

func (rt routerFallbackRuntime) retiredRecoveryWorkspace(ws Workspace) bool {
	for _, retired := range rt.RetiredRecoveryPanes {
		if retired.Workspace == ws.ID && ws.Label == routerGenLabel(rt.HubInstanceID, retired.Gen) {
			return true
		}
	}
	return false
}

// routerRecoveryPaneExcludedLocked reports whether pane, though it may have the
// Router's name and folder, is one that a recovery or a switch left behind.
func (sp *Super) routerRecoveryPaneExcludedLocked(pane, workspace string) bool {
	rt := sp.routerFallback
	if kept, ok := rt.KeptPanes[pane]; ok && rt.keptHere(pane) && (workspace == "" || workspace == kept) {
		return true
	}
	if it := rt.Intent; it != nil && it.State == coldSwitchInterrupted && it.NewPane == pane {
		return workspace == "" || workspace == it.NewWorkspace
	}
	retired, ok := rt.RetiredRecoveryPanes[pane]
	return ok && (workspace == "" || workspace == retired.Workspace)
}

// closeRetiredRecoveryPanes runs after an answering node rejoins the fleet.
// New launches get new generation labels and cannot reuse these anchors.
func (sp *Super) closeRetiredRecoveryPanes(ctx context.Context, answered map[string]bool) {
	sp.mu.Lock()
	rt := sp.routerFallback
	sp.mu.Unlock()
	for pane, retired := range rt.RetiredRecoveryPanes {
		machine := machineOf(pane)
		if !answered[machine] {
			continue
		}
		if !sp.cleanupRetiredRecoveryPane(ctx, rt.HubInstanceID, pane, retired) {
			continue
		}
		sp.mu.Lock()
		next := sp.routerFallback
		if current, ok := next.RetiredRecoveryPanes[pane]; ok && current == retired {
			next.RetiredRecoveryPanes = maps.Clone(next.RetiredRecoveryPanes)
			delete(next.RetiredRecoveryPanes, pane)
			if err := sp.commitRouterFallbackLocked(next); err != nil {
				log.Printf("prune retired Router recovery pane %s: %v", pane, err)
			}
		}
		sp.mu.Unlock()
	}
}

func (sp *Super) cleanupRetiredRecoveryPane(ctx context.Context, hubID, pane string, retired retiredRecoveryPane) bool {
	machine := machineOf(pane)
	ctx, cancel := context.WithTimeout(ctx, tickListWait)
	defer cancel()
	all, err := sp.listRouterWorkspaces(withRawAgentNames(ctx), machine)
	if err != nil {
		log.Printf("list retired Router recovery workspace %s: %v", retired.Workspace, err)
		return false
	}
	lists, ok := all[machine]
	if !ok {
		return false
	}
	ws, p := lists.workspaces[retired.Workspace], lists.panes[pane]
	if ws.Label != routerGenLabel(hubID, retired.Gen) || p.WorkspaceID != ws.ID || p.ID == "" {
		return true
	}
	if retired.Cwd != "" && !sp.routerWorkspaceCwdMatches(machine, deref(p.Cwd), retired.Cwd) {
		return false
	}
	a := lists.agents[pane]
	switch kind := deref(a.Agent); {
	case kind == retired.Kind && deref(p.Agent) == kind:
		// A started agent may still lack a name when its start ACK was lost.
		if name := deref(a.Name); name != "" && !validRouterName(name) {
			return false
		}
	case a.Agent == nil && p.Agent == nil && !a.LaunchPending:
		_, bare, err := sp.s.herdr.paneGen(ctx, pane)
		if err != nil {
			log.Printf("verify retired Router recovery shell %s: %v", pane, err)
		}
		if !bare {
			return false
		}
	default:
		return false
	}
	closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], pane)
	if err != nil {
		log.Printf("close retired Router recovery pane %s: %v", pane, err)
	}
	return closed
}
