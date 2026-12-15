package duomu

import (
	"context"
	"errors"
	"log"
	"slices"
	"time"
)

const (
	// defaultDeliveryBaselineTimeout bounds the parallel screen and transcript
	// baseline reads. The two branches run concurrently, so the budget covers
	// the slower branch rather than their sum; 2s aligns with promptLogWait.
	defaultDeliveryBaselineTimeout      = 2 * time.Second
	defaultDeliveryPromptTimeout        = 10 * time.Second
	defaultDeliveryBaselineWarnInterval = 30 * time.Second
)

func retryBaselineReadKey(pane string) string { return "retry:" + pane }

func (sp *Super) deliveryBaselineBudget() time.Duration {
	if sp != nil && sp.deliveryBaselineTimeout > 0 {
		return sp.deliveryBaselineTimeout
	}
	return defaultDeliveryBaselineTimeout
}

func (sp *Super) deliveryPromptBudget() time.Duration {
	if sp != nil && sp.deliveryPromptTimeout > 0 {
		return sp.deliveryPromptTimeout
	}
	return defaultDeliveryPromptTimeout
}

func (sp *Super) tryStartBaselineRead(key string) bool {
	if sp == nil {
		return false
	}
	sp.baselineMu.Lock()
	defer sp.baselineMu.Unlock()
	if sp.baselineInFlight == nil {
		sp.baselineInFlight = map[string]bool{}
	}
	if sp.baselineInFlight[key] {
		return false
	}
	sp.baselineInFlight[key] = true
	return true
}

func (sp *Super) finishBaselineRead(key string) {
	if sp == nil {
		return
	}
	sp.baselineMu.Lock()
	delete(sp.baselineInFlight, key)
	sp.baselineMu.Unlock()
}

// baselineWarnAllowedLocked applies the per-pane warning throttle and records
// the emission time. Caller holds baselineMu.
func (sp *Super) baselineWarnAllowedLocked(key string, now time.Time) bool {
	if sp.baselineWarnAt == nil {
		sp.baselineWarnAt = map[string]time.Time{}
	}
	for k, at := range sp.baselineWarnAt {
		if at.After(now) || !at.Add(defaultDeliveryBaselineWarnInterval).After(now) {
			delete(sp.baselineWarnAt, k)
		}
	}
	last := sp.baselineWarnAt[key]
	if !last.IsZero() && now.Sub(last) < defaultDeliveryBaselineWarnInterval {
		return false
	}
	sp.baselineWarnAt[key] = now
	return true
}

func (sp *Super) warnDeliveryBaselineTimeout(key, pane string, budget time.Duration, reason string) {
	if sp == nil {
		return
	}
	now := sp.now()
	sp.baselineMu.Lock()
	emit := sp.baselineWarnAllowedLocked(key, now)
	sp.baselineMu.Unlock()
	if emit {
		log.Printf("retry baseline for %s skipped (%s, budget=%v); using an empty baseline", pane, reason, budget)
	}
}

// warnRetryBaselineDeferred reports a retry that cannot be anchored by either
// receipt channel and is held for the next tick. It has its own throttle slot
// so the defer decision stays visible even when the capture timeout warning
// already consumed the shared read-key throttle.
func (sp *Super) warnRetryBaselineDeferred(key, pane string) {
	if sp == nil {
		return
	}
	now := sp.now()
	sp.baselineMu.Lock()
	emit := sp.baselineWarnAllowedLocked(key+":defer", now)
	sp.baselineMu.Unlock()
	if emit {
		log.Printf("retry baseline for %s has neither screen nor log anchor; deferring the retry to the next tick", pane)
	}
}

func emptyRetryBaselines(list []*Trigger) []*deliveryBaseline {
	nonce := retryNonce()
	out := make([]*deliveryBaseline, len(list))
	for i := range list {
		out[i] = &deliveryBaseline{Nonce: nonce}
	}
	return out
}

// deferRetryBaseline holds a rejected retry without submitting it blind. The
// durable hold deadline bounds this wait: on expiry the ordinary unknown
// settlement releases the Router turn or worker brief and lets later work run.
// The capture runs without sp.mu, so cancellation and delivery ownership must
// be checked again before changing persistent state.
func (sp *Super) deferRetryBaseline(ctx context.Context, target, pane string, list []*Trigger) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}

	var currentWorker *Worker
	var currentTurn *routerTurn
	if target == routerName {
		currentTurn = sp.routerTurn
		if currentTurn == nil || currentTurn.Pane != pane {
			return
		}
	} else {
		currentWorker = sp.st.Workers[target]
		if currentWorker == nil || currentWorker.Stopped || currentWorker.stopping || currentWorker.Ended ||
			(currentWorker.PaneID != "" && currentWorker.PaneID != pane) {
			return
		}
	}
	active := make([]*Trigger, 0, len(list))
	for _, t := range list {
		if t == nil || t.Status != "queued" || !slices.Contains(t.Targets, target) || t.Deliveries[target].Pane != "" {
			continue
		}
		if !sp.retryingDeliveryLocked(target, t) {
			continue
		}
		active = append(active, t)
	}
	list = active
	if len(list) == 0 {
		return
	}
	now := sp.now()
	holdUntil, nextAt, expired := retryHoldSchedule(list, now)
	if expired {
		sp.finishDeliveryLocked(target, list, false, "重试前无法读取终端屏幕和会话日志基线，未自动重发，请核对会话")
		return
	}
	sp.warnRetryBaselineDeferred(retryBaselineReadKey(pane), pane)
	var worker *Worker
	var progress *routerProgress
	if target == routerName {
		next := *currentTurn
		next.RetryAt = nextAt
		progress = &routerProgress{turn: &next, fresh: sp.routerFresh}
	} else {
		next := *currentWorker
		next.ResumeAt = nextAt
		worker = &next
	}
	if sp.updateDeliveryStateLocked(list, nil, worker, progress, func(t *Trigger) {
		delete(t.Deliveries, target)
		t.RetryAt, t.RetryHoldUntil = nextAt, holdUntil
	}) {
		sp.changed()
	}
}

// captureRetryBaselines bounds all screen and transcript reads together. Disk
// reads cannot always observe cancellation, so completion is selected separately
// and a late result is discarded into a buffered channel.
func (sp *Super) captureRetryBaselines(ctx context.Context, pane string, list []*Trigger) []*deliveryBaseline {
	return sp.captureRetryBaselinesWith(ctx, pane, list, sp.captureRetryBaselinesSync)
}

func (sp *Super) captureRetryBaselinesWith(ctx context.Context, pane string, list []*Trigger, capture func(context.Context, string, []*Trigger) []*deliveryBaseline) []*deliveryBaseline {
	if len(list) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := retryBaselineReadKey(pane)
	if !sp.tryStartBaselineRead(key) {
		sp.warnDeliveryBaselineTimeout(key, pane, sp.deliveryBaselineBudget(), "previous read still in flight")
		return emptyRetryBaselines(list)
	}
	bctx, cancel := context.WithTimeout(ctx, sp.deliveryBaselineBudget())
	defer cancel()
	results := make(chan []*deliveryBaseline, 1)
	go func() {
		defer sp.finishBaselineRead(key)
		results <- capture(bctx, pane, list)
	}()
	select {
	case out := <-results:
		return out
	case <-bctx.Done():
		sp.warnDeliveryBaselineTimeout(key, pane, sp.deliveryBaselineBudget(), bctx.Err().Error())
		return emptyRetryBaselines(list)
	}
}

// deliveryPromptContext preserves a longer parent deadline and guarantees at
// least the fallback budget when that deadline is too short or already spent.
// Explicit cancellation, such as hub shutdown, always propagates.
func (sp *Super) deliveryPromptContext(ctx context.Context) (context.Context, context.CancelFunc) {
	budget := sp.deliveryPromptBudget()
	if ctx == nil {
		return context.WithTimeout(context.Background(), budget)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) >= budget {
		return ctx, func() {}
	} else if !ok {
		return context.WithTimeout(ctx, budget)
	}

	pctx, pcancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			pcancel()
		}
	})
	// Cancellation can race with installing AfterFunc. Recheck synchronously so
	// an already-canceled parent never yields a detached, still-live prompt.
	if errors.Is(ctx.Err(), context.Canceled) {
		stop()
		pcancel()
	}
	return pctx, func() {
		stop()
		pcancel()
	}
}
