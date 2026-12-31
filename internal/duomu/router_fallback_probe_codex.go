package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

const (
	routerOpenAIAPI = "https://api.openai.com/v1"
	routerCodexAPI  = "https://chatgpt.com/backend-api/codex"
)

type routerProbeCodexConfig struct {
	ServiceTier string                              `toml:"service_tier"`
	Catalog     string                              `toml:"model_catalog_json"`
	Profile     string                              `toml:"profile"`
	Model       string                              `toml:"model"`
	Provider    string                              `toml:"model_provider"`
	Effort      string                              `toml:"model_reasoning_effort"`
	BaseURL     string                              `toml:"openai_base_url"`
	AuthStore   string                              `toml:"cli_auth_credentials_store"`
	Providers   map[string]routerProbeCodexProvider `toml:"model_providers"`
	Profiles    map[string]routerProbeCodexConfig   `toml:"profiles"`
}

type routerProbeCodexProvider struct {
	RequestRetries     *uint64           `toml:"request_max_retries"`
	StreamRetries      *uint64           `toml:"stream_max_retries"`
	IdleTimeout        *uint64           `toml:"stream_idle_timeout_ms"`
	Name               string            `toml:"name"`
	SupportsWebsockets *bool             `toml:"supports_websockets"`
	BaseURL            string            `toml:"base_url"`
	WireAPI            string            `toml:"wire_api"`
	KeyEnv             string            `toml:"env_key"`
	EnvHeaders         map[string]string `toml:"env_http_headers"`
	Headers            map[string]string `toml:"http_headers"`
	QueryParams        map[string]string `toml:"query_params"`
	RequiresOpenAIAuth bool              `toml:"requires_openai_auth"`
	AuthCommand        map[string]any    `toml:"auth"`
	BearerToken        string            `toml:"experimental_bearer_token"`
}

var routerProbeConfigKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var routerProbeEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (c *routerProbeCodexConfig) merge(profile routerProbeCodexConfig) {
	c.Catalog = orStr(profile.Catalog, c.Catalog)
	c.ServiceTier = orStr(profile.ServiceTier, c.ServiceTier)
	c.Model = orStr(profile.Model, c.Model)
	c.Provider = orStr(profile.Provider, c.Provider)
	c.Effort = orStr(profile.Effort, c.Effort)
	c.BaseURL = orStr(profile.BaseURL, c.BaseURL)
	c.AuthStore = orStr(profile.AuthStore, c.AuthStore)
	if len(profile.Providers) > 0 {
		ensureMap(&c.Providers)
		maps.Copy(c.Providers, profile.Providers)
	}
}

func (s *Server) probeRouterCodex(ctx context.Context, target routerTargetRef, raw []string, env, aliasEnv map[string]string) routerQuotaProbe {
	fail := func(reason string) routerQuotaProbe { return routerQuotaProbe{Status: probeError, Reason: reason} }
	root := cmp.Or(env["CODEX_HOME"], os.Getenv("CODEX_HOME"), codexRoot(s.home))
	var cfg routerProbeCodexConfig
	if _, err := readRouterProbeCodexConfig(filepath.Join(root, "config.toml"), &cfg); err != nil {
		return fail("无法读取 Codex 的额度试探配置")
	}
	if name := orStr(flagValue(raw, "-p", "--profile"), cfg.Profile); name != "" {
		if !routerProbeConfigKey.MatchString(name) {
			return fail("Codex 启动配置无效")
		}
		profile, inline := cfg.Profiles[name]
		found, err := readRouterProbeCodexConfig(filepath.Join(root, name+".config.toml"), &profile)
		if err != nil || (!found && !inline) {
			return fail("无法读取 Codex 的启动配置")
		}
		cfg.merge(profile)
	}

	// Parse only the launch routing options. Files containing instructions,
	// tools, hooks and MCP definitions are never passed to the probe.
	if err := applyRouterProbeCodexOverrides(raw, &cfg); err != nil {
		return fail("Codex 启动配置无法隔离试探")
	}
	flagModel, flagEffort := launchFlags("codex", raw)
	model, ok := routerProbeLauncherValue(cmp.Or(flagModel, target.Model, cfg.Model), aliasEnv)
	if !ok || model == "" || !modelNameRe.MatchString(model) {
		return fail("请先为 Codex 通道选择模型")
	}
	effort, ok := routerProbeLauncherValue(cmp.Or(flagEffort, target.Effort, cfg.Effort), aliasEnv)
	if !ok || !modelNameRe.MatchString(effort) {
		return fail("Codex 推理强度无效")
	}
	cfg.Provider = orStr(cfg.Provider, "openai")
	prov, custom := cfg.Providers[cfg.Provider]
	if len(prov.AuthCommand) > 0 || (cfg.Provider != "openai" && !custom) {
		return fail("该 Codex 提供方未提供可隔离的额度试探")
	}
	base := prov.BaseURL
	key := prov.BearerToken
	headers := make(http.Header)
	for header, v := range prov.Headers {
		headers.Set(header, v)
	}
	for header, name := range prov.EnvHeaders {
		if !routerProbeEnvName.MatchString(name) {
			return fail("Codex 提供方认证配置无效")
		}
		v, ok := routerProbeEnvironment(name, env, aliasEnv)
		if !ok {
			return fail("找不到 Codex 提供方所需的凭据")
		}
		headers.Set(header, v)
	}
	if prov.KeyEnv != "" {
		if !routerProbeEnvName.MatchString(prov.KeyEnv) {
			return fail("Codex 提供方认证配置无效")
		}
		v, ok := routerProbeEnvironment(prov.KeyEnv, env, aliasEnv)
		if !ok {
			return fail("找不到 Codex 提供方所需的凭据")
		}
		key = v
	}
	stream := false
	if cfg.Provider == "openai" && base == "" {
		base = cmp.Or(env["OPENAI_BASE_URL"], os.Getenv("OPENAI_BASE_URL"), cfg.BaseURL)
		key = cmp.Or(key, env["OPENAI_API_KEY"], os.Getenv("OPENAI_API_KEY"))
		if base == "" && key == "" {
			var auth *codexAuthFile
			if cfg.AuthStore != "keyring" {
				auth = readRouterProbeCodexAuth(root)
				if auth != nil {
					key = auth.APIKey
				}
			}
			if key == "" && (auth == nil || auth.Tokens == nil) && cfg.AuthStore != "file" && root == codexRoot(s.home) {
				if found, _, ok := readCodexLocalAuth(ctx, s.home); ok {
					auth = &found
				}
			}
			if key == "" && auth != nil && auth.Tokens != nil {
				expires, _, account := parseCodexAccessTokenClaims(auth.Tokens.AccessToken)
				if !expires.IsZero() && !expires.After(time.Now()) {
					return fail("Codex 登录已过期")
				}
				key, base, stream = auth.Tokens.AccessToken, routerCodexAPI, true
				headers.Set("ChatGPT-Account-ID", orStr(auth.Tokens.AccountID, account))
				headers.Set("originator", "codex_cli_rs")
			}
		}
		base = orStr(base, routerOpenAIAPI)
		if key == "" {
			return fail("找不到 Codex 提供方所需的凭据")
		}
	} else if prov.RequiresOpenAIAuth {
		// A provider-defined endpoint must never receive the separate Codex
		// subscription token. Its own explicitly configured credential is OK.
		if key == "" && headers.Get("Authorization") == "" {
			return fail("该 Codex 提供方无独立的试探凭据")
		}
	}
	if key != "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	proto := smallModelProtoOpenAIResponses
	payload := map[string]any{"model": model, "input": routerProbePrompt, "max_output_tokens": 1, "store": false, "tool_choice": "none"}
	switch prov.WireAPI {
	case "", "responses":
		if effort != "" {
			payload["reasoning"] = map[string]string{"effort": effort}
		}
		if stream {
			payload["stream"] = true
			payload["instructions"] = "Respond to the health check with one word."
		}
	case "chat", "chat_completions":
		proto = smallModelProtoOpenAIChat
		payload = map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": routerProbePrompt}},
			"max_tokens": 1,
		}
	default:
		return fail("此 Codex 提供方的推理协议无法试探")
	}
	endpoint, err := smallModelEndpointURL(base, proto)
	if err != nil {
		return fail("Codex 提供方地址无效")
	}
	if len(prov.QueryParams) != 0 {
		u, err := url.Parse(endpoint)
		if err != nil {
			return fail("Codex 提供方地址无效")
		}
		query := u.Query()
		for k, v := range prov.QueryParams {
			query.Set(k, v)
		}
		u.RawQuery = query.Encode()
		endpoint = u.String()
	}
	result := probeRouterNativeInference(ctx, endpoint, headers, payload, proto, time.Now())
	result.SuggestPool = target.AccountMode == RouterAccountSingle && (base != routerOpenAIAPI && base != routerCodexAPI)
	return result
}

func routerProbeEnvironment(name string, env, aliasEnv map[string]string) (string, bool) {
	if override, ok := env[name]; ok {
		return override, override != ""
	}
	if override, ok := aliasEnv[name]; ok {
		v, ok := routerProbeLauncherValue(override, aliasEnv)
		return v, ok && v != ""
	}
	v, ok := os.LookupEnv(name)
	return v, ok && v != ""
}

func readRouterProbeCodexAuth(root string) *codexAuthFile {
	file, err := os.Open(filepath.Join(root, "auth.json"))
	if err != nil {
		return nil
	}
	defer file.Close()
	var auth codexAuthFile
	if json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&auth) != nil {
		return nil
	}
	return &auth
}

func readRouterProbeCodexConfig(file string, into *routerProbeCodexConfig) (bool, error) {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	const maxConfigBytes = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return false, err
	}
	if len(data) > maxConfigBytes {
		return false, errors.New("Codex configuration exceeds the probe limit")
	}
	return true, toml.Unmarshal(data, into)
}

func applyRouterProbeCodexOverrides(raw []string, cfg *routerProbeCodexConfig) error {
	overrides := map[string]string{}
	for i := 0; i < len(raw); i++ {
		flag, val, inline := strings.Cut(raw[i], "=")
		if flag != "-c" && flag != "--config" {
			continue
		}
		if !inline {
			i++
			if i >= len(raw) {
				break
			}
			val = raw[i]
		}
		key, val, ok := strings.Cut(val, "=")
		if ok {
			overrides[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	if v := overrides["model_catalog_json"]; v != "" {
		cfg.Catalog = tomlString(v)
	}
	if v := overrides["service_tier"]; v != "" {
		cfg.ServiceTier = tomlString(v)
	}
	if v := overrides["model"]; v != "" {
		cfg.Model = tomlString(v)
	}
	if v := overrides["model_reasoning_effort"]; v != "" {
		cfg.Effort = tomlString(v)
	}
	if v := overrides["cli_auth_credentials_store"]; v != "" {
		cfg.AuthStore = tomlString(v)
	}
	if v := overrides["model_provider"]; v != "" {
		cfg.Provider = tomlString(v)
	}
	if v := overrides["openai_base_url"]; v != "" {
		cfg.BaseURL = tomlString(v)
	}
	name := orStr(cfg.Provider, "openai")
	prefix := "model_providers." + name
	provider := cfg.Providers[name]
	if inline, ok := overrides[prefix]; ok {
		var table struct {
			Provider routerProbeCodexProvider `toml:"provider"`
		}
		if err := decodeRouterProbeTOML(strings.NewReader("provider = "+inline), &table); err != nil {
			return err
		}
		provider = table.Provider
		ensureMap(&cfg.Providers)
		cfg.Providers[name] = provider
	}
	for key, val := range overrides {
		if field, ok := strings.CutPrefix(key, prefix+"."); ok {
			if err := decodeRouterProbeTOML(strings.NewReader(field+" = "+val), &provider); err != nil {
				// Codex treats an unquoted -c value that is not TOML as a string.
				if err := decodeRouterProbeTOML(strings.NewReader(field+" = "+strconv.Quote(val)), &provider); err != nil {
					return err
				}
			}
			ensureMap(&cfg.Providers)
			cfg.Providers[name] = provider
		}
	}
	return nil
}

func decodeRouterProbeTOML(r io.Reader, into any) error {
	return toml.NewDecoder(r).Decode(into)
}
