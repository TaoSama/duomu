package duomu

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// kbRoutes registers the knowledge base endpoints. The settings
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
	mux.Handle("POST /api/super/kb/outbox/reingest", s.auth(http.HandlerFunc(s.reingestKBFailed)))

	if s.kbPlacement != nil {
		mux.Handle("POST /api/super/kb/recovery", s.auth(http.HandlerFunc(s.recoverKBPlacement)))
		mux.Handle("POST /api/super/kb/machine", s.auth(http.HandlerFunc(s.moveKBMachine)))
	}
	s.kbGroupRoutes(mux)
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
	return s.currentSuper().kb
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

const kbOffText = "知识库未开启：在「自动化 → 接入 → 知识库」里打开它"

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

// kbOnly answers 409 while the extension is off or still starting, so no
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
	curSup := s.currentSuper()
	kb := curSup.kb
	if kb == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库尚未就绪"})
		return
	}
	settings := kb.currentSettings()
	out := map[string]any{}
	var owner *kbOwnerView
	var status, lastErr string
	var rev uint64
	if p := s.kbPlacement; p != nil {
		view := p.view.Load()
		placement := p.statusFor(view)
		settings.Machine = placement.Machine
		out["placement"] = placement
		status, lastErr, rev = view.Status, view.Owner.Error, view.Rev
		owner = &view.Owner
	} else {
		_, status, lastErr, rev = curSup.kbStateView()
	}
	out["settings"], out["status"], out["status_error"], out["rev"] = settings, status, lastErr, rev
	if master, device := s.identity(r); master || device != nil && device.Kind == "browser" {
		if owner != nil {
			// No owner observation is not evidence of an empty queue.
			out["ingestion"] = nil
			if owner.Ingestion.Known {
				out["ingestion"] = owner.Ingestion
			}
			switch {
			case !settings.Enabled:
				out["generation"] = kbGenerationStatus{State: "paused"}
			case status != kbStatusOn || owner.Generation.State == "":
				out["generation"] = map[string]string{"state": "unknown"}
			default:
				out["generation"] = owner.Generation
			}
		} else {
			generation, err := kb.generationStatus(r.Context(), settings, status)
			if err != nil {
				fail(w, err)
				return
			}
			out["generation"] = generation
			out["ingestion"] = nil
			// The local catalog is initialized lazily on first enable.
			if status == kbStatusOn {
				ingestion, err := kb.ingestionStatus(r.Context())
				if err != nil {
					fail(w, err)
					return
				}
				out["ingestion"] = ingestion
			}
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
	if !s.updateKBSettings(w, r, in.Enabled, &in) {
		return
	}

	s.getKBSettings(w, r)
}

// retryKB starts a fresh bring-up after the previous one failed. It is
// available to the human leader regardless of the current kbOn gate.
func (s *Server) retryKB(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	if !s.humanLeaderAction(w, r) {
		return
	}
	sp := curSup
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
	curSup.refreshKBRouterFiles()
	s.getKBSettings(w, r)
}

func (sp *Super) refreshKBRouterFiles() {
	if err := sp.writeRouterFiles(); err != nil {
		log.Printf("knowledge-base: refresh router manuals: %v", err)
	}
}

func (s *Server) getKBRules(w http.ResponseWriter, _ *http.Request) {
	rules := s.currentSuper().kb.currentRules()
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
	sp := s.currentSuper()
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
	if _, warning := s.kbResourceEngine().generationWarning(); status == kbStatusOn && warning != "" {
		lastErr = warning
	}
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
	targets := make([]kbPortraitTarget, len(entries))
	for i, entry := range entries {
		targets[i] = kbPortraitTarget{entry.ID, entry.Kind}
	}
	kindCounts, err := store.kindVisibleCounts([]string{kbObjectActive, kbObjectFading})
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":   entries,
		"portraits": s.kbPortraits(r.Context(), targets),
		"total":     total,
		"offset":    offset,
		"limit":     limit,
		"has_more":  hasMore,
		"counts":    kindCounts,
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
	links, linksErr := (&kbCorrect{db: db}).detailedLinks(view.ID)
	if linksErr != nil {
		// An unavailable relationship graph must not expose unverified links.
		links = []kbLinkView{}
	}
	notes, err := s.kbResourceEngine().store.readNote(view.ID)
	if err != nil {
		fail(w, err)
		return
	}
	// The browser's removed-links drawer needs handles for reallow.
	if !s.kbCanManageLinks(r) {
		links = kbActiveLinks(links)
	}
	targets := []kbPortraitTarget{{view.ID, view.Kind}}
	for _, link := range links {
		if link.State == kbLinkExcluded {
			continue
		}
		targets = append(targets, kbPortraitTarget{link.TargetID, link.Kind})
	}
	portraits, portraitsErr := s.loadKBPortraits(r.Context(), targets)
	resp := map[string]any{
		"entry":      view,
		"meta":       kbEntityMetaToView(meta),
		"provenance": prov,
		"portraits":  portraits,
		"links":      links,
		"notes":      notes,
	}
	markPartial := func(part string, err error) {
		if err != nil {
			resp["partial"] = true
			logKBPresentationError(part, err)
		}
	}
	markPartial("links", linksErr)
	markPartial("portraits", portraitsErr)
	if item != nil {
		resp["item"] = item
		source, err := s.kbDocumentReader(r.Context(), &view.kbObject, item, prov, links)
		markPartial("document reader source", err)
		if source != nil {
			resp["document_source"] = source
		}
	}
	if view.Kind == kbKindTopic {
		topic, err := s.kbMapTopic(view.ID)
		markPartial("topic", err)
		if topic != nil {
			resp["topic"] = topic
			var checked map[string]bool
			if portraitsErr == nil {
				checked = make(map[string]bool, len(targets))
				for _, target := range targets {
					checked[target.id] = true
				}
			}
			markPartial("topic portraits", s.decorateKBMapSourcesWith(r.Context(), []kbMapTopic{*topic}, portraits, checked))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) kbCanManageLinks(r *http.Request) bool {
	if s.kbOwnerEngine != nil {
		return kbResourceCallerFromRequest(r).human
	}
	master, device := s.identity(r)
	return master || device != nil && device.Kind == "browser"
}

func kbActiveLinks(links []kbLinkView) []kbLinkView {
	return slices.DeleteFunc(links, func(l kbLinkView) bool { return l.State == kbLinkExcluded })
}
