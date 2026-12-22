package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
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
	type level struct {
		Effort string `json:"effort"`
	}
	var catalog struct {
		Models []struct {
			Slug          string  `json:"slug"`
			Label         string  `json:"display_name"`
			Note          string  `json:"description"`
			DefaultLevel  string  `json:"default_reasoning_level"`
			Levels        []level `json:"supported_reasoning_levels"`
			DefaultEffort string  `json:"default_reasoning_effort"`
			Efforts       []level `json:"supported_reasoning_efforts"`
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
		model := ModelOpt{ID: m.Slug, Label: m.Label, Note: m.Note, DefaultEffort: cmp.Or(m.DefaultLevel, m.DefaultEffort)}
		levels := m.Levels
		if levels == nil {
			levels = m.Efforts
		}
		for _, e := range levels {
			if e.Effort != "" {
				model.Efforts = append(model.Efforts, e.Effort)
			}
		}
		models = append(models, model)
	}
	return models
}

func codexCatalogHasMissingEfforts(models []ModelOpt) bool {
	return slices.ContainsFunc(models, func(m ModelOpt) bool { return len(m.Efforts) == 0 })
}

// Launch prefers the local configuration and disk capabilities. A catalog can
// list a model without its levels, so fill gaps from the same cached app-server
// probe the picker uses. The caller can still proceed after a short wait.
func (s *Server) codexModelsForLaunch(ctx context.Context, disk *ModelInfo) *ModelInfo {
	disk.Models = s.codexDiskModels(disk)
	if len(disk.Models) > 0 && !codexCatalogHasMissingEfforts(disk.Models) {
		finishCodexModels(disk)
		return disk
	}

	ctx, cancel := context.WithTimeout(ctx, localModelLookupWait)
	defer cancel()
	probed, err := s.models.getWithBackoff(ctx, "codex", false, modelLookupBackoff, s.modelProbe("codex"))
	if err != nil {
		probed = s.models.last("codex")
	}
	if probed != nil {
		disk.Models = mergeCodexLaunchModels(disk.Models, probed.Models)
		disk.Cached = probed.Cached
	}
	discovered := finishCodexModels(disk)
	disk.Stale = !discovered || err != nil || (probed != nil && probed.Stale)
	return disk
}

func mergeCodexLaunchModels(disk, probed []ModelOpt) []ModelOpt {
	models := slices.Clone(disk)
	for _, p := range probed {
		i := slices.IndexFunc(models, func(m ModelOpt) bool { return m.ID == p.ID })
		if i < 0 {
			models = append(models, p)
		} else if len(models[i].Efforts) == 0 && len(p.Efforts) > 0 {
			models[i].Efforts = p.Efforts
			models[i].DefaultEffort = cmp.Or(p.DefaultEffort, models[i].DefaultEffort)
		}
	}
	return models
}

func codexLaunchUsesOtherConfig(alias *LauncherAlias, args []string) bool {
	return flagValue(args, "-p", "--profile") != "" ||
		alias != nil && (slices.Contains(alias.Env, "CODEX_HOME") || flagValue(alias.launchArgs(), "-p", "--profile") != "")
}
