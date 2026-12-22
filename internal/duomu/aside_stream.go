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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
		args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules", "-s", "read-only"}
		for _, f := range asideCodexOff {
			args = append(args, "-c", "features."+f+"=false")
		}
		args = append(args, "-c", `web_search="disabled"`, "-o", out)
		return append(append(args, modelArgs(router.Kind, router.Model, router.Effort)...), "-")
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
			}
			msg := "远端流式预览中断"
			if json.Unmarshal([]byte(raw), &ev) == nil && strings.TrimSpace(ev.Error) != "" {
				msg = strings.TrimSpace(ev.Error)
			}
			streamErr = errors.New(msg)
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
		_ = writeEv("error", map[string]string{"error": err.Error()})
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
		if e != "" || (bin == "agy" && !agyTakesEffort(m)) {
			run.Effort = ""
		}
	} else if bin == "codex" && run.Model == "" {
		file := filepath.Join(cmp.Or(os.Getenv("CODEX_HOME"), codexRoot(s.home)), "config.toml")
		run.Model = codexConfigModel(file, readCodexConfig(file).value("", "profile"))
		model = run.Model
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

	out := filepath.Join(dir, "reply.txt")
	args := asideStreamArgs(routerView{Kind: run.Kind, Model: run.Model, Effort: run.Effort}, out)
	if bin == "codex" {
		args = append(append([]string{args[0]}, keep...), args[1:]...)
	} else {
		args = append(keep, args...)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd, err := s.asideCommand(runCtx, path, args, aliasEnv, via)
	if err != nil {
		return "", err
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
		Event  string         `json:"event"`
		Delta  string         `json:"delta"`
		Text   string         `json:"text"`
		Result agyAsideResult `json:"result"`
		Error  string         `json:"error"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return "", "", false, nil
	}
	switch frame.Event {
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
