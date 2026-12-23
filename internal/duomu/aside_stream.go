package duomu

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// nodeAsideStreamPath streams one preview/side-chat question from a node over SSE.
const nodeAsideStreamPath = "/api/aside/stream"

// asideStreamArgs builds an isolated one-shot CLI invocation configured for
// incremental JSON line streaming where supported (Claude and Antigravity).
// Codex streaming previews always run over minimal direct HTTP without CLI context/tools.
func asideStreamArgs(router routerView, out string) []string {
	if kinds[router.Kind] == "agy" {
		return agyAsideArgs(router)
	}
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--no-session-persistence", "--setting-sources", "",
		"--settings", `{"disableAllHooks":true}`, "--tools", "", "--strict-mcp-config",
		"--mcp-config", `{"mcpServers":{}}`, "--disable-slash-commands"}
	return append(args, modelArgs(router.Kind, router.Model, router.Effort)...)
}

// asideStreamOn streams a one-shot Router preview on machine ("" for local hub,
// or over the tunnel to a remote node). Falls back to synchronous nodeAside only
// when an older remote node returns 404 for nodeAsideStreamPath.
func (s *Server) asideStreamOn(ctx context.Context, machine string, run asideRun, onDelta func(string) error) (string, error) {
	if machine == "" {
		return s.runAsideStream(ctx, run, onDelta)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(run)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node"+nodeAsideStreamPath, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		reply, aerr := s.asideOn(ctx, machine, run)
		if aerr != nil {
			return "", aerr
		}
		if reply != "" && onDelta != nil {
			if werr := onDelta(reply); werr != nil {
				return reply, werr
			}
		}
		return reply, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && strings.TrimSpace(e.Error) != "" {
			return "", errors.New(redactAgyErrorText(strings.TrimSpace(e.Error)))
		}
		return "", fmt.Errorf("node aside stream HTTP %d", resp.StatusCode)
	}

	reader := bufio.NewReaderSize(resp.Body, 16*1024)
	var full strings.Builder
	var eventName string
	var dataLines []string
	var gotDone bool
	var streamErr error

	dispatch := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		raw := strings.Join(dataLines, "\n")
		name := eventName
		eventName = ""
		dataLines = nil
		switch name {
		case "chunk":
			var ev struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal([]byte(raw), &ev) == nil && ev.Delta != "" {
				full.WriteString(ev.Delta)
				if onDelta != nil {
					return onDelta(ev.Delta)
				}
			}
		case "done":
			var ev struct {
				Reply string `json:"reply"`
			}
			if json.Unmarshal([]byte(raw), &ev) == nil {
				if full.Len() == 0 && ev.Reply != "" {
					full.WriteString(ev.Reply)
					if onDelta != nil {
						if err := onDelta(ev.Reply); err != nil {
							return err
						}
					}
				}
				gotDone = true
			}
		case "error":
			var ev struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			msg := "远端流式预览中断"
			if json.Unmarshal([]byte(raw), &ev) == nil && strings.TrimSpace(ev.Error) != "" {
				msg = redactAgyErrorText(strings.TrimSpace(ev.Error))
			}
			if ev.Code == "truncated" {
				streamErr = fmt.Errorf("%w: %s", errSmallModelTruncated, strings.TrimPrefix(msg, errSmallModelTruncated.Error()+": "))
			} else {
				streamErr = errors.New(msg)
			}
			return streamErr
		}
		return nil
	}

	for {
		line, rerr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if err := dispatch(); err != nil {
					return full.String(), err
				}
			} else if strings.HasPrefix(trimmed, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if err := dispatch(); err != nil {
					return full.String(), err
				}
				break
			}
			return full.String(), rerr
		}
	}
	if streamErr != nil {
		return full.String(), streamErr
	}
	if !gotDone {
		return full.String(), errors.New("远端流式预览未收到结束信号")
	}
	return strings.TrimSpace(full.String()), nil
}

// nodeAsideStream is the node side of asideStreamOn.
func (s *Server) nodeAsideStream(w http.ResponseWriter, r *http.Request) {
	var run asideRun
	if !decode(w, r, &run) {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)

	writeEv := func(event string, data any) error {
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteString("\ndata: ")
		buf.Write(raw)
		buf.WriteString("\n\n")
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	var writeErr error
	reply, err := s.runAsideStream(r.Context(), run, func(delta string) error {
		writeErr = writeEv("chunk", map[string]string{"delta": delta})
		return writeErr
	})
	if writeErr != nil || r.Context().Err() != nil {
		return
	}
	if err != nil {
		errMsg := redactAgyErrorText(err.Error())
		payload := map[string]string{"error": errMsg}
		if errors.Is(err, errSmallModelTruncated) {
			payload["code"] = "truncated"
			payload["error"] = strings.TrimPrefix(errMsg, errSmallModelTruncated.Error()+": ")
		}
		_ = writeEv("error", payload)
		return
	}
	_ = writeEv("done", map[string]string{"reply": reply})
}

func (s *Server) runAsideStream(ctx context.Context, run asideRun, onDelta func(string) error) (string, error) {
	bin := kinds[run.Kind]
	if !asideSupports(bin) {
		return "", fmt.Errorf("aside does not run %q", run.Kind)
	}
	path := findBin(bin, s.home)
	if path == "" {
		return "", fmt.Errorf("%s not found", bin)
	}
	var keep []string
	model, profile := run.Model, ""
	via, aliasEnv := "", map[string]string{}
	if run.Alias != "" {
		a, err := s.aliasOn(ctx, "", run.Alias, bin)
		if err != nil {
			return "", err
		}
		keep, profile, err = asideAliasArgs(bin, a.launchArgs(), s.home)
		if err != nil {
			return "", err
		}
		via = a.Via
		for k, v := range a.rawEnv {
			if !strings.HasPrefix(k, "DUOMU_") && !strings.HasPrefix(k, "COLLIE_") {
				aliasEnv[k] = expandTilde(v, s.home)
			}
		}
		m, e := launchFlags(bin, keep)
		if m != "" {
			model, run.Model = m, ""
		}
		if run.Preview && run.Effort != "" && (bin != "agy" || agyTakesEffort(model)) {
			if e != "" && bin != "codex" {
				keep = withoutEffortFlag(keep)
			}
		} else if e != "" || (bin == "agy" && !agyTakesEffort(m)) {
			run.Effort = ""
		}
	} else if bin == "codex" && run.Model == "" {
		file := filepath.Join(cmp.Or(os.Getenv("CODEX_HOME"), codexRoot(s.home)), "config.toml")
		run.Model = codexConfigModel(file, readCodexConfig(file).value("", "profile"))
		model = run.Model
	} else if bin == "claude" {
		maps.Copy(aliasEnv, claudeSettingsSafeEnv(s.home))
	}
	_, pinnedEffort := launchFlags(bin, keep)
	_, variantEffort := agySplit(model)
	selected := cmp.Or(pinnedEffort, run.Effort)
	if (model != "" || selected != "") && (bin != "agy" || (variantEffort == "" && agyTakesEffort(model))) {
		info := s.modelsOn(ctx, "", bin)
		if selected != "" || info.DefaultEffort != "" {
			effort, err := resolveModelEffort(info, model, selected, false)
			if err != nil {
				return "", err
			}
			if pinnedEffort == "" || effort != pinnedEffort {
				if bin != "codex" && pinnedEffort != "" {
					keep = withoutEffortFlag(keep)
				}
				run.Effort = effort
			}
		}
	}

	if bin == "codex" {
		target, err := s.resolveCodexDirectProvider(ctx, model, run.Effort, profile, keep, aliasEnv)
		if err != nil {
			return "", err
		}
		return streamCodexDirectHTTP(ctx, target, asidePreamble, run.Prompt, onDelta)
	}

	execOnce := func() (string, bool, error) {
		dir, err := os.MkdirTemp("", "duomu-aside-*")
		if err != nil {
			return "", false, err
		}
		defer func() {
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("aside cleanup: %v", err)
			}
		}()

		out := filepath.Join(dir, "reply.txt")
		args := asideStreamArgs(routerView{Kind: run.Kind, Model: run.Model, Effort: run.Effort}, out)
		args = append(keep, args...)

		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		var baseEnv []string
		if bin == "agy" {
			baseEnv = setEnvKV(s.agyBackgroundEnv(runCtx, asideEnv(os.Environ()), aliasEnv), "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
		}
		cmd, err := s.asideCommand(runCtx, path, args, aliasEnv, via, baseEnv)
		if err != nil {
			return "", false, err
		}
		cmd.Dir = dir
		prompt := asidePreamble + run.Prompt
		cmd.Stdin = strings.NewReader(prompt)
		if bin == "agy" {
			cmd.Stdin, err = agyAsideInput(prompt)
			if err != nil {
				return "", false, err
			}
			isoHome, ierr := prepareIsolatedAgyHome(s.home, dir)
			if ierr != nil {
				return "", false, fmt.Errorf("isolate agy home: %w", ierr)
			}
			applyIsolatedAgyHome(cmd, isoHome)
		}
		cmd.SysProcAttr = extSysProcAttr()
		cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Setsid = false, true
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = asideKillGrace
		var stderr cappedBuf
		cmd.Stderr = &stderr

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return "", false, err
		}
		if err := cmd.Start(); err != nil {
			return "", false, err
		}

		var full strings.Builder
		var emittedAny bool
		emit := func(delta string) error {
			if delta == "" {
				return nil
			}
			emittedAny = true
			full.WriteString(delta)
			if onDelta != nil {
				return onDelta(delta)
			}
			return nil
		}
		emitSnapshot := func(snapshot string) error {
			if snapshot == "" {
				return nil
			}
			cur := full.String()
			if cur == "" {
				return emit(snapshot)
			}
			if strings.HasPrefix(snapshot, cur) {
				return emit(snapshot[len(cur):])
			}
			return nil
		}

		var completed bool
		var parseErr error
		var writeErr error
		var rawOut bytes.Buffer

		reader := bufio.NewReaderSize(stdout, 16*1024)
		for {
			lineBytes, rerr := reader.ReadBytes('\n')
			if len(lineBytes) > 0 {
				if rawOut.Len() < 512*1024 {
					rawOut.Write(lineBytes)
				}
				trimmed := bytes.TrimSpace(lineBytes)
				if len(trimmed) > 0 && trimmed[0] == '{' {
					switch bin {
					case "claude":
						delta, snap, done, perr := parseClaudeStreamLine(trimmed, cmd.Env)
						if perr != nil {
							parseErr = perr
						} else {
							if delta != "" {
								writeErr = emit(delta)
							} else if snap != "" {
								writeErr = emitSnapshot(snap)
							}
							if done {
								completed = true
							}
						}
					case "agy":
						delta, snap, done, perr := parseAgyStreamLine(trimmed, cmd.Env)
						if perr != nil {
							parseErr = perr
						} else {
							if delta != "" {
								writeErr = emit(delta)
							} else if snap != "" {
								writeErr = emitSnapshot(snap)
							}
							if done {
								completed = true
							}
						}
					}
					if writeErr != nil {
						cancel()
						break
					}
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) && parseErr == nil {
					parseErr = rerr
				}
				break
			}
		}

		waitErr := cmd.Wait()
		if writeErr != nil {
			return full.String(), emittedAny, writeErr
		}
		if ctx.Err() != nil {
			return full.String(), emittedAny, ctx.Err()
		}
		if parseErr != nil {
			return full.String(), emittedAny, redactAgyError(parseErr, cmd.Env)
		}

		if bin == "agy" {
			if waitErr != nil || !completed {
				reply, aerr := agyAsideOutput(ctx, rawOut.Bytes(), redactAgyErrorText(stderr.String(), cmd.Env), waitErr, cmd.Env)
				if aerr != nil {
					return full.String(), emittedAny, redactAgyError(aerr, cmd.Env)
				}
				if err := emitSnapshot(reply); err != nil {
					return full.String(), emittedAny, err
				}
				return strings.TrimSpace(full.String()), emittedAny, nil
			}
			if strings.TrimSpace(full.String()) == "" {
				return "", emittedAny, errAgyAsideNoResult
			}
			return strings.TrimSpace(full.String()), emittedAny, nil
		}

		if waitErr != nil {
			if msg := strings.TrimSpace(redactAgyErrorText(stderr.String(), cmd.Env)); msg != "" {
				return full.String(), emittedAny, fmt.Errorf("%w: %s", waitErr, clip(oneLine(msg), 240))
			}
			return full.String(), emittedAny, redactAgyError(waitErr, cmd.Env)
		}

		// Claude: require a structured result event (prevents silent truncation on crash/EOF).
		if !completed {
			return full.String(), emittedAny, errors.New("claude 流式输出未收到结束信号")
		}
		if strings.TrimSpace(full.String()) == "" {
			return "", emittedAny, errors.New("claude gave no result")
		}
		return strings.TrimSpace(full.String()), emittedAny, nil
	}

	reply, emitted, err := execOnce()
	if bin == "agy" && err != nil && !emitted && ctx.Err() == nil && isAgyConversationStartRace(err) {
		reply, _, err = execOnce()
	}
	return reply, err
}

func parseClaudeStreamLine(raw []byte, envs ...[]string) (delta, snapshot string, done bool, err error) {
	var ev struct {
		Type    string `json:"type"`
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
		Event   *struct {
			Type  string `json:"type"`
			Delta *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Delta *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
		Message *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return "", "", false, nil
	}
	if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
		return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(redactAgyErrorText(ev.Error.Message, envs...)), 240))
	}
	switch ev.Type {
	case "stream_event":
		if ev.Event != nil && ev.Event.Type == "content_block_delta" && ev.Event.Delta != nil && ev.Event.Delta.Type == "text_delta" {
			return ev.Event.Delta.Text, "", false, nil
		}
	case "content_block_delta":
		if ev.Delta != nil && ev.Delta.Type == "text_delta" {
			return ev.Delta.Text, "", false, nil
		}
	case "assistant":
		if ev.Message != nil {
			var b strings.Builder
			for _, c := range ev.Message.Content {
				if c.Type == "text" || c.Type == "" {
					b.WriteString(c.Text)
				}
			}
			return "", b.String(), false, nil
		}
	case "result":
		if ev.IsError {
			return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(redactAgyErrorText(cmp.Or(ev.Result, "error"), envs...)), 240))
		}
		return "", ev.Result, true, nil
	case "":
		// Legacy single-object JSON result line (e.g. {"result":"...","is_error":false})
		if ev.IsError {
			return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(redactAgyErrorText(ev.Result, envs...)), 240))
		}
		if ev.Result != "" {
			return "", ev.Result, true, nil
		}
	}
	return "", "", false, nil
}

func parseAgyStreamLine(raw []byte, envs ...[]string) (delta, snapshot string, done bool, err error) {
	var frame struct {
		Event      string         `json:"event"`
		Delta      string         `json:"delta"`
		Text       string         `json:"text"`
		Result     agyAsideResult `json:"result"`
		Error      string         `json:"error"`
		StepUpdate *struct {
			StepType  string `json:"step_type"`
			State     string `json:"state"`
			TextDelta string `json:"text_delta"`
			Text      string `json:"text"`
			Error     string `json:"error"`
		} `json:"step_update"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return "", "", false, nil
	}
	switch frame.Event {
	case "step_update":
		su := frame.StepUpdate
		if su == nil {
			return "", "", false, nil
		}
		if strings.TrimSpace(su.Error) != "" || strings.EqualFold(su.State, "ERROR") || strings.EqualFold(su.State, "FAILED") || strings.EqualFold(su.StepType, "error") {
			return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(redactAgyErrorText(cmp.Or(strings.TrimSpace(su.Error), su.State, "error"), envs...)), 240))
		}
		if su.StepType == "agent_response" {
			if su.TextDelta != "" {
				return su.TextDelta, "", false, nil
			}
			if su.Text != "" {
				return "", su.Text, false, nil
			}
		}
	case "delta", "text", "chunk":
		return cmp.Or(frame.Delta, frame.Text), "", false, nil
	case "error":
		return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(redactAgyErrorText(cmp.Or(frame.Error, "error"), envs...)), 240))
	case "result":
		if !strings.EqualFold(frame.Result.Status, "SUCCESS") {
			return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(redactAgyErrorText(cmp.Or(strings.TrimSpace(frame.Result.Error), frame.Result.Status), envs...)), 240))
		}
		return "", frame.Result.Response, true, nil
	}
	return "", "", false, nil
}

type codexDirectProvider struct {
	model        string
	effort       string
	baseURL      string
	wireAPI      string
	apiKey       string
	storeFalse   bool
	headers      map[string]string
	queryParams  map[string]string
	proxyFn      func(*http.Request) (*url.URL, error)
	proxySecrets []string
	secrets      []string
}

func codexEffectiveHome(home string, aliasEnv map[string]string) string {
	if aliasEnv != nil && strings.TrimSpace(aliasEnv["CODEX_HOME"]) != "" {
		return strings.TrimSpace(aliasEnv["CODEX_HOME"])
	}
	return cmp.Or(strings.TrimSpace(os.Getenv("CODEX_HOME")), codexRoot(home))
}

func codexLookupEnv(key string, aliasEnv map[string]string) string {
	if key == "" {
		return ""
	}
	if aliasEnv != nil {
		if v, ok := aliasEnv[key]; ok {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

func hasHeaderCaseInsensitive(headers map[string]string, name string) bool {
	for k := range headers {
		if strings.EqualFold(strings.TrimSpace(k), name) {
			return true
		}
	}
	return false
}

// resolveCodexDirectProvider inspects ONLY Codex model, provider, profile, and
// transport fields (never developer_instructions, instructions, skills, or MCP
// servers) and follows native Codex authentication semantics:
//   - Custom providers default requires_openai_auth to false and NEVER receive
//     global OPENAI_API_KEY or auth.json credentials unless requires_openai_auth=true.
//   - When env_key is configured and unset/empty, return an explicit error
//     without falling back to global OpenAI keys.
//   - When a configuration cannot be served via minimal HTTP (missing model,
//     external auth command, unsupported wire_api), return a clear error rather
//     than launching `codex app-server` (which injects local skills/environment
//     context and tools such as request_user_input).
func (s *Server) resolveCodexDirectProvider(ctx context.Context, model, effort, profile string, keep []string, aliasEnv map[string]string) (codexDirectProvider, error) {
	chome := codexEffectiveHome(s.home, aliasEnv)
	var cfg routerProbeCodexConfig
	if _, err := readRouterProbeCodexConfig(filepath.Join(chome, "config.toml"), &cfg); err != nil {
		return codexDirectProvider{}, fmt.Errorf("无法读取 Codex 配置：%w", err)
	}
	profileName := cmp.Or(profile, cfg.Profile)
	if profileName != "" {
		if !routerProbeConfigKey.MatchString(profileName) {
			return codexDirectProvider{}, fmt.Errorf("Codex profile 名称 %q 无效", profileName)
		}
		profile, inline := cfg.Profiles[profileName]
		found, err := readRouterProbeCodexConfig(filepath.Join(chome, profileName+".config.toml"), &profile)
		if err != nil || (!found && !inline) {
			return codexDirectProvider{}, fmt.Errorf("无法读取 Codex profile %q", profileName)
		}
		cfg.merge(profile)
	}
	if err := applyRouterProbeCodexOverrides(keep, &cfg); err != nil {
		return codexDirectProvider{}, fmt.Errorf("无法解析 Codex 启动覆盖参数：%w", err)
	}

	flagModel, flagEffort := launchFlags("codex", keep)
	model = strings.TrimSpace(cmp.Or(flagModel, model, cfg.Model))
	if model == "" {
		if info := s.modelsOn(ctx, "", "codex"); info != nil && strings.TrimSpace(info.Default) != "" {
			model = strings.TrimSpace(info.Default)
		}
	}
	if model == "" {
		return codexDirectProvider{}, errors.New("Codex 未配置默认模型，无法发起最小上下文流式预览")
	}
	effort = strings.TrimSpace(cmp.Or(flagEffort, effort, cfg.Effort))

	provider := strings.TrimSpace(cmp.Or(cfg.Provider, "openai"))
	prov, custom := cfg.Providers[provider]
	if len(prov.AuthCommand) > 0 {
		return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 使用外部认证命令，不支持最小上下文流式预览", provider)
	}
	if provider != "openai" && !custom {
		return codexDirectProvider{}, fmt.Errorf("找不到 Codex 提供方 %q 的配置", provider)
	}

	wireAPI := strings.ToLower(strings.TrimSpace(prov.WireAPI))
	switch wireAPI {
	case "", "responses":
		wireAPI = "responses"
	case "chat", "chat_completions":
		wireAPI = "chat"
	default:
		return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 的协议 %q 不支持最小上下文流式预览", provider, prov.WireAPI)
	}

	headers := map[string]string{}
	for k, v := range prov.Headers {
		if strings.TrimSpace(v) != "" {
			headers[k] = v
		}
	}
	for k, envName := range prov.EnvHeaders {
		envName = strings.TrimSpace(envName)
		if envName == "" || !routerProbeEnvName.MatchString(envName) {
			continue
		}
		if val := codexLookupEnv(envName, aliasEnv); val != "" {
			headers[k] = val
		}
	}
	queryParams := map[string]string{}
	for k, v := range prov.QueryParams {
		queryParams[k] = v
	}

	readAuthFile := func() *codexAuthFile {
		if cfg.AuthStore == "keyring" {
			return nil
		}
		return readRouterProbeCodexAuth(chome)
	}
	readOpenAIAPIKey := func() string {
		if auth := readAuthFile(); auth != nil && strings.TrimSpace(auth.APIKey) != "" {
			return strings.TrimSpace(auth.APIKey)
		}
		if k := codexLookupEnv("OPENAI_API_KEY", aliasEnv); k != "" {
			return k
		}
		if cfg.AuthStore != "file" && chome == codexRoot(s.home) {
			if found, _, ok := readCodexLocalAuth(ctx, s.home); ok && strings.TrimSpace(found.APIKey) != "" {
				return strings.TrimSpace(found.APIKey)
			}
		}
		return ""
	}

	baseURL := strings.TrimSpace(prov.BaseURL)
	apiKey := strings.TrimSpace(prov.BearerToken)
	storeFalse := false

	if apiKey == "" && strings.TrimSpace(prov.KeyEnv) != "" {
		envName := strings.TrimSpace(prov.KeyEnv)
		if !routerProbeEnvName.MatchString(envName) {
			return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 的 env_key %q 无效", provider, envName)
		}
		apiKey = codexLookupEnv(envName, aliasEnv)
		if apiKey == "" {
			return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 缺少环境变量 %s", provider, envName)
		}
	} else if provider == "openai" && baseURL == "" {
		baseURL = cmp.Or(codexLookupEnv("OPENAI_BASE_URL", aliasEnv), strings.TrimSpace(cfg.BaseURL))
		if apiKey == "" {
			auth := readAuthFile()
			if auth != nil && strings.TrimSpace(auth.APIKey) != "" {
				apiKey = strings.TrimSpace(auth.APIKey)
			}
			if apiKey == "" {
				apiKey = codexLookupEnv("OPENAI_API_KEY", aliasEnv)
			}
			if baseURL == "" && apiKey == "" {
				if (auth == nil || auth.Tokens == nil) && cfg.AuthStore != "file" && chome == codexRoot(s.home) {
					if found, _, ok := readCodexLocalAuth(ctx, s.home); ok {
						auth = &found
					}
				}
				if auth != nil && strings.TrimSpace(auth.APIKey) != "" {
					apiKey = strings.TrimSpace(auth.APIKey)
				} else if auth != nil && auth.Tokens != nil && strings.TrimSpace(auth.Tokens.AccessToken) != "" {
					expires, _, account := parseCodexAccessTokenClaims(auth.Tokens.AccessToken)
					if !expires.IsZero() && !expires.After(time.Now()) {
						return codexDirectProvider{}, errors.New("Codex 登录已过期，请重新登录")
					}
					apiKey = strings.TrimSpace(auth.Tokens.AccessToken)
					baseURL = routerCodexAPI
					storeFalse = true
					if acct := cmp.Or(strings.TrimSpace(auth.Tokens.AccountID), account); acct != "" {
						headers["ChatGPT-Account-ID"] = acct
					}
					headers["originator"] = "codex_cli_rs"
				}
			}
		}
		baseURL = cmp.Or(baseURL, routerOpenAIAPI)
		if apiKey == "" && !hasHeaderCaseInsensitive(headers, "authorization") {
			return codexDirectProvider{}, errors.New("找不到 Codex OpenAI 凭据，无法发起流式预览")
		}
	} else {
		if baseURL == "" {
			return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 未配置 base_url", provider)
		}
		if prov.RequiresOpenAIAuth && apiKey == "" && !hasHeaderCaseInsensitive(headers, "authorization") {
			// A provider-defined endpoint must never receive a separate ChatGPT
			// subscription OAuth token; only an OpenAI API key is eligible.
			apiKey = readOpenAIAPIKey()
			if apiKey == "" {
				return codexDirectProvider{}, fmt.Errorf("Codex 提供方 %q 需要 OpenAI API Key 凭据", provider)
			}
		}
	}

	proxyFn, proxySecrets := codexProxySelector(aliasEnv)
	secrets := collectCodexSecrets(apiKey, headers, queryParams, proxySecrets)
	return codexDirectProvider{
		model:        model,
		effort:       effort,
		baseURL:      baseURL,
		wireAPI:      wireAPI,
		apiKey:       apiKey,
		storeFalse:   storeFalse,
		headers:      headers,
		queryParams:  queryParams,
		proxyFn:      proxyFn,
		proxySecrets: proxySecrets,
		secrets:      secrets,
	}, nil
}

// codexProxySelector builds a standard HTTP_PROXY / HTTPS_PROXY / NO_PROXY
// proxy selector that honors both node environment variables and alias overrides,
// merging node-level and alias-level NO_PROXY rules.
func codexProxySelector(aliasEnv map[string]string) (func(*http.Request) (*url.URL, error), []string) {
	pick := func(upper, lower string) string {
		if aliasEnv != nil {
			if v, ok := aliasEnv[upper]; ok {
				return strings.TrimSpace(v)
			}
			if v, ok := aliasEnv[lower]; ok {
				return strings.TrimSpace(v)
			}
		}
		if v, ok := os.LookupEnv(upper); ok {
			return strings.TrimSpace(v)
		}
		return strings.TrimSpace(os.Getenv(lower))
	}
	httpProxy := pick("HTTP_PROXY", "http_proxy")
	httpsProxy := pick("HTTPS_PROXY", "https_proxy")

	var noProxyParts []string
	appendNoProxy := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				noProxyParts = append(noProxyParts, p)
			}
		}
	}
	appendNoProxy(cmp.Or(os.Getenv("NO_PROXY"), os.Getenv("no_proxy")))
	if aliasEnv != nil {
		appendNoProxy(cmp.Or(aliasEnv["NO_PROXY"], aliasEnv["no_proxy"]))
	}
	noProxy := strings.Join(noProxyParts, ",")

	var secrets []string
	if httpProxy != "" {
		secrets = append(secrets, httpProxy)
	}
	if httpsProxy != "" && httpsProxy != httpProxy {
		secrets = append(secrets, httpsProxy)
	}

	fn := func(r *http.Request) (*url.URL, error) {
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
			return parseCodexProxy(httpsProxy)
		case "http":
			return parseCodexProxy(httpProxy)
		default:
			return nil, nil
		}
	}
	return fn, secrets
}

func parseCodexProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if u2, err2 := url.Parse("http://" + raw); err2 == nil && u2.Host != "" {
			return u2, nil
		}
		return nil, err
	}
	return u, nil
}

func codexNoProxyMatch(noProxy, host, port string) bool {
	if noProxy == "" || host == "" {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	addr, addrErr := netip.ParseAddr(host)
	isIP := addrErr == nil
	for _, raw := range strings.Split(noProxy, ",") {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if strings.Contains(entry, "/") {
			if isIP {
				if pfx, err := netip.ParsePrefix(entry); err == nil && pfx.Contains(addr) {
					return true
				}
			}
			continue
		}
		entryHost, entryPort := entry, ""
		if h, p, err := net.SplitHostPort(entry); err == nil {
			entryHost, entryPort = h, p
		} else if strings.HasPrefix(entry, "[") && strings.HasSuffix(entry, "]") {
			entryHost = entry[1 : len(entry)-1]
		}
		if entryPort != "" && entryPort != port {
			continue
		}
		if entryAddr, err := netip.ParseAddr(entryHost); err == nil {
			if isIP && entryAddr == addr {
				return true
			}
			continue
		}
		subdomainsOnly := false
		if strings.HasPrefix(entryHost, "*.") {
			subdomainsOnly = true
			entryHost = entryHost[2:]
		} else if strings.HasPrefix(entryHost, ".") {
			subdomainsOnly = true
			entryHost = entryHost[1:]
		}
		dom := strings.TrimSuffix(entryHost, ".")
		if dom == "" || strings.Contains(dom, "*") {
			continue
		}
		if subdomainsOnly {
			if strings.HasSuffix(host, "."+dom) {
				return true
			}
		} else if host == dom || strings.HasSuffix(host, "."+dom) {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil && addr.IsLoopback() {
		return true
	}
	return false
}

// collectCodexSecrets gathers every credential-bearing value attached to a
// direct Codex HTTP request (API key, all configured http_headers /
// env_http_headers values, query_params values, and proxy credentials) so neither
// upstream error bodies nor transport errors can echo them into logs or SSE.
func collectCodexSecrets(apiKey string, headers, queryParams map[string]string, proxySecrets []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if len(v) < 3 {
			return
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
		if esc := url.QueryEscape(v); len(esc) >= 3 && !seen[esc] {
			seen[esc] = true
			out = append(out, esc)
		}
		for _, prefix := range []string{"Bearer ", "bearer ", "Token ", "token ", "Basic ", "basic "} {
			if rest, ok := strings.CutPrefix(v, prefix); ok {
				rest = strings.TrimSpace(rest)
				if len(rest) >= 3 && !seen[rest] {
					seen[rest] = true
					out = append(out, rest)
				}
			}
		}
	}
	add(apiKey)
	for _, v := range headers {
		add(v)
	}
	for _, v := range queryParams {
		add(v)
	}
	for _, p := range proxySecrets {
		add(p)
		u, err := parseCodexProxy(p)
		if err != nil || u == nil || u.User == nil {
			continue
		}
		password, _ := u.User.Password()
		add(password)
		// net/http uses the decoded userinfo to build Proxy-Authorization.
		credentials := []byte(u.User.Username() + ":" + password)
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			token := encoding.EncodeToString(credentials)
			add(token)
			add(url.PathEscape(token))
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}

func scrubCodexSecrets(msg, apiKey string, proxySecrets, secrets []string) string {
	out := msg
	for _, secret := range secrets {
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
	}
	out = scrubSmallModelSecrets(out, apiKey, "")
	for _, p := range proxySecrets {
		out = scrubSmallModelSecrets(out, "", p)
	}
	return out
}

func codexTransportError(err error, target codexDirectProvider) error {
	wrapped := smallModelTransportError(err, "", "")
	var callErr *smallModelCallError
	if errors.As(wrapped, &callErr) {
		cp := *callErr
		cp.message = scrubCodexSecrets(cp.message, target.apiKey, target.proxySecrets, target.secrets)
		return &cp
	}
	return errors.New(scrubCodexSecrets(wrapped.Error(), target.apiKey, target.proxySecrets, target.secrets))
}

func scrubCodexError(err error, target codexDirectProvider) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		cp := *callErr
		cp.message = scrubCodexSecrets(cp.message, target.apiKey, target.proxySecrets, target.secrets)
		return &cp
	}
	if errors.Is(err, errSmallModelTruncated) {
		msg := strings.TrimPrefix(err.Error(), errSmallModelTruncated.Error()+": ")
		msg = scrubCodexSecrets(msg, target.apiKey, target.proxySecrets, target.secrets)
		return fmt.Errorf("%w: %s", errSmallModelTruncated, msg)
	}
	return errors.New(scrubCodexSecrets(err.Error(), target.apiKey, target.proxySecrets, target.secrets))
}

func streamCodexDirectHTTP(ctx context.Context, target codexDirectProvider, sysPrompt, userPrompt string, onDelta func(string) error) (reply string, retErr error) {
	defer func() {
		retErr = scrubCodexError(retErr, target)
	}()
	proto := smallModelProtoOpenAIResponses
	if target.wireAPI == "chat" {
		proto = smallModelProtoOpenAIChat
	}
	endpoint, err := smallModelEndpointURL(target.baseURL, proto)
	if err != nil {
		return "", err
	}
	if len(target.queryParams) > 0 {
		u, uerr := url.Parse(endpoint)
		if uerr != nil {
			return "", uerr
		}
		q := u.Query()
		for _, k := range slices.Sorted(maps.Keys(target.queryParams)) {
			q.Set(k, target.queryParams[k])
		}
		u.RawQuery = q.Encode()
		endpoint = u.String()
	}

	var payload map[string]any
	if proto == smallModelProtoOpenAIResponses {
		payload = map[string]any{
			"model":        target.model,
			"instructions": sysPrompt,
			"input": []map[string]any{
				{"role": "user", "content": userPrompt},
			},
			"stream": true,
		}
		if target.storeFalse {
			payload["store"] = false
		}
		if target.effort != "" {
			payload["reasoning"] = map[string]string{"effort": target.effort}
		}
	} else {
		payload = map[string]any{
			"model": target.model,
			"messages": []map[string]string{
				{"role": "system", "content": sysPrompt},
				{"role": "user", "content": userPrompt},
			},
			"stream": true,
		}
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New(scrubCodexSecrets(err.Error(), target.apiKey, target.proxySecrets, target.secrets))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	hasAuth := false
	for k, v := range target.headers {
		req.Header.Set(k, v)
		if strings.EqualFold(k, "authorization") {
			hasAuth = true
		}
	}
	if !hasAuth && target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if target.proxyFn != nil {
		transport.Proxy = target.proxyFn
	}
	client := &http.Client{Transport: transport, Timeout: asideTimeout + 5*time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", codexTransportError(err, target)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusProxyAuthRequired {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, smallModelMaxRespBytes))
		return "", fmt.Errorf("codex provider HTTP %d: 鉴权失败，请检查提供方凭据配置", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
		msg := fmt.Sprintf("codex provider HTTP %d", resp.StatusCode)
		if snippet := strings.TrimSpace(clip(scrubCodexSecrets(string(raw), target.apiKey, target.proxySecrets, target.secrets), 240)); snippet != "" {
			msg += ": " + snippet
		}
		return "", errors.New(msg)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
		if rerr != nil {
			return "", codexTransportError(rerr, target)
		}
		text, perr := parseSmallModelReply(proto, raw, nil)
		if perr != nil {
			return "", errors.New(scrubCodexSecrets(perr.Error(), target.apiKey, target.proxySecrets, target.secrets))
		}
		if text != "" && onDelta != nil {
			if werr := onDelta(text); werr != nil {
				return text, werr
			}
		}
		return strings.TrimSpace(text), nil
	}

	reader := bufio.NewReaderSize(io.LimitReader(resp.Body, smallModelMaxRespBytes), 16*1024)
	var full strings.Builder
	var eventName string
	var dataLines []string
	var completed bool
	var streamErr error
	var streamState smallModelStreamState

	dispatch := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		data := strings.TrimSpace(strings.Join(dataLines, "\n"))
		evName := eventName
		eventName = ""
		dataLines = nil
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			if proto == smallModelProtoOpenAIChat {
				if ferr := streamState.finishError(proto); ferr != nil {
					streamErr = ferr
					return streamErr
				}
				completed = true
			}
			return nil
		}
		delta, done, perr := parseSmallModelStreamEvent(proto, evName, []byte(data), &streamState)
		if delta != "" {
			full.WriteString(delta)
			if onDelta != nil {
				if werr := onDelta(delta); werr != nil {
					return werr
				}
			}
		}
		if perr != nil {
			streamErr = scrubCodexError(perr, target)
			return streamErr
		}
		if done {
			completed = true
		}
		return nil
	}

	for {
		if ctx.Err() != nil {
			return full.String(), ctx.Err()
		}
		line, rerr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if derr := dispatch(); derr != nil {
					return full.String(), derr
				}
				if completed {
					break
				}
			} else if strings.HasPrefix(trimmed, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if derr := dispatch(); derr != nil {
					return full.String(), derr
				}
				break
			}
			return full.String(), codexTransportError(rerr, target)
		}
	}
	if streamErr != nil {
		return full.String(), streamErr
	}
	if !completed {
		if ferr := streamState.finishError(proto); ferr != nil {
			return full.String(), ferr
		}
		return full.String(), errors.New("codex 流式输出未收到结束信号")
	}
	text := strings.TrimSpace(full.String())
	if text == "" {
		return "", errors.New("codex gave no result")
	}
	return text, nil
}
