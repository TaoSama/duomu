package duomu

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
)

// The rollout's window already reflects Codex's model selection, config
// overrides, and headroom. The compaction limit is a separate budget.
func (s *Server) codexCompactWindow(cwd, model string, window int, launch *procLaunch) int {
	if window <= 0 {
		return 0
	}
	var args []string
	var env map[string]string
	if launch != nil {
		args, env = launch.args, launch.env
	}
	home := cmp.Or(env["HOME"], s.home)
	root := s.launchConfigRoot("codex", env)
	settings := readCodexConfig(filepath.Join(root, "config.toml"))
	profile := cmp.Or(flagValue(args, "-p", "--profile"), settings.value("", "profile"))
	overrides := map[string]string{}
	for i, arg := range args {
		flag, value, inline := strings.Cut(arg, "=")
		if flag != "-c" && flag != "--config" {
			continue
		}
		if !inline && i+1 < len(args) {
			value = args[i+1]
		}
		if key, raw, ok := strings.Cut(value, "="); ok {
			overrides[strings.TrimSpace(key)] = tomlString(raw)
		}
	}
	config := func(key string) string {
		return cmp.Or(overrides[key], settings.value(profile, key))
	}
	number := func(value string) int {
		n, _ := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(strings.SplitN(value, "#", 2)[0]), "_", ""))
		return n
	}

	limit := number(config("model_auto_compact_token_limit"))
	rawWindow := number(config("model_context_window"))
	path := expandTilde(config("model_catalog_json"), home)
	if path != "" && !filepath.IsAbs(path) {
		base := root
		if overrides["model_catalog_json"] != "" {
			base = cwd
		}
		path = filepath.Join(base, path)
	}
	for _, path := range []string{path, filepath.Join(root, "models_cache.json")} {
		if path == "" {
			continue
		}
		m, ok := readCodexCatalog(path)[model]
		if !ok {
			continue
		}
		raw := cmp.Or(rawWindow, m.Window, m.MaxWindow)
		if rawWindow > 0 && m.MaxWindow > 0 {
			raw = min(raw, m.MaxWindow)
		}
		percent := 95 // Codex's default headroom when the model omits it.
		if m.UsablePct != nil {
			percent = *m.UsablePct
		}
		if raw*percent/100 == window {
			defaultLimit := raw * 9 / 10
			return min(window, defaultLimit, cmp.Or(limit, m.Compact, defaultLimit))
		}
	}
	// Below 90% of the usable window, a configured limit is also below
	// 90% of the full window, regardless of the catalog's reserved headroom.
	if limit > 0 && limit <= window*9/10 {
		return limit
	}
	return 0
}

type codexCatalogWindow struct {
	Slug      string `json:"slug"`
	Window    int    `json:"context_window"`
	MaxWindow int    `json:"max_context_window"`
	Compact   int    `json:"auto_compact_token_limit"`
	UsablePct *int   `json:"effective_context_window_percent"`
}

var codexCatalogCache contextConfigCache[map[string]codexCatalogWindow]

func readCodexCatalog(path string) map[string]codexCatalogWindow {
	return codexCatalogCache.load(path, func(b []byte) map[string]codexCatalogWindow {
		var catalog struct {
			Models []codexCatalogWindow `json:"models"`
		}
		if json.Unmarshal(b, &catalog) != nil {
			return nil
		}
		models := make(map[string]codexCatalogWindow, len(catalog.Models))
		for _, m := range catalog.Models {
			models[m.Slug] = m
		}
		return models
	})
}
