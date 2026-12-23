package duomu

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// A hub leaves its Router and workers running when it exits, so a restart
// (a deploy, a self-update) picks them up again. An ephemeral hub (a test or
// a one-off instance) never comes back: its agents would run unowned forever
// in the shared herdr. It closes what it started on its way out.

// ephemeralHome: a DUOMU_HOME under the system temp directory belongs to a
// test or one-off hub. A production hub never keeps its data there.
func ephemeralHome(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	abs = resolvedPath(abs)
	for _, tmp := range []string{os.TempDir(), "/tmp"} {
		root := resolvedPath(tmp)
		if rel, err := filepath.Rel(root, abs); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// resolvedPath resolves symlinks in the deepest part of p that exists: a new
// DUOMU_HOME is checked before it is created, and on macOS /tmp and /var are
// links into /private.
func resolvedPath(p string) string {
	p = filepath.Clean(p)
	for dir, rest := p, ""; ; {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// closeOwnAgents closes the agents this hub's records prove it started: a
// worker's recorded workspace still labeled with its name, and the Router
// recognized by name, computer and folder. When a workspace holds only that
// single pane the workspace itself is closed; when other panes share the
// workspace (e.g. a user's shell), only the owned pane is closed.
func (sp *Super) closeOwnAgents(ctx context.Context) int {
	wss, err := sp.s.herdr.Workspaces(ctx)
	if err != nil {
		log.Printf("ephemeral hub: list workspaces: %v", err)
		return 0
	}
	wsByID := make(map[string]Workspace, len(wss))
	for _, ws := range wss {
		wsByID[ws.ID] = ws
	}
	type ownedPane struct {
		name     string
		instance string
	}
	ownWS := map[string]bool{}
	ownPanes := map[string]ownedPane{}
	sp.mu.Lock()
	for _, w := range sp.st.Workers {
		if w == nil {
			continue
		}
		for _, id := range []string{w.WorkspaceID, workspaceOfPane(w.PaneID)} {
			if id == "" {
				continue
			}
			ws, ok := wsByID[id]
			if !ok || ws.Label != w.Name {
				continue
			}
			if workspaceOwnedSinglePane(ws, w.Name) {
				ownWS[id] = true
			} else if w.PaneID != "" && workspaceOfPane(w.PaneID) == id {
				ownPanes[w.PaneID] = ownedPane{name: w.Name, instance: w.InstanceID}
			}
		}
	}
	name, machine := sp.routerAgentLocked(), sp.routerOnLocked()
	hubID := sp.routerFallback.HubInstanceID
	sp.mu.Unlock()

	closed := 0
	if all, err := sp.listRouterWorkspaces(ctx, machine); err != nil {
		log.Printf("ephemeral hub: list Router workspaces: %v", err)
	} else if ls, answered := all[machine]; answered {
		cwd := sp.routerCwd(machine)
		for _, a := range ls.agents {
			if a.WorkspaceID == "" || !sp.isRouterAgent(a, name, machine, cwd) {
				continue
			}
			ws, ok := ls.workspaces[a.WorkspaceID]
			if !ok || (ws.Label != routerLabel && !isOwnRouterGenLabel(ws.Label, hubID)) {
				continue
			}
			ok, err := sp.closeRouterWorkspaceSafely(ctx, ws, ls.byWS[ws.ID], a.PaneID)
			if err != nil {
				log.Printf("ephemeral hub: close Router pane %s: %v", a.PaneID, err)
			}
			if ok {
				closed++
			}
		}
	}
	for id := range ownWS {
		if sp.closeWorkspace(ctx, id) {
			closed++
		}
	}
	for pane, info := range ownPanes {
		if ownWS[workspaceOfPane(pane)] {
			continue
		}
		if err := sp.s.herdr.closeWorkerPane(ctx, pane, info.name, info.instance); err != nil {
			log.Printf("ephemeral hub: close pane %s: %v", pane, err)
			continue
		}
		closed++
	}
	return closed
}

// workspaceOfPane: "w12:p1@devbox" → "w12@devbox".
func workspaceOfPane(pane string) string {
	local, machine := split(pane)
	ws, _, ok := strings.Cut(local, ":")
	if !ok || ws == "" {
		return ""
	}
	return join(ws, machine)
}
