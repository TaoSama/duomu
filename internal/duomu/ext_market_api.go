package duomu

import (
	"context"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// marketView is a marketplace with what is installed from it.
type marketView struct {
	ExtMarket
	HasToken   bool              `json:"has_token"`
	Installed  map[string]string `json:"installed"` // id → installed version
	Upgradable map[string]bool   `json:"upgradable"`
}

func (s *Server) marketViews(ms []ExtMarket) []marketView {
	toks, err := s.ext.marketTokens()
	if err != nil {
		log.Printf("ext: %v", err)
	}
	out := []marketView{}
	for _, m := range ms {
		v := marketView{ExtMarket: m, HasToken: toks[m.Repo] != "", Installed: map[string]string{}, Upgradable: map[string]bool{}}
		for _, e := range m.Index {
			if x := s.ext.manifest(e.ID); x != nil && x.Market != nil && sameMarketRepo(x.Market.Repo, m.Repo) {
				v.Installed[e.ID] = x.Version
				if versionLess(x.Version, e.Version) {
					v.Upgradable[e.ID] = true
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (s *Server) marketPayload(ms []ExtMarket) map[string]any {
	fetchMachines := []Machine{}
	if s.herdr != nil {
		for _, m := range s.herdr.Machines() {
			if m.Online && m.marketGit != nil {
				fetchMachines = append(fetchMachines, m)
			}
		}
	}
	return map[string]any{
		"fetch_machines": fetchMachines,
		"markets":        s.marketViews(ms),
		"auto_update":    s.ext.autoUpdateSettings(),
		"active_jobs":    s.ext.activeUpdateJobs(),
		"recent_updates": s.ext.recentUpdateRecords(),
	}
}

func (s *Server) currentMarketPayload() map[string]any {
	return s.marketPayload(s.ext.markets())
}

func (s *Server) extMarkets(w http.ResponseWriter, r *http.Request) {
	ms, err := s.ext.readMarkets()
	fresh := r.URL.Query().Has("fresh")
	if err == nil && fresh {
		ms, err = s.ext.checkMarkets(r.Context())
	} else if err == nil && defaultMarketNeedsIndex(ms) {
		ms, err = s.ext.refreshMarkets(r.Context(), true)
	} else if err == nil && marketsStale(ms, time.Now()) {
		s.ext.refreshMarketsBackground()
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.marketPayload(ms))
}

func (s *Server) extCheckMarkets(w http.ResponseWriter, r *http.Request) {
	ms, err := s.ext.checkMarkets(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.marketPayload(ms))
}

func (s *Server) extAddMarket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo         string `json:"repo"`
		Ref          string `json:"ref"`
		Token        string `json:"token"` // kept on the hub only, never sent back
		FetchMachine string `json:"fetch_machine"`
	}
	if !decode(w, r, &body) {
		return
	}
	if _, err := s.ext.addMarket(r.Context(), strings.TrimSpace(body.Repo), strings.TrimSpace(body.Ref), strings.TrimSpace(body.Token), strings.TrimSpace(body.FetchMachine)); err != nil {
		payload := s.currentMarketPayload()
		payload["error"] = err.Error()
		writeJSON(w, 400, payload)
		return
	}
	writeJSON(w, 200, s.currentMarketPayload())
}

func (s *Server) extRemoveMarket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo string `json:"repo"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.ext.removeMarket(body.Repo); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.currentMarketPayload())
}

func (s *Server) extMarketState(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo     string `json:"repo"`
		Disabled *bool  `json:"disabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Disabled == nil {
		writeJSON(w, 400, map[string]any{"error": "请选择启用或停用"})
		return
	}
	if err := s.ext.setMarketDisabled(r.Context(), body.Repo, *body.Disabled); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.currentMarketPayload())
}

// manualUpdateContext keeps a manual install/update alive after the HTTP
// request that started it ends: a page refresh or a reverse-proxy timeout must
// not cancel a minutes-long health check and trigger a rollback. It still
// follows hub shutdown via h.ctx.
func (h *extHost) manualUpdateContext() context.Context {
	if h.ctx != nil {
		return h.ctx
	}
	return context.Background()
}

func (s *Server) extInstall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo  string `json:"repo"`
		ID    string `json:"id"`
		Retry bool   `json:"retry"`
	}
	if !decode(w, r, &body) {
		return
	}
	result, m, err := s.ext.updateExtension(s.ext.manualUpdateContext(), body.Repo, body.ID, extUpdateOptions{trigger: extUpdateTriggerManual, retry: body.Retry, refresh: true})
	payload := s.currentMarketPayload()
	payload["result"] = result
	if m != nil {
		payload["view"] = s.ext.view(m.ID)
	}
	if err != nil {
		payload["error"] = err.Error()
		if result.Status == extUpdateStatusRolledBack {
			writeJSON(w, 200, payload) // the old version is healthy again; the row shows the rollback and retry
		} else {
			writeJSON(w, 400, payload)
		}
		return
	}
	writeJSON(w, 200, payload)
}

func (s *Server) extUpdateAll(w http.ResponseWriter, r *http.Request) {
	ctx := s.ext.manualUpdateContext()
	updates := s.ext.availableUpdates()
	results := make([]ExtUpdateRecord, 0, len(updates))
	for _, update := range updates {
		result, _, err := s.ext.updateExtension(ctx, update.repo, update.id, extUpdateOptions{trigger: extUpdateTriggerManual})
		if result.ID == "" {
			result = ExtUpdateRecord{ID: update.id, Repo: update.repo, To: update.version, Trigger: extUpdateTriggerManual, Status: extUpdateStatusFailed, At: time.Now()}
		}
		if err != nil {
			if result.Status != extUpdateStatusRolledBack {
				result.Status = extUpdateStatusFailed
			}
			result.Error = err.Error()
			if result.Reason == "" {
				result.Reason = err.Error()
			}
		}
		results = append(results, result)
		if ctx.Err() != nil {
			break
		}
	}
	payload := s.currentMarketPayload()
	payload["results"] = results
	writeJSON(w, 200, payload)
}

func (s *Server) extAutoUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeJSON(w, 400, map[string]any{"error": "enabled is required"})
		return
	}
	if err := s.ext.setAutoUpdateEnabled(*body.Enabled); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.currentMarketPayload())
}

func (s *Server) extUninstall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Purge bool `json:"purge"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.ext.uninstall(r.Context(), r.PathValue("id"), body.Purge); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "webhook_cleanup": s.ext.gitHubWebhookFailures(r.PathValue("id"))})
}

// extPackageFile serves one file of a marketplace package from the hub's
// copy, only files the package lists.
func (s *Server) extPackageFile(w http.ResponseWriter, r *http.Request) {
	m := s.ext.manifest(r.PathValue("id"))
	rel := r.PathValue("path")
	if m == nil || m.Market == nil || m.Version != r.PathValue("version") || m.Market.Files[rel] == "" {
		writeJSON(w, 404, map[string]any{"error": "no such package file"})
		return
	}
	http.ServeFile(w, r, filepath.Join(marketPackagesDir(s.ext.home), m.ID, m.Version, filepath.FromSlash(rel)))
}
