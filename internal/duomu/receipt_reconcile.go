package duomu

import (
	"cmp"
	"context"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	receiptReadBackWait       = 15 * time.Second
	receiptQueuedReadBackWait = time.Minute
	receiptReconcileEvery     = 10 * time.Second
	receiptReconcileFor       = 5 * time.Minute
)

// queuedReadBackDeadline returns the read-only deadline after a queued sign was
// seen on an unacknowledged attempt: 15s after the last sighting, capped at 60s
// from since.
func queuedReadBackDeadline(since, queuedSeenAt time.Time) time.Time {
	if since.IsZero() || queuedSeenAt.IsZero() {
		return time.Time{}
	}
	until := queuedSeenAt.Add(receiptReadBackWait)
	if maxUntil := since.Add(receiptQueuedReadBackWait); until.After(maxUntil) {
		return maxUntil
	}
	return until
}

func (sp *Super) currentReceiptLocked(t *Trigger) bool {
	e, _ := sp.entryLocked(t.Receipt.EntryID)
	return e != nil && !e.Removed && e.TriggerID == t.ID
}

// markGenerationRejectedLocked records that a failed/unknown attempt received
// a real referenced reply, but the entry's current trigger is already a newer
// attempt, so the generation gate refused confirmation. It never confirms the
// receipt or touches the newer attempt; the target/pane equality binding keeps
// the association to the same task and session. A harder read-failure class
// (dead pane / lost node) already recorded on the receipt is preserved.
func (sp *Super) markGenerationRejectedLocked(t *Trigger, target, pane string) {
	r := t.Receipt
	if t.Status != "failed" || r == nil || r.State != "unknown" || r.Confirmed != nil {
		return
	}
	if target != routerName && r.PaneID != pane {
		return
	}
	if r.RejectClass != "" {
		return
	}
	if sp.updateDeliveryLocked([]*Trigger{t}, nil, func(next *Trigger) {
		cp := *next.Receipt
		cp.RejectClass = rejectClassGeneration
		next.Receipt = &cp
		if target == routerName {
			next.RouterRecall = nil
		}
	}) {
		log.Printf("receipt %s: referenced reply belongs to a superseded attempt, recorded %s", t.ID, rejectClassGeneration)
	}
}

func (sp *Super) confirmReceiptLocked(t *Trigger, now time.Time) {
	sp.confirmReceiptFromPaneLocked(t, "", now)
}

func (sp *Super) confirmReceiptFromPaneLocked(t *Trigger, pane string, now time.Time) {
	late := t.Receipt.State == "unknown"
	oldBase := t.Receipt.Baseline
	var progress *routerProgress
	if late {
		progress = sp.lateRouterProgressLocked(t)
	} else if t.Receipt.Target == routerName {
		progress = sp.consumeColdTailLocked(progress, t.Deliveries[routerName], deliveryReceipt{PaneID: pane, Confirmed: &now})
	}
	clearRegion := sp.replacingRegionProblemLocked(progress)
	rows, commitSummary := sp.summaryRowsForLateConfirmLocked(t, late)
	if sp.updateDeliveryStateWithRowsLocked([]*Trigger{t}, nil, nil, progress, rows, func(next *Trigger) {
		r := *next.Receipt
		r.Confirmed = &now
		if late {
			r.State, r.Reason, r.SummaryEntryID, r.Retry, r.Baseline, r.RejectClass = "delivered", "", "", false, nil, ""
			if next.Source != "chat" {
				r.State = "in_session"
			}
			next.Status = "delivered"
		}
		next.Receipt = &r
		if r.Target == routerName {
			if late {
				next.RouterRecall = confirmedRouterRecall(next.RouterRecall)
			} else if attempt, ok := next.Deliveries[routerName]; ok {
				attempt.Recall = confirmedRouterRecall(attempt.Recall)
				next.Deliveries[routerName] = attempt
			}
		}
	}) {
		if commitSummary != nil {
			commitSummary()
		}
		if late {
			sp.clearLogBaselineBrokenLocked(t.ID, oldBase)
			sp.rememberReceiptLocked(t)
			sp.syncRouterProblemLocked(progress, clearRegion)
		}
		sp.changed()
	}
}

func (sp *Super) rememberReceiptLocked(t *Trigger) {
	if t.Source == wbAskSource || t.Receipt == nil || t.Receipt.EntryID == "" {
		return
	}
	if !slices.Contains(sp.lateReceipts, t) {
		sp.lateReceipts = append(sp.lateReceipts, t)
		if len(sp.lateReceipts) > superSnapshotEntries {
			sp.lateReceipts = sp.lateReceipts[1:]
		}
	}
}

// Keep recent corrections in snapshots for chat rows cached outside the latest page.
func (sp *Super) lateReceiptViewsLocked(now time.Time, machines map[string]receiptMachine) map[string]*deliveryReceipt {
	sp.lateReceipts = slices.DeleteFunc(sp.lateReceipts, func(t *Trigger) bool {
		r := t.Receipt
		if !sp.currentReceiptLocked(t) {
			return true
		}
		at := r.Finished
		if at == nil {
			return false
		}
		if r.Confirmed != nil && r.Confirmed.After(*at) {
			at = r.Confirmed
		}
		return now.Sub(*at) > receiptReconcileFor
	})
	if len(sp.lateReceipts) == 0 {
		return nil
	}
	views := make(map[string]*deliveryReceipt, len(sp.lateReceipts))
	for _, t := range sp.lateReceipts {
		v := sp.receiptViewLocked(t, machines)
		sp.suppressFailedRouterSendLateReceipt(t, v)
		views[t.Receipt.EntryID] = v
	}
	return views
}

func (sp *Super) confirmReferencedReceiptLocked(ref, target, pane string, now time.Time) bool {
	id := deliveryReferenceID(ref)
	if !strings.HasPrefix(id, "t") {
		return false
	}
	t, err := sp.deliveryTriggerLocked(id)
	if err != nil {
		log.Printf("look up delivery reference %s: %v", id, err)
		return false
	}
	if t == nil {
		return false
	}
	if !tracksDelivery(t, target) {
		return sp.confirmReferencedFailureLocked(t, target, pane, now)
	}
	if !sp.currentReceiptLocked(t) {
		// The entry's current trigger is a newer attempt, so this referenced
		// reply cannot confirm it. Record why the older attempt was refused
		// instead of silently dropping the evidence; never confirm across
		// generations. The same target/pane equality gate as below prevents
		// associating a reply from a different task or session.
		sp.markGenerationRejectedLocked(t, target, pane)
		return false
	}
	r := t.Receipt
	intent := sp.routerFallback.Intent
	if target == routerName && intent != nil && intent.NewPane != pane {
		return false
	}
	switch {
	case t.Status == "failed" && r.State == "unknown" && r.Started != nil && r.PaneID != "":
		if (target != routerName || intent != nil) && r.PaneID != pane {
			return false
		}
	case t.Status == "queued" && r.Confirmed == nil && t.Deliveries[target].Pane != "":
		attempt := t.Deliveries[target]
		if (target != routerName || attempt.TailGen != 0 || intent != nil) && attempt.Pane != pane {
			return false
		}
		if attempt.ReadBack != nil {
			sp.finishDeliveryLocked(target, []*Trigger{t}, false, "", deliveryReceipt{
				Submitted: attempt.ReadBack.Submitted, Confirmed: &now, PaneID: pane,
			})
			return true
		}
		// The synchronous read may still be running. Record the evidence for it.
	default:
		return false
	}
	sp.confirmReceiptFromPaneLocked(t, pane, now)
	return true
}

func (sp *Super) confirmReferencedFailureLocked(t *Trigger, target, pane string, now time.Time) bool {
	df, ok := t.DeliveryFailures[target]
	if !ok || df.Confirmed != nil {
		return false
	}
	intent := sp.routerFallback.Intent
	if target == routerName && intent != nil && intent.NewPane != pane {
		return false
	}
	if (target != routerName || intent != nil) && df.PaneID != "" && df.PaneID != pane {
		return false
	}
	return sp.confirmDeliveryFailureLocked(t, target, now)
}

func (sp *Super) confirmDeliveryFailureLocked(t *Trigger, target string, now time.Time) bool {
	if t == nil {
		return false
	}
	df, ok := t.DeliveryFailures[target]
	if !ok || df.Confirmed != nil {
		return false
	}
	at := now.UTC()
	if !sp.updateDeliveryLocked([]*Trigger{t}, nil, func(next *Trigger) {
		cur, exists := next.DeliveryFailures[target]
		if !exists {
			return
		}
		cur.Confirmed = &at
		next.DeliveryFailures[target] = cur
		if len(next.Targets) == 0 && !next.hasUnconfirmedDeliveryFailure() {
			next.Status = "delivered"
		}
	}) {
		return false
	}
	sp.changed()
	return true
}

func (sp *Super) reconcileUnknownReceipts(ctx context.Context, now time.Time, live map[string]liveAgent) {
	type check struct {
		trigger *Trigger
		receipt *deliveryReceipt
		kind    string
	}
	var checks []check
	idsByPane := map[string][]string{}
	marks := map[string]promptEventCursor{}
	baselinesByPane := map[string]map[string]*deliveryBaseline{}
	sp.mu.Lock()
	if now.Before(sp.receiptReconcileAt) {
		sp.mu.Unlock()
		return
	}
	sp.receiptReconcileAt = now.Add(receiptReconcileEvery)
	start := 0
	for _, t := range sp.st.Triggers {
		if t.ID == sp.receiptReconcileAfter {
			start = len(checks)
		}
		r := t.Receipt
		if t.Status != "failed" || r == nil || r.State != "unknown" || r.Started == nil ||
			r.Finished == nil || r.Finished.Before(now.Add(-receiptReconcileFor)) || r.PaneID == "" {
			continue
		}
		if a := live[r.Target]; a.Pane == r.PaneID && sp.currentReceiptLocked(t) {
			if r.Baseline != nil && r.Baseline.LogOK && sp.isLogBaselineBrokenLocked(t.ID, r.Baseline) {
				if sp.invalidateReceiptLogBaselineLocked(t, r) {
					r = t.Receipt
				}
			}
			checks = append(checks, check{t, r, a.Kind})
			idsByPane[a.Pane] = append(idsByPane[a.Pane], t.ID)
			marks[t.ID] = sp.receiptEventMarks[t.ID]
			if r.Baseline != nil {
				if baselinesByPane[a.Pane] == nil {
					baselinesByPane[a.Pane] = map[string]*deliveryBaseline{}
				}
				cp := *r.Baseline
				if sp.isLogBaselineBrokenLocked(t.ID, &cp) {
					cp.LogOK = false
				}
				baselinesByPane[a.Pane][t.ID] = &cp
			}
			if t.ID == sp.receiptReconcileAfter {
				start++
			}
		}
	}
	sp.receiptEventMarks = marks
	sp.pruneBrokenLogBaselinesLocked(now)
	sp.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	byPane := map[string]receiptEvidence{}
	for _, c := range slices.Concat(checks[start:], checks[:start]) {
		if ctx.Err() != nil {
			return
		}
		pane, id := c.receipt.PaneID, c.trigger.ID
		evidence, read := byPane[pane]
		if !read {
			// A detached snapshot: the goroutine keeps mutating its working
			// marks map under sp.mu, while evidence reads happen without the
			// lock. Handing over the same map would race on those writes.
			evidence = sp.readReceiptEvidence(ctx, pane, c.kind, idsByPane[pane], maps.Clone(marks), baselinesByPane[pane])
			byPane[pane] = evidence
		}
		found := sp.receiptFound(ctx, pane, id, evidence, c.receipt.Baseline)
		sp.mu.Lock()
		sp.receiptReconcileAfter = id
		if found {
			if c.trigger.Status == "failed" && c.trigger.Receipt == c.receipt && sp.currentReceiptLocked(c.trigger) {
				sp.confirmReceiptFromPaneLocked(c.trigger, pane, time.Now())
			}
		} else if evidence.broken[id] {
			delete(marks, id)
			delete(sp.receiptEventMarks, id)
			sp.invalidateReceiptLogBaselineLocked(c.trigger, c.receipt)
		} else if cur := evidence.idMarks[id]; cur.Generation != "" {
			marks[id] = cur
		} else if evidence.mark.Generation != "" && c.receipt.Baseline == nil {
			marks[id] = evidence.mark
		}
		sp.mu.Unlock()
	}
}

func (sp *Super) needsDeliveryReadBackLocked(target string, list []*Trigger) bool {
	return slices.ContainsFunc(list, func(t *Trigger) bool {
		return routerHandoffDelivery(t, target) || target == routerName && (t.scopedDraft() || t.Deliveries[target].MidTurnPosition > 0) ||
			tracksDelivery(t, target) && t.Receipt.Confirmed == nil ||
			sp.retryingDeliveryLocked(target, t) ||
			t.Deliveries[target].TailGen != 0 ||
			t.Deliveries[target].Baseline != nil
	})
}

func (sp *Super) deferDeliveryReadBackLocked(target string, list []*Trigger, reason string, submitted *time.Time) bool {
	if !sp.needsDeliveryReadBackLocked(target, list) {
		return false
	}
	attempt := list[0].Deliveries[target]
	at := attempt.At
	if submitted != nil {
		at = *submitted
	} else if !attempt.OutcomeAt.IsZero() {
		at = attempt.OutcomeAt
	}
	readBack := &deliveryReadBack{Submitted: submitted, Until: at.Add(receiptReadBackWait), Reason: reason}
	type brokenRef struct {
		id   string
		base *deliveryBaseline
	}
	var cleared []brokenRef
	if !sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
		attempt := t.Deliveries[target]
		attempt.ReadBack = readBack
		if attempt.Baseline != nil && attempt.Baseline.LogOK && sp.isLogBaselineBrokenLocked(t.ID, attempt.Baseline) {
			cleared = append(cleared, brokenRef{t.ID, attempt.Baseline})
			cp := *attempt.Baseline
			cp.LogOK = false
			attempt.Baseline = &cp
		}
		t.Deliveries[target] = attempt
	}) {
		return false
	}
	for _, ref := range cleared {
		sp.clearLogBaselineBrokenLocked(ref.id, ref.base)
	}
	sp.changed()
	return true
}

// A send is held for its target or pane. An empty pair asks whether any send is held.
func (sp *Super) deliveryAwaitingReadBackLocked(target, pane string) bool {
	for _, t := range sp.st.Triggers {
		for to, a := range t.Deliveries {
			if a.ReadBack != nil && (target == "" && pane == "" || to == target || a.Pane == pane) {
				return true
			}
		}
	}
	return false
}

func (sp *Super) routerBusySendingLocked() bool {
	return sp.routerSending || sp.deliveryAwaitingReadBackLocked(routerName, "")
}

func (sp *Super) startReceiptReconcile(ctx context.Context, now time.Time, live map[string]liveAgent, away map[string]bool) {
	sp.mu.Lock()
	sp.pruneBrokenLogBaselinesLocked(now)
	if !sp.unknownReceiptReconciling && !now.Before(sp.receiptReconcileAt) && slices.ContainsFunc(sp.st.Triggers, func(t *Trigger) bool {
		r := t.Receipt
		return t.Status == "failed" && r != nil && r.State == "unknown" && r.Finished != nil &&
			!r.Finished.Before(now.Add(-receiptReconcileFor)) && r.PaneID != "" && live[r.Target].Pane == r.PaneID
	}) {
		sp.unknownReceiptReconciling = true
		go func() {
			sp.reconcileUnknownReceipts(ctx, now, live)
			sp.mu.Lock()
			sp.unknownReceiptReconciling = false
			sp.mu.Unlock()
		}()
	}
	if !sp.receiptReconciling && sp.deliveryAwaitingReadBackLocked("", "") {
		sp.receiptReconciling = true
		go func() {
			sp.reconcilePendingReceipts(ctx, now, live, away)
			sp.mu.Lock()
			sp.receiptReconciling = false
			sp.mu.Unlock()
		}()
	}
	sp.mu.Unlock()
}

func (sp *Super) reconcilePendingReceipts(ctx context.Context, now time.Time, live map[string]liveAgent, away map[string]bool) {
	type batchKey struct {
		target string
		at     time.Time
	}
	type item struct {
		trigger      *Trigger
		readBack     *deliveryReadBack
		baseline     *deliveryBaseline
		outcome      string
		since        time.Time
		queuedSeenAt time.Time
		position     int
	}
	pending := map[string]map[batchKey][]item{}
	sp.mu.Lock()
	for _, t := range sp.st.Triggers {
		for target, attempt := range t.Deliveries {
			if attempt.ReadBack != nil {
				if attempt.Baseline != nil && attempt.Baseline.LogOK && sp.isLogBaselineBrokenLocked(t.ID, attempt.Baseline) {
					if sp.invalidateAttemptLogBaselineLocked(target, []*Trigger{t}, func(a deliveryAttempt) bool {
						return a.ReadBack == attempt.ReadBack
					}) {
						attempt = t.Deliveries[target]
					}
				}
				batches := pending[attempt.Pane]
				if batches == nil {
					batches = map[batchKey][]item{}
					pending[attempt.Pane] = batches
				}
				key := batchKey{target, attempt.At}
				baseline := sp.effectiveDeliveryBaselineLocked(target, t, attempt)
				since := attempt.At
				if !attempt.OutcomeAt.IsZero() {
					since = attempt.OutcomeAt
				}
				batches[key] = append(batches[key], item{t, attempt.ReadBack, baseline, attempt.Outcome, since, attempt.QueuedSeenAt, attempt.MidTurnPosition})
			}
		}
	}
	sp.mu.Unlock()

	settle := func(target, pane string, items []item, found, waiting, queuedSign, canAutoRetry bool, screenReject string) {
		readBack := items[0].readBack
		evidence := deliveryReceipt{Submitted: readBack.Submitted}
		var reason string
		until := readBack.Until
		queuedSeenAt := items[0].queuedSeenAt
		checkNow := now
		if cur := sp.now(); cur.After(checkNow) {
			checkNow = cur
		}
		if !found && readBack.Submitted == nil && waiting && queuedSign && checkNow.After(queuedSeenAt) {
			queuedSeenAt = checkNow
		}
		// A queued sign extends read-back only; readBack.Until keeps the
		// original 15s limit for recovery Enter.
		readUntil := until
		if readBack.Submitted == nil {
			if qUntil := queuedReadBackDeadline(items[0].since, queuedSeenAt); qUntil.After(readUntil) {
				readUntil = qUntil
			}
		}
		switch {
		case found:
			evidence.Confirmed = receiptTime()
			evidence.PaneID = pane
		case ctx.Err() != nil:
			return
		case waiting && readBack.Submitted != nil:
			// A zero deadline records that an acknowledged submission is
			// waiting for the current turn, even across a Hub restart.
			until = time.Time{}
		case until.IsZero():
			until = now.Add(receiptReadBackWait)
		case !now.Before(readUntil) || !sp.now().Before(readUntil):
			reason = readBack.Reason
			if reason == "" {
				// A remote node can echo an empty prompt_unconfirmed message;
				// without a fallback reason the readback would never settle.
				reason = promptUnknown.why()
			}
		}
		untilChanged := !until.Equal(readBack.Until)
		queuedChanged := !queuedSeenAt.Equal(items[0].queuedSeenAt)
		settling := evidence.Confirmed != nil || reason != ""
		if !settling && !untilChanged && !queuedChanged {
			return
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		var list []*Trigger
		for _, c := range items {
			if c.trigger.Deliveries[target].ReadBack == c.readBack {
				list = append(list, c.trigger)
			}
		}
		if settling {
			if reason != "" && canAutoRetry && queuedSeenAt.IsZero() && !readBack.EnterSent && len(list) != 0 && isRouterWorkerDelivery(list[0], target) &&
				sp.retryRouterWorkerDeliveryLocked(target, list, reason, true) {
				return
			}
			// Record which evidence gate refused this attempt. A hard read
			// failure (dead pane / lost node / broken log) beats the softer
			// busy inference; an unknown verdict with no signal stays empty.
			reject := screenReject
			if reject == "" && waiting {
				reject = rejectClassBusy
			}
			if reject == "" {
				reject = rejectClassForPrompt(reason, nil)
			}
			evidence.RejectClass = reject
			sp.finishDeliveryLocked(target, list, false, reason, evidence)
		} else if len(list) != 0 {
			next := *readBack
			next.Until = until
			sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
				attempt := t.Deliveries[target]
				if untilChanged {
					attempt.ReadBack = &next
				}
				if queuedChanged && queuedSeenAt.After(attempt.QueuedSeenAt) {
					attempt.QueuedSeenAt = queuedSeenAt
				}
				t.Deliveries[target] = attempt
			})
		}
	}

	claimEnter := func(target string, items []item) (time.Time, bool) {
		readBack := items[0].readBack
		sp.mu.Lock()
		defer sp.mu.Unlock()
		at := sp.now()
		if !readBack.Until.IsZero() && (!now.Before(readBack.Until) || !at.Before(readBack.Until)) {
			return time.Time{}, false
		}
		var list []*Trigger
		for _, c := range items {
			rb := c.trigger.Deliveries[target].ReadBack
			if rb == c.readBack && rb != nil && !rb.EnterSent {
				if c.position > 0 && !sp.workerDecisionReadyLocked(c.trigger) {
					return time.Time{}, false
				}
				list = append(list, c.trigger)
			}
		}
		if len(list) == 0 {
			return time.Time{}, false
		}
		next := *readBack
		next.EnterSent = true
		if next.Until.IsZero() {
			next.Until = at.Add(receiptReadBackWait)
		}
		if !sp.updateDeliveryLocked(list, nil, func(t *Trigger) {
			attempt := t.Deliveries[target]
			attempt.ReadBack = &next
			t.Deliveries[target] = attempt
		}) {
			return time.Time{}, false
		}
		return next.Until, true
	}

	var checks sync.WaitGroup
	for pane, batches := range pending {
		if machine := machineOf(pane); machine != "" && away[machine] {
			continue
		}
		checks.Go(func() {
			var ids []string
			var kind string
			baselines := map[string]*deliveryBaseline{}
			for key, items := range batches {
				if items[0].position > 0 {
					slices.SortFunc(items, func(a, b item) int { return cmp.Compare(a.position, b.position) })
				}
				if a := live[key.target]; a.Pane == pane {
					// The first event is the probe for the original prompt payload.
					id := items[0].trigger.ID
					ids = append(ids, id)
					kind = a.Kind
					if items[0].baseline != nil {
						baselines[id] = items[0].baseline
					}
				}
			}
			var evidence receiptEvidence
			if len(ids) != 0 {
				evidence = sp.readReceiptEvidence(ctx, pane, kind, ids, nil, baselines)
			}
			for key, items := range batches {
				id := items[0].trigger.ID
				a := live[key.target]
				if a.Pane != pane {
					// No live agent on this pane: there is no fresh screen to
					// classify, so let the stored read-back reason decide.
					settle(key.target, pane, items, false, false, false, false, "")
					continue
				}
				readBack := items[0].readBack
				if evidence.broken[id] && !evidence.found[id] {
					list := make([]*Trigger, len(items))
					for i, c := range items {
						list[i] = c.trigger
					}
					sp.invalidateAttemptLogBaseline(key.target, list, func(a deliveryAttempt) bool {
						return a.ReadBack == readBack
					})
				}
				checkAt := sp.now()
				inGrace := readBack.Until.IsZero() || (now.Before(readBack.Until) && checkAt.Before(readBack.Until))
				if !evidence.found[id] && evidence.screenOK && inGrace && !readBack.EnterSent &&
					a.Status != "blocked" && !screenAsks(evidence.screen) &&
					pendingReadBackUnsent(evidence.screen, kind, id) {
					if until, claimed := claimEnter(key.target, items); claimed {
						sp.sendRecoveryEnter(ctx, key.target, pane, kind, id, until)
						continue
					}
				}
				waiting := a.Status == "working" ||
					(evidence.screenOK && screenWorking(kind, evidence.screen)) ||
					readBack.Until.IsZero() && a.Status != "idle" && a.Status != "done"
				stillTyped := false
				queuedSign := false
				if !evidence.found[id] {
					look := screenPrompt(evidence.screen, receiptProbe(id), kind)
					if readBack.Submitted != nil || items[0].outcome == deliveryOutcomeAmbiguous {
						stillTyped = look.probeTyped || (readBack.Reason == promptTyped.why() && (!evidence.screenOK || look.typed > 0))
						if waiting {
							// A successful read can clear earlier evidence of a draft.
							// A collapsed paste without an ID keeps that evidence.
							waiting = !stillTyped
						}
					} else if evidence.screenOK {
						stillTyped = look.probeTyped || (readBack.Reason == promptTyped.why() && look.typed > 0)
					}
					queuedSign = evidence.screenOK && !stillTyped && a.Status != "blocked" && screenHasQueued(kind, evidence.screen)
				}
				canAutoRetry := (readBack.Submitted != nil || items[0].outcome == deliveryOutcomeAmbiguous) && !readBack.EnterSent && readBack.Reason != promptTyped.why() && !stillTyped && !queuedSign
				screenReject := ""
				if evidence.broken[id] {
					screenReject = rejectClassLog
				} else if !evidence.screenOK {
					screenReject = evidence.screenReject
				}
				if evidence.legacy && items[0].baseline == nil && !evidence.found[id] {
					// Older nodes still look up each payload independently.
					checks.Go(func() {
						settle(key.target, pane, items, sp.receiptFound(ctx, pane, id, evidence, items[0].baseline), waiting, queuedSign, canAutoRetry, screenReject)
					})
				} else {
					settle(key.target, pane, items, evidence.found[id], waiting, queuedSign, canAutoRetry, screenReject)
				}
			}
		})
	}
	checks.Wait()
}
