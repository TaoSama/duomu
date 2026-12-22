package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
)

type codexDiskCatalog struct {
	models       []ModelOpt
	defaultModel string
}

var codexEffortCatalog contextConfigCache[codexDiskCatalog]

func (s *Server) codexDiskModels(info *ModelInfo) []ModelOpt {
	models, _ := s.codexDiskModelsWithDefault(info)
	return models
}

func (s *Server) codexDiskModelsWithDefault(info *ModelInfo) ([]ModelOpt, string) {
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
	loaded := codexEffortCatalog.load(path, parseCodexEffortCatalogWithDefault)
	return loaded.models, loaded.defaultModel
}

func parseCodexEffortCatalog(data []byte) []ModelOpt {
	return parseCodexEffortCatalogWithDefault(data).models
}

func parseCodexEffortCatalogWithDefault(data []byte) codexDiskCatalog {
	type level struct {
		Effort string `json:"effort"`
	}
	var catalog struct {
		DefaultModel string `json:"default_model"`
		Models       []struct {
			Slug          string  `json:"slug"`
			Label         string  `json:"display_name"`
			Note          string  `json:"description"`
			IsDefault     bool    `json:"is_default"`
			DefaultLevel  string  `json:"default_reasoning_level"`
			Levels        []level `json:"supported_reasoning_levels"`
			DefaultEffort string  `json:"default_reasoning_effort"`
			Efforts       []level `json:"supported_reasoning_efforts"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &catalog); err != nil {
		return codexDiskCatalog{}
	}
	var models []ModelOpt
	defaultModel := catalog.DefaultModel
	for _, m := range catalog.Models {
		if m.Slug == "" {
			continue
		}
		if m.IsDefault && defaultModel == "" {
			defaultModel = m.Slug
		}
		model := ModelOpt{ID: m.Slug, Label: m.Label, Note: m.Note, DefaultEffort: cmp.Or(m.DefaultLevel, m.DefaultEffort)}
		levels := m.Levels
		if levels == nil {
			levels = m.Efforts
		}
		if levels != nil {
			model.Efforts = make([]string, 0, len(levels))
			for _, e := range levels {
				if e.Effort != "" {
					model.Efforts = append(model.Efforts, e.Effort)
				}
			}
		}
		models = append(models, model)
	}
	return codexDiskCatalog{models: models, defaultModel: defaultModel}
}

func codexCatalogHasMissingEfforts(models []ModelOpt) bool {
	return slices.ContainsFunc(models, func(m ModelOpt) bool { return m.Efforts == nil })
}

// Launch shares the same cached app-server probe as the model picker so UI
// display and launch-time effort validation use the same authoritative enum.
// Local config.toml is always read fresh, and disk models fill custom entries
// or serve as fallback when app-server is unavailable within the launch wait.
func (s *Server) codexModelsForLaunch(ctx context.Context, disk *ModelInfo) *ModelInfo {
	diskModels, diskDefault := s.codexDiskModelsWithDefault(disk)
	disk.Models = slices.Clone(diskModels)

	ctx, cancel := context.WithTimeout(ctx, localModelLookupWait)
	defer cancel()
	probed, err := s.models.getWithBackoff(ctx, "codex", false, modelLookupBackoff, s.modelProbe("codex"))
	if err != nil {
		probed = s.models.last("codex")
	}
	staleOrRefreshing := err != nil || probed == nil || probed.Stale
	if staleOrRefreshing {
		for i := range disk.Models {
			disk.Models[i].Unconfirmed = true
		}
	}
	if probed != nil {
		disk.Models = mergeCodexLaunchModels(disk.Models, probed.Models, staleOrRefreshing)
		disk.catalogDefault = cmp.Or(probed.catalogDefault, diskDefault)
		if staleOrRefreshing {
			disk.Cached = slices.ContainsFunc(disk.Models, func(m ModelOpt) bool { return m.Probed })
		} else {
			disk.Cached = probed.Cached
		}
	} else {
		disk.catalogDefault = diskDefault
	}
	if disk.Default == "" {
		disk.Default = disk.catalogDefault
	}
	discovered := finishCodexModels(disk)
	disk.Stale = !discovered || staleOrRefreshing
	return disk
}

// A lost RPC leaves only app-server results usable for effort resolution.
func staleCodexLaunchCatalog(last *ModelInfo) *ModelInfo {
	stale := *last
	stale.Stale, stale.Cached = true, false
	stale.Models = slices.Clone(last.Models)
	for i := range stale.Models {
		m := &stale.Models[i]
		m.Unconfirmed = m.Unconfirmed || !m.Probed
		stale.Cached = stale.Cached || !m.Unconfirmed
	}
	return &stale
}

func mergeCodexLaunchModels(disk, probed []ModelOpt, staleOrRefreshing bool) []ModelOpt {
	models := slices.Clone(disk)
	for _, p := range probed {
		if p.synthetic {
			continue
		}
		if staleOrRefreshing {
			p.Unconfirmed = !p.Probed
		} else {
			p.Unconfirmed = false
		}
		i := slices.IndexFunc(models, func(m ModelOpt) bool { return m.ID == p.ID })
		if i < 0 {
			models = append(models, p)
		} else {
			models[i].Efforts = p.Efforts
			models[i].Probed = p.Probed
			models[i].Unconfirmed = p.Unconfirmed
			if len(p.Efforts) > 0 {
				models[i].DefaultEffort = cmp.Or(p.DefaultEffort, models[i].DefaultEffort)
			} else {
				models[i].DefaultEffort = ""
			}
		}
	}
	return models
}

func codexLaunchUsesOtherConfig(alias *LauncherAlias, args []string) bool {
	return flagValue(args, "-p", "--profile") != "" ||
		alias != nil && (slices.Contains(alias.Env, "CODEX_HOME") || flagValue(alias.launchArgs(), "-p", "--profile") != "")
}
