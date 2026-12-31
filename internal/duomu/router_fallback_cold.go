package duomu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"
)

const (
	coldSwitchPlanned         = "planned"
	coldSwitchClosing         = "closing_old"
	coldSwitchLaunching       = "launching_new"
	coldSwitchInterrupted     = "recovery_interrupted"
	coldSwitchAwaitingReceipt = "awaiting_receipt"
	coldSwitchLaunchGrace     = shellPromptWait + aliasStartWait + 10*time.Second
)

type routerSwitchIntent struct {
	Gen                  uint64          `json:"gen"`
	State                string          `json:"state"`
	Target               routerTargetRef `json:"target"`
	TargetSlotID         string          `json:"target_slot_id,omitempty"`
	TargetActive         bool            `json:"target_active"`
	SameAlias            bool            `json:"same_alias,omitempty"`
	OldPane              string          `json:"old_pane,omitempty"`
	OldSession           string          `json:"old_session,omitempty"`
	OldHistoryID         string          `json:"old_history_id,omitempty"`
	NewPane              string          `json:"new_pane,omitempty"`
	NewCwd               string          `json:"new_cwd,omitempty"`
	NewWorkspace         string          `json:"new_workspace,omitempty"`
	NewCallerID          string          `json:"new_caller_id,omitempty"`
	ClosingPaneID        string          `json:"closing_pane_id,omitempty"`
	ClosingWorkspaceID   string          `json:"closing_workspace_id,omitempty"`
	LaunchStartedAt      time.Time       `json:"launch_started_at,omitzero"`
	LaunchAskPermissions *bool           `json:"launch_ask_permissions,omitempty"`
	LaunchModel          string          `json:"launch_model,omitempty"`
	NotBefore            time.Time       `json:"not_before,omitzero"`
	UpdatedAt            time.Time       `json:"updated_at"`
	StallNotified        bool            `json:"stall_notified,omitempty"`
	Published            bool            `json:"published,omitempty"`
	Recovery             bool            `json:"recovery,omitempty"`
	KeepOldAtWork        bool            `json:"keep_old_at_work,omitempty"`
}

func (sp *Super) routerFallbackBlocksLaunchLocked() bool {
	intent := sp.routerFallback.Intent
	return sp.routerFallback.Phase == fallbackExhausted || sp.routerFallback.CascadeProbe || intent != nil && intent.State != coldSwitchAwaitingReceipt
}

// reconcileColdSwitch gives one runner exclusive control of this generation's
// workspaces. Network calls and alias start wait outside the scheduler lock.
func (sp *Super) reconcileColdSwitch(ctx context.Context) {
	sp.mu.Lock()
	rt := sp.routerFallback
	if rt.Intent == nil || rt.Intent.State == coldSwitchInterrupted || sp.s == nil || sp.s.herdr == nil ||
		sp.routerStartupCancelled ||
		sp.routerLaunching || sp.routerRestarting || sp.routerSwitch != nil || sp.dream != nil ||
		sp.now().Before(rt.Intent.NotBefore) ||
		(rt.Intent.State == coldSwitchAwaitingReceipt && sp.listedRouterPaneLocked() == rt.Intent.NewPane) {
		sp.mu.Unlock()
		return
	}
	intent := *rt.Intent
	sp.routerLaunching = true
	sp.mu.Unlock()

	go func() {
		defer func() {
			sp.mu.Lock()
			sp.routerLaunching = false
			sp.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := sp.reconcileColdSwitchPass(ctx, rt.HubInstanceID, intent); err != nil {
			log.Printf("Router switch generation %d (%s): %v", intent.Gen, intent.State, err)
		}
	}()
}

// updateColdIntent persists changes before any corresponding herdr side effect.
func (sp *Super) updateColdIntent(intent *routerSwitchIntent, update func(*routerFallbackRuntime)) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	next := sp.routerFallback
	if next.Intent == nil || next.Intent.State == coldSwitchInterrupted || next.Intent.Gen != intent.Gen || next.Intent.State != intent.State {
		return errors.New("主会话切换状态已变更")
	}
	nextIntent := *next.Intent
	next.Intent = &nextIntent
	update(&next)
	nextIntent.UpdatedAt = sp.now()
	if err := sp.commitRouterFallbackLocked(next); err != nil {
		return err
	}
	*intent = nextIntent
	return nil
}

func (sp *Super) reconcileColdSwitchPass(ctx context.Context, hubID string, intent routerSwitchIntent) error {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	sp.mu.Lock()
	current := sp.routerFallback.Intent
	valid := sp.routerFallback.HubInstanceID == hubID && current != nil &&
		current.Gen == intent.Gen && current.State == intent.State && current.State != coldSwitchInterrupted
	sp.mu.Unlock()
	if !valid {
		return errors.New("主会话切换状态已变更")
	}
	switch intent.State {
	case coldSwitchPlanned, coldSwitchClosing:
		closed, err := sp.closeOldColdRouter(ctx, hubID, &intent)
		if err != nil || !closed {
			return err
		}
	case coldSwitchLaunching, coldSwitchAwaitingReceipt:
	default:
		return fmt.Errorf("unknown router switch state %q", intent.State)
	}
	machine := intent.Target.Machine
	all, err := sp.listRouterWorkspaces(withRawAgentNames(ctx), machine)
	if err != nil {
		if intent.Recovery {
			sp.failColdRecovery(intent.Gen, err.Error())
		}
		return err
	}
	lists, answered := all[machine]
	if !answered {
		if intent.Recovery {
			targetLabel := machine
			if targetLabel == "" {
				targetLabel = "本机"
			}
			sp.failColdRecovery(intent.Gen, fmt.Sprintf("目标电脑 %s 未响应，请检查设备连接", targetLabel))
		}
		return nil
	}
	sp.prunePreservedRouterWorkspaces(all)
	err = sp.reconcileColdTarget(ctx, hubID, &intent, lists)
	if err != nil && intent.Recovery {
		sp.failColdRecovery(intent.Gen, err.Error())
	}
	return err
}

func (sp *Super) closeOldColdRouter(ctx context.Context, hubID string, intent *routerSwitchIntent) (bool, error) {
	if intent.State == coldSwitchPlanned {
		err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
			rt.Intent.State = coldSwitchClosing
		})
		if err != nil {
			return false, err
		}
	}
	if intent.OldPane != "" {
		machine := machineOf(intent.OldPane)
		all, err := sp.listRouterWorkspaces(ctx, machine)
		if err != nil {
			return false, err
		}
		lists, answered := all[machine]
		if !answered {
			return false, nil
		}
		sp.prunePreservedRouterWorkspaces(all)
		if p, found := lists.panes[intent.OldPane]; found {
			ws, found := lists.workspaces[p.WorkspaceID]
			if !found {
				return false, nil // the two lists straddled a workspace change
			}
			if machine != "" {
				if err := sp.syncColdRouterMachine(ctx, machine); err != nil {
					return false, fmt.Errorf("同步原会话记忆：%w", err)
				}
			}
			if !sp.verifyOldColdRouter(hubID, intent, lists, ws, p) {
				// The old ID now denotes a different object.
				return sp.advanceColdFromOld(intent)
			}
			if err := sp.ensureMemory(); err != nil {
				return false, err
			}
			if intent.KeepOldAtWork {
				sp.mu.Lock()
				typing := !sp.webTypingUntilLocked(sp.now()).IsZero()
				sp.mu.Unlock()
				if typing || sp.routerPaneHolds(ctx, p.ID, deref(lists.agents[p.ID].Agent), lists.agents[p.ID].AgentStatus) {
					return sp.keepOldColdRouter(intent, ws, p.ID, cmp.Or(workerAgentSession(lists.agents[p.ID]), intent.OldSession))
				}
			}
			if err := sp.archiveOldColdRouter(intent, machine, lists.agents[p.ID]); err != nil {
				return false, err
			}
			closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, lists.byWS[ws.ID], p.ID)
			if err != nil || !closed {
				return false, err
			}
			return sp.advanceColdFromOld(intent)
		}
	}
	if err := sp.ensureMemory(); err != nil {
		return false, err
	}
	return sp.advanceColdFromOld(intent)
}

func (sp *Super) verifyOldColdRouter(hubID string, intent *routerSwitchIntent, lists routerWorkspaceLists, ws Workspace, p Pane) bool {
	machine := machineOf(p.ID)
	cwd := sp.routerCwd(machine)
	a, hasAgent := lists.agents[p.ID]
	if !isOwnRouterGenLabel(ws.Label, hubID) &&
		!sp.legacyRouterWorkspaceOwned(ws, lists.byWS[ws.ID], cwd, p.ID) &&
		(ws.Label != routerLabel || !hasAgent || !sp.routerWorkspaceCwdMatches(machine, deref(a.Cwd), cwd)) {
		return false
	}
	if ws.Label == routerGenLabel(hubID, intent.Gen) {
		return false
	}
	if hasAgent && a.Agent != nil {
		if !sp.routerWorkspaceCwdMatches(machine, deref(a.Cwd), cwd) {
			return false
		}
		if sid := workerAgentSession(a); sid != "" && intent.OldSession != "" && sid != intent.OldSession {
			return false
		}
	}
	return true
}

func (sp *Super) archiveOldColdRouter(intent *routerSwitchIntent, machine string, agent Agent) error {
	if intent.OldSession == "" || intent.OldHistoryID != "" {
		return nil
	}
	kind := externalKinds[deref(agent.Agent)]
	if kind == "" {
		sp.mu.Lock()
		kind = sp.routerFallback.Current.Kind
		if kind == "" {
			kind = sp.st.Settings.RouterKind
		}
		sp.mu.Unlock()
	}
	id := sp.rememberOldRouter(kind, machine, intent.OldSession)
	if id == "" {
		return nil
	}
	return sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		rt.Intent.OldHistoryID = id
	})
}

// rememberOldRouter lists a replaced main session in the history, and returns
// its ID there.
func (sp *Super) rememberOldRouter(kind, machine, session string) string {
	if session == "" {
		return ""
	}
	now := sp.now()
	ended := &Ended{Kind: kind, Machine: machine, Cwd: sp.routerCwd(machine), Name: routerName,
		Session: session, Ended: now, Title: "Duomu · 切换前的会话（" + now.Format("01-02 15:04") + "）"}
	sp.s.rememberRouter(ended)
	return ended.ID
}

func (sp *Super) advanceColdFromOld(intent *routerSwitchIntent) (bool, error) {
	err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		rt.Intent.State = coldSwitchLaunching
	})
	return err == nil, err
}

func (sp *Super) reconcileColdTarget(ctx context.Context, hubID string, intent *routerSwitchIntent, lists routerWorkspaceLists) error {
	label := routerGenLabel(hubID, intent.Gen)
	sp.mu.Lock()
	preserved := maps.Clone(sp.routerFallback.PreservedWorkspaces)
	sp.mu.Unlock()
	if intent.ClosingPaneID != "" { // B0
		return sp.reconcileClosingColdPane(ctx, hubID, intent, lists, preserved)
	}
	if old := lists.workspaces[intent.NewWorkspace]; old.Label == label && preserved[old.ID] == label &&
		lists.panes[intent.NewPane].WorkspaceID != old.ID {
		return sp.replaceColdGeneration(ctx, hubID, intent, Workspace{})
	}
	ws, pane, ambiguous := coldWorkspaceAndPane(label, intent, lists, preserved)
	if ambiguous {
		return sp.noteColdLaunchStall(intent)
	}
	if intent.State == coldSwitchAwaitingReceipt {
		if a := lists.agents[pane.ID]; a.Agent != nil {
			machine := intent.Target.Machine
			cwd := sp.routerCwd(machine)
			named := a.Name != nil && deref(a.Name) != ""
			if deref(a.Agent) != kinds[intent.Target.Kind] || (named && deref(a.Name) != sp.routerAgent()) ||
				(cwd != "" && !sp.routerWorkspaceCwdMatches(machine, deref(a.Cwd), cwd)) {
				return sp.replaceColdGeneration(ctx, hubID, intent, ws)
			}
			return nil
		}
		if ws.ID != "" && pane.ID == "" {
			return sp.replaceColdGeneration(ctx, hubID, intent, ws)
		}
	}
	if ws.ID == "" { // B4
		return sp.restartColdGeneration(ctx, hubID, intent)
	}
	if pane.ID == "" {
		if intent.NewPane != "" {
			// A sibling or reused ID is still visible, but the recorded
			// Router pane is gone. Leave the workspace and retire this label.
			return sp.replaceColdGeneration(ctx, hubID, intent, ws)
		}
		return sp.noteColdLaunchStall(intent)
	}
	agent, listed := lists.agents[pane.ID]
	if intent.State != coldSwitchAwaitingReceipt && listed && !agent.LaunchPending && agent.Agent != nil &&
		deref(agent.Agent) == kinds[intent.Target.Kind] && deref(pane.Agent) == deref(agent.Agent) &&
		agent.AgentStatus != "exited" && agent.AgentStatus != "gone" {
		return sp.recoverColdRunningRouter(ctx, hubID, intent, ws, pane, lists, agent)
	}
	if pane.Agent != nil || listed && (agent.Agent != nil || agent.LaunchPending) ||
		sp.now().Sub(intent.LaunchStartedAt) <= coldSwitchLaunchGrace {
		return sp.noteColdLaunchStall(intent) // B2
	}
	_, bare, err := sp.s.herdr.paneGen(ctx, pane.ID)
	if err != nil || !bare {
		return sp.noteColdLaunchStall(intent)
	}
	// B3: all three lists and the foreground group confirm a bare shell.
	panes := lists.byWS[ws.ID]
	switch {
	case ws.PaneCount > 1 || len(panes) > 1 || preserved[ws.ID] == ws.Label:
		err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
			rt.Intent.ClosingPaneID, rt.Intent.ClosingWorkspaceID = pane.ID, ws.ID
			rt.PreservedWorkspaces = maps.Clone(rt.PreservedWorkspaces)
			ensureMap(&rt.PreservedWorkspaces)
			rt.PreservedWorkspaces[ws.ID] = ws.Label
		})
		if err != nil {
			return err
		}
		if err := sp.s.herdr.ClosePane(ctx, pane.ID); err != nil && !notFound(err) {
			return err
		}
		return sp.replaceColdGeneration(ctx, hubID, intent, ws)
	case ws.PaneCount == 1 && len(panes) == 1:
		// Save the discovered anchors before closing. A lost ACK still
		// leaves B4 enough information to clear them and rebuild.
		err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
			rt.Intent.NewWorkspace, rt.Intent.NewPane = ws.ID, pane.ID
		})
		if err != nil {
			return err
		}
		closed, err := sp.closeRouterWorkspaceSafely(ctx, ws, panes, pane.ID)
		if err != nil || !closed {
			return err
		}
		return sp.restartColdGeneration(ctx, hubID, intent)
	default:
		return nil
	}
}

func coldWorkspaceAndPane(label string, intent *routerSwitchIntent, lists routerWorkspaceLists, preserved map[string]string) (Workspace, Pane, bool) {
	var ws Workspace
	for _, candidate := range lists.workspaces {
		if candidate.Label != label || (preserved[candidate.ID] == label &&
			(intent.NewPane == "" || lists.panes[intent.NewPane].WorkspaceID != candidate.ID)) {
			continue
		}
		if ws.ID != "" {
			return Workspace{}, Pane{}, true
		}
		ws = candidate
	}
	if ws.ID == "" {
		return ws, Pane{}, false
	}
	if intent.NewPane != "" {
		p := lists.panes[intent.NewPane]
		if p.WorkspaceID == ws.ID {
			return ws, p, false
		}
		if intent.NewWorkspace == ws.ID {
			return ws, Pane{}, false
		}
	}
	panes := lists.byWS[ws.ID]
	if len(panes) == 1 && panes[0].ID != intent.OldPane {
		return ws, panes[0], false
	}
	return ws, Pane{}, len(panes) > 1
}

func (sp *Super) reconcileClosingColdPane(ctx context.Context, hubID string, intent *routerSwitchIntent, lists routerWorkspaceLists, preserved map[string]string) error {
	ws := lists.workspaces[intent.ClosingWorkspaceID]
	p := lists.panes[intent.ClosingPaneID]
	a := lists.agents[intent.ClosingPaneID]
	if p.ID != "" && p.WorkspaceID == intent.ClosingWorkspaceID &&
		ws.Label == routerGenLabel(hubID, intent.Gen) && preserved[ws.ID] == ws.Label &&
		p.Agent == nil && a.Agent == nil && !a.LaunchPending {
		_, bare, err := sp.s.herdr.paneGen(ctx, p.ID)
		if err != nil {
			var changed *paneChangedError
			if !errors.As(err, &changed) || changed.Reason != paneChangedGone {
				return err
			}
		}
		if bare {
			if err := sp.s.herdr.ClosePane(ctx, p.ID); err != nil && !notFound(err) {
				return err
			}
		}
	}
	return sp.replaceColdGeneration(ctx, hubID, intent, Workspace{})
}

func clearColdLaunchAnchors(intent *routerSwitchIntent, now time.Time) {
	intent.State = coldSwitchLaunching
	intent.NewWorkspace, intent.NewPane, intent.NewCwd, intent.NewCallerID = "", "", "", ""
	intent.ClosingPaneID, intent.ClosingWorkspaceID = "", ""
	intent.LaunchStartedAt = now
	intent.LaunchAskPermissions, intent.LaunchModel = nil, ""
}

func (sp *Super) replaceColdGeneration(ctx context.Context, hubID string, intent *routerSwitchIntent, preserve Workspace) error {
	if err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		rt.SwitchGen++
		rt.Intent.Gen = rt.SwitchGen
		if rt.PendingTail != nil {
			tail := *rt.PendingTail
			tail.Gen = rt.SwitchGen
			rt.PendingTail = &tail
		}
		if preserve.ID != "" {
			rt.PreservedWorkspaces = maps.Clone(rt.PreservedWorkspaces)
			ensureMap(&rt.PreservedWorkspaces)
			rt.PreservedWorkspaces[preserve.ID] = preserve.Label
		}
		clearColdLaunchAnchors(rt.Intent, sp.now())
	}); err != nil {
		return err
	}
	return sp.launchColdSwitchRouter(ctx, hubID, intent)
}

func (sp *Super) restartColdGeneration(ctx context.Context, hubID string, intent *routerSwitchIntent) error {
	if err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) {
		clearColdLaunchAnchors(rt.Intent, sp.now())
	}); err != nil {
		return err
	}
	return sp.launchColdSwitchRouter(ctx, hubID, intent)
}

func (sp *Super) noteColdLaunchStall(intent *routerSwitchIntent) error {
	if intent.StallNotified || intent.LaunchStartedAt.IsZero() || sp.now().Sub(intent.LaunchStartedAt) <= 3*coldSwitchLaunchGrace {
		return nil
	}
	if err := sp.updateColdIntent(intent, func(rt *routerFallbackRuntime) { rt.Intent.StallNotified = true }); err != nil {
		return err
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.addEntryLocked("event", mainThread, "主会话启动时间过长，请检查运行电脑上的会话。", "", "info")
	return nil
}

func (sp *Super) recoverColdRunningRouter(ctx context.Context, hubID string, intent *routerSwitchIntent, ws Workspace, p Pane, lists routerWorkspaceLists, agent Agent) error {
	if intent.Target.Machine != "" && sp.routerCwd(intent.Target.Machine) == "" {
		if err := sp.syncColdRouterMachine(ctx, intent.Target.Machine); err != nil {
			return err
		}
	}
	name := deref(agent.Name)
	if !validRouterName(name) {
		agents := slices.Collect(maps.Values(lists.agents))
		var err error
		name, err = sp.assignSpareRouterName(ctx, intent.Target.Machine, p.ID, kinds[intent.Target.Kind], nil, nil, agents)
		if err != nil {
			return err
		}
	}
	model := intent.Target.Model
	if intent.LaunchAskPermissions != nil {
		model = intent.LaunchModel
	} else if intent.Target.Alias != "" {
		// The CLI is already running. A subsequently removed alias can't
		// change its launch; leave model metadata unknown if it's unavailable.
		alias := sp.s.findAliasOn(ctx, intent.Target.Machine, intent.Target.Alias)
		if alias != nil {
			model = aliasModel(alias, model)
		}
	}
	return sp.publishColdRouter(ctx, hubID, intent, ws.ID, p.ID, name, model)
}
