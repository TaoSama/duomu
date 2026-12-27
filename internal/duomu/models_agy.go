package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// runCmdInOwnSession runs cmd in its own session (Setsid) and returns a
// non-nil cleanup function that kills the process group. Callers must defer
// cleanup() so any helper spawned in the same session stays alive only until
// the caller finishes (for example, an outer HTTP fallback).
func runCmdInOwnSession(cmd *exec.Cmd) (func(), error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return func() {}, err
	}
	pgid := cmd.Process.Pid
	cleanup := func() {
		if pgid > 0 {
			pid := pgid
			pgid = 0
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	return cleanup, cmd.Wait()
}

const (
	modelErrNotInstalled  = "not_installed"
	modelErrAuthRequired  = "auth_required"
	modelErrNetworkError  = "network_error"
	modelErrCommandFailed = "command_failed"
)

// Antigravity names a model with its thinking level ("gemini-3.8-flash-high",
// "Gemini 3.8 Flash (High)"), and takes the same pick as --model
// gemini-3.8-flash --effort high; a model whose id names no level (Claude's)
// takes no --effort. So its list is shown as models and their levels, as
// Codex's is. settings.json keeps the default by its display name.

var (
	agyModelRe         = regexp.MustCompile(`^([[:alnum:]][[:alnum:]._-]*)(?:[ ]*\t[ \t]*| {2,})(\S.*)$`)
	agyModelANSI       = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	agyLevelRe         = regexp.MustCompile(`^(.+)-(` + strings.Join(effortOrder, "|") + `)$`)
	agyNameRe          = regexp.MustCompile(`^(.+) \((?i:(` + strings.Join(effortOrder, "|") + `))\)$`)
	agyProxyHTTP407Re  = regexp.MustCompile(`(?i)\b(?:http(?:/\d(?:\.\d)?)?(?:\s+(?:error|code))?|status(?:\s*_?\s*code)?|code|response)[\s:=]+\(?407\)?\b`)
	agyConnectStatusRe = regexp.MustCompile(`(?i)\bCONNECT(?:\s+(?:[\w.-]+|\[[\w:.%-]+\]):\d+)?(?:\s*:\s*|\s+)(?:HTTP/\d(?:\.\d)?\s+)?([1-5]\d{2})\b`)
	// Matches explicit proxy-response / CONNECT-tunnel failure lines (Go
	// proxyconnect, curl, Node tunnel/undici, Python urllib3) without matching
	// outbound request headers (e.g. Proxy-Authorization) or proxy config logs
	// printed alongside a genuine upstream 401/403.
	agyProxyResponseErrRe = regexp.MustCompile(`(?i)(?:` +
		`\bproxyconnect\b|` +
		`\bproxyerror\b|` +
		`\bproxy-authenticate\b|` +
		`\bproxy[\s-]+auth(?:entication)?\s+(?:required|failed|error|rejected|invalid)\b|` +
		`\btunnel(?:ing)?\s+(?:connection|socket)\s*(?::\s*)?(?:401|403|407|forbidden|unauthorized|failed|could not be established)\b|` +
		`\bconnect\s+tunnel\s+failed\b|` +
		`\b(?:received\s+http\s+code|http(?:/\d(?:\.\d)?)?\s+(?:code|status)?|status(?:\s*_?\s*code)?)\s*[:=]?\s*(?:401|403|407)\s+from\s+proxy\b|` +
		`\b(?:error\s+connecting\s+to\s+proxy|cannot\s+connect\s+to\s+proxy|proxy\s+connect\s+(?:aborted|failed|rejected))\b` +
		`)`)
)

// agySplit: the model and level an Antigravity model id names ("" when it
// names none).
func agySplit(id string) (model, effort string) {
	if m := agyLevelRe.FindStringSubmatch(id); m != nil {
		return m[1], m[2]
	}
	return id, ""
}

// agySplitOrName extracts the level from either an Antigravity variant id
// ("gemini-fixture-low") or display name ("Gemini Fixture (Low)").
func agySplitOrName(id string) (model, effort string) {
	if model, effort = agySplit(id); effort != "" {
		return model, effort
	}
	if m := agyNameRe.FindStringSubmatch(id); m != nil {
		return m[1], strings.ToLower(m[2])
	}
	return id, ""
}

// agyRoot is Antigravity CLI's own directory.
func agyRoot(home string) string {
	if d := filepath.Join(home, ".gemini", "antigravity-cli"); isDir(d) {
		return d
	}
	return filepath.Join(home, ".gemini", "antigravity")
}

// The HTTP catalog cache controls when to probe, including explicit refresh.
// Keep the last successful raw variants for launch-time effort and alias lookup.
var agyListCache = struct {
	sync.Mutex
	list []ModelOpt
}{}

func agyVariants(ctx context.Context, home string) []ModelOpt {
	variants, _, _ := probeAgyVariants(ctx, home, nil)
	return variants
}

func probeAgyVariants(ctx context.Context, home string, aliasFallback func() map[string]string) ([]ModelOpt, string, string) {
	bin := findBin("agy", home)
	if bin == "" {
		return nil, modelErrNotInstalled, agyModelErrorSummary(modelErrNotInstalled)
	}
	cmd := exec.CommandContext(ctx, bin, "models")
	if home != "" {
		if fi, err := os.Stat(home); err == nil && fi.IsDir() {
			cmd.Dir = home
		}
	}
	env := buildAgyProbeEnv(ctx, runtime.GOOS, home, asideEnv(os.Environ()), nil, aliasFallback)
	cmd.Env = setEnvKV(env, "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	var stdout, stderr cappedBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cleanup, err := runCmdInOwnSession(cmd)
	defer cleanup()
	outStr := stdout.String()
	if err != nil {
		code := classifyAgyModelsFailure(ctx, outStr, stderr.String(), err)
		return nil, code, agyModelErrorSummary(code)
	}
	list := parseAgyModels(outStr)
	if len(list) > 0 {
		agyListCache.Lock()
		agyListCache.list = list
		agyListCache.Unlock()
		return list, "", ""
	}
	code := classifyAgyModelsFailure(ctx, outStr, stderr.String(), nil)
	return nil, code, agyModelErrorSummary(code)
}

func classifyAgyModelsFailure(ctx context.Context, stdout, stderr string, runErr error) string {
	if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
		return modelErrNotInstalled
	}
	if ctx.Err() == context.DeadlineExceeded || errors.Is(runErr, context.DeadlineExceeded) {
		return modelErrNetworkError
	}
	combined := stderr + "\n" + stdout
	lower := strings.ToLower(combined)
	if isAgyProxyError(combined) {
		return modelErrNetworkError
	}
	if isAgyAuthError(combined) ||
		strings.Contains(lower, "gnome-keyring") ||
		strings.Contains(lower, "secret service") ||
		strings.Contains(lower, "keyring") ||
		strings.Contains(lower, "keychain") ||
		strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "please login") ||
		strings.Contains(lower, "sign in") {
		return modelErrAuthRequired
	}
	for _, needle := range []string{
		"proxyconnect",
		"proxy",
		"dial tcp",
		"connection refused",
		"connection reset",
		"no such host",
		"network is unreachable",
		"i/o timeout",
		"timed out",
		"timeout",
		"tls:",
		"x509:",
		"econnrefused",
		"etimedout",
		"enotfound",
		"could not resolve",
		"failed to connect",
		"unable to connect",
		"socket hang up",
		"fetch failed",
		"context deadline exceeded",
	} {
		if strings.Contains(lower, needle) {
			return modelErrNetworkError
		}
	}
	if strings.TrimSpace(stdout) == "[]" {
		return modelErrAuthRequired
	}
	return modelErrCommandFailed
}

// isAgyProxyError recognizes proxy-layer / CONNECT-tunnel authentication and
// rejection errors per line before account auth checks so proxy failures are
// not misclassified as signed-out credentials, while mixed logs containing
// proxy config plus a genuine upstream 401/403 still classify as auth_required.
func isAgyProxyError(combined string) bool {
	for _, line := range strings.Split(combined, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, m := range agyConnectStatusRe.FindAllStringSubmatch(line, -1) {
			if m[1][0] != '2' {
				return true
			}
		}
		if code, ok := extractExplicitHTTPStatus(line); ok && code == http.StatusProxyAuthRequired {
			return true
		}
		if line == "407" || agyProxyHTTP407Re.MatchString(line) || agyProxyResponseErrRe.MatchString(line) {
			return true
		}
	}
	return false
}

// agyModelErrorSummary returns a fixed, credential-free summary for each
// structured failure code so raw stderr/proxy URLs never cross the API boundary.
func agyModelErrorSummary(code string) string {
	switch code {
	case modelErrNotInstalled:
		return "未找到对应的 Agent CLI"
	case modelErrAuthRequired:
		return "未登录或凭据不可用，请重新登录"
	case modelErrNetworkError:
		return "网络或代理连接失败，请检查代理配置"
	case modelErrCommandFailed:
		return "模型探测命令执行失败"
	default:
		return ""
	}
}

func parseAgyModels(out string) []ModelOpt {
	var list []ModelOpt
	for _, line := range strings.Split(agyModelANSI.ReplaceAllString(out, ""), "\n") {
		if m := agyModelRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			id, label := m[1], m[2]
			if looksLikeAgyDiagnosticLine(id, label) {
				continue
			}
			list = append(list, ModelOpt{ID: id, Label: label})
		}
	}
	return list
}

func looksLikeAgyDiagnosticLine(id, label string) bool {
	lowerID := strings.ToLower(id)
	switch lowerID {
	case "error", "err", "fatal", "warn", "warning", "panic", "traceback":
		return true
	}
	lowerLabel := strings.ToLower(label)
	return strings.Contains(label, "://") ||
		strings.Contains(lowerLabel, "bearer ") ||
		strings.Contains(lowerLabel, "ya29.")
}

// agyKnownVariants: the list as last asked, without asking.
func agyKnownVariants() []ModelOpt {
	agyListCache.Lock()
	defer agyListCache.Unlock()
	return agyListCache.list
}

// agySettingsModel: the model a settings.json (or --settings, inline JSON or
// a file) picks, as an id: settings name it by display name, found in list.
func agySettingsModel(home, settings string, list []ModelOpt) string {
	b := []byte(settings)
	if !strings.HasPrefix(strings.TrimSpace(settings), "{") {
		var err error
		if b, err = os.ReadFile(expandIn(home, settings)); err != nil {
			return ""
		}
	}
	var c struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(b, &c) != nil || c.Model == "" {
		return ""
	}
	for _, v := range list {
		if v.Label == c.Model || v.ID == c.Model {
			return v.ID
		}
	}
	return c.Model
}

// agyDefault: the model new sessions start with, by id when list knows it.
func agyDefault(home string, list []ModelOpt) string {
	return agySettingsModel(home, filepath.Join(agyRoot(home), "settings.json"), list)
}

func (s *Server) agyModels(ctx context.Context, info *ModelInfo) bool {
	variants, errCode, errMsg := probeAgyVariants(ctx, s.home, func() map[string]string {
		return s.agyAliasProxyEnv(ctx)
	})
	s.fillAgyModels(info, variants)
	if len(variants) == 0 {
		info.ErrorCode = errCode
		info.Error = errMsg
		return false
	}
	return true
}

func (s *Server) fillAgyModels(info *ModelInfo, variants []ModelOpt) {
	info.Default, info.DefaultEffort = agySplit(agyDefault(s.home, variants))
	byID := map[string]int{}
	for _, v := range variants {
		id, effort := agySplit(v.ID)
		i, ok := byID[id]
		if !ok {
			label := v.Label
			if effort != "" {
				if m := agyNameRe.FindStringSubmatch(label); m != nil {
					label = m[1]
				}
			}
			i, byID[id] = len(info.Models), len(info.Models)
			info.Models = append(info.Models, ModelOpt{ID: id, Label: label, Efforts: []string{}}) // empty: takes no --effort
		}
		if effort != "" && !slices.Contains(info.Models[i].Efforts, effort) {
			info.Models[i].Efforts = append(info.Models[i].Efforts, effort)
		}
	}
	for i := range info.Models {
		slices.SortFunc(info.Models[i].Efforts, func(a, b string) int {
			return cmp.Compare(slices.Index(effortOrder, a), slices.Index(effortOrder, b))
		})
	}
	// Every model here names its own levels, so the agent's are what "the
	// default model" offers: those of the one settings.json picks.
	if i, ok := byID[info.Default]; ok {
		info.Efforts = info.Models[i].Efforts
		info.Models[i].DefaultEffort = info.DefaultEffort
	} else if len(info.Models) > 0 {
		info.Efforts = unionEfforts(info.Models)
	}
}
