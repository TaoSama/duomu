package collie

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// An agent is often started in ~ or a repository root and then edits a
// checkout elsewhere: a worktree, or another repository. Its transcript says
// where it worked; the sidebar groups and badges the session by that checkout
// instead of the directory it was started in.

// sessionWorkDirTail bounds the first read of a transcript. Later reads only
// parse what was appended since.
const sessionWorkDirTail = 1 << 20

// workDir is the checkout a session last worked in.
type workDir struct {
	// Checkout: the root of the checkout, which carries the branch and PRs.
	Checkout string
	// Repo: the main worktree of its repository, which names the project. A
	// linked worktree shares its repository's project.
	Repo string
}

// Candidates are ranked: a path the agent wrote to, changed into or ran a
// command in says more than the session's own directory, which says more
// than a file it only read (another repository's docs, say).
const (
	workDirWrite = iota
	workDirContext
	workDirRead
	workDirTiers
)

type sessionWorkDirCache struct {
	mu    sync.Mutex
	files map[string]workDirScan
	dirs  map[string]workDirLookup
}

type workDirScan struct {
	size   int64
	mtime  time.Time
	offset int64 // end of the last complete line parsed
	found  [workDirTiers]workDir
}

type workDirLookup struct {
	dir   workDir
	until time.Time
}

// sessionWorkDir reads the transcript at path (of an agent kind) for the
// checkout it last worked in; empty when none is known, so callers keep the
// launch directory.
func (s *Server) sessionWorkDir(path, kind string) workDir {
	if path == "" || compressedCodex(path, kind) {
		return workDir{}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return workDir{}
	}
	c := &s.sessionWorkDirs
	c.mu.Lock()
	scan, ok := c.files[path]
	c.mu.Unlock()
	size := info.Size()
	if ok && scan.size == size && scan.mtime.Equal(info.ModTime()) {
		return scan.result()
	}
	// An appended transcript is read from where the last read stopped; a
	// rewritten or truncated one is read again from its tail.
	start := scan.offset
	if !ok || size < scan.size || size-start > sessionWorkDirTail {
		scan = workDirScan{}
		start = max(0, size-sessionWorkDirTail-1)
	}
	if chunk, consumed, ok := readCompleteLines(path, start, size); ok {
		var cands workDirCandidates
		for line := range bytes.SplitSeq(chunk, []byte{'\n'}) {
			cands.readLine(line, kind)
		}
		for tier, list := range cands {
			for i := len(list) - 1; i >= 0; i-- {
				if dir := s.workDirOf(list[i]); dir.Checkout != "" {
					scan.found[tier] = dir
					break
				}
			}
		}
		scan.offset = consumed
	}
	scan.size, scan.mtime = size, info.ModTime()
	c.mu.Lock()
	cacheSessionGit(&c.files, path, scan)
	c.mu.Unlock()
	return scan.result()
}

func (w workDirScan) result() workDir {
	for _, dir := range w.found {
		if dir.Checkout != "" {
			return dir
		}
	}
	return workDir{}
}

// readCompleteLines returns the whole lines in [start, size) and where the
// last one ends. A start inside the file drops the line it cuts, unless the
// byte before it ends a line.
func readCompleteLines(path string, start, size int64) ([]byte, int64, bool) {
	if start >= size {
		return nil, start, true
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	defer f.Close()
	from := start
	if start > 0 {
		from = start - 1
	}
	buf := make([]byte, size-from)
	if _, err := f.ReadAt(buf, from); err != nil {
		return nil, 0, false
	}
	if start > 0 {
		if buf[0] == '\n' {
			buf = buf[1:]
		} else if _, rest, found := bytes.Cut(buf, []byte{'\n'}); found {
			buf = rest
		} else {
			return nil, start, true
		}
	}
	end := bytes.LastIndexByte(buf, '\n')
	if end < 0 {
		return nil, size - int64(len(buf)), true
	}
	return buf[:end], size - int64(len(buf)) + int64(end) + 1, true
}

type workDirCandidates [workDirTiers][]string

func (p *workDirCandidates) add(tier int, path string) {
	if path != "" {
		p[tier] = append(p[tier], path)
	}
}

// editTools write the file their path argument names.
var editTools = map[string]bool{
	"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	"apply_patch": true, "write_file": true, "edit_file": true,
	"write_to_file": true, "replace_file_content": true, "multi_replace_file_content": true,
}

func (p *workDirCandidates) readLine(line []byte, kind string) {
	if len(line) == 0 {
		return
	}
	var event map[string]any
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch kind {
	case "claude":
		if cwd, ok := event["cwd"].(string); ok {
			p.add(workDirContext, cwd)
		}
		message, _ := event["message"].(map[string]any)
		blocks, _ := message["content"].([]any)
		for _, block := range blocks {
			tool, _ := block.(map[string]any)
			if tool["type"] == "tool_use" {
				name, _ := tool["name"].(string)
				args, _ := tool["input"].(map[string]any)
				p.toolArgs(name, args)
			}
		}
	case "codex":
		p.codexLine(event)
	case "agy":
		calls, _ := event["tool_calls"].([]any)
		for _, call := range calls {
			tool, _ := call.(map[string]any)
			name, _ := tool["name"].(string)
			p.toolArgs(name, objectArg(tool["args"]))
		}
	}
}

func (p *workDirCandidates) codexLine(event map[string]any) {
	payload, _ := event["payload"].(map[string]any)
	switch event["type"] {
	case "turn_context":
		if cwd, ok := payload["cwd"].(string); ok {
			p.add(workDirContext, cwd)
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
		p.toolArgs(name, args)
		if name == "apply_patch" {
			input, _ := payload["input"].(string)
			patch, _ := args["patch"].(string)
			p.patchFiles(firstNonEmpty(input, patch, raw))
		}
	}
}

// command records where a command ran, then where its leading cd went.
func (p *workDirCandidates) command(cwd, command any) {
	if dir, ok := cwd.(string); ok {
		p.add(workDirWrite, dir)
	}
	p.add(workDirWrite, leadingCd(command))
}

func (p *workDirCandidates) patchFiles(patch string) {
	for line := range strings.SplitSeq(patch, "\n") {
		header, file, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if header == "*** Update File" || header == "*** Add File" {
			p.add(workDirWrite, file)
		}
	}
}

func (p *workDirCandidates) toolArgs(name string, args map[string]any) {
	if args == nil {
		return
	}
	for _, key := range []string{"workdir", "cwd", "Cwd"} {
		if dir, ok := args[key].(string); ok {
			p.add(workDirWrite, dir)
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
		p.add(workDirWrite, leadingCd(args[key]))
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

// workDirOf finds the checkout enclosing a path from a transcript. Agent and
// Collie state directories, and the home directory itself, are no project.
func (s *Server) workDirOf(candidate string) workDir {
	path := unquoteArg(candidate)
	if strings.HasPrefix(path, "file://") {
		u, err := url.Parse(path)
		if err != nil {
			return workDir{}
		}
		path = u.Path
	}
	if strings.HasPrefix(path, "~/") && s.home != "" {
		path = filepath.Join(s.home, path[2:])
	}
	if !filepath.IsAbs(path) {
		return workDir{}
	}
	path = filepath.Clean(path)
	data := collieDir()
	if excludedWorkDir(path, s.home, data) {
		return workDir{}
	}
	dir := path
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		dir = filepath.Dir(path)
	}
	c := &s.sessionWorkDirs
	now := time.Now()
	c.mu.Lock()
	lookup, ok := c.dirs[dir]
	c.mu.Unlock()
	if ok && now.Before(lookup.until) {
		return lookup.dir
	}
	// Resolve symlinks first, including the existing part of the path of a
	// file not created yet, so a checkout is named by one path.
	resolved := firstNonEmpty(s.projectPath(dir), dir)
	home := firstNonEmpty(s.projectPath(s.home), s.home)
	data = firstNonEmpty(s.projectPath(data), data)
	var found workDir
	if !excludedWorkDir(resolved, home, data) {
		for d := resolved; d != home; d = filepath.Dir(d) {
			if info, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
				if info.IsDir() {
					found = workDir{Checkout: d, Repo: d}
					break
				}
				if info.Mode().IsRegular() {
					found = workDir{Checkout: d, Repo: firstNonEmpty(linkedWorktreeRepo(d), d)}
					break
				}
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	c.mu.Lock()
	cacheSessionGit(&c.dirs, dir, workDirLookup{found, now.Add(projectPathTTL)})
	c.mu.Unlock()
	return found
}

// linkedWorktreeRepo is the main worktree of the repository a linked
// worktree belongs to, from its .git file and the commondir Git keeps for it
// ("gitdir: <repo>/.git/worktrees/<name>", commondir "../.."). Empty for a
// submodule or a bare repository.
func linkedWorktreeRepo(checkout string) string {
	raw, err := os.ReadFile(filepath.Join(checkout, ".git"))
	if err != nil {
		return ""
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
	if !ok {
		return ""
	}
	gitDir = checkoutGitPath(checkout, strings.TrimSpace(gitDir))
	common, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	commonDir := checkoutGitPath(gitDir, strings.TrimSpace(string(common)))
	if filepath.Base(commonDir) != ".git" {
		return ""
	}
	return filepath.Dir(commonDir)
}

// checkoutGitPath makes a path Git printed relative to dir absolute.
func checkoutGitPath(dir, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

func excludedWorkDir(path, home, data string) bool {
	if path == home {
		return true
	}
	if home != "" {
		for _, name := range []string{".gemini", ".codex", ".claude", ".collie"} {
			if pathWithin(filepath.Join(home, name), path) {
				return true
			}
		}
	}
	return data != "" && pathWithin(data, path)
}
