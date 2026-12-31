package duomu

import (
	"context"
	"log"
	"time"
)

func (sp *Super) routerQuotaSessionLocked(pane string) string {
	if agent, ok := sp.cachedRouterLiveLocked(sp.now()); ok && agent.Pane == pane {
		return agent.Session
	}
	return ""
}

func (sp *Super) routerFallbackBlocksDelivery() bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe
}

func (sp *Super) tickRouterFallback(parent context.Context) {
	sp.mu.Lock()
	rt := sp.routerFallback
	if (!sp.st.Settings.RouterFailover.Enabled && rt.Intent == nil) || sp.st.Settings.Paused ||
		sp.routerStartupCancelled || (rt.Intent != nil && rt.Intent.State == coldSwitchInterrupted) {
		sp.mu.Unlock()
		return
	}
	reconcile := rt.Intent != nil && !sp.routerLaunching &&
		(rt.Intent.State != coldSwitchAwaitingReceipt || sp.listedRouterPaneLocked() != rt.Intent.NewPane)
	cascade := rt.CascadeProbe && !sp.routerCascadeRunning
	if cascade {
		sp.routerCascadeRunning = true
	}
	if !cascade && !reconcile {
		sp.advanceRouterCooldownLocked(sp.now())
	}
	auto := sp.st.Settings.RouterFailover.AutoRestore
	phase := sp.routerFallback.Phase
	sp.mu.Unlock()
	if reconcile {
		sp.reconcileColdSwitch(parent)
	}
	if cascade {
		go sp.continueRouterQuotaCascade(parent, rt.SwitchGen)
	}
	if !reconcile && !cascade && auto && (phase == fallbackReady || phase == fallbackExhausted) {
		go sp.autoRestorePrimaryRouter(parent)
	}
	if !reconcile && !cascade && auto && phase == fallbackExhausted {
		go sp.resumeRouterOnSpare(parent)
	}
}

func (sp *Super) continueRouterQuotaCascade(ctx context.Context, gen uint64) {
	restored := sp.probePrimaryForCascade(ctx)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.routerCascadeRunning = false
	rt := sp.routerFallback
	if restored || !rt.CascadeProbe || rt.SwitchGen != gen || sp.routerStartupCancelled || ctx.Err() != nil {
		return
	}
	if err := sp.routeAfterQuotaLocked(rt.clone(), sp.currentRouterTargetLocked(), sp.now(), rt.CascadePane, rt.CascadeSession, nil); err != nil {
		log.Printf("continue Router quota fallback: %v", err)
	}
}

func (sp *Super) advanceRouterCooldownLocked(now time.Time) {
	rt := sp.routerFallback
	if !rt.Active && rt.Phase != fallbackExhausted {
		return
	}
	primary := rt.Cooldowns[rt.Primary.key()]
	primaryDue := !primary.CooldownEnd.IsZero() && !now.Before(primary.CooldownEnd)
	var due time.Time
	if primaryDue {
		due = primary.CooldownEnd
	}
	if rt.Phase == fallbackExhausted {
		for _, item := range rt.Cooldowns {
			if item.CooldownEnd.After(due) && !item.CooldownEnd.After(now) {
				due = item.CooldownEnd
			}
		}
	}
	if due.IsZero() || !due.After(rt.PrimaryReadyNotifiedAt) {
		return
	}
	if rt.Phase != fallbackExhausted {
		rt.Phase = fallbackReady
	}
	rt.PrimaryReadyNotifiedAt = now
	if err := sp.commitRouterFallbackLocked(rt); err != nil {
		log.Printf("record Router cooldown expiry: %v", err)
		return
	}
	if sp.st.Settings.RouterFailover.AutoRestore {
		return // Duomu checks by itself, and says so once it is back
	}
	sp.notifyRouterTransitionLocked(&Entry{Text: "主会话通道冷却已到期，可以试探恢复", Tone: "info"}, true)
}

// An outage is announced when every channel has run out and when a backup first
// carries on, then not again until a turn ends well.
const (
	resumeNoticeDue  = "due"
	resumeNoticeSent = "sent"
)

// recoveredRouterSpareLocked is the first backup to carry on with once every
// channel has run out. A primary that is due gets its own check first.
func (sp *Super) recoveredRouterSpareLocked(now time.Time) (routerTargetRef, bool) {
	rt := sp.routerFallback
	due := rt.Cooldowns[rt.Primary.key()].CooldownEnd
	if rt.Phase != fallbackExhausted || !sp.st.Settings.RouterFailover.AutoRestore || sp.routerProbeRunning ||
		sp.routerPrimaryProbeAllowedLocked(routerProbeOnly, liveAgent{}, now) != nil || !rt.canAutoTransitionLocked(now) ||
		!due.After(now) && now.Before(due.Add(routerProbeTTL)) {
		return routerTargetRef{}, false
	}
	if agent, _ := sp.cachedRouterLiveLocked(time.Now()); sp.routerInUseLocked(agent, now) {
		return routerTargetRef{}, false
	}
	for _, slot := range sp.st.Settings.RouterFailover.Chain {
		target := slot.target()
		cooldown := rt.Cooldowns[target.key()]
		if !slot.Enabled || cooldown.CooldownEnd.After(now) || now.Sub(cooldown.LastProbeAt) < routerProbeTTL {
			continue
		}
		if _, err := sp.s.herdr.machine(target.Machine); err == nil {
			return target, true
		}
	}
	return routerTargetRef{}, false
}

// resumeRouterOnSpare carries on with the first backup that recovers after
// every channel has run out. It checks the backup first: one that is still
// limited cools on without a new session or a word to the user.
func (sp *Super) resumeRouterOnSpare(ctx context.Context) {
	sp.mu.Lock()
	target, ok := sp.recoveredRouterSpareLocked(sp.now())
	sp.mu.Unlock()
	if !ok {
		return
	}
	if err := sp.refreshRouterProbeSource(ctx); err != nil {
		return // the next tick asks again
	}
	sp.mu.Lock()
	now := sp.now()
	again, ok := sp.recoveredRouterSpareLocked(now)
	if !ok || again.key() != target.key() {
		sp.mu.Unlock()
		return
	}
	next, key := sp.routerFallback.clone(), target.key()
	ensureMap(&next.Cooldowns)
	cooldown := next.Cooldowns[key]
	cooldown.Key, cooldown.LastProbeAt = key, now
	next.Cooldowns[key] = cooldown
	if err := sp.commitRouterFallbackLocked(next); err != nil {
		sp.mu.Unlock()
		log.Printf("check recovered Router backup: %v", err)
		return
	}
	snap, _, err := sp.routerProbeSnapshotLocked()
	if err != nil {
		sp.mu.Unlock()
		return // the pane changed: the next check starts from the new one
	}
	sp.routerProbeRunning = true
	sp.mu.Unlock()

	result := sp.probeRouterTarget(ctx, target, nil)
	sourceErr := sp.refreshRouterProbeSource(ctx)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.routerProbeRunning = false
	current, agent, err := sp.routerProbeSnapshotLocked()
	if sourceErr != nil || ctx.Err() != nil || err != nil || current != snap || sp.routerInUseLocked(agent, sp.now()) ||
		sp.routerPrimaryProbeAllowedLocked(routerProbeOnly, liveAgent{}, sp.now()) != nil {
		return
	}
	if err := sp.finishRouterSpareCheckLocked(target, result); err != nil {
		log.Printf("carry on with recovered Router backup: %v", err)
	}
}

func (sp *Super) finishRouterSpareCheckLocked(target routerTargetRef, result routerQuotaProbe) error {
	now, key := sp.now(), target.key()
	next := sp.routerFallback.clone()
	cooldown := next.Cooldowns[key]
	cooldown.LastProbeResult = result.Status
	if result.Status == probeLimited || result.Status == probeError {
		cooldown.cool(sp.st.Settings.RouterFailover, now, result.ResetAt, result.Source, result.ResetWindowKind)
	}
	next.Cooldowns[key] = cooldown
	if result.Status != probeHealthy && result.Status != probeUnsupported {
		return sp.commitRouterFallbackLocked(next)
	}
	snap, _, err := sp.routerProbeSnapshotLocked()
	if err != nil {
		return err
	}
	next.HopsThisOutage = 1
	next.RecentTransitions = append(next.RecentTransitions, routerTransitionStamp{now, fallbackCrossSlot})
	if next.ResumeNotice == "" {
		next.ResumeNotice = resumeNoticeDue
	}
	return sp.planRouterColdSwitchLocked(next, target, false, time.Time{}, snap.ActivePane, snap.ActiveSession)
}

func (sp *Super) healthyRouterFallbackLocked() *routerFallbackRuntime {
	if !sp.st.Settings.RouterFailover.Enabled || sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe {
		return nil
	}
	rt := sp.routerFallback.clone()
	key := sp.currentRouterTargetLocked().key()
	after := rt.Cooldowns[key]
	changed := !rt.SameAliasSessionHealthy || rt.SameAliasConsecutiveFails != 0 || after.ConsecutiveExhaustions != 0 || rt.ResumeNotice != ""
	rt.SameAliasSessionHealthy, rt.SameAliasConsecutiveFails, rt.ResumeNotice = true, 0, ""
	if after.ConsecutiveExhaustions != 0 {
		after.ConsecutiveExhaustions = 0
		rt.Cooldowns[key] = after
	}
	if rt.SameAliasAttempts > 0 && !sp.now().Before(rt.LastSameAliasAt.Add(2*time.Minute)) {
		rt.SameAliasAttempts, changed = 0, true
	}
	if !changed {
		return nil
	}
	return &rt
}
