package duomu

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

// A service need not inherit the exports of the shell that owns the alias.
// Ask that shell for only the referenced names, never its entire environment.
// Only validated identifiers are interpolated into the script.
func (s *Server) codexShellVars(ctx context.Context, via string, names []string) map[string]string {
	values := map[string]string{}
	var missing []string
	for _, name := range names {
		if !routerProbeEnvName.MatchString(name) {
			continue
		}
		if v, ok := os.LookupEnv(name); ok && v != "" {
			values[name] = v
			continue
		}
		missing = append(missing, name)
	}
	if len(missing) == 0 {
		return values
	}
	if via == "" {
		_, via, _ = aliasShell(s.home, loginShell())
	}
	var script strings.Builder
	script.WriteString(`printf '\002duomu-aliases\002'; printf '%s\000'`)
	for _, name := range missing {
		fmt.Fprintf(&script, " \"${%s-}\"", name)
	}
	script.WriteString(`; printf '\003duomu-aliases\003'`)
	out, err := runShell(ctx, s.home, via, script.String())
	if err != nil {
		// File-based login may still work if shell startup fails.
		return values
	}
	_, raw, ok := strings.Cut(string(out), aliasBegin)
	if !ok {
		return values
	}
	data, _, ok := strings.Cut(raw, aliasEnd)
	parts := strings.Split(data, "\x00")
	if !ok || len(parts) != len(missing)+1 {
		return values
	}
	for i, name := range missing {
		values[name] = parts[i]
	}
	return values
}

// Expand only variable references in an alias, never expressions from config.toml.
func (s *Server) expandCodexAlias(ctx context.Context, via string, env map[string]string, keep []string) map[string]bool {
	names := map[string]bool{}
	collect := func(v string) {
		os.Expand(v, func(expr string) string {
			name, _, _ := strings.Cut(expr, ":-")
			names[name] = true
			return ""
		})
	}
	for _, v := range env {
		collect(v)
	}
	for _, v := range keep {
		if codexRoutingArg(v) {
			collect(v)
		}
	}
	vars := s.codexShellVars(ctx, via, slices.Sorted(maps.Keys(names)))
	unresolved := map[string]bool{}
	for k, v := range env {
		if expanded, ok := evalSimpleProxyExpr(v, true, vars); ok {
			env[k] = expanded
		} else {
			unresolved[k] = true
		}
	}
	for i, v := range keep {
		if codexRoutingArg(v) {
			if expanded, ok := evalSimpleProxyExpr(v, true, vars); ok {
				keep[i] = expanded
			}
		}
	}
	return unresolved
}

func codexRoutingArg(v string) bool {
	return strings.HasPrefix(v, "model_provider") || strings.HasPrefix(v, "openai_base_url=") || strings.HasPrefix(v, "service_tier=")
}

// Codex accepts the same header via env_http_headers. Pin the value only
// in the child environment, even if it contains shell metacharacters.
func codexCredentialEnv(cfg *routerProbeCodexConfig) map[string]string {
	env := map[string]string{}
	p := cfg.Providers[cfg.Provider]
	if p.BearerToken != "" && p.KeyEnv == "" {
		p.KeyEnv = "DUOMU_CODEX_BEARER"
		env[p.KeyEnv] = p.BearerToken
		p.BearerToken = ""
		cfg.Providers[cfg.Provider] = p
	}
	if len(p.Headers) == 0 {
		return env
	}
	ensureMap(&p.EnvHeaders)
	for _, name := range slices.Sorted(maps.Keys(p.Headers)) {
		if _, ok := p.EnvHeaders[name]; ok {
			continue
		}
		key := fmt.Sprintf("DUOMU_CODEX_HEADER_%d", len(env))
		p.EnvHeaders[name] = key
		env[key] = p.Headers[name]
	}
	p.Headers = nil
	cfg.Providers[cfg.Provider] = p
	return env
}

// Keep credential values out of both shell command lines and CLI diagnostics.
type codexAsideAuth struct {
	env             map[string]string
	keys            []string
	hideDiagnostics bool
}

func (s *Server) resolveCodexAuth(ctx context.Context, via string, aliasEnv map[string]string, unresolved map[string]bool, auth *codexAsideAuth) {
	for key := range aliasEnv {
		if secretNameRe.MatchString(key) && !agyProxyEnvKey(key) && !slices.Contains(auth.keys, key) {
			auth.keys = append(auth.keys, key)
		}
	}
	var missing []string
	for _, key := range auth.keys {
		if unresolved[key] {
			// Keep the original shell expansion. Its result is unavailable
			// for scrubbing, so never surface raw CLI diagnostics.
			auth.hideDiagnostics = true
			continue
		}
		if v, ok := aliasEnv[key]; ok {
			auth.env[key] = v
			delete(aliasEnv, key)
		} else if _, fixed := auth.env[key]; !fixed && os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}
	maps.Copy(auth.env, s.codexShellVars(ctx, via, missing))
	// Keep the alias home visible to effort resolution and pin it across shell startup.
	if home, ok := aliasEnv["CODEX_HOME"]; ok && !unresolved["CODEX_HOME"] {
		auth.env["CODEX_HOME"] = home
	}
}
