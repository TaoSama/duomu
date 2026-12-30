package duomu

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	turnFileLimit  = 60
	turnPatchBytes = 12 << 10 // per tool, shared by all of its files
	turnPatchLines = 300      // per tool
)

// TurnFile describes an edit recorded by one successful tool call. Counts
// describe recorded edits, including repeated edits to a file in one turn.
type TurnFile struct {
	Path    string   `json:"path"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
	Lines   []string `json:"lines,omitempty"`
	Partial bool     `json:"partial,omitempty"`
	Unknown bool     `json:"unknown,omitempty"`
}

type turnFileScope struct {
	cwd   string
	roots []string
}

func newTurnFileScope(cwd string) turnFileScope {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	roots := workspacePathSpellings(cwd, home)
	if len(roots) == 0 {
		return turnFileScope{}
	}
	return turnFileScope{cwd: roots[0], roots: roots}
}

func workspacePathSpellings(cwd, home string) []string {
	if !filepath.IsAbs(cwd) {
		return nil
	}
	cwd = filepath.Clean(cwd)
	paths := []string{cwd}
	if real, err := filepath.EvalSymlinks(cwd); err == nil && real != cwd {
		paths = append(paths, real)
	}
	if !filepath.IsAbs(home) {
		return paths
	}
	home = filepath.Clean(home)
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil || home == realHome {
		return paths
	}
	// A checkout may already have disappeared. Resolve the home prefix on its own.
	for _, pair := range [][2]string{{home, realHome}, {realHome, home}} {
		rel, err := filepath.Rel(pair[0], cwd)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		alias := filepath.Join(pair[1], rel)
		if !slices.Contains(paths, alias) {
			paths = append(paths, alias)
		}
	}
	return paths
}

// Paths are transcript labels only. Never read a file or inspect its contents
// to reconstruct an earlier edit. Compare the known spellings of the workspace.
func (s turnFileScope) path(path string) string {
	if len(path) > 1024 || strings.ContainsAny(path, "\x00\r\n") ||
		strings.HasPrefix(path, "~") || slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return ""
	}
	if filepath.IsAbs(path) {
		rel := ""
		for _, root := range s.roots {
			if root != "" && root != filepath.Dir(root) && pathWithin(root, path) {
				rel, _ = filepath.Rel(root, path)
				break
			}
		}
		path = rel
	}
	if path == "" || filepath.Clean(path) == "." {
		return ""
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if turnPrivatePath(path) {
		return ""
	}
	return path
}

func turnPrivatePath(path string) bool {
	for path != filepath.Dir(path) {
		if privateDiskPath(path) {
			return true
		}
		dir, name := filepath.Dir(path), strings.ToLower(filepath.Base(path))
		switch name {
		case ".git", ".collie", ".duomu", ".secrets", ".credentials.json", "_netrc", ".env":
			return true
		case "auth.json", "sessions", "archived_sessions":
			if filepath.Base(dir) == ".codex" {
				return true
			}
		case "projects":
			if filepath.Base(dir) == ".claude" {
				return true
			}
		}
		if strings.HasPrefix(name, ".env.") {
			return true
		}
		path = dir
	}
	return false
}

func (t *transcript) setTurnCwd(cwd string) {
	if filepath.IsAbs(cwd) && cwd != t.turnScope.cwd {
		t.turnScope = newTurnFileScope(cwd)
	}
}

type turnPatchBuilder struct {
	files        map[string]*TurnFile
	order        []*TurnFile
	bytes, lines int
}

func (b *turnPatchBuilder) file(path string) *TurnFile {
	if path == "" {
		return nil
	}
	if f := b.files[path]; f != nil {
		return f
	}
	if len(b.order) >= turnFileLimit {
		return nil
	}
	ensureMap(&b.files)
	f := &TurnFile{Path: path}
	b.files[path] = f
	b.order = append(b.order, f)
	return f
}

func (b *turnPatchBuilder) move(f *TurnFile, path string) *TurnFile {
	if f.Added == 0 && f.Removed == 0 && len(f.Lines) == 0 {
		delete(b.files, f.Path)
		b.order = slices.DeleteFunc(b.order, func(candidate *TurnFile) bool { return candidate == f })
	}
	return b.file(path)
}

func (b *turnPatchBuilder) line(f *TurnFile, line string) {
	switch {
	case strings.HasPrefix(line, "+"):
		f.Added++
	case strings.HasPrefix(line, "-"):
		f.Removed++
	}
	if f.Partial || b.bytes+len(line)+1 > turnPatchBytes || b.lines == turnPatchLines {
		f.Partial = true
		return
	}
	f.Lines = append(f.Lines, strings.Clone(line))
	b.bytes += len(line) + 1
	b.lines++
}

func (b *turnPatchBuilder) text(f *TurnFile, prefix, text string) {
	if text == "" {
		return
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		b.line(f, prefix+strings.TrimSuffix(line, "\r"))
	}
}

type turnEdit struct {
	Old                string `json:"old_string"`
	New                string `json:"new_string"`
	TargetContent      string `json:"TargetContent"`
	ReplacementContent string `json:"ReplacementContent"`
	Target             string `json:"Target"`
	Replacement        string `json:"Replacement"`
	All                bool   `json:"replace_all"`
}

func (b *turnPatchBuilder) edit(f *TurnFile, e turnEdit) {
	switch {
	case e.TargetContent != "" || e.ReplacementContent != "":
		e.Old, e.New = e.TargetContent, e.ReplacementContent
	case e.Target != "" || e.Replacement != "":
		e.Old, e.New = e.Target, e.Replacement
	}
	if e.Old == e.New {
		return
	}
	b.line(f, "@@")
	b.text(f, "-", e.Old)
	b.text(f, "+", e.New)
	f.Unknown = f.Unknown || e.All // logs may give only one of several matches
}

func (b *turnPatchBuilder) patch(scope turnFileScope, raw string) {
	var f *TurnFile
	var eligible bool
	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.HasPrefix(line, "*** Add File: "), strings.HasPrefix(line, "*** Update File: "), strings.HasPrefix(line, "*** Delete File: "):
			kind, path, _ := strings.Cut(line, ": ")
			f = b.file(scope.path(path))
			eligible = f != nil
			if f != nil && kind == "*** Delete File" {
				f.Unknown = true // apply_patch does not carry the removed contents
			}
		case strings.HasPrefix(line, "*** Move to: "):
			if eligible {
				f = b.move(f, scope.path(strings.TrimPrefix(line, "*** Move to: ")))
			}
			eligible = false
		case f != nil && line != "" && strings.ContainsRune(" +-", rune(line[0])):
			b.line(f, line)
		case f != nil && strings.HasPrefix(line, "@@"):
			b.line(f, line)
		}
	}
}

func turnToolFiles(scope turnFileScope, name string, raw json.RawMessage) []*TurnFile {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit", "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "apply_patch":
	default:
		return nil
	}
	var b turnPatchBuilder
	var wrapped string
	if json.Unmarshal(raw, &wrapped) == nil {
		raw = json.RawMessage(wrapped)
	}
	if name == "apply_patch" && strings.HasPrefix(strings.TrimSpace(string(raw)), "*** Begin Patch") {
		b.patch(scope, string(raw))
		return b.order
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	arg := func(keys ...string) string {
		for _, key := range keys {
			var s, inner string
			if json.Unmarshal(v[key], &s) == nil {
				if json.Unmarshal([]byte(s), &inner) == nil && key[0] >= 'A' && key[0] <= 'Z' {
					return inner // Antigravity JSON-encodes values inside the argument object
				}
				return s
			}
		}
		return ""
	}
	if name == "apply_patch" {
		b.patch(scope, arg("patch", "input"))
		return b.order
	}
	f := b.file(scope.path(arg("file_path", "path", "TargetFile", "AbsolutePath", "Path", "notebook_path")))
	if f == nil {
		return nil
	}
	if name == "Write" || name == "write_file" || name == "write_to_file" {
		b.text(f, "+", arg("content", "CodeContent", "Content"))
		f.Unknown = true // a write may replace existing bytes
		return b.order
	}
	var edits []turnEdit
	var batch json.RawMessage
	switch name {
	case "MultiEdit", "multi_replace_file_content":
		batch = v["edits"]
		if batch == nil {
			batch = v["ReplacementChunks"]
		}
	case "edit_file":
		batch = v["Edits"]
	case "NotebookEdit":
		f.Unknown = true
		return b.order
	}
	if batch != nil {
		if json.Unmarshal(batch, &wrapped) == nil {
			batch = json.RawMessage(wrapped)
		}
		if json.Unmarshal(batch, &edits) != nil {
			return nil
		}
	} else {
		var edit turnEdit
		if json.Unmarshal(raw, &edit) != nil {
			return nil
		}
		edit.TargetContent, edit.ReplacementContent = arg("TargetContent", "Target"), arg("ReplacementContent", "Replacement")
		edit.Target, edit.Replacement = "", ""
		edits = []turnEdit{edit}
	}
	for _, e := range edits {
		b.edit(f, e)
	}
	if len(f.Lines) == 0 && !f.Unknown && !f.Partial {
		return nil
	}
	return b.order
}

var turnExitCode = regexp.MustCompile(`(?mi)^(?:(?:process|command) )?(?:exited with code|exit code)[: ]+(-?\d+)\b`)

func agyTurnFailure(name, output string) string {
	switch name {
	case "run_command", "command_status":
		for line := range strings.SplitSeq(output, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Command output:") || strings.HasPrefix(line, "Output:") {
				break
			}
			if code := turnExitCode.FindStringSubmatch(line); code != nil {
				return turnExitSummary(code[1])
			}
		}
	}
	return ""
}

func turnExitSummary(code string) string {
	if code != "0" {
		return "退出码 " + code
	}
	return ""
}

func turnFailure(output string) string {
	output = strings.TrimSpace(output)
	if code := turnExitCode.FindStringSubmatch(output); code != nil {
		return turnExitSummary(code[1])
	}
	line, _, _ := strings.Cut(output, "\n")
	lower := strings.ToLower(line)
	for _, prefix := range []string{"error:", "tool error", "failed:", "failed to ", "apply_patch verification failed", "patch failed", "invalid patch"} {
		if strings.HasPrefix(lower, prefix) {
			return clip(line, 160)
		}
	}
	return ""
}

func (t *transcript) startTurnTool(m *Message, raw json.RawMessage, at time.Time) {
	if t.wbTurn || m.compact {
		return
	}
	t.recordPlan(m.Name, raw)
	t.rememberTurnTool(m)
	m.turnFiles = turnToolFiles(t.turnScope, m.Name, raw)
	if m.Name == "apply_patch" && patchHasDelete(raw) {
		m.hasDelete = true
	}
	if !at.IsZero() {
		m.ToolAt = at.UnixMilli()
	}
}

func (m *Message) finishTurnTool(output string, failed bool, summary string) {
	m.setToolResult(output, failed || summary != "")
	if m.Kind != "tool" {
		return
	}
	if m.Error {
		if summary == "" {
			line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
			summary = clip(line, 160)
		}
		if summary == "" {
			summary = "工具执行失败"
		}
		m.ToolFailure = summary
		m.ToolFiles = nil
	} else {
		m.ToolFailure = ""
		if m.turnFiles != nil {
			m.ToolFiles = m.turnFiles
		}
	}
	m.turnFiles = nil
}

func turnPatchInput(files []*TurnFile) string {
	if len(files) == 0 {
		return "补丁"
	}
	s := files[0].Path
	if len(files) > 1 {
		s += " 等 " + strconv.Itoa(len(files)) + " 个文件"
	}
	return clip(s, maxInput)
}

// Claude reports the actual edited ranges when available. They preserve
// context, real line numbers and the multiplicity of replace_all.
func (m *Message) finishClaudeTurnTool(output string, failed bool, raw json.RawMessage, single bool) {
	if single && !failed && len(m.turnFiles) == 1 {
		var result struct {
			Type     string  `json:"type"`
			Original *string `json:"originalFile"`
			Content  *string `json:"content"`
			Patch    []struct {
				OldStart int      `json:"oldStart"`
				OldLines int      `json:"oldLines"`
				NewStart int      `json:"newStart"`
				NewLines int      `json:"newLines"`
				Lines    []string `json:"lines"`
			} `json:"structuredPatch"`
		}
		if json.Unmarshal(raw, &result) == nil {
			var b turnPatchBuilder
			f := b.file(m.turnFiles[0].Path)
			switch {
			case len(result.Patch) != 0:
				for _, h := range result.Patch {
					b.line(f, fmt.Sprintf("@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines))
					for _, line := range h.Lines {
						b.line(f, line)
					}
				}
				m.turnFiles = b.order
			case m.Name == "Write" && result.Type == "create":
				m.turnFiles[0].Unknown = false
			case m.Name == "Write" && result.Original != nil && result.Content != nil:
				b.text(f, "-", *result.Original)
				b.text(f, "+", *result.Content)
				m.turnFiles = b.order
			}
		}
	}
	m.finishTurnTool(output, failed, "")
}
