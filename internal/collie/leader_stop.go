package collie

import (
	"context"
	"log"
	"regexp"
	"strings"
	"time"
)

const (
	leaderStopCheckPending = "等待确认原生计划已经取消"
	leaderStopUnconfirmed  = "会话已关闭，原生计划取消结果待核实"
	leaderStopWindow       = time.Minute
	leaderStopRetry        = 10 * time.Second
)

var leaderLoopCancelled = regexp.MustCompile(`(?im)^\s*[●•✓✔⏺⎿]?\s*(?:pending wakeup cancelled|no (?:active )?scheduled (?:tasks|jobs)|no (?:active )?cron (?:tasks|jobs))\s*[.!]?\s*$`)

func (sp *Super) stopLeaderLoop(ctx context.Context, run leaderRun) (closePane bool, evidence string) {
	h := sp.s.herdr
	look, screen, ok := h.lookPrompt(ctx, run.Pane, "")
	if ok && leaderLoopCancelled.MatchString(screen) && h.leaderEmptyInput(ctx, run.Pane, run.Kind) {
		return true, ""
	}
	now := time.Now()
	if !run.CancelStarted.IsZero() && now.Sub(run.CancelStarted) >= leaderStopWindow {
		return true, leaderStopUnconfirmed
	}
	if run.CancelStarted.IsZero() {
		run.CancelStarted = now
		// An older record may have marked an unsuccessful send as sent.
		run.CancelSent = false
		if !sp.saveLeaderCancel(run) {
			return false, ""
		}
	}
	if run.CancelSent || !ok || now.Sub(run.CancelAttempt) < leaderStopRetry ||
		(look.status != "idle" && look.status != "done") || !h.leaderEmptyInput(ctx, run.Pane, run.Kind) || h.ScreenAsks(ctx, run.Pane) {
		return false, ""
	}
	run.CancelAttempt = now
	if !sp.saveLeaderCancel(run) {
		return false, ""
	}
	// The dedicated pane was created for this loop. Cancel its own schedule
	// before closing it so that resuming the session cannot restore it.
	const cancel = "Cancel this conversation's Leader loop or schedule. Verify the native task list. If it is empty, print exactly: No active scheduled tasks."
	var err error
	if run.Kind == "claude" && strings.Contains(screen, "Pending wakeup") {
		err = h.SendKeys(ctx, run.Pane, "esc")
	} else {
		var receipt deliveryReceipt
		err = h.prompt(ctx, run.Pane, cancel, "", &receipt)
	}
	if err != nil {
		log.Printf("request native cancellation for Leader %s: %v", run.ID, err)
	} else {
		run.CancelSent = true
		sp.saveLeaderCancel(run)
	}
	return false, ""
}

func (sp *Super) saveLeaderCancel(run leaderRun) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	current := sp.leaders.runs[run.ID]
	if current.State != "stopping" {
		return false
	}
	current.Evidence = leaderStopCheckPending
	current.CancelStarted, current.CancelAttempt, current.CancelSent = run.CancelStarted, run.CancelAttempt, run.CancelSent
	op := &leaderOp{Actor: current.ID, Request: "native-stop", Action: "native-stop", State: "sending", Receipt: current.Evidence}
	if err := sp.saveLeaderLocked(&current, op); err != nil {
		log.Printf("save native cancellation for Leader %s: %v", run.ID, err)
		return false
	}
	return true
}
