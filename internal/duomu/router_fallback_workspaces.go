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
	"time"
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

func (sp *Super) routerWorkspaceCwdMatches(machine, actual, expected string) bool {
	return sp.sameMachinePath(machine, actual, expected)
}

func (sp *Super) legacyRouterWorkspaceOwned(ws Workspace, panes []Pane, cwd, knownPane string) bool {
	if ws.Label != routerLabel || cwd == "" || len(panes) == 0 {
		return false
	}
	found := false
	for _, p := range panes {
		actual := deref(p.Cwd)
		matched := sp.routerWorkspaceCwdMatches(machineOf(ws.ID), actual, cwd)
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
	old, oldKept := sp.routerFallback.PreservedWorkspaces, sp.routerFallback.KeptPanes
	next, kept := maps.Clone(old), maps.Clone(oldKept)
	maps.DeleteFunc(next, func(id, label string) bool {
		l, answered := lists[machineOf(id)]
		return answered && l.workspaces[id].Label != label
	})
	maps.DeleteFunc(kept, func(pane, ws string) bool { // still kept if the user renames its workspace
		l, answered := lists[machineOf(pane)]
		return answered && l.panes[pane].WorkspaceID != ws && sp.routerFallback.keptHere(pane)
	})
	if len(old) == len(next) && len(oldKept) == len(kept) {
		return
	}
	oldSessions := sp.routerFallback.KeptSessions
	sessions := maps.Clone(oldSessions)
	maps.DeleteFunc(sessions, func(pane string, _ keptSession) bool { return kept[pane] == "" })
	sp.routerFallback.PreservedWorkspaces, sp.routerFallback.KeptPanes, sp.routerFallback.KeptSessions = next, kept, sessions
	if err := sp.saveRouterFallbackLocked(); err != nil {
		sp.routerFallback.PreservedWorkspaces, sp.routerFallback.KeptPanes, sp.routerFallback.KeptSessions = old, oldKept, oldSessions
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
	ensureMap(&sp.routerFallback.PreservedWorkspaces)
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
		(ws.Label != routerLabel || !sp.isRouterAgent(lists.agents[paneID], name, machine, sp.routerCwd(machine))) {
		return fmt.Errorf("无法确认原会话属于当前 Duomu")
	}
	closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], paneID)
	if err == nil && !closed {
		return fmt.Errorf("未能关闭原会话")
	}
	return err
}

// closeStuckLoginRouterPane resolves the Router's workspace and re-verifies
// ownership, Router identity/generation, non-working/unchanged-session agent
// state, and an independent uncoalesced live login screen read immediately
// before closing the pane.
func (sp *Super) closeStuckLoginRouterPane(ctx context.Context, observed liveAgent, launch cancelRouterLaunch, redraw map[string]time.Time) error {
	paneID := observed.Pane
	machine := machineOf(paneID)
	all, err := sp.listRouterWorkspaces(ctx, machine)
	if err != nil {
		log.Printf("cancel router startup: list workspaces on %q: %v", machine, err)
		return &cancelStartupError{status: 503, code: "machine_unreachable", msg: "无法确认目标电脑上的会话状态，请检查设备连接"}
	}
	lists, ok := all[machine]
	if !ok {
		return &cancelStartupError{status: 503, code: "machine_unreachable", msg: "无法确认目标电脑上的会话状态，请检查设备连接"}
	}
	p, ok := lists.panes[paneID]
	if !ok {
		return nil
	}
	ws := lists.workspaces[p.WorkspaceID]
	if (observed.WorkspaceID != "" && ws.ID != observed.WorkspaceID) ||
		(!isOwnRouterGenLabel(ws.Label, launch.hubID) &&
			(ws.Label != routerLabel || !sp.isRouterAgent(lists.agents[paneID], launch.name, machine, sp.routerCwd(machine)))) {
		return cancelRouterSessionChanged()
	}
	ag := lists.agents[paneID]
	if !sp.isRouterAgent(ag, launch.name, machine, sp.routerCwd(machine)) ||
		normalizeAuthKind(deref(ag.Agent)) != normalizeAuthKind(observed.Kind) {
		return cancelRouterSessionChanged()
	}
	sess := strings.TrimSpace(workerAgentSession(ag))
	if ag.AgentStatus == "working" || sess != strings.TrimSpace(observed.Session) {
		return &cancelStartupError{status: 409, code: "not_login_prompt", msg: "Duomu 当前不在登录认证页，请使用重启或切换 Agent"}
	}
	rr, err := sp.s.herdr.ReadFresh(ctx, paneID, "detection", "text", 0)
	if err != nil {
		if notFound(err) {
			return nil
		}
		return &cancelStartupError{status: 503, code: "screen_unreadable", msg: "无法读取终端屏幕，请稍后再试"}
	}
	ap, visible := visibleApprovalForKind(rr.Text, observed.Kind)
	if !visible || !isLoginApprovalForKind(ap, observed.Kind) {
		return &cancelStartupError{status: 409, code: "not_login_prompt", msg: "Duomu 当前不在登录认证页，请使用重启或切换 Agent"}
	}
	if _, submitted := redraw[askSig(ap)]; submitted {
		return cancelRouterLoginSubmitted()
	}
	sp.mu.Lock()
	identityOK := sp.cancelRouterIdentityCurrentLocked(launch, observed)
	sp.mu.Unlock()
	if !identityOK {
		return cancelRouterSessionChanged()
	}
	closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], paneID)
	if err != nil || !closed {
		if err != nil {
			log.Printf("cancel router startup: close %s: %v", paneID, err)
		}
		return &cancelStartupError{status: 500, code: "close_failed", msg: "未能关闭登录窗格，请稍后再试"}
	}
	return nil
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
			if (rt.Intent != nil && ws.Label == routerGenLabel(rt.HubInstanceID, rt.Intent.Gen)) ||
				rt.retiredRecoveryWorkspace(ws) {
				continue
			}
			cwd := sp.routerCwd(machine)
			target := ""
			if machine == sourceMachine && slices.ContainsFunc(panes, func(p Pane) bool { return p.ID == knownPane }) {
				target = knownPane
			}
			if !isOwnRouterGenLabel(ws.Label, rt.HubInstanceID) && !sp.legacyRouterWorkspaceOwned(ws, panes, cwd, target) {
				continue
			}
			if target == "" && rt.PreservedWorkspaces[ws.ID] != ws.Label {
				target = sp.uniqueLiveRouterPane(ls, ws.ID, name, machine, cwd)
			}
			if _, err := sp.closeRouterWorkspaceSafely(ctx, ws, panes, target); err != nil {
				log.Printf("close stale Router workspace %s: %v", ws.ID, err)
			}
		}
	}
}

func (sp *Super) uniqueLiveRouterPane(lists routerWorkspaceLists, workspaceID, name, machine, cwd string) string {
	var target string
	for _, p := range lists.byWS[workspaceID] {
		if sp.isRouterAgent(lists.agents[p.ID], name, machine, cwd) {
			if target != "" {
				return ""
			}
			target = p.ID
		}
	}
	return target
}
