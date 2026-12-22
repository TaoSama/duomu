package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var routerProbeGeminiModel = regexp.MustCompile(`^gemini-[a-z0-9][a-z0-9.-]*$`)

const routerGeminiAPI = "https://generativelanguage.googleapis.com/v1beta/models/"

func agyEnvValue(a *LauncherAlias, key string, includeOS bool) (value string, fromAlias bool) {
	if a != nil {
		if raw, configured := a.rawEnv[key]; configured {
			if expanded, ok := routerProbeLauncherValue(raw, a.rawEnv); ok {
				return expanded, true
			}
			if !shellOnly(raw) {
				return raw, true
			}
			if strings.HasPrefix(raw, "$") && !strings.HasPrefix(raw, "$(") {
				return os.ExpandEnv(raw), true
			}
			return "", true
		}
	}
	if includeOS {
		return os.Getenv(key), false
	}
	return "", false
}

func agyEnvHasUnresolvable(a *LauncherAlias, keys ...string) bool {
	if a == nil {
		return false
	}
	for _, key := range keys {
		raw, configured := a.rawEnv[key]
		if !configured || !shellOnly(raw) {
			continue
		}
		if _, ok := routerProbeLauncherValue(raw, a.rawEnv); !ok {
			if strings.HasPrefix(raw, "$") && !strings.HasPrefix(raw, "$(") {
				// Plain $VAR reference that is simply unset in environment.
				ref := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(raw, "$"), "{"), "}")
				if routerProbeEnvName.MatchString(ref) {
					continue
				}
			}
			return true
		}
	}
	return false
}

func agyEnvUnsupported(a *LauncherAlias, includeOS bool) bool {
	val := func(key string) string {
		v, _ := agyEnvValue(a, key, includeOS)
		return v
	}
	return strings.EqualFold(val("GOOGLE_GENAI_USE_VERTEXAI"), "true") ||
		val("GOOGLE_CLOUD_PROJECT") != "" ||
		val("GOOGLE_GEMINI_BASE_URL") != "" ||
		val("GOOGLE_GENAI_BASE_URL") != ""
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

func extractAgySettingsFlag(args []string, quoted []bool) (val string, inline, leadQuoted, found bool) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if f, v, ok := strings.Cut(w, "="); ok && f == "--settings" {
			val, inline, leadQuoted, found = v, true, false, true
			continue
		}
		if w == "--settings" && i+1 < len(args) {
			q := i+1 < len(quoted) && quoted[i+1]
			val, inline, leadQuoted, found = args[i+1], false, q, true
			i++
		}
	}
	return val, inline, leadQuoted, found
}

// resolveAgySettingsPath resolves an Antigravity --settings argument the same
// way a POSIX shell + agy process does: unquoted separate-word ~/... expands
// against the shell's HOME (before prefix HOME= assignments), relative paths
// resolve against the Router's working directory, and ambiguous forms (quoted
// tilde, inline =~/, ~user, shell expressions, or relative path without cwd)
// fail closed.
func resolveAgySettingsPath(val string, inline, leadQuoted bool, shellHome, cwd string) (resolved string, isInlineJSON bool, err error) {
	if strings.HasPrefix(strings.TrimSpace(val), "{") {
		return val, true, nil
	}
	if shellOnly(val) {
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	if val == "~" || strings.HasPrefix(val, "~/") {
		if inline || leadQuoted || shellHome == "" {
			return "", false, errors.New("无法确认启动别名的额度试探配置")
		}
		return expandTilde(val, shellHome), false, nil
	}
	if strings.HasPrefix(val, "~") {
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	if filepath.IsAbs(val) {
		return filepath.Clean(val), false, nil
	}
	if cwd == "" {
		return "", false, errors.New("无法确认启动别名的额度试探配置")
	}
	return filepath.Join(cwd, val), false, nil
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

func (s *Server) resolveAgyLaunchConfig(target routerTargetRef, rawArgs []string, a *LauncherAlias, cwd string) (agyLaunchConfig, error) {
	var aliasEnv map[string]string
	var rawQuoted []bool
	childHome := s.home
	shellHome := s.home
	if a != nil {
		aliasEnv = a.rawEnv
		rawQuoted = a.rawQuoted
		if a.shellHomeRaw != "" {
			expanded, ok := routerProbeLauncherValue(a.shellHomeRaw, a.rawEnv)
			if !ok || strings.TrimSpace(expanded) == "" {
				return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
			}
			shellHome = expandTilde(expanded, s.home)
		}
		if rawHome, configured := a.rawEnv["HOME"]; configured {
			expanded, ok := routerProbeLauncherValue(rawHome, a.rawEnv)
			if !ok || strings.TrimSpace(expanded) == "" {
				return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
			}
			childHome = expandTilde(expanded, s.home)
		}
	}
	var resolvedSettings string
	var isInlineJSON bool
	if val, inline, leadQuoted, found := extractAgySettingsFlag(rawArgs, rawQuoted); found {
		if shellOnly(val) {
			expanded, ok := routerProbeLauncherValue(val, nil)
			if !ok || strings.TrimSpace(expanded) == "" {
				return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
			}
			val = expanded
		}
		var err error
		resolvedSettings, isInlineJSON, err = resolveAgySettingsPath(val, inline, leadQuoted, shellHome, cwd)
		if err != nil {
			return agyLaunchConfig{}, err
		}
	}
	settingsModel, provider, settingsArg, err := readAgySettingsOverlay(childHome, resolvedSettings, isInlineJSON, agyKnownVariants())
	if err != nil {
		return agyLaunchConfig{}, err
	}
	model := target.Model
	if model == "" {
		if flagModel, _ := launchFlags("agy", rawArgs); flagModel != "" {
			if shellOnly(flagModel) {
				expanded, ok := routerProbeLauncherValue(flagModel, aliasEnv)
				if !ok || strings.TrimSpace(expanded) == "" {
					return agyLaunchConfig{}, errors.New("无法确认启动别名的额度试探配置")
				}
				flagModel = expanded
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
		home:        childHome,
		settingsArg: settingsArg,
		model:       model,
		provider:    provider,
		pool:        pool,
	}, nil
}

func (s *Server) probeRouterGemini(ctx context.Context, bin string, target routerTargetRef, rawArgs []string, a *LauncherAlias, cwd string) routerQuotaProbe {
	if agyEnvHasUnresolvable(a, "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_CLOUD_PROJECT", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_BASE_URL") {
		return routerQuotaProbe{Status: probeError, Reason: "无法确认启动别名的额度试探配置"}
	}
	// Vertex AI, Google Cloud Project, and custom Gemini gateways do not expose
	// an isolated zero-side-effect quota probe; let callers skip probing on restore.
	if agyEnvUnsupported(a, true) {
		return routerQuotaProbe{Status: probeUnsupported}
	}

	cfg, err := s.resolveAgyLaunchConfig(target, rawArgs, a, cwd)
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: err.Error()}
	}

	googleKey, googleFromAlias := agyEnvValue(a, "GOOGLE_API_KEY", true)
	geminiKey, geminiFromAlias := agyEnvValue(a, "GEMINI_API_KEY", true)
	apiKey := orStr(googleKey, geminiKey)
	fromAlias := (googleKey != "" && googleFromAlias) || (googleKey == "" && geminiKey != "" && geminiFromAlias)

	switch {
	case strings.EqualFold(cfg.provider, "gemini"):
		if apiKey == "" {
			return routerQuotaProbe{Status: probeError, Reason: "找不到 Antigravity 所需的 API Key"}
		}
		return probeGeminiModel(ctx, cfg.model, apiKey)
	case cfg.provider != "":
		return routerQuotaProbe{Status: probeUnsupported}
	case fromAlias && apiKey != "":
		return probeGeminiModel(ctx, cfg.model, apiKey)
	default:
		if cfg.pool == "" {
			return routerQuotaProbe{Status: probeError, Reason: "无法确认当前 Antigravity 模型所属额度池"}
		}
		return s.probeRouterAgyOAuth(ctx, bin, cfg, a)
	}
}

func probeGeminiModel(ctx context.Context, model, apiKey string) routerQuotaProbe {
	if !routerProbeGeminiModel.MatchString(model) {
		return routerQuotaProbe{Status: probeError, Reason: "此 Antigravity 模型无法通过 Gemini API 试探"}
	}
	client := subUsageHTTPClient(routerProbeTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return probeGeminiInference(ctx, client, model, apiKey, time.Now())
}

type agyUsageCLIBucket struct {
	ID                string   `json:"id"`
	BucketID          string   `json:"bucketId"`
	Name              string   `json:"name"`
	DisplayName       string   `json:"displayName"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	RemainingCamel    *float64 `json:"remainingFraction"`
	ResetTime         string   `json:"reset_time"`
	ResetCamel        string   `json:"resetTime"`
	Disabled          bool     `json:"disabled"`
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
			rem := b.RemainingFraction
			if rem == nil {
				rem = b.RemainingCamel
			}
			if !validAgyFraction(rem) {
				rem = nil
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
			rem := b.RemainingFraction
			if rem == nil {
				rem = b.RemainingCamel
			}
			if !validAgyFraction(rem) {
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

func (s *Server) probeRouterAgyOAuth(ctx context.Context, bin string, cfg agyLaunchConfig, a *LauncherAlias) routerQuotaProbe {
	now := time.Now()
	args := make([]string, 0, 4)
	if cfg.settingsArg != "" {
		args = append(args, "--settings", cfg.settingsArg)
	}
	args = append(args, "usage", "--json")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = setEnvKV(asideEnv(os.Environ()), "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	if a != nil {
		for _, k := range slices.Sorted(maps.Keys(a.rawEnv)) {
			if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") {
				continue
			}
			if v, ok := routerProbeLauncherValue(a.rawEnv[k], a.rawEnv); ok {
				cmd.Env = setEnvKV(cmd.Env, k, expandTilde(v, s.home))
			}
		}
	}
	if cfg.home != "" && cfg.home != s.home {
		cmd.Env = setEnvKV(cmd.Env, "HOME", cfg.home)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr cappedBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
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
		return s.probeRouterAgySubUsage(ctx, cfg.home, cfg.pool, now)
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

func (s *Server) probeRouterAgySubUsage(ctx context.Context, home, pool string, now time.Time) routerQuotaProbe {
	col := s.localSubUsageCollector()
	if home != "" && home != col.home {
		alt := newSubUsageCollector(home, col.sysmon)
		alt.agyURLs = append([]string(nil), col.agyURLs...)
		alt.client = col.client
		alt.readKeychainMetaFn = col.readKeychainMetaFn
		alt.readKeychainSecretFn = col.readKeychainSecretFn
		alt.readKeychainMetaStatusFn = col.readKeychainMetaStatusFn
		alt.readKeychainSecretStatusFn = col.readKeychainSecretStatusFn
		col = alt
	}
	res := col.probeAntigravity(ctx, now, "")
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
	return evaluateAgyQuotaWindows(res.Account.Windows, pool, now, false)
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
