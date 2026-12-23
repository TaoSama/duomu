package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var routerProbeGeminiModel = regexp.MustCompile(`^gemini-[a-z0-9][a-z0-9.-]*$`)

const (
	routerGeminiAPI           = "https://generativelanguage.googleapis.com/v1beta/models/"
	agyComplexAliasReason     = "无法确认启动别名的额度"
	agyComplexAliasReasonCode = "complex_alias"
)

var errAgyComplexAlias = errors.New(agyComplexAliasReason)

var agyAllowedPrefixEnvKeys = []string{
	"HOME",
	"GOOGLE_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_GENAI_USE_VERTEXAI",
	"GOOGLE_CLOUD_PROJECT",
	"GOOGLE_GEMINI_BASE_URL",
	"GOOGLE_GENAI_BASE_URL",
}

// agyHarmlessPrefixEnvKeys is the explicit, case-sensitive allowlist of
// non-modeled CLI-tuning prefix env keys known not to alter authentication,
// credentials, config paths, TLS/endpoint routing, model/provider selection,
// or probe safety guards. Standard proxy keys (agyProxyEnvKeys) are also
// allowed as literal assignments. Any other key fails closed as a complex alias.
var agyHarmlessPrefixEnvKeys = []string{
	"AGY_CLI_AUTO_COMPACT_OVERRIDE",
	"NO_COLOR",
	"TZ",
}

func agyPrefixEnvKeyAllowed(k string) bool {
	return slices.Contains(agyAllowedPrefixEnvKeys, k) || slices.Contains(agyHarmlessPrefixEnvKeys, k)
}

func hasDotDotSegment(p string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

func resolveSimpleHomeLiteral(raw string, valQuotedLead bool, serverHome string) (string, bool) {
	if strings.TrimSpace(raw) == "" || shellOnly(raw) || hasDotDotSegment(raw) {
		return "", false
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if valQuotedLead || serverHome == "" {
			return "", false
		}
		expanded := expandTilde(raw, serverHome)
		if !filepath.IsAbs(expanded) || hasDotDotSegment(expanded) {
			return "", false
		}
		return filepath.Clean(expanded), true
	}
	if strings.HasPrefix(raw, "~") || !filepath.IsAbs(raw) {
		return "", false
	}
	return filepath.Clean(raw), true
}

// agySimpleAlias holds the validated configuration of a whitelisted simple
// Antigravity launcher alias. Any alias outside the strict whitelist sets
// complex = true so callers fail closed without guessing shell semantics.
type agySimpleAlias struct {
	shellHome string
	childHome string
	cwd       string
	childEnv  map[string]string
	complex   bool
}

func (sa agySimpleAlias) envValue(key string, includeOS bool) (value string, fromAlias bool) {
	if v, ok := sa.childEnv[key]; ok {
		return v, true
	}
	if includeOS {
		return os.Getenv(key), false
	}
	return "", false
}

func agyArgWordsSafe(argWords []shWord) bool {
	for i, w := range argWords {
		if w.expandShell || w.unquotedRedir {
			return false
		}
		if shellOnly(w.text) {
			isInlineSettingsJSON := false
			if w.literalShell {
				if f, v, ok := strings.Cut(w.text, "="); ok && f == "--settings" && strings.HasPrefix(strings.TrimSpace(v), "{") {
					isInlineSettingsJSON = true
				} else if i > 0 && argWords[i-1].text == "--settings" && strings.HasPrefix(strings.TrimSpace(w.text), "{") {
					isInlineSettingsJSON = true
				}
			}
			if !isInlineSettingsJSON {
				return false
			}
		}
	}
	return true
}

// evalAgySimpleAlias validates an Antigravity alias against the minimal,
// provably safe whitelist:
//   - bare `agy` (or no-flag wrapper such as `command agy` / `exec agy`)
//   - optional single `export HOME=<literal>; agy ...` OR optional single
//     command-prefix assignment `KEY=<literal> agy ...` where KEY is either an
//     explicitly modeled Antigravity/Google key or a harmless CLI-tuning key
//     unrelated to auth/credentials/config paths/proxy/TLS/endpoints/loaders
//   - literal arguments only (no variable/command expansion, no redirections,
//     no `cd`, no `env`, no multi-prefix chains, no `..`, no symlink relative paths)
func evalAgySimpleAlias(a *LauncherAlias, serverHome, cwd string) agySimpleAlias {
	sa := agySimpleAlias{
		shellHome: serverHome,
		childHome: serverHome,
		cwd:       cwd,
		childEnv:  map[string]string{},
	}
	if a == nil {
		return sa
	}
	if a.rawShell == nil {
		// Synthetic LauncherAlias constructed without parseLauncher.
		nonProxy := 0
		for k, v := range a.rawEnv {
			if agyProxyEnvKey(k) {
				if !validAgyProxyEnvValue(k, v) {
					sa.complex = true
					return sa
				}
				sa.childEnv[k] = v
				continue
			}
			nonProxy++
			if nonProxy > 1 || !agyPrefixEnvKeyAllowed(k) || shellOnly(v) {
				sa.complex = true
				return sa
			}
			if k == "HOME" {
				h, ok := resolveSimpleHomeLiteral(v, false, serverHome)
				if !ok {
					sa.complex = true
					return sa
				}
				sa.childHome = h
				sa.childEnv["HOME"] = h
			} else {
				if strings.HasPrefix(v, "~") {
					sa.complex = true
					return sa
				}
				sa.childEnv[k] = v
			}
		}
		return sa
	}

	ctx := a.rawShell
	if ctx.usedEnv || ctx.usedWrapperFlag || ctx.nonSemiOp || ctx.hasTrailing || ctx.uncertain {
		sa.complex = true
		return sa
	}
	if !agyArgWordsSafe(ctx.argWords) {
		sa.complex = true
		return sa
	}

	exportHomeSet := false
	for _, step := range ctx.steps {
		if step.kind != aliasStepExport || len(step.args) == 0 {
			sa.complex = true
			return sa
		}
		for _, w := range step.args {
			k, v, hasEq := strings.Cut(w.text, "=")
			if !hasEq || w.literalShell || w.expandShell || w.unquotedRedir {
				sa.complex = true
				return sa
			}
			if k == "HOME" {
				if exportHomeSet || len(ctx.steps) != 1 || len(step.args) != 1 || len(ctx.prefixOps) != 0 {
					sa.complex = true
					return sa
				}
				h, ok := resolveSimpleHomeLiteral(v, w.valQuotedLead || w.quotedBeforeEq, serverHome)
				if !ok {
					sa.complex = true
					return sa
				}
				exportHomeSet = true
				sa.shellHome = h
				sa.childHome = h
				sa.childEnv["HOME"] = h
			} else if agyProxyEnvKey(k) {
				if w.quotedBeforeEq || !validAgyProxyEnvValue(k, v) {
					sa.complex = true
					return sa
				}
				sa.childEnv[k] = v
			} else {
				sa.complex = true
				return sa
			}
		}
	}

	nonProxyPrefix := 0
	for _, op := range ctx.prefixOps {
		if op.kind != aliasPrefixAssign || op.afterWrapper || op.word.quotedBeforeEq || op.word.literalShell || op.word.expandShell || op.word.unquotedRedir {
			sa.complex = true
			return sa
		}
		k, v, hasEq := strings.Cut(op.word.text, "=")
		if !hasEq {
			sa.complex = true
			return sa
		}
		if agyProxyEnvKey(k) {
			if !validAgyProxyEnvValue(k, v) {
				sa.complex = true
				return sa
			}
			sa.childEnv[k] = v
			continue
		}
		nonProxyPrefix++
		if nonProxyPrefix > 1 || !agyPrefixEnvKeyAllowed(k) || shellOnly(v) {
			sa.complex = true
			return sa
		}
		if k == "HOME" {
			if exportHomeSet {
				sa.complex = true
				return sa
			}
			h, ok := resolveSimpleHomeLiteral(v, op.word.valQuotedLead, serverHome)
			if !ok {
				sa.complex = true
				return sa
			}
			sa.childHome = h
			sa.childEnv["HOME"] = h
		} else {
			if strings.HasPrefix(v, "~") {
				sa.complex = true
				return sa
			}
			sa.childEnv[k] = v
		}
	}
	return sa
}

// evalAgyAliasDisplay resolves an Antigravity alias for UI model display
// (aliasRuns) only. It accepts everything evalAgySimpleAlias accepts plus
// ordinary `env` wrapper aliases with literal assignments (e.g. `env agy
// --settings ...`, `env HOME=... agy`), while keeping router quota probing on
// the stricter evalAgySimpleAlias whitelist.
func evalAgyAliasDisplay(a *LauncherAlias, serverHome string) agySimpleAlias {
	sa := evalAgySimpleAlias(a, serverHome, "")
	if !sa.complex || a == nil || a.rawShell == nil {
		return sa
	}
	ctx := a.rawShell
	if !ctx.usedEnv || ctx.usedWrapperFlag || ctx.nonSemiOp || ctx.hasTrailing || ctx.uncertain {
		return sa
	}
	if !agyArgWordsSafe(ctx.argWords) {
		return sa
	}
	disp := agySimpleAlias{
		shellHome: serverHome,
		childHome: serverHome,
		childEnv:  map[string]string{},
	}
	switch len(ctx.steps) {
	case 0:
	case 1:
		step := ctx.steps[0]
		if step.kind != aliasStepExport || len(step.args) != 1 {
			return sa
		}
		w := step.args[0]
		k, v, hasEq := strings.Cut(w.text, "=")
		if !hasEq || k != "HOME" || w.literalShell || w.expandShell {
			return sa
		}
		h, ok := resolveSimpleHomeLiteral(v, w.valQuotedLead, serverHome)
		if !ok {
			return sa
		}
		disp.shellHome = h
		disp.childHome = h
		disp.childEnv["HOME"] = h
	default:
		return sa
	}
	for _, op := range ctx.prefixOps {
		switch op.kind {
		case aliasPrefixEnvClear:
			disp.childHome = ""
			delete(disp.childEnv, "HOME")
		case aliasPrefixEnvUnset:
			if op.word.text == "HOME" {
				disp.childHome = ""
				delete(disp.childEnv, "HOME")
			}
		case aliasPrefixAssign:
			if op.word.expandShell {
				return sa
			}
			k, v, hasEq := strings.Cut(op.word.text, "=")
			if !hasEq {
				return sa
			}
			if k == "HOME" {
				if op.word.literalShell {
					return sa
				}
				h, ok := resolveSimpleHomeLiteral(v, op.word.valQuotedLead, disp.shellHome)
				if !ok {
					return sa
				}
				disp.childHome = h
				disp.childEnv["HOME"] = h
			}
		default:
			return sa
		}
	}
	if disp.childHome == "" {
		disp.complex = true
	}
	return disp
}

func agySimpleUnsupported(sa agySimpleAlias, includeOS bool) bool {
	if sa.complex {
		return false
	}
	val := func(key string) string {
		v, _ := sa.envValue(key, includeOS)
		return v
	}
	return strings.EqualFold(val("GOOGLE_GENAI_USE_VERTEXAI"), "true") ||
		val("GOOGLE_CLOUD_PROJECT") != "" ||
		val("GOOGLE_GEMINI_BASE_URL") != "" ||
		val("GOOGLE_GENAI_BASE_URL") != ""
}

func agyEnvUnsupported(a *LauncherAlias, includeOS bool) bool {
	sa := evalAgySimpleAlias(a, "", "")
	return agySimpleUnsupported(sa, includeOS)
}

func agyModelPool(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return "gemini"
	}
	if strings.HasPrefix(m, "gemini") || strings.Contains(m, "orchestrator") ||
		strings.Contains(m, "neon") || strings.Contains(m, "carbon") ||
		strings.Contains(m, "helium") || strings.Contains(m, "hydrogen") {
		return "gemini"
	}
	if strings.HasPrefix(m, "claude") || strings.HasPrefix(m, "gpt") ||
		strings.Contains(m, "opus") || strings.Contains(m, "sonnet") ||
		strings.Contains(m, "haiku") || strings.Contains(m, "3p") ||
		strings.Contains(m, "partner") {
		return "partner"
	}
	return ""
}

type agyLaunchConfig struct {
	home        string
	settingsArg string
	model       string
	provider    string
	pool        string
	cwd         string
	childEnv    map[string]string
}

func readAgySettingsFile(path string) (model, provider string, found bool, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	var cfg struct {
		Model         string `json:"model"`
		ModelProvider string `json:"modelProvider"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return "", "", true, err
	}
	return strings.TrimSpace(cfg.Model), strings.TrimSpace(cfg.ModelProvider), true, nil
}

func extractAgySettingsWord(args []string, argWords []shWord) (valWord shWord, inline, found, duplicate bool) {
	wordAt := func(idx int) shWord {
		if idx < len(argWords) {
			return argWords[idx]
		}
		return shWord{text: args[idx]}
	}
	count := 0
	for i := 0; i < len(args); i++ {
		w := args[i]
		if f, v, ok := strings.Cut(w, "="); ok && f == "--settings" {
			sw := wordAt(i)
			valWord = shWord{text: v, quotedLead: sw.valQuotedLead, literalShell: sw.literalShell, expandShell: sw.expandShell}
			inline, found = true, true
			count++
			continue
		}
		if w == "--settings" && i+1 < len(args) {
			valWord = wordAt(i + 1)
			inline, found = false, true
			count++
			i++
		}
	}
	return valWord, inline, found, count > 1
}

// resolveAgySimpleSettings resolves a whitelisted literal --settings argument:
// inline JSON, explicit absolute path without `..`, unquoted separate-word
// `~/...` without `..`, or a simple non-symlink relative path in Router's cwd.
func resolveAgySimpleSettings(valWord shWord, inline bool, sa agySimpleAlias) (resolved string, isInlineJSON bool, err error) {
	val := valWord.text
	if strings.TrimSpace(val) == "" || valWord.expandShell {
		return "", false, errAgyComplexAlias
	}
	if shellOnly(val) {
		if valWord.literalShell && strings.HasPrefix(strings.TrimSpace(val), "{") {
			return val, true, nil
		}
		return "", false, errAgyComplexAlias
	}
	if strings.HasPrefix(strings.TrimSpace(val), "{") {
		return val, true, nil
	}
	if val == "~" || strings.HasPrefix(val, "~/") {
		if inline || valWord.quotedLead || sa.shellHome == "" || hasDotDotSegment(val) {
			return "", false, errAgyComplexAlias
		}
		return expandTilde(val, sa.shellHome), false, nil
	}
	if strings.HasPrefix(val, "~") || hasDotDotSegment(val) {
		return "", false, errAgyComplexAlias
	}
	if filepath.IsAbs(val) {
		return val, false, nil
	}
	if sa.cwd == "" {
		return "", false, errAgyComplexAlias
	}
	cur := sa.cwd
	for _, comp := range strings.Split(filepath.ToSlash(val), "/") {
		if comp == "" || comp == "." {
			continue
		}
		cur = filepath.Join(cur, comp)
		if fi, statErr := os.Lstat(cur); statErr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", false, errAgyComplexAlias
		}
	}
	return filepath.Join(sa.cwd, val), false, nil
}

func readAgySettingsOverlay(childHome, resolvedSettings string, isInlineJSON bool, variants []ModelOpt) (model, provider, settingsArg string, err error) {
	basePath := filepath.Join(agyRoot(childHome), "settings.json")
	model, provider, _, err = readAgySettingsFile(basePath)
	if err != nil {
		return "", "", "", errors.New("无法读取 Antigravity 启动设置")
	}
	if resolvedSettings != "" {
		var b []byte
		if isInlineJSON {
			b = []byte(resolvedSettings)
			settingsArg = resolvedSettings
		} else {
			b, err = os.ReadFile(resolvedSettings)
			if err != nil {
				return "", "", "", errors.New("无法读取 Antigravity 启动设置")
			}
			settingsArg = resolvedSettings
		}
		var ov struct {
			Model         string `json:"model"`
			ModelProvider string `json:"modelProvider"`
		}
		if err := json.Unmarshal(b, &ov); err != nil {
			return "", "", "", errors.New("无法读取 Antigravity 启动设置")
		}
		if m := strings.TrimSpace(ov.Model); m != "" {
			model = m
		}
		if p := strings.TrimSpace(ov.ModelProvider); p != "" {
			provider = p
		}
	}
	if model != "" {
		for _, v := range variants {
			if v.Label == model || v.ID == model {
				model = v.ID
				break
			}
		}
	}
	return model, provider, settingsArg, nil
}

func (s *Server) resolveAgyLaunchConfig(target routerTargetRef, rawArgs []string, a *LauncherAlias, sa agySimpleAlias) (agyLaunchConfig, error) {
	if sa.complex || strings.TrimSpace(sa.childHome) == "" {
		return agyLaunchConfig{}, errAgyComplexAlias
	}
	var argWords []shWord
	if a != nil && a.rawShell != nil {
		argWords = a.rawShell.argWords
	}
	var resolvedSettings string
	var isInlineJSON bool
	valWord, inline, found, dup := extractAgySettingsWord(rawArgs, argWords)
	if dup {
		return agyLaunchConfig{}, errAgyComplexAlias
	}
	if found {
		var err error
		resolvedSettings, isInlineJSON, err = resolveAgySimpleSettings(valWord, inline, sa)
		if err != nil {
			return agyLaunchConfig{}, err
		}
	}
	settingsModel, provider, settingsArg, err := readAgySettingsOverlay(sa.childHome, resolvedSettings, isInlineJSON, agyKnownVariants())
	if err != nil {
		return agyLaunchConfig{}, err
	}
	model := target.Model
	if model == "" {
		if flagModel, _ := launchFlags("agy", rawArgs); flagModel != "" {
			if shellOnly(flagModel) {
				return agyLaunchConfig{}, errAgyComplexAlias
			}
			model = flagModel
		}
	}
	if model == "" {
		model = settingsModel
	}
	model, _ = agySplit(model)
	pool := "gemini"
	if model != "" {
		pool = agyModelPool(model)
	}
	return agyLaunchConfig{
		home:        sa.childHome,
		settingsArg: settingsArg,
		model:       model,
		provider:    provider,
		pool:        pool,
		cwd:         sa.cwd,
		childEnv:    sa.childEnv,
	}, nil
}

func (s *Server) probeRouterGemini(ctx context.Context, bin string, target routerTargetRef, rawArgs []string, a *LauncherAlias, cwd string) routerQuotaProbe {
	sa := evalAgySimpleAlias(a, s.home, cwd)
	if sa.complex {
		return routerQuotaProbe{Status: probeError, Reason: agyComplexAliasReason, ReasonCode: agyComplexAliasReasonCode}
	}
	// Vertex AI, Google Cloud Project, and custom Gemini gateways do not expose
	// an isolated zero-side-effect quota probe; let callers skip probing on restore.
	if agySimpleUnsupported(sa, true) {
		return routerQuotaProbe{Status: probeUnsupported}
	}

	cfg, err := s.resolveAgyLaunchConfig(target, rawArgs, a, sa)
	if err != nil {
		code := ""
		if errors.Is(err, errAgyComplexAlias) {
			code = agyComplexAliasReasonCode
		}
		return routerQuotaProbe{Status: probeError, Reason: err.Error(), ReasonCode: code}
	}

	googleKey, googleFromAlias := sa.envValue("GOOGLE_API_KEY", true)
	geminiKey, geminiFromAlias := sa.envValue("GEMINI_API_KEY", true)
	apiKey := orStr(googleKey, geminiKey)
	fromAlias := (googleKey != "" && googleFromAlias) || (googleKey == "" && geminiKey != "" && geminiFromAlias)

	switch {
	case strings.EqualFold(cfg.provider, "gemini"):
		if apiKey == "" {
			return routerQuotaProbe{Status: probeError, Reason: "找不到 Antigravity 所需的 API Key"}
		}
		return probeGeminiModel(ctx, cfg.model, apiKey, agyHTTPProxyEnv(ctx, cfg.home, cfg.childEnv))
	case cfg.provider != "":
		return routerQuotaProbe{Status: probeUnsupported}
	case fromAlias && apiKey != "":
		return probeGeminiModel(ctx, cfg.model, apiKey, agyHTTPProxyEnv(ctx, cfg.home, cfg.childEnv))
	default:
		if cfg.pool == "" {
			return routerQuotaProbe{Status: probeError, Reason: "无法确认当前 Antigravity 模型所属额度池"}
		}
		return s.probeRouterAgyOAuth(ctx, bin, cfg)
	}
}

func probeGeminiModel(ctx context.Context, model, apiKey string, proxyEnv map[string]string) routerQuotaProbe {
	if !routerProbeGeminiModel.MatchString(model) {
		return routerQuotaProbe{Status: probeError, Reason: "此 Antigravity 模型无法通过 Gemini API 试探"}
	}
	client := subUsageHTTPClientWithProxyFn(routerProbeTimeout, agyProxySelector(proxyEnv))
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return probeGeminiInference(ctx, client, model, apiKey, time.Now())
}

type agyUsageCLIBucket struct {
	ID                string          `json:"id"`
	BucketID          string          `json:"bucketId"`
	Name              string          `json:"name"`
	DisplayName       string          `json:"displayName"`
	Window            string          `json:"window"`
	RemainingFraction json.RawMessage `json:"remaining_fraction"`
	RemainingCamel    json.RawMessage `json:"remainingFraction"`
	ResetTime         string          `json:"reset_time"`
	ResetCamel        string          `json:"resetTime"`
	Disabled          bool            `json:"disabled"`
}

func (b agyUsageCLIBucket) rawRemaining() json.RawMessage {
	if len(bytes.TrimSpace(b.RemainingFraction)) > 0 {
		return b.RemainingFraction
	}
	return b.RemainingCamel
}

type agyUsageCLIGroup struct {
	Name        string              `json:"name"`
	DisplayName string              `json:"displayName"`
	Description string              `json:"description"`
	Buckets     []agyUsageCLIBucket `json:"buckets"`
}

type agyUsageCLIEnvelope struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Command *struct {
		Name string `json:"name"`
		Data *struct {
			Groups *[]agyUsageCLIGroup `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAgyUsageOutput(raw []byte) (*agyUsageCLIEnvelope, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	var env agyUsageCLIEnvelope
	if json.Unmarshal(trimmed, &env) == nil && (env.Status != "" || env.Command != nil) {
		return &env, true
	}
	lines := strings.Split(string(trimmed), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var cand agyUsageCLIEnvelope
		if json.Unmarshal([]byte(line), &cand) == nil && (cand.Status != "" || cand.Command != nil) {
			return &cand, true
		}
	}
	return nil, false
}

func agyUsageEnvelopeToSummary(env *agyUsageCLIEnvelope) agyQuotaSummaryResp {
	var sr agyQuotaSummaryResp
	if env == nil || env.Command == nil || env.Command.Data == nil || env.Command.Data.Groups == nil {
		return sr
	}
	for _, g := range *env.Command.Data.Groups {
		sg := struct {
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
			Buckets     []struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			} `json:"buckets"`
		}{
			DisplayName: orStr(g.Name, g.DisplayName),
			Description: g.Description,
		}
		for _, b := range g.Buckets {
			var rem *float64
			if val, _, ok := parseAgyRawFraction(b.rawRemaining()); ok {
				v := val
				rem = &v
			}
			sg.Buckets = append(sg.Buckets, struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			}{
				BucketID:          orStr(b.ID, b.BucketID),
				DisplayName:       orStr(b.Name, b.DisplayName),
				Window:            b.Window,
				RemainingFraction: rem,
				ResetTime:         orStr(b.ResetTime, b.ResetCamel),
				Disabled:          b.Disabled,
			})
		}
		sr.Groups = append(sr.Groups, sg)
	}
	return sr
}

// inspectAgyUsagePoolIncomplete checks whether the raw `agy usage --json`
// payload omitted expected structure or contains any non-disabled bucket for
// the target pool (or an unrecognized pool) whose remaining fraction or window
// type could not be parsed.
func inspectAgyUsagePoolIncomplete(env *agyUsageCLIEnvelope, pool string) bool {
	if env == nil || env.Command == nil || env.Command.Data == nil || env.Command.Data.Groups == nil {
		return true
	}
	if env.Command.Name != "" && !strings.EqualFold(env.Command.Name, "usage") {
		return true
	}
	groups := *env.Command.Data.Groups
	if len(groups) == 0 {
		return true
	}
	for _, g := range groups {
		gText := strings.ToLower(strings.TrimSpace(orStr(g.Name, g.DisplayName) + " " + g.Description))
		for _, b := range g.Buckets {
			if b.Disabled {
				continue
			}
			bid := strings.ToLower(strings.TrimSpace(orStr(b.ID, b.BucketID)))
			var scopedModel string
			switch {
			case strings.Contains(bid, "gemini") || strings.Contains(gText, "gemini"):
				scopedModel = "gemini"
			case strings.Contains(bid, "3p") || strings.Contains(bid, "partner") || strings.Contains(gText, "claude") || strings.Contains(gText, "gpt") || strings.Contains(gText, "partner"):
				scopedModel = "partner"
			}
			if scopedModel != "" && scopedModel != pool {
				continue
			}
			if _, _, ok := parseAgyRawFraction(b.rawRemaining()); !ok {
				return true
			}
			wStr := strings.ToLower(strings.TrimSpace(b.Window))
			bText := bid + " " + strings.ToLower(strings.TrimSpace(orStr(b.Name, b.DisplayName)))
			is5h := wStr == "5h" || wStr == "five_hour" || strings.Contains(bText, "5h") || strings.Contains(bText, "five hour")
			isWeekly := wStr == "weekly" || wStr == "week" || wStr == "7d" || strings.Contains(bText, "weekly") || strings.Contains(bText, "7d")
			if !is5h && !isWeekly {
				return true
			}
		}
	}
	return false
}

func isAgyLegacyUsageError(diagnostics string) bool {
	lower := strings.ToLower(diagnostics)
	return strings.Contains(lower, `unexpected argument "usage"`) ||
		strings.Contains(lower, "unknown command") ||
		strings.Contains(lower, "unknown subcommand") ||
		strings.Contains(lower, "unrecognized command") ||
		strings.Contains(lower, "flag provided but not defined") ||
		strings.Contains(lower, "flags provided but not defined") ||
		strings.Contains(lower, "unknown flag")
}

func isAgyAuthError(diagnostics string) bool {
	lower := strings.ToLower(diagnostics)
	code, _ := extractExplicitHTTPStatus(diagnostics)
	return code == http.StatusUnauthorized || code == http.StatusForbidden ||
		strings.Contains(lower, "not logged in") ||
		strings.Contains(lower, "authentication required") ||
		strings.Contains(lower, "unauthenticated") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "login required")
}

func evaluateAgyQuotaWindows(wins []subUsageWindow, pool string, now time.Time, rawIncomplete bool) routerQuotaProbe {
	want5h := pool + "_five_hour"
	wantWeekly := pool + "_weekly"
	var has5h, hasWeekly, limited bool
	var latestReset time.Time
	var latestKind string
	for _, w := range wins {
		if w.Stale {
			continue
		}
		if w.Scope != "" && (w.Scope != "model" || (pool != "" && w.ScopedModel != pool)) {
			continue
		}
		switch w.Kind {
		case want5h:
			has5h = true
		case wantWeekly:
			hasWeekly = true
		}
		if w.UsedPercent < 99 {
			continue
		}
		resetAt, hasReset := parseSubTime(w.ResetsAt)
		if hasReset && !resetAt.After(now) {
			continue
		}
		limited = true
		if hasReset && !resetAt.Before(latestReset) {
			latestReset, latestKind = resetAt, w.Kind
		} else if latestKind == "" {
			latestKind = w.Kind
		}
	}
	if limited {
		return routerQuotaProbe{
			Status:          probeLimited,
			Reason:          "该通道仍受额度限制",
			ResetAt:         latestReset,
			ResetWindowKind: latestKind,
			Source:          "subusage_window",
		}
	}
	if rawIncomplete || !has5h || !hasWeekly {
		return routerQuotaProbe{
			Status: probeError,
			Reason: "无法确认 Antigravity 额度，返回数据不完整",
		}
	}
	return routerQuotaProbe{Status: probeHealthy}
}

func (s *Server) probeRouterAgyOAuth(ctx context.Context, bin string, cfg agyLaunchConfig) routerQuotaProbe {
	now := time.Now()
	args := make([]string, 0, 4)
	if cfg.settingsArg != "" {
		args = append(args, "--settings", cfg.settingsArg)
	}
	args = append(args, "usage", "--json")
	cmd := exec.CommandContext(ctx, bin, args...)
	probeEnv := buildAgyProbeEnv(ctx, runtime.GOOS, cfg.home, asideEnv(os.Environ()), cfg.childEnv, nil)
	if cfg.home != "" && cfg.home != s.home {
		probeEnv = setEnvKV(probeEnv, "HOME", cfg.home)
	}
	// Apply probe protection after merging alias env so no alias assignment
	// can override it.
	cmd.Env = setEnvKV(probeEnv, "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	if cfg.cwd != "" {
		if info, err := os.Stat(cfg.cwd); err == nil && info.IsDir() {
			cmd.Dir = cfg.cwd
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	var stdout, stderr cappedBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var err error
	if err = cmd.Start(); err == nil {
		pgid := cmd.Process.Pid
		defer func() {
			if pgid > 0 {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}()
		err = cmd.Wait()
	}
	if ctx.Err() != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时"}
	}

	if env, ok := parseAgyUsageOutput([]byte(stdout.String())); ok {
		if err == nil && (env.Status == "" || strings.EqualFold(env.Status, "SUCCESS")) {
			if env.Command == nil || env.Command.Data == nil {
				return routerQuotaProbe{Status: probeError, Reason: "无法确认 Antigravity 额度，返回数据不完整"}
			}
			rawIncomplete := inspectAgyUsagePoolIncomplete(env, cfg.pool)
			wins := parseAgyQuotaSummary(agyUsageEnvelopeToSummary(env), now.UTC().Format(time.RFC3339))
			return evaluateAgyQuotaWindows(wins, cfg.pool, now, rawIncomplete)
		}
		if env.Error != "" {
			if isAgyAuthError(env.Error) {
				return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
			}
			return routerQuotaProbe{Status: probeError, Reason: "无法获取 Antigravity 额度，请检查网络或稍后重试"}
		}
	}

	diagnostics := stderr.String() + "\n" + stdout.String()
	if err != nil && isAgyLegacyUsageError(diagnostics) {
		return s.probeRouterAgySubUsage(ctx, cfg.home, cfg.pool, now, agyHTTPProxyEnv(ctx, cfg.home, cfg.childEnv))
	}
	if isAgyAuthError(diagnostics) {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	if code, _ := extractExplicitHTTPStatus(diagnostics); code == http.StatusTooManyRequests || classifyRouterQuotaError(diagnostics) != quotaNone {
		reset, _ := extractQuotaResetHint(diagnostics, now)
		return routerQuotaProbe{Status: probeLimited, Reason: "该通道仍受额度限制", ResetAt: reset}
	}
	return routerQuotaProbe{Status: probeError, Reason: "无法获取 Antigravity 额度，请检查网络或稍后重试"}
}

func (s *Server) probeRouterAgySubUsage(ctx context.Context, home, pool string, now time.Time, proxyEnv map[string]string) routerQuotaProbe {
	col := s.localSubUsageCollector()
	probeHome := home
	if probeHome == "" {
		probeHome = col.home
	}
	probeCol := newSubUsageCollector(probeHome, col.sysmon)
	probeCol.agyURLs = append([]string(nil), col.agyURLs...)
	probeCol.client = col.client
	if len(proxyEnv) > 0 && col.client != nil {
		// Only override client transport when col.client is using the default
		// transport (tests inject custom httptest transports on col.client).
		if tr, ok := col.client.Transport.(*http.Transport); ok && sameFuncPtr(tr.Proxy, subUsageProxyFunc) {
			probeCol.client = subUsageHTTPClientWithProxyFn(routerProbeTimeout, agyProxySelector(proxyEnv))
		}
	}
	probeCol.now = col.now
	probeCol.readKeychainMetaFn = col.readKeychainMetaFn
	probeCol.readKeychainSecretFn = col.readKeychainSecretFn
	probeCol.readKeychainMetaStatusFn = col.readKeychainMetaStatusFn
	probeCol.readKeychainSecretStatusFn = col.readKeychainSecretStatusFn
	probeCol.agyStrictModels = true
	res := probeCol.probeAntigravity(ctx, now, "")
	if ctx.Err() != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时"}
	}
	if res.RateLimit {
		return routerQuotaProbe{Status: probeError, Reason: "用量接口请求频率受限，请稍后重试"}
	}
	if res.Skip {
		return routerQuotaProbe{Status: probeError, Reason: "未返回 Antigravity 额度信息，无法确认是否已恢复"}
	}
	if res.AuthFailed || res.Account == nil || res.Account.Status == "expired" {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	if res.Account.Status == "error" {
		return routerQuotaProbe{Status: probeError, Reason: orStr(res.Account.Error, "无法获取 Antigravity 额度，请检查网络或稍后重试")}
	}
	rawIncomplete := res.invalidPools[pool] || res.invalidPools["*"]
	return evaluateAgyQuotaWindows(res.Account.Windows, pool, now, rawIncomplete)
}

func probeGeminiInference(ctx context.Context, client *http.Client, model, apiKey string, now time.Time) routerQuotaProbe {
	const body = `{"contents":[{"role":"user","parts":[{"text":"` + routerProbePrompt + `"}]}],"generationConfig":{"maxOutputTokens":1},"toolConfig":{"functionCallingConfig":{"mode":"NONE"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, routerGeminiAPI+model+":generateContent", strings.NewReader(body))
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "无法构造额度试探"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)
	resp, err := client.Do(req)
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "额度试探超时或网络不可达"}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "无法读取额度试探结果"}
	}
	if resp.StatusCode == http.StatusOK {
		var result struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(data, &result) == nil {
			for _, item := range result.Candidates {
				for _, part := range item.Content.Parts {
					if !part.Thought && strings.TrimSpace(part.Text) != "" {
						return routerQuotaProbe{Status: probeHealthy}
					}
				}
			}
		}
		return routerQuotaProbe{Status: probeError, Reason: "模型未返回有效响应"}
	}
	detail := "HTTP " + strconv.Itoa(resp.StatusCode) + " " + string(bytes.TrimSpace(data))
	return routerQuotaProbeResult("agy", "", detail, errors.New("Gemini inference rejected"), now)
}
