package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"
)

const replyUsageTimeout = 2 * time.Second

// routerRunInfo supplies the cached Router metadata for confirmed inbox drafts.
func (sp *Super) routerRunInfo() runInfo {
	sp.mu.Lock()
	info, usage := sp.routerRunInfoLocked()
	machine := sp.routerOnLocked()
	sp.mu.Unlock()
	info.applyUsage(usage)
	info.Machine = sp.machineLabel(machine)
	return info
}

func (sp *Super) routerRunInfoLocked() (runInfo, ctxUsage) {
	kind := sp.effectiveRouterSettingsLocked().Kind
	info := runInfo{Agent: agentLabel(kind), Worker: "Duomu", StartedAt: sp.routerStartedAtLocked()}
	if run := sp.routerRunLocked(); run != nil {
		info.Model, info.Effort = run[0], run[1]
	}
	return info, sp.routerUsage
}

// routerReplyRunInfo describes a reply written by the Router itself.
func (sp *Super) routerReplyRunInfo(ctx context.Context) runInfo {
	sp.mu.Lock()
	ri, usage := sp.routerRunInfoLocked()
	machine, name := sp.routerOnLocked(), sp.routerAgentLocked()
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, replyUsageTimeout)
	defer cancel()
	if a := sp.routerReplyAgent(ctx, machine, name); a != nil {
		kind := deref(a.Agent)
		ri.Agent = agentLabel(kind)
		session := ""
		if a.Session != nil {
			session = sessionID(a.Session.Kind, a.Session.Value)
		}
		probed := sp.paneReplyUsage(ctx, &ri, kind, a.PaneID, session, deref(a.Cwd))
		usage.Model = cmp.Or(probed.Model, usage.Model)
		usage.Effort = cmp.Or(probed.Effort, usage.Effort)
		if probed.Used > 0 {
			usage.Used, usage.Window = probed.Used, probed.Window
		}
	}
	ri.applyUsage(usage)
	ri.Machine = sp.machineLabel(machine)
	return ri
}

func (sp *Super) routerReplyAgent(ctx context.Context, machine, name string) *Agent {
	h := sp.s.herdr
	m, err := h.machine(machine)
	if err != nil || m == nil {
		return nil
	}
	raw, cached := m.snap.get("agent.list")
	if !cached {
		if m.conn == nil {
			return nil
		}
		raw, err = m.conn.call(ctx, "agent.list", nil)
		if err != nil {
			return nil
		}
		if machine != "" {
			raw = suffixIDs(raw, machine)
		}
	}
	var list struct{ Agents []Agent }
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil
	}
	cwd := sp.routerCwd(machine)
	for _, a := range list.Agents {
		if deref(a.Name) == "" {
			known := h.namedFor(a.PaneID)
			a.Name = &known
		}
		if h.isRouterAgent(a, name, machine, cwd) {
			return &a
		}
	}
	return nil
}

// runInfo is what is known of w without asking its pane.
func (w *Worker) runInfo() runInfo {
	ri := runInfo{Agent: agentLabel(w.Kind), Worker: w.Name, Model: w.Model, Effort: w.Effort}
	if w.Run != nil {
		ri.Model, ri.Effort = cmp.Or(w.Run[0], ri.Model), cmp.Or(w.Run[1], ri.Effort)
	}
	return ri
}

// workerRunInfo captures the worker's model when its report or reply is recorded.
func (sp *Super) workerRunInfo(ctx context.Context, w *Worker) runInfo {
	ri := w.runInfo()
	ctx, cancel := context.WithTimeout(ctx, replyUsageTimeout)
	defer cancel()
	ri.applyUsage(sp.paneReplyUsage(ctx, &ri, w.Kind, w.PaneID, w.Session, w.Cwd))
	ri.Machine = sp.machineLabel(w.Machine)
	return ri
}

func (sp *Super) paneReplyUsage(ctx context.Context, ri *runInfo, kind, pane, session, cwd string) ctxUsage {
	if pane == "" {
		return ctxUsage{}
	}
	if run, ok := sp.s.herdr.Run(pane); ok {
		ri.Model, ri.Effort = cmp.Or(run[0], ri.Model), cmp.Or(run[1], ri.Effort)
	}
	kind = cmp.Or(kinds[kind], kind)
	local, machine := split(pane)
	// Older nodes need an explicit Codex session ID. Newer nodes can also
	// find the rollout by title when herdr has no ID.
	if session == "" && (kind == "claude" || kind == "codex" && machine != "") {
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err == nil && info.Agent.Session != nil {
			session = sessionID(info.Agent.Session.Kind, info.Agent.Session.Value)
		}
	}
	var usage ctxUsage
	if machine == "" {
		usage = sp.s.contextFor(ctx, kind, session, local, cwd, 0)
	} else if client, err := sp.s.herdr.Client(machine); err == nil {
		query := url.Values{"kind": {kind}, "session": {session}, "pane": {local}, "cwd": {cwd}}
		if err := nodeJSON(ctx, client, http.MethodGet, "/api/context?"+query.Encode(), nil, &usage); err != nil {
			log.Printf("reply model: %v", err)
		}
	}
	return usage
}

func (ri *runInfo) applyUsage(u ctxUsage) {
	ri.Model = modelLabel(cmp.Or(u.Model, ri.Model))
	ri.Effort = cmp.Or(u.Effort, ri.Effort)
	if u.Window > 0 && u.Used > 0 {
		ri.Ctx = fmt.Sprintf("%d%%", u.Pct())
	}
}
