package duomu

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxDeliveryArtifacts = 50

type deliveryArtifact struct {
	ID            string              `json:"id,omitempty"`
	Path          string              `json:"path"`
	Name          string              `json:"name"`
	Kind          string              `json:"kind"`
	URL           string              `json:"url,omitempty"`
	Provider      string              `json:"provider,omitempty"`
	ExternalType  string              `json:"external_type,omitempty"`
	ExternalToken string              `json:"external_token,omitempty"`
	CanonicalURL  string              `json:"canonical_url,omitempty"`
	Shares        []larkArtifactShare `json:"shares,omitempty"`
	Version       string              `json:"version,omitempty"`
	Digest        string              `json:"digest,omitempty"`
	Snapshot      string              `json:"snapshot,omitempty"`
	Machine       string              `json:"machine,omitempty"`
	Old           bool                `json:"old,omitempty"`
	Captured      time.Time           `json:"captured,omitzero"`
	observed      time.Time
}

type deliveryArtifactCall struct {
	cwd, tool string
	paths     []string
	started   time.Time
}

type deliveryArtifacts struct {
	server   *Server
	roots    []string
	data     []string
	secret   []string
	calls    map[string]deliveryArtifactCall
	seen     map[string]bool
	items    []deliveryArtifact
	larkSeen map[string]int
	external []deliveryArtifact
	at       time.Time
}

var deliveryFileLink = regexp.MustCompile(`\[[^\]\n]+\]\((<[^>\n]+>|[^)\n]+)\)`)
var deliveryLarkLink = regexp.MustCompile("https://[^\\s<>\\x22'\\x60)\\]]+")
var deliveryInlinePath = regexp.MustCompile("\x60((?:file://|~/|/)[^\x60\n]+)\x60")
var deliveryFileLocation = regexp.MustCompile(`(?::[0-9]+(?::[0-9]+)?|#L[0-9]+(?:-L?[0-9]+)?)$`)

func newDeliveryArtifacts(s *Server) *deliveryArtifacts {
	a := &deliveryArtifacts{server: s, calls: map[string]deliveryArtifactCall{}, seen: map[string]bool{}, larkSeen: map[string]int{}}
	data := []string{collieDir()}
	if s.home != "" {
		data = append(data, filepath.Join(s.home, ".duomu"), filepath.Join(s.home, ".collie"))
	}
	if s.currentSuper() != nil {
		data = append(data, s.currentSuper().dir)
	}
	roots := []string{s.home, os.TempDir()}
	for _, dir := range data {
		absolute, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		a.data = append(a.data, absolute)
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			a.data = append(a.data, resolved)
		}
		roots = append(roots, filepath.Join(absolute, "uploads"))
	}
	for _, dir := range roots {
		if dir == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(dir); err == nil && filepath.IsAbs(resolved) && resolved != filepath.Dir(resolved) {
			a.roots = append(a.roots, resolved)
		}
	}
	if dir := s.workbenchRouterDir(); dir != "" {
		if absolute, err := filepath.Abs(dir); err == nil {
			a.secret = append(a.secret, absolute)
			if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
				a.secret = append(a.secret, resolved)
			}
		}
	}
	if s.home != "" {
		for _, name := range []string{".ssh", ".aws", ".kube", ".gnupg", ".credentials", ".secrets", ".netrc",
			".docker", ".config/gh", ".config/gcloud", ".local/share/keyrings", ".codex/auth.json",
			".claude/.credentials.json", ".claude/projects", ".codex/sessions", ".codex/archived_sessions"} {
			path := filepath.Join(s.home, name)
			a.secret = append(a.secret, path)
			if resolved, err := filepath.EvalSymlinks(path); err == nil {
				a.secret = append(a.secret, resolved)
			}
		}
	}
	return a
}

func (a *deliveryArtifacts) privatePath(path string) bool {
	for _, dir := range a.data {
		if pathWithin(dir, path) && !pathWithin(filepath.Join(dir, "uploads"), path) {
			return true
		}
	}
	if slices.ContainsFunc(a.secret, func(root string) bool { return pathWithin(root, path) }) {
		return true
	}
	return credentialPath(path)
}

// credentialPath tells from the names alone.
func credentialPath(path string) bool {
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		switch part {
		case ".git", ".ssh", ".aws", ".kube", ".gnupg", ".credentials", ".secrets", ".docker",
			".netrc", "_netrc", ".git-credentials", ".npmrc", ".pypirc":
			return true
		}
		if part == ".env" || strings.HasPrefix(part, ".env.") {
			return true
		}
	}
	return false
}

func (a *deliveryArtifacts) addReference(cwd, path string, markdown bool) {
	path = strings.Trim(strings.TrimSpace(path), "<>")
	if strings.HasPrefix(path, "file://") {
		u, err := url.Parse(path)
		if err != nil || (u.Host != "" && u.Host != "localhost") || u.User != nil {
			return
		}
		path = u.Path
	} else {
		if strings.Contains(path, "://") {
			return
		}
		path = deliveryFileLocation.ReplaceAllString(path, "")
		if markdown {
			if decoded, err := url.PathUnescape(path); err == nil {
				path = decoded
			}
		}
	}
	a.add(cwd, path)
}

func (a *deliveryArtifacts) add(cwd, path string) {
	a.addFile(cwd, path, time.Time{})
}

func (a *deliveryArtifacts) addFile(cwd, path string, writtenAfter time.Time) {
	if path == "" || strings.ContainsAny(path, "\x00\r\n") || strings.HasPrefix(path, "#") {
		return
	}
	if strings.HasPrefix(path, "~/") {
		path = a.server.expand(path)
	}
	relative := !filepath.IsAbs(path)
	if relative {
		path = cwd + string(filepath.Separator) + path
		if !pathWithin(cwd, path) {
			return
		}
	}
	if a.privatePath(filepath.Clean(path)) {
		return
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || a.privatePath(path) {
		return
	}
	checkout, err := filepath.EvalSymlinks(cwd)
	insideCheckout := err == nil && filepath.IsAbs(checkout) && checkout != filepath.Dir(checkout) && pathWithin(checkout, path)
	if !insideCheckout && (relative || !slices.ContainsFunc(a.roots, func(root string) bool { return pathWithin(root, path) })) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(writtenAfter) {
		return
	}
	if a.seen[path] {
		for i := range a.items {
			if a.items[i].Path == path && a.at.After(a.items[i].observed) {
				a.items[i].observed = a.at
				break
			}
		}
		return
	}
	name := filepath.Base(path)
	kind := "file"
	switch {
	case isHTMLPath(path):
		kind = "html"
	case isImagePath(path):
		kind = "image"
	case strings.EqualFold(filepath.Ext(path), ".md"):
		kind = "document"
	}
	a.seen[path] = true
	a.items = append(a.items, deliveryArtifact{Path: path, Name: name, Kind: kind, observed: a.at})
	if len(a.items) > maxDeliveryArtifacts {
		delete(a.seen, a.items[0].Path)
		a.items = a.items[1:]
	}
}

func (a *deliveryArtifacts) references(cwd, text string) {
	links := deliveryFileLink.FindAllStringSubmatchIndex(text, maxDeliveryArtifacts)
	for _, match := range links {
		raw := text[match[2]:match[3]]
		if !a.addLarkReference(raw) {
			a.addReference(cwd, raw, true)
		}
	}
	for _, location := range deliveryLarkLink.FindAllStringIndex(text, maxDeliveryArtifacts) {
		inMarkdown := slices.ContainsFunc(links, func(match []int) bool {
			return location[0] >= match[2] && location[1] <= match[3]
		})
		if !inMarkdown {
			raw := strings.TrimRight(text[location[0]:location[1]], ".,;:!?，。；：！？、）】》」』”’")
			a.addLarkReference(raw)
		}
	}
	for _, match := range deliveryInlinePath.FindAllStringSubmatch(text, maxDeliveryArtifacts) {
		a.addReference(cwd, match[1], false)
	}
}

func (a *deliveryArtifacts) completed(call deliveryArtifactCall, output string) {
	for _, path := range call.paths {
		a.addFile(call.cwd, path, call.started)
	}
	switch call.tool {
	case "apply_patch":
		var wrapped struct {
			Output string `json:"output"`
			Meta   struct {
				ExitCode int `json:"exit_code"`
			} `json:"metadata"`
		}
		if json.Unmarshal([]byte(output), &wrapped) == nil {
			if wrapped.Meta.ExitCode != 0 {
				return
			}
			output = wrapped.Output
		}
		_, changed, ok := strings.Cut(output, "Success. Updated the following files:")
		if !ok {
			return
		}
		for _, line := range strings.Split(changed, "\n") {
			line = strings.TrimSpace(line)
			if len(line) > 2 && (line[:2] == "A " || line[:2] == "M ") {
				a.add(call.cwd, line[2:])
			}
		}
	case "screenshot", "upload":
		a.references(call.cwd, output)
		var file struct {
			Path     string `json:"path"`
			FilePath string `json:"file_path"`
		}
		if json.Unmarshal([]byte(output), &file) == nil {
			a.add(call.cwd, file.Path)
			a.add(call.cwd, file.FilePath)
		}
	}
}

// A simple literal redirect is an explicit write target. The node checks
// its modification time after the shell reports success.
func deliveryShellArtifact(cwd, command string, started time.Time) deliveryArtifactCall {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(command), "\n")
	words, err := shellSplit(firstLine)
	if err != nil || len(words) < 3 || started.IsZero() {
		return deliveryArtifactCall{}
	}
	switch words[0].text {
	case "cat", "echo", "printf":
	default:
		return deliveryArtifactCall{}
	}
	if slices.ContainsFunc(words, func(word shWord) bool { return word.op }) {
		return deliveryArtifactCall{}
	}
	var paths []string
	for i, word := range words[:len(words)-1] {
		if word.text == ">" || word.text == ">>" {
			path := words[i+1].text
			if path != "" && !strings.ContainsAny(path, "$`<>*?[") {
				paths = append(paths, path)
			}
		}
	}
	if len(paths) == 0 {
		return deliveryArtifactCall{}
	}
	return deliveryArtifactCall{cwd: cwd, tool: "shell", paths: paths, started: started.Truncate(time.Second)}
}

func (a *deliveryArtifacts) read(row []byte, format, cwd string) {
	var entry struct {
		Type    string    `json:"type"`
		At      time.Time `json:"timestamp"`
		Cwd     string    `json:"cwd"`
		Private bool      `json:"isSidechain"`
		Compact bool      `json:"isCompactSummary"`
		Meta    struct {
			Compaction bool `json:"compaction_output"`
		} `json:"metadata"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type     string `json:"type"`
			Path     string `json:"path"`
			FilePath string `json:"filePath"`
		} `json:"attachment"`
		Payload struct {
			Type, Role, Name, Phase string
			ID                      string          `json:"call_id"`
			Content                 json.RawMessage `json:"content"`
			Arguments               string          `json:"arguments"`
			Output                  json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(row, &entry) != nil || entry.Private || entry.Compact || entry.Meta.Compaction {
		return
	}
	a.at = entry.At
	if filepath.IsAbs(entry.Cwd) {
		cwd = entry.Cwd
	}
	if format == "codex" {
		if entry.Type != "response_item" {
			return
		}
		p := entry.Payload
		switch p.Type {
		case "message":
			if p.Role == "assistant" && p.Phase != codexCommentary {
				a.references(cwd, textOf(p.Content))
			}
		case "custom_tool_call", "function_call":
			tool := p.Name
			for _, name := range []string{"screenshot", "upload"} {
				if strings.HasSuffix(tool, "__"+name) || strings.HasSuffix(tool, "_"+name) {
					tool = name
				}
			}
			if p.ID != "" && tool == "exec_command" {
				var input deliveryShellArgs
				if json.Unmarshal([]byte(p.Arguments), &input) == nil {
					if filepath.IsAbs(input.Workdir) {
						cwd = input.Workdir
					}
					if call := deliveryShellArtifact(cwd, input.Cmd, entry.At); len(call.paths) != 0 {
						a.calls[p.ID] = call
					}
				}
			}
			if p.ID != "" && (tool == "apply_patch" || tool == "screenshot" || tool == "upload") {
				var input deliveryShellArgs
				if json.Unmarshal([]byte(p.Arguments), &input) == nil && filepath.IsAbs(input.Workdir) {
					cwd = input.Workdir
				}
				a.calls[p.ID] = deliveryArtifactCall{cwd: cwd, tool: tool}
			}
		case "custom_tool_call_output", "function_call_output":
			call, ok := a.calls[p.ID]
			delete(a.calls, p.ID)
			output := textOf(p.Output)
			if ok && (call.tool != "shell" || deliveryExitSuccess.MatchString(output)) {
				a.completed(call, output)
			}
		}
		return
	}
	if entry.Type == "attachment" {
		switch entry.Attachment.Type {
		case "file", "image", "screenshot":
			a.add(cwd, entry.Attachment.Path)
			a.add(cwd, entry.Attachment.FilePath)
		}
		return
	}
	if entry.Type != "assistant" && entry.Type != "user" {
		return
	}
	var blocks []struct {
		Type, ID, Name, Text string
		CallID               string          `json:"tool_use_id"`
		Error                bool            `json:"is_error"`
		Content              json.RawMessage `json:"content"`
		Input                struct {
			Path         string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
			Command      string `json:"command"`
		} `json:"input"`
	}
	if json.Unmarshal(entry.Message.Content, &blocks) != nil {
		if entry.Type == "assistant" {
			a.references(cwd, textOf(entry.Message.Content))
		}
		return
	}
	for _, block := range blocks {
		switch {
		case entry.Type == "assistant" && block.Type == "text":
			a.references(cwd, block.Text)
		case entry.Type == "assistant" && block.Type == "tool_use":
			switch block.Name {
			case "Bash":
				if call := deliveryShellArtifact(cwd, block.Input.Command, entry.At); block.ID != "" && len(call.paths) != 0 {
					a.calls[block.ID] = call
				}
			case "Write", "Edit", "MultiEdit", "NotebookEdit":
				if block.ID != "" {
					path := block.Input.Path
					if block.Name == "NotebookEdit" {
						path = block.Input.NotebookPath
					}
					a.calls[block.ID] = deliveryArtifactCall{cwd: cwd, paths: []string{path}}
				}
			}
		case entry.Type == "user" && block.Type == "tool_result":
			call, ok := a.calls[block.CallID]
			delete(a.calls, block.CallID)
			if ok && !block.Error {
				a.completed(call, textOf(block.Content))
			}
		}
	}
}
