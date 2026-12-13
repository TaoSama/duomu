package collie

import (
	"context"
	"net/http"
)

type kbResourceCaller struct {
	human    bool
	internal bool
}

type kbResourceCallerKey struct{}

func kbResourceCallerFromRequest(r *http.Request) kbResourceCaller {
	caller, _ := r.Context().Value(kbResourceCallerKey{}).(kbResourceCaller)
	return caller
}

func withKBResourceCaller(r *http.Request, caller kbResourceCaller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), kbResourceCallerKey{}, caller))
}

func (s *Server) kbHumanAction(w http.ResponseWriter, r *http.Request) bool {
	if s.kbOwnerEngine == nil {
		return s.humanLeaderAction(w, r)
	}
	if kbResourceCallerFromRequest(r).human {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "请在 Collie 页面操作"})
	return false
}
