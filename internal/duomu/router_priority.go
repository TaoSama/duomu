package duomu

import (
	"context"
	"slices"
	"time"
)

const (
	routerMaxPriorityBatches = routerMaxConsecutiveExternal
	routerFairnessKey        = "router_fairness"
	workerDecisionClosed     = "worker-decision-closed"
)

// Both counters influence the next batch, including after a restart.
type routerFairness struct {
	Priority int `json:"priority"`
	External int `json:"external"`
}

func (sp *Super) nextRouterFairnessLocked(first *Trigger) *routerFairness {
	current := routerFairness{Priority: sp.routerPriorityStreak, External: sp.routerConsecutiveExternal}
	next := current
	if routerPriorityEvent(first) {
		next.Priority = min(current.Priority+1, routerMaxPriorityBatches)
	} else {
		next.Priority = 0
	}
	if externalDelivery(first) {
		next.External = min(current.External+1, routerMaxConsecutiveExternal)
	} else if !isolatedDelivery(first, routerName) {
		next.External = 0
	}
	if next == current {
		return nil
	}
	return &next
}

func (sp *Super) publishRouterFairnessLocked(f routerFairness) {
	sp.routerPriorityStreak, sp.routerConsecutiveExternal = f.Priority, f.External
}

func agentQuestion(t *Trigger) bool {
	return t.Source == "worker" && (t.WorkerDecision != "" || t.BlockedReport)
}

func replyWatch(t *Trigger) bool {
	return watchCoalesceable(t, routerName) && isLarkSource(t.WatchOriginSource) &&
		(t.WatchReplyMode == watchReplyModeApproval || t.WatchReplyMode == watchReplyModeAuto)
}

func routerPriorityEvent(t *Trigger) bool { return agentQuestion(t) || replyWatch(t) }

func routerBatchBoundary(t *Trigger) bool {
	return t.Source == "chat" || tracksDelivery(t, routerName) || (!externalDelivery(t) && isolatedDelivery(t, routerName))
}

// Keep the full queue until the yield decision. A busy Router cannot take
// background work, so it must stop accepting interruptions when that work is due.
func (sp *Super) routerPriorityQueueLocked(list []*Trigger, deferNonOwner bool) ([]*Trigger, bool) {
	var questions []*Trigger
	watch := -1
	boundary := len(list)
	background, ordinary := false, false
	for i, t := range list {
		if t.HoldForHuman {
			continue
		}
		if routerBatchBoundary(t) {
			boundary = i
			background = true
			break
		}
		if len(t.LarkMediaRefs) > 0 {
			continue
		}
		switch {
		case agentQuestion(t):
			if len(questions) < maxDeliveryBatch {
				questions = append(questions, t)
			}
		case replyWatch(t):
			if watch < 0 && (!deferNonOwner || (t.LarkRequest != nil && t.LarkRequest.Actor == larkOwner)) {
				watch = i
			}
		default:
			background = true
			ordinary = ordinary || !externalDelivery(t)
		}
	}
	if len(questions) == 0 && watch < 0 {
		return list, false
	}
	if background && (sp.routerPriorityStreak >= routerMaxPriorityBatches ||
		ordinary && len(questions) == 0 && sp.routerConsecutiveExternal >= routerMaxConsecutiveExternal) {
		return slices.DeleteFunc(slices.Clone(list), routerPriorityEvent), false
	}
	if len(questions) > 0 {
		return questions, true
	}
	return coalesceWatchBatch(list[:boundary], watch), true
}

// Permissions apply to the whole turn. A restricted watch cannot join
// internal work or an owner request, even if its own delivery is authorized.
func (sp *Super) routerHasInternalWorkLocked() bool {
	for _, id := range sp.routerUnsettledTriggersLocked() {
		t := sp.callerTriggerLocked(id)
		if t == nil || !externalDelivery(t) || (t.LarkRequest != nil && t.LarkRequest.Actor == larkOwner) {
			return true
		}
	}
	return false
}

func (sp *Super) routerMidTurnLocked(list []*Trigger, releaseStash bool) []*Trigger {
	if human := fromHumanDelivery(list, releaseStash); len(human) > 0 {
		return human
	}
	// Select the same anchor as idle delivery, including after recovery.
	slices.SortStableFunc(list, func(a, b *Trigger) int { return a.At.Compare(b.At) })
	queue, priority := sp.routerPriorityQueueLocked(list, sp.routerHasInternalWorkLocked())
	if !priority {
		return nil
	}
	return queue
}

// A click being applied can fail. Defer it without discarding the question.
func (sp *Super) workerDecisionPendingLocked(t *Trigger) bool {
	if t.WorkerDecision == "" {
		return false
	}
	w := sp.st.Workers[t.Ref]
	if w == nil {
		return false
	}
	picked := sp.picked[w.PaneID]
	return sp.answering[w.PaneID] || !picked.At.IsZero() && time.Since(picked.At) < pickedFor
}

func (sp *Super) workerDecisionCurrentLocked(t *Trigger) bool {
	if t.WorkerDecision == "" {
		return true
	}
	w := sp.st.Workers[t.Ref]
	if w == nil || w.Ended || w.Stopped || w.Status != "blocked" {
		return false
	}
	e := sp.lastAskLocked(w.PaneID)
	return e != nil && e.ID == t.WorkerDecision && e.Ask.Done == nil
}

func (sp *Super) workerDecisionReadyLocked(t *Trigger) bool {
	return sp.workerDecisionCurrentLocked(t) && !sp.workerDecisionPendingLocked(t)
}

// A transient working frame can close an unsubmitted decision. Only undo
// our own stale cancellation; a delivered, ambiguous or policy-ignored event
// must never be submitted again when the same card reopens.
func (sp *Super) restoreWorkerDecisionLocked(w *Worker, decision string) {
	for _, t := range sp.st.Triggers {
		if t.WorkerDecision != decision || t.Ref != w.Name {
			continue
		}
		if t.Status == "ignored" && t.CancelReason == workerDecisionClosed && len(t.Deliveries) == 0 && len(t.DeliveryFailures) == 0 {
			t.Status, t.CancelReason = "queued", ""
			sp.changed()
			sp.wakeRouterLoop()
		}
		return
	}
}

func (sp *Super) ingestWorkerDecisionLocked(w *Worker, decision, text string) {
	t := sp.ingestLocked("worker", w.Thread, w.Name, text, "", "", w.Name)
	t.WorkerDecision = decision
	t.Immediate = true
	sp.wakeRouterLoop()
}

// Called with routerSending reserved. Only mid-turn read-backs can have
// passed deliveryBlockedLocked. Read the pane once for the whole batch.
func (sp *Super) routerChatInputReady(ctx context.Context, pane string, list []*Trigger) bool {
	sp.mu.Lock()
	var ids []string
	for _, t := range sp.st.Triggers {
		a := t.Deliveries[routerName]
		if a.Pane == pane && a.MidTurnPosition > 0 && a.ReadBack != nil {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		sp.mu.Unlock()
		return true
	}
	kind := sp.st.Settings.RouterKind
	if a, ok := sp.cachedRouterLiveLocked(sp.now()); ok && a.Pane == pane {
		kind = a.Kind
	}
	sp.mu.Unlock()

	screen, ok, _, _ := sp.receiptScreen(ctx, pane)
	box, _ := screenInputBox(screen, kind)
	readable := ok && box != ""
	occupied := readable && slices.ContainsFunc(ids, func(id string) bool {
		return screenPrompt(screen, receiptProbe(id), kind).typed > 0
	})
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if ctx.Err() != nil || pane != sp.listedRouterPaneLocked() {
		return false
	}
	now := sp.now()
	var expired []*Trigger
	for _, t := range list {
		if t.Status != "queued" || !tracksDelivery(t, routerName) {
			continue
		}
		switch {
		case readable:
			t.composerUnreadableSince = time.Time{}
		case t.composerUnreadableSince.IsZero():
			t.composerUnreadableSince = now
		case now.Sub(t.composerUnreadableSince) >= receiptReadBackWait:
			expired = append(expired, t)
		}
	}
	if !readable {
		// No safe write is possible. Return a retryable receipt rather
		// than pausing the chat for the lifetime of a working pane.
		sp.failReceiptsLocked(expired, "无法读取 Duomu 终端输入框，消息未发送，请重试", pane)
		return false
	}
	return !occupied
}
