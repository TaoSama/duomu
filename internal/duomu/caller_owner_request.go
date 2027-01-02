package duomu

import (
	"net/http"
	"slices"
	"strings"
)

// ownerFeishuRequestLocked is the Feishu request w works on, when the
// signed-in account sent it. The sender comes from ingress (newLarkRequest),
// never from the message text, so quoting, forwarding or claiming to be the
// owner does not qualify. A conversation's assistant has one only during the
// turn that answers it, and is confined to its conversation otherwise.
//
// That assistant (extCallerScope.OwnerTurn) has the Router's access in the main
// chat; a worker dispatched for the request has an ordinary worker's. Neither
// gets around ownerActionNeedsConfirm, see bypassesOwnerConfirm.
func (sp *Super) ownerFeishuRequestLocked(w *Worker) *Trigger {
	if w == nil || w.Restricted || w.Ended || w.Stopped || w.DraftTrigger != "" {
		return nil
	}
	id := w.LarkRequestTrigger
	if w.Conv != "" {
		if id = w.ConvTrigger; !w.OwnerSession {
			return nil // it also answers other people
		}
	}
	t := sp.callerTriggerLocked(id)
	if t == nil || t.Source != larkSource || t.DraftRequest != nil || t.DraftAuthScope != nil ||
		t.LarkRequest == nil || t.LarkRequest.Actor != larkOwner || sp.workerOnExternalLocked(w, true) {
		return nil
	}
	return t
}

// ownerFeishuScope is the caller's scope when it works on such a request.
func (s *Server) ownerFeishuScope(r *http.Request) (extCallerScope, bool) {
	bc, isBound, valid := s.boundCaller(r)
	if !isBound || !valid || bc.Kind != "worker" || s.currentSuper() == nil {
		return extCallerScope{}, false
	}
	sc := s.resolveCallerScope(r, "")
	return sc, sc.OwnerRequest != ""
}

// ownerMayAddress refuses output addressed to another chat. Sends go through
// the extension's actions, which run once and are told of in the main chat.
func (s *Server) ownerMayAddress(w http.ResponseWriter, r *http.Request, thread string) bool {
	sc, ok := s.ownerFeishuScope(r)
	if !ok || !strings.HasPrefix(thread, extThreadPrefix) || thread == sc.OwnerThread {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]any{"error": "发到别的会话请用 duomu ext do larkx send_message，不要用 duomu reply"})
	return false
}

const errOtherFeishuWorker = "这个 worker 在为别的飞书会话或别人的请求工作，不能把本人的内容交给它"

// ownerMayDispatch reports whether the owner's assistant may hand work to w.
// Whatever w learns can surface in the Feishu conversation it answers, so that
// has to be the one sc is about. Anyone else's call passes.
func (sp *Super) ownerMayDispatch(sc extCallerScope, w *Worker) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.ownerMayDispatchLocked(sc, w)
}

func (sp *Super) ownerMayDispatchLocked(sc extCallerScope, w *Worker) bool {
	if sc.OwnerRequest == "" || w == nil { // the caller reports a missing worker
		return true
	}
	if w.Restricted || w.Conv != "" || w.DraftTrigger != "" || isExternalOrDraftThread(w.Thread) {
		return false
	}
	for id, th := range sp.st.Threads {
		if strings.HasPrefix(id, extThreadPrefix) && slices.Contains(th.Subscribers, w.Name) {
			return false
		}
	}
	if w.LarkRequestTrigger == "" {
		return true
	}
	t := sp.callerTriggerLocked(w.LarkRequestTrigger)
	return sp.ownerLarkRequestLocked(t) && t.Thread == sc.OwnerThread
}
