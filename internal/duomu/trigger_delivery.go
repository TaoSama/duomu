package duomu

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

// The terminal cannot take part in the SQLite transaction. Record the pane
// first so a restart in between can look for the event before acting on it.
func (sp *Super) beginDeliveryLocked(target, pane string, list []*Trigger, sessionStart bool, baseline ...*deliveryBaseline) bool {
	return sp.beginDeliveryWithTailLocked(target, pane, list, sessionStart, 0, baseline...)
}

func (sp *Super) beginDeliveryWithTailLocked(target, pane string, list []*Trigger, sessionStart bool, tailGen uint64, baseline ...*deliveryBaseline) bool {
	return sp.beginDeliveryAttemptLocked(target, list, deliveryAttempt{Pane: pane, SessionStart: sessionStart, TailGen: tailGen}, false, baseline...)
}

func (sp *Super) beginDeliveryAttemptLocked(target string, list []*Trigger, baseAttempt deliveryAttempt, midTurn bool, baseline ...*deliveryBaseline) bool {
	pane := baseAttempt.Pane
	if target == routerName && (!sp.routerDeliveryReadyLocked(pane, list[0]) ||
		(len(list) > 1 && slices.ContainsFunc(list, (*Trigger).scopedDraft))) {
		return false
	}
	if sp.deliveryBlockedLocked(target, pane, list[0]) {
		return false
	}
	if w := sp.st.Workers[target]; w != nil {
		if w.Stopped || w.stopping || w.Ended || sp.convReplacingLocked(w) || sp.isPendingStartingRecoveryLocked(w) {
			return false
		}
		if w.PaneID != "" {
			if w.PaneID != pane {
				return false
			}
		} else if machineOf(pane) != w.Machine {
			return false
		}
	}
	for _, t := range list {
		if !sp.autoPickTriggerCurrentLocked(t) || !sp.workerDecisionReadyLocked(t) {
			return false
		}
		if len(t.LarkMediaRefs) > 0 {
			return false
		}
		if t.Status != "queued" || t.Deliveries[target].Pane != "" ||
			((t.Receipt != nil || len(t.Targets) > 0) && !slices.Contains(t.Targets, target)) {
			return false
		}
	}
	baseAttempt.At = sp.now()
	var worker *Worker
	if w := sp.st.Workers[target]; w != nil && w.Conv != "" {
		// A Feishu answer is read and queued using the current trigger ID.
		// Keep that anchor until settlement so a newer request cannot replace it
		// or suppress an automatic retry. A non-Lark extension also holds
		// while a completed turn is parked in the
		// background wait, so a new delivery cannot strand that turn's answer.
		ext := strings.SplitN(w.Conv, ":", 2)[0]
		selfDelivery := len(list) == 1 && list[0].ID == w.ConvTrigger
		anchorBusy := w.ConvTrigger != "" && (isDocWorker(w) || isLarkExtension(ext) || w.Resumed > 0) && !selfDelivery
		backgroundBusy := w.ConvTrigger != "" && w.Background != nil && !selfDelivery
		if w.BotAgentRetiring || anchorBusy || backgroundBusy {
			return false
		}
		if w.DraftTrigger != "" {
			// An unconfirmed attempt can still produce a reply. Keep its
			// ownership until the turn finishes or an idle worker takes new work.
			previous, err := sp.deliveryTriggerLocked(w.DraftTrigger)
			if err != nil {
				log.Printf("worker %s: read draft trigger %s: %v", w.Name, w.DraftTrigger, err)
				return false
			}
			if previous == nil || previous.Status != "failed" || (w.Status != "idle" && w.Status != "done") {
				return false
			}
		}
		draft := ""
		if list[0].Source == inboxDraftSource {
			if w.Status != "idle" && w.Status != "done" {
				return false
			}
			draft = list[0].ID
		}
		convTrigger := ""
		if draft == "" && list[0].effectiveExtThread() == w.Thread && list[0].effectiveExtSource() == extThreadPrefix+ext {
			convTrigger = list[0].ID
		}
		var attempt uint64
		if convTrigger != "" {
			attempt = list[0].ConvAttempt
		}
		if w.DraftTrigger != draft || w.ConvTrigger != convTrigger || w.ConvAttempt != attempt {
			next := *w
			next.DraftTrigger, next.ConvTrigger, next.ConvAttempt = draft, convTrigger, attempt
			if next.ConvTrigger != w.ConvTrigger {
				next.clearConvProgressState()
				if next.ConvTrigger != "" {
					next.ConvStartedAt = baseAttempt.At
				}
			}
			worker = &next
		}
	}
	coalesceGroup := ""
	newCoalesceGroup := false
	if target == routerName && isCoalescedWatchList(list) {
		for _, t := range list {
			if t.WatchDeliveryGroup == "" {
				continue
			}
			if coalesceGroup == "" {
				coalesceGroup = t.WatchDeliveryGroup
			} else if coalesceGroup != t.WatchDeliveryGroup {
				// Hard invariant: never journal one prompt spanning two delivery groups.
				return false
			}
		}
		if coalesceGroup == "" {
			coalesceGroup = "wg_" + list[len(list)-1].ID
			newCoalesceGroup = true
		} else {
			for _, t := range list {
				if t.WatchDeliveryGroup != coalesceGroup {
					return false
				}
			}
		}
	}
	baseAttempt.NewWatchDeliveryGroup = newCoalesceGroup
	if w := sp.st.Workers[target]; w != nil && !w.SearchExcluded &&
		(sp.workerContentSearchExcludedLocked(w) || slices.ContainsFunc(list, isExternalOrDraftTrigger)) {
		if worker == nil {
			next := *w
			worker = &next
		}
		worker.SearchExcluded = true
	}
	// Router→worker retries journal their attempt before checkBeforeRetry.
	// Preserve that evidence check's original hold deadline until it settles or
	// schedules a new retry; all other submissions start a fresh retry round.
	idx := 0
	return sp.updateDeliveryStateLocked(list, nil, worker, nil, func(t *Trigger) {
		attempt := baseAttempt
		var base *deliveryBaseline
		switch {
		case idx < len(baseline):
			base = baseline[idx]
		case len(baseline) == 1:
			base = baseline[0]
		}
		idx++
		if midTurn {
			attempt.MidTurnPosition = idx
		}
		if base != nil {
			cp := *base
			attempt.Baseline = &cp
		}
		if t.FirstDeliveryAttemptAt.IsZero() {
			t.FirstDeliveryAttemptAt = attempt.At
		}
		if newCoalesceGroup {
			t.WatchDeliveryGroup = coalesceGroup
		}
		ensureMap(&t.Deliveries)
		t.Deliveries[target] = attempt
		if !isRouterWorkerDelivery(t, target) || t.RetryCount == 0 {
			t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
		}
	})
}

func (sp *Super) finishDeliveryLocked(target string, list []*Trigger, retry bool, failure string, evidence ...deliveryReceipt) {
	sp.finishDeliveryWithResetLocked(target, list, retry, false, failure, evidence...)
}

// finishDeliveryUnreachedLocked rolls back an attempt that is guaranteed never
// to have reached the terminal (e.g. pre-prompt self-reply recheck or herdr
// agent_blocked/agent_not_ready). Any WatchDeliveryGroup freshly assigned for
// this unreached attempt is cleared so retries can re-coalesce into one atomic
// group, while any pre-existing group identity from an earlier possibly-reached
// attempt is preserved.
func (sp *Super) finishDeliveryUnreachedLocked(target string, list []*Trigger) {
	sp.finishDeliveryWithResetLocked(target, list, true, true, "")
}

func (sp *Super) finishDeliveryWithResetLocked(target string, list []*Trigger, retry, resetNewWatchGroup bool, failure string, evidence ...deliveryReceipt) {
	if len(list) == 0 {
		return
	}
	if failure != "" && !slices.ContainsFunc(list, func(t *Trigger) bool {
		return !tracksDelivery(t, target) || t.Receipt.Confirmed == nil
	}) {
		failure = ""
	}
	var notice *Entry
	var summaryUpdate *Entry
	var summaryID string
	var commitSummary func()
	var staged []*Trigger
	for _, t := range list {
		if tracksDelivery(t, target) && t.Receipt.EntryID != "" && t.Deliveries[target].ReadBack != nil {
			staged = append(staged, t)
		}
	}
	deliveryFailureNotice := false
	if failure != "" {
		if isRouterWorkerDelivery(list[0], target) {
			summaryID, notice, summaryUpdate, commitSummary = sp.routerSendFailSummaryLocked(target, list, failure)
			deliveryFailureNotice = notice != nil
		} else {
			var ids []string
			for _, t := range list {
				if !tracksDelivery(t, target) && t.Source != taskFollowupSource {
					ids = append(ids, "#"+t.ID)
				}
			}
			if len(ids) == 0 {
				log.Printf("unconfirmed delivery %s: %s", list[0].ID, failure)
			} else {
				who := target
				if target == routerName {
					who = "Duomu"
				}
				text := fmt.Sprintf("没能把消息送进 %s 的终端（%s）：%s", who, strings.Join(ids, " "), failure)
				if target == routerName && isRouterHandoff(list[0]) {
					text = "无法确认新会话收到了交接清单。未结算事件已保留，可以点「换 Agent 重试」。"
				} else {
					deliveryFailureNotice = true
				}
				notice = &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: list[0].Thread, At: time.Now(), Ref: target, Tone: "error", Text: text}
			}
		}
	}
	var worker *Worker
	if w := sp.st.Workers[target]; w != nil {
		next := *w
		if retry && next.DraftTrigger == list[0].ID {
			next.DraftTrigger = ""
		}
		if next.ConvTrigger == list[0].ID && (retry || (failure != "" && isDocWorker(w))) {
			next.ConvTrigger = ""
			next.clearConvProgressState()
		}
		if !retry && failure == "" {
			if next.Conv == "" || next.LastFailedTrigger == "" || deliveryListContainsTrigger(list, next.LastFailedTrigger) {
				next.clearResume()
			}
			if turnAt := deliveryTurnAt(list, target, sp.now()); turnAt.After(next.TurnAt) {
				next.TurnAt = turnAt
			}
			worker = &next
		} else if !retry && next.RetryBrief == list[0].ID {
			next.clearResume()
			worker = &next
		} else if next.DraftTrigger != w.DraftTrigger || next.ConvTrigger != w.ConvTrigger {
			worker = &next
		}
	}
	var progress *routerProgress
	if target == routerName && !retry && sp.routerAttemptProgressCurrentLocked(list[0].Deliveries[target]) {
		t := list[0]
		attempt := t.Deliveries[target]
		if failure == "" || t.scopedDraft() {
			progress = sp.deliveredRouterProgressLocked(list)
			if len(evidence) > 0 {
				progress = sp.consumeColdTailLocked(progress, attempt, evidence[0])
			}
		} else if turn := sp.routerTurn; turn != nil && turn.Handoff == t.ID {
			next := failedRouterHandoff(turn, attempt.Pane, failure)
			if attempt.TailGen != 0 {
				next.Handoff = turn.Handoff
			}
			progress = &routerProgress{turn: next, fresh: sp.routerFresh}
		} else if turn := sp.routerTurn; turn != nil && slices.Contains(turn.Rejected, t.ID) {
			// An ambiguous retry follows ordinary receipt rules. Do not resend it.
			progress = &routerProgress{turn: turn.withoutRejected(), fresh: sp.routerFresh}
		}
	}
	var settledBases []struct {
		id   string
		base *deliveryBaseline
	}
	for _, t := range list {
		if a, ok := t.Deliveries[target]; ok && a.Baseline != nil {
			settledBases = append(settledBases, struct {
				id   string
				base *deliveryBaseline
			}{t.ID, a.Baseline})
		}
	}
	clearRegion := sp.replacingRegionProblemLocked(progress)
	var rows []*Entry
	if summaryUpdate != nil {
		rows = append(rows, summaryUpdate)
	}
	stashRows, commitStash := sp.notifyStashDeliveryRowsLocked(target, list, retry, failure)
	rows = append(rows, stashRows...)
	first := list[0]
	// Settlement releases held notices and clears the attempt. Use the
	// pre-settlement state when deciding if this was a background dispatch.
	updateFairness := target == routerName && !retry && first.Deliveries[target].Pane != "" &&
		first.Source != "chat" && !first.HoldForHuman && !isRouterHandoff(first)
	// Persist the fairness slot in the same transaction as successful delivery.
	if updateFairness && failure == "" && progress != nil {
		progress.fairness = sp.nextRouterFairnessLocked(first)
	}
	if !sp.updateDeliveryStateWithRowsLocked(list, notice, worker, progress, rows, func(t *Trigger) {
		attempt := t.Deliveries[target]
		delete(t.Deliveries, target)
		if target == routerName && !retry {
			t.RouterRecall = attempt.Recall
			if failure == "" {
				t.RouterRecall = confirmedRouterRecall(attempt.Recall)
			}
		}
		if !retry && tracksDelivery(t, target) {
			r := *t.Receipt
			r.PaneID, r.Started, r.Finished = attempt.Pane, &attempt.At, receiptTime()
			r.Machine = machineOf(attempt.Pane)
			if len(evidence) > 0 {
				r.Submitted = evidence[0].Submitted
				if r.Confirmed == nil {
					r.Confirmed = evidence[0].Confirmed
				}
			}
			r.Reason, r.SummaryEntryID, r.Retry, r.Baseline = "", "", false, nil
			switch {
			case r.Confirmed != nil && t.Source != "chat":
				r.State, r.RejectClass = "in_session", ""
			case r.Confirmed != nil || failure == "":
				r.State, r.RejectClass = "delivered", ""
			default:
				r.State, r.Reason, r.SummaryEntryID = "unknown", failure, summaryID
				// A harder class already recorded on this attempt (e.g. a
				// superseded generation) wins over an empty read-back signal.
				if r.RejectClass == "" && len(evidence) > 0 {
					r.RejectClass = evidence[0].RejectClass
				}
				r.Baseline = sp.effectiveDeliveryBaselineLocked(target, t, attempt)
			}
			t.Receipt = &r
		} else if !retry {
			if failure != "" && t.Source != taskFollowupSource && !(target == routerName && isRouterHandoff(t)) {
				entryID := ""
				if notice != nil {
					entryID = notice.ID
				}
				ensureMap(&t.DeliveryFailures)
				t.DeliveryFailures[target] = deliveryFailure{
					Target:    target,
					TriggerID: t.ID,
					Machine:   machineOf(attempt.Pane),
					PaneID:    attempt.Pane,
					Reason:    failure,
					FailedAt:  sp.now().UTC(),
					EntryID:   entryID,
				}
			} else if failure == "" && len(t.DeliveryFailures) > 0 {
				delete(t.DeliveryFailures, target)
				if len(t.DeliveryFailures) == 0 {
					t.DeliveryFailures = nil
				}
			}
		}
		if retry {
			if resetNewWatchGroup && attempt.NewWatchDeliveryGroup {
				t.WatchDeliveryGroup = ""
			}
			if w := sp.st.Workers[target]; w != nil && w.Stopped {
				t.cancelWorkerDelivery(target)
			}
			return
		}
		t.RetryAt, t.RetryHoldUntil = time.Time{}, time.Time{}
		t.HoldForHuman = false
		t.Targets = remove(t.Targets, target)
		if len(t.Targets) == 0 {
			t.Status = "delivered"
			if (failure != "" && (!tracksDelivery(t, target) || t.Receipt.Confirmed == nil)) || t.hasUnconfirmedDeliveryFailure() {
				t.Status = "failed"
			}
		}
	}) {
		return
	}
	if !retry {
		now := sp.now()
		for _, t := range list {
			if t.Source != "timer" {
				continue
			}
			if failure != "" && t.Status == "failed" {
				sp.settleTimerRunByTriggerLocked(t.ID, timerRunStatusFailed, failure, failure, "", now)
			} else if failure == "" && target == routerName && !strings.HasPrefix(t.Thread, extThreadPrefix) {
				sp.updateTimerRunRefByTriggerLocked(t.ID, mainThread)
			}
		}
	}
	for _, b := range settledBases {
		sp.clearLogBaselineBrokenLocked(b.id, b.base)
	}
	if commitSummary != nil {
		commitSummary()
	}
	if commitStash != nil {
		commitStash()
	}
	if failure == "" {
		sp.clearRouterSendFailSummaryLocked(target)
	}
	for _, t := range staged {
		sp.rememberReceiptLocked(t)
	}
	if !retry && failure == "" {
		if w := sp.st.Workers[target]; w != nil {
			if w.Conv != "" {
				sp.clearConvDeliveryErrorsLocked(w, list)
			} else if len(staged) > 0 {
				w.clearResume()
			}
		}
	}
	sp.syncRouterProblemLocked(progress, clearRegion)
	if notice != nil {
		if deliveryFailureNotice {
			sp.appendEntrySilentLocked(notice)
		} else {
			sp.appendEntryLocked(notice)
		}
	} else {
		sp.changed()
	}
}

// deliveryTurnAt returns the latest persisted delivery attempt timestamp for
// target so delayed read-back recovery does not overwrite TurnAt with a much
// later confirmation time.
func deliveryTurnAt(list []*Trigger, target string, fallback time.Time) time.Time {
	var best time.Time
	for _, t := range list {
		if at := t.Deliveries[target].At; !at.IsZero() && at.After(best) {
			best = at
		}
	}
	if !best.IsZero() {
		return best
	}
	return fallback
}

// cancelWorkerDelivery drops this destination while preserving other recipients.
func (t *Trigger) cancelWorkerDelivery(target string) {
	t.Targets = remove(t.Targets, target)
	if len(t.Targets) == 0 {
		t.Status = "ignored"
	}
	if tracksDelivery(t, target) {
		r := *t.Receipt
		r.State, r.Reason, r.Finished = "failed", "原会话已停止", receiptTime()
		t.Receipt = &r
		if len(t.Targets) == 0 {
			t.Status = "failed"
		}
	}
}

func (sp *Super) deliveryTriggerLocked(id string) (*Trigger, error) {
	t := sp.st.trigger(id)
	if t == nil && sp.db != nil {
		return triggerByID(sp.db, id)
	}
	return t, nil
}

func (sp *Super) updateDeliveryLocked(list []*Trigger, notice *Entry, update func(*Trigger)) bool {
	return sp.updateDeliveryStateLocked(list, notice, nil, nil, update)
}

func (sp *Super) updateDeliveryStateLocked(list []*Trigger, notice *Entry, worker *Worker, progress *routerProgress, update func(*Trigger)) bool {
	return sp.updateDeliveryStateWithRowsLocked(list, notice, worker, progress, nil, update)
}

func (sp *Super) updateDeliveryStateWithRowsLocked(list []*Trigger, notice *Entry, worker *Worker, progress *routerProgress, rows []*Entry, update func(*Trigger)) bool {
	updated := make([]Trigger, len(list))
	for i, t := range list {
		updated[i] = *t
		updated[i].Deliveries = maps.Clone(t.Deliveries)
		updated[i].DeliveryFailures = cloneDeliveryFailures(t.DeliveryFailures)
		updated[i].ConvTriedChannels = slices.Clone(t.ConvTriedChannels)
		updated[i].ConvChannel = cloneConvChannelTarget(t.ConvChannel)
		updated[i].ConvRetryWorker = cloneConvRetryWorkerBinding(t.ConvRetryWorker)
		update(&updated[i])
	}
	recall := sp.nextRouterRecallState(list, updated)
	if err := sp.saveDeliveryWithRecallLocked(updated, notice, worker, progress, recall, rows...); err != nil {
		log.Printf("save delivery for %s: %v", list[0].ID, err)
		return false
	}
	for i, t := range list {
		t.Deliveries, t.Targets, t.Status, t.Receipt = updated[i].Deliveries, updated[i].Targets, updated[i].Status, updated[i].Receipt
		t.DeliveryFailures = updated[i].DeliveryFailures
		t.RouterRecall = updated[i].RouterRecall
		t.CancelReason = updated[i].CancelReason
		t.FirstDeliveryAttemptAt = updated[i].FirstDeliveryAttemptAt
		t.RetryCount, t.RetryAt, t.RetryHoldUntil = updated[i].RetryCount, updated[i].RetryAt, updated[i].RetryHoldUntil
		t.HoldForHuman = updated[i].HoldForHuman
		t.LarkMediaRefs, t.LarkMediaUnavailable = updated[i].LarkMediaRefs, updated[i].LarkMediaUnavailable
		t.WatchDeliveryGroup = updated[i].WatchDeliveryGroup
		t.WaitForConvWorker = updated[i].WaitForConvWorker
		t.ConvCapacitySince = updated[i].ConvCapacitySince
		t.ConvCapacityNotified = updated[i].ConvCapacityNotified
		t.ConvCapacityMachine = updated[i].ConvCapacityMachine
		t.ConvNoticeFailures = updated[i].ConvNoticeFailures
		t.ConvTerminalFailures = updated[i].ConvTerminalFailures
		t.ConvCapacityReplayed = updated[i].ConvCapacityReplayed
		t.convCapacityRetryAt = updated[i].convCapacityRetryAt
		t.convCapacityNoticeRetryAt = updated[i].convCapacityNoticeRetryAt
		t.PendingWorking = updated[i].PendingWorking
		t.ConvFallbackTried = updated[i].ConvFallbackTried
		t.ConvQuotaFallback = updated[i].ConvQuotaFallback
		t.ConvTriedChannels = slices.Clone(updated[i].ConvTriedChannels)
		t.ConvRetried = updated[i].ConvRetried
		t.ConvAttempt = updated[i].ConvAttempt
		t.ConvAutoSwitched = updated[i].ConvAutoSwitched
		t.ConvPriorWork = updated[i].ConvPriorWork
		t.ConvUnsentAnswer = updated[i].ConvUnsentAnswer
		t.ConvManualChannel = updated[i].ConvManualChannel
		t.ConvSameChannelKey = updated[i].ConvSameChannelKey
		t.ConvSameChannelRetries = updated[i].ConvSameChannelRetries
		t.ConvChannel = cloneConvChannelTarget(updated[i].ConvChannel)
		t.ConvRetryWorker = cloneConvRetryWorkerBinding(updated[i].ConvRetryWorker)
	}
	if recall != nil {
		sp.routerRecall = *recall
	}
	if progress != nil {
		progress.publish(sp)
	}
	if worker != nil {
		*sp.st.Workers[worker.Name] = *worker
		if worker.SearchExcluded {
			if keys := workerSearchSessionKeys(worker); len(keys) > 0 {
				ensureMap(&sp.st.ExcludedSessions)
				for _, k := range keys {
					sp.st.ExcludedSessions[k] = true
				}
			}
		}
	}
	return true
}

func (sp *Super) saveDeliveryLocked(list []Trigger, notice *Entry) error {
	return sp.saveDeliveryStateLocked(list, notice, nil)
}

func (sp *Super) saveDeliveryStateLocked(list []Trigger, notice *Entry, worker *Worker, rows ...*Entry) error {
	return sp.saveDeliveryProgressLocked(list, notice, worker, nil, rows...)
}

func (sp *Super) saveDeliveryProgressLocked(list []Trigger, notice *Entry, worker *Worker, progress *routerProgress, rows ...*Entry) error {
	return sp.saveDeliveryWithRecallLocked(list, notice, worker, progress, nil, rows...)
}

func (sp *Super) saveDeliveryWithRecallLocked(list []Trigger, notice *Entry, worker *Worker, progress *routerProgress, recall *routerRecallState, rows ...*Entry) error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i := range list {
		if err := writeTrigger(tx, &list[i]); err != nil {
			return err
		}
	}
	if notice != nil {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return err
		}
		if err := writeEntry(tx, notice); err != nil {
			return err
		}
	}
	var removedTopics []string
	for _, row := range rows {
		if err := writeEntry(tx, row); err != nil {
			return err
		}
		if row != nil && row.Removed && row.Topic != "" && isMainThread(row.Thread) && isTopicChatEntry(row) {
			removedTopics = append(removedTopics, row.Topic)
		}
	}
	if len(removedTopics) > 0 {
		if err := invalidatePersistedTopicChatTx(tx, removedTopics); err != nil {
			return err
		}
	}
	if worker != nil {
		if err := writeWorker(tx, worker); err != nil {
			return err
		}
	}
	if progress != nil {
		if err := progress.write(tx); err != nil {
			return err
		}
	}
	if recall != nil {
		if err := recall.write(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const maxTimeoutDeliveryRetries = 2

func (sp *Super) deliveryBlockedLocked(target, pane string, next *Trigger) bool {
	mainChat := target == routerName && next.Source == "chat" && next.Thread == mainThread &&
		!externalDelivery(next) && tracksDelivery(next, target)
	for _, t := range sp.st.Triggers {
		for to, a := range t.Deliveries {
			if to != target && (pane == "" || a.Pane != pane) {
				continue
			}
			// The saved verdict can be stale or missing after a restart.
			// Check the live composer after reserving the Router instead.
			if mainChat && to == routerName && a.MidTurnPosition > 0 && a.ReadBack != nil {
				continue
			}
			if a.ReadBack != nil || a.Outcome != "" {
				return true
			}
		}
	}
	return false
}

func (sp *Super) recordInterruptedDeliveryLocked(target string, list []*Trigger, tracker *promptAttemptTracker) {
	outcome := deliveryOutcomeUnreached
	if tracker != nil && tracker.wrote.Load() {
		outcome = deliveryOutcomeAmbiguous
	}
	now := sp.now()
	sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
		attempt, ok := t.Deliveries[target]
		if !ok {
			return
		}
		attempt.Outcome = outcome
		attempt.OutcomeAt = now
		t.Deliveries[target] = attempt
	})
}

func (sp *Super) retryRecoveredDeliveryLocked(target string, list []*Trigger) {
	if len(list) == 0 {
		return
	}
	if sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
		delete(t.Deliveries, target)
		t.RetryCount++
	}) {
		sp.changed()
	}
}

// checkPromptLog looks for probe in the tail of the pane's agent log and
// reports both whether the probe was found and whether a log was readable.
func (sp *Super) checkPromptLog(ctx context.Context, pane, probe string) (found, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, promptLogWait)
	defer cancel()
	_, found, ok = sp.s.promptLogged(ctx, pane, probe, -promptLogTail)
	return found, ok
}

// inLog looks for probe in the tail of the pane's agent log. A trigger ID
// is reused only when the CLI explicitly refused the previous submission.
func (sp *Super) inLog(ctx context.Context, pane, probe string) bool {
	found, _ := sp.checkPromptLog(ctx, pane, probe)
	return found
}

// beginDeliveryInFlightLocked reserves one in-flight dispatch for target. The
// count nests because several dispatches to the same target can overlap
// (tick senders and a detached auto-compact handoff). Callers hold sp.mu.
func (sp *Super) beginDeliveryInFlightLocked(target string) {
	ensureMap(&sp.delivering)
	sp.delivering[target]++
}

// endDeliveryInFlight releases one reservation. Every deliverBatch
// exit path calls it, including panics unwinding through the deferred call.
func (sp *Super) endDeliveryInFlight(target string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := sp.delivering[target] - 1
	if n <= 0 {
		delete(sp.delivering, target)
	} else {
		sp.delivering[target] = n
	}
}

// deliveryInFlightLocked reports how many dispatches to target are still
// submitting or reading back. Callers hold sp.mu.
func (sp *Super) deliveryInFlightLocked(target string) int {
	return sp.delivering[target]
}

func (sp *Super) recoverDeliveries(ctx context.Context, away map[string]bool, live map[string]liveAgent) {
	type destination struct{ target, pane string }
	type recoveryItem struct {
		trigger      *Trigger
		at           time.Time
		outcome      string
		outcomeAt    time.Time
		queuedSeenAt time.Time
	}
	pending := map[destination][]recoveryItem{}
	sp.mu.Lock()
	for _, t := range sp.st.Triggers {
		for target, attempt := range t.Deliveries {
			// A dispatch still owns this attempt (its prompt may be blocked in
			// submission or read-back), often one detached from tick's
			// sending.Wait. Recovery must not mark it failed or stage a
			// competing ReadBack window.
			if attempt.ReadBack != nil || sp.delivering[target] != 0 {
				continue
			}
			dest := destination{target, attempt.Pane}
			pending[dest] = append(pending[dest], recoveryItem{
				trigger: t, at: attempt.At, outcome: attempt.Outcome, outcomeAt: attempt.OutcomeAt, queuedSeenAt: attempt.QueuedSeenAt,
			})
		}
	}
	sp.mu.Unlock()

	const interrupted = "Hub 重启或写入中断后无法确认终端是否收到，请核对后再决定是否重发"
	for dest, candidates := range pending {
		if ctx.Err() != nil {
			return
		}
		sp.mu.Lock()
		// The scan and the terminal read are both outside this lock. Keep only
		// the original, still-unresolved attempts and never overwrite a dispatch
		// that started or completed while recovery was running.
		current := func(items []recoveryItem) []recoveryItem {
			out := items[:0]
			for _, item := range items {
				attempt, ok := item.trigger.Deliveries[dest.target]
				if ok && attempt.Pane == dest.pane && attempt.ReadBack == nil && attempt.At.Equal(item.at) {
					out = append(out, item)
				}
			}
			return out
		}
		asTriggers := func(items []recoveryItem) []*Trigger {
			out := make([]*Trigger, 0, len(items))
			for _, item := range items {
				out = append(out, item.trigger)
			}
			return out
		}
		if sp.delivering[dest.target] != 0 {
			sp.mu.Unlock()
			continue
		}
		candidates = current(candidates)
		var unreached, rest []recoveryItem
		for _, item := range candidates {
			if item.outcome == deliveryOutcomeUnreached {
				unreached = append(unreached, item)
			} else {
				rest = append(rest, item)
			}
		}
		if len(unreached) > 0 && !away[machineOf(dest.pane)] {
			sp.finishDeliveryUnreachedLocked(dest.target, asTriggers(unreached))
		}
		candidates = rest
		triggers := asTriggers(candidates)
		if len(triggers) == 0 {
			sp.mu.Unlock()
			continue
		}
		needsGrace := sp.needsDeliveryReadBackLocked(dest.target, triggers)
		if needsGrace {
			sp.deferDeliveryReadBackLocked(dest.target, triggers, interrupted, nil)
		}
		sp.mu.Unlock()
		if needsGrace || away[machineOf(dest.pane)] {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		res, err := sp.s.herdr.Read(readCtx, dest.pane, "recent_unwrapped", "text", promptReadLines)
		cancel()
		if ctx.Err() != nil {
			return
		}
		agent := live[dest.target]
		var kind string
		if agent.Pane == dest.pane {
			kind = agent.Kind
		}
		now := sp.now()
		var confirmed, retryable, uncertain, queuedUpdated []recoveryItem
		for _, item := range candidates {
			holdWindow := awayGrace
			holdSince := item.at
			if item.outcome != "" {
				holdWindow = receiptReadBackWait
				if !item.outcomeAt.IsZero() {
					holdSince = item.outcomeAt
				}
			}
			queuedSeenAt := item.queuedSeenAt
			holdUntil := holdSince.Add(holdWindow)
			if item.outcome == deliveryOutcomeAmbiguous {
				if qUntil := queuedReadBackDeadline(holdSince, queuedSeenAt); qUntil.After(holdUntil) {
					holdUntil = qUntil
				}
			}
			inHoldWindow := agent.Pane == dest.pane && now.Before(holdUntil)
			if err != nil && inHoldWindow {
				continue // the pane is still present, so try reading it again next tick
			}
			probe := "#" + item.trigger.ID + " · "
			var look promptLook
			if err == nil {
				look = screenPrompt(res.Text, probe, kind)
			}
			onScreen := err == nil && (look.seen > 0 || look.queued > 0) && look.typed == 0
			if onScreen && look.queued > 0 {
				confirmed = append(confirmed, item)
				continue
			}
			logFound, logOK := sp.checkPromptLog(ctx, dest.pane, "\n"+probe)
			if logFound || (onScreen && !logOK) {
				confirmed = append(confirmed, item)
				continue
			}
			queuedSign := err == nil && agent.Pane == dest.pane && agent.Status != "blocked" &&
				look.typed == 0 && (agent.Status == "working" || screenWorking(kind, res.Text)) &&
				screenHasQueued(kind, res.Text)
			if item.outcome == deliveryOutcomeAmbiguous && queuedSign && now.After(queuedSeenAt) {
				queuedSeenAt = now
				if qUntil := queuedReadBackDeadline(holdSince, queuedSeenAt); qUntil.After(holdUntil) {
					holdUntil = qUntil
				}
				inHoldWindow = agent.Pane == dest.pane && now.Before(holdUntil)
				if inHoldWindow {
					queuedUpdated = append(queuedUpdated, item)
				}
			}
			if item.outcome == deliveryOutcomeAmbiguous && inHoldWindow {
				continue // wait up to 15s (or 15s after last queued sign, capped at 60s) before deciding
			}
			if item.outcome == deliveryOutcomeAmbiguous &&
				item.trigger.RetryCount < maxTimeoutDeliveryRetries &&
				err == nil && agent.Pane == dest.pane &&
				(agent.Status == "idle" || agent.Status == "done") &&
				!screenWorking(kind, res.Text) && !screenAsks(res.Text) && queuedSeenAt.IsZero() &&
				look.seen == 0 && look.queued == 0 && look.typed == 0 && look.queuedTotal == 0 &&
				logOK {
				retryable = append(retryable, item)
				continue
			}
			uncertain = append(uncertain, item)
		}
		// A missing line could have scrolled off. Keep the uncertainty visible
		// in the conversation and leave that target out of automatic delivery.
		sp.mu.Lock()
		if sp.delivering[dest.target] != 0 {
			sp.mu.Unlock()
			continue
		}
		if updated := current(queuedUpdated); len(updated) > 0 {
			sp.updateDeliveryLocked(asTriggers(updated), nil, func(t *Trigger) {
				attempt := t.Deliveries[dest.target]
				if now.After(attempt.QueuedSeenAt) {
					attempt.QueuedSeenAt = now
					t.Deliveries[dest.target] = attempt
				}
			})
		}
		sp.finishDeliveryLocked(dest.target, asTriggers(current(confirmed)), false, "", deliveryReceipt{Confirmed: receiptTime(), PaneID: dest.pane})
		sp.retryRecoveredDeliveryLocked(dest.target, asTriggers(current(retryable)))
		sp.finishDeliveryLocked(dest.target, asTriggers(current(uncertain)), false, interrupted)
		sp.mu.Unlock()
	}
}
