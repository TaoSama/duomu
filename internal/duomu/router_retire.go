package duomu

import (
	"context"
	"fmt"
	"log"
)

type retiredRouter struct {
	Name string `json:"name"`
	Cwd  string `json:"cwd,omitempty"`
}

// Persist the cleanup before moving off a machine that cannot close its pane.
func (sp *Super) retireRouterLocked(machine string) error {
	ensureMap(&sp.st.retiredRouters)
	prior, hadPrior := sp.st.retiredRouters[machine]
	sp.st.retiredRouters[machine] = &retiredRouter{sp.routerAgentLocked(), sp.routerCwd(machine)}
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		if hadPrior {
			sp.st.retiredRouters[machine] = prior
		} else {
			delete(sp.st.retiredRouters, machine)
		}
		return fmt.Errorf("无法保存原会话的清理记录：%w", err)
	}
	sp.revokeRouterCallerTokensOnMachineLocked(machine)
	return nil
}

func (sp *Super) closeRetiredRouters(ctx context.Context, pending map[string]*retiredRouter, agents []Agent, answered map[string]bool) {
	ctx, cancel := context.WithTimeout(ctx, tickListWait)
	defer cancel()
	for machine, retired := range pending {
		if retired == nil || !answered[machine] || !sp.claimRetiredRouter(machine, retired) {
			continue
		}
		closed := sp.closeRetiredRouterPanes(ctx, agents, machine, *retired)
		sp.mu.Lock()
		delete(sp.closingRetiredRouters, machine)
		if closed && machine != sp.routerOnLocked() && sp.st.retiredRouters[machine] == retired {
			delete(sp.st.retiredRouters, machine)
			sp.changed()
		}
		sp.mu.Unlock()
	}
}

// The claim fences launches on this machine until the close RPC returns.
// Record identity also ties the agent list to the retirement it observed.
func (sp *Super) claimRetiredRouter(machine string, retired *retiredRouter) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if machine == sp.routerOnLocked() || sp.routerRestarting || sp.routerLaunching ||
		sp.closingRetiredRouters[machine] != nil || sp.st.retiredRouters[machine] != retired ||
		(sp.routerSwitch != nil && sp.routerSwitch.Machine == machine) ||
		(sp.routerFallback.Intent != nil && sp.routerFallback.Intent.Target.Machine == machine) {
		return false
	}
	ensureMap(&sp.closingRetiredRouters)
	sp.closingRetiredRouters[machine] = retired
	return true
}

func (sp *Super) closeRetiredRouterPanes(ctx context.Context, agents []Agent, machine string, retired retiredRouter) bool {
	cwd := retired.Cwd
	if cwd == "" {
		// A hub restarted before its first sync may not know the old directory.
		// Discover it without importing the retired Router's files.
		client, err := sp.s.herdr.Client(machine)
		if err != nil {
			log.Printf("find retired Router on %q: %v", machine, err)
			return false
		}
		var remote struct{ Dir string }
		route := "/api/router/files"
		if peer, err := sp.s.herdr.machine(machine); err == nil && peer.routerV2 {
			route = routerV2Path + "dir"
		}
		if err := nodeJSON(ctx, client, "GET", route, nil, &remote); err != nil {
			log.Printf("find retired Router on %q: %v", machine, err)
			return false
		}
		cwd = remote.Dir
		if cwd == "" {
			return false
		}
	}
	var candidates []string
	for _, a := range agents {
		if a.WorkspaceID != "" && machineOf(a.WorkspaceID) == machine && sp.isRouterAgent(a, retired.Name, machine, cwd) {
			candidates = append(candidates, a.PaneID)
		}
	}
	if len(candidates) == 0 {
		return true
	}
	all, err := sp.listRouterWorkspaces(ctx, machine)
	if err != nil {
		log.Printf("list retired Router on %q: %v", machine, err)
		return false
	}
	lists, answered := all[machine]
	if !answered {
		return false
	}
	sp.mu.Lock()
	hubID := sp.routerFallback.HubInstanceID
	sp.mu.Unlock()
	closed := true
	for _, pane := range candidates {
		a := lists.agents[pane]
		ws := lists.workspaces[a.WorkspaceID]
		if !sp.isRouterAgent(a, retired.Name, machine, cwd) || (ws.Label != routerLabel && !isOwnRouterGenLabel(ws.Label, hubID)) {
			continue
		}
		ok, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], pane)
		if err != nil {
			log.Printf("close retired Router %s: %v", pane, err)
		}
		closed = closed && ok
	}
	return closed
}
