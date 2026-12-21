package duomu

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// livenessInconclusive is the checkPaneLiveness reason for a probe that could
// neither prove the pane dead nor confirm a live agent (a read timeout or an
// unreachable node). Callers must treat it as "do not act", never as proof of
// either a rebindable live pane or a closable dead one.
const livenessInconclusive = "pane.read inconclusive"

func isActiveAgentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "working", "idle", "done", "blocked", "waiting":
		return true
	}
	return false
}

func canonicalKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if canon := kinds[k]; canon != "" {
		return canon
	}
	return k
}

// agentTitleTokens lists program names that identify a live agent TUI title.
func agentTitleTokens(workerKind string) []string {
	canon := canonicalKind(workerKind)
	raw := strings.ToLower(strings.TrimSpace(workerKind))
	var out []string
	add := func(s string) {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" || shellNamesSet[s] {
			return
		}
		for _, prev := range out {
			if prev == s {
				return
			}
		}
		out = append(out, s)
	}
	switch canon {
	case "agy":
		add("agy")
		add("antigravity")
	case "claude":
		add("claude")
	case "codex":
		add("codex")
	default:
		add(canon)
	}
	add(raw)
	return out
}

// titleLooksLikeAgent reports whether a pane's terminal title still reflects
// an active agent TUI or command (rather than a bare shell prompt title like
// "user@host:/path").
func titleLooksLikeAgent(title, workerKind string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	if hasWorkingSpinnerTitle(t) {
		return true
	}
	// Strip common static agent title prefixes (e.g. Claude's "✳ Claude Code").
	trimmed := strings.TrimSpace(strings.TrimLeft(t, "✳✻✽✢✶✺✹✸✷✦◆●• "))
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	for _, prefix := range []string{"claude code", "antigravity", "openai codex", "codex cli"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	first := fields[0]
	// Standard shell titles like "user@host:/dir" are never agent commands.
	if strings.Contains(first, "@") && strings.Contains(first, ":") {
		return false
	}
	base := strings.TrimLeft(strings.ToLower(filepath.Base(first)), "-")
	if shellNamesSet[base] {
		return false
	}
	for _, want := range agentTitleTokens(workerKind) {
		if base == want {
			return true
		}
	}
	return false
}

func fileModTimeWithFull(path string) (time.Time, bool) {
	var latest time.Time
	var ok bool
	check := func(p string) {
		if p == "" {
			return
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			if !ok || fi.ModTime().After(latest) {
				latest = fi.ModTime()
				ok = true
			}
		}
	}
	check(path)
	if strings.HasSuffix(path, "transcript.jsonl") {
		check(strings.TrimSuffix(path, "transcript.jsonl") + "transcript_full.jsonl")
	}
	return latest, ok
}

// workerTranscriptModTime returns the latest modification time of a local
// worker's bound transcript, located by its explicit session ID. Remote
// workers and unknown sessions return false because their files are not on
// this machine.
func (s *Server) workerTranscriptModTime(kind, session, paneID, cwd string) (time.Time, bool) {
	if s == nil || machineOf(paneID) != "" || session == "" {
		return time.Time{}, false
	}
	canon := canonicalKind(kind)
	path, _ := s.findTranscript(canon, "id", session, "", cwd)
	if path == "" {
		return time.Time{}, false
	}
	return fileModTimeWithFull(path)
}

// checkPaneLiveness performs a lightweight cross-check before treating a
// herdr agent=null pane as dead/failed:
//  1. pane.list confirms the pane still exists and checks agent/status/title;
//  2. pane.read checks for active/idle agent TUI cues vs a bare shell prompt;
//  3. the local bound transcript mtime checks whether the session is writing.
func (s *Server) checkPaneLiveness(ctx context.Context, paneID, kind, session, cwd, fallbackTitle string, transcriptSince time.Time) (bool, string) {
	if s == nil || s.herdr == nil || paneID == "" {
		return false, ""
	}
	machine := machineOf(paneID)
	title := strings.TrimSpace(fallbackTitle)
	// Only a list the machine actually answered can prove anything: an
	// unanswered aggregated list (a restarting remote node) falls through to
	// the point reads below instead of being treated as an empty machine.
	if panes, answered, err := s.herdr.PanesListed(ctx, machine); err == nil && answered[machine] {
		for _, p := range panes {
			if p.ID != paneID {
				continue
			}
			if ag := deref(p.Agent); ag != "" {
				return true, "pane.agent=" + ag
			}
			if dag := deref(p.DisplayAgent); dag != "" {
				return true, "pane.display_agent=" + dag
			}
			if isActiveAgentStatus(p.AgentStatus) {
				return true, "pane.status=" + p.AgentStatus
			}
			if pt := strings.TrimSpace(deref(p.Title)); pt != "" {
				title = pt
			}
			break
		}
	}
	// A killed agent never clears its last frame: a spinner or prompt stays
	// on screen above the shell's prompt. Only the shell in the foreground
	// proves the agent has exited, whatever the screen and transcript show.
	if _, bare, err := s.herdr.paneGen(ctx, paneID); err == nil && bare {
		return false, ""
	}
	var screen string
	if rr, err := s.herdr.Read(ctx, paneID, "detection", "text", 0); err == nil {
		screen = rr.Text
		if ok, why := screenHasAgentUI(screen); ok {
			return true, why
		}
	} else if notFound(err) {
		return false, ""
	} else {
		// A timeout or connection reset is not evidence of death: the pane may
		// be alive behind a momentarily unreachable node. Keep the worker and
		// let a later conclusive probe decide.
		return true, livenessInconclusive
	}
	if !transcriptSince.IsZero() {
		if mtime, ok := s.workerTranscriptModTime(kind, session, paneID, cwd); ok && mtime.After(transcriptSince) {
			return true, "transcript.mtime"
		}
	}
	if titleLooksLikeAgent(title, kind) && !screenLooksLikeBareShell(screen) {
		return true, "pane.title"
	}
	return false, ""
}

// parseNameTakenCandidates parses candidate metadata from herdr's
// `agent_name_taken` error text. Remote IDs are suffixed with "@machine".

func (sp *Super) invalidateBypassVerificationLocked(pane string) {
	if pane != "" {
		delete(sp.bypassVerified, pane)
	}
}

// clearWorkerHardeningStateLocked drops every per-worker runtime map owned by
// the liveness/bypass hardening when a worker is stopped or deleted, so stale
// keys never accumulate across worker generations.
func (sp *Super) clearWorkerHardeningStateLocked(name string) {
	if sp == nil || name == "" {
		return
	}
	delete(sp.workerMissed, name)
	delete(sp.workerMissingSince, name)
	delete(sp.workerMissSample, name)
	delete(sp.workerSeenLive, name)
	delete(sp.workerNeedsBypassRelaunch, name)
	delete(sp.bypassRelaunching, name)
	delete(sp.bypassRelaunchAt, name)
	delete(sp.bypassRelaunchAttempts, name)
	if w := sp.st.Workers[name]; w != nil {
		sp.invalidateBypassVerificationLocked(w.PaneID)
	}
}

// reconcileNameTakenLaunch responds to an agent_name_taken launch failure.
// It either rebinds to the still-alive original pane/session, clears dead
// stale bindings and retries the start once, or returns ok=false when the
// name is held by an unrelated live agent (the caller then suggests another
// name). On a retry, a returned agent_not_ready error is a normal outcome:
// the agent is up and sitting on a dialog.
