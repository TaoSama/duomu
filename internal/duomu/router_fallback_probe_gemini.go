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
			if strings.HasPrefix(raw, "$") {
				return os.ExpandEnv(raw), true
			}
			return raw, true
		}
	}
	if includeOS {
		return os.Getenv(key), false
	}
	return "", false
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

func agySettingsProvider(home, settings string) string {
	path := settings
	if path == "" {
		path = filepath.Join(agyRoot(home), "settings.json")
	}
	b := []byte(path)
	if !strings.HasPrefix(strings.TrimSpace(path), "{") {
		var err error
		if b, err = os.ReadFile(expandIn(home, path)); err != nil {
			return ""
		}
	}
	var cfg struct {
		ModelProvider string `json:"modelProvider"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return ""
	}
	return strings.TrimSpace(cfg.ModelProvider)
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
	return "partner"
}

func (s *Server) routerAgyModel(target routerTargetRef, rawArgs []string, a *LauncherAlias) string {
	model := target.Model
	if model == "" && a != nil {
		model = orStr(a.Runs, a.Model)
	}
	if model == "" {
		if flagModel, _ := launchFlags("agy", rawArgs); flagModel != "" {
			model = flagModel
		}
	}
	if model == "" {
		variants := agyKnownVariants()
		if settings := flagValue(rawArgs, "--settings"); settings != "" {
			model = agySettingsModel(s.home, settings, variants)
		} else {
			model = agyDefault(s.home, variants)
		}
	}
	model, _ = agySplit(model)
	return model
}

func (s *Server) probeRouterGemini(ctx context.Context, bin string, target routerTargetRef, rawArgs []string, a *LauncherAlias) routerQuotaProbe {
	// Vertex AI, Google Cloud Project, and custom Gemini gateways do not expose
	// an isolated zero-side-effect quota probe; let callers skip probing on restore.
	if agyEnvUnsupported(a, true) {
		return routerQuotaProbe{Status: probeUnsupported}
	}

	model := s.routerAgyModel(target, rawArgs, a)
	provider := agySettingsProvider(s.home, flagValue(rawArgs, "--settings"))

	googleKey, googleFromAlias := agyEnvValue(a, "GOOGLE_API_KEY", true)
	geminiKey, geminiFromAlias := agyEnvValue(a, "GEMINI_API_KEY", true)
	apiKey := orStr(googleKey, geminiKey)
	fromAlias := (googleKey != "" && googleFromAlias) || (googleKey == "" && geminiKey != "" && geminiFromAlias)

	switch {
	case strings.EqualFold(provider, "gemini"):
		if apiKey == "" {
			return routerQuotaProbe{Status: probeError, Reason: "找不到 Antigravity 所需的 API Key"}
		}
		return probeGeminiModel(ctx, model, apiKey)
	case provider != "":
		return routerQuotaProbe{Status: probeUnsupported}
	case fromAlias && apiKey != "":
		return probeGeminiModel(ctx, model, apiKey)
	default:
		return s.probeRouterAgyOAuth(ctx, bin, agyModelPool(model), a)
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

type agyUsageCLIEnvelope struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Command *struct {
		Name string `json:"name"`
		Data *struct {
			Groups []struct {
				Name        string `json:"name"`
				DisplayName string `json:"displayName"`
				Description string `json:"description"`
				Buckets     []struct {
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
				} `json:"buckets"`
			} `json:"groups"`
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
	if env == nil || env.Command == nil || env.Command.Data == nil {
		return sr
	}
	for _, g := range env.Command.Data.Groups {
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

func evaluateAgyQuotaWindows(wins []subUsageWindow, pool string, now time.Time) routerQuotaProbe {
	matched := 0
	var limited bool
	var latestReset time.Time
	var latestKind string
	for _, w := range wins {
		if w.Stale {
			continue
		}
		if w.Scope != "" && (w.Scope != "model" || (pool != "" && w.ScopedModel != pool)) {
			continue
		}
		matched++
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
	if matched == 0 {
		return routerQuotaProbe{Status: probeUnsupported}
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
	return routerQuotaProbe{Status: probeHealthy}
}

func (s *Server) probeRouterAgyOAuth(ctx context.Context, bin, pool string, a *LauncherAlias) routerQuotaProbe {
	now := time.Now()
	targetHome := s.home
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.Env = setEnvKV(asideEnv(os.Environ()), "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	if a != nil {
		for _, k := range slices.Sorted(maps.Keys(a.rawEnv)) {
			if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") {
				continue
			}
			if v, ok := routerProbeLauncherValue(a.rawEnv[k], a.rawEnv); ok {
				expanded := expandTilde(v, s.home)
				cmd.Env = setEnvKV(cmd.Env, k, expanded)
				if k == "HOME" && expanded != "" {
					targetHome = expanded
				}
			}
		}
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
		if err == nil && (env.Status == "" || strings.EqualFold(env.Status, "SUCCESS")) && env.Command != nil && env.Command.Data != nil {
			wins := parseAgyQuotaSummary(agyUsageEnvelopeToSummary(env), now.UTC().Format(time.RFC3339))
			return evaluateAgyQuotaWindows(wins, pool, now)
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
		return s.probeRouterAgySubUsage(ctx, targetHome, pool, now)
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
	if res.AuthFailed || res.Account == nil || res.Account.Status == "expired" {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	if res.Skip {
		return routerQuotaProbe{Status: probeUnsupported}
	}
	if res.Account.Status == "error" {
		return routerQuotaProbe{Status: probeError, Reason: orStr(res.Account.Error, "无法获取 Antigravity 额度，请检查网络或稍后重试")}
	}
	return evaluateAgyQuotaWindows(res.Account.Windows, pool, now)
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
