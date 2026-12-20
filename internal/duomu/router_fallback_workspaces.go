package duomu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
)

func routerGenLabel(hubID string, gen uint64) string {
	return fmt.Sprintf("%s #%s-g%d", routerLabel, hubID, gen)
}

func isOwnRouterGenLabel(label, hubID string) bool {
	if hubID == "" {
		return false
	}
	gen, ok := strings.CutPrefix(label, routerLabel+" #"+hubID+"-g")
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(gen, 10, 64)
	return err == nil
}

func (sp *Super) ensureRouterHubIDLocked() error {
	if sp.routerFallback.HubInstanceID != "" {
		return nil
	}
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return err
	}
	sp.routerFallback.HubInstanceID = hex.EncodeToString(buf[:])
	if err := sp.saveRouterFallbackLocked(); err != nil {
		sp.routerFallback.HubInstanceID = ""
		return err
	}
	return nil
}

func routerWorkspaceCwdMatches(machine, actual, expected string) bool {
	if actual == "" || expected == "" {
		return false
	}
	if actual == expected {
		return true
	}
	return machine == "" && resolvedPath(actual) == resolvedPath(expected)
}

func legacyRouterWorkspaceOwned(ws Workspace, panes []Pane, cwd, knownPane string) bool {
	if ws.Label != routerLabel || cwd == "" || len(panes) == 0 {
		return false
	}
	found := false
	for _, p := range panes {
		actual := deref(p.Cwd)
		matched := routerWorkspaceCwdMatches(machineOf(ws.ID), actual, cwd)
		if actual != "" && !matched {
			return false
		}
		found = found || matched || p.ID == knownPane
	}
	return found
}

type routerWorkspaceLists struct {
	workspaces map[string]Workspace
	panes      map[string]Pane
	byWS       map[string][]Pane
	agents     map[string]Agent
}

func (sp *Super) listRouterWorkspaces(ctx context.Context, machines ...string) (map[string]routerWorkspaceLists, error) {
	h := sp.s.herdr
	wss, wsAnswered, wsErr := h.WorkspacesListed(ctx, machines...)
	ps, pAnswered, pErr := h.PanesListed(ctx, machines...)
	agents, aAnswered, aErr := h.AgentsListed(ctx, machines...)
	if err := errors.Join(wsErr, pErr, aErr); err != nil {
		return nil, err
	}
	lists := make(map[string]routerWorkspaceLists)
	for machine := range wsAnswered {
		if pAnswered[machine] && aAnswered[machine] {
			lists[machine] = routerWorkspaceLists{
				workspaces: make(map[string]Workspace),
				panes:      make(map[string]Pane),
				byWS:       make(map[string][]Pane),
				agents:     make(map[string]Agent),
			}
		}
	}
	for _, ws := range wss {
		if l, answered := lists[machineOf(ws.ID)]; answered {
			l.workspaces[ws.ID] = ws
		}
	}
	for _, pane := range ps {
		if l, answered := lists[machineOf(pane.ID)]; answered {
			l.panes[pane.ID] = pane
			l.byWS[pane.WorkspaceID] = append(l.byWS[pane.WorkspaceID], pane)
		}
	}
	for _, agent := range agents {
		if l, answered := lists[machineOf(agent.PaneID)]; answered {
			l.agents[agent.PaneID] = agent
		}
	}
	return lists, nil
}

func (sp *Super) prunePreservedRouterWorkspaces(lists map[string]routerWorkspaceLists) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	old := sp.routerFallback.PreservedWorkspaces
	next := maps.Clone(old)
	for id, label := range old {
		if l, answered := lists[machineOf(id)]; answered && l.workspaces[id].Label != label {
			delete(next, id)
		}
	}
	if len(old) == len(next) {
		return
	}
	sp.routerFallback.PreservedWorkspaces = next
	if err := sp.saveRouterFallbackLocked(); err != nil {
		sp.routerFallback.PreservedWorkspaces = old
		log.Printf("prune preserved Router workspaces: %v", err)
	}
}

// recordPreservedRouterWorkspaceLocked marks a workspace before removing its
// Router pane. The label protects the association if herdr reuses an ID.
func (sp *Super) recordPreservedRouterWorkspaceLocked(ws Workspace) error {
	if sp.routerFallback.PreservedWorkspaces[ws.ID] == ws.Label {
		return nil
	}
	old := sp.routerFallback.PreservedWorkspaces
	sp.routerFallback.PreservedWorkspaces = maps.Clone(old)
	if sp.routerFallback.PreservedWorkspaces == nil {
		sp.routerFallback.PreservedWorkspaces = make(map[string]string)
	}
	sp.routerFallback.PreservedWorkspaces[ws.ID] = ws.Label
	if err := sp.saveRouterFallbackLocked(); err != nil {
		sp.routerFallback.PreservedWorkspaces = old
		return err
	}
	return nil
}

func (sp *Super) closeRouterWorkspaceSafely(ctx context.Context, ws Workspace, panes []Pane, targetPane string) (bool, error) {
	if ws.ID == "" || len(panes) == 0 {
		return false, nil
	}
	if targetPane != "" && !slices.ContainsFunc(panes, func(p Pane) bool { return p.ID == targetPane }) {
		return false, nil
	}
	sp.mu.Lock()
	whole := sp.routerFallback.PreservedWorkspaces[ws.ID] != ws.Label && ws.PaneCount == 1 && len(panes) == 1
	var err error
	if !whole && (ws.PaneCount > 1 || len(panes) > 1) {
		err = sp.recordPreservedRouterWorkspaceLocked(ws)
	}
	sp.mu.Unlock()
	if err != nil {
		return false, err
	}
	if whole {
		return sp.closeWorkspace(ctx, ws.ID), nil
	}
	if targetPane == "" {
		return false, nil
	}
	err = sp.s.herdr.ClosePane(ctx, targetPane)
	if notFound(err) {
		err = nil
	}
	return err == nil, err
}

func (sp *Super) closeRunningRouterPane(ctx context.Context, paneID string) error {
	machine := machineOf(paneID)
	all, err := sp.listRouterWorkspaces(ctx, machine)
	if err != nil {
		return err
	}
	lists, ok := all[machine]
	if !ok {
		return fmt.Errorf("未能确认原会话的工作区")
	}
	p, ok := lists.panes[paneID]
	if !ok {
		return nil
	}
	ws := lists.workspaces[p.WorkspaceID]
	sp.mu.Lock()
	hubID, name := sp.routerFallback.HubInstanceID, sp.routerAgentLocked()
	sp.mu.Unlock()
	if !isOwnRouterGenLabel(ws.Label, hubID) &&
		(ws.Label != routerLabel || !isRouterAgent(lists.agents[paneID], name, machine, sp.routerCwd(machine))) {
		return fmt.Errorf("无法确认原会话属于当前 Duomu")
	}
	closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], paneID)
	if err == nil && !closed {
		return fmt.Errorf("未能关闭原会话")
	}
	return err
}

func (sp *Super) closeOwnRouterWorkspaces(ctx context.Context, sourceMachine, knownPane string, machines ...string) {
	all, err := sp.listRouterWorkspaces(ctx, machines...)
	if err != nil {
		log.Printf("list stale Router workspaces: %v", err)
		return
	}
	sp.prunePreservedRouterWorkspaces(all)
	for machine, ls := range all {
		for _, ws := range ls.workspaces {
			panes := ls.byWS[ws.ID]
			sp.mu.Lock()
			rt := sp.routerFallback
			name := sp.routerAgentLocked()
			sp.mu.Unlock()
			if rt.Intent != nil && ws.Label == routerGenLabel(rt.HubInstanceID, rt.Intent.Gen) {
				continue
			}
			cwd := sp.routerCwd(machine)
			target := ""
			if machine == sourceMachine && slices.ContainsFunc(panes, func(p Pane) bool { return p.ID == knownPane }) {
				target = knownPane
			}
			if !isOwnRouterGenLabel(ws.Label, rt.HubInstanceID) && !legacyRouterWorkspaceOwned(ws, panes, cwd, target) {
				continue
			}
			if target == "" && rt.PreservedWorkspaces[ws.ID] != ws.Label {
				target = uniqueLiveRouterPane(ls, ws.ID, name, machine, cwd)
			}
			if _, err := sp.closeRouterWorkspaceSafely(ctx, ws, panes, target); err != nil {
				log.Printf("close stale Router workspace %s: %v", ws.ID, err)
			}
		}
	}
}

func uniqueLiveRouterPane(lists routerWorkspaceLists, workspaceID, name, machine, cwd string) string {
	var target string
	for _, p := range lists.byWS[workspaceID] {
		if isRouterAgent(lists.agents[p.ID], name, machine, cwd) {
			if target != "" {
				return ""
			}
			target = p.ID
		}
	}
	return target
}
