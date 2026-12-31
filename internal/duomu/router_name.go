package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
)

// The Router's herdr name is routerName unless herdr would not give it that
// name at launch: another agent had it. Duomu then keeps that agent if it is
// a Router that was alive all along (out of sight while its computer
// reconnected), or names the new one "collie-2", "collie-3", …. Everywhere
// else the Router is routerName: liveAgents maps whichever agent has its
// herdr name to it, and routerPane resolves its full location for delivery.

// maxRouterNames bounds the spare names tried: collie-2 … collie-9, and one more
// for each pane that a switch left open.
const maxRouterNames = 9

// routerAgentLocked is the herdr name the Router was launched under.
func (sp *Super) routerAgentLocked() string {
	if n := sp.routerLaunchLocked().Name; n != "" {
		return n
	}
	return routerName
}

func (sp *Super) routerAgent() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.routerAgentLocked()
}

// setRouterNameLocked records the herdr name a launch gave the Router.
func (sp *Super) setRouterNameLocked(name string) {
	l := sp.routerLaunchLocked()
	if name == routerName {
		name = ""
	}
	if l.Name != name {
		l.Name = name
		sp.saveRouterLaunchLocked(l)
	}
}

func (sp *Super) listedRouterPaneLocked() string {
	machine := sp.routerOnLocked()
	pane := sp.s.herdr.listedPaneAt(agentLocation{sp.routerAgentLocked(), machine, sp.routerCwd(machine)})
	if sp.routerRecoveryPaneExcludedLocked(pane, "") {
		return ""
	}
	return pane
}

func (sp *Super) routerPane(ctx context.Context) string {
	sp.mu.Lock()
	pane := sp.listedRouterPaneLocked()
	machine := sp.routerOnLocked()
	sp.mu.Unlock()
	if pane != "" {
		return pane
	}
	if _, _, err := sp.s.herdr.AgentsListed(withScopedAgentRoutes(ctx), machine); err != nil {
		return ""
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.listedRouterPaneLocked()
}

// isRouterAgent reports whether a is a live Router named name on machine in cwd.
// Another agent (e.g. a dev Duomu sharing herdr) with the same name in another
// folder or on another computer does not match.
func (h *Herdr) isRouterAgent(a Agent, name, machine, cwd string) bool {
	return deref(a.Name) == name && a.Agent != nil && machineOf(a.PaneID) == machine && h.samePath(machine, deref(a.Cwd), cwd)
}

func (sp *Super) isRouterAgent(a Agent, name, machine, cwd string) bool {
	return sp.herdr().isRouterAgent(a, name, machine, cwd)
}

func nameTaken(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && he.Code == "agent_name_taken"
}

// settleNameTaken runs when the Router just started in paneID (workspace
// wsID) could not be named routerName. If the agent with that name is a
// Router in the Router's folder on the same computer, it is the one Duomu
// keeps: the new workspace is closed, so two Routers never take the same
// events. Otherwise the new agent gets the first spare name. It returns the
// name the Router now has.
func (sp *Super) settleNameTaken(ctx context.Context, machine, paneID, wsID, herdrKind string, alias *LauncherAlias, args []string) (name string, kept bool, err error) {
	defer func() {
		var he *HerdrError
		if err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready") {
			if closeErr := sp.closeRunningRouterPane(ctx, paneID); closeErr != nil {
				log.Printf("close unnamed Router workspace %s: %v", wsID, closeErr)
			}
		}
	}()
	agents, answered, err := sp.s.herdr.AgentsListed(ctx, machine)
	if err != nil {
		return "", false, err
	}
	if !answered[machine] {
		return "", false, fmt.Errorf("agent.list 未获得电脑 %q 应答", machine)
	}
	cwd := sp.routerCwd(machine)
	for _, a := range agents {
		if a.PaneID != paneID && sp.isRouterAgent(a, routerName, machine, cwd) {
			sp.mu.Lock()
			excluded := sp.routerRecoveryPaneExcludedLocked(a.PaneID, a.WorkspaceID)
			sp.mu.Unlock()
			if excluded {
				continue
			}
			if err := sp.closeRunningRouterPane(ctx, paneID); err != nil {
				return "", false, fmt.Errorf("Duomu 已经在 %s 运行，但没能关掉多起的那个：%w", a.PaneID, err)
			}
			return routerName, true, nil
		}
	}
	name, err = sp.assignSpareRouterName(ctx, machine, paneID, herdrKind, alias, args, agents)
	return name, false, err
}

func validRouterName(name string) bool {
	if name == routerName {
		return true
	}
	n, ok := strings.CutPrefix(name, routerName+"-")
	i, err := strconv.Atoi(n)
	return ok && err == nil && i >= 2 && strconv.Itoa(i) == n
}

// assignSpareRouterName names only the specified pane. Its caller decides
// whether to publish or retry a failed launch.
func (sp *Super) assignSpareRouterName(ctx context.Context, machine, paneID, herdrKind string, alias *LauncherAlias, args []string, prelistedAgents []Agent) (string, error) {
	agents := prelistedAgents
	if agents == nil {
		var answered map[string]bool
		var err error
		agents, answered, err = sp.s.herdr.AgentsListed(withRawAgentNames(ctx), machine)
		if err != nil {
			return "", fmt.Errorf("列出电脑 %q 的 Agent：%w", machine, err)
		}
		if !answered[machine] {
			return "", fmt.Errorf("agent.list 未获得电脑 %q 应答", machine)
		}
	}
	taken := make(map[string]bool, len(agents))
	for _, a := range agents {
		if a.PaneID != paneID {
			taken[deref(a.Name)] = true
		}
	}
	sp.mu.Lock()
	most := maxRouterNames + len(sp.routerFallback.KeptPanes)
	sp.mu.Unlock()
	for i := 1; i <= most; i++ {
		name := routerName
		if i > 1 {
			name = fmt.Sprintf("%s-%d", routerName, i)
		}
		if taken[name] {
			continue
		}
		p, err := sp.s.herdr.Pane(ctx, paneID)
		if err != nil {
			return "", err
		}
		if p.ID != paneID {
			return "", fmt.Errorf("无法确认 Duomu 的窗格")
		}
		if p.Agent != nil {
			if deref(p.Agent) != herdrKind {
				return "", fmt.Errorf("Duomu 的窗格已启动其他程序")
			}
			err = sp.s.herdr.Call(ctx, "agent.rename", map[string]any{"target": paneID, "name": name}, nil)
		} else if alias != nil {
			err = sp.s.startThroughAlias(ctx, paneID, name, herdrKind, alias, sp.s.codexLaunchArgs(ctx, herdrKind, paneID, alias, args, nil))
		} else if args != nil {
			err = sp.s.herdrStart(ctx, paneID, name, herdrKind, sp.s.codexLaunchArgs(ctx, herdrKind, paneID, alias, args, nil))
		} else {
			return "", fmt.Errorf("Duomu 的 Agent 已退出")
		}
		if nameTaken(err) {
			continue
		}
		var he *HerdrError
		if err != nil && !(errors.As(err, &he) && he.Code == "agent_not_ready") {
			return "", err
		}
		sp.s.noteStarted(paneID, name, err)
		return name, err
	}
	return "", fmt.Errorf("%s 和 %s-2 … %s-%d 都被别的 Agent 占用了", routerName, routerName, routerName, most)
}
