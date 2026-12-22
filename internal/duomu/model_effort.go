package duomu

import (
	"cmp"
	"context"
	"fmt"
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
		return info, err == nil && !info.Stale
	})
	if err == nil {
		return info
	}
	if last := s.models.last(key); last != nil {
		stale := *last
		stale.Stale, stale.Cached = true, len(last.Models) > 0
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

func modelEffortDefault(m ModelOpt) string {
	if slices.Contains(m.Efforts, m.DefaultEffort) {
		return m.DefaultEffort
	}
	if slices.Contains(m.Efforts, "medium") {
		return "medium"
	}
	return m.Efforts[0]
}

type unsupportedModelEffort struct {
	model, effort string
	supported     []string
}

func (e *unsupportedModelEffort) Error() string {
	return fmt.Sprintf("模型 %s 不支持思考强度 %q，可选值：%s", e.model, e.effort, strings.Join(e.supported, ", "))
}

// resolveModelEffort leaves unknown models and compatible inherited defaults
// to the CLI. Automatic callers may adapt a saved or carried-over choice;
// UI/API choices are validated against the target model.
func resolveModelEffort(info *ModelInfo, model, effort string, strict bool) (string, error) {
	model = cmp.Or(model, info.Default)
	m := findModel(info.Models, model)
	if len(m.Efforts) == 0 {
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
	compatible := slices.Contains(m.Efforts, global)
	if effort == "" && (info.Kind == "agy" || global == "" || compatible) {
		return "", nil
	}
	if compatible {
		return global, nil
	}
	return modelEffortDefault(m), nil
}

// resolveLaunchEffort runs after alias resolution so it validates against the
// model the command will actually use. The returned run describes the flags
// applied to the process, including a default Duomu had to make explicit.
func (s *Server) resolveLaunchEffort(ctx context.Context, machine, kind string, alias *LauncherAlias, args []string, strict bool) ([]string, [2]string, error) {
	passed := args
	if alias != nil {
		passed = aliasArgs(alias, args)
	}
	model, effort := launchFlags(kind, passed)
	model = aliasModel(alias, model)
	if alias != nil && effort == "" {
		effort = alias.Effort
	}
	if kind == "agy" {
		pinned := model
		if alias != nil {
			pinned = cmp.Or(alias.Model, model)
		}
		if _, level := agySplit(pinned); level != "" {
			return args, [2]string{model, level}, nil
		}
	}
	run := [2]string{model, effort}
	if model == "" && effort == "" && (kind == "agy" || isResumeLaunch(kind, args)) {
		return args, run, nil
	}
	// The machine catalog describes its default configuration. An explicit
	// Codex profile or alias-specific home may supply a different effort.
	if kind == "codex" && effort == "" && codexLaunchUsesOtherConfig(alias, passed) {
		return args, run, nil
	}
	resolved, err := resolveModelEffort(s.modelsOn(ctx, machine, kind), model, effort, strict)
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
