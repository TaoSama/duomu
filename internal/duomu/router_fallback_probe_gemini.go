package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var routerProbeGeminiModel = regexp.MustCompile(`^gemini-[a-z0-9][a-z0-9.-]*$`)

const routerGeminiAPI = "https://generativelanguage.googleapis.com/v1beta/models/"

func (s *Server) probeRouterGemini(ctx context.Context, target routerTargetRef, rawArgs []string, a *LauncherAlias) routerQuotaProbe {
	env := func(key string) string {
		if a != nil {
			if value, configured := a.rawEnv[key]; configured {
				if strings.HasPrefix(value, "$") {
					return os.ExpandEnv(value)
				}
				return value
			}
		}
		return os.Getenv(key)
	}
	// The Developer API can test the CLI's explicit Gemini API-key route with
	// no conversation, workspace, or tool. An OAuth, Vertex, or custom model
	// requires a different route, so it must not borrow this credential.
	apiKey := orStr(env("GOOGLE_API_KEY"), env("GEMINI_API_KEY"))
	if apiKey == "" || strings.EqualFold(env("GOOGLE_GENAI_USE_VERTEXAI"), "true") ||
		env("GOOGLE_CLOUD_PROJECT") != "" || env("GOOGLE_GEMINI_BASE_URL") != "" || env("GOOGLE_GENAI_BASE_URL") != "" {
		return routerQuotaProbe{Status: probeError, Reason: "该 Antigravity 登录方式未提供可隔离的额度试探"}
	}
	model := target.Model
	if model == "" && a != nil {
		model = a.Runs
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
	if !routerProbeGeminiModel.MatchString(model) {
		return routerQuotaProbe{Status: probeError, Reason: "此 Antigravity 模型无法通过 Gemini API 试探"}
	}
	client := subUsageHTTPClient(routerProbeTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return probeGeminiInference(ctx, client, model, apiKey, time.Now())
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
