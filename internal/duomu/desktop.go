package duomu

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The desktop apps (Claude, Codex, Antigravity) keep their own lists of
// conversations. Collie reads those lists, so a conversation shows whether or
// not it runs right now, the way the app's own sidebar shows it: the running
// ones, and the rest of the last week. Each app is read its own way, read-only:
//
//   - Claude: the desktop app's session index, one JSON per session under
//     ~/Library/Application Support/Claude/claude-code-sessions (title,
//     directory, archived, which transcript it runs).
//   - Codex: the App's thread table in <CODEX_HOME>/state_<n>.sqlite (source
//     "vscode" is the App); a message goes through the App's local message bus,
//     so it runs in the App window that owns the thread.
//   - Antigravity: its conversation index, ~/.gemini/antigravity/conversation_summaries.db.
//
// What an app has archived is left out (archived.go).

// No age window: the apps list their old conversations too, so each app's
// newest ones are kept, however old.
const (
	desktopMax = 20 // per app
	// The Codex App lists every thread it has, so take more of them; the
	// threads its automations write to show on top of those.
	codexMax = 100
)

const (
	appClaude = "Claude 桌面版"
	appCodex  = "Codex 桌面版"
	appAgy    = "Antigravity 桌面版"
	appAgyCLI = "antigravity" // a CLI conversation the app lists too: named as herdr's CLI rows are
)

const (
	surfaceCLI     = "cli"
	surfaceDesktop = "desktop"
)

// desktopRow is one conversation as an app's index lists it.
type desktopRow struct {
	id, kind, app       string
	surface             string // External.Surface
	alias               string // External.Alias, when known from its config dir
	session, title, cwd string
	projectDir          string
	path, format        string
	created, updated    time.Time
	running             bool // the app says a turn is running (Codex, Antigravity)
	waiting             bool // stopped, with something still to come (an Antigravity timer)
	scheduled           bool // has an active scheduled task / automation
	pinned              bool // pinned in the app's own sidebar
}

type desktopCacheEntry struct {
	at   time.Time
	rows []desktopRow
	app  bool
}

var desktopCache struct {
	sync.Mutex
	// Legacy/direct test-seeding fields (never written by desktopRows itself so
	// earlier tests never pollute a later test that seeds desktopCache.rows).
	at     time.Time
	rows   []desktopRow
	app    bool // the Codex App is up
	byHome map[string]desktopCacheEntry
}

// desktopRows reads the apps' indexes, at most every 5 seconds.
func (s *Server) desktopRows() ([]desktopRow, bool) {
	desktopCache.Lock()
	defer desktopCache.Unlock()
	if time.Since(desktopCache.at) < 5*time.Second && desktopCache.rows != nil {
		return desktopCache.rows, desktopCache.app
	}
	if ent, ok := desktopCache.byHome[s.home]; ok && time.Since(ent.at) < 5*time.Second && ent.rows != nil {
		return ent.rows, ent.app
	}
	var rows []desktopRow
	claudeDesk := s.claudeDesktopRows(s.claudeDesktopDirs())
	rows = append(rows, claudeDesk...)
	rows = append(rows, s.claudeCLIRows(claudeDesk)...)
	rows = append(rows, s.codexAppRows()...)
	rows = append(rows, s.agyDesktopRows()...)
	appUp := s.codexAppUp()
	if desktopCache.byHome == nil {
		desktopCache.byHome = map[string]desktopCacheEntry{}
	}
	desktopCache.byHome[s.home] = desktopCacheEntry{at: time.Now(), rows: rows, app: appUp}
	return rows, appUp
}

func forgetDesktopRows() {
	desktopCache.Lock()
	desktopCache.at = time.Time{}
	desktopCache.rows = nil
	clear(desktopCache.byHome)
	desktopCache.Unlock()
}

// claudeRegStarted reads a stable session start timestamp from the Claude
// registration file when available. Never falls back to scan time.
func claudeRegStarted(r *claudeReg) time.Time {
	if r == nil || r.dir == "" || r.PID <= 0 {
		return time.Time{}
	}
	b, err := os.ReadFile(filepath.Join(r.dir, fmt.Sprintf("%d.json", r.PID)))
	if err != nil || len(b) > 1<<20 {
		return time.Time{}
	}
	var meta struct {
		StartedAt int64 `json:"startedAt"`
	}
	if json.Unmarshal(b, &meta) != nil || meta.StartedAt <= 0 {
		return time.Time{}
	}
	if meta.StartedAt >= 1e12 {
		return time.UnixMilli(meta.StartedAt)
	}
	return time.Unix(meta.StartedAt, 0)
}

func desktopTurnStatus(running, waiting bool) string {
	if running {
		return "working"
	}
	if waiting {
		return "waiting"
	}
	return ""
}

// desktopSessions turns the apps' rows into sessions, joined with what runs
// now: Claude desktop processes (regs) and terminal agents already listed.
func (s *Server) desktopSessions(regs map[int]*claudeReg, listed map[string]*External, _ time.Time) []*External {
	rows, appUp := s.desktopRows()
	bySession := map[string]*claudeReg{}
	for _, r := range regs {
		bySession[r.SessionID] = r
	}
	var out []*External
	for _, d := range rows {
		if current, ok := listed[d.session]; ok {
			// The process and desktop index describe the same CLI session. Keep
			// the index's turn state instead of losing it during de-duplication.
			if current != nil {
				if current.Live && d.kind == "codex" && !d.running && d.path != "" {
					d.running = codexLiveTurnRunning(d.path)
				}
				if status := desktopTurnStatus(d.running, d.waiting); status != "" {
					current.Status = status
				} else if current.Status == "" {
					current.Status = "idle"
				}
			}
			continue
		}
		e := &External{ID: d.id, Kind: d.kind, Cwd: d.cwd, ProjectDir: d.projectDir, App: d.app, Surface: d.surface, Alias: d.alias, Started: d.created, Session: d.session, Title: d.title, Updated: d.updated, Scheduled: d.scheduled, Pinned: d.pinned, path: d.path, format: d.format, desktop: true}
		if e.path != "" {
			e.SourceUpdated = transcriptSourceModTime(e.path, e.format)
			if fi, err := os.Stat(e.path); err == nil && fi.ModTime().After(e.Updated) {
				e.Updated = fi.ModTime()
			}
		}
		switch d.kind {
		case "claude":
			if r := bySession[d.session]; r != nil {
				e.reg, e.PID, e.Live = r, r.PID, true
				s.reachable(e)
			} else if d.surface == surfaceCLI {
				e.CanTakeOver = e.path != "" && e.Cwd != ""
				if e.CanTakeOver {
					e.CanSend, e.SendVia = true, "headless"
				} else {
					e.ReadOnly = "找不到这个会话的目录或记录，没法继续"
				}
			} else {
				e.ReadOnly = "这个会话现在没在运行：在 Claude 桌面版里打开它，就能从这里发消息"
				e.CanTakeOver = e.path != "" && e.Cwd != ""
			}
		case "codex":
			e.Live = d.running
			if status := desktopTurnStatus(d.running, d.waiting); status != "" {
				e.Status = status
			}
			switch {
			case s.codexDaemonHas(d.session):
				// Loaded in Codex's shared background service (the App or a
				// CLI client connected to it).
				e.CanSend = true
				if d.surface == surfaceCLI {
					e.SendVia = "queue-cli"
				}
			case d.surface == surfaceCLI:
				if d.running {
					e.ReadOnly = "这个会话正在别处运行，未接入 Codex 共享后台，无法排队发消息"
				} else {
					e.CanTakeOver = e.Session != "" && e.Cwd != ""
					if s.codexDaemonSock() != "" && e.Session != "" {
						e.CanSend, e.SendVia = true, "queue-cli"
					} else {
						e.ReadOnly = "这台电脑上没有运行 Codex 共享后台，只能看"
					}
				}
			case appUp:
				e.CanSend, e.SendVia = true, "app"
			case isCodexApp(d.app) && s.codexDaemonSock() != "":
				// Queue through the shared daemon: the App's own app-server
				// picks it up directly if it holds the thread, otherwise we
				// wake the App (or fall back to the daemon).
				e.CanSend, e.SendVia = true, "queue"
				// The CLI shares ~/.codex with the App: `codex resume` picks
				// the thread up in a herdr pane too.
				e.CanTakeOver = !d.running && e.Session != "" && e.Cwd != ""
			case isCodexApp(d.app):
				e.ReadOnly = "这台电脑上没有 Codex 后台：在 Codex 里接着说，或在 herdr 里接管"
				e.CanTakeOver = !d.running && e.Session != "" && e.Cwd != ""
			default:
				e.ReadOnly = "这个对话现在没有在 Codex 里打开：在 Codex App 里点开它，就能从这里发消息"
			}
		case "agy":
			locked := d.surface == surfaceCLI && s.agyPresenceLocked(d.session)
			e.Live = d.running || d.waiting || locked
			if status := desktopTurnStatus(d.running, d.waiting); status != "" {
				e.Status = status
			}
			// `agy --conversation` resumes the CLI's own conversations, which
			// the App lists too; the App's it can't find. Not while a turn
			// runs or a live CLI holds the presence lock.
			e.CanTakeOver = d.surface == surfaceCLI && e.Session != "" && e.Cwd != "" && !e.Live
			// The App's language server only loads conversations from its own
			// store (~/.gemini/antigravity), not the CLI's (~/.gemini/antigravity-cli).
			switch {
			case d.surface == surfaceCLI:
				if d.running || d.waiting {
					e.ReadOnly = "这个会话正在别处运行，Antigravity CLI 不支持排队发消息"
				} else if locked {
					e.ReadOnly = "这个会话正在 Antigravity 终端里打开，不支持从外面直接发消息"
				} else if e.CanTakeOver {
					e.CanSend, e.SendVia = true, "headless"
				} else {
					e.ReadOnly = "这个会话现在没在运行"
				}
			case agyDesktopServer() != nil:
				e.CanSend, e.SendVia = true, "app"
			default:
				e.ReadOnly = "Antigravity 没有打开：打开它之后就能从这里发消息"
			}
		}
		if e.Status == "" {
			e.Status = "idle"
		}
		out = append(out, e)
	}
	// Desktop processes the index does not know yet (just created) still show.
	for pid, r := range regs {
		if _, found := listed[r.SessionID]; !strings.HasPrefix(r.Entrypoint, "claude-desktop") || found || rowsHave(rows, r.SessionID) {
			continue
		}
		e := &External{ID: fmt.Sprintf("claude-%d", pid), Kind: "claude", PID: pid, Cwd: r.Cwd, App: appClaude, Surface: surfaceDesktop, Session: r.SessionID, reg: r, Live: true, desktop: true, Started: claudeRegStarted(r)}
		if path, format := s.findTranscript("claude", "id", r.SessionID, "", ""); path != "" {
			e.path, e.format = path, format
			e.SourceUpdated = transcriptSourceModTime(path, format)
			if fi, err := os.Stat(path); err == nil {
				e.Updated = fi.ModTime()
			}
			e.Title = firstUserLine(path, format)
		}
		s.reachable(e)
		if e.Status == "" {
			e.Status = "idle"
		}
		out = append(out, e)
	}
	return out
}

func rowsHave(rows []desktopRow, session string) bool {
	for _, d := range rows {
		if d.session == session {
			return true
		}
	}
	return false
}

// firstUserLine is a conversation's first message, as a title. It reads from
// the top only until that message (a session's log can be tens of MB, and the
// session list asks for every running one every few seconds), and remembers it.
var firstUserCache = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

const titleScanBytes = 8 << 20

func firstUserLine(path, format string) string {
	if compressedCodex(path, format) {
		return codexSummary(path).title
	}
	firstUserCache.Lock()
	t, ok := firstUserCache.m[path]
	firstUserCache.Unlock()
	if ok {
		return t
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	tr := newTranscript(path, format)
	r := bufio.NewReaderSize(f, 1<<20)
	for read := 0; read < titleScanBytes && t == ""; {
		line, err := r.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			break
		}
		read += len(line)
		tr.line(line)
		for _, m := range tr.msgs {
			if m.Kind == "user" && strings.TrimSpace(m.Text) != "" {
				t = messageTitle(m.Text)
				break
			}
		}
		tr.msgs = tr.msgs[:0]
	}
	if t != "" {
		firstUserCache.Lock()
		if len(firstUserCache.m) > 2000 {
			firstUserCache.m = map[string]string{}
		}
		firstUserCache.m[path] = t
		firstUserCache.Unlock()
	}
	return t
}
