package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (s *Server) nodeSessionAutoArchiveCheck(w http.ResponseWriter, r *http.Request) {
	var check autoArchiveCheck
	if !decode(w, r, &check) {
		return
	}
	writeJSON(w, 200, s.sessionAutoArchiveCheck(r.Context(), check))
}

func (s *Server) sessionAutoArchiveCheck(ctx context.Context, check autoArchiveCheck) autoArchiveResult {
	var uncertain autoArchiveResult
	if !validLifecycleSession(check.Session) || externalKinds[check.Kind] != check.Kind ||
		!filepath.IsAbs(check.Cwd) || s.headless.running(check.Session) || s.herdr == nil {
		return uncertain
	}
	cwd, err := filepath.EvalSymlinks(check.Cwd)
	if err != nil {
		return uncertain
	}
	check.Cwd = cwd
	path, _ := s.findTranscript(check.Kind, "id", check.Session, "", check.Cwd)
	if path == "" {
		return uncertain
	}
	if !s.autoArchiveNativeClear(ctx, check, path) {
		return uncertain
	}
	// Confirm this machine answered directly. The fleet and browser lists can
	// legitimately omit an offline machine or reuse a previous snapshot.
	local, err := s.herdr.machine("")
	if err != nil {
		return uncertain
	}
	raw, err := local.conn.call(ctx, "agent.list", nil)
	var listed struct {
		Agents []Agent `json:"agents"`
	}
	if err != nil || json.Unmarshal(raw, &listed) != nil || listed.Agents == nil {
		return uncertain
	}
	if archiveAgentUncertain(check, listed.Agents) {
		return uncertain
	}
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() {
		return uncertain
	}
	ps, err := listProcsContext(ctx)
	if err != nil || ctx.Err() != nil || s.hasAutoArchiveProcess(ctx, check, ps) {
		return uncertain
	}
	switch check.Kind {
	case "codex":
		if s.codexPinnedIDs()[check.Session] || s.codexScheduledIDs()[check.Session] ||
			!s.confirmCodexArchiveIdle(ctx, check.Session, ps) || codexTurnRunning(path) {
			return uncertain
		}
	case "claude":
		ids, err := readClaudeSchedules(check.Cwd)
		if err != nil || ids[check.Session] || s.claudeSessionLive(check.Session, claudeConfigDirForPath(path)) {
			return uncertain
		}
	case "agy":
		if !s.confirmAgyArchiveIdle(ctx, check.Session, ps) {
			return uncertain
		}
	}
	info, err := os.Stat(path)
	if err != nil || !os.SameFile(before, info) || !before.ModTime().Equal(info.ModTime()) ||
		before.Size() != info.Size() || ctx.Err() != nil || s.headless.running(check.Session) {
		return uncertain
	}
	return autoArchiveResult{Safe: true, ActivityAt: info.ModTime().UnixMilli(), CheckedAt: time.Now().UnixMilli()}
}

func archiveAgentUncertain(check autoArchiveCheck, agents []Agent) bool {
	for _, agent := range agents {
		kind := externalKinds[deref(agent.Agent)]
		if kind == "" {
			kind = externalKinds[deref(agent.DisplayAgent)]
		}
		if kind != "" && kind != check.Kind {
			continue
		}
		if agent.Session != nil && (agent.Session.Kind == "id" || agent.Session.Kind == "path") {
			if id := sessionID(agent.Session.Kind, agent.Session.Value); validLifecycleSession(id) {
				if id == check.Session {
					return true
				}
				if kind != "" {
					continue
				}
			}
		}
		if agent.Cwd == nil || check.Cwd == "" {
			return true
		}
		cwd, err := filepath.EvalSymlinks(*agent.Cwd)
		if err != nil || archiveWorkspaceContains(check.Cwd, cwd) {
			return true
		}
	}
	return false
}

func (s *Server) confirmAgyArchiveIdle(ctx context.Context, id string, ps map[int]*proc) bool {
	if locked, err := s.agyPresenceStatus(id); err != nil || locked {
		return false
	}
	roots := s.agyArchiveRoots()
	found := false
	for _, root := range roots {
		if agyPinned(root, id) {
			return false
		}
		present, idle := agyArchiveIndexIdle(ctx, root, id)
		if !idle {
			return false
		}
		found = found || present
	}
	if !found {
		return false
	}
	desktop := agyDesktopServer()
	if desktop == nil {
		for _, p := range ps {
			if strings.HasPrefix(p.name, "language_server") {
				return false
			}
		}
	}
	ids, err := readAgyScheduled(ctx, desktop)
	return err == nil && !ids[id]
}

func agyArchiveIndexIdle(ctx context.Context, root, id string) (present, idle bool) {
	path := filepath.Join(root, "conversation_summaries.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, true
	} else if err != nil {
		return false, false
	}
	db, err := archiveReadDB(path)
	if err != nil {
		return false, false
	}
	defer db.Close()
	var status string
	var pending bool
	err = db.QueryRowContext(ctx, `SELECT status, not_fully_idle FROM conversation_summaries WHERE conversation_id=?`, id).Scan(&status, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true
	}
	if err != nil || pending {
		return false, false
	}
	switch status {
	case "CASCADE_RUN_STATUS_IDLE", "CASCADE_RUN_STATUS_DONE", "CASCADE_RUN_STATUS_COMPLETED":
		return true, true
	default:
		return true, false
	}
}

func (s *Server) agyArchiveRoots() []string {
	return slices.Compact([]string{s.agyCLIHome(), filepath.Join(s.home, ".gemini", "antigravity")})
}

// Check just this session so automatic Collie marking never refreshes the
// sidebar's native archive catalog.
func (s *Server) autoArchiveNativeClear(ctx context.Context, check autoArchiveCheck, transcript string) bool {
	switch check.Kind {
	case "codex":
		if archiveWorkspaceContains(filepath.Join(s.codexHome(), "archived_sessions"), transcript) {
			return false
		}
		path := s.codexStateDB()
		if path == "" {
			return true
		}
		return noNativeArchiveRow(ctx, path, `SELECT 1 FROM threads WHERE id=? AND archived=1`, check.Session)
	case "agy":
		roots := s.agyArchiveRoots()
		for _, root := range roots {
			path := filepath.Join(root, "conversation_summaries.db")
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return false
			}
			if !noNativeArchiveRow(ctx, path, `SELECT 1 FROM conversations_fts
				WHERE conversation_id=? AND chunk_index=-1 AND archived=1`, check.Session) {
				return false
			}
		}
	}
	return true
}

func noNativeArchiveRow(ctx context.Context, path, query, session string) bool {
	db, err := archiveReadDB(path)
	if err != nil {
		return false
	}
	defer db.Close()
	var found int
	return errors.Is(db.QueryRowContext(ctx, query, session).Scan(&found), sql.ErrNoRows)
}

func archiveWorkspaceContains(root, cwd string) bool {
	rel, err := filepath.Rel(root, cwd)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Server) hasAutoArchiveProcess(ctx context.Context, check autoArchiveCheck, ps map[int]*proc) bool {
	pids := make([]int, 0, len(ps))
	for _, p := range ps {
		// The hub or node itself is often started from a project checkout.
		if p.pid != os.Getpid() {
			pids = append(pids, p.pid)
		}
	}
	cwds := cwdOfContext(ctx, pids)
	if ctx.Err() != nil || len(pids) != 0 && len(cwds) == 0 {
		return true
	}
	children := map[int][]int{}
	shared := map[string]int{}
	for _, pid := range pids {
		p := ps[pid]
		if cwd := cwds[pid]; cwd != "" && archiveWorkspaceContains(check.Cwd, cwd) {
			if !shells[p.name] || len(p.args) > 1 {
				return true
			}
		}
		if externalKinds[p.name] != check.Kind || codexDaemonProcess(p) {
			continue
		}
		if parent := ps[p.ppid]; parent != nil && externalKinds[parent.name] == check.Kind && !codexDaemonProcess(parent) {
			children[p.ppid] = append(children[p.ppid], pid)
		} else {
			shared[cwds[pid]]++
		}
	}
	var regs map[int]*claudeReg
	if check.Kind == "claude" {
		regs = claudeProcessRegistrations(ps, s.claudeRegs())
	}
	now := time.Now()
	for _, pid := range pids {
		p := ps[pid]
		if externalKinds[p.name] != check.Kind || codexDaemonProcess(p) || slices.Contains(children[p.ppid], pid) {
			continue
		}
		// A resumed session can run on a different terminal and directory.
		launch := readLaunch(p.pid)
		if launch == nil {
			return true
		}
		external := &External{Kind: check.Kind, Cwd: cwds[pid], launch: launch, reg: regs[pid],
			Started: now.Add(-p.age), agySharedWorkspace: shared[cwds[pid]] > 1}
		s.locateExternal(external, p, children[pid]...)
		if external.Session == "" || external.Session == check.Session || external.agyCandidate {
			return true
		}
	}
	return false
}

func codexDaemonProcess(p *proc) bool {
	return p.name == "codex" && len(p.args) > progIndex(p.args)+1 && p.args[progIndex(p.args)+1] == "app-server"
}

func (s *Server) confirmCodexArchiveIdle(ctx context.Context, session string, ps map[int]*proc) bool {
	sock := s.codexDaemonSock()
	if sock == "" {
		if s.codexAppUp() {
			return false
		}
		for _, p := range ps {
			if codexDaemonProcess(p) {
				return false
			}
		}
		return true
	}
	client, err := dialCodex(ctx, sock)
	if err != nil {
		return false
	}
	defer client.close()
	var read struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := client.call("thread/read", map[string]any{"threadId": session, "includeTurns": false}, &read); err != nil {
		return false
	}
	return read.Thread.ID == session && (read.Thread.Status.Type == "idle" || read.Thread.Status.Type == "notLoaded")
}
