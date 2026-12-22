package duomu

import (
	"crypto/rand"
	"crypto/subtle"
	"log"
	"net/http"
	"slices"
	"strings"
)

const (
	approveCallerUnknown  = "unknown"
	approveCallerExternal = "external_session"
)

type approveTicketCaller struct {
	kind       string
	who        string
	pane       string
	grant      string
	deliveryID string
}

type ticketApprovalGrant struct {
	token      string
	pane       string
	deliveryID string
	binding    larkRunBinding
}

func (sp *Super) issueTicketApprovalGrantLocked(who, pane, deliveryID string, binding larkRunBinding) string {
	token := rand.Text()
	if sp.ticketApprovalGrants == nil {
		sp.ticketApprovalGrants = make(map[string]ticketApprovalGrant)
	}
	sp.ticketApprovalGrants[who] = ticketApprovalGrant{token: token, pane: pane, deliveryID: deliveryID, binding: binding}
	return token
}

func (sp *Super) revokeChangedTicketApprovalGrantsLocked(before, after Settings) {
	_, beforeWord := before.triggerWords()
	_, afterWord := after.triggerWords()
	if before.ExtOtherTriggerEnabled != after.ExtOtherTriggerEnabled || beforeWord != afterWord ||
		!slices.Equal(before.ExtOtherApproveDepts, after.ExtOtherApproveDepts) {
		sp.ticketApprovalSettingsGen++
		clear(sp.ticketApprovalGrants)
	}
}

func (sp *Super) hasTicketApprovalGrantLocked(c approveTicketCaller) bool {
	g := sp.ticketApprovalGrants[c.who]
	return g.token != "" && g.pane == c.pane && g.deliveryID == c.deliveryID &&
		subtle.ConstantTimeCompare([]byte(g.token), []byte(c.grant)) == 1
}

func (s *Server) resolveApproveTicketCaller(r *http.Request, pane, grant, re string) approveTicketCaller {
	master, d := s.identity(r)
	if pane == "" || grant == "" || (!master && (d == nil || d.Kind != "machine")) {
		return approveTicketCaller{kind: approveCallerUnknown}
	}
	if d != nil {
		pane = join(pane, d.ID)
	}
	sp := s.sup
	c := approveTicketCaller{
		kind: approveCallerExternal, pane: pane, grant: grant,
		deliveryID: strings.TrimPrefix(strings.TrimSpace(re), "#"),
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	c.who = sp.workerByPaneLocked(pane)
	if c.who == "" && sp.routerTurn != nil && sp.routerTurn.Pane == pane {
		c.who = routerName
	}
	if sp.hasTicketApprovalGrantLocked(c) {
		return c
	}
	return approveTicketCaller{kind: approveCallerUnknown}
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
