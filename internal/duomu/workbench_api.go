package duomu

import (
	"log"
	"net/http"
	"slices"
	"time"
)

func (s *Server) wbRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(s.wbOnly(h))) }
	api("GET /api/wb", s.wbGet)
	api("GET /api/wb/home-summaries", s.wbHomeSummaries)
	api("GET /api/wb/cards", s.wbCards)
	api("GET /api/wb/agenda", s.wbAgenda)
	api("GET /api/wb/worker-progress", s.wbWorkerProgress)
	api("GET /api/wb/day-summary", s.wbDaySummary)
	api("POST /api/wb/day-summary/refresh", s.wbDaySummaryRefresh)
	api("POST /api/wb/day-summary/dismiss", s.wbDaySummaryDismiss)
	api("GET /api/wb/day-summary/model", s.wbDaySummaryModel)
	api("POST /api/wb/day-summary/model", s.wbDaySummarySetModel)
	api("POST /api/wb/snooze", s.wbSnooze)
	api("POST /api/wb", s.wbSave)
	render := s.auth(s.wbOnly(s.wbRender))
	readAsk := s.wbAskRoute(s.wbAskGet)
	// A module ID of "asks" is valid, so preserve its existing render URL.
	mux.HandleFunc("GET /api/wb/{id}/{part}", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.PathValue("part") == "render":
			render.ServeHTTP(w, r)
		case r.PathValue("id") == "asks":
			r.SetPathValue("id", r.PathValue("part"))
			readAsk.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	mux.Handle("POST /api/wb/asks", s.wbAskRoute(s.wbAskPost))
	api("POST /api/wb/{id}/prepare", s.wbPrepare)
	api("POST /api/wb/{id}/execute", s.wbExecute)
	api("POST /api/wb/token", s.wbToken)
	api("POST /api/wb/probe", s.wbProbeURL)
	api("POST /api/wb/enter", s.wbEnter)
	api("POST /api/wb/logout", s.wbLogout)
	// What agents call lives under /api/super/, where the computers' tokens
	// reach too: Duomu and its workers run on any of them.
	api("GET /api/super/wb/ls", s.wbList)
	api("GET /api/super/wb/read/{id}", s.wbReadModule)
}

// workbenchOn: the 工作台 is turned on in 接入.
func (s *Server) workbenchOn() bool { return s.currentExt().featureOn(featureWorkbench) }

// wbOnly answers 409 while the workbench is off: its data stays, unread.
func (s *Server) wbOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.workbenchOn() {
			writeJSON(w, 409, map[string]any{"error": wbOffText})
			return
		}
		h(w, r)
	}
}

const wbOffText = "工作台没打开：在「接入」里打开它"

// workbenchToggled: the page shows or hides its entry, and ROUTER.md gains
// or drops its lines on `duomu wb`.
func (s *Server) workbenchToggled() {
	sp := s.currentSuper()
	if sp.wb != nil && !s.workbenchOn() {
		sp.wb.mu.Lock()
		clear(sp.wb.tickets)
		sp.wb.mu.Unlock()
	}
	sp.mu.Lock()
	sp.changed()
	sp.mu.Unlock()
	go func() {
		if err := sp.writeRouterFiles(); err != nil {
			log.Printf("router files: %v", err)
		}
	}()
}

type wbWorkerProgress struct {
	CreatedAt  time.Time `json:"created_at"`
	Task       string    `json:"task,omitempty"`
	LastReport string    `json:"last_report,omitempty"`
	ReportAt   time.Time `json:"report_at,omitzero"`
}

// wbWorkerProgress supplies persisted progress to the running cards on Today.
func (s *Server) wbWorkerProgress(w http.ResponseWriter, _ *http.Request) {
	const titleBytes, reportBytes = 240, 420
	sp := s.currentSuper()
	workers := map[string]wbWorkerProgress{}
	sp.mu.Lock()
	if sp.st != nil {
		for name, worker := range sp.st.Workers {
			if worker.Ended {
				continue
			}
			workers[name] = wbWorkerProgress{
				CreatedAt:  worker.CreatedAt,
				Task:       clip(firstLine(worker.Task), titleBytes),
				LastReport: clip(worker.LastReport, reportBytes),
				ReportAt:   worker.ReportAt,
			}
		}
	}
	sp.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"workers": workers})
}

// wbModuleView is a module as the page sees it: no token, only whether one is set.
type wbModuleView struct {
	WBModule
	ExtView       *wbExtensionView `json:"ext_view,omitempty"`
	OpenWebID     string           `json:"open_web_id,omitempty"`    // companion module, only exposed to the browser layout
	OpenWebFirst  bool             `json:"open_web_first,omitempty"` // it has a web address: only OpenWebID is its page, and the shared name opens it
	TitleOverride string           `json:"title_override,omitempty"`
	HasToken      bool             `json:"has_token,omitempty"`
	Cookies       int              `json:"cookies,omitempty"` // hub_login: cookies of the site's login kept on the hub
	SnapAt        time.Time        `json:"snap_at,omitzero"`
	SnapErr       string           `json:"snap_err,omitempty"`
}

// views is the layout as the page and `duomu wb ls` see it.
func (wb *workbench) views() ([]WBGroup, []wbModuleView, error) {
	wb.mu.Lock()
	secrets, err := wb.secrets()
	groups := append([]WBGroup{}, wb.cfg.Groups...)
	mods := make([]wbModuleView, 0, len(wb.cfg.Modules))
	for _, m := range wb.cfg.Modules {
		mods = append(mods, wbModuleView{WBModule: m, HasToken: wb.tokenForLocked(secrets, m) != "", SnapErr: wb.checked[m.ID].err})
	}
	wb.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	for i := range mods {
		if mods[i].Kind == wbKindExtension {
			t := wb.ext.wbTarget(mods[i].Extension)
			mods[i].TitleOverride = mods[i].Title
			mods[i].WBModule = t.display(mods[i].WBModule)
			mods[i].ExtView = &t.wbExtensionView
		}
		if mods[i].HubLogin {
			mods[i].Cookies = wb.jarCount(mods[i].ID)
		}
		if mods[i].Share == wbShareKeep {
			_, mods[i].SnapAt = wb.latestSnap(mods[i].ID)
		}
	}
	return groups, mods, nil
}

func (s *Server) wbGet(w http.ResponseWriter, r *http.Request) {
	gen := s.currentGen()
	sup, ext := gen.sup, gen.ext
	groups, mods, err := sup.wb.views()
	if err != nil {
		fail(w, err)
		return
	}
	s.wbAskBrowser(w, r, true)
	setWBHomeAssistantWeb(mods, ext.setting(wbHomeAssistantExtension).Config)
	// proxy: the hub can keep logins (it has a wb domain).
	writeJSON(w, 200, map[string]any{"groups": groups, "modules": mods, "proxy": s.wbDomain != "", "extensions": ext.wbAvailable()})
}

// wbLogout forgets the login the hub keeps for a module.
func (s *Server) wbLogout(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	if _, ok := curSup.wb.module(body.ID); !ok {
		writeJSON(w, 404, map[string]any{"error": "没有这个模块"})
		return
	}
	if err := curSup.wb.clearJar(body.ID); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) wbSave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		wbConfig
		Purge []string `json:"purge"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.currentSuper().wb.save(body.wbConfig, body.Purge); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	s.wbGet(w, r)
}

func (s *Server) wbToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.currentSuper().wb.setToken(body.ID, body.Token); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// wbProbeURL tells the add form whether a page can be embedded here. The
// frame's parent is the page that asks: its Origin.
func (s *Server) wbProbeURL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !httpURL(body.URL) {
		writeJSON(w, 400, map[string]any{"error": "网址要以 http:// 或 https:// 开头"})
		return
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = "https://" + r.Host
	}
	p, err := probeEmbed(r.Context(), s.currentSuper().wb.client, body.URL, origin)
	if err != nil {
		writeJSON(w, 200, wbProbe{Embed: wbEmbedTab, Reason: "打不开：" + err.Error()})
		return
	}
	writeJSON(w, 200, p)
}

// wbList is `duomu wb ls`: the modules shared with agents.
func (s *Server) wbList(w http.ResponseWriter, r *http.Request) {
	_, external, err := s.wbCaller(r, r.URL.Query().Get("pane"))
	if err != nil {
		writeJSON(w, 403, map[string]any{"error": err.Error()})
		return
	}
	type row struct {
		ID        string    `json:"id"`
		Title     string    `json:"title"`
		Share     string    `json:"share"`
		Sensitive bool      `json:"sensitive,omitempty"`
		SnapAt    time.Time `json:"snap_at,omitzero"`
	}
	_, mods, err := s.currentSuper().wb.views()
	if err != nil {
		fail(w, err)
		return
	}
	out := []row{}
	for _, m := range mods {
		if wbAllowed(m.WBModule, false, external) == nil &&
			(m.ExtView == nil || (m.ExtView.State == "ready" && slices.Contains(m.ExtView.Capabilities, wbCapRead))) {
			out = append(out, row{ID: m.ID, Title: m.Title, Share: m.Share, Sensitive: m.Sensitive, SnapAt: m.SnapAt})
		}
	}
	writeJSON(w, 200, map[string]any{"modules": out})
}

// wbReadModule is `duomu wb read ID` for agents, and the page's 「发给
// Duomu」 (human=1): the human may send any module that has a feed.
func (s *Server) wbReadModule(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	who, external, err := s.wbCaller(r, q.Get("pane"))
	if err != nil {
		writeJSON(w, 403, map[string]any{"error": err.Error()})
		return
	}
	gen := s.currentGen()
	sup, ext := gen.sup, gen.ext
	m, ok := sup.wb.module(r.PathValue("id"))
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "没有这个模块：" + r.PathValue("id") + "（duomu wb ls 看有哪些）"})
		return
	}
	human := who == wbHuman && q.Get("human") == "1"
	var target wbExtensionTarget
	if m.Kind == wbKindExtension {
		target = ext.wbTarget(m.Extension)
		m = target.display(m)
	}
	if err := wbAllowed(m, human, external); err != nil {
		writeJSON(w, 403, map[string]any{"error": err.Error()})
		return
	}
	var result wbReadResult
	if m.Kind == wbKindExtension {
		purpose := "agent"
		if human {
			purpose = "human"
		}
		result, err = target.read(r.Context(), m, purpose)
	} else {
		result, err = sup.wb.read(r.Context(), m)
	}
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	response := map[string]any{"id": m.ID, "title": m.Title, "text": result.head + result.body}
	if human {
		response["summary"] = result.body
		response["read_at"] = result.readAt
		if !result.dataAt.IsZero() {
			response["data_at"] = result.dataAt
		}
	}
	writeJSON(w, 200, response)
}
