package duomu

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// kbRoutes registers the knowledge-base experiment endpoints. The settings
// endpoint deliberately stays outside kbOnly, otherwise the experiment could
// never be switched back on; every resource endpoint is gated.
func (s *Server) kbRoutes(mux *http.ServeMux) {
	mux.Handle("POST /api/super/kb/settings", s.auth(http.HandlerFunc(s.saveKBSettings)))
	mux.Handle("GET /api/super/kb/settings", s.auth(http.HandlerFunc(s.getKBSettings)))
	mux.Handle("POST /api/super/kb/model", s.auth(http.HandlerFunc(s.saveKBModel)))
	mux.Handle("POST /api/super/kb/model/retry", s.auth(http.HandlerFunc(s.retryKBGeneration)))
	mux.Handle("GET /api/super/kb/rules", s.auth(http.HandlerFunc(s.getKBRules)))
	mux.Handle("POST /api/super/kb/rules", s.auth(http.HandlerFunc(s.putKBRules)))
	// Retry must stay outside kbOnly: it is the recovery path from the error
	// state, where kbOn() is false and every resource endpoint answers 409.
	mux.Handle("POST /api/super/kb/retry", s.auth(http.HandlerFunc(s.retryKB)))

	if s.kbPlacement != nil {
		mux.Handle("POST /api/super/kb/machine", s.auth(http.HandlerFunc(s.moveKBMachine)))
	}
	s.kbResourceRoutes(mux)
}

func (s *Server) kbResourceRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.kbResourceRoute(h, false)) }
	api("GET /api/kb/overview", s.kbOverview)
	api("GET /api/kb/entries", s.kbEntries)
	api("GET /api/kb/entries/{id}", s.kbEntryDetail)
	s.kbBrowserRoutes(mux)
	s.kbAgentRoutes(mux)
	s.kbCorrectRoutes(mux)
}

func (s *Server) kbResourceEngine() *kbEngine {
	if s.kbOwnerEngine != nil {
		return s.kbOwnerEngine
	}
	return s.sup.kb
}

func (s *Server) kbResourceRoute(h http.HandlerFunc, agent bool) http.Handler {
	local := s.kbOnly(h)
	if s.kbOwnerEngine != nil {
		return local
	}
	return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.kbResourceHop != nil {
			s.kbResourceHop(w, r, local, agent)
			return
		}
		local(w, r)
	}))
}

const kbOffText = "知识库未开启：在「自动化 → 设置 → 实验性功能」里打开它"

// kbQueryLimit parses an optional bound and clamps it into the supported
// range, so a client can never ask the server to materialize an unbounded
// result set.
func kbQueryLimit(r *http.Request, fallback int) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return fallback
	}
	if n > kbSearchDefaultLimit {
		return kbSearchDefaultLimit
	}
	return n
}

// kbOnly answers 409 while the experiment is off or still starting, so no
// archive content is ever reachable through a closed switch.
func (s *Server) kbOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if engine := s.kbResourceEngine(); engine == nil || !engine.isOn() {
			writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
			return
		}
		h(w, r)
	}
}

func (s *Server) getKBSettings(w http.ResponseWriter, r *http.Request) {
	kb := s.sup.kb
	if kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return
	}
	settings := kb.currentSettings()
	_, status, lastErr, rev := s.sup.kbStateView()
	out := map[string]any{"settings": settings, "status": status, "status_error": lastErr, "rev": rev}
	var placementGeneration *kbGenerationStatus
	if p := s.kbPlacement; p != nil {
		placement := p.uiStatus()
		settings.Machine = placement.Machine
		out["settings"], out["placement"] = settings, placement
		observed := p.view.Load().Owner.Generation
		if observed.State == "" {
			observed.State = "paused"
		}
		placementGeneration = &observed
	}
	if master, device := s.identity(r); master || device != nil && device.Kind == "browser" {
		if placementGeneration != nil {
			out["generation"] = *placementGeneration
		} else {
			generation, err := kb.generationStatus(settings, status)
			if err != nil {
				fail(w, err)
				return
			}
			out["generation"] = generation
		}
		if s.herdr != nil {
			out["machines"] = s.extMachineViews()
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) saveKBSettings(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var in kbSettingsUpdate
	if !decode(w, r, &in) {
		return
	}
	sp := s.sup
	if sp.kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return
	}
	next, turningOn, turningOff, err := sp.kb.saveSettingsUpdate(in)
	if errors.Is(err, errKBSettingsConflict) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "知识库设置已更新，请重试", "kb_settings": next})
		return
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	if s.kbPlacement != nil {
		s.kbPlacement.syncConfiguration(r.Context())
	}
	if turningOn || turningOff {
		if s.kbPlacement == nil {
			sp.kb.applyEnabled()
		}
		sp.refreshKBRouterFiles()
	}

	s.getKBSettings(w, r)
}

// retryKB starts a fresh bring-up after the previous one failed. It is
// available to the human leader regardless of the current kbOn gate.
func (s *Server) retryKB(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	sp := s.sup
	if sp.kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return
	}
	if s.kbPlacement != nil {
		if err := s.kbPlacement.retryCurrent(r.Context()); err != nil {
			kbRuntimeError(w, err)
			return
		}
		s.getKBSettings(w, r)
		return
	}
	if err := sp.kb.retry(); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.sup.refreshKBRouterFiles()
	s.getKBSettings(w, r)
}

func (sp *Super) refreshKBRouterFiles() {
	if err := sp.writeRouterFiles(); err != nil {
		log.Printf("knowledge-base: refresh router manuals: %v", err)
	}
}

func (s *Server) getKBRules(w http.ResponseWriter, _ *http.Request) {
	rules := s.sup.kb.currentRules()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"kb_rules": rules})
}

func (s *Server) putKBRules(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var body struct {
		Version int64   `json:"version"`
		Rules   kbRules `json:"kb_rules"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := validateKBRules(body.Rules); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	sp := s.sup
	if sp.kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return
	}
	next, err := sp.kb.saveRules(body.Rules)
	if errors.Is(err, errKBRulesConflict) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "知识库规则已更新，请重试", "kb_rules": next})
		return
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	if s.kbPlacement != nil {
		s.kbPlacement.syncConfiguration(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"kb_rules": next})
}

// kbOverview is the quiet header-line data: counts and last run status.
// Every number comes from an aggregate SQL query, not the bounded list
// window, so fading objects and per-kind totals are counted regardless of page size.
func (s *Server) kbOverview(w http.ResponseWriter, _ *http.Request) {
	store := &kbObjectStore{db: s.kbResourceEngine().db}
	counts, err := store.statusCounts()
	if err != nil {
		fail(w, err)
		return
	}
	visible := []string{kbObjectActive, kbObjectFading}
	kindCounts, err := store.kindVisibleCounts(visible)
	if err != nil {
		fail(w, err)
		return
	}
	status, lastErr, rev, _ := s.kbResourceEngine().snapshot()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"status": status, "status_error": lastErr, "rev": rev,
		"projects": kindCounts[kbKindProject], "topics": kindCounts[kbKindTopic],
		"counts": kindCounts, "fading": counts[kbObjectFading], "last_run_at": nil,
	})
}

// kbEntries is the browser archive list with optional kind/query filters and
// pagination. It serves active and fading objects, never trashed ones.
func (s *Server) kbEntries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var kinds []string
	if k := strings.TrimSpace(q.Get("kind")); k != "" && k != "all" {
		kinds = []string{k}
	}
	limit := kbSearchDefaultLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = min(n, kbEntriesMaxLimit)
		}
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}
	store := &kbObjectStore{db: s.kbResourceEngine().db}
	entries, total, hasMore, err := store.listVisiblePage(kinds, q.Get("q"), offset, limit)
	if err != nil {
		fail(w, err)
		return
	}
	kindCounts, err := store.kindVisibleCounts([]string{kbObjectActive, kbObjectFading})
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":  entries,
		"total":    total,
		"offset":   offset,
		"limit":    limit,
		"has_more": hasMore,
		"counts":   kindCounts,
	})
}

func (s *Server) kbEntryDetail(w http.ResponseWriter, r *http.Request) {
	db := s.kbResourceEngine().db
	store := &kbObjectStore{db: db}
	view, meta, item, err := store.getEntryView(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	prov, err := s.kbSourceViewsContext(r.Context(), &view.kbObject)
	if err != nil {
		fail(w, err)
		return
	}
	// When inbox conversation metadata is absent locally, fill in the human
	// chat title from kb_objects or kb_items so provenance rows stay readable.
	for i := range prov {
		if prov[i].Conv != nil || !strings.HasPrefix(prov[i].Source, "ext:") {
			continue
		}
		ext := strings.TrimPrefix(prov[i].Source, "ext:")
		var name string
		if prov[i].Ref != "" {
			chatObjID := kbObjectIDFor(kbEvent{Source: prov[i].Source, Ref: prov[i].Ref})
			_ = db.QueryRow(`SELECT title FROM kb_objects WHERE object_id=? AND status<>'trashed'`, chatObjID).Scan(&name)
		}
		if name == "" && item != nil && item.WhereName != "" {
			name = item.WhereName
		}
		if name != "" && name != prov[i].Ref {
			prov[i].Conv = &kbSourceConv{ID: prov[i].Ref, Ext: ext, Name: name}
		}
	}
	links, err := (&kbCorrect{db: db}).detailedLinks(view.ID)
	if err != nil {
		fail(w, err)
		return
	}
	notes := ""
	if view.Status != kbObjectTrashed {
		notes, err = s.kbResourceEngine().store.readNote(view.ID)
		if err != nil {
			fail(w, err)
			return
		}
	}
	resp := map[string]any{
		"entry":      view,
		"meta":       kbEntityMetaToView(meta),
		"provenance": prov,
		"links":      links,
		"notes":      notes,
	}
	if item != nil {
		resp["item"] = item
	}
	if view.Kind == kbKindTopic {
		if topic, err := s.kbMapTopic(view.ID); err == nil && topic != nil {
			resp["topic"] = topic
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}
