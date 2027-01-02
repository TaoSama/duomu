package duomu

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// When an agent exits (its pane closes, or the program quits back to the
// shell) its conversation is still on disk. The hub remembers those sessions
// so they can be read and continued later.

type Ended struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"` // claude | codex | agy
	Machine     string    `json:"machine,omitempty"`
	Cwd         string    `json:"cwd"`
	ProjectPath string    `json:"project_path,omitempty"`
	WorkDir     string    `json:"work_dir,omitempty"` // the checkout it last worked in, when not Cwd's
	Title       string    `json:"title,omitempty"`
	Name        string    `json:"name,omitempty"`
	IsRouter    *bool     `json:"is_router,omitempty"` // nil for records written before roles were stored
	Session     string    `json:"session"`
	Ended       time.Time `json:"ended"`
	HumanAt     time.Time `json:"human_at,omitzero"` // the human's last message in it, else its start
	Scheduled   bool      `json:"scheduled,omitempty"`
	Pinned      bool      `json:"pinned,omitempty"`
	WorkerOwned bool      `json:"-"`
	StopReason  string    `json:"stop_reason,omitempty"`

	WorkerCreatedAt time.Time `json:"worker_created_at,omitzero"`

	// Terminal tail metadata. The tail text itself is fetched on demand from
	// /api/history/{id}/tail; old records without a tail leave these zero.
	TailCapturedAt time.Time `json:"tail_captured_at,omitzero"`
	TailReason     string    `json:"tail_reason,omitempty"`
	TailLines      int       `json:"tail_lines,omitempty"`

	Git *sessionGit `json:"git,omitempty"`
}

const maxEnded = 40

const (
	endedTranscriptRoleHeader = "X-Duomu-Ended-Transcript"
	endedTranscriptOrdinary   = "ordinary"
	endedTranscriptRouter     = "router"
)

var history = struct {
	sync.Mutex
	list   []*Ended
	loaded bool
}{}

func (s *Server) loadHistory() {
	if history.loaded {
		return
	}
	history.loaded = true
	var raw string
	if sup := s.currentSuper(); sup != nil && sup.db.QueryRow(`SELECT v FROM kv WHERE k='ended_sessions'`).Scan(&raw) == nil {
		json.Unmarshal([]byte(raw), &history.list)
	}
}

func (s *Server) saveHistory() {
	if err := s.writeHistory(history.list); err != nil {
		log.Printf("save ended sessions: %v", err)
	}
}

func (s *Server) writeHistory(list []*Ended) error {
	sup := s.currentSuper()
	if sup == nil {
		return nil
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = sup.db.Exec(`INSERT INTO kv(k,v) VALUES('ended_sessions',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b))
	return err
}

// Keep the node's last resolved path with each history row so grouping
// survives hub restarts even if the node is offline.
func (s *Server) rememberProjectPaths(machine string, paths projectPaths) {
	if len(paths) == 0 {
		return
	}
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	var next []*Ended
	for i, e := range history.list {
		path := paths[e.Cwd]
		// A session that worked in another checkout keeps that repository.
		if e.Machine != machine || path == "" || path == e.ProjectPath || e.WorkDir != "" {
			continue
		}
		if next == nil {
			next = slices.Clone(history.list)
		}
		cp := *e
		cp.ProjectPath = path
		next[i] = &cp
	}
	if next != nil {
		if err := s.writeHistory(next); err != nil {
			log.Printf("save ended session project paths: %v", err)
			return
		}
		history.list = next
	}
}

func (s *Server) remember(e *Ended) {
	s.archiveEndingsMu.Lock()
	defer s.archiveEndingsMu.Unlock()
	if until := s.archiveEndings[sessionKey(e.Machine, externalKinds[e.Kind], e.Session)]; time.Now().Before(until) {
		return
	}
	s.recordStopped(e)
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	if e.Machine != "" && e.ProjectPath == "" {
		e.ProjectPath = cachedProjectPaths(e.Machine)[e.Cwd]
	}
	kept := history.list[:0]
	for _, x := range history.list {
		if x.Kind == e.Kind && x.Session == e.Session && x.Machine == e.Machine {
			// A later detection of the same closure must not overwrite an
			// authoritative reason (hibernation, runtime error) or the real
			// close time; the detection timestamp is only fleet sampling lag.
			if e.Cwd == x.Cwd {
				e.ProjectPath = firstNonEmpty(e.ProjectPath, x.ProjectPath)
				e.WorkDir = firstNonEmpty(e.WorkDir, x.WorkDir)
				if e.Git == nil {
					e.Git = x.Git
				}
			}
			if e.StopReason == "" {
				e.StopReason = x.StopReason
			}
			if !x.Ended.IsZero() && x.Ended.Before(e.Ended) {
				e.Ended = x.Ended
			}
			continue
		}
		kept = append(kept, x)
	}
	e.ID = randomToken()[:10]
	history.list = append([]*Ended{e}, kept...)
	if len(history.list) > maxEnded {
		history.list = history.list[:maxEnded]
	}
	s.saveHistory()
	s.pruneTerminalTails(history.list)
}

func (e *Ended) isRouter() bool {
	if e.IsRouter != nil {
		return *e.IsRouter
	}
	return e.Name == routerName
}

func (s *Server) endedTranscriptRole(kind, session, machine string) string {
	sup := s.currentSuper()
	if sup == nil || session == "" {
		return ""
	}
	if kind == "antigravity" {
		kind = "agy"
	}
	history.Lock()
	s.loadHistory()
	var ended *Ended
	for _, e := range history.list {
		if e.Kind == kind && e.Session == session && e.Machine == machine {
			ended = e
			break
		}
	}
	history.Unlock()
	if ended == nil {
		return ""
	}
	if ended.isRouter() || s.herdr.samePath(machine, ended.Cwd, sup.routerCwd(machine)) {
		return endedTranscriptRouter
	}
	return endedTranscriptOrdinary
}

func (s *Server) ordinaryExternalTranscript(e *External) bool {
	return e.Cwd != "" && !s.isWorkbenchRouterDir(e.Cwd) && !s.isWorkbenchRouterDir(e.startDir) &&
		s.endedTranscriptRole(e.Kind, e.Session, "") != endedTranscriptRouter
}

func (s *Server) rememberRouter(e *Ended) {
	isRouter := true
	e.IsRouter = &isRouter
	s.remember(e)
}

// forgetSession drops a session that is live again (it was continued).
func (s *Server) forgetSession(kind, machine, session string) {
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	kept := history.list[:0]
	for _, x := range history.list {
		if !(x.Kind == kind && x.Session == session && x.Machine == machine) {
			kept = append(kept, x)
		}
	}
	if len(kept) != len(history.list) {
		history.list = kept
		s.saveHistory()
		if key, ok := terminalTailKey(machine, kind, session); ok {
			s.deleteTerminalTail(key)
		}
	}
}

func (s *Server) endedAgent(a AgentView, kind string, previous *Ended) Ended {
	owned := false
	var workerCreatedAt time.Time
	reason := ""
	if sup := s.currentSuper(); sup != nil {
		sup.mu.Lock()
		w := sup.st.Workers[a.Name]
		owned = w != nil && w.PaneID == a.PaneID && w.Machine == a.Machine && (w.Session == "" || w.Session == a.Session)
		if owned {
			workerCreatedAt = w.CreatedAt
			if w.RuntimeError {
				reason = "runtime_error"
			}
		}
		sup.mu.Unlock()
	}
	if workerCreatedAt.IsZero() && previous != nil && previous.Name == a.Name {
		workerCreatedAt = previous.WorkerCreatedAt
	}
	projectPath := a.ProjectPath
	if projectPath == "" && previous != nil && previous.Cwd == a.Cwd {
		projectPath = previous.ProjectPath
	}
	return Ended{Kind: kind, Machine: a.Machine, Cwd: a.Cwd, ProjectPath: projectPath, WorkDir: a.WorkDir, Git: a.Git, Title: a.Topic, Name: a.Name, IsRouter: &a.IsRouter, Session: a.Session, HumanAt: a.HumanAt, WorkerCreatedAt: workerCreatedAt, WorkerOwned: owned, StopReason: reason}
}

func (s *Server) listHistory(w http.ResponseWriter, r *http.Request) {
	history.Lock()
	s.loadHistory()
	list := append([]*Ended{}, history.list...)
	history.Unlock()
	list = s.withoutArchived(list)
	sort.SliceStable(list, func(i, j int) bool { return list[i].Ended.After(list[j].Ended) })
	keys := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, e := range list {
		if k, ok := terminalTailKey(e.Machine, e.Kind, e.Session); ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	tails := s.terminalTailMetas(keys)
	pins := map[string]map[string]bool{}
	scheds := map[string]map[string]bool{}
	localClaude := map[string]map[string]bool{}
	gitByMachine := map[string]sessionGitDirs{}
	out := make([]*Ended, len(list))
	for i, e := range list {
		cp := *e
		checkout := firstNonEmpty(cp.WorkDir, cp.Cwd)
		if cp.Machine == "" {
			if cp.WorkDir == "" {
				cp.ProjectPath = firstNonEmpty(s.projectPath(cp.Cwd), cp.ProjectPath)
			}
			if git := s.sessionGitAt(checkout); git != nil {
				cp.Git = git
			}
		} else {
			git, ok := gitByMachine[cp.Machine]
			if !ok {
				git = cachedSessionGit(cp.Machine)
				gitByMachine[cp.Machine] = git
			}
			if current := git[checkout]; current != nil {
				cp.Git = current
			}
		}
		if cp.Session != "" {
			switch cp.Kind {
			case "codex":
				p, ok := pins[cp.Machine]
				if !ok {
					p = s.pinnedOn(cp.Machine)
					pins[cp.Machine] = p
				}
				cp.Pinned = p[cp.Session]
				sc, ok := scheds[cp.Machine]
				if !ok {
					sc = s.scheduledOn(cp.Machine)
					scheds[cp.Machine] = sc
				}
				cp.Scheduled = sc[cp.Session]
			case "claude":
				if cp.Machine == "" {
					m, ok := localClaude[cp.Cwd]
					if !ok {
						m = claudeScheduledIn(cp.Cwd)
						localClaude[cp.Cwd] = m
					}
					cp.Scheduled = m[cp.Session]
				} else {
					sc, ok := scheds[cp.Machine]
					if !ok {
						sc = s.scheduledOn(cp.Machine)
						scheds[cp.Machine] = sc
					}
					cp.Scheduled = sc[cp.Session]
				}
			}
		}
		if k, ok := terminalTailKey(cp.Machine, cp.Kind, cp.Session); ok {
			if meta, ok := tails[k]; ok {
				cp.TailCapturedAt = meta.CapturedAt
				cp.TailReason = meta.Reason
				cp.TailLines = meta.Lines
			}
		}
		out[i] = &cp
	}
	writeJSON(w, 200, map[string]any{"sessions": out})
}

func (s *Server) deleteHistory(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	id := r.PathValue("id")
	history.Lock()
	s.loadHistory()
	next := make([]*Ended, 0, len(history.list))
	var removed *Ended
	for _, x := range history.list {
		if x.ID != id {
			next = append(next, x)
		} else {
			removed = x
		}
	}
	if removed == nil {
		history.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if curSup == nil || s.currentSuper().db == nil {
		history.list = next
		history.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	raw, err := json.Marshal(next)
	if err != nil {
		history.Unlock()
		log.Printf("marshal ended sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
		return
	}
	tx, err := curSup.db.BeginTx(r.Context(), nil)
	if err != nil {
		history.Unlock()
		log.Printf("delete history begin tx: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO kv(k,v) VALUES('ended_sessions',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(raw)); err != nil {
		history.Unlock()
		log.Printf("delete history save ended sessions: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
		return
	}
	if tailKey, ok := terminalTailKey(removed.Machine, removed.Kind, removed.Session); ok {
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM terminal_tails WHERE session_key=?`, tailKey); err != nil {
			history.Unlock()
			log.Printf("delete history terminal tail: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
			return
		}
	}
	var delKey string
	if removed.Session != "" {
		delKey, err = recordSessionSearchDeleteTx(r.Context(), tx, removed.Machine, removed.Kind, removed.Session, time.Now().UnixMilli())
		if err != nil {
			history.Unlock()
			log.Printf("delete history session search docs: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
			return
		}
	}
	if err := tx.Commit(); err != nil {
		history.Unlock()
		log.Printf("delete history commit: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除历史记录失败，请重试"})
		return
	}
	history.list = next
	history.Unlock()
	if delKey != "" {
		s.afterSessionSearchDeleteCommitted(r.Context(), removed.Machine, removed.Kind, removed.Session, delKey)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// getTranscript reads a finished conversation on this machine.
func (s *Server) getTranscript(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind, session := q.Get("kind"), q.Get("session")
	if kind == "antigravity" {
		kind = "agy"
	}
	if session == "" || strings.ContainsAny(session, "/\\*?[") {
		writeJSON(w, 400, map[string]any{"error": "bad session"})
		return
	}
	cwd := s.expand(q.Get("cwd"))
	path, format := s.findTranscript(kind, "id", session, "", cwd)
	if path == "" {
		writeJSON(w, 404, map[string]any{"error": "这台电脑上找不到这个会话的记录了"})
		return
	}
	role := s.endedTranscriptRole(kind, session, "")
	if s.node {
		// Only the Hub's machine tunnel serves this route on a node.
		role = getDualHeader(r.Header, endedTranscriptRoleHeader)
	}
	ordinary := role == endedTranscriptOrdinary
	if before := queryOffset(r); before > 0 {
		writeEarlier(w, r, path, format, before, ordinary, cwd)
		return
	}
	tr := newTranscript(transcriptPath(path, format), format)
	tr.ordinary = ordinary
	tr.setTurnCwd(cwd)
	if q.Get("stream") == "1" {
		s.streamTranscript(w, r, tr)
		return
	}
	if err := tr.load(r.Context(), nil, true); err != nil {
		writeJSON(w, 500, map[string]string{"error": "读取会话记录失败"})
		return
	}
	if q.Get("activity") == "1" {
		writeJSON(w, 200, tr.activity())
		return
	}
	page, _ := tr.publicPage()
	writeJSON(w, 200, page)
}

type transcriptPage struct {
	Messages   []*Message `json:"messages"`
	Earlier    int64      `json:"earlier"`
	Generation string     `json:"generation,omitempty"`
	Plan       []planStep `json:"plan"`
}

func (s *Server) streamTranscript(w http.ResponseWriter, r *http.Request, tr *transcript) {
	f, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, 500, map[string]string{"error": "无法读取会话进度"})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	enc := json.NewEncoder(w)
	send := func(frame any) {
		if err := enc.Encode(frame); err != nil {
			log.Printf("duomu: send transcript: %v", err)
			return
		}
		f.Flush()
	}
	if err := tr.load(r.Context(), func(p transcriptProgress) {
		send(map[string]any{"progress": p})
	}, true); err != nil {
		send(map[string]string{"error": "读取会话记录失败"})
		return
	}
	page, _ := tr.publicPage()
	send(page)
}

// externalEarlier: older messages of a session running elsewhere on this computer.
func (s *Server) externalEarlier(w http.ResponseWriter, r *http.Request) {
	e := s.viewableByID(r.PathValue("id"))
	if e == nil || e.path == "" {
		writeJSON(w, 404, map[string]any{"error": "这个会话没有记录"})
		return
	}
	writeEarlier(w, r, e.path, e.format, queryOffset(r), s.ordinaryExternalTranscript(e), s.expand(e.Cwd))
}

// paneEarlier: older messages of the agent in a herdr pane.
func (s *Server) paneEarlier(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": id}, &info); err != nil && !notFound(err) {
		writeJSON(w, 503, map[string]string{"error": "暂时无法读取这个窗格"})
		return
	}
	if info.Agent.Agent == nil {
		writeJSON(w, 404, map[string]string{"error": "这个窗格里没有 agent", "code": "pane_agent_gone"})
		return
	}
	tr := s.transcriptFor(id, id, info.Agent, map[string]*transcript{})
	if tr == nil {
		writeJSON(w, 404, map[string]any{"error": "这个 agent 没有会话记录"})
		return
	}
	writeEarlier(w, r, tr.path, tr.format, queryOffset(r), tr.ordinary, tr.turnScope.cwd)
}
