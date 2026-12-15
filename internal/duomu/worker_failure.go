package duomu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
)

type launchFailure struct {
	Category string `json:"category"`
	Title    string `json:"title"`
	Next     string `json:"next"`
}

type workerLaunchError struct {
	launchFailure
	cause error
	tail  string
}

func (e *workerLaunchError) Error() string {
	text := e.Title + "。 " + e.Next
	if e.cause != nil {
		text += "\n" + e.cause.Error()
	}
	if e.tail != "" {
		text += "\nTerminal:\n" + e.tail
	}
	return text
}

func (e *workerLaunchError) Unwrap() error { return e.cause }

// Restart-recovery outcomes are reconciliation results rather than CLI launch
// failures. They carry sentinels so classifyLaunch can report retry instead of
// the generic unknown bucket, while Error() keeps the concrete reason text.
var (
	errWorkerRestartLost     = errors.New("worker pane lost across hub restart")
	errWorkerRestartConflict = errors.New("worker pane conflict across hub restart")
)

type restartRecoveryError struct {
	sentinel error
	reason   string
}

func (e *restartRecoveryError) Error() string { return e.reason }
func (e *restartRecoveryError) Unwrap() error { return e.sentinel }

func restartLostError(reason string) error {
	return &restartRecoveryError{sentinel: errWorkerRestartLost, reason: reason}
}

func restartConflictError(reason string) error {
	return &restartRecoveryError{sentinel: errWorkerRestartConflict, reason: reason}
}

var (
	loginLaunchLine   = regexp.MustCompile(`(?i)^(?:(?:not logged in|invalid api key) · please run /login|you are not logged into antigravity\.?|(?:error: )?(?:your refresh token (?:was already used|has expired)|your access token could not be refreshed(?: because (?:your refresh token (?:was already used|has expired|was revoked)|you have since logged out)|\. please log out and sign in again))\b)`)
	configLaunchLine  = regexp.MustCompile(`(?i)^(?:error: (?:unknown option |unexpected argument |(?:failed to load|error loading) (?:the )?config(?:uration)?\b|model provider .+ not found|account/\S+/read failed: this chat uses model provider .+ no longer configured)|flags provided but not defined: |no conversation found with session ID: )`)
	missingLaunchLine = regexp.MustCompile(`(?i)^(?:\S+: (?:line \d+: )?command not found: \S+|\S+: (?:line \d+: )?(?:\S+: )?\S+: command not found|(?:\S+: )?未找到命令：[ \t]*\S+|error: missing optional dependency @openai/codex-)`)
)

func classifyLaunch(err error, pane, tail string) *workerLaunchError {
	e := &workerLaunchError{cause: err, tail: tail}
	var herdr *HerdrError
	var network net.Error
	var known *workerLaunchError
	switch {
	case errors.As(err, &known):
		return known
	case errors.Is(err, errWorkerRestartConflict):
		e.Category = "retry"
		e.Title = "Hub 重启后窗格归属冲突，可以重试"
		e.Next = "该窗格疑似属于其他会话或重启前的旧任务；确认目标电脑上没有其他任务占用同一窗格后重新派发，仍冲突时先在终端核对窗格内容。"
		return e
	case errors.Is(err, errWorkerRestartLost):
		e.Category = "retry"
		e.Title = "Hub 重启后启动窗格丢失，可以重试"
		e.Next = "目标电脑或 herdr 可能在重启期间断开；确认节点在线、herdr 正常后重新派发，Duomu 会重新创建窗格。"
		return e
	case errors.As(err, &herdr) && herdr.Code == "machine_offline":
		e.Category = "retry"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed), errors.Is(err, syscall.EPIPE),
		errors.Is(err, yamux.ErrSessionShutdown), errors.Is(err, yamux.ErrStreamClosed), errors.Is(err, yamux.ErrConnectionReset),
		errors.Is(err, yamux.ErrConnectionWriteTimeout), errors.As(err, &network) && network.Timeout():
		e.Category = "retry"
	case nameTaken(err):
		e.Category = "configuration"
	}
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.Trim(strings.TrimSpace(lines[i]), "│┃⎿ ")
		switch {
		case loginLaunchLine.MatchString(line):
			e.Category = "login"
		case configLaunchLine.MatchString(line):
			e.Category = "configuration"
		case missingLaunchLine.MatchString(line):
			e.Category = "unavailable"
		default:
			continue
		}
		break
	}
	e.launchFailure = launchAdvice(e.Category, pane)
	return e
}

func launchAdvice(category, pane string) launchFailure {
	switch category {
	case "login":
		return launchFailure{category, "需要重新登录", "在启动会话的电脑上登录该 CLI，完成后重新派发任务。"}
	case "configuration":
		return launchFailure{category, "启动配置或参数有误", "按终端提示修正配置、启动参数或会话 ID，再重新派发任务。"}
	case "unavailable":
		return launchFailure{category, "CLI 程序不可用", "在启动会话的电脑上检查 CLI 安装和 PATH，或换一台已安装该 CLI 的电脑。"}
	case "retry":
		return launchFailure{category, "启动暂时失败，可以重试", "确认目标电脑和 herdr 已恢复连接，再重试派发。"}
	case "capacity":
		return launchFailure{category, "目标电脑并发或资源已达上限", "先停止闲置会话、等待自动休眠，或换一台有余量的电脑后再派发。"}
	default:
		if pane == "" {
			return launchFailure{"unknown", "启动失败，原因待核对", "请让 Router 检查启动错误详情，确认原因后再处理。"}
		}
		return launchFailure{"unknown", "启动失败，原因待核对", "请让 Router 检查原会话和终端输出，确认原因后再处理。"}
	}
}

func launchError(category string, err error) *workerLaunchError {
	return &workerLaunchError{launchFailure: launchAdvice(category, ""), cause: err}
}

func workerLaunchDetailText(name, pane string, failure *workerLaunchError) string {
	return fmt.Sprintf("worker %s failed to start (category: %s; pane: %s; details: collie show %s)\n%s",
		name, failure.Category, pane, name, failure.Error())
}

// recordLaunchFailureLocked pins the event to the original pane, even if a
// later worker reuses the same name.
func (sp *Super) recordLaunchFailureLocked(w *Worker, failure *workerLaunchError, announce bool) string {
	now := time.Now()
	w.markEnded(now)
	w.Status, w.Note = "failed", failure.Error()
	sp.onWorkerEndedLocked(w, now)
	if announce {
		text := fmt.Sprintf("%s · %s。 %s", w.Name, failure.Title, failure.Next)
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "event", Thread: w.Thread, Text: text,
			At: now, Ref: w.Name, Tone: "error", PaneID: w.PaneID, Failure: &failure.launchFailure,
		})
	} else {
		sp.changed()
	}
	return workerLaunchDetailText(w.Name, w.PaneID, failure)
}

func launchErrorResponse(message string, err error, pane string) map[string]any {
	response := map[string]any{"error": message}
	var failure *workerLaunchError
	if errors.As(err, &failure) {
		response["launch_failure"] = failure.launchFailure
	}
	if pane != "" {
		response["pane_id"] = pane
	}
	return response
}

// Herdr can drop the agent name when the process exits, even though the pane
// is still there. Only probe panes whose workers never completed a turn.
func (sp *Super) findAbandonedLaunchPanes(ctx context.Context, settled map[string]*Worker, live map[string]liveAgent, answered map[string]bool) map[string]bool {
	type candidate struct{ name, pane string }
	var candidates []candidate
	sp.mu.Lock()
	for name, w := range settled {
		if _, ok := live[name]; !ok && !w.Ended && w.PaneID != "" && answered[w.Machine] &&
			w.CompletionSeq == 0 && w.ReportAt.IsZero() {
			candidates = append(candidates, candidate{name, w.PaneID})
		}
	}
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, tickListWait)
	defer cancel()
	type probe struct {
		candidate
		shell bool
	}
	var checks sync.WaitGroup
	results := make(chan probe, len(candidates))
	for _, c := range candidates {
		checks.Go(func() {
			p, err := sp.s.herdr.Pane(ctx, c.pane)
			var he *HerdrError
			switch {
			case err == nil && p.Agent == nil:
				results <- probe{candidate: c, shell: true}
			case err != nil && !(errors.As(err, &he) && he.Code == "pane_not_found"):
				results <- probe{candidate: c}
			}
		})
	}
	checks.Wait()
	close(results)
	unconfirmed := make(map[string]bool)
	for result := range results {
		if result.shell {
			live[result.name] = liveAgent{Pane: result.pane}
		} else {
			unconfirmed[result.name] = true
		}
	}
	return unconfirmed
}

const (
	shellCleanupPending = "pending"
	shellCleanupDone    = "done"
)

// An unpublished launch keeps its workspace ID (with empty PaneID) until its
// root pane is closed. A retryable launch failure sets ShellCleanup="pending"
// to reclaim either a recorded failed-launch shell via closeFailedLaunchShell
// or an unrecorded workspace.create orphan via workspace.list once the machine
// answers again. An ended worker that still holds its pane (leftoverPane) is
// closed through the guarded stop; ShellCleanup="done" marks one kept because
// it is in use, or a gone worker's pane that is no longer there.
func (w *Worker) launchCleanupPending() bool {
	if w.launching || !w.Ended || (!w.Stopped && w.Status != "failed") {
		return false
	}
	return (w.PaneID == "" && w.WorkspaceID != "") || w.ShellCleanup == shellCleanupPending
}

// leftoverPane: an ended worker nobody stopped still records a pane no one
// has tried to close: a failed launch, a CLI that exited before its first
// report (failed), or one that exited after it (gone). Unlike
// launchCleanupPending it does not hold the name: resume and respawn go on.
func (w *Worker) leftoverPane() bool {
	return !w.launching && w.Ended && !w.Stopped && !w.BotAgentRetiring &&
		(w.Status == "failed" || w.Status == "gone") && w.ShellCleanup == "" && w.PaneID != ""
}

func (w *Worker) cleanupDue() bool { return w.launchCleanupPending() || w.leftoverPane() }

func (sp *Super) finishLaunchCleanup(ctx context.Context, answered map[string]bool) {
	sp.mu.Lock()
	var pending []*Worker
	var goneOn []string // machines holding a gone worker's leftover pane
	for _, w := range sp.st.Workers {
		if w.cleanupDue() && answered[w.Machine] {
			pending = append(pending, w)
			if w.Status == "gone" && w.leftoverPane() && !slices.Contains(goneOn, machineOf(w.PaneID)) {
				goneOn = append(goneOn, machineOf(w.PaneID))
			}
		}
	}
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, tickListWait)
	defer cancel()
	// A gone worker keeps its pane ID so a herdr restart can bring it back:
	// only a pane still listed as a bare shell is a leftover to close.
	listedPanes, listedAnswered := map[string]Pane{}, map[string]bool{}
	if len(goneOn) > 0 {
		panes, ans, err := sp.s.herdr.PanesListed(ctx, goneOn...)
		if err != nil {
			log.Printf("list panes for gone workers: %v", err)
		}
		for _, p := range panes {
			listedPanes[p.ID] = p
		}
		listedAnswered = ans
	}
	for _, w := range pending {
		sp.mu.Lock()
		createdAt := w.CreatedAt
		if _, ok := sp.workerMatchesGenerationLocked(w.Name, w, createdAt); !ok || !w.cleanupDue() || w.stopping {
			sp.mu.Unlock()
			continue
		}
		w.stopping = true
		snapshot := *w
		sp.mu.Unlock()

		if !sp.workerMatchesGeneration(snapshot.Name, w, createdAt) {
			sp.mu.Lock()
			w.stopping = false
			sp.mu.Unlock()
			continue
		}
		var err error
		keepPane, skip := false, false
		switch {
		case snapshot.ShellCleanup == shellCleanupPending && (snapshot.PaneID != "" || snapshot.WorkspaceID != ""):
			targetPane := cmp.Or(snapshot.PaneID, joinRootPane(snapshot.WorkspaceID))
			err = sp.s.closeFailedLaunchShell(ctx, targetPane, snapshot.Name, snapshot.InstanceID)
			if isWorkerPaneInUse(err) {
				log.Printf("preserve failed launch pane %s on reconnect: %v", snapshot.Name, err)
				err = nil
				keepPane = true
			}
		case snapshot.ShellCleanup == shellCleanupPending:
			err = sp.cleanupOrphanFailedWorkspace(ctx, snapshot)
		case snapshot.leftoverPane():
			if snapshot.Status == "gone" {
				p, ok := listedPanes[snapshot.PaneID]
				if !listedAnswered[machineOf(snapshot.PaneID)] || (ok && p.Agent != nil) {
					skip = true // unknown yet, or the agent is back: the tick revives it
					break
				}
				if !ok {
					keepPane = true // nothing to close; keep the ID for a herdr restore
					break
				}
			}
			_, err = sp.s.stopWorkerSessionGuarded(ctx, snapshot, func() bool {
				return sp.workerMatchesGeneration(snapshot.Name, w, createdAt)
			})
			if isWorkerPaneInUse(err) {
				log.Printf("preserve leftover worker pane %s: %v", snapshot.Name, err)
				err = nil
				keepPane = true
			}
		case snapshot.PaneID == "" && snapshot.WorkspaceID != "":
			err = sp.s.herdr.closeUnpublishedWorkerPane(ctx, snapshot)
		}
		sp.mu.Lock()
		w.stopping = false
		if skip {
			sp.mu.Unlock()
			continue
		}
		if err != nil {
			log.Printf("clean up worker launch %s: %v", w.Name, err)
		} else if cur, ok := sp.workerMatchesGenerationLocked(snapshot.Name, w, createdAt); ok {
			if !keepPane {
				cur.PaneID = ""
				cur.WorkspaceID = ""
			}
			if cur.ShellCleanup == shellCleanupPending || (keepPane && cur.leftoverPane()) {
				cur.ShellCleanup = shellCleanupDone
			}
			sp.changed()
		}
		sp.mu.Unlock()
	}
}

func (sp *Super) cleanupOrphanFailedWorkspace(ctx context.Context, w Worker) error {
	wsList, answered, err := sp.s.herdr.WorkspacesListed(ctx, w.Machine)
	if err != nil {
		return err
	}
	if !answered[w.Machine] {
		return fmt.Errorf("machine %q did not answer workspace.list", w.Machine)
	}
	sp.mu.Lock()
	ownedWS := make(map[string]bool, len(sp.st.Workers))
	for _, other := range sp.st.Workers {
		if other == nil {
			continue
		}
		if other.WorkspaceID != "" {
			ownedWS[other.WorkspaceID] = true
		}
		if local, m := split(other.PaneID); local != "" {
			if wsID, _, ok := strings.Cut(local, ":"); ok && wsID != "" {
				ownedWS[join(wsID, m)] = true
			}
		}
	}
	sp.mu.Unlock()

	for _, ws := range wsList {
		if machineOf(ws.ID) != w.Machine || ws.Label != w.Name || ws.PaneCount != 1 || ws.AgentStatus != "unknown" || ws.Focused || ownedWS[ws.ID] {
			continue
		}
		pane := joinRootPane(ws.ID)
		if pane == "" {
			continue
		}
		res, err := sp.s.herdr.Read(ctx, pane, "visible", "ansi", 0)
		if notFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read orphan pane %s: %w", pane, err)
		}
		if !restoredShellPrompt.MatchString(strings.TrimSpace(plainClaudeEffort(res.Text))) {
			continue
		}
		if err := sp.s.closeFailedLaunchShell(ctx, pane, w.Name, w.InstanceID); err != nil {
			if isWorkerPaneInUse(err) {
				continue
			}
			return err
		}
	}
	return nil
}
