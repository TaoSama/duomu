package collie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	leaderActivationWindow       = 45 * time.Second
	leaderReadyWindow            = 2 * time.Minute
	leaderUncertainRecheckEvery  = 5 * time.Second
	leaderUncertainRecheckWindow = 5 * time.Minute
)

func (sp *Super) tickLeaders(ctx context.Context) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("Leader tick panic: %v", recovered)
		}
	}()

	sp.mu.Lock()
	defer sp.mu.Unlock()
	active := false
	for _, run := range sp.leaders.runs {
		if !leaderTerminal(run.State) {
			active = true
			break
		}
	}
	if !active {
		return
	}
	sp.tickLeaderDecisionsLocked()
	sp.tickLeaderProgressLocked(ctx)
	sp.tickLeaderOpsLocked(ctx)
	for id, run := range sp.leaders.runs {
		root := sp.leaders.runs[run.RootID]
		if run.Parent != "" && root.State == "stopping" && run.State != "stopped" && run.State != "stopping" {
			run.State = "stopping"
			if err := sp.saveLeaderLocked(&run, nil); err != nil {
				log.Printf("record cascading stop for Leader %s: %v", run.ID, err)
				continue
			}
		}
		if run.State == "stopping" && run.Parent == "" && sp.leaderHasChildrenLocked(run.ID) {
			continue
		}
		if sp.leaders.busy[id] {
			continue
		}
		switch run.State {
		case "creating", "booting", "ready", "activating", "stopping", "cleanup":
			sp.leaders.busy[id] = true
			go sp.advanceLeader(ctx, run)
		case "uncertain":
			now := time.Now()
			if !sp.leaderRecheckDueLocked(run, now) {
				continue
			}
			if sp.leaders.recheckAt == nil {
				sp.leaders.recheckAt = map[string]time.Time{}
			}
			sp.leaders.recheckAt[id] = now.Add(leaderUncertainRecheckEvery)
			sp.leaders.busy[id] = true
			go sp.advanceLeader(ctx, run)
		}
	}
}

func (sp *Super) leaderRecheckDueLocked(run leaderRun, now time.Time) bool {
	if run.State != "uncertain" || run.Pane == "" || !leaderHasScreenReceipt(run.Primitive) {
		return false
	}
	if !leaderUncertainWithinWindow(run, now) {
		delete(sp.leaders.recheckAt, run.ID)
		return false
	}
	next := sp.leaders.recheckAt[run.ID]
	return next.IsZero() || !now.Before(next)
}

func leaderUncertainWithinWindow(run leaderRun, now time.Time) bool {
	return !run.SentAt.IsZero() && now.Sub(run.SentAt) <= leaderUncertainRecheckWindow
}

func (sp *Super) advanceLeader(ctx context.Context, run leaderRun) {
	defer sp.releaseLeaderIO(run.ID)
	ctx, cancel := context.WithTimeout(ctx, workerLaunchWait)
	defer cancel()
	switch run.State {
	case "creating":
		sp.launchLeader(ctx, run)
	case "booting":
		sp.recoverLeaderWorkspace(ctx, run)
	case "ready":
		sp.activateLeader(ctx, run)
	case "activating", "uncertain":
		sp.reconcileLeader(ctx, run)
	case "stopping":
		sp.closeLeader(ctx, run)
	case "cleanup":
		sp.cleanFailedLeader(ctx, run)
	}
}

// A concurrent stop wins over late I/O. Keep the coordinates returned by the
// launch so that the stop can be retried after a tunnel or Hub restart.
func (sp *Super) updateLeader(run leaderRun, request, state string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	current := sp.leaders.runs[run.ID]
	run.Progress = current.Progress
	if run.Primitive == "/ultracode" && len(current.Progress.Runs) != 0 && run.State == "uncertain" {
		return true
	}
	run.Deadline, run.Decision, run.DecisionType, run.DecisionFrom, run.Report = current.Deadline, current.Decision, current.DecisionType, current.DecisionFrom, current.Report
	if current.State == "waiting_human" {
		if run.State != "waiting_human" {
			run.DecisionFrom = run.State
		}
		run.State = current.State
	} else if current.State == "completed" && run.State != "stopping" && run.State != "stopped" {
		run.State = current.State
	}
	if current.State == "stopping" && run.State != "stopped" {
		current.Pane, current.Workspace = run.Pane, run.Workspace
		run = current
	}
	op := &leaderOp{Actor: run.ID, Request: request, Action: request, State: state, Receipt: run.Evidence}
	if err := sp.saveLeaderLocked(&run, op); err != nil {
		log.Printf("save Leader %s: %v", run.ID, err)
		return false
	}
	return run.State != "stopping"
}

func (sp *Super) launchLeader(ctx context.Context, run leaderRun) {
	s := sp.s
	var alias *LauncherAlias
	var err error
	if run.Alias != "" {
		alias, err = s.aliasOn(ctx, run.Machine, run.Alias, run.Kind)
		if err != nil {
			run.State, run.Evidence = "failed", leaderLaunchError(err)
			sp.updateLeader(run, "launch", "refused")
			return
		}
	}
	run.State, run.LaunchAt = "booting", time.Now()
	token := randomToken()
	run.CapabilityHash = hashToken(token)
	if run.Primitive == "/ultracode" {
		run.NativeSession = uuid.NewString()
	}
	if !sp.updateLeader(run, "launch", "sending") {
		return
	}
	args := sp.leaderLaunchArgs(run)
	if run.NativeSession != "" {
		args = append(args, "--session-id", run.NativeSession)
	}
	env := map[string]string{leaderCapabilityEnv: run.ID + "." + token}
	if run.Machine == "" {
		env["COLLIE_HOME"] = sp.dir
	}
	run.Pane, run.Workspace, err = s.startAgentWithEnv(ctx, run.Machine, run.Kind, run.Name, run.Cwd, run.Name, alias, args, env)
	if err != nil {
		var he *HerdrError
		if errors.As(err, &he) && he.Code == "agent_not_ready" && run.Pane != "" {
			run.State, run.ReadyAt = "ready", time.Now()
			sp.updateLeader(run, "launch", "confirmed")
		} else {
			run.Evidence = leaderLaunchError(err)
			if run.Workspace != "" {
				sp.cleanFailedLeader(ctx, run)
			} else if he != nil && he.Code != "machine_offline" {
				run.State = "failed"
				sp.updateLeader(run, "launch", "refused")
			} else {
				sp.updateLeader(run, "launch", "uncertain")
			}
		}
		return
	}
	run.State, run.ReadyAt = "ready", time.Now()
	s.herdr.RememberRun(run.Pane, aliasModel(alias, run.Model), run.Effort)
	sp.updateLeader(run, "launch", "confirmed")
}

func (sp *Super) cleanFailedLeader(ctx context.Context, run leaderRun) {
	run.State = "cleanup"
	if run.Workspace == "" || sp.closeWorkspace(ctx, run.Workspace) {
		run.State, run.Pane, run.Workspace = "failed", "", ""
	}
	sp.updateLeader(run, "launch", "refused")
}

func (sp *Super) findLeaderWorkspace(ctx context.Context, run leaderRun) (string, error) {
	var result struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	m, err := sp.s.herdr.machine(run.Machine)
	if err != nil {
		return "", err
	}
	raw, err := m.conn.call(ctx, "workspace.list", nil)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	for _, workspace := range result.Workspaces {
		id := join(workspace.ID, run.Machine)
		if workspace.Label == run.Name {
			return id, nil
		}
		if id == run.Workspace && run.Pane != "" {
			var info struct{ Agent Agent }
			if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": run.Pane}, &info); err == nil && deref(info.Agent.Name) == run.Name {
				return id, nil
			}
		}
	}
	for _, workspace := range result.Workspaces {
		if join(workspace.ID, run.Machine) == run.Workspace {
			return "", fmt.Errorf("workspace still exists with a different identity")
		}
	}
	return "", nil
}

func (sp *Super) recoverLeaderWorkspace(ctx context.Context, run leaderRun) {
	ws, err := sp.findLeaderWorkspace(ctx, run)
	if err != nil || ws == "" && !run.LaunchAt.IsZero() && time.Since(run.LaunchAt) < workerLaunchWait {
		return
	}
	run.Workspace = ws
	run.State = "uncertain"
	if ws != "" {
		pane := sp.s.herdr.paneOfName(ctx, run.Name)
		if pane != "" && machineOf(pane) == run.Machine {
			if current, err := sp.s.herdr.Pane(ctx, pane); err == nil && current.WorkspaceID == ws {
				run.Pane, run.State = pane, "ready"
			}
		}
	}
	if run.State == "ready" {
		run.ReadyAt = time.Now()
		sp.updateLeader(run, "launch", "confirmed")
	} else if ws != "" {
		if run.Evidence == "" {
			run.Evidence = "无法恢复启动中的会话"
		}
		sp.cleanFailedLeader(ctx, run)
	} else {
		run.State = "failed"
		if run.Evidence == "" {
			run.Evidence = "启动结果待核实"
		}
		sp.updateLeader(run, "launch", "refused")
	}
}

func (sp *Super) closeLeader(ctx context.Context, run leaderRun) {
	ws, err := sp.findLeaderWorkspace(ctx, run)
	if err != nil || ws == "" && run.Workspace == "" && run.Pane == "" && !run.LaunchAt.IsZero() && time.Since(run.LaunchAt) < workerLaunchWait {
		return
	}
	evidence := ""
	if run.Primitive == "/loop" && !run.SentAt.IsZero() && ws != "" {
		var ready bool
		ready, evidence = sp.stopLeaderLoop(ctx, run)
		if !ready {
			return
		}
	}
	if ws != "" && !sp.closeWorkspace(ctx, ws) {
		return
	}
	run.State, run.Pane, run.Workspace = "stopped", "", ""
	run.Evidence = evidence
	sp.updateLeader(run, "stop", "confirmed")
}

func leaderEmptyInput(screen, kind string) bool {
	empty, found := workerInputState(screen, kind)
	return found && empty
}

func (h *Herdr) leaderEmptyInput(ctx context.Context, pane, kind string) bool {
	res, err := h.Read(ctx, pane, "visible", "ansi", 0)
	if err != nil {
		return false
	}
	return leaderEmptyInput(res.Text, kind)
}

func (sp *Super) activateLeader(ctx context.Context, run leaderRun) {
	h := sp.s.herdr
	look, screen, ok := h.lookPrompt(ctx, run.Pane, "")
	if !ok || (look.status != "idle" && look.status != "done") || !h.leaderEmptyInput(ctx, run.Pane, run.Kind) || h.ScreenAsks(ctx, run.Pane) {
		readyAt := run.ReadyAt
		if readyAt.IsZero() {
			readyAt = run.Created
		}
		if !readyAt.IsZero() && time.Since(readyAt) >= leaderReadyWindow {
			run.Evidence = "等候会话输入超时，请检查登录、目录信任或权限提示"
			sp.cleanFailedLeader(ctx, run)
		}
		return
	}
	run.State, run.SentAt = "activating", time.Now()
	run.NativeEvidence = leaderNativeEvidence(run, screen)
	if !sp.updateLeader(run, "native", "sending") {
		return
	}
	var receipt deliveryReceipt
	// Receipt mode only confirms the submission or presses Enter on a pending
	// draft. It never repeats a possibly registered goal or timer.
	if run.Parent != "" {
		if err := h.prompt(ctx, run.Pane, run.Native, "", &receipt); err == nil {
			run.State, run.Evidence = "running", "任务已送进会话"
			sp.updateLeader(run, "native", "confirmed")
		} else {
			run.State, run.Evidence = "uncertain", "待核实任务是否送达"
			sp.updateLeader(run, "native", "uncertain")
		}
		return
	}
	err := h.prompt(ctx, run.Pane, run.Native, "", &receipt)
	if err != nil {
		log.Printf("Leader %s native submission: %v", run.ID, err)
	}
	sp.reconcileLeader(ctx, run)
}

const (
	leaderReceiptPrefix       = `(?im)^[\s\x{00A0}]*[●•✓✔⏺⎿○]?[\s\x{00A0}]*`
	leaderCronExpression      = `[0-9*,/-]+(?:[ \t]+[0-9*,/-]+){4}`
	leaderLoopSchedulePattern = `(?:(?:every[ \t]+(?:[0-9]+[ \t]+)?(?:minute|minutes|hour|hours|day|days|monday|tuesday|wednesday|thursday|friday|saturday|sunday|weekday|weekdays)|weekdays)\b[^)\n]*|` + leaderCronExpression + `)`
)

var leaderGoalReceipt = regexp.MustCompile(leaderReceiptPrefix + `(?:goal (?:set|created|started|updated)(?::[ \t]*\S.*$|[ \t]*[.!]?[ \t]*$)|goal active objective:[ \t]*\S.*$|goal active[ \t]*[.!]?[ \t]*$|goal achieved(?:[ \t]*\([^)]*\).*)?$|new goal:[ \t]*\S.*$)`)

// Each loop receipt shape validates the id and the text allowed after it. In
// particular, failure sentences often begin with "Scheduled job ..." and must
// not be parsed as an id followed by arbitrary prose. Claude's modern receipt
// has an eight-hex id and a real schedule in parentheses; legacy task/job ids
// have separate terminal and created/registered forms. Antigravity includes
// the task prompt after the cron expression, where error words are valid.
const (
	leaderLegacyLoopIDPattern   = `(#?[a-z0-9][a-z0-9_-]*)`
	leaderLegacyLoopCreatedTail = `[ \t]+(?:created|registered)[ \t]*[.!]?[ \t]*$`
)

var (
	leaderScheduledLoopReceipt = regexp.MustCompile(leaderReceiptPrefix + `scheduled (?:recurring[ \t]+)?(?:task|job) ` + leaderLegacyLoopIDPattern + `(?:[ \t]*[.!]?[ \t]*$|` + leaderLegacyLoopCreatedTail + `)`)
	leaderCronLoopReceipt      = regexp.MustCompile(leaderReceiptPrefix + `cron (?:task|job) ` + leaderLegacyLoopIDPattern + leaderLegacyLoopCreatedTail)
)

var leaderLegacyLoopReceipts = []*regexp.Regexp{leaderScheduledLoopReceipt, leaderCronLoopReceipt}

var leaderLoopReceipts = []*regexp.Regexp{
	regexp.MustCompile(leaderReceiptPrefix + `scheduled (?:(?:recurring[ \t]+)?(?:job|task)[ \t]+)?[0-9a-f]{8}[ \t]*\(` + leaderLoopSchedulePattern + `\).*$`),
	regexp.MustCompile(leaderReceiptPrefix + `scheduling [0-9]+ cron \(` + leaderCronExpression + `(?::[^)\n]*)?\).*$`),
}

var leaderLoopFailureIDs = map[string]bool{
	"failed": true, "failure": true, "error": true, "invalid": true,
	"unable": true, "not": true,
}

func leaderHasScreenReceipt(primitive string) bool {
	_, supported := leaderScreenEvidence(primitive, "")
	return supported
}

func leaderNativeEvidence(run leaderRun, screen string) int {
	count, _ := leaderScreenEvidence(run.Primitive, screen)
	return count
}

func leaderLegacyLoopID(line string) (string, bool) {
	for _, receipt := range leaderLegacyLoopReceipts {
		if match := receipt.FindStringSubmatch(line); match != nil {
			return strings.TrimPrefix(strings.ToLower(match[1]), "#"), true
		}
	}
	return "", false
}

func leaderScreenEvidence(primitive, screen string) (int, bool) {
	switch primitive {
	case "/goal":
		return len(leaderGoalReceipt.FindAllStringIndex(screen, -1)) + strings.Count(screen, "◎ /goal active"), true
	case "/loop":
		count := 0
		for _, line := range splitScreenLines(screen) {
			if id, ok := leaderLegacyLoopID(line); ok {
				if !leaderLoopFailureIDs[id] {
					count++
				}
				continue
			}
			for _, receipt := range leaderLoopReceipts {
				if receipt.MatchString(line) {
					count++
					break
				}
			}
		}
		return count, true
	}
	return 0, false
}

func (sp *Super) reconcileLeader(ctx context.Context, run leaderRun) {
	if run.State == "uncertain" {
		if !leaderUncertainWithinWindow(run, time.Now()) {
			return
		}
		// A stalled read must not hold the pane busy past the bounded recheck
		// window. reconcileLeaderRead also checks after the read for a reply
		// that wins the race with the deadline but arrives too late.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, run.SentAt.Add(leaderUncertainRecheckWindow))
		defer cancel()
		if ctx.Err() != nil {
			return
		}
	}
	var screen string
	var ok bool
	if run.State == "uncertain" {
		// Rechecking only needs the terminal text; skip agent.get and prompt
		// parsing that lookPrompt performs for command submission.
		res, err := sp.s.herdr.Read(ctx, run.Pane, "recent", "text", promptReadLines)
		screen, ok = res.Text, err == nil
	} else {
		_, screen, ok = sp.s.herdr.lookPrompt(ctx, run.Pane, "")
	}
	sp.reconcileLeaderRead(ctx, run, ok, screen)
}

func (sp *Super) reconcileLeaderRead(ctx context.Context, run leaderRun, ok bool, screen string) {
	if run.State == "uncertain" && (ctx.Err() != nil || !leaderUncertainWithinWindow(run, time.Now())) {
		return
	}
	if ok && leaderNativeEvidence(run, screen) > run.NativeEvidence {
		run.State, run.Evidence = "running", "已收到原生回执"
		sp.updateLeader(run, "native", "confirmed")
		return
	}
	// Uncertain runs are only re-read for a late receipt. Repeatedly saving the
	// same timeout would write an operation and notify subscribers every tick.
	if run.State == "uncertain" {
		return
	}
	if time.Since(run.SentAt) >= leaderActivationWindow {
		run.State, run.Evidence = "uncertain", "待核实原生命令是否生效"
		sp.updateLeader(run, "native", "uncertain")
	}
}
