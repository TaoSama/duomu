package duomu

import (
	"encoding/json"
	"path/filepath"
)

var codexEffortCatalog contextConfigCache[[]ModelOpt]

func (s *Server) codexDiskModels(info *ModelInfo) []ModelOpt {
	root := s.codexHome()
	cfg := readCodexConfig(filepath.Join(root, "config.toml"))
	profile := cfg.value("", "profile")
	info.Default = cfg.value(profile, codexModelKey)
	info.DefaultEffort = cfg.value(profile, codexEffortKey)
	path := expandTilde(cfg.value(profile, "model_catalog_json"), s.home)
	if path == "" {
		path = filepath.Join(root, "models_cache.json")
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return codexEffortCatalog.load(path, parseCodexEffortCatalog)
}

func parseCodexEffortCatalog(data []byte) []ModelOpt {
	var catalog struct {
		Models []struct {
			Slug          string `json:"slug"`
			Label         string `json:"display_name"`
			Note          string `json:"description"`
			DefaultEffort string `json:"default_reasoning_effort"`
			Efforts       []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_efforts"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil
	}
	var models []ModelOpt
	for _, m := range catalog.Models {
		if m.Slug == "" {
			continue
		}
		model := ModelOpt{ID: m.Slug, Label: m.Label, Note: m.Note, DefaultEffort: m.DefaultEffort}
		for _, e := range m.Efforts {
			if e.Effort != "" {
				model.Efforts = append(model.Efforts, e.Effort)
			}
		}
		models = append(models, model)
	}
	return models
}
