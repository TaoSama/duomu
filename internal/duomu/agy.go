package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const agyTranscriptRelPath = ".system_generated/logs/transcript.jsonl"

type agyBinding struct {
	pid       int
	started   time.Time
	checked   time.Time
	path      string   // claim retained while a competing transcript makes the result ambiguous
	sessionID string   // ID exposed by the latest lookup
	previous  []string // exclude older transcripts after a restart in the same second
}

func (b agyBinding) session() (string, string) {
	if b.sessionID == "" {
		return "", ""
	}
	return b.path, b.sessionID
}

type agyBindings struct {
	sync.Mutex
	byPane map[string]agyBinding
}

func (b *agyBindings) prune(alive map[string]bool) {
	b.Lock()
	defer b.Unlock()
	for pane := range b.byPane {
		if !alive[pane] {
			delete(b.byPane, pane)
		}
	}
}

var agyIndex struct {
	sync.Mutex
	root string
	at   time.Time
	ws   map[string][]string // conversation id → workspace paths
}

func agyWorkspaces(root string) map[string][]string {
	agyIndex.Lock()
	defer agyIndex.Unlock()
	if agyIndex.root == root && time.Since(agyIndex.at) < 3*time.Second && agyIndex.ws != nil {
		return agyIndex.ws
	}
	agyIndex.root, agyIndex.at = root, time.Now()
	m := map[string][]string{}
	path := filepath.Join(root, "conversation_summaries.db")
	if !isFile(path) {
		agyIndex.ws = m
		return m
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		agyIndex.ws = m
		return m
	}
	defer db.Close()
	rows, err := db.Query(`SELECT conversation_id, workspace_uris FROM conversation_summaries WHERE last_modified_time > ?`,
		time.Now().Add(-48*time.Hour).UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		agyIndex.ws = m
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if rows.Scan(&id, &raw) != nil {
			continue
		}
		var uris []string
		json.Unmarshal([]byte(raw), &uris)
		for _, u := range uris {
			m[id] = append(m[id], decodeWorkspaceURI(u))
		}
	}
	agyIndex.ws = m
	return m
}

// agyPaneSession prefers the reported or resumed conversation. Without an ID,
// a pane may bind to one conversation born in its current process generation.
func (s *Server) agyPaneSession(ctx context.Context, pane, cwd, sessKind, value string) (path, id string) {
	if value != "" {
		path, _ = s.findTranscript("agy", sessKind, value, "", "")
		if sessKind == "path" {
			if path != "" && filepath.Base(path) == "transcript.jsonl" &&
				filepath.Base(filepath.Dir(path)) == "logs" &&
				filepath.Base(filepath.Dir(filepath.Dir(path))) == ".system_generated" {
				return path, agyLogID(path)
			}
			return path, ""
		}
		if agyValidLogID(value) {
			return path, value
		}
		return "", ""
	}
	if pane == "" || s.herdr == nil {
		return "", ""
	}
	checked := time.Now()
	pid, args, probeErr := s.agyForeground(ctx, pane)
	var since time.Time
	if pid != 0 {
		since = agyProcessStart(ctx, pid)
	}
	id = explicitExternalSession("agy", args)
	var root string
	var index map[string][]string
	if !since.IsZero() && id == "" && cwd != "" {
		root = s.agyCLIHome()
		index = agyWorkspaces(root)
	}

	s.agy.Lock()
	defer s.agy.Unlock()
	b := s.agy.byPane[pane]
	if probeErr != nil || pid != 0 && since.IsZero() || b.checked.After(checked) {
		return b.session() // no newer, confirmed observation
	}
	if s.agy.byPane == nil {
		s.agy.byPane = map[string]agyBinding{}
	}
	if !since.IsZero() && (b.pid != pid || !b.started.Equal(since)) {
		if !b.started.Equal(since) {
			b.previous = nil
		}
		if b.path != "" {
			b.previous = append(b.previous, b.path)
		}
		b.pid, b.started, b.path = pid, since, ""
	}
	b.checked = checked
	b.sessionID = id
	if id != "" {
		b.path = s.agyLog(id)
	} else {
		path = s.guessAgy(root, pane, cwd, since, index, b.previous)
		if b.path == "" {
			b.path = path
		}
		// Keep the claim for this generation even if a second candidate
		// makes it temporarily ambiguous.
		if path != "" && path == b.path {
			b.sessionID = agyLogID(path)
		}
	}
	s.agy.byPane[pane] = b
	return b.session()
}

func agyProcessStart(ctx context.Context, pid int) time.Time {
	const startFormat = "Mon Jan _2 15:04:05 2006"
	cmd := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}
	}
	started, err := time.Parse(startFormat, strings.TrimSpace(string(out)))
	if err != nil {
		return time.Time{}
	}
	return started
}

func (s *Server) agyForeground(ctx context.Context, pane string) (pid int, args []string, err error) {
	procs, err := s.paneForeground(ctx, pane, "agy")
	if err != nil || len(procs) != 1 {
		return 0, nil, err
	}
	p := procs[0]
	return p.pid, foregroundArgs(p.args), nil
}

func foregroundArgs(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	return argv[progIndex(argv)+1:]
}

func (s *Server) paneForeground(ctx context.Context, pane, kind string) ([]proc, error) {
	var info struct {
		ProcessInfo struct {
			Foreground []struct {
				PID  int      `json:"pid"`
				Name string   `json:"name"`
				Argv []string `json:"argv"`
			} `json:"foreground_processes"`
		} `json:"process_info"`
	}
	if err := s.herdr.Call(ctx, "pane.process_info", map[string]any{"pane_id": pane}, &info); err != nil {
		return nil, err
	}
	var matches []proc
	for _, p := range info.ProcessInfo.Foreground {
		matchesName := externalKinds[strings.TrimSuffix(strings.ToLower(p.Name), ".exe")] == kind
		matchesArgs := len(p.Argv) > 0 && externalKinds[strings.TrimSuffix(progName(p.Argv), ".exe")] == kind
		if p.PID > 0 && (matchesName || matchesArgs) {
			match := proc{pid: p.PID, name: kind, args: p.Argv}
			if len(match.args) == 0 || !codexDaemonProcess(&match) {
				matches = append(matches, match)
			}
		}
	}
	return matches, nil
}

// guessAgy runs with s.agy held. Multiple candidates leave the pane unbound.
func (s *Server) guessAgy(root, pane, cwd string, since time.Time, index map[string][]string, previous []string) string {
	claimed := map[string]bool{}
	for _, p := range previous {
		claimed[p] = true
	}
	for owner, binding := range s.agy.byPane {
		if owner != pane {
			claimed[binding.path] = true
		}
	}
	return uniqueAgyTranscript(root, cwd, since, index, claimed)
}

func agyWorkspaceMatches(workspaces []string, cwd, resolvedCwd string) bool {
	for _, ws := range workspaces {
		if strings.TrimSpace(ws) == "" {
			continue
		}
		clean := strings.TrimSuffix(filepath.Clean(ws), "/")
		if clean == cwd {
			return true
		}
		if resolvedCwd != "" && strings.TrimSuffix(resolvedPath(clean), "/") == resolvedCwd {
			return true
		}
	}
	return false
}

// uniqueAgyTranscript is shared by pane and external session discovery.
// The conversation must belong to this workspace and be new for the process.
func uniqueAgyTranscript(root, cwd string, since time.Time, index map[string][]string, claimed map[string]bool) string {
	if cwd == "" || since.IsZero() {
		return ""
	}
	cwd = strings.TrimSuffix(filepath.Clean(cwd), "/")
	resolvedCwd := strings.TrimSuffix(resolvedPath(cwd), "/")
	var candidate string
	for id, workspaces := range index {
		if !agyWorkspaceMatches(workspaces, cwd, resolvedCwd) || !agyValidLogID(id) {
			continue
		}
		dir := filepath.Join(root, "brain", id)
		f := filepath.Join(dir, agyTranscriptRelPath)
		if claimed[f] || !isFile(f) {
			continue
		}
		di, err := os.Stat(dir)
		if err != nil {
			continue
		}
		born := di.ModTime()
		if bt := birthTime(di); !bt.IsZero() {
			born = bt
		}
		if born.Before(since) {
			continue
		}
		if candidate != "" {
			return ""
		}
		candidate = f
	}
	return candidate
}

func agyLogID(path string) string {
	return filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
}

func agyValidLogID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\*?[`)
}

func (s *Server) agyLog(id string) string {
	if !agyValidLogID(id) {
		return ""
	}
	for _, root := range []string{s.agyCLIHome(), filepath.Join(s.home, ".gemini", "antigravity")} {
		if p := filepath.Join(root, "brain", id, agyTranscriptRelPath); isFile(p) {
			return p
		}
	}
	return ""
}

// agyCLIHome is where the agy CLI keeps its conversations. The desktop app
// keeps its own in ~/.gemini/antigravity (desktop.go); the CLI, in a
// terminal or a herdr pane, uses antigravity-cli (older ones used the app's).
func (s *Server) agyCLIHome() string { return agyRoot(s.home) }
