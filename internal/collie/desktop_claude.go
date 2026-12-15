package collie

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// claudeDesktopDirs are the desktop apps' data directories (the build on a
// third-party provider keeps its own). Only macOS's layout is known.
func (s *Server) claudeDesktopDirs() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	base := filepath.Join(s.home, "Library", "Application Support")
	return []string{filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")}
}

type claudeDesktopJSON struct {
	SessionID       string `json:"sessionId"`
	CliSessionID    string `json:"cliSessionId"`
	Cwd             string `json:"cwd"`
	Title           string `json:"title"`
	Archived        bool   `json:"isArchived"`
	ScheduledTaskID string `json:"scheduledTaskId"`
	Created         int64  `json:"createdAt"`
	Activity        int64  `json:"lastActivityAt"`
}

// Index files are read again only when they change.
var claudeDesktopFiles = struct {
	sync.Mutex
	m map[string]struct {
		mod time.Time
		v   claudeDesktopJSON
	}
}{m: map[string]struct {
	mod time.Time
	v   claudeDesktopJSON
}{}}

func (s *Server) claudeDesktopRows(dirs []string) []desktopRow {
	var rows []desktopRow
	claudeDesktopFiles.Lock()
	defer claudeDesktopFiles.Unlock()
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "claude-code-sessions", "*", "*", "local_*.json"))
		for _, f := range files {
			fi, err := os.Stat(f)
			if err != nil {
				continue
			}
			c, ok := claudeDesktopFiles.m[f]
			if !ok || !c.mod.Equal(fi.ModTime()) {
				c.mod = fi.ModTime()
				c.v = claudeDesktopJSON{}
				if b, err := os.ReadFile(f); err == nil {
					json.Unmarshal(b, &c.v)
				}
				claudeDesktopFiles.m[f] = c
			}
			v := c.v
			last := time.UnixMilli(v.Activity)
			if v.Activity == 0 {
				last = fi.ModTime()
			}
			if v.CliSessionID == "" || v.Archived {
				continue
			}
			local := strings.TrimPrefix(v.SessionID, "local_")
			if local == "" {
				local = v.CliSessionID
			}
			d := desktopRow{id: "cd-" + local, kind: "claude", app: appClaude, surface: surfaceDesktop, session: v.CliSessionID, title: v.Title, cwd: v.Cwd, created: time.UnixMilli(v.Created), updated: last, scheduled: v.ScheduledTaskID != ""}
			rows = append(rows, d)
		}
	}
	rows = newestRows(rows)
	for i := range rows {
		d := &rows[i]
		d.path, d.format = s.findTranscript(d.kind, "id", d.session, "", "")
	}
	return rows
}

func newestRows(rows []desktopRow) []desktopRow {
	sort.Slice(rows, func(i, j int) bool { return rows[i].updated.After(rows[j].updated) })
	if len(rows) > desktopMax {
		rows = rows[:desktopMax]
	}
	return rows
}

type claudeCLIMeta struct {
	mod            time.Time
	size           int64
	cwd            string
	title          string
	created        time.Time
	collie         bool
	nonInteractive bool
}

var claudeCLIFiles = struct {
	sync.Mutex
	m map[string]claudeCLIMeta
}{m: map[string]claudeCLIMeta{}}

// claudeCLIRows lists recent Claude Code CLI sessions outside herdr, skipping
// those already listed by Claude Desktop and Collie's own workers.
func (s *Server) claudeCLIRows(desktop []desktopRow) []desktopRow {
	seen := map[string]bool{}
	for _, d := range desktop {
		seen[d.session] = true
	}
	type rootAlias struct{ dir, alias string }
	roots := []rootAlias{{dir: filepath.Clean(claudeRoot(s.home))}}
	seenDir := map[string]bool{roots[0].dir: true}
	if snap, ok := s.aliases.get(""); ok {
		for _, a := range snap.rep.Aliases {
			if a.Kind != "claude" {
				continue
			}
			if raw := a.rawEnv["CLAUDE_CONFIG_DIR"]; raw != "" && !shellOnly(raw) {
				dir := filepath.Clean(expandTilde(raw, s.home))
				if !seenDir[dir] {
					seenDir[dir] = true
					roots = append(roots, rootAlias{dir: dir, alias: a.Name})
				}
			}
		}
	}
	type cand struct {
		path, session, alias string
		mod                  time.Time
		size                 int64
	}
	var cands []cand
	for _, r := range roots {
		files, _ := filepath.Glob(filepath.Join(r.dir, "projects", "*", "*.jsonl"))
		for _, f := range files {
			id := strings.TrimSuffix(filepath.Base(f), ".jsonl")
			if !conversationRe.MatchString(id) || seen[id] {
				continue
			}
			fi, err := os.Stat(f)
			if err != nil || fi.IsDir() || fi.Size() == 0 {
				continue
			}
			cands = append(cands, cand{path: f, session: id, alias: r.alias, mod: fi.ModTime(), size: fi.Size()})
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })
	var rows []desktopRow
	for _, c := range cands {
		if len(rows) == desktopMax {
			break
		}
		if seen[c.session] {
			continue
		}
		meta := readClaudeCLIMeta(c.path, c.mod, c.size)
		if meta.collie || meta.nonInteractive || meta.cwd == "" || meta.title == "" {
			continue
		}
		seen[c.session] = true
		created := meta.created
		if created.IsZero() {
			created = c.mod
		}
		rows = append(rows, desktopRow{
			id: "cc-" + c.session, kind: "claude", app: "claude", surface: surfaceCLI, alias: c.alias,
			session: c.session, title: meta.title, cwd: meta.cwd, path: c.path, format: "claude",
			created: created, updated: c.mod,
		})
	}
	return rows
}

func readClaudeCLIMeta(path string, mod time.Time, size int64) claudeCLIMeta {
	claudeCLIFiles.Lock()
	if m, ok := claudeCLIFiles.m[path]; ok && m.mod.Equal(mod) && m.size == size {
		claudeCLIFiles.Unlock()
		return m
	}
	claudeCLIFiles.Unlock()
	m := claudeCLIMeta{mod: mod, size: size}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	tr := newTranscript(path, "claude")
	r := bufio.NewReaderSize(f, 1<<20)
	read := 0
	for read < titleScanBytes && !m.collie && !m.nonInteractive && (m.cwd == "" || m.title == "") {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		read += len(line)
		if m.cwd == "" || m.created.IsZero() {
			var h struct {
				Cwd       string `json:"cwd"`
				Timestamp string `json:"timestamp"`
			}
			if json.Unmarshal(line, &h) == nil {
				if m.cwd == "" && h.Cwd != "" {
					m.cwd = h.Cwd
				}
				if m.created.IsZero() && h.Timestamp != "" {
					if t, err := time.Parse(time.RFC3339Nano, h.Timestamp); err == nil {
						m.created = t
					}
				}
			}
		}
		if m.title == "" && !m.collie && !m.nonInteractive {
			tr.line(line)
			for _, msg := range tr.msgs {
				if msg.Kind == "user" && strings.TrimSpace(msg.Text) != "" {
					var ep struct {
						Entrypoint string `json:"entrypoint"`
					}
					if json.Unmarshal(line, &ep) == nil && isNonInteractiveClaudeEntrypoint(ep.Entrypoint) {
						m.nonInteractive = true
					} else if collieSession(msg.Text) {
						m.collie = true
					} else {
						m.title = messageTitle(msg.Text)
					}
					break
				}
			}
			tr.msgs = tr.msgs[:0]
		}
		if err != nil {
			break
		}
	}
	claudeCLIFiles.Lock()
	if len(claudeCLIFiles.m) > 2000 {
		claudeCLIFiles.m = map[string]claudeCLIMeta{}
	}
	claudeCLIFiles.m[path] = m
	claudeCLIFiles.Unlock()
	return m
}
