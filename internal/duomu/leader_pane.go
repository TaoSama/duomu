package duomu

import "net/http"

func (s *Server) wrapLeaderInput(wrap func(http.HandlerFunc) http.Handler, next http.HandlerFunc) http.Handler {
	fallback := wrap(next)
	routed := s.routed(next)
	authed := s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curSup := s.currentSuper()
		if curSup == nil {
			routed.ServeHTTP(w, r)
			return
		}
		pane := r.PathValue("id")
		if pane == "" {
			pane = r.PathValue("target")
		}
		id, admitted := curSup.claimLeaderPaneInput(pane)
		if !admitted {
			leaderHTTPError(w, http.StatusConflict, "正在核对 Leader 会话的投递，请稍后再试")
			return
		}
		if id != "" {
			defer curSup.releaseLeaderIO(id)
		}
		routed.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.currentSuper() == nil {
			fallback.ServeHTTP(w, r)
			return
		}
		authed.ServeHTTP(w, r)
	})
}

func (sp *Super) claimLeaderPaneInput(pane string) (id string, admitted bool) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if pane == "" {
		return "", true
	}
	for id, run := range sp.leaders.runs {
		if run.Pane != pane && run.Name != pane {
			continue
		}
		if sp.leaders.busy[id] {
			return "", false
		}
		sp.leaders.busy[id] = true
		return id, true
	}
	return "", true
}

func (sp *Super) releaseLeaderIO(id string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	delete(sp.leaders.busy, id)
}
