package duomu

import (
	"net/http"
	"slices"
	"strings"
)

func (s *Server) smallModelRoutes(api func(string, http.HandlerFunc)) {
	api("GET /api/ext/small-model/providers", s.smallModelList)
	api("POST /api/ext/small-model/providers", s.smallModelUpsert)
	api("POST /api/ext/small-model/providers/{id}/delete", s.smallModelDelete)
	api("POST /api/ext/small-model/fetch-models", s.smallModelFetchModels)
	api("POST /api/ext/small-model/test", s.smallModelTest)
}

func (s *Server) smallModelRefCounts() map[string]int {
	if s.sup == nil {
		return map[string]int{}
	}
	return s.sup.smallModelProviderRefCounts()
}

func (s *Server) smallModelList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	providers := s.ext.smallModel.listProviders()
	if providers == nil {
		providers = []SmallModelProvider{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":         s.ext.setting(featureSmallModel).Enabled,
		"providers":       providers,
		"ref_counts":      s.smallModelRefCounts(),
		"machines":        s.extMachineViews(),
		"default_machine": s.ext.smallModel.defaultMachine(),
	})
}

func (s *Server) smallModelUpsert(w http.ResponseWriter, r *http.Request) {
	var body SmallModelUpsert
	if !decode(w, r, &body) {
		return
	}
	p, err := s.ext.smallModel.upsertProvider(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":   p,
		"providers":  s.ext.smallModel.listProviders(),
		"ref_counts": s.smallModelRefCounts(),
	})
}

func (s *Server) smallModelDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "provider id is required"})
		return
	}
	affected := s.smallModelRefCounts()[id]
	deleted, err := s.ext.smallModel.deleteProvider(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "找不到这个提供方"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":        true,
		"affected_rules": affected,
		"providers":      s.ext.smallModel.listProviders(),
		"ref_counts":     s.smallModelRefCounts(),
	})
}

func (s *Server) smallModelFetchModels(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SmallModelTestSpec
		Save bool `json:"save,omitempty"`
	}
	if !decode(w, r, &body) {
		return
	}
	models, err := s.ext.smallModel.fetchModels(r.Context(), body.SmallModelTestSpec)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	resp := map[string]any{"models": models}
	if body.Save && body.ProviderID != "" {
		if existing, _, ok := s.ext.smallModel.providerWithSecret(body.ProviderID); ok {
			merged := slices.Clone(existing.Models)
			for _, m := range models {
				if !slices.Contains(merged, m) {
					merged = append(merged, m)
				}
			}
			if updated, uerr := s.ext.smallModel.upsertProvider(SmallModelUpsert{
				ID:           existing.ID,
				Name:         existing.Name,
				Protocol:     existing.Protocol,
				BaseURL:      existing.BaseURL,
				ProxyURL:     existing.ProxyURL,
				Models:       merged,
				DefaultModel: existing.DefaultModel,
			}); uerr == nil {
				resp["provider"] = updated
				resp["providers"] = s.ext.smallModel.listProviders()
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) smallModelTest(w http.ResponseWriter, r *http.Request) {
	var body SmallModelTestSpec
	if !decode(w, r, &body) {
		return
	}
	res := s.ext.smallModel.testConnection(r.Context(), body)
	writeJSON(w, http.StatusOK, res)
}
