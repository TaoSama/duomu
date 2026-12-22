package duomu

import (
	"cmp"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// The model an alias actually runs, for showing it: what it pins, else what
// the configuration it points the agent at says, with Claude's family
// aliases ("sonnet") followed to what the alias remaps them to.

func mergeClaudeSettings(base, overlay claudeSettings) claudeSettings {
	base.Model = cmp.Or(overlay.Model, base.Model)
	base.Effort = cmp.Or(overlay.Effort, base.Effort)
	if len(overlay.Env) > 0 {
		envCopy := maps.Clone(base.Env)
		if envCopy == nil {
			envCopy = make(map[string]string, len(overlay.Env))
		}
		maps.Copy(envCopy, overlay.Env)
		base.Env = envCopy
	}
	if len(overlay.ModelSettings) > 0 {
		msCopy := maps.Clone(base.ModelSettings)
		if msCopy == nil {
			msCopy = make(map[string]struct {
				AutoCompactWindow json.RawMessage `json:"autoCompactWindow"`
				Effort            string          `json:"effortLevel"`
			}, len(overlay.ModelSettings))
		}
		maps.Copy(msCopy, overlay.ModelSettings)
		base.ModelSettings = msCopy
	}
	return base
}

func remapClaudeBareAlias(model string, envA, envB map[string]string) string {
	base, oneM := strings.CutSuffix(model, "[1m]")
	if bareAlias.MatchString(base) {
		k := "ANTHROPIC_DEFAULT_" + strings.ToUpper(base) + "_MODEL"
		if to := cmp.Or(envA[k], envB[k]); to != "" && !strings.HasPrefix(to, "$") {
			model = to
			if oneM && !strings.HasSuffix(to, "[1m]") {
				model += "[1m]"
			}
		}
	}
	return model
}

// aliasRuns is that model, or "" when only the agent's own default is known.
func aliasRuns(home string, a *LauncherAlias) string {
	env := func(k string) string {
		if v := a.rawEnv[k]; v != "" && !strings.HasPrefix(v, "$") {
			return expandIn(home, v)
		}
		return ""
	}
	model := a.Model
	switch a.Kind {
	case "claude":
		cfg := claudeSettingsAt(cmp.Or(env("CLAUDE_CONFIG_DIR"), claudeRoot(home)))
		if sArg := flagValue(a.launchArgs(), "--settings"); sArg != "" {
			if overlay, ok := readClaudeSettingsArg(home, sArg); ok {
				cfg = mergeClaudeSettings(cfg, overlay)
			}
		}
		model = cmp.Or(model, cfg.Model)
		model = remapClaudeBareAlias(model, a.rawEnv, cfg.Env)
	case "agy":
		if model == "" {
			simple := evalAgyAliasDisplay(a, home)
			if simple.complex || simple.childHome == "" {
				return ""
			}
			// The list as last asked: asking takes longer than the hub waits.
			list, id := agyKnownVariants(), ""
			var argWords []shWord
			if a.rawShell != nil {
				argWords = a.rawShell.argWords
			}
			valWord, inline, found, dup := extractAgySettingsWord(a.launchArgs(), argWords)
			if dup {
				return ""
			}
			if found {
				resolved, _, err := resolveAgySimpleSettings(valWord, inline, simple)
				if err != nil {
					return ""
				}
				id = agySettingsModel(simple.shellHome, resolved, list)
			}
			model, _ = agySplit(cmp.Or(id, agyDefault(simple.childHome, list)))
		}
	case "codex":
		if model == "" {
			model = codexConfigModel(filepath.Join(cmp.Or(env("CODEX_HOME"), codexRoot(home)), "config.toml"), flagValue(a.launchArgs(), "-p", "--profile"))
		}
	}
	return model
}

// claudeSettingsAt reads settings.json in a Claude Code config directory.
func claudeSettingsAt(root string) claudeSettings {
	return claudeSettingsFile(filepath.Join(root, "settings.json"))
}

var claudeSettingsCache contextConfigCache[claudeSettings]

func claudeSettingsFile(path string) claudeSettings {
	return claudeSettingsCache.load(path, func(b []byte) claudeSettings {
		var c claudeSettings
		if json.Unmarshal(b, &c) != nil {
			return claudeSettings{}
		}
		return c
	})
}

// flagValue: the value a command line gives a flag under any of its names
// ("-p x", "--profile=x").
func flagValue(args []string, names ...string) string {
	for i, w := range args {
		if f, v, ok := strings.Cut(w, "="); ok && slices.Contains(names, f) {
			return v
		}
		if slices.Contains(names, w) && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// codexConfigModel: the model in Codex's config.toml, the profile's when it
// sets one, else the top-level one.
func codexConfigModel(file, profile string) string {
	return readCodexConfig(file).value(profile, codexModelKey)
}

type codexConfig map[string]map[string]string

var codexConfigCache contextConfigCache[codexConfig]

func (c codexConfig) value(profile, key string) string {
	if profile != "" {
		return cmp.Or(c["profiles."+profile][key], c[""][key])
	}
	return c[""][key]
}

func readCodexConfig(path string) codexConfig {
	return codexConfigCache.load(path, func(b []byte) codexConfig {
		config := make(codexConfig)
		section := ""
		for line := range strings.SplitSeq(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				section = strings.Trim(line, "[] ")
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			key = strings.TrimSpace(key)
			switch key {
			case codexModelKey, codexEffortKey, "profile", "model_context_window", "model_auto_compact_token_limit", "model_catalog_json":
				if config[section] == nil {
					config[section] = make(map[string]string)
				}
				config[section][key] = tomlString(value)
			}
		}
		return config
	})
}
