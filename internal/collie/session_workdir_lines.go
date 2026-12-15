package collie

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Reading one transcript line for the directories it names, ranked by what
// the agent did there (session_workdir.go).

type workDirCandidates struct {
	tiers      [workDirTiers][]string
	defaultCwd string
}

func (p *workDirCandidates) add(tier int, path string) {
	if path != "" {
		p.tiers[tier] = append(p.tiers[tier], path)
	}
}

// lineMarkers: a line without any of these names no directory, so it is not
// decoded (tool output and reasoning make up most of a transcript).
var lineMarkers = map[string][][]byte{
	"claude": {[]byte(`"tool_use"`), []byte(`"cwd"`)},
	"codex":  {[]byte(`"turn_context"`), []byte(`"exec_command_end"`), []byte(`"item_completed"`), []byte(`"function_call"`), []byte(`"custom_tool_call"`)},
	"agy":    {[]byte(`"tool_calls"`)},
}

// editTools write the file their path argument names.
var editTools = map[string]bool{
	"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	"apply_patch": true, "write_file": true, "edit_file": true,
	"write_to_file": true, "replace_file_content": true, "multi_replace_file_content": true,
}

func (p *workDirCandidates) readLine(line []byte, kind string) {
	if !slices.ContainsFunc(lineMarkers[kind], func(m []byte) bool { return bytes.Contains(line, m) }) {
		return
	}
	var event map[string]any
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch kind {
	case "claude":
		// A subagent's work is its own, not the session's.
		if sidechain, _ := event["isSidechain"].(bool); sidechain {
			return
		}
		cwd, _ := event["cwd"].(string)
		p.add(workDirContext, cwd)
		message, _ := event["message"].(map[string]any)
		blocks, _ := message["content"].([]any)
		for _, block := range blocks {
			tool, _ := block.(map[string]any)
			if tool["type"] == "tool_use" {
				name, _ := tool["name"].(string)
				args, _ := tool["input"].(map[string]any)
				p.toolArgs(name, args, cwd)
			}
		}
	case "codex":
		p.codexLine(event)
	case "agy":
		calls, _ := event["tool_calls"].([]any)
		for _, call := range calls {
			tool, _ := call.(map[string]any)
			name, _ := tool["name"].(string)
			p.toolArgs(name, objectArg(tool["args"]), "")
		}
	}
}

func (p *workDirCandidates) codexLine(event map[string]any) {
	payload, _ := event["payload"].(map[string]any)
	switch event["type"] {
	case "turn_context":
		if cwd, ok := payload["cwd"].(string); ok {
			p.add(workDirContext, cwd)
			p.defaultCwd = filePath(cwd)
		}
		return
	case "event_msg":
		switch payload["type"] {
		case "exec_command_end":
			p.command(payload["cwd"], payload["command"])
		case "item_completed":
			item, _ := payload["item"].(map[string]any)
			switch item["type"] {
			case "CommandExecution":
				p.command(item["cwd"], item["command"])
			case "FileChange":
				changes, _ := item["changes"].(map[string]any)
				for file := range changes {
					p.add(workDirWrite, file)
				}
			}
		}
		return
	}
	switch payload["type"] {
	case "function_call", "custom_tool_call":
		name, _ := payload["name"].(string)
		name = strings.TrimPrefix(name, "functions.")
		raw, _ := payload["arguments"].(string)
		args := objectArg(raw)
		p.toolArgs(name, args, p.defaultCwd)
		if name == "apply_patch" {
			input, _ := payload["input"].(string)
			patch, _ := args["patch"].(string)
			p.patchFiles(firstNonEmpty(input, patch, raw))
		}
	}
}

// command records where a command ran, then where its leading cd went. A
// command left in the session's directory (a report, a status check) does
// not move the session out of a checkout it chose explicitly.
func (p *workDirCandidates) command(cwd, command any) {
	dir, _ := cwd.(string)
	dir = filePath(dir)
	tier := workDirWrite
	if dir == p.defaultCwd {
		tier = workDirContext
	}
	p.add(tier, dir)
	p.add(workDirWrite, againstDir(dir, leadingCd(command)))
}

// codexSessionCwd is the directory a Codex rollout's first record, its
// session_meta, names.
func codexSessionCwd(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			Cwd string `json:"cwd"`
		} `json:"payload"`
	}
	if json.NewDecoder(f).Decode(&meta) != nil || meta.Type != "session_meta" {
		return ""
	}
	return filePath(meta.Payload.Cwd)
}

// filePath turns a file:// URI into its path.
func filePath(s string) string {
	if !strings.HasPrefix(s, "file://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Path
}

// againstDir resolves a relative path against the absolute directory it was
// used in.
func againstDir(dir, path string) string {
	if path == "" || filepath.IsAbs(path) || strings.HasPrefix(path, "~") || !filepath.IsAbs(dir) {
		return path
	}
	return filepath.Join(dir, path)
}

func (p *workDirCandidates) patchFiles(patch string) {
	for line := range strings.SplitSeq(patch, "\n") {
		header, file, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if header == "*** Update File" || header == "*** Add File" {
			p.add(workDirWrite, file)
		}
	}
}

func (p *workDirCandidates) toolArgs(name string, args map[string]any, cwd string) {
	if args == nil {
		return
	}
	// A command's directory ranks the same here as in its completion event.
	for _, key := range []string{"workdir", "cwd", "Cwd"} {
		if dir, ok := args[key].(string); ok {
			p.command(dir, nil)
		}
	}
	tier := workDirRead
	if editTools[name] {
		tier = workDirWrite
	}
	for _, key := range []string{"file_path", "notebook_path", "path", "Path", "TargetFile", "AbsolutePath", "DirectoryPath", "SearchPath"} {
		if path, ok := args[key].(string); ok {
			p.add(tier, path)
		}
	}
	for _, key := range []string{"command", "cmd", "CommandLine"} {
		p.add(workDirWrite, againstDir(cwd, leadingCd(args[key])))
	}
}

// objectArg decodes tool arguments given as an object or as JSON text.
func objectArg(v any) map[string]any {
	switch v := v.(type) {
	case map[string]any:
		return v
	case string:
		var args map[string]any
		if json.Unmarshal([]byte(v), &args) == nil {
			return args
		}
	}
	return nil
}

// leadingCd is the directory a command line changes into first. A command
// given as an argv runs its script in the last argument (zsh -lc "cd …").
func leadingCd(command any) string {
	var line string
	switch v := command.(type) {
	case string:
		line = v
	case []any:
		if len(v) > 0 {
			line, _ = v[len(v)-1].(string)
		}
	}
	line = unquoteArg(line)
	if !strings.HasPrefix(line, "cd ") && !strings.HasPrefix(line, "cd\t") {
		return ""
	}
	words, err := shellSplit(line)
	if err != nil || len(words) < 2 || words[1].op {
		return ""
	}
	return words[1].text
}

// unquoteArg undoes the extra JSON or shell quoting some agents keep around an
// argument value ("\"/path\"").
func unquoteArg(s string) string {
	s = strings.TrimSpace(s)
	if inner, err := strconv.Unquote(s); err == nil {
		return strings.TrimSpace(inner)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}
