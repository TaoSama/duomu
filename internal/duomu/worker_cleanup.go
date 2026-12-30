package duomu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
)

// workerRootPane is the pane created with the worker's workspace. PaneID can
// follow an agent that later appears in a different pane.
func (w Worker) workerRootPane() string {
	return joinRootPane(w.WorkspaceID)
}

func joinRootPane(id string) string {
	workspace, machine := split(id)
	if workspace == "" {
		return ""
	}
	return join(workspace+":p1", machine)
}

func workerPaneInUse(pane, reason string) error {
	reason = strings.ReplaceAll(reason, "\n", " / ")
	return &HerdrError{Code: "worker_pane_in_use", Message: "已保留窗格 " + pane + "（" + reason + "），请在原窗格核对会话或输入后再停止"}
}

func (s *Server) stopWorkerSessionGuarded(ctx context.Context, w Worker, stillCurrent func() bool) (string, error) {
	superseded := func() bool { return stillCurrent != nil && !stillCurrent() }
	root, pane := w.workerRootPane(), w.PaneID
	if pane == "" {
		pane = root
	}
	if pane == "" {
		if superseded() {
			return w.Session, nil
		}
		return w.Session, s.interruptWorkerTurn(ctx, w, pane)
	}
	if pane != root {
		if superseded() {
			return w.Session, nil
		}
		return w.Session, s.stopWorkerDetachedPane(ctx, w, pane, "窗格已变更", stillCurrent)
	}

	agent, screen, err := s.workerStopView(ctx, w, pane)
	if notFound(err) {
		if superseded() {
			return w.Session, nil
		}
		return w.Session, s.stopWorkerShell(ctx, w, pane, screen, stillCurrent)
	}
	if err != nil {
		return w.Session, err
	}
	if agent.PaneID == "" {
		if superseded() {
			return w.Session, nil
		}
		return w.Session, s.interruptWorkerTurn(ctx, w, pane)
	}
	session := w.Session
	if id := workerAgentSession(agent); id != "" {
		session = id
	}
	if session == "" && kinds[w.Kind] != "codex" {
		local, machine := split(pane)
		session = s.titlesFor(machine, ctx)[local].Session
	}
	kind := kinds[w.Kind]
	status := agent.AgentStatus
	plain := plainClaudeEffort(screen)
	footer := backgroundFooter(plain)
	background := s.workerBackgroundLeft(ctx, pane, footer, status)
	switch {
	case workerHasDraft(screen, kind, status):
		return session, workerPaneInUse(pane, "存在未发送草稿")
	case background != "":
		return session, workerPaneInUse(pane, background)
	case footer == "" && w.Background != nil && (w.Background.Hash != "" || w.Background.Open):
		// Only a footer seen earlier counts: every finished turn parks a short
		// settle wait before any footer is observed.
		return session, workerPaneInUse(pane, "存在后台任务")
	case kind == "agy" && agyTermsPage(plain):
		// Onboarding precedes the composer. Close without sending keys to it.
		if superseded() {
			return session, nil
		}
		return session, s.herdr.closeWorkerPane(ctx, pane, w.Name, w.InstanceID)
	case status != "idle" && status != "done" && status != "working" && status != "blocked":
		return session, workerPaneInUse(pane, "会话状态为 "+status)
	}
	// The Agy folder gate precedes any turn. Esc exits to the shell, so
	// close the confirmed worker pane while the gate still identifies it.
	retryEsc := false
	if kind == "agy" && status == "blocked" {
		approval, ok := visibleApproval(plain)
		if ok && trustDialogDir(approval) != "" {
			if superseded() {
				return session, nil
			}
			return session, s.herdr.closeWorkerPane(ctx, pane, w.Name, w.InstanceID)
		}
		retryEsc = ok
	}
	if superseded() {
		return session, nil
	}
	w.Session = session
	if err := s.herdr.SendKeys(ctx, pane, "esc"); err != nil {
		if notFound(err) {
			return session, s.stopWorkerDetachedPane(ctx, w, pane, "中断时会话已离开窗格", stillCurrent)
		}
		return session, fmt.Errorf("interrupt pane %s: %w", pane, err)
	}
	if superseded() {
		return session, nil
	}
	if err := s.interruptWorkerTurn(ctx, w, pane); err != nil {
		return session, err
	}

	// Let the terminal settle after Esc and confirm it still belongs to the
	// same worker. A live turn or new input keeps the pane attached.
	if status == "working" || status == "blocked" {
		if err := sleepCtx(ctx, 700*time.Millisecond); err != nil {
			return session, err
		}
	}
	const settleWait = 3 * time.Second
	deadline := time.Now().Add(settleWait)
	for {
		agent, screen, err = s.workerStopView(ctx, w, pane)
		if notFound(err) {
			return session, s.workerPaneConflict(ctx, pane, "中断后窗格仅剩 shell")
		}
		if err != nil || agent.PaneID == "" {
			return session, err
		}
		if (status != "working" && !retryEsc) || agent.AgentStatus != "working" {
			break
		}
		if retryEsc {
			plain = plainClaudeEffort(screen)
			if workerHasDraft(screen, kind, agent.AgentStatus) || backgroundFooter(plain) != "" ||
				screenCompacting(kind, plain) || screenAsks(plain) {
				break
			}
			// Esc can skip an Agy question and start a turn. Interrupt that turn once.
			if superseded() {
				return session, nil
			}
			if err := s.herdr.SendKeys(ctx, pane, "esc"); err != nil {
				if notFound(err) {
					return session, s.workerPaneConflict(ctx, pane, "中断后窗格仅剩 shell")
				}
				return session, fmt.Errorf("interrupt pane %s: %w", pane, err)
			}
			retryEsc = false
			status = "working"
			deadline = time.Now().Add(settleWait)
		} else if time.Now().After(deadline) {
			break
		}
		if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
			return session, err
		}
	}
	plain = plainClaudeEffort(screen)
	background = s.workerBackgroundLeft(ctx, pane, backgroundFooter(plain), agent.AgentStatus)
	settled := agent.AgentStatus == "idle" || agent.AgentStatus == "done"
	waiting := status == "blocked" && agent.AgentStatus == "blocked"
	switch {
	case workerHasDraft(screen, kind, agent.AgentStatus):
		return session, workerPaneInUse(pane, "存在未发送草稿")
	case background != "":
		return session, workerPaneInUse(pane, background)
	case screenCompacting(kind, plain):
		return session, workerPaneInUse(pane, "会话正在压缩上下文")
	case !waiting && screenAsks(plain):
		return session, workerPaneInUse(pane, "会话正在等待确认")
	case !settled && !waiting:
		return session, workerPaneInUse(pane, "中断后会话状态为 "+agent.AgentStatus)
	}
	if superseded() {
		return session, nil
	}
	return session, s.herdr.closeWorkerPane(ctx, pane, w.Name, w.InstanceID)
}

func workerAgentSession(agent Agent) string {
	if agent.Session == nil {
		return ""
	}
	return sessionID(agent.Session.Kind, agent.Session.Value)
}

func (s *Server) workerStopView(ctx context.Context, w Worker, pane string) (Agent, string, error) {
	screen, err := s.herdr.Read(ctx, pane, "visible", "ansi", 0)
	if notFound(err) {
		s.herdr.forgetLiveName(pane, w.Name)
		return Agent{}, "", nil
	}
	if err != nil {
		return Agent{}, "", fmt.Errorf("read pane %s: %w", pane, err)
	}
	var info struct{ Agent Agent }
	if err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err != nil {
		if notFound(err) {
			return Agent{}, screen.Text, err
		}
		return Agent{}, "", fmt.Errorf("inspect pane %s: %w", pane, err)
	}
	agent := info.Agent
	id := workerAgentSession(agent)
	agentName := deref(agent.Name)
	nameOK := agentName == w.Name || (w.Status == "starting" && agentName == "")
	if !nameOK && agentName == "" && w.Status == "failed" && w.Session == "" {
		// A launch that failed on a login or onboarding page never got its
		// name: its own workspace is the proof the agent belongs to w.
		switch err := s.workerOwnsWorkspace(ctx, w, pane); {
		case err == nil:
			nameOK = true
		case !isWorkerPaneInUse(err):
			return Agent{}, "", err // unknown yet: retry, do not give up on it
		}
	}
	stopSession := w.stopSessionID()
	if agent.PaneID != pane || agent.WorkspaceID != w.WorkspaceID || !nameOK ||
		deref(agent.Agent) != kinds[w.Kind] ||
		(id != "" && stopSession != "" && id != stopSession) {
		return Agent{}, "", workerPaneInUse(pane, "窗格身份或会话不匹配")
	}
	return agent, screen.Text, nil
}

// stopSessionID is the conversation w may interrupt or close.
func (w Worker) stopSessionID() string {
	if w.StopSession != "" {
		return w.StopSession
	}
	if !w.needsSessionConfirmation() && w.FirstSession != "" {
		return w.FirstSession
	}
	return w.Session
}

func (s *Server) interruptWorkerTurn(ctx context.Context, w Worker, pane string) error {
	if kinds[w.Kind] == "codex" && w.Session != "" {
		if err := s.stopCodexTurn(ctx, cmp.Or(machineOf(pane), w.Machine), w.Session); err != nil {
			return fmt.Errorf("interrupt worker %s: %w", w.Name, err)
		}
	}
	return nil
}

func (s *Server) stopWorkerDetachedPane(ctx context.Context, w Worker, pane, reason string, stillCurrent func() bool) error {
	if err := s.workerPaneConflict(ctx, pane, reason); err != nil {
		return err
	}
	if stillCurrent != nil && !stillCurrent() {
		return nil
	}
	return s.interruptWorkerTurn(ctx, w, pane)
}

// A missing agent can still have a live shell in its old terminal.
func (s *Server) workerPaneConflict(ctx context.Context, pane, reason string) error {
	_, err := s.herdr.Pane(ctx, pane)
	switch {
	case notFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("inspect pane %s: %w", pane, err)
	default:
		return workerPaneInUse(pane, reason)
	}
}

// Recognize an empty prompt without accepting text following its marker.
var restoredShellPrompt = regexp.MustCompile(`^(?:➜[ \t]+[^\s]+(?: git:\([^()\n]+\)(?: ✗)?)?|[^➜$%#❯\n]*[$%#❯])$`)

// shellPromptEmpty reports whether the screen ends at an empty shell prompt.
// An agent that exited leaves its launch command and output above the prompt;
// only the last line can hold unsent input. The process check in
// stopWorkerShell proves nothing else runs in the pane.
func shellPromptEmpty(screen string) bool {
	text := strings.TrimSpace(plainClaudeEffort(screen))
	last := text[strings.LastIndexByte(text, '\n')+1:]
	return restoredShellPrompt.MatchString(strings.TrimSpace(last))
}

func (s *Server) stopWorkerShell(ctx context.Context, w Worker, pane, screen string, stillCurrent func() bool) error {
	superseded := func() bool { return stillCurrent != nil && !stillCurrent() }
	p, err := s.herdr.Pane(ctx, pane)
	if notFound(err) {
		if superseded() {
			return nil
		}
		return s.interruptWorkerTurn(ctx, w, pane)
	}
	if err != nil {
		return fmt.Errorf("inspect pane %s: %w", pane, err)
	}
	if (w.Status != "gone" && w.Status != "starting" && w.Status != "failed") || p.Agent != nil || p.AgentStatus != "unknown" || p.Focused ||
		p.Scroll == nil || p.Scroll.MaxOffset != 0 || !shellPromptEmpty(screen) {
		return workerPaneInUse(pane, "窗格缺少原会话，无法确认是空 shell")
	}
	if err := s.shellOnlyPane(ctx, pane); err != nil {
		return err
	}
	// An ended worker's pane ID may be stale: herdr reuses IDs after a
	// restart. A running worker's record is current (and a handed-over
	// worker may live in a human's workspace under another label).
	if w.Ended {
		if err := s.workerOwnsWorkspace(ctx, w, pane); err != nil {
			return err
		}
	}
	if superseded() {
		return nil
	}
	if err := s.interruptWorkerTurn(ctx, w, pane); err != nil {
		return err
	}
	if superseded() {
		return nil
	}
	return s.herdr.closeWorkerPane(ctx, pane, w.Name, w.InstanceID)
}

func (h *Herdr) closeUnpublishedWorkerPane(ctx context.Context, w Worker) error {
	pane := w.workerRootPane()
	var info struct{ Agent Agent }
	if err := h.Call(ctx, "agent.get", map[string]any{"target": pane}, &info); err != nil && !notFound(err) {
		return fmt.Errorf("inspect unpublished pane %s: %w", pane, err)
	}
	// Startup can fail before the agent has a name. A different agent
	// or conversation is evidence that the original pane was taken over.
	name, kind := deref(info.Agent.Name), deref(info.Agent.Agent)
	session := workerAgentSession(info.Agent)
	if (name != "" && name != w.Name) || (kind != "" && kinds[w.Kind] != "" && kind != kinds[w.Kind]) ||
		(session != "" && w.Session != "" && session != w.Session) {
		return workerPaneInUse(pane, "窗格身份或会话不匹配")
	}
	return h.closeWorkerPane(ctx, pane, w.Name, w.InstanceID)
}

// cleanupFailedLaunchPane cleans up a failed non-announced launch (such as
// agent_name_taken). Once a pane has been published to this generation, it
// goes through full stopWorkerSessionGuarded (checking drafts, foreground
// activity, and identity); unconfirmed panes keep their pane/workspace IDs.
func (sp *Super) cleanupFailedLaunchPane(ctx context.Context, name, kind, resume, pane, ws string, w *Worker, createdAt time.Time) (string, string) {
	sp.mu.Lock()
	cur, sameGen := sp.workerMatchesGenerationLocked(name, w, createdAt)
	published := sameGen && sp.workerPanePublishedLocked(cur)
	var snap Worker
	var instance string
	if sameGen {
		instance = cur.InstanceID
	}
	if published {
		snap = *cur
		snap.PaneID = cmp.Or(snap.PaneID, pane)
		snap.WorkspaceID = cmp.Or(snap.WorkspaceID, ws)
	}
	sp.mu.Unlock()
	if !sameGen {
		return "", ""
	}
	if published {
		if _, err := sp.s.stopWorkerSessionGuarded(ctx, snap, func() bool {
			return sp.workerMatchesGeneration(name, w, createdAt)
		}); err != nil {
			log.Printf("preserve published pane on failed launch %s: %v", name, err)
			return snap.PaneID, snap.WorkspaceID
		}
		return "", ""
	}
	if err := sp.s.herdr.closeUnpublishedWorkerPane(ctx, Worker{Name: name, Kind: kind, WorkspaceID: ws, Session: resume, InstanceID: instance}); err != nil {
		log.Printf("clean up failed launch %s: %v", name, err)
		return "", ws
	}
	return "", ""
}

func isWorkerPaneInUse(err error) bool {
	var he *HerdrError
	return errors.As(err, &he) && he.Code == "worker_pane_in_use"
}

// cleanupRetryFailedLaunchPane closes an empty workspace left behind by a
// retryable transport/timeout launch failure (such as pane.send_text: EOF).
// On any error (pane in use or unreachable machine), it preserves PaneID and
// WorkspaceID so reconnect never falls into closeUnpublishedWorkerPane;
// transport errors return deferCleanup=true so finishLaunchCleanup retries via
// the guarded closeFailedLaunchShell check once the machine answers again.
func (sp *Super) cleanupRetryFailedLaunchPane(ctx context.Context, name, kind, resume, pane, ws string, w *Worker, createdAt time.Time) (string, string, bool) {
	sp.mu.Lock()
	cur, sameGen := sp.workerMatchesGenerationLocked(name, w, createdAt)
	var snap Worker
	if sameGen {
		snap = *cur
		snap.PaneID = cmp.Or(snap.PaneID, pane)
		snap.WorkspaceID = cmp.Or(snap.WorkspaceID, ws)
	}
	sp.mu.Unlock()
	if !sameGen {
		return "", "", false
	}
	targetPane := cmp.Or(snap.PaneID, joinRootPane(ws))
	targetWS := cmp.Or(snap.WorkspaceID, ws)
	if targetPane == "" {
		return "", "", false
	}
	var info struct{ Agent Agent }
	err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": targetPane}, &info)
	switch {
	case err == nil:
		if _, stopErr := sp.s.stopWorkerSessionGuarded(ctx, snap, func() bool {
			return sp.workerMatchesGeneration(name, w, createdAt)
		}); stopErr != nil {
			log.Printf("preserve agent pane on retry launch failure %s: %v", name, stopErr)
			return targetPane, targetWS, !isWorkerPaneInUse(stopErr)
		}
		return "", "", false
	case notFound(err):
		if closeErr := sp.s.closeFailedLaunchShell(ctx, targetPane, name, snap.InstanceID); closeErr != nil {
			log.Printf("clean up retry failed launch %s: %v", name, closeErr)
			return targetPane, targetWS, !isWorkerPaneInUse(closeErr)
		}
		return "", "", false
	default:
		log.Printf("defer retry failed launch cleanup %s: %v", name, err)
		return targetPane, targetWS, true
	}
}

func (s *Server) closeFailedLaunchShell(ctx context.Context, pane, name, instance string) error {
	p, err := s.herdr.Pane(ctx, pane)
	if notFound(err) {
		s.herdr.forgetLiveName(pane, name)
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect pane %s: %w", pane, err)
	}
	if p.Agent != nil || p.AgentStatus != "unknown" || p.Focused ||
		p.Scroll == nil || p.Scroll.MaxOffset != 0 {
		return workerPaneInUse(pane, "启动失败窗格已在使用中")
	}
	if err := s.shellOnlyPane(ctx, pane); err != nil {
		return err
	}
	if err := s.workerOwnsWorkspace(ctx, Worker{Name: name}, pane); err != nil {
		return err
	}
	return s.herdr.closeWorkerPane(ctx, pane, name, instance)
}

// shellOnlyPane: the shell itself holds the terminal and nothing else runs
// in the foreground.
func (s *Server) shellOnlyPane(ctx context.Context, pane string) error {
	info, err := s.herdr.PaneProcessInfo(ctx, pane)
	if err != nil {
		return fmt.Errorf("inspect processes in pane %s: %w", pane, err)
	}
	if info.ShellPID == 0 {
		return workerPaneInUse(pane, "无法确认窗格的 shell 进程")
	}
	if info.ForegroundGroup != nil && *info.ForegroundGroup != info.ShellPID {
		return workerPaneInUse(pane, "窗格存在前台进程")
	}
	for _, proc := range info.ForegroundProcesses {
		if proc.PID != 0 && proc.PID != info.ShellPID {
			return workerPaneInUse(pane, "窗格存在前台进程")
		}
	}
	return nil
}

func workspaceOwnedSinglePane(ws Workspace, label string) bool {
	return ws.Label == label && ws.PaneCount == 1
}

// workerOwnsWorkspace: the pane's workspace is still the one Duomu opened
// for w, labeled with its name and holding only this pane. herdr reuses IDs
// after a restart, and a reused ID must never close a human's terminal.
func (s *Server) workerOwnsWorkspace(ctx context.Context, w Worker, pane string) error {
	machine, id := machineOf(pane), workspaceOfPane(pane)
	wss, answered, err := s.herdr.WorkspacesListed(ctx, machine)
	if err != nil {
		return fmt.Errorf("list workspaces for %s: %w", pane, err)
	}
	if !answered[machine] {
		return fmt.Errorf("machine %q did not answer workspace.list", machine)
	}
	for _, ws := range wss {
		if ws.ID == id {
			if !workspaceOwnedSinglePane(ws, w.Name) {
				return workerPaneInUse(pane, "窗格所在工作区已不是该 worker 的")
			}
			return nil
		}
	}
	return workerPaneInUse(pane, "找不到窗格所在工作区")
}

// closeWorkerPane closes a worker's pane, then ends what its agent left
// running outside the terminal (reapWorkerOrphans).
func (h *Herdr) closeWorkerPane(ctx context.Context, pane, name, instance string) error {
	if err := h.ClosePane(ctx, pane); err != nil && !notFound(err) {
		return fmt.Errorf("close pane %s: %w", pane, err)
	}
	h.forgetLiveName(pane, name)
	h.reapWorkerOrphans(ctx, pane, instance)
	return nil
}

type workspacePaneStopError struct {
	pane string
	err  error
}

func (e *workspacePaneStopError) Error() string { return e.err.Error() }
func (e *workspacePaneStopError) Unwrap() error { return e.err }

// stopWorkerSessionForRetry is the guarded stop for callers about to start a
// replacement: nothing is closed unless everything w runs can be, and success
// means no session of w is left anywhere in its workspace.
func (s *Server) stopWorkerSessionForRetry(ctx context.Context, w Worker, stillCurrent func() bool) (string, error) {
	if _, err := s.workspacePanesToClose(ctx, w); err != nil {
		return w.Session, err
	}
	guarded := w
	if root := w.workerRootPane(); root != "" && w.PaneID != "" && w.PaneID != root && workspaceOfPane(w.PaneID) == w.WorkspaceID {
		// The session was followed to another pane, which the guarded stop
		// refuses. Guard the root, where an idle shell is expected now, and
		// leave the followed pane to the workspace check.
		guarded.PaneID, guarded.Status = root, "gone"
	}
	session, err := s.stopWorkerSessionGuarded(ctx, guarded, stillCurrent)
	if err != nil || !stillCurrent() {
		return session, err
	}
	return session, s.closeRemainingWorkspacePanes(ctx, w)
}

// closeRemainingWorkspacePanes closes what w may still have running in its
// workspace, as decided by workspacePanesToClose. Any failure means w may still
// be running, so callers keep its record and never start a second session.
func (s *Server) closeRemainingWorkspacePanes(ctx context.Context, w Worker) error {
	panes, err := s.workspacePanesToClose(ctx, w)
	if err != nil {
		return err
	}
	for _, pane := range panes {
		if err := s.interruptAndClosePane(ctx, w, pane); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) interruptAndClosePane(ctx context.Context, w Worker, pane string) error {
	_ = s.herdr.SendKeys(ctx, pane, "esc") // the close below ends the turn anyway
	if err := s.herdr.closeWorkerPane(ctx, pane, w.Name, w.InstanceID); err != nil {
		return &workspacePaneStopError{pane: pane, err: err}
	}
	return nil
}

// workspacePanesToClose lists the panes of w's workspace that are w's own: the
// root pane Duomu opened and any pane running w's session (such as :p2 when the
// root is already gone). It touches nothing, so a refused stop closes nothing.
func (s *Server) workspacePanesToClose(ctx context.Context, w Worker) ([]string, error) {
	if w.WorkspaceID == "" {
		return nil, nil
	}
	root := w.workerRootPane()
	if root == "" {
		return nil, &workspacePaneStopError{err: fmt.Errorf("cannot resolve pane for workspace %q", w.WorkspaceID)}
	}
	if s == nil || s.herdr == nil {
		return nil, &workspacePaneStopError{pane: root, err: errors.New("herdr unavailable")}
	}
	panes, answered, err := s.herdr.PanesListed(ctx, w.Machine)
	if err != nil {
		return nil, &workspacePaneStopError{pane: root, err: fmt.Errorf("verify workspace %s panes: %w", w.WorkspaceID, err)}
	}
	if !answered[w.Machine] {
		return nil, &workspacePaneStopError{pane: root, err: fmt.Errorf("machine %q did not answer pane.list for workspace %s", w.Machine, w.WorkspaceID)}
	}
	var own []string
	for _, p := range panes {
		if p.WorkspaceID != w.WorkspaceID {
			continue
		}
		closable, err := s.paneClosableFor(ctx, w, p.ID, p.ID == root)
		if err != nil {
			return nil, &workspacePaneStopError{pane: p.ID, err: err}
		}
		if closable {
			own = append(own, p.ID)
		}
	}
	return own, nil
}

// paneClosableFor reports whether pane is w's own. A plain terminal a person
// opened is not, and does not block the stop. An agent that may or may not be
// w's session, a draft or any unknown state is an error. opened says Duomu
// opened the pane for w.
//
// The agent's name must come from herdr itself: the name remembered for a pane
// outlives the agent, and a person may have started another one there.
func (s *Server) paneClosableFor(ctx context.Context, w Worker, pane string, opened bool) (bool, error) {
	ctx = withRawAgentNames(ctx)
	var info struct{ Agent Agent }
	err := s.herdr.Call(ctx, "agent.get", map[string]any{"target": pane}, &info)
	if notFound(err) {
		if !opened {
			return false, nil
		}
		if err := s.shellOnlyPane(ctx, pane); err != nil {
			if _, perr := s.herdr.Pane(ctx, pane); notFound(perr) {
				return false, nil
			}
			return false, err
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect pane %s: %w", pane, err)
	}
	if opened {
		if w.runsIn(info.Agent) {
			return true, nil
		}
		// A launch that is starting or failed may not have named its agent yet.
		agent, _, err := s.workerStopView(ctx, w, pane)
		return err == nil && agent.PaneID != "", err
	}
	if !w.runsIn(info.Agent) {
		return false, workerPaneInUse(pane, "无法确认窗格里的会话是否属于该 worker")
	}
	screen, err := s.herdr.Read(ctx, pane, "visible", "ansi", 0)
	if err != nil {
		return false, fmt.Errorf("read pane %s: %w", pane, err)
	}
	if workerHasDraft(screen.Text, kinds[w.Kind], info.Agent.AgentStatus) {
		return false, workerPaneInUse(pane, "存在未发送草稿")
	}
	return true, nil
}

// runsIn reports whether agent is provably w's session: the same conversation,
// or w's own name when either conversation is not known yet.
func (w Worker) runsIn(agent Agent) bool {
	if deref(agent.Agent) != kinds[w.Kind] {
		return false
	}
	if id, want := workerAgentSession(agent), w.stopSessionID(); id != "" && want != "" {
		return id == want
	}
	return w.Name != "" && deref(agent.Name) == w.Name
}

var (
	codexPromptLineRe = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[›»][\s\x{a0}]`)
	codexEmptyBoxRe   = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[›»]\s*$`)
	codexMenuLineRe   = regexp.MustCompile(`^\s*(?:[│┃|]\s*)?[›»][\s\x{a0}]*\d[.)]\s`)
	claudePromptRe    = regexp.MustCompile(`^\s*❯(?:[\s\x{a0}]|$)`)
)

func trimZeroWidthSpace(s string) string {
	return strings.Trim(s, "\u200b\u200c\u200d\ufeff")
}

func isClaudePromptLine(line string) bool {
	clean := trimZeroWidthSpace(strings.TrimRight(line, " \t\r\u00a0"))
	return claudePromptRe.MatchString(clean) && !menuLineRe.MatchString(clean)
}

func isWorkerPromptLine(line, kind string) bool {
	if kind == "codex" {
		return (codexPromptLineRe.MatchString(line) || codexEmptyBoxRe.MatchString(line)) && !codexMenuLineRe.MatchString(line)
	}
	return isPromptLine(line)
}

func workerHasDraft(screen, kind, status string) bool {
	if status == "blocked" && screenAsks(plainClaudeEffort(screen)) {
		return false // the selected option is not the composer
	}
	empty, found := workerInputState(screen, kind)
	return found && !empty
}

// workerInputState inspects the composer for an unsent draft.
func workerInputState(screen, kind string) (empty, found bool) {
	if kind == "agy" && agyTermsPage(plainClaudeEffort(screen)) {
		return false, false
	}
	if kind == "claude" {
		if _, empty, found = claudeEffortPrompt(screen); found {
			return empty, true
		}
		return claudeUnframedInputState(screen)
	}
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		row := lines[i]
		cells := parseScreenLine(row)
		plain := plainScreenLine(row, cells)
		if !isWorkerPromptLine(strings.TrimRight(strings.TrimSpace(plain), "│┃|"), kind) {
			continue
		}
		if kind == "agy" && agyModeHint(lines, i, plain) {
			return true, true
		}
		for len(cells) > 0 && (cells[0].space || cells[0].border) {
			cells = cells[1:]
		}
		if len(cells) == 0 {
			continue
		}
		cells = cells[1:] // prompt glyph
		for len(cells) > 0 && cells[len(cells)-1].space {
			cells = cells[:len(cells)-1]
		}
		if len(cells) > 0 && cells[len(cells)-1].border {
			cells = cells[:len(cells)-1]
		}
		inputText := trimZeroWidthSpace(strings.TrimSpace(plainScreenLine(row, cells)))
		if kind == "agy" && agySelectionLine(lines, i, plain, inputText) {
			return false, false
		}
		if inputText != "" && !emptyWorkerInputCells(row, cells) {
			return false, true
		}
		if kind == "codex" && codexHasContinuationDraft(lines, i) {
			return false, true
		}
		if kind == "agy" && agyHasContinuationDraft(lines, i) {
			return false, true
		}
		return true, true
	}
	return false, false
}

// claudeUnframedInputState inspects a Claude composer whose bottom rule is
// missing or carries status text, without misreading historical prompts.
func claudeUnframedInputState(screen string) (empty, found bool) {
	raw := strings.Split(screen, "\n")
	lines := make([]string, len(raw))
	for i, row := range raw {
		lines[i] = plainScreenLine(row, parseScreenLine(row))
	}
	if claudeEffortDialog(strings.Join(lines, "\n")) {
		return false, false
	}
	box := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if isClaudePromptLine(lines[i]) {
			box = i
			break
		}
	}
	if box < 0 {
		return false, false
	}
	hasTopRule := box > 0 && isComposerTopRule(lines[box-1])
	end := len(lines)
	for i := box + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || isClaudeRuleOrFooter(t) {
			end = i
			break
		}
		if !hasTopRule && isClaudeOutputLine(t) {
			return false, false
		}
	}
	if !hasTopRule {
		for i := end; i < len(lines); i++ {
			if isClaudeOutputLine(strings.TrimSpace(lines[i])) {
				return false, false
			}
		}
	}
	input := trimZeroWidthSpace(strings.TrimSpace(strings.Join(lines[box:end], "\n")))
	empty = input == "❯" || claudeEffortSuggestion(strings.Join(raw[box:end], "\n"))
	return empty, true
}

func isClaudeRuleOrFooter(t string) bool {
	if isComposerBottomRule(t) || strings.HasPrefix(t, "──") || strings.HasSuffix(t, "──") ||
		strings.HasPrefix(t, "━━") || strings.HasSuffix(t, "━━") {
		return true
	}
	low := strings.ToLower(t)
	return strings.HasPrefix(t, "⏵") || strings.HasPrefix(t, "⏸") ||
		strings.HasPrefix(t, "◐") || strings.HasPrefix(t, "◑") ||
		strings.Contains(low, "? for shortcuts") ||
		strings.Contains(low, "shift+tab to cycle") ||
		strings.Contains(low, "bypass permissions") ||
		strings.Contains(low, "/effort") ||
		strings.Contains(low, "esc to interrupt") ||
		strings.Contains(low, "esc to cancel")
}

func isClaudeOutputLine(t string) bool {
	return strings.HasPrefix(t, "● ") || strings.HasPrefix(t, "⏺ ") ||
		strings.HasPrefix(t, "⎿") || strings.HasPrefix(t, "✻ ") ||
		strings.HasPrefix(t, "✶ ") || strings.HasPrefix(t, "■ ") ||
		strings.HasPrefix(t, "⚠ ")
}

func trimBorderCells(cells []screenRune) []screenRune {
	for len(cells) > 0 && cells[0].space {
		cells = cells[1:]
	}
	if len(cells) > 0 && cells[0].border {
		cells = cells[1:]
	}
	for len(cells) > 0 && cells[len(cells)-1].space {
		cells = cells[:len(cells)-1]
	}
	if len(cells) > 0 && cells[len(cells)-1].border {
		cells = cells[:len(cells)-1]
	}
	return cells
}

func allFadedCells(raw string, cells []screenRune) bool {
	for _, cell := range cells {
		if cell.space || trimZeroWidthSpace(raw[cell.start:cell.end]) == "" {
			continue
		}
		if !cell.dim && !cell.gray {
			return false
		}
	}
	return true
}

func isCodexFooterLine(t string) bool {
	if isComposerBottomRule(t) || strings.HasPrefix(t, "⚠") {
		return true
	}
	low := strings.ToLower(t)
	if strings.Contains(low, "? for shortcuts") ||
		strings.Contains(low, "for commands") ||
		strings.Contains(low, "⏎ send") ||
		strings.Contains(low, "⇧⏎ newline") ||
		strings.Contains(low, "← for agents") ||
		strings.Contains(low, "context left") ||
		strings.Contains(low, "background terminal running") ||
		strings.Contains(low, "background terminals running") ||
		strings.Contains(low, "shift+tab") ||
		strings.Contains(low, "tab to queue") ||
		strings.Contains(low, "esc to interrupt") ||
		strings.Contains(low, "f2 to view") {
		return true
	}
	return strings.Contains(t, "·") && (strings.Contains(low, "% left") || strings.Contains(low, "% used") || strings.Contains(low, "context"))
}

// codexHasContinuationDraft reports whether a Codex composer whose prompt line
// is empty or faded still holds non-faded continuation draft lines below it.
func codexHasContinuationDraft(lines []string, prompt int) bool {
	for _, raw := range lines[prompt+1:] {
		cells := parseScreenLine(raw)
		plain := plainScreenLine(raw, cells)
		t := trimZeroWidthSpace(strings.TrimSpace(plain))
		if t == "" || isCodexFooterLine(t) {
			return false
		}
		inner := trimBorderCells(cells)
		if trimZeroWidthSpace(strings.TrimSpace(plainScreenLine(raw, inner))) == "" {
			if strings.ContainsAny(t, "│┃|") {
				continue
			}
			return false
		}
		if !allFadedCells(raw, inner) {
			return true
		}
	}
	return false
}

// agyHasContinuationDraft reports whether a framed Agy composer whose prompt
// line is empty or faded still holds non-faded continuation draft lines.
func agyHasContinuationDraft(lines []string, prompt int) bool {
	if prompt == 0 || !isComposerTopRule(plainScreenLine(lines[prompt-1], parseScreenLine(lines[prompt-1]))) {
		return false
	}
	for _, raw := range lines[prompt+1:] {
		cells := parseScreenLine(raw)
		plain := plainScreenLine(raw, cells)
		t := trimZeroWidthSpace(strings.TrimSpace(plain))
		if isComposerBottomRule(t) {
			return false
		}
		inner := trimBorderCells(cells)
		if trimZeroWidthSpace(strings.TrimSpace(plainScreenLine(raw, inner))) == "" {
			continue
		}
		if !allFadedCells(raw, inner) {
			return true
		}
	}
	return false
}

func isAgyComposerFooter(t string) bool {
	low := strings.ToLower(t)
	return strings.Contains(low, "? for shortcuts") ||
		strings.Contains(low, "shift+tab to cycle") ||
		strings.Contains(low, agyQueueFooter)
}

func isAgyPickerHint(t string) bool {
	if dialogActionHintRe.MatchString(t) {
		return true
	}
	low := strings.ToLower(t)
	return strings.Contains(t, "↑/↓") || strings.Contains(t, "←/→") ||
		strings.Contains(low, "enter select") || strings.Contains(low, "enter confirm") ||
		strings.Contains(low, "esc cancel") || strings.Contains(low, "esc back")
}

func isAgyPickerHeader(plain string) bool {
	t := strings.TrimSpace(plain)
	if t == "" || len([]rune(t)) > 60 || strings.HasSuffix(t, ".") ||
		isClaudeOutputLine(t) || strings.HasPrefix(t, "• ") || isPromptLine(t) {
		return false
	}
	low := strings.ToLower(t)
	return strings.HasPrefix(low, "select ") ||
		strings.HasPrefix(low, "choose ") ||
		strings.HasPrefix(low, "switch ") ||
		strings.HasPrefix(low, "pick ") ||
		strings.HasPrefix(low, "选择") ||
		strings.HasPrefix(low, "切换")
}

func isAgyIndentedOption(plain string) bool {
	if !strings.HasPrefix(plain, "  ") && !strings.HasPrefix(plain, "\t") {
		return false
	}
	t := trimZeroWidthSpace(strings.TrimSpace(plain))
	if t == "" || isComposerTopRule(t) || isComposerBottomRule(t) || strings.ContainsAny(t, "│┃|") ||
		isClaudeOutputLine(t) || strings.HasPrefix(t, "• ") || isAgyPickerHint(t) || isAgyComposerFooter(t) {
		return false
	}
	return true
}

// agySelectionLine identifies non-blocked Agy picker items such as "> (current)"
// or "> Gemini 4 Neon (current)" using surrounding selection-menu context so
// real user drafts ending in "(current)" are never mistaken for a picker.
func agySelectionLine(lines []string, idx int, rowPlain, input string) bool {
	if input != "(current)" && !strings.HasSuffix(input, " (current)") {
		return false
	}
	if strings.ContainsAny(rowPlain, "│┃|") {
		return false
	}
	plainAt := func(i int) string {
		return plainScreenLine(lines[i], parseScreenLine(lines[i]))
	}
	if idx > 0 && isComposerTopRule(plainAt(idx-1)) {
		return false
	}
	if idx+1 < len(lines) && isComposerBottomRule(plainAt(idx+1)) {
		return false
	}
	hasPickerHint := false
	hasBottomRule := false
	for i := idx + 1; i < len(lines); i++ {
		t := strings.TrimSpace(plainAt(i))
		if isAgyComposerFooter(t) {
			return false
		}
		if isComposerBottomRule(t) {
			hasBottomRule = true
		}
		if isAgyPickerHint(t) {
			hasPickerHint = true
		}
	}
	hasSiblingOption := (idx > 0 && isAgyIndentedOption(plainAt(idx-1))) ||
		(idx+1 < len(lines) && isAgyIndentedOption(plainAt(idx+1)))
	hasPickerHeader := false
	for i := idx - 1; i >= 0 && i >= idx-8; i-- {
		p := plainAt(i)
		if isAgyPickerHeader(p) {
			hasPickerHeader = true
			break
		}
		if !isAgyIndentedOption(p) {
			break
		}
	}
	if hasBottomRule && !hasPickerHint {
		return false
	}
	return hasPickerHint || (hasSiblingOption && hasPickerHeader)
}

// Agy can render the mode hint without ANSI styling. Match its stable
// mode label and shortcut, including when the composer wraps between rules.
func agyModeHint(lines []string, prompt int, row string) bool {
	const shortcut = " (shift+tab to cycle)"
	input := strings.TrimSpace(strings.Trim(row, " │┃|"))
	if !(strings.HasPrefix(input, "> Plan mode:") || strings.HasPrefix(input, "> Auto mode:") ||
		strings.HasPrefix(input, "> Accept-edits mode:") || strings.HasPrefix(input, "> Best-of-N mode:")) {
		return false
	}
	if prompt == 0 {
		return strings.HasSuffix(input, shortcut)
	}
	top := strings.TrimSpace(plainClaudeEffort(lines[prompt-1]))
	if top == "" || strings.Trim(top, "─╭╮") != "" {
		return strings.HasSuffix(input, shortcut)
	}
	wrapped := input
	for _, raw := range lines[prompt+1:] {
		part := strings.TrimSpace(plainClaudeEffort(raw))
		if part != "" && strings.Trim(part, "─╰╯") == "" {
			return strings.HasSuffix(strings.Join(strings.Fields(wrapped), " "), shortcut)
		}
		wrapped += " " + strings.TrimSpace(strings.Trim(part, " │┃|"))
	}
	return false
}

// emptyWorkerInputCells reports whether the cells after a prompt glyph hold no
// typed draft: only spaces, dim/gray placeholder text, or a single leading
// inverse cursor cell on a space or at the start of faded placeholder text.
func emptyWorkerInputCells(raw string, cells []screenRune) bool {
	var cursor, hasFaded, needsFaded bool
	for i, cell := range cells {
		blank := cell.space || trimZeroWidthSpace(raw[cell.start:cell.end]) == ""
		faded := cell.dim || cell.gray
		if cell.inverse {
			if cursor || hasFaded || (i+1 < len(cells) && cells[i+1].inverse) {
				return false
			}
			cursor = true
			needsFaded = !blank && !faded
			continue
		}
		if !blank {
			if !faded {
				return false
			}
			hasFaded = true
			needsFaded = false
		}
	}
	return !needsFaded
}
