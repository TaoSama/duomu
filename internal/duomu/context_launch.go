package duomu

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	claudeStandardWindow = 200_000
	claudeExtendedWindow = 1_000_000
	claudeMinAutoCompact = 100_000
	claudeExtendedBeta   = "context-1m-2025-08-07"
)

var claudeModelVersion = regexp.MustCompile(`claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d+))?(?:\b|_)`)

func (s *Server) usageFromLaunch(path, kind, cwd string, window int, launch *procLaunch) ctxUsage {
	u := contextUsage(path, kind, window)
	switch kind {
	case "claude":
		u = s.claudeContext(u, launch, cwd)
	case "codex":
		u.Window = cmp.Or(s.codexCompactWindow(cwd, u.Model, u.Window, launch), u.Window)
	}
	return u
}

func (s *Server) claudeContext(u ctxUsage, launch *procLaunch, cwd string) ctxUsage {
	var args []string
	var env map[string]string
	if launch != nil {
		args, env = launch.args, launch.env
	}
	root := s.launchConfigRoot("claude", env)

	settings := []claudeSettings{claudeSettingsAt(root)}
	if cwd != "" {
		settings = append(settings, claudeSettingsFile(filepath.Join(cwd, ".claude", "settings.json")), claudeSettingsFile(filepath.Join(cwd, ".claude", "settings.local.json")))
	}
	if value := flagValue(args, "--settings"); strings.HasPrefix(strings.TrimSpace(value), "{") {
		var inline claudeSettings
		if json.Unmarshal([]byte(value), &inline) == nil {
			settings = append(settings, inline)
		}
	} else if value != "" {
		if !filepath.IsAbs(value) {
			value = filepath.Join(cwd, value)
		}
		settings = append(settings, claudeSettingsFile(value))
	}
	settingEnv := func(key string) string {
		for _, cfg := range slices.Backward(settings) {
			if v := cfg.Env[key]; v != "" {
				return v
			}
		}
		return env[key]
	}

	model, _ := launchModel("claude", args)
	if model == "" {
		model = settingEnv("ANTHROPIC_MODEL")
		for _, cfg := range slices.Backward(settings) {
			model = cmp.Or(model, cfg.Model)
		}
		model = cmp.Or(model, settingEnv("ANTHROPIC_DEFAULT_MODEL"))
	}
	// Claude strips [1m] from both model names in newer transcripts. Apply
	// launch intent only while the transcript still matches the launched model.
	base, extended := strings.CutSuffix(strings.ToLower(model), "[1m]")
	if bareAlias.MatchString(base) {
		alias := strings.ToUpper(base)
		if remapped := settingEnv("ANTHROPIC_DEFAULT_" + alias + "_MODEL"); remapped != "" {
			resolved, oneM := strings.CutSuffix(strings.ToLower(remapped), "[1m]")
			base, extended = resolved, extended || oneM
		}
	}
	logModel, logExtended := strings.CutSuffix(strings.ToLower(u.Model), "[1m]")
	modelID := strings.ToLower(cmp.Or(u.modelID, logModel, base))
	m := claudeModelVersion.FindStringSubmatch(modelID)
	same := base == logModel || base == modelID || logModel == "" || (m != nil && base == m[1])
	extended = logExtended || (same && extended) || claudeNativeExtended(m)
	extended = extended || claudeContextBeta(args, settingEnv("ANTHROPIC_BETAS"))

	u.Window = cmp.Or(u.Window, claudeStandardWindow)
	if extended && settingEnv("CLAUDE_CODE_DISABLE_1M_CONTEXT") != "1" {
		u.Window = claudeExtendedWindow
	} else if settingEnv("CLAUDE_CODE_DISABLE_1M_CONTEXT") == "1" {
		u.Window, extended = claudeStandardWindow, false
	}
	disabled := settingEnv("DISABLE_COMPACT") == "1"
	if n, err := strconv.Atoi(settingEnv("CLAUDE_CODE_MAX_CONTEXT_TOKENS")); err == nil && n > 0 && (disabled || m == nil && !extended) {
		u.Window = n
	}
	compactSetting := flagValue(args, "--autocompact")
	var compactEnabled *bool
	for _, cfg := range slices.Backward(settings) {
		compactSetting = cmp.Or(compactSetting,
			cfg.compactWindow(modelID))
		if compactEnabled == nil {
			compactEnabled = cfg.AutoCompactEnabled
		}
	}
	if disabled || settingEnv("DISABLE_AUTO_COMPACT") == "1" || (compactEnabled != nil && !*compactEnabled) {
		return u
	}
	budget := claudeCompactSize(compactSetting, true)
	if n := claudeCompactSize(settingEnv("CLAUDE_CODE_AUTO_COMPACT_WINDOW"), false); n > 0 {
		budget = max(claudeMinAutoCompact, n)
	}
	u.Window = min(cmp.Or(budget, u.Window), u.Window)
	if n, err := strconv.Atoi(settingEnv("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE")); err == nil && n > 0 && n <= 100 {
		u.Window = u.Window * n / 100
	}
	return u
}

func claudeContextBeta(args []string, env string) bool {
	betas := []string{env}
	for i, arg := range args {
		flag, value, inline := strings.Cut(arg, "=")
		if flag != "--betas" {
			continue
		}
		if inline {
			betas = append(betas, value)
			continue
		}
		for _, value := range args[i+1:] {
			if strings.HasPrefix(value, "-") {
				break
			}
			betas = append(betas, value)
		}
	}
	for _, list := range betas {
		for beta := range strings.SplitSeq(list, ",") {
			if strings.TrimSpace(beta) == claudeExtendedBeta {
				return true
			}
		}
	}
	return false
}

func (cfg claudeSettings) compactWindow(model string) string {
	value := func(raw json.RawMessage) string {
		if string(raw) == "null" {
			return ""
		}
		return strings.Trim(string(raw), `"`)
	}
	if v := value(cfg.ModelSettings[model].AutoCompactWindow); v != "" {
		return v
	}
	for key, settings := range cfg.ModelSettings {
		if strings.TrimSuffix(strings.ToLower(key), "[1m]") == model {
			if v := value(settings.AutoCompactWindow); v != "" {
				return v
			}
		}
	}
	return value(cfg.AutoCompactWindow)
}

// Claude Code documents which model families use 1M without an explicit variant.
func claudeNativeExtended(model []string) bool {
	if model == nil {
		return false
	}
	major, _ := strconv.Atoi(model[2])
	minor, _ := strconv.Atoi(model[3])
	switch model[1] {
	case "fable":
		return true
	case "opus":
		return major >= 5 || major == 4 && minor >= 7
	case "sonnet":
		return major >= 5
	case "haiku":
		return major > 5 || major == 5 && minor >= 5
	}
	return false
}

func claudeCompactSize(value string, shorthand bool) int {
	value = strings.ToLower(strings.TrimSpace(value))
	scale := 1
	if v, ok := strings.CutSuffix(value, "k"); ok {
		value, scale = v, 1_000
	} else if v, ok := strings.CutSuffix(value, "m"); ok {
		value, scale = v, 1_000_000
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || !(n > 0) {
		return 0
	}
	if shorthand && scale == 1 && n >= 100 && n <= 1_000 {
		scale = 1_000
	}
	tokens := int(n * float64(scale))
	if shorthand && tokens < claudeMinAutoCompact {
		return 0
	}
	return tokens
}
