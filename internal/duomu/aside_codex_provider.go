package duomu

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// Resolve the same profile and launch overrides for CLI and HTTP previews.
func codexLaunchConfig(chome, profile string, keep []string) (routerProbeCodexConfig, error) {
	var cfg routerProbeCodexConfig
	if _, err := readRouterProbeCodexConfig(filepath.Join(chome, "config.toml"), &cfg); err != nil {
		return routerProbeCodexConfig{}, errors.New("无法读取 Codex 配置")
	}
	profileName := cmp.Or(profile, cfg.Profile)
	if profileName != "" {
		if !routerProbeConfigKey.MatchString(profileName) {
			return routerProbeCodexConfig{}, fmt.Errorf("Codex profile 名称 %q 无效", profileName)
		}
		profile, inline := cfg.Profiles[profileName]
		found, err := readRouterProbeCodexConfig(filepath.Join(chome, profileName+".config.toml"), &profile)
		if err != nil || (!found && !inline) {
			return routerProbeCodexConfig{}, fmt.Errorf("无法读取 Codex profile %q", profileName)
		}
		cfg.merge(profile)
	}
	if err := applyRouterProbeCodexOverrides(keep, &cfg); err != nil {
		return routerProbeCodexConfig{}, errors.New("无法解析 Codex 启动覆盖参数")
	}
	return cfg, nil
}

// The one-shot CLI ignores user config. Rebuild only the selected provider,
// keeping credential references in argv and the values in the child environment.
func codexConfigProviderArgs(cfg routerProbeCodexConfig, keep []string) ([]string, []string, error) {
	var args, keys []string
	// asideAliasArgs has already normalized flags and removed non-model options.
	// Consume profile and provider overrides here so the CLI cannot load a profile
	// or forward unfiltered provider fields again.
	selector := fmt.Sprintf("model_provider=%q", cfg.Provider)
	for i := 0; i < len(keep); i++ {
		switch keep[i] {
		case "-m", "--model":
			if i+1 >= len(keep) || strings.HasPrefix(keep[i+1], "-") {
				return nil, nil, errors.New("Codex 模型参数缺少值")
			}
			args = append(args, keep[i], keep[i+1])
			i++
		case "-p", "--profile":
			i++
		case "-c", "--config":
			i++
			if i >= len(keep) {
				return nil, nil, errors.New("Codex 配置参数缺少值")
			}
			key, _, _ := strings.Cut(keep[i], "=")
			switch strings.TrimSpace(key) {
			case "model_provider":
				selector = "model_provider=" + cfg.Provider
			case codexModelKey, codexEffortKey, "model_context_window", "model_auto_compact_token_limit", "model_catalog_json":
				args = append(args, "-c", keep[i])
			}
		default:
			args = append(args, keep[i])
		}
	}
	provider := cfg.Provider
	if provider == "" || provider == "openai" {
		return args, nil, nil
	}
	if !routerProbeConfigKey.MatchString(provider) {
		return nil, nil, errors.New("Codex 提供方名称无效")
	}
	p := cfg.Providers[provider]
	if p.BearerToken != "" || len(p.AuthCommand) > 0 || len(p.Headers) > 0 || len(p.QueryParams) > 0 {
		return nil, nil, errors.New("请使用环境变量配置 Codex 提供方认证")
	}
	if p.BaseURL != "" {
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, errors.New("Codex 提供方地址无效")
		}
	}
	if shellOnly(p.Name) || shellOnly(p.WireAPI) || shellOnly(p.BaseURL) || shellOnly(cfg.Catalog) {
		return nil, nil, errors.New("Codex 提供方配置不能包含 shell 表达式")
	}
	args = append(args, "-c", selector)
	if cfg.Catalog != "" {
		args = append(args, "-c", fmt.Sprintf("model_catalog_json=%q", cfg.Catalog))
	}
	add := func(k string, v any) {
		args = append(args, "-c", fmt.Sprintf("model_providers.%s.%s=%v", provider, k, v))
	}
	str := func(k, v string) {
		if v != "" {
			add(k, fmt.Sprintf("%q", v))
		}
	}
	str("name", p.Name)
	str("base_url", p.BaseURL)
	str("wire_api", p.WireAPI)
	if p.RequiresOpenAIAuth {
		add("requires_openai_auth", true)
	}
	if p.SupportsWebsockets != nil {
		add("supports_websockets", *p.SupportsWebsockets)
	}
	if p.KeyEnv != "" {
		keys = append(keys, p.KeyEnv)
		str("env_key", p.KeyEnv)
	}
	for _, header := range slices.Sorted(maps.Keys(p.EnvHeaders)) {
		if shellOnly(header) {
			return nil, nil, errors.New("Codex 提供方请求头无效")
		}
		key := p.EnvHeaders[header]
		keys = append(keys, key)
		str(fmt.Sprintf("env_http_headers.%q", header), key)
	}
	for _, key := range keys {
		if !routerProbeEnvName.MatchString(key) {
			return nil, nil, errors.New("Codex 提供方认证环境变量名无效")
		}
	}
	return args, keys, nil
}
