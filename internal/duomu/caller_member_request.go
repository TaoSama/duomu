package duomu

import (
	"net/http"
	"slices"
	"strings"
)

const (
	errMemberTurnThread = "refused, nothing was sent or created: this turn includes a Feishu request from someone other than the owner, so it can only use the conversations its own events came from. " +
		"If the owner asked for this, do it after this turn ends. So it isn't lost, set a one-minute reminder in the main chat now: duomu timer add \"in 1m\", with what to send and where on stdin"
	errMemberTurnOwner = "refused: this turn includes a Feishu request from someone other than the owner, so it can't speak or decide as the owner. To tell the owner something, use duomu reply"
)

// memberLarkRequest reports whether someone other than the signed-in account
// asked for t directly. The sender comes from ingress (newLarkRequest). Rules
// and timers are the owner's, whoever wrote the message that set them off.
func (t *Trigger) memberLarkRequest() bool {
	return isLarkSource(t.Source) && (t.LarkRequest == nil || t.LarkRequest.Actor != larkOwner)
}

// routerMemberTurnLocked is the scope of a Router turn with such a request in
// it. Other events can share the turn, so its threads include where each of
// them came from. An attempt that is not confirmed yet counts: the Router may
// already be reading it.
func (sp *Super) routerMemberTurnLocked() (extCallerScope, bool) {
	var turn []*Trigger
	for _, id := range sp.routerScopeTriggersLocked() {
		if t := sp.callerTriggerLocked(id); t != nil {
			turn = append(turn, t)
		}
	}
	for _, t := range sp.st.Triggers {
		if a := t.Deliveries[routerName]; t.Status == "queued" && a.Pane != "" && a.Outcome != deliveryOutcomeUnreached && !slices.Contains(turn, t) {
			turn = append(turn, t)
		}
	}
	if !slices.ContainsFunc(turn, (*Trigger).memberLarkRequest) {
		return extCallerScope{}, false
	}
	var sc extCallerScope
	for _, t := range turn {
		sc.absorbTriggerLocked(sp, t)
	}
	return sc, true
}

// memberTurn is that scope when the caller is the Router. A conversation's own
// assistant never gets here: isScopedWorkerAllowedRoute stops it first.
func (s *Server) memberTurn(r *http.Request) (extCallerScope, bool) {
	bc, bound, valid := s.boundCaller(r)
	pane := requestPane(r)
	if s.currentSuper() == nil || bound && (!valid || bc.Kind != "router") || !bound && pane == "" {
		return extCallerScope{}, false
	}
	sup := s.currentSuper()
	sup.mu.Lock()
	sc, ok := sup.routerMemberTurnLocked()
	sup.mu.Unlock()
	if !ok || !bound && s.resolveCallerScope(r, pane).Who != routerName {
		return extCallerScope{}, false
	}
	return sc, true
}

// inTurn reports whether thread is outside Feishu and the other channels, or
// where one of the turn's events came from.
func (sc extCallerScope) inTurn(thread string) bool {
	return !strings.HasPrefix(thread, extThreadPrefix) || sc.AllowedThreads[thread]
}

func (sc extCallerScope) inboxInTurn(href string) bool {
	for thread := range sc.AllowedThreads {
		if href == inboxHrefForThread(thread) {
			return true
		}
	}
	return false
}

// memberTurnMayUse refuses to point work or a message at a conversation that
// the turn is not about.
func (s *Server) memberTurnMayUse(w http.ResponseWriter, r *http.Request, thread string) bool {
	if !strings.HasPrefix(thread, extThreadPrefix) {
		return true
	}
	if sc, ok := s.memberTurn(r); !ok || sc.inTurn(thread) {
		return true
	}
	refuseMemberTurn(w, errMemberTurnThread)
	return false
}

func refuseMemberTurn(w http.ResponseWriter, reason string) {
	writeJSON(w, http.StatusForbidden, map[string]any{"error": reason})
}
