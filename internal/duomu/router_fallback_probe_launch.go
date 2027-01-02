package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	routerProbeTimeout  = 15 * time.Second
	nodeRouterProbePath = "/api/router-quota-probe"
	routerProbePrompt   = "Reply with one word: OK"
	probeHealthy        = "healthy"
	probeLimited        = "limited"
	probeError          = "error"
	probeUnsupported    = "unsupported"

	probeModelUnavailable = "model_unavailable" // reason code: the channel does not offer the model
)

// What Claude, OpenAI-style gateways and Gemini say about a model they do not offer.
var routerProbeModelErrRe = regexp.MustCompile(`(?i)(model_not_found|issue with the selected model|\bmodels?\b[^\n]{0,160}(?:does not exist|is not (?:found|supported)))`)

type routerQuotaProbe struct {
	Status          string    `json:"status"`
	CooldownEnd     time.Time `json:"cooldown_end,omitzero"`
	ResetWindowKind string    `json:"reset_window_kind,omitempty"`
	Reason          string    `json:"reason,omitempty"`
	ReasonCode      string    `json:"reason_code,omitempty"`
	SuggestPool     bool      `json:"suggest_pool,omitempty"`
	Handover        bool      `json:"handover,omitempty"`
	Waiting         bool      `json:"waiting,omitempty"`
	ResetAt         time.Time `json:"reset_at,omitzero"`
	Source          string    `json:"source,omitempty"`
}

type nodeRouterProbeReq struct {
	routerTargetRef
	Cwd string `json:"cwd,omitempty"`
}

func (s *Server) routerQuotaProbeOn(ctx context.Context, target routerTargetRef, cwd string) routerQuotaProbe {
	ctx, cancel := context.WithTimeout(ctx, routerProbeTimeout)
	defer cancel()
	if target.Machine == "" {
		return s.runRouterQuotaProbeInCwd(ctx, target, cwd)
	}
	client, err := s.herdr.Client(target.Machine)
	if err != nil {
		return routerQuotaProbe{Status: probeError, Reason: "目标电脑离线"}
	}
	// The destination uses its local launcher and credentials. It never
	// receives a transcript or returns the model's output or raw diagnostics.
	copy := target
	copy.Machine = ""
	var result routerQuotaProbe
	req := nodeRouterProbeReq{routerTargetRef: copy, Cwd: cwd}
	if err := nodeJSON(ctx, client, http.MethodPost, nodeRouterProbePath, req, &result); err != nil {
		var status *nodeStatusError
		if errors.As(err, &status) && status.Code == http.StatusNotFound {
			return routerQuotaProbe{Status: probeError, Reason: "目标电脑的 Duomu 版本不支持额度试探"}
		}
		return routerQuotaProbe{Status: probeError, Reason: "目标电脑未完成额度试探"}
	}
	return result
}

func (s *Server) nodeRouterQuotaProbe(w http.ResponseWriter, r *http.Request) {
	var req nodeRouterProbeReq
	if !decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), routerProbeTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, s.runRouterQuotaProbeInCwd(ctx, req.routerTargetRef, req.Cwd))
}

func (s *Server) runRouterQuotaProbe(ctx context.Context, target routerTargetRef) routerQuotaProbe {
	return s.runRouterQuotaProbeInCwd(ctx, target, "")
}

func (s *Server) runRouterQuotaProbeInCwd(ctx context.Context, target routerTargetRef, cwd string) routerQuotaProbe {
	curSup := s.currentSuper()
	if cwd == "" && curSup != nil && s.currentSuper().dir != "" {
		cwd = curSup.routerDir()
	}
	fail := func(reason string) routerQuotaProbe {
		return routerQuotaProbe{Status: probeError, Reason: reason}
	}
	kind := kinds[target.Kind]
	if kind != "claude" && kind != "codex" && kind != "agy" {
		return fail("该 Agent 不支持额度试探")
	}
	if !modelNameRe.MatchString(target.Model) || !modelNameRe.MatchString(target.Effort) ||
		(target.Alias != "" && !aliasNameRe.MatchString(target.Alias)) {
		return fail("启动选项无效")
	}
	select {
	case asideSlots <- struct{}{}:
		defer func() { <-asideSlots }()
	case <-ctx.Done():
		return fail("额度试探超时")
	}
	rawArgs, env := target.Args, map[string]string{}
	var alias *LauncherAlias
	if target.Alias != "" {
		var err error
		alias, err = s.aliasOn(ctx, "", target.Alias, kind)
		if err != nil {
			return fail("目标电脑上的启动别名不可用")
		}
		rawArgs = alias.launchArgs()
		for key, value := range alias.rawEnv {
			if routerProbeRoutingEnv(kind, key) {
				expanded, ok := routerProbeLauncherValue(value, alias.rawEnv)
				if !ok {
					return fail("无法确认启动别名的额度试探配置")
				}
				env[key] = expandTilde(expanded, s.home)
			}
		}
		target.Model, target.Effort = alias.Model, alias.Effort
	}
	bin, err := lookupBin(ctx, kind, s.home)
	if err != nil || bin == "" {
		return fail("目标电脑尚未安装该 Agent")
	}
	if kind == "agy" {
		return s.probeRouterGemini(ctx, bin, target, rawArgs, alias, cwd)
	}
	if kind == "codex" {
		var aliasEnv map[string]string
		if alias != nil {
			aliasEnv = alias.rawEnv
		}
		return s.probeRouterCodex(ctx, target, rawArgs, env, aliasEnv)
	}

	dir, err := os.MkdirTemp("", "duomu-router-quota-*")
	if err != nil {
		return fail("无法准备额度试探")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("router quota probe cleanup: %v", err)
		}
	}()
	var aliasEnv map[string]string
	if alias != nil {
		aliasEnv = alias.rawEnv
	}
	args, available := s.routerProbeClaudeArgs(target, rawArgs, env, aliasEnv)
	if !available {
		return fail("该启动配置未提供可隔离的额度试探")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = asideEnv(os.Environ())
	for k, v := range env {
		cmd.Env = setEnvKV(cmd.Env, k, v)
	}
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(routerProbePrompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr cappedBuf
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return fail("额度试探超时")
	}
	result := routerQuotaProbeResult(kind, stdout.String(), stderr.String(), err, time.Now())
	result.SuggestPool = result.SuggestPool || (target.AccountMode == RouterAccountSingle && alias != nil && alias.BaseURL != "")
	return result
}

func routerProbeRoutingEnv(kind, key string) bool {
	switch kind {
	case "claude":
		return strings.HasPrefix(key, "ANTHROPIC_") || key == "CLAUDE_CONFIG_DIR" ||
			slices.Contains([]string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_OAUTH_TOKEN"}, key)
	case "codex":
		return strings.HasPrefix(key, "OPENAI_") || key == "CODEX_HOME"
	default:
		return false
	}
}

// Resolve an alias's plain environment indirection without starting another
// interactive shell or evaluating a command substitution.
func routerProbeLauncherValue(value string, aliasEnv map[string]string) (string, bool) {
	if !shellOnly(value) {
		return value, true
	}
	ref, ok := strings.CutPrefix(value, "$")
	if !ok {
		return "", false
	}
	if inner, braces := strings.CutPrefix(ref, "{"); braces {
		ref, ok = strings.CutSuffix(inner, "}")
		if !ok {
			return "", false
		}
	}
	if !routerProbeEnvName.MatchString(ref) {
		return "", false
	}
	if direct, ok := aliasEnv[ref]; ok && !shellOnly(direct) {
		return direct, true
	}
	return os.LookupEnv(ref)
}

func (s *Server) routerProbeClaudeArgs(target routerTargetRef, raw []string, env, aliasEnv map[string]string) ([]string, bool) {
	const kind = "claude"
	root := cmp.Or(env["CLAUDE_CONFIG_DIR"], os.Getenv("CLAUDE_CONFIG_DIR"), claudeRoot(s.home))
	if shellOnly(root) {
		root = os.ExpandEnv(root)
		if root == "" || shellOnly(root) {
			return nil, false
		}
		env["CLAUDE_CONFIG_DIR"] = root
	}
	settings := claudeSettingsAt(root)
	settings.Env = maps.Clone(settings.Env)
	ensureMap(&settings.Env)
	if value := flagValue(raw, "--settings"); value != "" {
		if strings.HasPrefix(strings.TrimSpace(value), "{") {
			var configured claudeSettings
			if err := json.Unmarshal([]byte(value), &configured); err != nil {
				return nil, false
			}
			settings.Model = cmp.Or(configured.Model, settings.Model)
			mergeRouterProbeEnv(kind, settings.Env, configured.Env)
		} else {
			configured := claudeSettingsFile(expandIn(s.home, value))
			settings.Model = cmp.Or(configured.Model, settings.Model)
			mergeRouterProbeEnv(kind, settings.Env, configured.Env)
		}
	}
	for key, value := range settings.Env {
		if routerProbeRoutingEnv(kind, key) {
			if _, ok := env[key]; !ok {
				env[key] = value
			}
		}
	}
	target.Model = cmp.Or(target.Model, settings.Model, env["ANTHROPIC_MODEL"])
	if model := flagValue(raw, "--model"); model != "" {
		target.Model = model
	}
	env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = "1"
	env["CLAUDE_CODE_MAX_RETRIES"] = "0"
	env["MAX_THINKING_TOKENS"] = "0"
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	model, modelOK := routerProbeLauncherValue(target.Model, aliasEnv)
	effort, effortOK := routerProbeLauncherValue(target.Effort, aliasEnv)
	if !modelOK || !effortOK || !modelNameRe.MatchString(model) || !modelNameRe.MatchString(effort) {
		return nil, false
	}
	args := asideArgs(routerView{Kind: kind, Model: model, Effort: effort}, "")
	return append(args, "--system-prompt", "Respond to the health check with one word."), true
}

func mergeRouterProbeEnv(kind string, target, fallback map[string]string) {
	for k, v := range fallback {
		if target != nil && routerProbeRoutingEnv(kind, k) {
			target[k] = v
		}
	}
}

func routerQuotaProbeResult(kind, stdout, stderr string, runErr error, now time.Time) routerQuotaProbe {
	diagnostics := stderr + "\n" + stdout
	if runErr == nil {
		switch kind {
		case "claude":
			if result, err := claudeAsideReply([]byte(stdout)); err == nil && strings.TrimSpace(result) != "" {
				return routerQuotaProbe{Status: probeHealthy}
			}
		}
	}
	code, _ := extractExplicitHTTPStatus(diagnostics)
	if code == http.StatusTooManyRequests || classifyRouterQuotaError(diagnostics) != quotaNone {
		reset, _ := extractQuotaResetHint(diagnostics, now)
		return routerQuotaProbe{Status: probeLimited, Reason: "该通道仍受额度限制", ResetAt: reset, SuggestPool: isLockedAccount429(diagnostics)}
	}
	if routerProbeModelErrRe.MatchString(diagnostics) || routerModelErrRe.MatchString(diagnostics) {
		return routerQuotaProbe{Status: probeError, Reason: "模型不可用", ReasonCode: probeModelUnavailable}
	}
	lower := strings.ToLower(diagnostics)
	if code == http.StatusUnauthorized || code == http.StatusForbidden || strings.Contains(lower, "unauthorized") || strings.Contains(lower, "not logged in") {
		return routerQuotaProbe{Status: probeError, Reason: "该通道的登录或凭据无效"}
	}
	reason := "模型未返回有效响应，请检查网络或启动设置"
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			reason = fmt.Sprintf("试探进程退出（%d），请检查启动设置", ee.ExitCode())
		}
	}
	return routerQuotaProbe{Status: probeError, Reason: reason}
}
