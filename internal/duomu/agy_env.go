package duomu

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	agyHeadlessSSHConnection = "127.0.0.1 0 127.0.0.1 0"
	shellProxyCacheTTL       = 5 * time.Minute
	shellProxyNegativeTTL    = 30 * time.Second
)

// agyProxyEnvKeys is the standard proxy environment variable allowlist.
var agyProxyEnvKeys = []string{
	"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
	"all_proxy", "ALL_PROXY", "no_proxy", "NO_PROXY",
}

var agyProxyEndpointKeys = []string{
	"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY",
	"all_proxy", "ALL_PROXY",
}

var agyFileCredNames = []string{
	"antigravity-oauth-token",
	"antigravity-oauth-token-unified",
	"auth-tokens.json",
	"auth-tokens-v2.json",
}

func agyProxyEnvKey(k string) bool {
	return slices.Contains(agyProxyEnvKeys, k)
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
	if shellOnly(val) || strings.HasPrefix(val, "~") {
		return false
	}
	if strings.ContainsFunc(val, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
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

// envLookup returns the effective (last) value of key in an environ slice.
func envLookup(env []string, key string) string {
	prefix := key + "="
	val := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			val = kv[len(prefix):]
		}
	}
	return val
}

func hasProxyEndpointEnv(env []string) bool {
	for _, k := range agyProxyEndpointKeys {
		if strings.TrimSpace(envLookup(env, k)) != "" {
			return true
		}
	}
	return false
}

func hasProxyEndpointMap(m map[string]string) bool {
	for _, k := range agyProxyEndpointKeys {
		if strings.TrimSpace(m[k]) != "" {
			return true
		}
	}
	return false
}

func hasAgyFileCredentials(home string) bool {
	if home == "" {
		return false
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	for _, name := range agyFileCredNames {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return true
		}
	}
	return false
}

// needsLinuxHeadlessAgyKeyring reports whether an Antigravity process on Linux
// needs an SSH_CONNECTION marker to select file-based OAuth storage instead of
// an empty or locked gnome-keyring. Never triggers on macOS or on a real
// desktop Linux session (DISPLAY/WAYLAND_DISPLAY + DBUS_SESSION_BUS_ADDRESS
// without SSH file credentials), and never overwrites an existing SSH marker.
func needsLinuxHeadlessAgyKeyring(goos, home string, env []string) bool {
	if goos != "linux" {
		return false
	}
	if strings.TrimSpace(envLookup(env, "SSH_CONNECTION")) != "" ||
		strings.TrimSpace(envLookup(env, "SSH_CLIENT")) != "" {
		return false
	}
	hasGUI := strings.TrimSpace(envLookup(env, "DISPLAY")) != "" ||
		strings.TrimSpace(envLookup(env, "WAYLAND_DISPLAY")) != ""
	hasDBus := strings.TrimSpace(envLookup(env, "DBUS_SESSION_BUS_ADDRESS")) != ""
	if !hasGUI || !hasDBus {
		return true
	}
	return hasAgyFileCredentials(home)
}

// applyLinuxHeadlessKeyringEnv returns a copy of curEnv with SSH_CONNECTION
// injected when needsLinuxHeadlessAgyKeyring is true. When curEnv is nil,
// os.Environ() is inspected and only copied if modification is required.
func applyLinuxHeadlessKeyringEnv(goos, home string, curEnv []string) ([]string, bool) {
	base := curEnv
	if base == nil {
		base = os.Environ()
	}
	if !needsLinuxHeadlessAgyKeyring(goos, home, base) {
		return curEnv, false
	}
	out := slices.Clone(base)
	out = setEnvKV(out, "SSH_CONNECTION", agyHeadlessSSHConnection)
	return out, true
}

// applyAgyHeadlessProbeEnv prepares env for non-interactive background agy
// probes (`agy models`, `agy usage --json`): injects the headless Linux keyring
// marker when needed and suppresses interactive OAuth browser popups.
func applyAgyHeadlessProbeEnv(goos, home string, curEnv []string) []string {
	out := slices.Clone(curEnv)
	if out == nil {
		out = os.Environ()
	}
	if updated, changed := applyLinuxHeadlessKeyringEnv(goos, home, out); changed {
		out = updated
	}
	if strings.TrimSpace(envLookup(out, "NO_OPEN_BROWSER")) == "" {
		out = setEnvKV(out, "NO_OPEN_BROWSER", "1")
	}
	if strings.TrimSpace(envLookup(out, "NO_BROWSER")) == "" {
		out = setEnvKV(out, "NO_BROWSER", "1")
	}
	if strings.TrimSpace(envLookup(out, "BROWSER")) == "" {
		out = setEnvKV(out, "BROWSER", "false")
	}
	return out
}

type shellProxyCacheEntry struct {
	at   time.Time
	vars map[string]string
}

var shellProxyCache = struct {
	sync.Mutex
	byHome map[string]shellProxyCacheEntry
}{}

func resetShellProxyCache() {
	shellProxyCache.Lock()
	shellProxyCache.byHome = nil
	shellProxyCache.Unlock()
}

func shellRCForHome(home string) (name, bin string, ok bool) {
	if home == "" {
		return "", "", false
	}
	name, bin, _ = aliasShell(home, loginShell())
	if isFile(filepath.Join(home, "."+name+"rc")) {
		return name, bin, true
	}
	altName := "bashrc"
	altShell := "bash"
	if name == "bash" {
		altName, altShell = "zshrc", "zsh"
	}
	if !isFile(filepath.Join(home, "."+altName)) {
		return "", "", false
	}
	altBin, _ := exec.LookPath(altShell)
	if altBin == "" {
		altBin = "/bin/" + altShell
	}
	return altShell, altBin, true
}

// readShellProxyEnv reads standard proxy variables exported by the user's
// interactive shell rc file (~/.zshrc or ~/.bashrc) with an in-memory TTL cache.
// Returns nil without spawning a shell when home has no shell rc file.
func readShellProxyEnv(ctx context.Context, home string) map[string]string {
	if home == "" {
		return nil
	}
	now := time.Now()
	shellProxyCache.Lock()
	if ent, ok := shellProxyCache.byHome[home]; ok {
		ttl := shellProxyNegativeTTL
		if len(ent.vars) > 0 {
			ttl = shellProxyCacheTTL
		}
		if now.Sub(ent.at) < ttl {
			cp := maps.Clone(ent.vars)
			shellProxyCache.Unlock()
			return cp
		}
	}
	shellProxyCache.Unlock()

	name, bin, ok := shellRCForHome(home)
	if !ok {
		return nil
	}
	script := `printf '\002duomu-aliases\002%s\037%s\037%s\037%s\037%s\037%s\037%s\037%s\003duomu-aliases\003' ` +
		`"$http_proxy" "$https_proxy" "$HTTP_PROXY" "$HTTPS_PROXY" "$all_proxy" "$ALL_PROXY" "$no_proxy" "$NO_PROXY"`
	out, err := runShellInHome(ctx, home, name, bin, script)
	vars := parseShellProxyOutput(out)
	if err == nil {
		shellProxyCache.Lock()
		if shellProxyCache.byHome == nil {
			shellProxyCache.byHome = map[string]shellProxyCacheEntry{}
		}
		shellProxyCache.byHome[home] = shellProxyCacheEntry{at: time.Now(), vars: maps.Clone(vars)}
		shellProxyCache.Unlock()
	}
	return vars
}

func runShellInHome(ctx context.Context, home, name, bin, script string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, aliasReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-ic", script)
	cmd.Dir = home
	env := slices.Clone(os.Environ())
	env = setEnvKV(env, "HOME", home)
	if name == "zsh" {
		env = setEnvKV(env, "ZDOTDIR", home)
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if b := out.Bytes(); bytes.Contains(b, []byte(aliasEnd)) {
		return b, nil
	}
	return nil, err
}

func parseShellProxyOutput(out []byte) map[string]string {
	s := string(out)
	i := strings.Index(s, aliasBegin)
	j := strings.LastIndex(s, aliasEnd)
	if i < 0 || j < i+len(aliasBegin) {
		return nil
	}
	fields := strings.Split(s[i+len(aliasBegin):j], aliasField)
	if len(fields) != len(agyProxyEnvKeys) {
		return nil
	}
	var vars map[string]string
	for idx, key := range agyProxyEnvKeys {
		val := strings.TrimSpace(fields[idx])
		if val == "" || !validAgyProxyEnvValue(key, val) {
			continue
		}
		if vars == nil {
			vars = make(map[string]string, len(agyProxyEnvKeys))
		}
		vars[key] = val
	}
	return vars
}

// extractProxyEnvMap copies only valid standard proxy keys from src.
func extractProxyEnvMap(src map[string]string) map[string]string {
	var out map[string]string
	for _, k := range agyProxyEnvKeys {
		if v, ok := src[k]; ok && strings.TrimSpace(v) != "" && validAgyProxyEnvValue(k, v) {
			if out == nil {
				out = make(map[string]string)
			}
			out[k] = v
		}
	}
	return out
}

// agyAliasProxyEnv returns standard proxy env vars defined by an agy launcher
// alias on this machine (preferring RouterAlias when it is an agy alias).
func (s *Server) agyAliasProxyEnv(ctx context.Context) map[string]string {
	if s == nil {
		return nil
	}
	rep, err := s.cachedOrDiscoveredLocalAliases(ctx)
	if err != nil || len(rep.Aliases) == 0 {
		return nil
	}
	preferred := ""
	if s.sup != nil {
		s.sup.mu.Lock()
		preferred = s.sup.st.Settings.RouterAlias
		s.sup.mu.Unlock()
	}
	var first map[string]string
	for i := range rep.Aliases {
		a := &rep.Aliases[i]
		if a.Kind != "agy" {
			continue
		}
		proxy := extractProxyEnvMap(a.rawEnv)
		if !hasProxyEndpointMap(proxy) {
			continue
		}
		if preferred != "" && a.Name == preferred {
			return proxy
		}
		if first == nil {
			first = proxy
		}
	}
	return first
}

func (s *Server) cachedOrDiscoveredLocalAliases(ctx context.Context) (aliasReport, error) {
	if snap, ok := s.aliases.get(""); ok && snap.err == "" && len(snap.rep.Aliases) > 0 && time.Since(snap.synced) < aliasFresh {
		return snap.rep, nil
	}
	if _, _, ok := shellRCForHome(s.home); !ok {
		if snap, ok := s.aliases.get(""); ok && len(snap.rep.Aliases) > 0 {
			return snap.rep, nil
		}
		return aliasReport{}, nil
	}
	rep, err := discoverAliases(ctx, s.home)
	s.aliases.put("", rep, err)
	return rep, err
}

// buildAgyProbeEnv constructs the child process environment for background agy
// probes (`agy models`, `agy usage --json`):
//  1. starts from cleaned baseEnv (default os.Environ()),
//  2. backfills standard proxy vars from the user's shell rc (and optional
//     alias fallback) when neither baseEnv nor explicitEnv sets a proxy,
//  3. overlays explicitEnv (skipping DUOMU_*/COLLIE_*),
//  4. injects headless Linux keyring & browser-suppression env vars.
func buildAgyProbeEnv(ctx context.Context, goos, home string, baseEnv []string, explicitEnv map[string]string, aliasFallback func() map[string]string) []string {
	env := slices.Clone(baseEnv)
	if env == nil {
		env = asideEnv(os.Environ())
	}
	if !hasProxyEndpointEnv(env) && !hasProxyEndpointMap(explicitEnv) {
		applyMissingProxy := func(src map[string]string) {
			for _, k := range agyProxyEnvKeys {
				if v, ok := src[k]; ok && strings.TrimSpace(v) != "" {
					if _, overridden := explicitEnv[k]; !overridden && strings.TrimSpace(envLookup(env, k)) == "" {
						env = setEnvKV(env, k, v)
					}
				}
			}
		}
		applyMissingProxy(readShellProxyEnv(ctx, home))
		if !hasProxyEndpointEnv(env) && aliasFallback != nil {
			applyMissingProxy(aliasFallback())
		}
	}
	for _, k := range slices.Sorted(maps.Keys(explicitEnv)) {
		if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") {
			continue
		}
		env = setEnvKV(env, k, explicitEnv[k])
	}
	return applyAgyHeadlessProbeEnv(goos, home, env)
}

// agyHTTPProxyEnv resolves proxy env vars for Go HTTP probes (Gemini API and
// legacy Antigravity subusage fallback), honoring alias > process > shell rc.
func agyHTTPProxyEnv(ctx context.Context, home string, explicitEnv map[string]string) map[string]string {
	proxy := extractProxyEnvMap(explicitEnv)
	if hasProxyEndpointMap(proxy) || hasProxyEndpointEnv(os.Environ()) {
		return proxy
	}
	shellProxy := readShellProxyEnv(ctx, home)
	if len(shellProxy) == 0 {
		return proxy
	}
	merged := maps.Clone(shellProxy)
	for k, v := range proxy {
		merged[k] = v
	}
	return merged
}

// agyProxySelector builds an HTTP proxy selector that merges explicit/shell
// proxy overrides over os.Environ(), supporting HTTP_PROXY, HTTPS_PROXY,
// ALL_PROXY, and NO_PROXY (both upper and lower case).
func agyProxySelector(proxyEnv map[string]string) func(*http.Request) (*url.URL, error) {
	if len(proxyEnv) == 0 {
		return subUsageProxyFunc
	}
	sel, _ := codexProxySelector(proxyEnv)
	allProxy := cmp.Or(
		strings.TrimSpace(proxyEnv["ALL_PROXY"]),
		strings.TrimSpace(proxyEnv["all_proxy"]),
		strings.TrimSpace(os.Getenv("ALL_PROXY")),
		strings.TrimSpace(os.Getenv("all_proxy")),
	)
	noProxy := strings.TrimSpace(cmp.Or(
		proxyEnv["NO_PROXY"], proxyEnv["no_proxy"],
		os.Getenv("NO_PROXY"), os.Getenv("no_proxy"),
	))
	return func(r *http.Request) (*url.URL, error) {
		u, err := sel(r)
		if u != nil || err != nil || allProxy == "" || r == nil || r.URL == nil {
			return u, err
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
		return parseCodexProxy(allProxy)
	}
}

// agyBackgroundKeyringEnv applies headless Linux keyring env for non-probe
// background agy processes (aside, external headless send).
func agyBackgroundKeyringEnv(home string, env []string) []string {
	if updated, changed := applyLinuxHeadlessKeyringEnv(runtime.GOOS, home, env); changed {
		return updated
	}
	return env
}
