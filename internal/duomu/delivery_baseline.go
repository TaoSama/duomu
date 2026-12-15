package duomu

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"
)

// retryBaselineUsable reports whether a captured retry baseline anchors at
// least one receipt channel. A baseline with neither a readable screen nor a
// verifiable log cursor blinds both confirmation paths; persisting one turns
// an actually delivered retry into a permanent false failed/unknown.
func retryBaselineUsable(b *deliveryBaseline) bool {
	return b != nil && (b.ScreenOK || b.canCheckLog())
}

type receiptEvidence struct {
	screen   string
	screenOK bool
	// screenReject classifies a failed screen read: rejectClassPane when the
	// pane died or was replaced, rejectClassNetwork when the node connection
	// itself failed. Empty when the screen was readable or not attempted.
	screenReject string
	found        map[string]bool
	broken       map[string]bool
	mark         promptEventCursor
	idMarks      map[string]promptEventCursor
	legacy       bool
}

func (b *deliveryBaseline) canCheckLog() bool {
	return b != nil && b.LogOK && b.Nonce != "" && b.Log.Generation != "" && b.Log.Anchor != ""
}

func brokenBaselineKey(id string, b *deliveryBaseline) string {
	if b == nil {
		return ""
	}
	return id + "\x00" + b.Nonce + "\x00" + b.Log.Generation + "\x00" + strconv.FormatInt(b.Log.Offset, 10) + "\x00" + b.Log.Anchor
}

func (sp *Super) markLogBaselineBrokenLocked(id string, b *deliveryBaseline) {
	key := brokenBaselineKey(id, b)
	if key == "" {
		return
	}
	if sp.brokenLogBaselines == nil {
		sp.brokenLogBaselines = map[string]bool{}
	}
	sp.brokenLogBaselines[key] = true
}

func (sp *Super) clearLogBaselineBrokenLocked(id string, b *deliveryBaseline) {
	if len(sp.brokenLogBaselines) == 0 {
		return
	}
	delete(sp.brokenLogBaselines, brokenBaselineKey(id, b))
}

func (sp *Super) isLogBaselineBrokenLocked(id string, b *deliveryBaseline) bool {
	if b == nil || len(sp.brokenLogBaselines) == 0 {
		return false
	}
	return sp.brokenLogBaselines[brokenBaselineKey(id, b)]
}

func (sp *Super) pruneBrokenLogBaselinesLocked(now time.Time) {
	if len(sp.brokenLogBaselines) == 0 {
		return
	}
	keep := make(map[string]bool, len(sp.brokenLogBaselines))
	for _, t := range sp.st.Triggers {
		for _, a := range t.Deliveries {
			if a.Baseline != nil {
				if key := brokenBaselineKey(t.ID, a.Baseline); sp.brokenLogBaselines[key] {
					keep[key] = true
				}
			}
		}
		r := t.Receipt
		if t.Status == "failed" && r != nil && r.State == "unknown" && r.Baseline != nil &&
			r.Finished != nil && !r.Finished.Before(now.Add(-receiptReconcileFor)) && sp.currentReceiptLocked(t) {
			if key := brokenBaselineKey(t.ID, r.Baseline); sp.brokenLogBaselines[key] {
				keep[key] = true
			}
		}
	}
	if len(keep) == 0 {
		sp.brokenLogBaselines = nil
		return
	}
	sp.brokenLogBaselines = keep
}

func (sp *Super) retryingDeliveryLocked(target string, t *Trigger) bool {
	if target == routerName {
		return sp.routerTurn != nil && slices.Contains(sp.routerTurn.Rejected, t.ID)
	}
	w := sp.st.Workers[target]
	return w != nil && w.RetryBrief == t.ID
}

func (sp *Super) effectiveDeliveryBaselineLocked(target string, t *Trigger, attempt deliveryAttempt) *deliveryBaseline {
	if attempt.Baseline != nil {
		cp := *attempt.Baseline
		if sp.isLogBaselineBrokenLocked(t.ID, &cp) {
			cp.LogOK = false
		}
		return &cp
	}
	if sp.retryingDeliveryLocked(target, t) {
		// A retry without a persisted baseline cannot distinguish old rejected
		// echoes or log entries from new delivery evidence.
		return &deliveryBaseline{}
	}
	return nil
}

func (sp *Super) captureRetryBaselinesSync(ctx context.Context, pane string, list []*Trigger) []*deliveryBaseline {
	// Screen and transcript reads are independent: capture them together so a
	// slow terminal read cannot consume the whole budget before the log cursor
	// is read. The screen branch keeps its own 1s cap; the outer baseline budget
	// bounds the whole join.
	var (
		screenOK   bool
		screenText string
		kind       string
		screenWG   sync.WaitGroup
	)
	screenWG.Add(1)
	go func() {
		defer screenWG.Done()
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		var info struct {
			Agent Agent `json:"agent"`
		}
		if pane != "" && sp.s.herdr.Call(readCtx, "agent.get", map[string]any{"target": pane}, &info) == nil {
			kind = deref(info.Agent.Agent)
			if res, err := sp.s.herdr.Read(readCtx, pane, "recent_unwrapped", "text", promptReadLines); err == nil {
				screenOK = true
				screenText = res.Text
			}
		}
	}()

	logCursor, logOK := sp.s.promptEventBaseline(ctx, pane, list[0].ID)
	if logCursor.Generation == "" || logCursor.Anchor == "" {
		logOK = false
	}
	screenWG.Wait()

	nonce := retryNonce()
	out := make([]*deliveryBaseline, len(list))
	for i, t := range list {
		seen := 0
		if screenOK {
			seen = screenPrompt(screenText, receiptProbe(t.ID), kind).seen
		}
		out[i] = &deliveryBaseline{
			ScreenOK: screenOK,
			Seen:     seen,
			Log:      logCursor,
			LogOK:    logOK,
			Nonce:    nonce,
		}
	}
	return out
}

func receiptProbe(id string) string { return "#" + id + " · " }

func receiptOnScreen(text, kind, id string) bool {
	return receiptOnScreenWithBaseline(text, kind, id, nil)
}

func receiptOnScreenWithBaseline(text, kind, id string, baseline *deliveryBaseline) bool {
	if baseline != nil && !baseline.ScreenOK {
		return false
	}
	look := screenPrompt(text, receiptProbe(id), kind)
	if look.typed != 0 {
		return false
	}
	minSeen := 0
	if baseline != nil {
		minSeen = baseline.Seen
	}
	return look.seen > minSeen || (baseline == nil && look.queued > 0)
}

// A pane which has closed can no longer give evidence for the receipt.
func (sp *Super) receiptScreen(ctx context.Context, pane string) (text string, screenOK, logAllowed bool, reject string) {
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	res, err := sp.s.herdr.Read(readCtx, pane, "recent_unwrapped", "text", promptReadLines)
	if err == nil {
		return res.Text, true, true, ""
	}
	var he *HerdrError
	if errors.As(err, &he) && he.Code == "pane_not_found" {
		// The pane died or was replaced: pane-id equality must not fall back
		// to reading a different generation, and no log cursor exists either.
		return "", false, false, rejectClassPane
	}
	// The pane is still known but its node cannot be reached: evidence could
	// not be read back over the connection rather than being absent.
	return "", false, true, rejectClassNetwork
}

func (sp *Super) checkBaselineLog(ctx context.Context, pane, id string, baseline *deliveryBaseline, prev promptEventCursor) (bool, promptEventCursor, bool) {
	if !baseline.canCheckLog() {
		return false, promptEventCursor{}, false
	}
	mark := baseline.Log
	if prev.Generation == mark.Generation && prev.Offset > mark.Offset && prev.Anchor != "" {
		mark = prev
	}
	mark.Nonce = baseline.Nonce
	result := sp.s.promptEventsWithMode(ctx, pane, []string{id}, mark, true)
	if !result.Strict {
		return false, promptEventCursor{}, false
	}
	return slices.Contains(result.Found, id), result.Cursor, result.Broken
}

func (sp *Super) invalidateAttemptLogBaseline(target string, list []*Trigger, match func(deliveryAttempt) bool) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.invalidateAttemptLogBaselineLocked(target, list, match)
}

func (sp *Super) invalidateAttemptLogBaselineLocked(target string, list []*Trigger, match func(deliveryAttempt) bool) bool {
	var targets []*Trigger
	var bases []*deliveryBaseline
	for _, t := range list {
		a, ok := t.Deliveries[target]
		if ok && a.Baseline != nil && (match == nil || match(a)) {
			sp.markLogBaselineBrokenLocked(t.ID, a.Baseline)
			if a.Baseline.LogOK {
				targets = append(targets, t)
				bases = append(bases, a.Baseline)
			}
		}
	}
	if len(targets) == 0 {
		return true
	}
	if !sp.updateDeliveryLocked(targets, nil, func(t *Trigger) {
		a := t.Deliveries[target]
		if a.Baseline != nil {
			cp := *a.Baseline
			cp.LogOK = false
			a.Baseline = &cp
			t.Deliveries[target] = a
		}
	}) {
		return false
	}
	for i, t := range targets {
		sp.clearLogBaselineBrokenLocked(t.ID, bases[i])
	}
	return true
}

func (sp *Super) invalidateReceiptLogBaselineLocked(t *Trigger, r *deliveryReceipt) bool {
	if t.Status != "failed" || t.Receipt != r || r == nil || r.Baseline == nil || !sp.currentReceiptLocked(t) {
		return true
	}
	base := r.Baseline
	sp.markLogBaselineBrokenLocked(t.ID, base)
	if !base.LogOK {
		return true
	}
	if !sp.updateDeliveryLocked([]*Trigger{t}, nil, func(t *Trigger) {
		nr := *t.Receipt
		cp := *nr.Baseline
		cp.LogOK = false
		nr.Baseline = &cp
		t.Receipt = &nr
	}) {
		return false
	}
	sp.clearLogBaselineBrokenLocked(t.ID, base)
	return true
}

func (sp *Super) retryLogCheck(target, pane string, list []*Trigger, baseline *deliveryBaseline) func(context.Context) bool {
	if !baseline.canCheckLog() {
		return func(context.Context) bool { return false }
	}
	id := list[0].ID
	var prev promptEventCursor
	broken := false
	return func(ctx context.Context) bool {
		if broken {
			return false
		}
		logCtx, cancel := context.WithTimeout(ctx, promptLogWait)
		defer cancel()
		ok, cursor, isBroken := sp.checkBaselineLog(logCtx, pane, id, baseline, prev)
		if isBroken {
			broken = true
			baseline.LogOK = false
			sp.invalidateAttemptLogBaseline(target, list, func(a deliveryAttempt) bool {
				return a.Pane == pane && a.Baseline != nil && a.Baseline.Log == baseline.Log
			})
			return false
		}
		if cursor.Generation == baseline.Log.Generation && cursor.Offset > prev.Offset && cursor.Anchor != "" {
			prev = cursor
		}
		return ok
	}
}

func (sp *Super) readReceiptEvidence(ctx context.Context, pane, kind string, ids []string, marks map[string]promptEventCursor, baselines map[string]*deliveryBaseline) receiptEvidence {
	text, screenOK, logAllowed, screenReject := sp.receiptScreen(ctx, pane)
	found := make(map[string]bool, len(ids))
	var plainMissing, anchoredMissing []string
	for _, id := range ids {
		b := baselines[id]
		if receiptOnScreenWithBaseline(text, kind, id, b) {
			found[id] = true
			continue
		}
		if b == nil {
			plainMissing = append(plainMissing, id)
		} else if b.canCheckLog() {
			anchoredMissing = append(anchoredMissing, id)
		}
	}
	if !logAllowed || (len(plainMissing) == 0 && len(anchoredMissing) == 0) {
		return receiptEvidence{screen: text, screenOK: screenOK, screenReject: screenReject, found: found}
	}

	logCtx, cancel := context.WithTimeout(ctx, promptLogWait)
	defer cancel()
	ev := receiptEvidence{screen: text, screenOK: screenOK, screenReject: screenReject, found: found}
	if len(plainMissing) > 0 {
		// All requested IDs must have covered the prefix before the shared mark.
		mark := marks[plainMissing[0]]
		for _, id := range plainMissing[1:] {
			prev := marks[id]
			if prev.Generation != mark.Generation {
				mark = promptEventCursor{}
				break
			}
			mark.Offset = min(mark.Offset, prev.Offset)
		}
		result := sp.s.promptEvents(logCtx, pane, plainMissing, mark)
		for _, id := range result.Found {
			found[id] = true
		}
		ev.mark, ev.legacy = result.Cursor, result.Found == nil
	}
	if len(anchoredMissing) > 0 {
		ev.idMarks = make(map[string]promptEventCursor, len(anchoredMissing))
		for _, id := range anchoredMissing {
			ok, cursor, broken := sp.checkBaselineLog(logCtx, pane, id, baselines[id], marks[id])
			if ok {
				found[id] = true
			}
			if broken {
				if ev.broken == nil {
					ev.broken = map[string]bool{}
				}
				ev.broken[id] = true
			}
			if cursor.Generation != "" {
				ev.idMarks[id] = cursor
			}
		}
	}
	return ev
}

func (sp *Super) receiptFound(ctx context.Context, pane, id string, evidence receiptEvidence, baseline *deliveryBaseline) bool {
	return evidence.found[id] || baseline == nil && evidence.legacy && ctx.Err() == nil && sp.inLog(ctx, pane, "\n"+receiptProbe(id))
}
