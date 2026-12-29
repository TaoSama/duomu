package duomu

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// kbAgentRoutes are the endpoints agents reach through /api/super. Reads are
// allowed for internal and external callers, but external callers are forced
// onto the sanitized public index; writes (note) are refused for them.
func (s *Server) kbAgentRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/super/kb/search", s.kbResourceRoute(s.kbAgentSearch, true))
	mux.Handle("GET /api/super/kb/list", s.kbResourceRoute(s.kbAgentList, true))
	mux.Handle("GET /api/super/kb/show/{id}", s.kbResourceRoute(s.kbAgentShow, true))
	mux.Handle("GET /api/super/kb/history/status", s.kbResourceRoute(s.kbHistoryStatus, true))
	mux.Handle("POST /api/super/kb/note", s.kbResourceRoute(s.kbAgentNote, true))
	mux.Handle("POST /api/super/kb/history/plan", s.kbResourceRoute(s.kbHistoryPlan, true))
	mux.Handle("POST /api/super/kb/history/resume", s.kbResourceRoute(s.kbHistoryResume, true))
	mux.Handle("POST /api/super/kb/history/stop", s.kbResourceRoute(s.kbHistoryStop, true))
}

// kbCallerExternal classifies the caller's isolation boundary. A machine
// token that presents no pane, or a pane that is not registered to any live
// router/worker, fails closed as external: an unrecognized pane must never be
// trusted as internal, matching the historical-search guard in super_search.
func (s *Server) kbCallerExternal(r *http.Request) bool {
	if s.kbOwnerEngine != nil {
		return !kbResourceCallerFromRequest(r).internal
	}
	pane := strings.TrimSpace(r.URL.Query().Get("pane"))
	if pane == "" {
		pane = strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader))
	}
	who, external, _ := s.classifyPaneCaller(r, pane, false)
	if who == "" {
		return true
	}
	return external
}

func (s *Server) kbAgentSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	limit := kbSearchDefaultLimit
	external := s.kbCallerExternal(r)
	hits, err := s.kbResourceEngine().kbSearch(r.Context(), q, r.URL.Query().Get("kind"), limit, external)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"query": q, "results": hits, "external": external})
}

func (s *Server) kbAgentList(w http.ResponseWriter, r *http.Request) {
	external := s.kbCallerExternal(r)
	store := &kbObjectStore{db: s.kbResourceEngine().db}
	var kinds []string
	if k := strings.TrimSpace(r.URL.Query().Get("kind")); k != "" {
		kinds = []string{k}
	}
	limit := kbQueryLimit(r, kbSearchDefaultLimit)
	w.Header().Set("Cache-Control", "no-store")
	if external {
		entries, err := store.listPublic(kinds, limit)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "external": true})
		return
	}
	objs, err := store.list(kinds, limit)
	if err != nil {
		fail(w, err)
		return
	}
	if objs == nil {
		objs = []kbObject{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": objs, "external": false})
}

func (s *Server) kbAgentShow(w http.ResponseWriter, r *http.Request) {
	kb := s.kbResourceEngine()
	store := &kbObjectStore{db: kb.db}
	obj, err := store.get(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.kbCallerExternal(r) {
		if obj.forcedPrivate() {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前会话无权读取该私密档案"})
			return
		}
		entry, err := store.getPublic(obj.ID)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entry": entry, "provenance": nil, "external": true})
		return
	}

	meta, err := loadKBEntityMeta(kb.db, obj.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if obj.Kind == kbKindTopic && !meta.isLocked("note") {
		if stale, _, _, _, sErr := kbTopicDerivedStale(kb.db, obj, kb.clock().Unix()); sErr == nil && stale {
			meta.Note = ""
		}
	}
	prov, err := store.provenance(obj.ID)
	if err != nil {
		fail(w, err)
		return
	}
	links, err := (&kbCorrect{db: kb.db}).detailedLinks(obj.ID)
	if err != nil {
		fail(w, err)
		return
	}
	summary, notes := "", ""
	if obj.readable() {
		summary, err = s.kbReadSummary(obj)
		if err != nil {
			fail(w, err)
			return
		}
		notes, err = kb.store.readNote(obj.ID)
		if err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entry": obj, "meta": kbEntityMetaToView(meta), "provenance": prov,
		"summary": summary, "notes": notes, "links": links, "external": false,
	})
}

// kbAgentNote appends a human/agent note. External panes can never write.
func (s *Server) kbAgentNote(w http.ResponseWriter, r *http.Request) {
	if s.kbCallerExternal(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "外部会话只读，不能写入知识库"})
		return
	}
	var body struct {
		ObjectID string `json:"object_id"`
		Text     string `json:"text"`
		Writer   string `json:"writer"`
	}
	if !decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.ObjectID) == "" || strings.TrimSpace(body.Text) == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "object_id 和 text 不能为空"})
		return
	}
	writer := body.Writer
	if writer != kbWriterUser && writer != kbWriterExtension {
		writer = kbWriterExtension
	}
	kb := s.kbResourceEngine()
	if err := kb.appendNote(body.ObjectID, "- ["+writer+"] "+strings.TrimSpace(body.Text)+"\n"); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
		} else {
			fail(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": kbNotePath(body.ObjectID)})
}

func (s *Server) kbHistoryStatus(w http.ResponseWriter, r *http.Request) {
	state, err := loadKBHistory(s.kbResourceEngine().db)
	if err != nil {
		fail(w, err)
		return
	}
	// External callers see state but never the detailed per-source plan.
	if s.kbCallerExternal(r) {
		writeJSON(w, http.StatusOK, map[string]any{"status": state.Status, "approval_only": kbHistoryApprovalOnly})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": state.Status, "approval_only": kbHistoryApprovalOnly, "plans": state.Plans})
}

func (s *Server) kbHistoryPlan(w http.ResponseWriter, r *http.Request) {
	if !s.kbHumanAction(w, r) {
		return
	}
	var body struct {
		Plans []kbHistoryPlan `json:"plans"`
	}
	if !decode(w, r, &body) {
		return
	}
	state, err := s.kbResourceEngine().kbPlanBackfill(body.Plans)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": state.Status, "plans": state.Plans})
}

func (s *Server) kbHistoryResume(w http.ResponseWriter, r *http.Request) {
	if !s.kbHumanAction(w, r) {
		return
	}
	var body struct {
		Requests map[string]kbHistoryPlan `json:"requests"`
	}
	if !decode(w, r, &body) {
		return
	}
	state, err := s.kbResourceEngine().kbResumeBackfill(body.Requests)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": state.Status})
}

func (s *Server) kbHistoryStop(w http.ResponseWriter, r *http.Request) {
	if !s.kbHumanAction(w, r) {
		return
	}
	state, err := s.kbResourceEngine().kbStopBackfill()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": state.Status})
}
