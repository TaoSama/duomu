package duomu

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"
)

// routerSendRetryWaits bounds automatic retries for failed router→worker
// deliveries before surfacing a single summary notice to the human.
var routerSendRetryWaits = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	45 * time.Second,
}

// routerRetryHoldGrace bounds how long pre-retry checks may hold a trigger when
// transcript/screen evidence stays unreadable or ambiguous before settling as
// unknown so subsequent messages for the same worker are never starved.
var routerRetryHoldGrace = time.Minute

// retryHoldSchedule computes the durable hold deadline and the next check.
// An expired hold has no next check; the caller settles it with its own reason.
func retryHoldSchedule(list []*Trigger, now time.Time) (holdUntil, nextAt time.Time, expired bool) {
	for _, t := range list {
		if !t.RetryHoldUntil.IsZero() && (holdUntil.IsZero() || t.RetryHoldUntil.Before(holdUntil)) {
			holdUntil = t.RetryHoldUntil
		}
	}
	if !holdUntil.IsZero() && !now.Before(holdUntil) {
		return holdUntil, time.Time{}, true
	}
	if holdUntil.IsZero() {
		holdUntil = now.Add(routerRetryHoldGrace)
	}
	wait := 5 * time.Second
	if len(routerSendRetryWaits) > 0 && routerSendRetryWaits[0] > 0 {
		wait = routerSendRetryWaits[0]
	}
	nextAt = now.Add(wait)
	if nextAt.After(holdUntil) {
		nextAt = holdUntil
	}
	return holdUntil, nextAt, false
}

func isRouterWorkerDelivery(t *Trigger, target string) bool {
	return t != nil && t.Source == "router" && target != routerName
}

// pendingRouterWorkerRetryLocked isolates retrying router→worker triggers and
// holds newer sends to the same worker until the backoff elapses.
func (sp *Super) pendingRouterWorkerRetryLocked(target string, list []*Trigger) ([]*Trigger, bool, bool) {
	var first *Trigger
	for _, t := range list {
		if isRouterWorkerDelivery(t, target) && t.RetryCount > 0 {
			first = t
			break
		}
	}
	if first == nil {
		return list, false, false
	}
	if !first.RetryAt.IsZero() && sp.now().Before(first.RetryAt) {
		return nil, false, true
	}
	var due []*Trigger
	for _, t := range list {
		if isRouterWorkerDelivery(t, target) && t.RetryCount > 0 && t.RetryAt.Equal(first.RetryAt) {
			due = append(due, t)
		}
	}
	return due, true, true
}

func (sp *Super) retryRouterWorkerDeliveryLocked(target string, list []*Trigger, reason string, allowRetry bool) bool {
	if !allowRetry || len(list) == 0 || !isRouterWorkerDelivery(list[0], target) {
		return false
	}
	w := sp.st.Workers[target]
	if w == nil || w.Ended || w.Stopped || w.stopping {
		return false
	}
	retries := 0
	for _, t := range list {
		if rb := t.Deliveries[target].ReadBack; rb != nil && rb.EnterSent {
			return false
		}
		retries = max(retries, t.RetryCount)
	}
	if retries >= len(routerSendRetryWaits) {
		return false
	}
	wait := routerSendRetryWaits[retries]
	nextAt := sp.now().Add(wait)
	if !sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
		delete(t.Deliveries, target)
		t.RetryCount = retries + 1
		t.RetryAt = nextAt
		t.RetryHoldUntil = time.Time{}
		if tracksDelivery(t, target) {
			r := *t.Receipt
			r.State, r.Reason, r.SummaryEntryID, r.Finished, r.RejectClass = "", "", "", nil, ""
			t.Receipt = &r
		}
	}) {
		return false
	}
	log.Printf("router→worker delivery %s to %s failed (%d/%d), retrying in %s: %s",
		list[0].ID, target, retries+1, len(routerSendRetryWaits), wait, clip(reason, 160))
	sp.changed()
	return true
}

func (sp *Super) holdRouterWorkerRetryLocked(target string, list []*Trigger, reason string) {
	if w := sp.st.Workers[target]; w != nil && w.Stopped {
		if sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
			delete(t.Deliveries, target)
			t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
			t.cancelWorkerDelivery(target)
		}) {
			sp.changed()
		}
		return
	}
	now := sp.now()
	holdUntil, nextAt, expired := retryHoldSchedule(list, now)
	if expired {
		if reason == "" {
			reason = promptUnknown.why()
		}
		sp.finishDeliveryLocked(target, list, false, reason)
		return
	}
	if !sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
		delete(t.Deliveries, target)
		t.RetryAt = nextAt
		t.RetryHoldUntil = holdUntil
	}) {
		return
	}
	sp.changed()
}

// holdPreRetryQueuedLocked records a queued sign seen during checkBeforeRetry
// and moves the attempt into read-only read-back so it follows the same 15s /
// 60s queued deadline and is never automatically pasted or prompted again.
func (sp *Super) holdPreRetryQueuedLocked(target, pane string, list []*Trigger, reason string) {
	if w := sp.st.Workers[target]; w != nil && w.Stopped {
		if sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
			delete(t.Deliveries, target)
			t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
			t.cancelWorkerDelivery(target)
		}) {
			sp.changed()
		}
		return
	}
	now := sp.now()
	// Until is already at now so recovery Enter stays closed while read-back
	// continues up to queuedReadBackDeadline(attempt.At, attempt.QueuedSeenAt).
	readBack := &deliveryReadBack{Until: now, Reason: reason}
	if !sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
		if t.Deliveries == nil {
			t.Deliveries = map[string]deliveryAttempt{}
		}
		attempt := t.Deliveries[target]
		if attempt.Pane == "" {
			attempt.Pane = pane
		}
		if attempt.At.IsZero() {
			attempt.At = now
		}
		attempt.QueuedSeenAt = now
		attempt.ReadBack = readBack
		t.Deliveries[target] = attempt
		t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
		if tracksDelivery(t, target) {
			r := *t.Receipt
			r.PaneID, r.Started, r.Submitted = attempt.Pane, &attempt.At, nil
			r.Machine = machineOf(attempt.Pane)
			r.State, r.Reason, r.SummaryEntryID, r.Finished, r.Retry = "", "", "", nil, false
			t.Receipt = &r
		}
	}) {
		return
	}
	sp.changed()
}

// claimPreRetryEnterLocked durably persists EnterSent=true on the read-back
// record before sending Enter for a delayed draft, so subsequent reconcile
// passes never send a second Enter for the same draft.
func (sp *Super) claimPreRetryEnterLocked(target string, list []*Trigger, reason string) (time.Time, bool) {
	if !slices.ContainsFunc(list, func(t *Trigger) bool {
		return tracksDelivery(t, target) && t.Receipt.Confirmed == nil
	}) {
		return time.Time{}, false
	}
	at := sp.now()
	submitted := at
	until := at.Add(receiptReadBackWait)
	readBack := &deliveryReadBack{Submitted: &submitted, Until: until, Reason: reason, EnterSent: true}
	ok := sp.updateDeliveryStateLocked(list, nil, nil, nil, func(t *Trigger) {
		attempt := t.Deliveries[target]
		if attempt.Pane == "" {
			return
		}
		attempt.ReadBack = readBack
		t.Deliveries[target] = attempt
		t.RetryHoldUntil = time.Time{}
		if tracksDelivery(t, target) {
			r := *t.Receipt
			r.PaneID, r.Started, r.Submitted = attempt.Pane, &attempt.At, &submitted
			r.Machine = machineOf(attempt.Pane)
			r.State, r.Reason, r.SummaryEntryID, r.Finished, r.Retry = "", "", "", nil, false
			t.Receipt = &r
		}
	})
	if !ok {
		return time.Time{}, false
	}
	sp.changed()
	return until, true
}

// checkBeforeRetry inspects the pane and transcript under separate budgets
// before resending a router→worker trigger so a delayed arrival (committed,
// queued, or still in the input box), a collapsed draft, or unreadable evidence
// never triggers a duplicate paste.
func (sp *Super) checkBeforeRetry(ctx context.Context, target, pane string, list []*Trigger) bool {
	if len(list) == 0 {
		return false
	}
	id := list[0].ID
	probe := receiptProbe(id)
	h := sp.s.herdr

	sp.mu.Lock()
	neverSubmitted := tracksDelivery(list[0], target) && list[0].Receipt.Submitted == nil &&
		list[0].Deliveries[target].Outcome != deliveryOutcomeAmbiguous
	sp.mu.Unlock()

	// 1. Read live agent state and terminal screen under their own bounded budget.
	readRetryScreen := func() (Agent, string, bool) {
		screenCtx, cancelScreen := context.WithTimeout(ctx, 2*time.Second)
		defer cancelScreen()
		var info struct {
			Agent Agent `json:"agent"`
		}
		if err := h.Call(screenCtx, "agent.get", map[string]any{"target": pane}, &info); err != nil {
			sp.mu.Lock()
			sp.holdRouterWorkerRetryLocked(target, list, "重试前无法读取终端状态，未自动重发，请核对会话")
			sp.mu.Unlock()
			return Agent{}, "", false
		}
		res, err := h.Read(screenCtx, pane, "recent_unwrapped", "text", promptReadLines)
		if err != nil {
			sp.mu.Lock()
			sp.holdRouterWorkerRetryLocked(target, list, "重试前无法读取终端屏幕，未自动重发，请核对会话")
			sp.mu.Unlock()
			return Agent{}, "", false
		}
		return info.Agent, res.Text, true
	}
	agent, screenText, ok := readRetryScreen()
	if !ok {
		return true
	}
	kind := deref(agent.Agent)
	panelDismissed := false
	if externalKinds[kind] == "codex" {
		panelKind, panelName := detectCodexPanel(screenText)
		switch panelKind {
		case codexPanelResume:
			sp.mu.Lock()
			sp.finishDeliveryLocked(target, list, false, codexResumePickerMessage)
			sp.mu.Unlock()
			return true
		case codexPanelManual:
			sp.mu.Lock()
			sp.finishDeliveryLocked(target, list, false, codexPanelManualMessage(panelName))
			sp.mu.Unlock()
			return true
		case codexPanelClosable:
			look0 := promptLook{kind: kind, status: agent.AgentStatus, seq: agent.StateSeq}
			if isCodexWorking(look0, screenText) {
				sp.mu.Lock()
				sp.finishDeliveryLocked(target, list, false, codexPanelManualMessage(panelName))
				sp.mu.Unlock()
				return true
			}
			dismissCtx, cancelDismiss := context.WithTimeout(ctx, 3*time.Second)
			release, lockErr := h.lockCodexPane(dismissCtx, pane)
			if lockErr != nil {
				cancelDismiss()
				sp.mu.Lock()
				sp.holdRouterWorkerRetryLocked(target, list, "重试前未能关闭 Codex 面板，未自动重发，请核对会话")
				sp.mu.Unlock()
				return true
			}
			escLeft := codexPanelDismissMaxEsc
			_, _, err := h.guardCodexScreen(dismissCtx, pane, look0, screenText, &escLeft, true, false)
			release()
			cancelDismiss()
			if err != nil {
				var he *HerdrError
				sp.mu.Lock()
				if errors.As(err, &he) && isCodexPanelBlockedCode(he.Code) {
					sp.finishDeliveryLocked(target, list, false, he.Message)
				} else {
					sp.holdRouterWorkerRetryLocked(target, list, "重试前未能关闭 Codex 面板，未自动重发，请核对会话")
				}
				sp.mu.Unlock()
				return true
			}
			panelDismissed = true
			agent, screenText, ok = readRetryScreen()
			if !ok {
				return true
			}
			kind = deref(agent.Agent)
			if externalKinds[kind] == "codex" {
				if afterKind, afterPanel := detectCodexPanel(screenText); afterKind != codexPanelNone {
					msg := codexPanelOpenMessage
					if afterKind == codexPanelResume {
						msg = codexResumePickerMessage
					} else if afterKind == codexPanelManual {
						msg = codexPanelManualMessage(afterPanel)
					}
					sp.mu.Lock()
					sp.finishDeliveryLocked(target, list, false, msg)
					sp.mu.Unlock()
					return true
				}
			}
		}
	}
	if agent.AgentStatus == "blocked" || screenAsks(screenText) {
		sp.mu.Lock()
		sp.holdRouterWorkerRetryLocked(target, list, "等待会话对话框确认超时，未自动重发，请核对会话")
		sp.mu.Unlock()
		return true
	}

	look := screenPrompt(screenText, probe, kind)
	if !neverSubmitted && (look.seen > 0 || look.queued > 0) && look.typed == 0 {
		sp.mu.Lock()
		sp.finishDeliveryLocked(target, list, false, "", deliveryReceipt{Confirmed: receiptTime()})
		sp.mu.Unlock()
		return true
	}
	if !neverSubmitted && look.probeTyped {
		// Original event is already sitting in the input box: never re-paste.
		// Verify no approval dialog first, durably claim EnterSent=true, then
		// reuse sendRecoveryEnter's post-commit fresh check before pressing Enter.
		checkCtx, cancelCheck := context.WithTimeout(ctx, 2*time.Second)
		asking, detOK := h.screenAsksChecked(checkCtx, pane)
		cancelCheck()
		if !detOK || asking {
			sp.mu.Lock()
			sp.holdRouterWorkerRetryLocked(target, list, promptTyped.why())
			sp.mu.Unlock()
			return true
		}
		sp.mu.Lock()
		until, claimed := sp.claimPreRetryEnterLocked(target, list, promptTyped.why())
		if !claimed {
			sp.holdRouterWorkerRetryLocked(target, list, promptTyped.why())
		}
		sp.mu.Unlock()
		if claimed {
			sp.sendRecoveryEnter(ctx, target, pane, kind, id, until)
		}
		return true
	}
	if panelDismissed {
		ready, hasDraft := codexComposerAfterDismiss(screenText)
		if !ready {
			sp.mu.Lock()
			sp.finishDeliveryLocked(target, list, false, codexPanelOpenMessage)
			sp.mu.Unlock()
			return true
		}
		if hasDraft {
			sp.mu.Lock()
			sp.finishDeliveryLocked(target, list, false, codexDraftPresentMessage)
			sp.mu.Unlock()
			return true
		}
	}
	if look.queuedTotal > 0 || screenHasQueued(kind, screenText) {
		// A queued sign without this message's ID counts like one seen while
		// reading: persist QueuedSeenAt on the attempt, move it into read-only
		// read-back (15s after last sighting, 60s max), and never auto-retry.
		sp.mu.Lock()
		sp.holdPreRetryQueuedLocked(target, pane, list, "输入框或待发队列已有未确认内容，未自动重发，请核对会话")
		sp.mu.Unlock()
		return true
	}
	if look.typed > 0 {
		// A collapsed/unattributable draft in the input box may belong to the
		// previous attempt: hold instead of re-pasting.
		sp.mu.Lock()
		sp.holdRouterWorkerRetryLocked(target, list, "输入框或待发队列已有未确认内容，未自动重发，请核对会话")
		sp.mu.Unlock()
		return true
	}

	// 2. Check agent transcript under its own independent budget.
	if !neverSubmitted && sp.s != nil {
		logCtx, cancelLog := context.WithTimeout(ctx, promptLogWait)
		_, found, ok := sp.s.promptLogged(logCtx, pane, "\n"+probe, -promptLogTail)
		logTimedOut := logCtx.Err() != nil
		cancelLog()
		if found {
			sp.mu.Lock()
			sp.finishDeliveryLocked(target, list, false, "", deliveryReceipt{Confirmed: receiptTime()})
			sp.mu.Unlock()
			return true
		}
		if logTimedOut || !ok {
			sp.mu.Lock()
			sp.holdRouterWorkerRetryLocked(target, list, "无法读取会话日志确认前次投递，未自动重发，请核对会话")
			sp.mu.Unlock()
			return true
		}
	}
	return false
}

func routerWorkerBatchHasRetry(list []*Trigger, target string) bool {
	return slices.ContainsFunc(list, func(t *Trigger) bool {
		return isRouterWorkerDelivery(t, target) && t.RetryCount > 0
	})
}
