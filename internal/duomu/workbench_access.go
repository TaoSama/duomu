package duomu

import (
	"context"
	"log"
	"net/http"
	"slices"
	"strings"
)

const codexThreadHeader = "X-Duomu-Codex-Thread"

func rawRequestCodexThread(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(getDualHeader(r.Header, codexThreadHeader))
}

// paneCaller identifies the human, Router, or a managed worker and its conversation.
func (s *Server) paneCaller(r *http.Request, pane string, extensionWrite bool) (who string, external bool) {
	who, external, _ = s.classifyPaneCaller(r, pane, extensionWrite)
	return who, external
}

// classifyPaneCaller also identifies panes still recorded for ended workers.
func (s *Server) classifyPaneCaller(r *http.Request, pane string, extensionWrite bool) (who string, external, worker bool) {
	master, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	browser := d != nil && d.Kind == "browser"
	pane = strings.TrimSpace(pane)
	if pane == "" {
		if codexThread := rawRequestCodexThread(r); codexThread != "" && !browser && (master || machine) {
			machineID := ""
			if machine {
				machineID = d.ID
			}
			return s.classifyCodexThreadCaller(r.Context(), machineID, codexThread, extensionWrite)
		}
		if machine {
			return "", true, false
		}
		return wbHuman, false, false
	}
	if machine {
		pane = join(pane, d.ID)
	}
	sp := s.sup
	agents, answered, listed := sp.agentsListed(withCachedLists(r.Context()))
	live := sp.byName(agents)
	return s.classifyResolvedPaneWithAgents(pane, extensionWrite, live, answered, listed)
}

func (s *Server) classifyResolvedPaneWithAgents(pane string, extensionWrite bool, live map[string]liveAgent, answered map[string]bool, listed bool) (who string, external, worker bool) {
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if name := sp.workerByPaneLocked(pane); name != "" {
		return name, sp.workerOnExternalLocked(sp.st.Workers[name], extensionWrite), true
	}
	if live[routerName].Pane == pane {
		return routerName, sp.routerOnExternalLocked(extensionWrite), false
	}
	if matched, external := sp.endedWorkerOnPaneLocked(pane, extensionWrite); matched {
		return "", external, true
	}
	if sp.routerTurn != nil && (sp.routerTurn.Pane == pane || sp.routerTurn.HandoffPane == pane) {
		return routerName, sp.routerOnExternalLocked(extensionWrite), false
	}
	return "", extensionWrite && (!listed || !answered[sp.routerOnLocked()]) && sp.routerOnExternalLocked(true), false
}

// resolveCodexCallerPane maps X-Duomu-Codex-Thread (sent by the CLI when
// Codex's shared app-server strips HERDR_PANE_ID) to a live Router or worker
// pane on the caller's authenticated machine. Returns "" when unmatched,
// malformed, cross-machine, ended, or ambiguous.
func (s *Server) resolveCodexCallerPane(r *http.Request) string {
	if s == nil || s.sup == nil || r == nil {
		return ""
	}
	codexThread := rawRequestCodexThread(r)
	if !conversationRe.MatchString(codexThread) {
		return ""
	}
	master, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	if !master && !machine {
		return ""
	}
	machineID := ""
	if machine {
		machineID = d.ID
	}
	agents, _, _ := s.sup.agentsListed(withCachedLists(r.Context()))
	live := s.sup.byName(agents)
	pane, _ := s.resolveLiveCodexThreadPane(r.Context(), machineID, codexThread, live)
	return pane
}

func (s *Server) classifyCodexThreadCaller(ctx context.Context, machineID, codexThread string, extensionWrite bool) (who string, external, worker bool) {
	if !conversationRe.MatchString(codexThread) || s.sup == nil {
		return "", true, false
	}
	sp := s.sup
	agents, answered, listed := sp.agentsListed(withCachedLists(ctx))
	live := sp.byName(agents)

	pane, ambiguous := s.resolveLiveCodexThreadPane(ctx, machineID, codexThread, live)
	if ambiguous || pane == "" {
		return "", true, false
	}
	return s.classifyResolvedPaneWithAgents(pane, extensionWrite, live, answered, listed)
}

func (s *Server) resolveLiveCodexThreadPane(ctx context.Context, machineID, codexThread string, live map[string]liveAgent) (pane string, ambiguous bool) {
	sp := s.sup
	sp.mu.Lock()
	matchedPane, amb, unknownPanes, candidates := sp.matchLiveCodexThreadLocked(machineID, codexThread, live)
	sp.mu.Unlock()
	if amb {
		return "", true
	}
	if matchedPane != "" {
		return matchedPane, false
	}
	if len(unknownPanes) == 0 {
		return "", false
	}
	bindings := s.codexSessions(ctx, machineID, unknownPanes)
	var found string
	for localPane, wantName := range candidates {
		b, ok := bindings[localPane]
		if !ok || b.Session != codexThread || b.Name != wantName {
			continue
		}
		fullPane := join(localPane, machineID)
		if found != "" && found != fullPane {
			return "", true
		}
		found = fullPane
	}
	return found, false
}

func (sp *Super) matchLiveCodexThreadLocked(machineID, codexThread string, live map[string]liveAgent) (matchedPane string, ambiguous bool, unknownPanes []string, candidates map[string]string) {
	recordMatch := func(p string) bool {
		if matchedPane != "" && matchedPane != p {
			ambiguous = true
			return false
		}
		matchedPane = p
		return true
	}
	addUnknown := func(fullPane, agentName string) {
		if fullPane == "" || agentName == "" || machineOf(fullPane) != machineID {
			return
		}
		localPane, _ := split(fullPane)
		if localPane == "" {
			return
		}
		if candidates == nil {
			candidates = map[string]string{}
		}
		if _, exists := candidates[localPane]; !exists {
			candidates[localPane] = agentName
			unknownPanes = append(unknownPanes, localPane)
		}
	}

	if r, ok := live[routerName]; ok && r.Pane != "" && kinds[r.Kind] == "codex" && machineOf(r.Pane) == machineID {
		switch {
		case r.Session == codexThread:
			if !recordMatch(r.Pane) {
				return "", true, nil, nil
			}
		case r.Session == "":
			addUnknown(r.Pane, sp.routerAgentLocked())
		}
	}

	for _, w := range sp.st.Workers {
		if w.Ended || w.PaneID == "" || w.Machine != machineID || machineOf(w.PaneID) != machineID || kinds[w.Kind] != "codex" {
			continue
		}
		liveAgent, hasLive := live[w.Name]
		liveSess := ""
		if hasLive && liveAgent.Pane == w.PaneID {
			liveSess = liveAgent.Session
		}
		switch {
		case liveSess == codexThread:
			if !recordMatch(w.PaneID) {
				return "", true, nil, nil
			}
		case liveSess != "":
			// Live herdr reports a different session on this pane; never trust stale w.Session.
		case w.Session == codexThread:
			if !recordMatch(w.PaneID) {
				return "", true, nil, nil
			}
		case w.Session == "":
			addUnknown(w.PaneID, w.Name)
		}
	}
	return matchedPane, ambiguous, unknownPanes, candidates
}

func (sp *Super) workerOnExternalLocked(w *Worker, extensionWrite bool) bool {
	if w == nil || w.Restricted {
		return true
	}
	var anchor *Trigger
	if extensionWrite && w.LarkRequestTrigger != "" {
		anchor = sp.callerTriggerLocked(w.LarkRequestTrigger)
		if !sp.ownerLarkRequestLocked(anchor) {
			return true
		}
	}
	ownThread := ""
	if strings.HasPrefix(w.Thread, extThreadPrefix) {
		if !extensionWrite {
			return true
		}
		request := anchor
		if w.ConvTrigger != "" {
			request = sp.callerTriggerLocked(w.ConvTrigger)
		}
		if request == nil || request.effectiveExtThread() != w.Thread || !sp.ownerLarkRequestLocked(request) {
			return true
		}
		if w.ConvTrigger != "" {
			ownThread = w.Thread
		}
	}
	for id, th := range sp.st.Threads {
		if id != ownThread && strings.HasPrefix(id, extThreadPrefix) && slices.Contains(th.Subscribers, w.Name) {
			return true
		}
	}
	return false
}

// An ended worker can retain its pane while it is still visible to the agent.
func (sp *Super) endedWorkerOnPaneLocked(pane string, extensionWrite bool) (matched, external bool) {
	for _, w := range sp.st.Workers {
		if w.Ended && w.PaneID == pane {
			matched = true
			if sp.workerOnExternalLocked(w, extensionWrite) {
				return true, true
			}
		}
	}
	return matched, false
}

func (sp *Super) callerTriggerLocked(id string) *Trigger {
	if id == "" {
		return nil
	}
	t, err := sp.deliveryTriggerLocked(id)
	if err != nil {
		log.Printf("check caller request %s: %v", id, err)
		return nil
	}
	return t
}

func (sp *Super) ownerLarkRequestLocked(t *Trigger) bool {
	if t == nil {
		return false
	}
	source := t.effectiveExtSource()
	if t.DraftRequest != nil {
		source = t.DraftRequest.Source
	}
	if !isLarkSource(source) {
		return false
	}
	delivery, ok := sp.larkDeliveryLocked(t)
	return ok && delivery.mode == larkOwner
}
