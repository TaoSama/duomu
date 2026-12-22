package duomu

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Agent kinds Collie offers in its launcher, mapped to herdr's --kind values.
// resumeArgs open an agent on an earlier conversation of its own.
func resumeArgs(agent, session string) []string {
	if session == "" {
		return nil
	}
	switch agent {
	case "claude":
		return []string{"--resume", session}
	case "codex":
		return []string{"resume", session}
	case "agy":
		return []string{"--conversation", session}
	}
	return nil
}

// isResumeLaunch reports whether args open an existing conversation rather
// than a brand-new session.
func isResumeLaunch(kind string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch kinds[kind] {
	case "claude":
		return claudeIsResume(args)
	case "codex":
		sub := codexSubcommand(args)
		return sub == "resume" || sub == "fork"
	case "agy":
		return agyIsResume(args)
	}
	return false
}

func parseFlagBool(v string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

// claudeIsResume reports whether Claude CLI args contain an active resume or
// continue flag, skipping values consumed by other options and stopping at "--".
func claudeIsResume(args []string) bool {
	resumed, cont := false, false
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			break
		}
		if !strings.HasPrefix(w, "-") {
			continue
		}
		name, val, hasEq := strings.Cut(w, "=")
		switch name {
		case "--resume", "-r":
			resumed = true
			if !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case "--continue", "-c":
			if hasEq {
				cont = parseFlagBool(val)
			} else {
				cont = true
			}
		case "--add-dir", "--agent", "--agents", "--allowedTools", "--allowed-tools",
			"--append-system-prompt", "--append-system-prompt-file", "--autocompact",
			"--betas", "--disallowedTools", "--disallowed-tools", "--effort",
			"--fallback-model", "--input-format", "--json-schema", "--max-budget-usd",
			"--max-turns", "--mcp-config", "--model", "--name", "-n", "--output-format",
			"--permission-mode", "--plugin-dir", "--session-id", "--setting-sources",
			"--settings", "--system-prompt", "--system-prompt-file", "--tools":
			if !hasEq {
				i++
			}
		}
	}
	return resumed || cont
}

// agyIsResume parses AGY CLI flags using Go flag semantics: flag parsing stops
// at "--" or the first non-flag positional argument, value-taking flags consume
// the next token, and boolean --continue/-c honors explicit =true/=false values.
func agyIsResume(args []string) bool {
	var convID string
	cont := false
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" || !strings.HasPrefix(w, "-") || w == "-" {
			break
		}
		trimmed := strings.TrimPrefix(w, "--")
		if trimmed == w {
			trimmed = strings.TrimPrefix(w, "-")
		}
		name, val, hasEq := strings.Cut(trimmed, "=")
		switch name {
		case "conversation", "resume", "r":
			if hasEq {
				convID = val
			} else if i+1 < len(args) {
				i++
				convID = args[i]
			}
		case "continue", "c":
			if hasEq {
				cont = parseFlagBool(val)
			} else {
				cont = true
			}
		case "add-dir", "agent", "effort", "hub-port", "i", "prompt-interactive",
			"input-format", "json-schema", "log-file", "mode", "model",
			"output-format", "p", "print", "prompt", "print-timeout", "project",
			"settings":
			if !hasEq {
				i++
			}
		}
	}
	return cont || convID != ""
}

// codexSubcommand returns the first positional subcommand in Codex CLI args,
// skipping top-level flags and their values. Anything after "--" is a prompt.
func codexSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return ""
		}
		if !strings.HasPrefix(w, "-") {
			return w
		}
		if strings.Contains(w, "=") {
			continue
		}
		switch w {
		case "-c", "--config", "--enable", "--disable", "--remote", "--remote-auth-token-env",
			"-i", "--image", "-m", "--model", "--local-provider", "-p", "--profile",
			"-s", "--sandbox", "-C", "--cd", "--add-dir", "-a", "--ask-for-approval":
			i++
		}
	}
	return ""
}

var kinds = map[string]string{
	"claude":      "claude",
	"codex":       "codex",
	"antigravity": "agy",
	"agy":         "agy",
}

// maxNameLen bounds an agent's name (nameRe).
const maxNameLen = 32

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

const nodeLaunchAgentPath = "/api/agents/launch"
const launchPromptRetryWindow = 45 * time.Second

// agentLaunchRequest is the body of POST /api/agents and the internal
// handover launch path.
type agentLaunchRequest struct {
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	Cwd        string   `json:"cwd"`
	Prompt     string   `json:"prompt"`
	Label      string   `json:"label"`
	Args       []string `json:"args"`
	Model      string   `json:"model"`  // "" = the agent's own default
	Effort     string   `json:"effort"` // likewise
	RequireCwd bool     `json:"require_cwd"`
	Alias      string   `json:"alias"` // a launcher alias in this computer's shell to start through
}

// launchAgent opens a fresh herdr workspace in cwd and starts an agent in its
// shell pane, optionally handing it a first task.
func (s *Server) launchAgent(w http.ResponseWriter, r *http.Request) {
	var body agentLaunchRequest
	if !decode(w, r, &body) {
		return
	}
	if !modelNameRe.MatchString(body.Model) || !modelNameRe.MatchString(body.Effort) {
		writeJSON(w, 400, map[string]any{"error": "invalid model or effort"})
		return
	}
	if body.Kind != "shell" {
		if _, ok := kinds[body.Kind]; !ok {
			writeJSON(w, 400, map[string]any{"error": "unsupported agent kind"})
			return
		}
	}
	cwd, fallback, err := s.resolveLaunchCwd(body, body.RequireCwd || r.URL.Path == nodeLaunchAgentPath)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if body.Kind == "shell" {
		s.openShell(w, r, cwd, body.Label, fallback)
		return
	}
	status, payload := s.runAgentLaunch(r.Context(), body, cwd, fallback, !isResumeLaunch(body.Kind, body.Args))
	writeJSON(w, status, payload)
}

// resolveLaunchCwd applies the checked vs permissive directory resolution of
// /api/agents. A checked launch rejects missing directories; the permissive
// path falls back to home and records why.
func (s *Server) resolveLaunchCwd(body agentLaunchRequest, checked bool) (cwd, fallback string, err error) {
	if checkedLaunchDir(checked, body.Cwd) {
		dir, err := launchDir(s.home, body.Cwd)
		if err != nil {
			return "", "", err
		}
		return dir, "", nil
	}
	dir, err := resolveDir(s.home, body.Cwd)
	cwd, fallback = orHome(s.home, dir, err)
	return cwd, fallback, nil
}

// runAgentLaunch starts a non-shell agent in an already resolved cwd and
// returns the HTTP status and JSON payload the handler would write.
func (s *Server) runAgentLaunch(ctx context.Context, body agentLaunchRequest, cwd, fallback string, userCreated bool) (int, map[string]any) {
	kind, _ := kinds[body.Kind]
	if body.Name == "" {
		body.Name = s.freeName(ctx, body.Kind)
	}
	if !nameRe.MatchString(body.Name) || (body.Name == routerName && !s.node) {
		return 400, map[string]any{"error": "name must be lowercase letters, digits, - or _ (max 32), starting with a letter; 'collie' is reserved"}
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	label := body.Label
	if label == "" {
		label = body.Name
	}
	var alias *LauncherAlias
	if body.Alias != "" {
		a, err := s.aliasOn(ctx, "", body.Alias, kind)
		if err != nil {
			return 400, map[string]any{"error": err.Error()}
		}
		alias = a // it runs its own model: aliasArgs drops --model
	}
	args := append(modelArgs(body.Kind, body.Model, body.Effort), body.Args...)
	_, explicitEffort := launchFlags(kind, args)
	args, run, err := s.resolveLaunchEffort(ctx, "", kind, alias, args, explicitEffort != "")
	if err != nil {
		return 400, map[string]any{"error": err.Error()}
	}
	paneID, wsID, err := s.startPreparedAgent(ctx, "", kind, body.Name, cwd, label, alias, args, nil)
	if paneID != "" {
		s.herdr.RememberRun(paneID, run[0], run[1])
		s.seen.attachDB(s.supDB())
		var he *HerdrError
		launchOK := err == nil || (errors.As(err, &he) && he.Code == "agent_not_ready")
		if userCreated && launchOK {
			s.seen.RecordUserStart(paneID, s.seen.clock())
		} else {
			s.seen.RecordStart(paneID, s.seen.clock())
		}
	}
	if err != nil {
		var he *HerdrError
		if errors.As(err, &he) && he.Code == "agent_not_ready" {
			return 202, withCwd(map[string]any{"pane_id": paneID, "workspace_id": wsID, "warning": "agent 启动时停在了一个对话框上，请在页面里处理"}, cwd, fallback)
		}
		return 502, map[string]any{"error": err.Error(), "pane_id": paneID, "workspace_id": wsID}
	}
	if p := strings.TrimSpace(body.Prompt); p != "" {
		// A fresh agent takes a few seconds before it takes input.
		var err error
		for wait := time.Now().Add(launchPromptRetryWindow); ; {
			err = s.herdr.Prompt(ctx, paneID, p)
			if err == nil || !retryableLaunchPrompt(err) || time.Now().After(wait) || ctx.Err() != nil {
				break
			}
			time.Sleep(1500 * time.Millisecond)
		}
		if err != nil {
			return 202, withCwd(map[string]any{"pane_id": paneID, "workspace_id": wsID, "warning": "已启动，但第一个任务发送失败：" + err.Error()}, cwd, fallback)
		}
		s.seen.markUsed(paneID)
	}
	return 200, withCwd(map[string]any{"pane_id": paneID, "workspace_id": wsID}, cwd, fallback)
}

// retryableLaunchPrompt covers startup states where the same first prompt can
// be submitted safely. A genuinely blocked agent may be showing a question or
// permission dialog, so only herdr's transient working state is retried.
func retryableLaunchPrompt(err error) bool {
	var he *HerdrError
	if !errors.As(err, &he) {
		return false
	}
	return he.Code == "agent_not_ready" || he.Code == "agent_not_found" ||
		(he.Code == "agent_blocked" && he.Message == "agent is working")
}

// openShell opens a plain terminal: a herdr workspace in cwd, no agent.
func (s *Server) openShell(w http.ResponseWriter, r *http.Request, cwd, label, fallback string) {
	if label == "" {
		label = filepath.Base(cwd)
		if cwd == s.home {
			label = "~"
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	wsID, paneID, err := s.herdr.CreateWorkspace(ctx, "", cwd, label)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, withCwd(map[string]any{"pane_id": paneID, "workspace_id": wsID}, cwd, fallback))
}

type workspaceCreatedCtxKey struct{}

// withWorkspaceCreatedCallback attaches a hook invoked immediately after
// createWorkspace returns a pane and workspace ID, before readiness polling
// begins, so callers can persist IDs and react to concurrent stops right away.
func withWorkspaceCreatedCallback(ctx context.Context, fn func(paneID, wsID string)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, workspaceCreatedCtxKey{}, fn)
}

func notifyWorkspaceCreated(ctx context.Context, paneID, wsID string) {
	if ctx == nil || (paneID == "" && wsID == "") {
		return
	}
	if fn, ok := ctx.Value(workspaceCreatedCtxKey{}).(func(paneID, wsID string)); ok && fn != nil {
		fn(paneID, wsID)
	}
}

// startAgentAs creates a workspace in cwd and starts a herdr agent in its
// pane, through a launcher alias in that computer's shell (nil: the agent's
// own command). An "agent_not_ready" error means the agent is up but sitting
// on a dialog.
func (s *Server) startAgentAs(ctx context.Context, machine, herdrKind, name, cwd, label string, alias *LauncherAlias, args []string) (paneID, wsID string, err error) {
	return s.startAgentWithEnv(ctx, machine, herdrKind, name, cwd, label, alias, args, nil)
}

func (s *Server) startAgentWithEnv(ctx context.Context, machine, herdrKind, name, cwd, label string, alias *LauncherAlias, args []string, env map[string]string) (paneID, wsID string, err error) {
	args, _, err = s.resolveLaunchEffort(ctx, machine, herdrKind, alias, args, false)
	if err != nil {
		return "", "", err
	}
	return s.startPreparedAgent(ctx, machine, herdrKind, name, cwd, label, alias, args, env)
}

func (s *Server) startPreparedAgent(ctx context.Context, machine, herdrKind, name, cwd, label string, alias *LauncherAlias, args []string, env map[string]string) (paneID, wsID string, err error) {
	if err := s.agentMissing(machine, herdrKind); err != nil {
		return "", "", err
	}
	trustArgs := args
	if alias != nil {
		trustArgs = append(append([]string{}, alias.launchArgs()...), args...)
	}
	s.trustForStart(ctx, machine, herdrKind, cwd, alias, env, trustArgs)
	wsID, paneID, err = s.herdr.createWorkspace(ctx, machine, cwd, label, env)
	if err != nil {
		return "", "", err
	}
	notifyWorkspaceCreated(ctx, paneID, wsID)
	if ctx.Err() != nil {
		return paneID, wsID, ctx.Err()
	}
	if alias != nil {
		err = s.startThroughAlias(ctx, paneID, name, herdrKind, alias, args)
	} else {
		err = s.herdrStart(ctx, paneID, name, herdrKind, args)
	}
	s.noteStarted(paneID, name, err)
	return paneID, wsID, err
}

// noteStarted records an agent that came up in paneID as name (err nil or
// "agent_not_ready": up, on a dialog).
func (s *Server) noteStarted(paneID, name string, err error) {
	var he *HerdrError
	if err == nil || (errors.As(err, &he) && he.Code == "agent_not_ready") {
		s.herdr.Remember(paneID, name)
	}
}

// herdrStart has herdr start the agent in paneID's shell.
func (s *Server) herdrStart(ctx context.Context, paneID, name, herdrKind string, args []string) (err error) {
	// A brand-new shell needs a moment to reach its prompt; retry until herdr
	// accepts the pane or we run out of patience.
	params := map[string]any{"name": name, "kind": herdrKind, "pane_id": paneID, "timeout_ms": 60000}
	if len(args) > 0 {
		params["args"] = args
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		err = s.herdr.Call(ctx, "agent.start", params, nil)
		var he *HerdrError
		if err == nil || !errors.As(err, &he) || he.Code == "agent_not_ready" || time.Now().After(deadline) ||
			strings.Contains(he.Code, "name") {
			break
		}
		if err := sleepCtx(ctx, 600*time.Millisecond); err != nil {
			return err
		}
	}
	return err
}

// listDirs powers the directory picker in the launcher.
func (s *Server) listDirs(w http.ResponseWriter, r *http.Request) {
	if dir := r.URL.Query().Get("canonical"); filepath.IsAbs(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"canonical": real})
		return
	}
	dir, err := resolveDir(s.home, r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	out := []string{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() || (e.Type()&os.ModeSymlink != 0 && isDir(filepath.Join(dir, e.Name()))) {
			out = append(out, e.Name())
		}
		if len(out) >= 300 {
			break
		}
	}
	writeJSON(w, 200, map[string]any{"path": dir, "display": s.tilde(dir), "parent": filepath.Dir(dir), "dirs": out})
}
