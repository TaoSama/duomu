package duomu

import (
	"log"
	"slices"
	"time"
)

// After an explicit refusal, send only the original batch. Unrelated queued
// work must not replace a rejected brief or join its retry.
func (sp *Super) pendingRejectedDeliveryLocked(target string, list []*Trigger) ([]*Trigger, bool) {
	var ids []string
	if target == routerName && sp.routerTurn != nil {
		ids = sp.routerTurn.Rejected
		if len(ids) > 0 && sp.now().Before(sp.routerTurn.RetryAt) {
			return nil, false
		}
	} else if w := sp.st.Workers[target]; w != nil && w.RetryBrief != "" {
		if sp.now().Before(w.ResumeAt) || (w.Status != "idle" && w.Status != "done") {
			return nil, false
		}
		ids = []string{w.RetryBrief}
	}
	if len(ids) != 0 {
		return slices.DeleteFunc(list, func(t *Trigger) bool { return !slices.Contains(ids, t.ID) }), true
	}
	if due, retrying, handled := sp.pendingRouterWorkerRetryLocked(target, list); handled {
		return due, retrying
	}
	return list, false
}

// Clear abandoned retries after routing has applied cancellations and target
// changes. An in-flight trigger still counts as queued.
func (sp *Super) pruneRejectedDeliveriesLocked() {
	queuedFor := func(id, target string) bool {
		t := sp.st.trigger(id)
		return t != nil && t.Status == "queued" && slices.Contains(t.Targets, target)
	}
	if turn := sp.routerTurn; turn != nil && len(turn.Rejected) > 0 &&
		!slices.ContainsFunc(turn.Rejected, func(id string) bool { return queuedFor(id, routerName) }) {
		next := turn.withoutRejected()
		if sp.saveRouterProgressLocked(next, sp.routerFresh) && next == nil {
			sp.routerProblem = ""
		}
	}
	for _, w := range sp.st.Workers {
		if w.RetryBrief == "" || queuedFor(w.RetryBrief, w.Name) {
			continue
		}
		next := *w
		next.clearResume()
		if err := sp.saveDeliveryStateLocked(nil, nil, &next); err != nil {
			log.Printf("worker %s: clear canceled brief retry: %v", w.Name, err)
			continue
		}
		*w = next
		sp.changed()
	}
}

func (turn *routerTurn) acceptsDelivery(pane string, idle bool) bool {
	if len(turn.Rejected) > 0 {
		return idle
	}
	if turn.emptyTerminalRegion() {
		return true
	}
	return turn.Pane != pane || (!idle && !turn.Failed)
}

func (sp *Super) deliveryRejectedLocked(target, pane string, list []*Trigger, reason string) *ActivityLogInput {
	now := sp.now()
	if target == routerName && (sp.routerTurn == nil || !sp.routerTurn.RefusalRetried) && sp.handleRouterQuotaLocked(pane, sp.routerQuotaSessionLocked(pane), reason, list) {
		return nil
	}
	var worker *Worker
	var progress *routerProgress
	var notice *Entry
	retry := false
	var retryWait time.Duration
	var workerAttempts int
	var workerQuota bool
	switch {
	case target == routerName && !isRouterHandoff(list[0]):
		next := routerTurn{Pane: pane, StartedAt: now}
		if sp.routerTurn != nil && !sp.routerTurn.emptyTerminalRegion() {
			next = *sp.routerTurn
		}
		next.Pane = pane
		rawReason := reason
		class, kind := classifyRouterFailure(rawReason)
		waits := routerRetrySchedule(class)
		private := next.RedactError || slices.ContainsFunc(list, privateRouterEvent)
		reason = clip(rawReason, 240)
		if private {
			reason = "Agent API error"
			if kind == stopPayload {
				reason = "413 Payload Too Large"
			}
		}
		failClass := routerTurnFailClass(class, kind, private)
		if !next.RefusalRetried && len(waits) > 0 && next.Retries < len(waits) {
			wait := waits[next.Retries]
			next.Retries++
			next.RetryAt = now.Add(wait)
			next.Rejected = make([]string, 0, len(list))
			for _, t := range list {
				next.Rejected = append(next.Rejected, t.ID)
			}
			retry = true
			retryWait = wait
			log.Printf("router rejected delivery (%s %d/%d), retrying silently in %s: %s", class.logLabel(), next.Retries, len(waits), wait, reason)
		} else {
			attempts := next.Retries
			if class == routerErrPermanent || class == routerErrRegion {
				attempts = 0
			}
			next.Rejected = nil
			next.RetryAt = time.Time{}
			next.Failed, next.Alerted, next.FailReason, next.FailClass = true, true, reason, failClass
			log.Printf("router rejected delivery surfaced (%s, retries=%d): %s", class.logLabel(), attempts, reason)
			text := formatRouterErrorNotice(rawReason, reason, kind, class, attempts, private)
			notice = &Entry{Role: "event", Thread: mainThread, At: now, Ref: routerName, Tone: "error", Text: text}
		}
		next.LastAt = now
		progress = &routerProgress{fresh: sp.routerFresh}
		if retry || len(next.Triggers) > 0 || failClass == "region" {
			progress.turn = &next
		}
	case workerInitialBrief(list[0], target):
		if w := sp.st.Workers[target]; w != nil && !w.Ended {
			next := *w
			next.Background = nil
			workerAttempts, workerQuota = next.planStop(reason, now)
			retry = !next.ResumeAt.IsZero()
			if retry {
				next.RetryBrief = list[0].ID
			}
			worker = &next
		}
	case isRouterWorkerDelivery(list[0], target):
		if sp.retryRouterWorkerDeliveryLocked(target, list, reason, classifyStop(reason).retryable()) {
			return nil
		}
		sp.finishDeliveryLocked(target, list, false, reason)
		return nil
	default:
		// Preserve the existing recovery path for other prompts.
		sp.finishDeliveryLocked(target, list, false, reason)
		return nil
	}
	if notice != nil {
		notice.ID = sp.st.nextID("e")
	}
	if !sp.updateDeliveryStateLocked(list, notice, worker, progress, func(t *Trigger) {
		delete(t.Deliveries, target)
		if retry {
			t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
			return
		}
		t.HoldForHuman = false
		t.Targets = remove(t.Targets, target)
		if len(t.Targets) == 0 {
			t.Status = "failed"
		}
		if tracksDelivery(t, target) {
			r := *t.Receipt
			r.State, r.Reason, r.PaneID, r.Finished = "failed", reason, pane, &now
			t.Receipt = &r
		}
	}) {
		return nil
	}
	if !retry {
		for _, t := range list {
			if t.Source == "timer" && t.Status == "failed" {
				sp.settleTimerRunByTriggerLocked(t.ID, timerRunStatusFailed, reason, reason, "", now)
			}
		}
	}
	if progress != nil {
		sp.routerProblem = ""
		if progress.turn != nil {
			sp.routerProblem = progress.turn.problem()
		}
	}
	var activity *ActivityLogInput
	if worker != nil {
		activity = sp.announceWorkerStopLocked(worker, reason, "", workerAttempts, workerQuota)
	}
	if notice != nil {
		sp.appendEntryLocked(notice)
	}
	if retryWait > 0 {
		sp.scheduleRouterDebounceWakeLocked(retryWait, now)
	}
	sp.changed()
	return activity
}
