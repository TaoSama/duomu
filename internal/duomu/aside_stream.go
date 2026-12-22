package duomu

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// nodeAsideStreamPath streams one preview/side-chat question from a node over SSE.
const nodeAsideStreamPath = "/api/aside/stream"

// asideStreamArgs builds an isolated one-shot CLI invocation configured for
// incremental JSON line streaming where supported.
func asideStreamArgs(router routerView, out string) []string {
	switch kinds[router.Kind] {
	case "agy":
		return agyAsideArgs(router)
	case "codex":
		return codexAppServerStreamArgs(router, nil)
	}
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--no-session-persistence", "--setting-sources", "",
		"--settings", `{"disableAllHooks":true}`, "--tools", "", "--strict-mcp-config",
		"--mcp-config", `{"mcpServers":{}}`, "--disable-slash-commands"}
	return append(args, modelArgs(router.Kind, router.Model, router.Effort)...)
}

// codexAppServerStreamArgs builds isolated `codex app-server --stdio` arguments
// that expose real-time `item/agentMessage/delta` notifications instead of
// `codex exec --json`'s message-buffered output.
func codexAppServerStreamArgs(router routerView, keep []string) []string {
	args := []string{"app-server", "--stdio"}
	for _, f := range asideCodexOff {
		args = append(args, "-c", "features."+f+"=false")
	}
	args = append(args, "-c", `web_search="disabled"`, "-c", "mcp_servers={}")
	for i := 0; i < len(keep); i++ {
		flag, val, inline := strings.Cut(keep[i], "=")
		switch flag {
		case "-c", "--config":
			if !inline {
				if i+1 >= len(keep) {
					continue
				}
				i++
				val = keep[i]
			}
			args = append(args, "-c", val)
		case "-m", "--model":
			if !inline {
				if i+1 >= len(keep) {
					continue
				}
				i++
				val = keep[i]
			}
			if val != "" && router.Model == "" {
				router.Model = val
			}
		default:
			if strings.HasPrefix(flag, "-m") && !strings.HasPrefix(flag, "--") && len(flag) > 2 && !inline {
				if router.Model == "" {
					router.Model = flag[2:]
				}
			}
		}
	}
	if router.Model != "" {
		args = append(args, "-c", fmt.Sprintf("model=%q", router.Model))
	}
	if router.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", router.Effort))
	}
	return args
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
			return "", errors.New(strings.TrimSpace(e.Error))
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
				msg = strings.TrimSpace(ev.Error)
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
		payload := map[string]string{"error": err.Error()}
		if errors.Is(err, errSmallModelTruncated) {
			payload["code"] = "truncated"
			payload["error"] = strings.TrimPrefix(err.Error(), errSmallModelTruncated.Error()+": ")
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
	model := run.Model
	via, aliasEnv := "", map[string]string{}
	if run.Alias != "" {
		a, err := s.aliasOn(ctx, "", run.Alias, bin)
		if err != nil {
			return "", err
		}
		keep, via = asideAliasArgs(bin, a.launchArgs(), s.home), a.Via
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

	dir, err := os.MkdirTemp("", "duomu-aside-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("aside cleanup: %v", err)
		}
	}()

	if bin == "codex" {
		if target, ok := resolveCodexDirectProvider(s.home, model, run.Effort, keep, aliasEnv); ok {
			return streamCodexDirectHTTP(ctx, target, asidePreamble, run.Prompt, onDelta)
		}
		return s.runCodexAppServerStream(ctx, path, dir, routerView{Kind: run.Kind, Model: model, Effort: run.Effort}, keep, aliasEnv, via, asidePreamble+run.Prompt, onDelta)
	}

	out := filepath.Join(dir, "reply.txt")
	args := asideStreamArgs(routerView{Kind: run.Kind, Model: run.Model, Effort: run.Effort}, out)
	args = append(keep, args...)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd, err := s.asideCommand(runCtx, path, args, aliasEnv, via)
	if err != nil {
		return "", err
	}
	if isoHome := buildIsolatedCodexHome(s.home, dir, keep, aliasEnv); isoHome != "" {
		cmd.Env = setEnvKV(cmd.Env, "CODEX_HOME", isoHome)
	}
	cmd.Dir = dir
	prompt := asidePreamble + run.Prompt
	cmd.Stdin = strings.NewReader(prompt)
	if bin == "agy" {
		cmd.Stdin, err = agyAsideInput(prompt)
		if err != nil {
			return "", err
		}
		cmd.Env = setEnvKV(cmd.Env, "AGY_CLI_DISABLE_AUTO_UPDATE", "1")
	}
	cmd.SysProcAttr = extSysProcAttr()
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Setsid = false, true
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = asideKillGrace
	var stderr cappedBuf
	cmd.Stderr = &stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}

	var full strings.Builder
	emit := func(delta string) error {
		if delta == "" {
			return nil
		}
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
					delta, snap, done, perr := parseClaudeStreamLine(trimmed)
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
				case "codex":
					delta, snap, done, perr := parseCodexStreamLine(trimmed)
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
					delta, snap, done, perr := parseAgyStreamLine(trimmed)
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
		return full.String(), writeErr
	}
	if ctx.Err() != nil {
		return full.String(), ctx.Err()
	}
	if parseErr != nil {
		return full.String(), parseErr
	}

	if bin == "agy" {
		if waitErr != nil || !completed {
			reply, aerr := agyAsideOutput(ctx, rawOut.Bytes(), stderr.String(), waitErr)
			if aerr != nil {
				return full.String(), aerr
			}
			if err := emitSnapshot(reply); err != nil {
				return full.String(), err
			}
			return strings.TrimSpace(full.String()), nil
		}
		if strings.TrimSpace(full.String()) == "" {
			return "", errAgyAsideNoResult
		}
		return strings.TrimSpace(full.String()), nil
	}

	if waitErr != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return full.String(), fmt.Errorf("%w: %s", waitErr, clip(oneLine(msg), 240))
		}
		return full.String(), waitErr
	}

	if bin == "codex" {
		if full.Len() == 0 {
			if fileBytes, ferr := os.ReadFile(out); ferr == nil && strings.TrimSpace(string(fileBytes)) != "" {
				if err := emit(string(fileBytes)); err != nil {
					return full.String(), err
				}
				completed = true
			}
		}
		if !completed {
			return full.String(), errors.New("codex 流式输出未收到结束信号")
		}
		if strings.TrimSpace(full.String()) == "" {
			return "", errors.New("codex gave no result")
		}
		return strings.TrimSpace(full.String()), nil
	}

	// Claude: require a structured result event (prevents silent truncation on crash/EOF).
	if !completed {
		return full.String(), errors.New("claude 流式输出未收到结束信号")
	}
	if strings.TrimSpace(full.String()) == "" {
		return "", errors.New("claude gave no result")
	}
	return strings.TrimSpace(full.String()), nil
}

func parseClaudeStreamLine(raw []byte) (delta, snapshot string, done bool, err error) {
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
		return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(ev.Error.Message), 240))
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
			return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(cmp.Or(ev.Result, "error")), 240))
		}
		return "", ev.Result, true, nil
	case "":
		// Legacy single-object JSON result line (e.g. {"result":"...","is_error":false})
		if ev.IsError {
			return "", "", false, fmt.Errorf("claude: %s", clip(oneLine(ev.Result), 240))
		}
		if ev.Result != "" {
			return "", ev.Result, true, nil
		}
	}
	return "", "", false, nil
}

func parseCodexStreamLine(raw []byte) (delta, snapshot string, done bool, err error) {
	var ev struct {
		Type    string `json:"type"`
		Delta   string `json:"delta"`
		Message string `json:"message"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
		Item *struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return "", "", false, nil
	}
	switch ev.Type {
	case "agent_message_delta", "response.output_text.delta", "item.agent_message.delta":
		return ev.Delta, "", false, nil
	case "item.updated", "item.completed":
		if ev.Item != nil && (ev.Item.Type == "agent_message" || ev.Item.Type == "message") {
			if ev.Item.Text != "" {
				return "", ev.Item.Text, false, nil
			}
			var b strings.Builder
			for _, c := range ev.Item.Content {
				if c.Text != "" {
					b.WriteString(c.Text)
				}
			}
			return "", b.String(), false, nil
		}
	case "turn.completed", "response.completed":
		return "", "", true, nil
	case "turn.failed", "error", "response.failed":
		msg := ev.Message
		if ev.Error != nil && ev.Error.Message != "" {
			msg = ev.Error.Message
		}
		return "", "", false, fmt.Errorf("codex: %s", clip(oneLine(cmp.Or(msg, ev.Type)), 240))
	}
	return "", "", false, nil
}

func parseAgyStreamLine(raw []byte) (delta, snapshot string, done bool, err error) {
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
			return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(cmp.Or(strings.TrimSpace(su.Error), su.State, "error")), 240))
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
		return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(cmp.Or(frame.Error, "error")), 240))
	case "result":
		if !strings.EqualFold(frame.Result.Status, "SUCCESS") {
			return "", "", false, fmt.Errorf("agy: %s", clip(oneLine(cmp.Or(strings.TrimSpace(frame.Result.Error), frame.Result.Status)), 240))
		}
		return "", frame.Result.Response, true, nil
	}
	return "", "", false, nil
}

type codexDirectProvider struct {
	model       string
	effort      string
	baseURL     string
	wireAPI     string
	apiKey      string
	headers     map[string]string
	queryParams map[string]string
	proxyURL    string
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
		if v := strings.TrimSpace(aliasEnv[key]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

func codexAuthJSONAPIKey(codexHome string) string {
	raw, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil || len(raw) == 0 {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if k, ok := doc["OPENAI_API_KEY"].(string); ok {
		return strings.TrimSpace(k)
	}
	return ""
}

func parseCodexConfigOverrides(keep []string) (modelOverride, providerOverride, effortOverride string, providerFields map[string]map[string]string) {
	providerFields = map[string]map[string]string{}
	unquote := func(v string) string {
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			return v[1 : len(v)-1]
		}
		return v
	}
	for i := 0; i < len(keep); i++ {
		flag, val, inline := strings.Cut(keep[i], "=")
		switch flag {
		case "-m", "--model":
			if !inline {
				if i+1 >= len(keep) {
					continue
				}
				i++
				val = keep[i]
			}
			if u := unquote(val); u != "" {
				modelOverride = u
			}
		case "-c", "--config":
			if !inline {
				if i+1 >= len(keep) {
					continue
				}
				i++
				val = keep[i]
			}
			k, v, ok := strings.Cut(val, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			u := unquote(v)
			switch {
			case k == "model":
				modelOverride = u
			case k == "model_provider":
				providerOverride = u
			case k == "model_reasoning_effort":
				effortOverride = u
			case strings.HasPrefix(k, "model_providers."):
				rest := strings.TrimPrefix(k, "model_providers.")
				pname, field, ok := strings.Cut(rest, ".")
				if ok && pname != "" && field != "" {
					if providerFields[pname] == nil {
						providerFields[pname] = map[string]string{}
					}
					providerFields[pname][field] = u
				}
			}
		default:
			if strings.HasPrefix(flag, "-m") && !strings.HasPrefix(flag, "--") && len(flag) > 2 && !inline {
				modelOverride = flag[2:]
			}
		}
	}
	return
}

// resolveCodexDirectProvider inspects ONLY Codex model, provider, and transport
// fields (never developer_instructions, instructions, skills, or MCP servers).
// When the active Codex provider targets an HTTP Responses or Chat endpoint
// with direct API auth (or requires_openai_auth=false), previews stream directly
// over HTTP with zero tools and minimal prompt context.
func resolveCodexDirectProvider(home, model, effort string, keep []string, aliasEnv map[string]string) (codexDirectProvider, bool) {
	chome := codexEffectiveHome(home, aliasEnv)
	cfgPath := filepath.Join(chome, "config.toml")
	var cfg map[string]any
	if raw, err := os.ReadFile(cfgPath); err == nil && len(raw) > 0 {
		_ = toml.Unmarshal(raw, &cfg)
	}
	mOv, pOv, eOv, pFields := parseCodexConfigOverrides(keep)
	model = cmp.Or(model, mOv)
	if model == "" && cfg != nil {
		if s, ok := cfg["model"].(string); ok {
			model = strings.TrimSpace(s)
		}
	}
	effort = cmp.Or(effort, eOv)
	provider := pOv
	if provider == "" && cfg != nil {
		if s, ok := cfg["model_provider"].(string); ok {
			provider = strings.TrimSpace(s)
		}
	}
	if provider == "" || provider == "openai" || model == "" {
		return codexDirectProvider{}, false
	}

	var pdef map[string]any
	if cfg != nil {
		if providers, ok := cfg["model_providers"].(map[string]any); ok {
			pdef, _ = providers[provider].(map[string]any)
		}
	}
	strField := func(name string) string {
		if ov, ok := pFields[provider][name]; ok {
			return strings.TrimSpace(ov)
		}
		if pdef != nil {
			if s, ok := pdef[name].(string); ok {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}

	baseURL := strField("base_url")
	if baseURL == "" {
		return codexDirectProvider{}, false
	}
	wireAPI := strings.ToLower(strField("wire_api"))
	if wireAPI == "" {
		wireAPI = "responses"
	}
	if wireAPI != "responses" && wireAPI != "chat" {
		return codexDirectProvider{}, false
	}

	requiresAuth := true
	if ov, ok := pFields[provider]["requires_openai_auth"]; ok {
		requiresAuth = !strings.EqualFold(strings.TrimSpace(ov), "false")
	} else if pdef != nil {
		if b, ok := pdef["requires_openai_auth"].(bool); ok {
			requiresAuth = b
		}
	}

	headers := map[string]string{}
	if pdef != nil {
		if hh, ok := pdef["http_headers"].(map[string]any); ok {
			for k, v := range hh {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					headers[k] = s
				}
			}
		}
		if eh, ok := pdef["env_http_headers"].(map[string]any); ok {
			for k, v := range eh {
				if envName, ok := v.(string); ok {
					if val := codexLookupEnv(strings.TrimSpace(envName), aliasEnv); val != "" {
						headers[k] = val
					}
				}
			}
		}
	}
	queryParams := map[string]string{}
	if pdef != nil {
		if qp, ok := pdef["query_params"].(map[string]any); ok {
			for k, v := range qp {
				if s, ok := v.(string); ok {
					queryParams[k] = s
				}
			}
		}
	}

	apiKey := strField("experimental_bearer_token")
	if apiKey == "" {
		if envKey := strField("env_key"); envKey != "" {
			apiKey = codexLookupEnv(envKey, aliasEnv)
		}
	}
	if apiKey == "" {
		apiKey = cmp.Or(codexLookupEnv("OPENAI_API_KEY", aliasEnv), codexAuthJSONAPIKey(chome))
	}
	hasAuthHeader := false
	for k := range headers {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "authorization" || lk == "api-key" || lk == "x-api-key" {
			hasAuthHeader = true
			break
		}
	}
	if requiresAuth && apiKey == "" && !hasAuthHeader {
		return codexDirectProvider{}, false
	}

	proxyURL := cmp.Or(codexLookupEnv("HTTPS_PROXY", aliasEnv), codexLookupEnv("https_proxy", aliasEnv), codexLookupEnv("HTTP_PROXY", aliasEnv), codexLookupEnv("http_proxy", aliasEnv))
	return codexDirectProvider{
		model:       model,
		effort:      effort,
		baseURL:     baseURL,
		wireAPI:     wireAPI,
		apiKey:      apiKey,
		headers:     headers,
		queryParams: queryParams,
		proxyURL:    proxyURL,
	}, true
}

func streamCodexDirectHTTP(ctx context.Context, target codexDirectProvider, sysPrompt, userPrompt string, onDelta func(string) error) (string, error) {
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
		return "", errors.New(scrubSmallModelSecrets(err.Error(), target.apiKey, target.proxyURL))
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
	if target.proxyURL != "" {
		if pu, perr := url.Parse(target.proxyURL); perr == nil {
			transport.Proxy = func(r *http.Request) (*url.URL, error) {
				if isLoopbackHost(r.URL.Hostname()) {
					return nil, nil
				}
				return pu, nil
			}
		}
	}
	client := &http.Client{Transport: transport, Timeout: asideTimeout + 5*time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", smallModelTransportError(err, target.apiKey, target.proxyURL)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
		msg := fmt.Sprintf("codex provider HTTP %d", resp.StatusCode)
		if snippet := strings.TrimSpace(clip(scrubSmallModelSecrets(string(raw), target.apiKey, target.proxyURL), 240)); snippet != "" {
			msg += ": " + snippet
		}
		return "", errors.New(msg)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
		if rerr != nil {
			return "", smallModelTransportError(rerr, target.apiKey, target.proxyURL)
		}
		text, perr := parseSmallModelReply(proto, raw, nil)
		if perr != nil {
			return "", errors.New(scrubSmallModelSecrets(perr.Error(), target.apiKey, target.proxyURL))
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
			if errors.Is(perr, errSmallModelTruncated) {
				streamErr = perr
			} else {
				streamErr = errors.New(scrubSmallModelSecrets(perr.Error(), target.apiKey, target.proxyURL))
			}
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
			return full.String(), smallModelTransportError(rerr, target.apiKey, target.proxyURL)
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

// buildIsolatedCodexHome creates a minimal CODEX_HOME carrying ONLY auth.json
// and model/provider transport fields from config.toml (stripping user
// developer_instructions, instructions, MCP servers, skills, and AGENTS.md).
func buildIsolatedCodexHome(home, dir string, keep []string, aliasEnv map[string]string) string {
	srcHome := codexEffectiveHome(home, aliasEnv)
	isoHome := filepath.Join(dir, "codex-home")
	if err := os.MkdirAll(isoHome, 0o700); err != nil {
		return ""
	}
	if srcAuth := filepath.Join(srcHome, "auth.json"); func() bool { _, serr := os.Stat(srcAuth); return serr == nil }() {
		_ = os.Symlink(srcAuth, filepath.Join(isoHome, "auth.json"))
	}
	raw, err := os.ReadFile(filepath.Join(srcHome, "config.toml"))
	if err != nil || len(raw) == 0 {
		return isoHome
	}
	var cfg map[string]any
	if toml.Unmarshal(raw, &cfg) != nil {
		return isoHome
	}
	_, pOv, _, _ := parseCodexConfigOverrides(keep)
	minimal := map[string]any{}
	if m, ok := cfg["model"].(string); ok && strings.TrimSpace(m) != "" {
		minimal["model"] = strings.TrimSpace(m)
	}
	if cat, ok := cfg["model_catalog_json"].(string); ok && strings.TrimSpace(cat) != "" {
		minimal["model_catalog_json"] = strings.TrimSpace(cat)
	}
	provider := pOv
	if provider == "" {
		if p, ok := cfg["model_provider"].(string); ok {
			provider = strings.TrimSpace(p)
		}
	}
	if provider != "" {
		minimal["model_provider"] = provider
		if providers, ok := cfg["model_providers"].(map[string]any); ok {
			if pdef, ok := providers[provider].(map[string]any); ok {
				allowedFields := []string{
					"name", "base_url", "wire_api", "env_key", "env_key_instructions",
					"experimental_bearer_token", "http_headers", "env_http_headers",
					"query_params", "requires_openai_auth", "request_max_retries",
					"stream_max_retries", "stream_idle_timeout_ms",
				}
				cleanDef := map[string]any{}
				for _, k := range allowedFields {
					if v, exists := pdef[k]; exists {
						cleanDef[k] = v
					}
				}
				if len(cleanDef) > 0 {
					minimal["model_providers"] = map[string]any{provider: cleanDef}
				}
			}
		}
	}
	if len(minimal) > 0 {
		if out, merr := toml.Marshal(minimal); merr == nil {
			_ = os.WriteFile(filepath.Join(isoHome, "config.toml"), out, 0o600)
		}
	}
	return isoHome
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// runCodexAppServerStream runs an isolated ephemeral turn over `codex app-server --stdio`
// so `item/agentMessage/delta` notifications stream incrementally in real time.
func (s *Server) runCodexAppServerStream(
	ctx context.Context,
	path, dir string,
	router routerView,
	keep []string,
	aliasEnv map[string]string,
	via, prompt string,
	onDelta func(string) error,
) (string, error) {
	args := codexAppServerStreamArgs(router, keep)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd, err := s.asideCommand(runCtx, path, args, aliasEnv, via)
	if err != nil {
		return "", err
	}
	if isoHome := buildIsolatedCodexHome(s.home, dir, keep, aliasEnv); isoHome != "" {
		cmd.Env = setEnvKV(cmd.Env, "CODEX_HOME", isoHome)
	}
	cmd.Dir = dir
	cmd.SysProcAttr = extSysProcAttr()
	cmd.SysProcAttr.Setpgid, cmd.SysProcAttr.Setsid = false, true
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = asideKillGrace
	var stderr cappedBuf
	cmd.Stderr = &stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}

	cleanup := func() {
		_ = stdin.Close()
		cancel()
	}

	send := func(v any) error {
		raw, merr := json.Marshal(v)
		if merr != nil {
			return merr
		}
		raw = append(raw, '\n')
		_, werr := stdin.Write(raw)
		return werr
	}

	reader := bufio.NewReaderSize(stdout, 16*1024)
	readMsg := func() ([]byte, error) {
		for {
			line, rerr := reader.ReadBytes('\n')
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				return trimmed, nil
			}
			if rerr != nil {
				return nil, rerr
			}
		}
	}

	type rpcMsg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	waitResp := func(wantID string) (json.RawMessage, error) {
		for {
			raw, rerr := readMsg()
			if rerr != nil {
				return nil, rerr
			}
			var m rpcMsg
			if json.Unmarshal(raw, &m) != nil {
				continue
			}
			if len(m.ID) > 0 && m.Method != "" {
				// Decline any unexpected server request during handshake.
				_ = send(map[string]any{"id": json.RawMessage(m.ID), "error": map[string]any{"code": -32601, "message": "tools disabled in preview"}})
				continue
			}
			if strings.TrimSpace(string(m.ID)) == wantID && m.Method == "" {
				if m.Error != nil {
					return nil, fmt.Errorf("codex: %s (%d)", clip(oneLine(m.Error.Message), 240), m.Error.Code)
				}
				return m.Result, nil
			}
		}
	}

	if err := send(map[string]any{
		"id":     1,
		"method": "initialize",
		"params": map[string]any{
			"clientInfo":   map[string]any{"name": "duomu", "version": "1"},
			"capabilities": map[string]any{"experimentalApi": true},
		},
	}); err != nil {
		cleanup()
		_ = cmd.Wait()
		return "", err
	}
	if _, err := waitResp("1"); err != nil {
		cleanup()
		_ = cmd.Wait()
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, clip(oneLine(msg), 240))
		}
		return "", err
	}
	if err := send(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		cleanup()
		_ = cmd.Wait()
		return "", err
	}

	threadParams := map[string]any{
		"ephemeral":        true,
		"cwd":              dir,
		"approvalPolicy":   "never",
		"sandbox":          "read-only",
		"baseInstructions": asidePreamble,
	}
	if router.Model != "" {
		threadParams["model"] = router.Model
	}
	if err := send(map[string]any{"id": 2, "method": "thread/start", "params": threadParams}); err != nil {
		cleanup()
		_ = cmd.Wait()
		return "", err
	}
	threadRaw, err := waitResp("2")
	if err != nil {
		cleanup()
		_ = cmd.Wait()
		return "", err
	}
	var threadRes struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(threadRaw, &threadRes) != nil || threadRes.Thread.ID == "" {
		cleanup()
		_ = cmd.Wait()
		return "", errors.New("codex app-server returned empty thread id")
	}

	turnParams := map[string]any{
		"threadId": threadRes.Thread.ID,
		"input":    []map[string]any{{"type": "text", "text": prompt}},
	}
	if router.Effort != "" {
		turnParams["effort"] = router.Effort
	}
	if err := send(map[string]any{"id": 3, "method": "turn/start", "params": turnParams}); err != nil {
		cleanup()
		_ = cmd.Wait()
		return "", err
	}

	var full strings.Builder
	emit := func(delta string) error {
		if delta == "" {
			return nil
		}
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

	for {
		raw, rerr := readMsg()
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) && parseErr == nil {
				parseErr = rerr
			}
			break
		}
		var m rpcMsg
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if len(m.ID) > 0 && m.Method != "" {
			_ = send(map[string]any{"id": json.RawMessage(m.ID), "error": map[string]any{"code": -32601, "message": "tools disabled in preview"}})
			continue
		}
		if strings.TrimSpace(string(m.ID)) == "3" && m.Method == "" {
			if m.Error != nil {
				parseErr = fmt.Errorf("codex: %s (%d)", clip(oneLine(m.Error.Message), 240), m.Error.Code)
				break
			}
			continue
		}
		switch m.Method {
		case "item/agentMessage/delta":
			var p struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(m.Params, &p) == nil && p.Delta != "" {
				writeErr = emit(p.Delta)
			}
		case "item/completed":
			var p struct {
				Item *struct {
					Type    string `json:"type"`
					Text    string `json:"text"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"item"`
			}
			if json.Unmarshal(m.Params, &p) == nil && p.Item != nil && (p.Item.Type == "agentMessage" || p.Item.Type == "agent_message" || p.Item.Type == "message") {
				txt := p.Item.Text
				if txt == "" {
					var b strings.Builder
					for _, c := range p.Item.Content {
						b.WriteString(c.Text)
					}
					txt = b.String()
				}
				if txt != "" {
					writeErr = emitSnapshot(txt)
				}
			}
		case "error":
			var p struct {
				WillRetry bool   `json:"willRetry"`
				Message   string `json:"message"`
				Error     *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(m.Params, &p) == nil && !p.WillRetry {
				msg := p.Message
				if p.Error != nil && strings.TrimSpace(p.Error.Message) != "" {
					msg = p.Error.Message
				}
				parseErr = fmt.Errorf("codex: %s", clip(oneLine(cmp.Or(msg, "error")), 240))
			}
		case "turn/completed":
			var p struct {
				Turn *struct {
					Status string `json:"status"`
					Error  *struct {
						Message string `json:"message"`
					} `json:"error"`
					Items []struct {
						Type    string `json:"type"`
						Text    string `json:"text"`
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"items"`
				} `json:"turn"`
			}
			if json.Unmarshal(m.Params, &p) == nil && p.Turn != nil {
				if p.Turn.Error != nil && strings.TrimSpace(p.Turn.Error.Message) != "" {
					parseErr = fmt.Errorf("codex: %s", clip(oneLine(p.Turn.Error.Message), 240))
					break
				}
				if p.Turn.Status != "" && p.Turn.Status != "completed" {
					parseErr = fmt.Errorf("codex: turn %s", clip(oneLine(p.Turn.Status), 120))
					break
				}
				if full.Len() == 0 {
					for _, it := range p.Turn.Items {
						if it.Type == "agentMessage" || it.Type == "agent_message" || it.Type == "message" {
							txt := it.Text
							if txt == "" {
								var b strings.Builder
								for _, c := range it.Content {
									b.WriteString(c.Text)
								}
								txt = b.String()
							}
							if txt != "" {
								writeErr = emitSnapshot(txt)
							}
						}
					}
				}
				completed = true
			} else {
				completed = true
			}
		}
		if writeErr != nil || parseErr != nil || completed {
			break
		}
	}

	cleanup()
	waitErr := cmd.Wait()
	if writeErr != nil {
		return full.String(), writeErr
	}
	if ctx.Err() != nil {
		return full.String(), ctx.Err()
	}
	if parseErr != nil {
		return full.String(), parseErr
	}
	if !completed {
		if waitErr != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return full.String(), fmt.Errorf("%w: %s", waitErr, clip(oneLine(msg), 240))
			}
			return full.String(), waitErr
		}
		return full.String(), errors.New("codex 流式输出未收到结束信号")
	}
	if strings.TrimSpace(full.String()) == "" {
		return "", errors.New("codex gave no result")
	}
	return strings.TrimSpace(full.String()), nil
}
