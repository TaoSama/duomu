package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const taskEditFileLimit = 50

type taskEditCall struct {
	cwd     string
	tool    string
	paths   []string
	started time.Time
}

type taskEditCollector struct {
	home, cwd, codexCwd string
	roots               []string
	private             []string
	calls               map[string]taskEditCall
	dirs                map[string]bool
}

func (s *Server) taskEditProjects(ctx context.Context, req taskDeliveryRequest, machine string) []taskProject {
	if req.Cwd == "" {
		return nil
	}
	files := newTaskEditCollector(s, s.expand(req.Cwd))
	s.scanDeliveryTranscript(ctx, req, files.read, func() { clear(files.calls) })
	projects := map[string]taskProject{}
	for dir := range files.dirs {
		if ctx.Err() != nil {
			break
		}
		if project := resolveTaskProject(ctx, dir, s.home, machine, true); project != nil {
			projects[project.ID] = *project
		}
	}
	var result []taskProject
	for _, project := range projects {
		result = append(result, project)
	}
	slices.SortFunc(result, func(a, b taskProject) int { return strings.Compare(a.ID, b.ID) })
	return result
}

func newTaskEditCollector(s *Server, cwd string) *taskEditCollector {
	c := &taskEditCollector{home: s.home, cwd: cwd, calls: map[string]taskEditCall{}, dirs: map[string]bool{}}
	for _, path := range []string{s.home, os.TempDir()} {
		if root, err := filepath.EvalSymlinks(path); err == nil && filepath.IsAbs(root) && root != filepath.Dir(root) {
			c.roots = append(c.roots, root)
		}
	}
	private := []string{collieDir(), os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CODEX_HOME")}
	if s.currentSuper() != nil {
		private = append(private, s.currentSuper().dir)
	}
	if s.home != "" {
		for _, rel := range []string{".duomu", ".collie", ".ssh", ".aws", ".kube", ".gnupg", ".credentials", ".secrets",
			".docker", ".config/gh", ".config/gcloud", ".local/share/keyrings", ".netrc",
			".codex/auth.json", ".codex/sessions", ".codex/archived_sessions", ".claude/.credentials.json", ".claude/projects"} {
			private = append(private, filepath.Join(s.home, rel))
		}
	}
	for _, path := range private {
		if path == "" {
			continue
		}
		if abs, err := filepath.Abs(path); err == nil {
			c.private = append(c.private, abs)
			if resolved, err := filepath.EvalSymlinks(abs); err == nil {
				c.private = append(c.private, resolved)
			}
		}
	}
	return c
}

func (c *taskEditCollector) privatePath(path string) bool {
	if slices.ContainsFunc(c.private, func(root string) bool { return pathWithin(root, path) }) {
		return true
	}
	for path != filepath.Dir(path) {
		name := strings.ToLower(filepath.Base(path))
		if privateDiskPath(path) || name == ".git" || name == ".secrets" || name == "_netrc" ||
			name == ".env" || strings.HasPrefix(name, ".env.") {
			return true
		}
		path = filepath.Dir(path)
	}
	return false
}

func (c *taskEditCollector) add(cwd, path string, writtenAfter time.Time) {
	if len(c.dirs) >= taskEditFileLimit || path == "" || strings.ContainsAny(path, "\x00\r\n") ||
		slices.Contains(strings.Split(path, string(filepath.Separator)), "..") {
		return
	}
	relative := !filepath.IsAbs(path) && !strings.HasPrefix(path, "~/")
	if relative {
		if !filepath.IsAbs(cwd) {
			return
		}
		path = filepath.Join(cwd, path)
	} else if rel, ok := strings.CutPrefix(path, "~/"); ok {
		path = filepath.Join(c.home, rel)
	}
	if c.privatePath(filepath.Clean(path)) {
		return
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || c.privatePath(path) {
		return
	}
	checkout, err := filepath.EvalSymlinks(cwd)
	insideCheckout := err == nil && filepath.IsAbs(checkout) && checkout != filepath.Dir(checkout) && pathWithin(checkout, path)
	if !insideCheckout && (relative || !slices.ContainsFunc(c.roots, func(root string) bool { return pathWithin(root, path) })) {
		return
	}
	info, err := os.Stat(path)
	if err == nil && info.Mode().IsRegular() && !info.ModTime().Before(writtenAfter) {
		c.dirs[filepath.Dir(path)] = true
	}
}

// Simple literal redirections expose an explicit target. An existing file
// counts only after a successful command and a modification during that call.
var taskEditRedirect = regexp.MustCompile(`[ \t]>>?[ \t]+[^ \t]`)

func taskEditShell(cwd, command string, started time.Time) taskEditCall {
	line, _, _ := strings.Cut(strings.TrimSpace(command), "\n")
	words, err := shellSplit(line)
	if err != nil || len(words) < 3 || started.IsZero() ||
		slices.ContainsFunc(words, func(word shWord) bool { return word.op }) {
		return taskEditCall{}
	}
	switch words[0].text {
	case "cat", "echo", "printf":
	default:
		return taskEditCall{}
	}
	call := taskEditCall{cwd: cwd, tool: "shell", started: started.Truncate(time.Second)}
	for _, match := range taskEditRedirect.FindAllStringIndex(line, -1) {
		prefix, err := shellSplit(line[:match[0]])
		if err != nil || len(prefix)+1 >= len(words) ||
			(words[len(prefix)].text != ">" && words[len(prefix)].text != ">>") {
			continue
		}
		rest := strings.TrimLeft(strings.TrimLeft(line[match[0]:], " \t"), ">")
		args, err := shellSplit(rest)
		if err == nil && len(args) != 0 && !strings.ContainsAny(args[0].text, "$`<>*?[") {
			call.paths = append(call.paths, args[0].text)
		}
	}
	return call
}

func taskEditShellSucceeded(output string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "Process exited with code ") {
			return deliveryExitSuccess.MatchString(line)
		}
		if strings.HasPrefix(line, "Output:") || strings.HasPrefix(line, "Final output:") {
			break
		}
	}
	return false
}

func taskEditPatchOutput(raw json.RawMessage) string {
	output := textOf(raw)
	if len(output) > 0 {
		raw = []byte(output)
	}
	var wrapped struct {
		Output   string `json:"output"`
		Metadata struct {
			ExitCode int `json:"exit_code"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &wrapped) == nil {
		if wrapped.Metadata.ExitCode != 0 {
			return ""
		}
		return wrapped.Output
	}
	return output
}

func (c *taskEditCollector) read(row []byte, format string) {
	var entry struct {
		Type    string    `json:"type"`
		Cwd     string    `json:"cwd"`
		At      time.Time `json:"timestamp"`
		Private bool      `json:"isSidechain"`
		Compact bool      `json:"isCompactSummary"`
		Meta    struct {
			Compaction bool `json:"compaction_output"`
		} `json:"metadata"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type, Name string
			Cwd        string          `json:"cwd"`
			ID         string          `json:"call_id"`
			Arguments  string          `json:"arguments"`
			Output     json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(row, &entry) != nil || entry.Private || entry.Compact || entry.Meta.Compaction {
		return
	}
	cwd := c.cwd
	if filepath.IsAbs(entry.Cwd) {
		cwd = entry.Cwd
	}
	if format == "codex" {
		p := entry.Payload
		if entry.Type == "turn_context" || entry.Type == "session_meta" {
			if filepath.IsAbs(p.Cwd) {
				c.codexCwd = p.Cwd
			}
			return
		}
		if entry.Type != "response_item" || p.ID == "" {
			return
		}
		if !filepath.IsAbs(entry.Cwd) && c.codexCwd != "" {
			cwd = c.codexCwd
		}
		c.readCodex(cwd, entry.At, p.Type, p.Name, p.ID, p.Arguments, p.Output)
		return
	}
	if entry.Type == "assistant" || entry.Type == "user" {
		c.readClaude(entry.Type, cwd, entry.At, entry.Message.Content)
	}
}

func (c *taskEditCollector) readCodex(cwd string, at time.Time, kind, name, id, arguments string, output json.RawMessage) {
	switch kind {
	case "custom_tool_call", "function_call":
		if name != "apply_patch" && name != "exec_command" {
			return
		}
		var input deliveryShellArgs
		err := json.Unmarshal([]byte(arguments), &input)
		if err == nil && filepath.IsAbs(input.Workdir) {
			cwd = input.Workdir
		}
		if name == "apply_patch" {
			c.calls[id] = taskEditCall{cwd: cwd, tool: name}
		} else if err == nil {
			if call := taskEditShell(cwd, input.Cmd, at); len(call.paths) != 0 {
				c.calls[id] = call
			}
		}
	case "custom_tool_call_output", "function_call_output":
		call, ok := c.calls[id]
		delete(c.calls, id)
		if !ok {
			return
		}
		if call.tool == "apply_patch" {
			_, paths, success := strings.Cut(taskEditPatchOutput(output), "Success. Updated the following files:\n")
			if success {
				for line := range strings.SplitSeq(paths, "\n") {
					if strings.HasPrefix(line, "A ") || strings.HasPrefix(line, "M ") {
						c.add(call.cwd, line[2:], time.Time{})
					}
				}
			}
		} else if taskEditShellSucceeded(textOf(output)) {
			c.finish(call)
		}
	}
}

func (c *taskEditCollector) readClaude(role, cwd string, at time.Time, content json.RawMessage) {
	var blocks []struct {
		Type, ID, Name string
		CallID         string `json:"tool_use_id"`
		Error          bool   `json:"is_error"`
		Input          struct {
			Path         string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
			Command      string `json:"command"`
		} `json:"input"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, block := range blocks {
		switch {
		case role == "assistant" && block.Type == "tool_use" && block.ID != "":
			switch block.Name {
			case "Bash":
				if call := taskEditShell(cwd, block.Input.Command, at); len(call.paths) != 0 {
					c.calls[block.ID] = call
				}
			case "Write", "Edit", "MultiEdit":
				c.calls[block.ID] = taskEditCall{cwd: cwd, paths: []string{block.Input.Path}}
			case "NotebookEdit":
				c.calls[block.ID] = taskEditCall{cwd: cwd, paths: []string{block.Input.NotebookPath}}
			}
		case role == "user" && block.Type == "tool_result":
			call, ok := c.calls[block.CallID]
			delete(c.calls, block.CallID)
			if ok && !block.Error {
				c.finish(call)
			}
		}
	}
}

func (c *taskEditCollector) finish(call taskEditCall) {
	for _, path := range call.paths {
		c.add(call.cwd, path, call.started)
	}
}
