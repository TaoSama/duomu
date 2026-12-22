package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	localModelLookupWait  = 350 * time.Millisecond
	remoteModelLookupWait = 800 * time.Millisecond
	modelLookupBackoff    = 15 * time.Second
)

func nodeModelKey(machine, kind string) string {
	return machine + "\x00" + kinds[kind]
}

// modelsOn reads the target computer's catalog. A slow or older node leaves
// launch and switching usable, and misses are briefly cached.
func (s *Server) modelsOn(ctx context.Context, machine, kind string) *ModelInfo {
	kind = kinds[kind]
	if kind == "" {
		return &ModelInfo{}
	}
	if machine == "" {
		return s.localModelsForLaunch(ctx, kind)
	}
	key := nodeModelKey(machine, kind)
	ctx, cancel := context.WithTimeout(ctx, remoteModelLookupWait)
	defer cancel()
	info, err := s.models.getWithBackoff(ctx, key, false, modelLookupBackoff, func(ctx context.Context) (*ModelInfo, bool) {
		ctx, cancel := context.WithTimeout(ctx, remoteModelLookupWait)
		defer cancel()
		info := &ModelInfo{Kind: kind}
		if s.herdr == nil {
			return info, false
		}
		client, err := s.herdr.Client(machine)
		if err != nil {
			return info, false
		}
		err = nodeJSON(ctx, client, "GET", "/api/models?kind="+kind+"&launch=1", nil, info)
		// Codex launch responses distinguish verified probe results from
		// unconfirmed disk entries even while the node is refreshing.
		return info, err == nil && (kind == "codex" || !info.Stale)
	})
	if err == nil {
		return info
	}
	if last := s.models.last(key); last != nil {
		if kind == "codex" {
			return staleCodexLaunchCatalog(last)
		}
		stale := *last
		stale.Stale = true
		stale.Cached = last.Cached || !last.Stale && len(last.Models) > 0
		return &stale
	}
	return &ModelInfo{Kind: kind, Stale: true}
}

func (s *Server) localModelsForLaunch(ctx context.Context, kind string) *ModelInfo {
	info := &ModelInfo{Kind: kind, Efforts: allEfforts}
	switch kind {
	case "claude":
		s.claudeModels(info)
		return info
	case "codex":
		return s.codexModelsForLaunch(ctx, info)
	}
	ctx, cancel := context.WithTimeout(ctx, localModelLookupWait)
	defer cancel()
	if probed, err := s.models.getWithBackoff(ctx, kind, false, modelLookupBackoff, s.modelProbe(kind)); err == nil {
		return probed
	}
	if last := s.models.last(kind); last != nil {
		stale := *last
		stale.Stale, stale.Cached = true, len(last.Models) > 0
		return &stale
	}
	info.Stale = true
	return info
}

func findModel(models []ModelOpt, id string) ModelOpt {
	for _, m := range models {
		if m.ID == id {
			return m
		}
	}
	return ModelOpt{}
}

const defaultModelEffort = "medium"

func effortRank(effort string) int {
	return slices.Index(effortOrder, effort)
}

// modelEffortDefault prefers "medium". When a model does not support "medium",
// it picks the closest supported level in effortOrder (breaking ties toward the
// higher tier so fallback does not unnecessarily drop to low/minimal) and
// returns a human-readable reason for logging.
func modelEffortDefault(m ModelOpt) (level, reason string) {
	if len(m.Efforts) == 0 {
		return "", ""
	}
	if slices.Contains(m.Efforts, defaultModelEffort) {
		return defaultModelEffort, ""
	}
	mediumIdx := effortRank(defaultModelEffort)
	best, bestIdx, bestDist := "", -1, len(effortOrder)+1
	for _, e := range m.Efforts {
		idx := effortRank(e)
		if idx < 0 {
			continue
		}
		dist := idx - mediumIdx
		if dist < 0 {
			dist = -dist
		}
		if best == "" || dist < bestDist || (dist == bestDist && idx > bestIdx) {
			best, bestIdx, bestDist = e, idx, dist
		}
	}
	if best == "" {
		best = m.Efforts[0]
	}
	return best, fmt.Sprintf("model %q does not support %q (supported: %s); using closest %q",
		m.ID, defaultModelEffort, strings.Join(m.Efforts, ", "), best)
}

type unsupportedModelEffort struct {
	model, effort string
	supported     []string
}

func (e *unsupportedModelEffort) Error() string {
	return fmt.Sprintf("模型 %s 不支持思考强度 %q，可选值：%s", e.model, e.effort, strings.Join(e.supported, ", "))
}

func findModelForEffort(info *ModelInfo, model string) ModelOpt {
	m := findModel(info.Models, model)
	base, long := strings.CutSuffix(model, "[1m]")
	if info.Kind != "claude" || !long {
		return m
	}
	family := findModel(info.Models, base)
	if m.ID == "" {
		m = family
	}
	switch base {
	case "opus", "sonnet", "haiku":
		if exact := claudeLongGatewayModel(info, base); exact.ID != "" {
			m.Efforts = exact.Efforts
		}
	}
	return m
}

func claudeLongGatewayModel(info *ModelInfo, family string) ModelOpt {
	// Family entries store the configured gateway ID in Note.
	mapped, _ := strings.CutSuffix(findModel(info.Models, family).Note, "[1m]")
	if mapped == "" {
		return ModelOpt{}
	}
	return findModel(info.Models, mapped+"[1m]")
}

// resolveModelEffort leaves unknown models and compatible user-configured
// defaults to the CLI. For new sessions whose model capabilities are known and
// no compatible user effort exists, it resolves to "medium" (or the closest
// supported level). Automatic callers may adapt a saved or carried-over choice;
// UI/API choices are validated against the target model.
func resolveModelEffort(info *ModelInfo, model, effort string, strict bool) (string, error) {
	if info == nil || (info.Stale && !info.Cached) {
		return effort, nil
	}
	model = cmp.Or(model, info.Default)
	m := findModelForEffort(info, model)
	if len(m.Efforts) == 0 || m.Unconfirmed {
		return effort, nil
	}
	if effort != "" {
		if slices.Contains(m.Efforts, effort) {
			return effort, nil
		}
		if strict {
			return "", &unsupportedModelEffort{model: model, effort: effort, supported: m.Efforts}
		}
	}
	// AGY settings name a variant of the default model, so that level
	// does not carry over to another model.
	global := info.DefaultEffort
	if info.Kind == "agy" && model != info.Default {
		global = ""
	}
	// Claude's m.DefaultEffort comes from user settings.json modelSettings;
	// Codex's comes from upstream catalog metadata and must not override
	// Duomu's default medium policy.
	userModelDefault := ""
	if info.Kind == "claude" && slices.Contains(m.Efforts, m.DefaultEffort) {
		userModelDefault = m.DefaultEffort
	}
	compatibleGlobal := slices.Contains(m.Efforts, global)
	if effort == "" {
		if userModelDefault != "" {
			if global != "" && !compatibleGlobal {
				return userModelDefault, nil
			}
			return "", nil
		}
		if compatibleGlobal {
			return "", nil
		}
		chosen, reason := modelEffortDefault(m)
		if reason != "" {
			log.Printf("model effort fallback (kind=%s, global=%q): %s", info.Kind, global, reason)
		}
		return chosen, nil
	}
	if userModelDefault != "" {
		return userModelDefault, nil
	}
	if compatibleGlobal {
		return global, nil
	}
	chosen, reason := modelEffortDefault(m)
	if reason != "" {
		log.Printf("model effort fallback (kind=%s, requested=%q, global=%q): %s", info.Kind, effort, global, reason)
	}
	return chosen, nil
}

func claudeLaunchUsesOtherConfig(alias *LauncherAlias, args []string) bool {
	return flagValue(args, "--settings") != "" ||
		alias != nil && (slices.Contains(alias.Env, "CLAUDE_CONFIG_DIR") ||
			slices.Contains(alias.Env, "CLAUDE_CODE_EFFORT_LEVEL") ||
			flagValue(alias.launchArgs(), "--settings") != "")
}

func readClaudeSettingsArg(home, raw string) (claudeSettings, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "$") {
		return claudeSettings{}, false
	}
	b := []byte(raw)
	if !strings.HasPrefix(raw, "{") {
		var err error
		b, err = os.ReadFile(expandIn(home, raw))
		if err != nil {
			return claudeSettings{}, false
		}
	}
	var c claudeSettings
	if json.Unmarshal(b, &c) != nil {
		return claudeSettings{}, false
	}
	return c, true
}

func (s *Server) claudeModelsForLaunch(ctx context.Context, machine string, alias *LauncherAlias, passed []string) (info *ModelInfo, rawModel, runModel string, known bool) {
	other := claudeLaunchUsesOtherConfig(alias, passed)
	if !other && (machine != "" || alias == nil || len(alias.rawEnv) == 0) {
		info = s.modelsOn(ctx, machine, "claude")
		return info, info.Default, info.Default, true
	}
	if machine != "" {
		return nil, "", "", false
	}
	dir := claudeRoot(s.home)
	if alias != nil && slices.Contains(alias.Env, "CLAUDE_CONFIG_DIR") {
		rawDir := alias.rawEnv["CLAUDE_CONFIG_DIR"]
		if rawDir == "" || strings.HasPrefix(rawDir, "$") {
			return nil, "", "", false
		}
		dir = expandIn(s.home, rawDir)
	}
	cfg := claudeSettingsAt(dir)
	sArg := flagValue(passed, "--settings")
	if sArg == "" && alias != nil {
		sArg = flagValue(alias.launchArgs(), "--settings")
	}
	if sArg != "" {
		overlay, ok := readClaudeSettingsArg(s.home, sArg)
		if !ok {
			return nil, "", "", false
		}
		cfg = mergeClaudeSettings(cfg, overlay)
	}
	var rawEnv map[string]string
	if alias != nil && len(alias.rawEnv) > 0 {
		rawEnv = alias.rawEnv
		envCopy := maps.Clone(cfg.Env)
		if envCopy == nil {
			envCopy = make(map[string]string, len(alias.rawEnv))
		}
		for k, v := range alias.rawEnv {
			if v != "" && !strings.HasPrefix(v, "$") {
				envCopy[k] = v
			}
		}
		cfg.Env = envCopy
	}
	if alias != nil && slices.Contains(alias.Env, "CLAUDE_CODE_EFFORT_LEVEL") {
		rawEff := alias.rawEnv["CLAUDE_CODE_EFFORT_LEVEL"]
		if rawEff == "" || strings.HasPrefix(rawEff, "$") {
			return nil, "", "", false
		}
		cfg.Effort = rawEff
	}
	info = &ModelInfo{Kind: "claude", Efforts: allEfforts}
	claudeModelsFrom(cfg, info)
	return info, cfg.Model, remapClaudeBareAlias(cfg.Model, rawEnv, cfg.Env), true
}

// resolveLaunchEffort runs after alias resolution so it validates against the
// model the command will actually use. The returned run describes the flags
// applied to the process, including a default Duomu had to make explicit.
func (s *Server) resolveLaunchEffort(ctx context.Context, machine, kind string, alias *LauncherAlias, args []string, strict bool) ([]string, [2]string, error) {
	passed, effective := args, args
	if alias != nil {
		passed = aliasArgs(alias, args)
		effective = slices.Concat(alias.launchArgs(), passed)
	}
	explicitModel, effort := launchFlags(kind, passed)
	model := aliasModel(alias, explicitModel)
	if alias != nil && effort == "" {
		effort = alias.Effort
	}
	run := [2]string{model, effort}
	// Resuming an existing conversation preserves its original effort unless
	// the caller explicitly asks for an override.
	if effort == "" && isResumeLaunch(kind, effective) {
		return args, run, nil
	}
	lookupModel := model
	var info *ModelInfo
	switch kind {
	case "agy":
		pinned := explicitModel
		if alias != nil {
			pinned = cmp.Or(alias.Model, explicitModel)
		}
		if _, level := agySplit(pinned); level != "" {
			return args, [2]string{model, level}, nil
		}
		var settings string
		if alias != nil {
			settings = flagValue(alias.launchArgs(), "--settings")
		}
		if settings == "" {
			settings = flagValue(passed, "--settings")
		}
		if pinned == "" && settings != "" {
			if machine != "" {
				if effort == "" {
					return args, run, nil
				}
				info = s.modelsOn(ctx, machine, kind)
				break
			}
			info = s.modelsOn(ctx, machine, kind)
			id := agySettingsModel(s.home, settings, agyKnownVariants())
			if id == "" {
				if effort == "" {
					return args, run, nil
				}
				break
			}
			base, level := agySplitOrName(id)
			if level != "" {
				if effort == "" {
					return args, [2]string{cmp.Or(base, model), level}, nil
				}
				model = cmp.Or(base, model)
				lookupModel = model
				run[0] = model
			} else {
				cp := *info
				cp.Default, cp.DefaultEffort = base, ""
				info = &cp
				model = cmp.Or(base, model)
				lookupModel = model
				run[0] = model
			}
		}
	case "codex":
		// The machine catalog describes its default configuration. An explicit
		// Codex profile or alias-specific home may supply a different effort.
		if effort == "" && codexLaunchUsesOtherConfig(alias, passed) {
			return args, run, nil
		}
	case "claude":
		var rawModel, runModel string
		var known bool
		info, rawModel, runModel, known = s.claudeModelsForLaunch(ctx, machine, alias, passed)
		if !known {
			return args, run, nil
		}
		pinned := explicitModel
		if alias != nil {
			pinned = alias.Model
		}
		if pinned != "" {
			// Keep the requested family/model key (e.g. "sonnet") for user
			// modelSettings lookup, falling back to the remapped ID when the
			// raw key is not in the catalog.
			if findModelForEffort(info, pinned).ID != "" {
				lookupModel = pinned
			}
		} else if claudeLaunchUsesOtherConfig(alias, passed) {
			lookupModel = rawModel
			if rawModel != "" && findModelForEffort(info, rawModel).ID == "" && runModel != "" {
				lookupModel = runModel
			}
			run[0] = runModel
		} else if alias != nil && rawModel != "" {
			lookupModel = rawModel
			if findModelForEffort(info, rawModel).ID == "" && runModel != "" {
				lookupModel = runModel
			}
			run[0] = runModel
		}
	}
	if info == nil {
		info = s.modelsOn(ctx, machine, kind)
	}
	resolved, err := resolveModelEffort(info, lookupModel, effort, strict)
	if err != nil || resolved == effort {
		return args, run, err
	}
	run[1] = resolved
	if kind != "codex" && effort != "" {
		// --effort is a single-value flag. A shell alias's pinned flag is
		// outside our argv, so keep the alias's explicit choice intact.
		if alias != nil && alias.Effort != "" {
			return args, [2]string{model, effort}, nil
		}
		args = withoutEffortFlag(args)
	}
	return append(slices.Clone(args), modelArgs(kind, "", resolved)...), run, nil
}

func withoutEffortFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--effort" && i+1 < len(args) {
			i++
		} else if !strings.HasPrefix(args[i], "--effort=") {
			out = append(out, args[i])
		}
	}
	return out
}
