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
	proxyFnBegin             = "\x02duomu-proxyfn\x02"
	proxyFnEnd               = "\x03duomu-proxyfn\x03"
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

var agyProxyEndpointPairs = [][2]string{
	{"HTTP_PROXY", "http_proxy"},
	{"HTTPS_PROXY", "https_proxy"},
	{"ALL_PROXY", "all_proxy"},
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

func envLookupCI(env []string, upper, lower string) string {
	return cmp.Or(strings.TrimSpace(envLookup(env, upper)), strings.TrimSpace(envLookup(env, lower)))
}

func mapLookupCI(m map[string]string, upper, lower string) string {
	if len(m) == 0 {
		return ""
	}
	return cmp.Or(strings.TrimSpace(m[upper]), strings.TrimSpace(m[lower]))
}

func unsetEnvKeys(env []string, keys []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && slices.Contains(keys, k) {
			continue
		}
		out = append(out, kv)
	}
	return out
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

// mergeNoProxyValues builds a deduplicated, order-preserving comma-separated
// union of NO_PROXY lists without dropping existing bypass entries.
func mergeNoProxyValues(values ...string) string {
	var parts []string
	seen := map[string]struct{}{}
	for _, raw := range values {
		for _, item := range strings.Split(raw, ",") {
			p := strings.TrimSpace(item)
			if p == "" {
				continue
			}
			key := strings.ToLower(p)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ",")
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
// desktop Linux session (DISPLAY or WAYLAND_DISPLAY without SSH file
// credentials), and never overwrites an existing SSH marker.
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
	if !hasGUI {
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

type shellStartupCandidate struct {
	name  string
	bin   string
	login bool
	hasRC bool
}

func shellStartupCandidates(home string) []shellStartupCandidate {
	if home == "" {
		return nil
	}
	hasAny := func(files ...string) bool {
		for _, f := range files {
			if isFile(filepath.Join(home, f)) {
				return true
			}
		}
		return false
	}
	resolveBin := func(name, preferred string) string {
		if preferred != "" {
			return preferred
		}
		if b, _ := exec.LookPath(name); b != "" {
			return b
		}
		return "/bin/" + name
	}

	primaryName, primaryBin, _ := aliasShell(home, loginShell())
	order := []string{primaryName}
	if primaryName == "zsh" {
		order = append(order, "bash")
	} else {
		order = append(order, "zsh")
	}

	var out []shellStartupCandidate
	for _, name := range order {
		bin := ""
		if name == primaryName {
			bin = primaryBin
		}
		if name == "zsh" {
			if !hasAny(".zshenv", ".zprofile", ".zshrc", ".zlogin") {
				continue
			}
			out = append(out, shellStartupCandidate{
				name:  "zsh",
				bin:   resolveBin("zsh", bin),
				login: true,
				hasRC: isFile(filepath.Join(home, ".zshrc")),
			})
		} else {
			hasProfile := hasAny(".bash_profile", ".bash_login", ".profile")
			hasRC := isFile(filepath.Join(home, ".bashrc"))
			if !hasProfile && !hasRC {
				continue
			}
			out = append(out, shellStartupCandidate{
				name:  "bash",
				bin:   resolveBin("bash", bin),
				login: hasProfile,
				hasRC: hasRC,
			})
		}
	}
	return out
}

// readShellProxyEnv reads standard proxy variables configured in the user's
// login profile, rc file, or a statically parsed use_proxy() shell function,
// with an in-memory TTL cache. Returns nil without spawning a shell when home
// has no shell startup files.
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

	cands := shellStartupCandidates(home)
	if len(cands) == 0 {
		return nil
	}

	var vars map[string]string
	anyOK := false
	for _, cand := range cands {
		script := buildShellProxyProbeScript(cand)
		out, err := runShellInHome(ctx, home, cand, script)
		if err != nil {
			continue
		}
		anyOK = true
		parsed := parseShellProxyOutput(out)
		if !hasProxyEndpointMap(parsed) {
			if fnVars := parseProxyFuncBody(extractBetween(string(out), proxyFnBegin, proxyFnEnd)); len(fnVars) > 0 {
				parsed = mergeProxyMaps(parsed, fnVars)
			}
		}
		if len(parsed) > 0 {
			vars = mergeProxyMaps(vars, parsed)
		}
		if hasProxyEndpointMap(vars) {
			break
		}
	}
	if anyOK {
		shellProxyCache.Lock()
		if shellProxyCache.byHome == nil {
			shellProxyCache.byHome = map[string]shellProxyCacheEntry{}
		}
		shellProxyCache.byHome[home] = shellProxyCacheEntry{at: time.Now(), vars: maps.Clone(vars)}
		shellProxyCache.Unlock()
	}
	return vars
}

func buildShellProxyProbeScript(cand shellStartupCandidate) string {
	var b strings.Builder
	if cand.name == "bash" && cand.login && cand.hasRC {
		b.WriteString(`if [ -z "${http_proxy}${https_proxy}${HTTP_PROXY}${HTTPS_PROXY}${all_proxy}${ALL_PROXY}" ] && ! declare -F use_proxy >/dev/null 2>&1; then . "$HOME/.bashrc" >/dev/null 2>&1 || true; fi; `)
	}
	b.WriteString(`printf '\002duomu-aliases\002%s\037%s\037%s\037%s\037%s\037%s\037%s\037%s\003duomu-aliases\003' `)
	b.WriteString(`"$http_proxy" "$https_proxy" "$HTTP_PROXY" "$HTTPS_PROXY" "$all_proxy" "$ALL_PROXY" "$no_proxy" "$NO_PROXY"; `)
	b.WriteString(`printf '\002duomu-proxyfn\002'; `)
	if cand.name == "zsh" {
		b.WriteString(`functions use_proxy 2>/dev/null || true; `)
	} else {
		b.WriteString(`declare -f use_proxy 2>/dev/null || true; `)
	}
	b.WriteString(`printf '\003duomu-proxyfn\003'`)
	return b.String()
}

func runShellInHome(ctx context.Context, home string, cand shellStartupCandidate, script string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, aliasReadTimeout)
	defer cancel()
	flag := "-ic"
	if cand.login {
		flag = "-lic"
	}
	cmd := exec.CommandContext(ctx, cand.bin, flag, script)
	cmd.Dir = home
	env := unsetEnvKeys(slices.Clone(os.Environ()), agyProxyEnvKeys)
	env = setEnvKV(env, "HOME", home)
	if cand.name == "zsh" {
		env = setEnvKV(env, "ZDOTDIR", home)
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pgid := cmd.Process.Pid
	defer func() {
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}()
	err := cmd.Wait()
	if b := out.Bytes(); bytes.Contains(b, []byte(aliasEnd)) {
		return b, nil
	}
	return nil, err
}

func extractBetween(s, begin, end string) string {
	i := strings.Index(s, begin)
	j := strings.LastIndex(s, end)
	if i < 0 || j < i+len(begin) {
		return ""
	}
	return s[i+len(begin) : j]
}

func parseShellProxyOutput(out []byte) map[string]string {
	payload := extractBetween(string(out), aliasBegin, aliasEnd)
	if payload == "" {
		return nil
	}
	fields := strings.Split(payload, aliasField)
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

// parseProxyFuncBody statically extracts valid literal proxy assignments from
// a shell function body (such as `use_proxy() { export https_proxy=...; }`)
// without executing any code inside the function.
func parseProxyFuncBody(body string) map[string]string {
	i := strings.IndexByte(body, '{')
	j := strings.LastIndexByte(body, '}')
	if i < 0 || j <= i {
		return nil
	}
	words, err := shellSplit(body[i+1 : j])
	if err != nil {
		return nil
	}
	locals := map[string]string{}
	var exported map[string]string
	recordExport := func(k, v string) {
		if !agyProxyEnvKey(k) || strings.TrimSpace(v) == "" || !validAgyProxyEnvValue(k, v) {
			return
		}
		if exported == nil {
			exported = map[string]string{}
		}
		exported[k] = v
	}

	var stmt []shWord
	skipStmt := false
	flushStmt := func() {
		defer func() {
			stmt = stmt[:0]
			skipStmt = false
		}()
		if skipStmt || len(stmt) == 0 {
			return
		}
		first := stmt[0]
		if first.unquotedRedir {
			return
		}
		mode := ""
		idx := 0
		switch first.text {
		case "export":
			mode = "export"
			idx = 1
		case "local", "typeset", "declare":
			mode = "local"
			idx = 1
			for idx < len(stmt) && strings.HasPrefix(stmt[idx].text, "-") {
				if strings.Contains(stmt[idx].text, "x") && first.text == "declare" {
					mode = "export"
				}
				idx++
			}
		default:
			if strings.Contains(first.text, "=") && !first.quotedBeforeEq {
				mode = "assign"
			} else {
				return
			}
		}
		for _, w := range stmt[idx:] {
			if w.unquotedRedir {
				return
			}
			if mode == "export" && strings.HasPrefix(w.text, "-") {
				if w.text == "-n" {
					return
				}
				continue
			}
			k, rawVal, hasEq := strings.Cut(w.text, "=")
			if !hasEq {
				if mode == "export" && isShellIdent(w.text) {
					if v, ok := locals[w.text]; ok {
						recordExport(w.text, v)
					}
				}
				continue
			}
			if w.quotedBeforeEq || !isShellIdent(k) {
				continue
			}
			val, ok := evalSimpleProxyExpr(rawVal, w.expandShell, locals)
			if !ok {
				continue
			}
			locals[k] = val
			if mode == "export" {
				recordExport(k, val)
			}
		}
	}

	for _, w := range words {
		if w.op {
			if w.text == "|" || w.text == "&" {
				skipStmt = true
			}
			flushStmt()
			continue
		}
		if w.unquotedRedir {
			skipStmt = true
		}
		stmt = append(stmt, w)
	}
	flushStmt()
	return exported
}

func isShellIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && !(r == '_' || unicode.IsLetter(r)) {
			return false
		}
		if !(r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return false
		}
	}
	return true
}

// evalSimpleProxyExpr resolves simple $VAR, ${VAR}, and ${VAR:-default}
// references against local function variables only. Command substitutions and
// unresolved variables fail closed.
func evalSimpleProxyExpr(raw string, expandShell bool, locals map[string]string) (string, bool) {
	if !expandShell {
		return raw, true
	}
	if strings.Contains(raw, "$(") || strings.Contains(raw, "`") {
		return "", false
	}
	var out strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '$' {
			out.WriteByte(raw[i])
			continue
		}
		if i+1 >= len(raw) {
			return "", false
		}
		if raw[i+1] == '{' {
			end := strings.IndexByte(raw[i+2:], '}')
			if end < 0 {
				return "", false
			}
			expr := raw[i+2 : i+2+end]
			i = i + 2 + end
			if name, def, hasDef := strings.Cut(expr, ":-"); hasDef {
				if v := locals[name]; v != "" {
					out.WriteString(v)
				} else if !strings.ContainsAny(def, "$`") {
					out.WriteString(def)
				} else {
					return "", false
				}
				continue
			}
			if !isShellIdent(expr) {
				return "", false
			}
			v, ok := locals[expr]
			if !ok {
				return "", false
			}
			out.WriteString(v)
			continue
		}
		j := i + 1
		for j < len(raw) && (raw[j] == '_' || (raw[j] >= 'a' && raw[j] <= 'z') || (raw[j] >= 'A' && raw[j] <= 'Z') || (j > i+1 && raw[j] >= '0' && raw[j] <= '9')) {
			j++
		}
		name := raw[i+1 : j]
		if !isShellIdent(name) {
			return "", false
		}
		v, ok := locals[name]
		if !ok {
			return "", false
		}
		out.WriteString(v)
		i = j - 1
	}
	return out.String(), true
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

func extractProxyEnvSlice(env []string) map[string]string {
	var out map[string]string
	for _, k := range agyProxyEnvKeys {
		if v := strings.TrimSpace(envLookup(env, k)); v != "" && validAgyProxyEnvValue(k, v) {
			if out == nil {
				out = make(map[string]string)
			}
			out[k] = v
		}
	}
	return out
}

// mergeProxyMaps keeps existing keys in primary, backfills missing proxy
// endpoint scheme pairs from fallback, and union-merges NO_PROXY/no_proxy.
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
		upper, lower := pair[0], pair[1]
		if hasAll || mapLookupCI(out, upper, lower) != "" {
			continue
		}
		if v := strings.TrimSpace(fallback[upper]); v != "" && validAgyProxyEnvValue(upper, v) {
			out[upper] = v
		}
		if v := strings.TrimSpace(fallback[lower]); v != "" && validAgyProxyEnvValue(lower, v) {
			out[lower] = v
		}
	}
	pU, pL := strings.TrimSpace(out["NO_PROXY"]), strings.TrimSpace(out["no_proxy"])
	fU, fL := strings.TrimSpace(fallback["NO_PROXY"]), strings.TrimSpace(fallback["no_proxy"])
	if !validAgyProxyEnvValue("NO_PROXY", fU) {
		fU = ""
	}
	if !validAgyProxyEnvValue("no_proxy", fL) {
		fL = ""
	}
	if fU != "" || fL != "" {
		if merged := mergeNoProxyValues(pU, pL, fU, fL); merged != "" {
			if pU != "" || fU != "" {
				out["NO_PROXY"] = merged
			}
			if pL != "" || fL != "" {
				out["no_proxy"] = merged
			}
		}
	}
	return out
}

// mergeAgyProxyIntoEnv backfills missing proxy endpoint pairs from src into
// env (never overriding process-set proxy endpoints of either case) and
// union-merges NO_PROXY/no_proxy without dropping existing bypass entries.
func mergeAgyProxyIntoEnv(env []string, src map[string]string) []string {
	if len(src) == 0 {
		return env
	}
	hasAll := envLookupCI(env, "ALL_PROXY", "all_proxy") != ""
	for _, pair := range agyProxyEndpointPairs {
		upper, lower := pair[0], pair[1]
		if hasAll || envLookupCI(env, upper, lower) != "" {
			continue
		}
		if v := strings.TrimSpace(src[upper]); v != "" && validAgyProxyEnvValue(upper, v) {
			env = setEnvKV(env, upper, v)
		}
		if v := strings.TrimSpace(src[lower]); v != "" && validAgyProxyEnvValue(lower, v) {
			env = setEnvKV(env, lower, v)
		}
	}
	pU, pL := strings.TrimSpace(envLookup(env, "NO_PROXY")), strings.TrimSpace(envLookup(env, "no_proxy"))
	sU, sL := strings.TrimSpace(src["NO_PROXY"]), strings.TrimSpace(src["no_proxy"])
	if !validAgyProxyEnvValue("NO_PROXY", sU) {
		sU = ""
	}
	if !validAgyProxyEnvValue("no_proxy", sL) {
		sL = ""
	}
	if sU != "" || sL != "" {
		if merged := mergeNoProxyValues(pU, pL, sU, sL); merged != "" {
			if pU != "" || sU != "" {
				env = setEnvKV(env, "NO_PROXY", merged)
			}
			if pL != "" || sL != "" {
				env = setEnvKV(env, "no_proxy", merged)
			}
		}
	}
	return env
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
	if len(shellStartupCandidates(s.home)) == 0 {
		if snap, ok := s.aliases.get(""); ok && len(snap.rep.Aliases) > 0 {
			return snap.rep, nil
		}
		return aliasReport{}, nil
	}
	rep, err := discoverAliases(ctx, s.home)
	s.aliases.put("", rep, err)
	return rep, err
}

func buildAgyEnv(ctx context.Context, goos, home string, baseEnv []string, explicitEnv map[string]string, aliasFallback func() map[string]string, suppressBrowser bool) []string {
	env := slices.Clone(baseEnv)
	if env == nil {
		env = asideEnv(os.Environ())
	}
	// Apply non-proxy keys from explicitEnv first; proxy keys follow strict
	// process-precedence backfill + NO_PROXY union merge below.
	for _, k := range slices.Sorted(maps.Keys(explicitEnv)) {
		if strings.HasPrefix(k, "DUOMU_") || strings.HasPrefix(k, "COLLIE_") || agyProxyEnvKey(k) {
			continue
		}
		env = setEnvKV(env, k, explicitEnv[k])
	}
	env = mergeAgyProxyIntoEnv(env, extractProxyEnvMap(explicitEnv))
	if !hasProxyEndpointEnv(env) {
		env = mergeAgyProxyIntoEnv(env, readShellProxyEnv(ctx, home))
		if !hasProxyEndpointEnv(env) && aliasFallback != nil {
			env = mergeAgyProxyIntoEnv(env, aliasFallback())
		}
	}
	if suppressBrowser {
		return applyAgyHeadlessProbeEnv(goos, home, env)
	}
	if updated, changed := applyLinuxHeadlessKeyringEnv(goos, home, env); changed {
		return updated
	}
	return env
}

// buildAgyProbeEnv constructs the child process environment for background agy
// probes (`agy models`, `agy usage --json`): process explicit proxy always wins,
// alias/shell rc only backfill missing keys, NO_PROXY is union-merged, and
// headless Linux keyring & browser-suppression env vars are applied.
func buildAgyProbeEnv(ctx context.Context, goos, home string, baseEnv []string, explicitEnv map[string]string, aliasFallback func() map[string]string) []string {
	return buildAgyEnv(ctx, goos, home, baseEnv, explicitEnv, aliasFallback, true)
}

// agyBackgroundEnv builds the child process environment for non-probe
// background agy processes (aside, aside stream, external headless send):
// inherits proxy safely with process precedence + NO_PROXY union merge and
// applies headless Linux keyring compatibility.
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

// agyHTTPProxyEnv resolves proxy env vars for Go HTTP probes (Gemini API and
// legacy Antigravity subusage fallback), honoring process > alias > shell rc
// for proxy endpoints and union-merging NO_PROXY.
func agyHTTPProxyEnv(ctx context.Context, home string, explicitEnv map[string]string) map[string]string {
	merged := mergeProxyMaps(extractProxyEnvSlice(os.Environ()), extractProxyEnvMap(explicitEnv))
	if !hasProxyEndpointMap(merged) {
		merged = mergeProxyMaps(merged, readShellProxyEnv(ctx, home))
	}
	return merged
}

// agyProxySelector builds an HTTP proxy selector honoring process env >
// proxyEnv fallback for HTTP_PROXY, HTTPS_PROXY, and ALL_PROXY (both cases),
// and union-merging NO_PROXY/no_proxy without dropping existing bypass entries.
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
