package duomu

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

const agyHeadlessSSHConnection = "127.0.0.1 0 127.0.0.1 0"

var (
	agyProxyEnvKeys = []string{
		"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
		"all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY",
	}
	agyProxyEndpointKeys = []string{
		"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
		"all_proxy", "ALL_PROXY",
	}
	agyProxyEndpointPairs = [][2]string{
		{"HTTP_PROXY", "http_proxy"},
		{"HTTPS_PROXY", "https_proxy"},
		{"ALL_PROXY", "all_proxy"},
	}
	agyFileCredNames = []string{
		"antigravity-oauth-token",
		"antigravity-oauth-token-unified",
		"auth-tokens.json",
		"auth-tokens-v2.json",
	}
)

func agyProxyEnvKey(k string) bool { return slices.Contains(agyProxyEnvKeys, k) }

func agyProxySchemePair(k string) (string, string, bool) {
	for _, pair := range agyProxyEndpointPairs {
		if k == pair[0] || k == pair[1] {
			return pair[0], pair[1], true
		}
	}
	return "", "", false
}

// validAgyProxyEnvValue validates a literal proxy env value: no shell
// expansions, no tilde paths, no whitespace/control characters, and for
// endpoint keys a valid proxy scheme/host.
func validAgyProxyEnvValue(key, val string) bool {
	if !agyProxyEnvKey(key) {
		return false
	}
	if val == "" {
		return true
	}
	if shellOnly(val) || strings.HasPrefix(val, "~") ||
		strings.ContainsFunc(val, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	if strings.EqualFold(key, "no_proxy") {
		return true
	}
	if strings.Contains(val, "://") {
		u, err := url.Parse(val)
		if err != nil || u.Host == "" {
			return false
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h", "socks4", "socks4a":
			return true
		default:
			return false
		}
	}
	u, err := url.Parse("http://" + val)
	return err == nil && u.Host != ""
}

func envLookup(env []string, key string) string {
	prefix, val := key+"=", ""
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			val = kv[len(prefix):]
		}
	}
	return val
}

func envLookupCI(env []string, upper, lower string) string {
	return cmp.Or(strings.TrimSpace(envLookup(env, upper)), strings.TrimSpace(envLookup(env, lower)))
}
func mapLookupCI(m map[string]string, upper, lower string) string {
	return cmp.Or(strings.TrimSpace(m[upper]), strings.TrimSpace(m[lower]))
}
func hasProxyEndpointEnv(env []string) bool {
	return slices.ContainsFunc(agyProxyEndpointKeys, func(k string) bool { return strings.TrimSpace(envLookup(env, k)) != "" })
}
func hasProxyEndpointMap(m map[string]string) bool {
	return slices.ContainsFunc(agyProxyEndpointKeys, func(k string) bool { return strings.TrimSpace(m[k]) != "" })
}

// mergeNoProxyValues builds a deduplicated, order-preserving comma-separated
// union of NO_PROXY lists without dropping existing bypass entries.
func mergeNoProxyValues(values ...string) string {
	var parts []string
	seen := map[string]struct{}{}
	for _, raw := range values {
		for _, item := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(item); p != "" {
				key := strings.ToLower(p)
				if _, ok := seen[key]; !ok {
					seen[key] = struct{}{}
					parts = append(parts, p)
				}
			}
		}
	}
	return strings.Join(parts, ",")
}

func computeMergedNoProxy(curU, curL, addU, addL string) (merged string, setU, setL bool) {
	if !validAgyProxyEnvValue("NO_PROXY", addU) {
		addU = ""
	}
	if !validAgyProxyEnvValue("no_proxy", addL) {
		addL = ""
	}
	if addU == "" && addL == "" {
		return "", false, false
	}
	merged = mergeNoProxyValues(curU, curL, addU, addL)
	return merged, merged != "" && (curU != "" || addU != ""), merged != "" && (curL != "" || addL != "")
}

func hasAgyFileCredentials(home string) bool {
	if home == "" {
		return false
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	return slices.ContainsFunc(agyFileCredNames, func(name string) bool {
		fi, err := os.Stat(filepath.Join(dir, name))
		return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
	})
}

// needsLinuxHeadlessAgyKeyring reports whether an Antigravity process on Linux
// needs an SSH_CONNECTION marker to select file-based OAuth storage instead of
// an empty or locked gnome-keyring. Preserves macOS and desktop Linux sessions
// (DISPLAY or WAYLAND_DISPLAY without SSH file credentials).
func needsLinuxHeadlessAgyKeyring(goos, home string, env []string) bool {
	if goos != "linux" ||
		strings.TrimSpace(envLookup(env, "SSH_CONNECTION")) != "" ||
		strings.TrimSpace(envLookup(env, "SSH_CLIENT")) != "" {
		return false
	}
	if strings.TrimSpace(envLookup(env, "DISPLAY")) == "" &&
		strings.TrimSpace(envLookup(env, "WAYLAND_DISPLAY")) == "" {
		return true
	}
	return hasAgyFileCredentials(home)
}

func applyLinuxHeadlessKeyringEnv(goos, home string, curEnv []string) ([]string, bool) {
	base := curEnv
	if base == nil {
		base = os.Environ()
	}
	if !needsLinuxHeadlessAgyKeyring(goos, home, base) {
		return curEnv, false
	}
	return setEnvKV(slices.Clone(base), "SSH_CONNECTION", agyHeadlessSSHConnection), true
}

func applyAgyHeadlessProbeEnv(goos, home string, curEnv []string) []string {
	out := slices.Clone(curEnv)
	if out == nil {
		out = os.Environ()
	}
	if updated, changed := applyLinuxHeadlessKeyringEnv(goos, home, out); changed {
		out = updated
	}
	for _, kv := range [][2]string{{"NO_OPEN_BROWSER", "1"}, {"NO_BROWSER", "1"}, {"BROWSER", "false"}} {
		if strings.TrimSpace(envLookup(out, kv[0])) == "" {
			out = setEnvKV(out, kv[0], kv[1])
		}
	}
	return out
}

func extractProxyEnv(get func(string) string) map[string]string {
	var out map[string]string
	for _, k := range agyProxyEnvKeys {
		if v := strings.TrimSpace(get(k)); v != "" && validAgyProxyEnvValue(k, v) {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

func extractProxyEnvMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	return extractProxyEnv(func(k string) string { return src[k] })
}

func extractProxyEnvSlice(env []string) map[string]string {
	return extractProxyEnv(func(k string) string { return envLookup(env, k) })
}

func mergeProxyMapNoProxy(primary, fallback map[string]string) map[string]string {
	if len(fallback) == 0 {
		return primary
	}
	merged, setU, setL := computeMergedNoProxy(
		strings.TrimSpace(primary["NO_PROXY"]), strings.TrimSpace(primary["no_proxy"]),
		strings.TrimSpace(fallback["NO_PROXY"]), strings.TrimSpace(fallback["no_proxy"]),
	)
	if !setU && !setL {
		return primary
	}
	out := maps.Clone(primary)
	if out == nil {
		out = map[string]string{}
	}
	if setU {
		out["NO_PROXY"] = merged
	}
	if setL {
		out["no_proxy"] = merged
	}
	return out
}

func mergeProxyMaps(primary, fallback map[string]string) map[string]string {
	if len(primary) == 0 && len(fallback) == 0 {
		return nil
	}
	out := maps.Clone(primary)
	if out == nil {
		out = make(map[string]string, len(fallback))
	}
	hasAll := mapLookupCI(out, "ALL_PROXY", "all_proxy") != ""
	for _, pair := range agyProxyEndpointPairs {
		if hasAll || mapLookupCI(out, pair[0], pair[1]) != "" {
			continue
		}
		for _, k := range pair {
			if v := strings.TrimSpace(fallback[k]); v != "" && validAgyProxyEnvValue(k, v) {
				out[k] = v
			}
		}
	}
	return mergeProxyMapNoProxy(out, fallback)
}

func mergeAgyNoProxyIntoEnv(env []string, src map[string]string) []string {
	if len(src) == 0 {
		return env
	}
	merged, setU, setL := computeMergedNoProxy(
		strings.TrimSpace(envLookup(env, "NO_PROXY")), strings.TrimSpace(envLookup(env, "no_proxy")),
		strings.TrimSpace(src["NO_PROXY"]), strings.TrimSpace(src["no_proxy"]),
	)
	if setU {
		env = setEnvKV(env, "NO_PROXY", merged)
	}
	if setL {
		env = setEnvKV(env, "no_proxy", merged)
	}
	return env
}

func mergeAgyProxyIntoEnv(env []string, src map[string]string) []string {
	if len(src) == 0 {
		return env
	}
	hasAll := envLookupCI(env, "ALL_PROXY", "all_proxy") != ""
	for _, pair := range agyProxyEndpointPairs {
		if hasAll || envLookupCI(env, pair[0], pair[1]) != "" {
			continue
		}
		for _, k := range pair {
			if v := strings.TrimSpace(src[k]); v != "" && validAgyProxyEnvValue(k, v) {
				env = setEnvKV(env, k, v)
			}
		}
	}
	return mergeAgyNoProxyIntoEnv(env, src)
}

// agyAliasProxyEnv returns standard proxy env vars from cached local aliases
// or statically parsed agy alias definitions without executing a shell.
func (s *Server) agyAliasProxyEnv(_ context.Context) map[string]string {
	if s == nil {
		return nil
	}
	var aliases []LauncherAlias
	if snap, ok := s.aliases.get(""); ok && len(snap.rep.Aliases) > 0 {
		aliases = snap.rep.Aliases
	} else {
		aliases = readStaticAgyAliases(s.home)
	}
	if len(aliases) == 0 {
		return nil
	}
	preferred := ""
	if s.sup != nil {
		s.sup.mu.Lock()
		preferred = s.sup.st.Settings.RouterAlias
		s.sup.mu.Unlock()
	}
	var firstEndpoint, firstAny map[string]string
	for i := range aliases {
		a := &aliases[i]
		if a.Kind != "agy" {
			continue
		}
		proxy := extractProxyEnvMap(a.rawEnv)
		if len(proxy) == 0 {
			continue
		}
		if preferred != "" && a.Name == preferred {
			return proxy
		}
		if hasProxyEndpointMap(proxy) && firstEndpoint == nil {
			firstEndpoint = proxy
		}
		if firstAny == nil {
			firstAny = proxy
		}
	}
	if firstEndpoint != nil {
		return firstEndpoint
	}
	return firstAny
}

func buildAgyEnv(ctx context.Context, goos, home string, baseEnv []string, explicitEnv map[string]string, aliasFallback func() map[string]string, suppressBrowser bool) []string {
	env := slices.Clone(baseEnv)
	if env == nil {
		env = asideEnv(os.Environ())
	}
	for _, k := range slices.Sorted(maps.Keys(explicitEnv)) {
		if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") || agyProxyEnvKey(k) {
			continue
		}
		env = setEnvKV(env, k, explicitEnv[k])
	}
	env = mergeAgyProxyIntoEnv(env, extractProxyEnvMap(explicitEnv))

	applySource := func(src map[string]string) {
		if len(src) == 0 {
			return
		}
		if !hasProxyEndpointEnv(env) {
			env = mergeAgyProxyIntoEnv(env, src)
		} else {
			env = mergeAgyNoProxyIntoEnv(env, src)
		}
	}
	applySource(readShellProxyEnv(ctx, home))
	if aliasFallback != nil {
		applySource(aliasFallback())
	}
	if suppressBrowser {
		return applyAgyHeadlessProbeEnv(goos, home, env)
	}
	if updated, changed := applyLinuxHeadlessKeyringEnv(goos, home, env); changed {
		return updated
	}
	return env
}

func buildAgyProbeEnv(ctx context.Context, goos, home string, baseEnv []string, explicitEnv map[string]string, aliasFallback func() map[string]string) []string {
	return buildAgyEnv(ctx, goos, home, baseEnv, explicitEnv, aliasFallback, true)
}

func (s *Server) agyBackgroundEnv(ctx context.Context, baseEnv []string, explicitEnv map[string]string) []string {
	var literal map[string]string
	for k, v := range explicitEnv {
		if shellOnly(v) {
			continue
		}
		if literal == nil {
			literal = make(map[string]string, len(explicitEnv))
		}
		literal[k] = v
	}
	return buildAgyEnv(ctx, runtime.GOOS, s.home, baseEnv, literal, func() map[string]string {
		return s.agyAliasProxyEnv(ctx)
	}, false)
}

func agyHTTPProxyEnv(ctx context.Context, home string, explicitEnv map[string]string) map[string]string {
	merged := mergeProxyMaps(extractProxyEnvSlice(os.Environ()), extractProxyEnvMap(explicitEnv))
	shellProxy := readShellProxyEnv(ctx, home)
	if !hasProxyEndpointMap(merged) {
		return mergeProxyMaps(merged, shellProxy)
	}
	return mergeProxyMapNoProxy(merged, shellProxy)
}

func agyProxySelector(proxyEnv map[string]string) func(*http.Request) (*url.URL, error) {
	proc := os.Environ()
	procHTTP := envLookupCI(proc, "HTTP_PROXY", "http_proxy")
	procHTTPS := envLookupCI(proc, "HTTPS_PROXY", "https_proxy")
	procALL := envLookupCI(proc, "ALL_PROXY", "all_proxy")
	httpProxy := cmp.Or(procHTTP, procALL, mapLookupCI(proxyEnv, "HTTP_PROXY", "http_proxy"))
	httpsProxy := cmp.Or(procHTTPS, procALL, mapLookupCI(proxyEnv, "HTTPS_PROXY", "https_proxy"))
	allProxy := cmp.Or(procALL, mapLookupCI(proxyEnv, "ALL_PROXY", "all_proxy"))
	if httpProxy == "" && httpsProxy == "" && allProxy == "" {
		return subUsageProxyFunc
	}
	noProxy := mergeNoProxyValues(
		envLookup(proc, "NO_PROXY"), envLookup(proc, "no_proxy"),
		proxyEnv["NO_PROXY"], proxyEnv["no_proxy"],
	)
	return func(r *http.Request) (*url.URL, error) {
		if r == nil || r.URL == nil {
			return nil, nil
		}
		host := strings.ToLower(strings.TrimSpace(r.URL.Hostname()))
		if isLoopbackHost(host) {
			return nil, nil
		}
		port := r.URL.Port()
		if port == "" {
			if strings.EqualFold(r.URL.Scheme, "https") {
				port = "443"
			} else if strings.EqualFold(r.URL.Scheme, "http") {
				port = "80"
			}
		}
		if codexNoProxyMatch(noProxy, host, port) {
			return nil, nil
		}
		switch strings.ToLower(r.URL.Scheme) {
		case "https":
			return parseCodexProxy(cmp.Or(httpsProxy, allProxy))
		case "http":
			return parseCodexProxy(cmp.Or(httpProxy, allProxy))
		default:
			return parseCodexProxy(allProxy)
		}
	}
}
