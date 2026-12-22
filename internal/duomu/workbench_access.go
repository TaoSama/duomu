package duomu

import (
	"log"
	"net/http"
	"slices"
	"strings"
)

// approveTicketCaller explicitly proves the caller class for controlled ticket
// approval writes. Any unrecognized pane, ended worker, machine token without
// a live pane, or incomplete agent listing resolves to approveCallerUnknown
// and is hard-refused (never treated as an owner fallback).
const (
	approveCallerUnknown  = "unknown"
	approveCallerHuman    = "human"
	approveCallerOwner    = "owner_session"
	approveCallerExternal = "external_session"
)

type approveTicketCaller struct {
	kind string
	who  string
	pane string
}

func (s *Server) resolveApproveTicketCaller(r *http.Request, pane string) approveTicketCaller {
	_, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	if pane == "" {
		if machine {
			return approveTicketCaller{kind: approveCallerUnknown}
		}
		return approveTicketCaller{kind: approveCallerHuman, who: wbHuman}
	}
	if machine {
		pane = join(pane, d.ID)
	}
	sp := s.sup
	agents, answered, listed := sp.agentsListed(withCachedLists(r.Context()))
	if !listed {
		return approveTicketCaller{kind: approveCallerUnknown, pane: pane}
	}
	live := sp.byName(agents)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if name := sp.workerByPaneLocked(pane); name != "" {
		w := sp.st.Workers[name]
		if w == nil || w.Ended || w.Stopped || w.stopping || w.PaneID != pane {
			return approveTicketCaller{kind: approveCallerUnknown, pane: pane}
		}
		if sp.workerOnExternalLocked(w, true) || (w.ConvTrigger != "" && sp.callerTriggerLocked(w.ConvTrigger) == nil) {
			return approveTicketCaller{kind: approveCallerExternal, who: name, pane: pane}
		}
		return approveTicketCaller{kind: approveCallerOwner, who: name, pane: pane}
	}
	if live[routerName].Pane == pane ||
		(sp.routerTurn != nil && (sp.routerTurn.Pane == pane || sp.routerTurn.HandoffPane == pane)) {
		if !answered[sp.routerOnLocked()] {
			return approveTicketCaller{kind: approveCallerUnknown, pane: pane}
		}
		if sp.routerOnExternalLocked(true) || sp.routerHasMissingTriggerLocked() {
			return approveTicketCaller{kind: approveCallerExternal, who: routerName, pane: pane}
		}
		return approveTicketCaller{kind: approveCallerOwner, who: routerName, pane: pane}
	}
	// Ended workers and unrecognized panes are NEVER treated as owner sessions.
	return approveTicketCaller{kind: approveCallerUnknown, pane: pane}
}

func (sp *Super) routerHasMissingTriggerLocked() bool {
	for _, id := range sp.routerUnsettledTriggersLocked() {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil || t == nil {
			return true
		}
	}
	return false
}

// paneCaller identifies the human, Router, or a managed worker and its conversation.
func (s *Server) paneCaller(r *http.Request, pane string, extensionWrite bool) (who string, external bool) {
	who, external, _ = s.classifyPaneCaller(r, pane, extensionWrite)
	return who, external
}

// classifyPaneCaller also identifies panes still recorded for ended workers.
func (s *Server) classifyPaneCaller(r *http.Request, pane string, extensionWrite bool) (who string, external, worker bool) {
	_, d := s.identity(r)
	machine := d != nil && d.Kind == "machine"
	if pane == "" {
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

func (sp *Super) workerOnExternalLocked(w *Worker, extensionWrite bool) bool {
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
