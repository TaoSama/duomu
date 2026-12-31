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

func (sp *Super) healthyRouterFallbackLocked() *routerFallbackRuntime {
	if !sp.st.Settings.RouterFailover.Enabled || sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe {
		return nil
	}
	rt := sp.routerFallback.clone()
	key := sp.currentRouterTargetLocked().key()
	after := rt.Cooldowns[key]
	changed := !rt.SameAliasSessionHealthy || rt.SameAliasConsecutiveFails != 0 || after.ConsecutiveExhaustions != 0
	rt.SameAliasSessionHealthy, rt.SameAliasConsecutiveFails = true, 0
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
