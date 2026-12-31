package duomu

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"
)

const (
	fallbackRotating   = "rotating_same_alias"
	fallbackRotated    = "same_alias_active"
	fallbackSwitching  = "switching"
	fallbackActive     = "active"
	fallbackReady      = "primary_ready"
	fallbackExhausted  = "exhausted"
	fallbackSameFail   = "same_alias_fail"
	fallbackCrossSlot  = "cross_slot"
	fallbackMinSpacing = 15 * time.Second
)

func (rt *routerFallbackRuntime) pruneFailures(now time.Time) int {
	cutoff := now.Add(-time.Hour)
	rt.RecentTransitions = slices.DeleteFunc(rt.RecentTransitions, func(stamp routerTransitionStamp) bool {
		return !stamp.At.After(cutoff)
	})
	cross := 0
	for _, stamp := range rt.RecentTransitions {
		if stamp.Kind == fallbackCrossSlot {
			cross++
		}
	}
	return cross
}

func (rt *routerFallbackRuntime) canAutoTransitionLocked(now time.Time) bool {
	return rt.pruneFailures(now) < 4 && len(rt.RecentTransitions) < 6
}

func (rt *routerFallbackRuntime) clearSameAlias() {
	rt.SameAliasAttempts, rt.SameAliasConsecutiveFails, rt.SameAliasTotalRotations = 0, 0, 0
	rt.SameAliasMax, rt.SameAliasSessionHealthy = 0, false
	rt.LastSameAliasAt, rt.SameAliasBannerDismiss = time.Time{}, false
	rt.LastConfirmedAccount = nil
}

func (rt *routerFallbackRuntime) recordSameAlias(now time.Time, target routerTargetRef, verdict routerQuotaVerdict, ev *confirmedAccountEvidence) (time.Duration, string) {
	if verdict == quotaPoolExhausted {
		return 0, "pool_exhausted"
	}
	if target.AccountMode != RouterAccountPool {
		return 0, "single_exhausted"
	}
	if repeatedRouterAccount(rt.LastConfirmedAccount, ev) {
		return 0, "same_account_repeat"
	}
	wait := fallbackMinSpacing
	if target.SameAliasMaxRetries == SameAliasRetriesUnlimited {
		if rt.SameAliasSessionHealthy {
			if rt.pruneFailures(now) >= 4 {
				return 0, "hourly_cross_slot_cap"
			}
		} else {
			rt.SameAliasConsecutiveFails++
			if rt.SameAliasConsecutiveFails >= SameAliasStormCap {
				return 0, "same_alias_storm_cap"
			}
			if !rt.canAutoTransitionLocked(now) {
				return 0, "hourly_breaker"
			}
			waits := [...]time.Duration{fallbackMinSpacing, fallbackMinSpacing, 30 * time.Second, time.Minute}
			wait = waits[rt.SameAliasConsecutiveFails-1]
			rt.RecentTransitions = append(rt.RecentTransitions, routerTransitionStamp{now, fallbackSameFail})
		}
	} else {
		if rt.SameAliasSessionHealthy && !now.Before(rt.LastSameAliasAt.Add(2*time.Minute)) {
			rt.SameAliasAttempts = 0
		}
		if rt.SameAliasAttempts >= target.SameAliasMaxRetries {
			return 0, "same_alias_cap_reached"
		}
		if !rt.canAutoTransitionLocked(now) {
			return 0, "hourly_breaker"
		}
		rt.SameAliasAttempts++
		rt.RecentTransitions = append(rt.RecentTransitions, routerTransitionStamp{now, fallbackSameFail})
	}
	rt.SameAliasTotalRotations++
	rt.SameAliasSessionHealthy, rt.SameAliasBannerDismiss = false, false
	rt.SameAliasMax, rt.LastSameAliasAt, rt.LastConfirmedAccount = target.SameAliasMaxRetries, now, ev
	return wait, ""
}

// failoverCooldownLadder multiplies the base cooldown for each consecutive
// failure; the last step repeats.
var failoverCooldownLadder = [...]time.Duration{1, 1, 2, 2, 4}

const (
	failoverCooldownMax  = time.Hour
	aliasMissingCooldown = 5 * time.Minute
)

// failoverBackoff is how long a channel cools when nothing said when it will
// be back. The main assistant, dispatches and small models all use it.
func failoverBackoff(baseMinutes, previous int) time.Duration {
	if baseMinutes <= 0 {
		baseMinutes = 15
	}
	step := failoverCooldownLadder[min(previous, len(failoverCooldownLadder)-1)]
	return min(time.Duration(baseMinutes)*time.Minute*step, failoverCooldownMax)
}

func routerCooldownDuration(policy RouterFailoverPolicy, now, reset time.Time, previous int) time.Duration {
	capHours := policy.MaxCooldownHours
	if capHours == 0 {
		capHours = 168
	}
	if policy.RespectReset && reset.After(now) {
		return min(max(reset.Add(2*time.Minute).Sub(now), failoverBackoff(policy.BaseCooldownMinutes, 0)), time.Duration(capHours)*time.Hour)
	}
	return failoverBackoff(policy.BaseCooldownMinutes, previous)
}

// cool applies one failure, or one check that found the limit. Those that come
// while the channel cools belong to that cooldown: sessions sharing an account
// fail together. Only a later reset time moves its end.
func (cd *routerCooldownEntry) cool(policy RouterFailoverPolicy, now, reset time.Time, source, window string) {
	named := policy.RespectReset && reset.After(now)
	end := now.Add(routerCooldownDuration(policy, now, reset, cd.ConsecutiveExhaustions))
	if cd.CooldownEnd.After(now) {
		if !named || !end.After(cd.CooldownEnd) {
			return
		}
	} else {
		cd.ConsecutiveExhaustions++
	}
	if !named {
		source, window = "backoff_ladder", ""
	}
	cd.CooldownEnd, cd.CooldownSource, cd.ResetWindowKind = end, source, window
}

// capLadderCooldowns shortens cooldowns saved under the former ladder, which ran
// up to a day. Those that follow a named reset time keep it.
func capLadderCooldowns(cooldowns map[string]routerCooldownEntry, now time.Time) {
	for key, entry := range cooldowns {
		if entry.CooldownSource != "backoff_ladder" {
			continue
		}
		failed := entry.ExhaustedAt
		if (entry.LastProbeResult == probeLimited || entry.LastProbeResult == probeError) && entry.LastProbeAt.After(failed) {
			failed = entry.LastProbeAt
		}
		if failed.After(now) { // the clock went back
			failed = now
		}
		if limit := failed.Add(failoverCooldownMax); entry.CooldownEnd.After(limit) {
			entry.CooldownEnd = limit
			cooldowns[key] = entry
		}
	}
}

func (sp *Super) setRouterCooldownLocked(rt *routerFallbackRuntime, target routerTargetRef, now time.Time, reason, raw string, ev *confirmedAccountEvidence) {
	key := target.key()
	before := rt.Cooldowns[key]
	reset, hint := extractQuotaResetHint(raw, now)
	var window, source string
	policy := sp.st.Settings.RouterFailover
	if policy.RespectReset {
		reset, window, source = computeBlockingResetAt(now, reset, sp.routerFallbackUsageAccount(target, ev), sp.routerProbeModelPool(target))
	}
	ensureMap(&rt.Cooldowns)
	next := routerCooldownEntry{
		Key: key, AccountMode: string(target.AccountMode), ExhaustReason: reason, ExhaustedAt: now,
		CooldownEnd: before.CooldownEnd, CooldownSource: before.CooldownSource, ResetWindowKind: before.ResetWindowKind,
		ResetHint: hint, ConsecutiveExhaustions: before.ConsecutiveExhaustions,
	}
	next.cool(policy, now, reset, source, window)
	if reason == "alias_missing" && !before.CooldownEnd.After(now) {
		next.CooldownEnd = now.Add(aliasMissingCooldown)
	}
	if ev != nil {
		next.AccountKey, next.PoolKey = ev.EndpointProvider+":"+ev.AccountHash, ev.PoolKey
	}
	rt.Cooldowns[key] = next
	if rt.Primary.key() == key {
		rt.PrimaryReadyNotifiedAt, rt.ReadyDismissedAt = time.Time{}, time.Time{}
	}
}

func (sp *Super) planRouterColdSwitchLocked(next routerFallbackRuntime, target routerTargetRef, sameAlias bool, notBefore time.Time, oldPane, oldSession string, rows ...*Entry) error {
	return sp.commitRouterColdSwitchLocked(next, target, sameAlias, notBefore, oldPane, oldSession, nil, rows)
}

func (sp *Super) commitRouterColdSwitchLocked(next routerFallbackRuntime, target routerTargetRef, sameAlias bool, notBefore time.Time, oldPane, oldSession string, rejected []*Trigger, rows []*Entry) error {
	return sp.commitRouterColdSwitchSettingsLocked(next, target, sameAlias, notBefore, oldPane, oldSession, rejected, rows, nil, next.Intent != nil && next.Intent.Recovery && !next.Intent.Published)
}

func (sp *Super) commitRouterColdSwitchSettingsLocked(next routerFallbackRuntime, target routerTargetRef, sameAlias bool, notBefore time.Time, oldPane, oldSession string, rejected []*Trigger, rows []*Entry, settings *Settings, recovery bool) error {
	if err := sp.ensureRouterHubIDLocked(); err != nil {
		return err
	}
	now := sp.now()
	next.HubInstanceID = sp.routerFallback.HubInstanceID
	next.SwitchGen++
	if next.Primary.Kind == "" {
		next.Primary = primaryRouterTarget(sp.st.Settings)
	}
	next.Phase, next.RecoveryEntryID = fallbackSwitching, ""
	next.CascadeProbe, next.CascadePane, next.CascadeSession = false, "", ""
	if sameAlias {
		next.Phase = fallbackRotating
	}
	next.Intent = &routerSwitchIntent{
		Gen: next.SwitchGen, State: coldSwitchPlanned, Target: target, TargetSlotID: target.SlotID,
		TargetActive: target.SlotID != "", SameAlias: sameAlias, OldPane: oldPane, OldSession: oldSession,
		NotBefore: notBefore, UpdatedAt: now, Recovery: recovery,
		// The old session has been idle since the outage, unless someone uses it.
		KeepOldAtWork: sp.routerFallback.Phase == fallbackExhausted,
	}
	if next.PendingTail == nil {
		next.PendingTail = sp.newColdSwitchTailLocked(next.SwitchGen, now)
	} else {
		tail := *next.PendingTail
		tail.Gen = next.SwitchGen
		next.PendingTail = &tail
	}
	text := "正在切换通道"
	if sameAlias {
		text = "正在同通道开新会话接续"
	}
	notice := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: text, Tone: "info", At: now}
	if err := sp.persistRouterQuotaProgressLocked(next, rejected, notice, rows, settings); err != nil {
		return err
	}
	sp.routerProblem = ""
	sp.wakeRouterLoop()
	return nil
}

func (sp *Super) persistRouterQuotaProgressLocked(next routerFallbackRuntime, rejected []*Trigger, notice *Entry, rows []*Entry, settings ...*Settings) error {
	var turn *routerTurn
	if sp.routerTurn != nil && (len(sp.routerTurn.Triggers) > 0 || sp.routerTurn.Handoff != "") {
		copied := *sp.routerTurn
		copied.Rejected, copied.RetryAt = nil, time.Time{}
		copied.Failed, copied.HandoffUnconfirmed, copied.HandoffPane = true, false, ""
		copied.FailClass, copied.FailReason = "quota", ""
		turn = &copied
	}
	progress := &routerProgress{turn: turn, fresh: sp.routerFresh, fallback: &next}
	if len(settings) != 0 {
		progress.settings = settings[0]
	}
	updates := make([]Trigger, len(rejected))
	for i, t := range rejected {
		updated := *t
		updated.Deliveries = maps.Clone(t.Deliveries)
		delete(updated.Deliveries, routerName)
		updated.Status = "queued"
		updated.RetryAt, updated.RetryHoldUntil = time.Time{}, time.Time{}
		updates[i] = updated
	}
	if err := sp.saveDeliveryProgressLocked(updates, notice, nil, progress, rows...); err != nil {
		return err
	}
	progress.publish(sp)
	for i, t := range rejected {
		*t = updates[i]
	}
	for _, row := range rows {
		if _, idx := sp.entryLocked(row.ID); idx >= 0 {
			sp.st.Entries[idx] = row
		}
	}
	if notice != nil {
		sp.appendEntryLocked(notice)
	}
	return nil
}

func (sp *Super) handleRouterQuotaLocked(pane, session, raw string, rejected []*Trigger) bool {
	recognized, _ := sp.handleRouterQuotaOutcomeLocked(pane, session, raw, rejected)
	return recognized
}

// handleRouterQuotaOutcomeLocked separates quota recognition from durable
// failover state persistence so callers with terminal side effects (such as
// dismissing an interactive dialog) only act after the transition commits.
func (sp *Super) handleRouterQuotaOutcomeLocked(pane, session, raw string, rejected []*Trigger) (recognized, committed bool) {
	if !sp.st.Settings.RouterFailover.Enabled {
		return false, false
	}
	verdict := classifyRouterQuotaError(raw)
	if verdict == quotaNone {
		return false, false
	}
	old := sp.routerFallback
	if sp.routerFallbackBlocksLaunchLocked() || old.CascadeProbe {
		return true, false
	}
	now := sp.now()
	next := old.clone()
	target := sp.currentRouterTargetLocked()
	if !next.Active && isLockedAccount429(raw) {
		next.SuggestPool = true
	}
	ev := sp.routerQuotaEvidence(target, session, raw, now)
	wait, reason := next.recordSameAlias(now, target, verdict, ev)
	if wait > 0 {
		if err := sp.commitRouterColdSwitchLocked(next, target, true, now.Add(wait), pane, session, rejected, nil); err != nil {
			log.Printf("persist Router account rotation: %v", err)
			return true, false
		}
		return true, true
	}
	sp.setRouterCooldownLocked(&next, target, now, reason, raw, ev)
	next.clearSameAlias()
	if err := sp.routeAfterQuotaLocked(next, target, now, pane, session, rejected); err != nil {
		log.Printf("persist Router quota fallback: %v", err)
		return true, false
	}
	return true, true
}

func (sp *Super) routeAfterQuotaLocked(next routerFallbackRuntime, current routerTargetRef, now time.Time, pane, session string, rejected []*Trigger) error {
	if next.Primary.Kind == "" {
		next.Primary = primaryRouterTarget(sp.st.Settings)
	}
	limit := 0
	for _, slot := range sp.st.Settings.RouterFailover.Chain {
		if slot.Enabled {
			limit++
		}
	}
	primaryCooldown := next.Cooldowns[next.Primary.key()]
	if next.Active && !next.CascadeProbe && !primaryCooldown.CooldownEnd.IsZero() && !primaryCooldown.CooldownEnd.After(now) {
		next.Intent = nil
		next.SwitchGen++
		next.Phase, next.CascadeProbe, next.CascadePane, next.CascadeSession = fallbackSwitching, true, pane, session
		err := sp.persistRouterQuotaProgressLocked(next, rejected, nil, nil)
		if err == nil {
			sp.wakeRouterLoop()
		}
		return err
	}
	if next.canAutoTransitionLocked(now) && next.HopsThisOutage < limit {
		if target, ok := sp.nextRouterSpareLocked(next, current, now); ok {
			next.HopsThisOutage++
			next.RecentTransitions = append(next.RecentTransitions, routerTransitionStamp{now, fallbackCrossSlot})
			return sp.commitRouterColdSwitchLocked(next, target, false, time.Time{}, pane, session, rejected, nil)
		}
	}
	return sp.enterRouterFallbackExhaustedLocked(next, current, rejected, now)
}

func (sp *Super) enterRouterFallbackExhaustedLocked(next routerFallbackRuntime, current routerTargetRef, rejected []*Trigger, now time.Time) error {
	next.Phase, next.Intent = fallbackExhausted, nil
	next.CascadeProbe, next.CascadePane, next.CascadeSession = false, "", ""
	if next.RecoveryEntryID != "" {
		if entry, _ := sp.entryLocked(next.RecoveryEntryID); entry != nil && now.Sub(entry.At) < 10*time.Minute {
			return sp.persistRouterQuotaProgressLocked(next, rejected, nil, nil)
		}
	}
	e := &Entry{
		ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: now, Tone: "quota-switch",
		Text: "主会话所有可用通道已耗尽", SwitchOptions: sp.routerRecoveryOptions(next),
	}
	next.RecoveryEntryID = e.ID
	noticeKey := current.key() + "|" + next.Cooldowns[current.key()].ExhaustReason
	notify := next.ResumeNotice == "" && (noticeKey != next.RecoveryNoticeKey || now.Sub(next.RecoveryNotifiedAt) >= 10*time.Minute)
	if notify {
		next.RecoveryNoticeKey, next.RecoveryNotifiedAt = noticeKey, now
	}
	if err := sp.persistRouterQuotaProgressLocked(next, rejected, e, nil); err != nil {
		return err
	}
	if notify {
		sp.notifyRouterRecoveryLocked(e)
	}
	return nil
}

func (sp *Super) routerFallbackAliasMissingLocked(_ context.Context, target routerTargetRef) error {
	next := sp.routerFallback.clone()
	now := sp.now()
	sp.setRouterCooldownLocked(&next, target, now, "alias_missing", "", nil)
	next.clearSameAlias()
	pane, session := sp.listedRouterPaneLocked(), ""
	if next.Intent != nil {
		pane, session = next.Intent.OldPane, next.Intent.OldSession
	}
	return sp.routeAfterQuotaLocked(next, target, now, pane, session, nil)
}

func (rt routerFallbackRuntime) cleared() routerFallbackRuntime {
	return routerFallbackRuntime{
		HubInstanceID: rt.HubInstanceID, SwitchGen: rt.SwitchGen + 1,
		PreservedWorkspaces: rt.PreservedWorkspaces, KeptPanes: rt.KeptPanes, KeptSessions: rt.KeptSessions, PendingTail: rt.PendingTail,
		RetiredRecoveryPanes: rt.retireInterruptedRecovery(),
	}
}

func (sp *Super) planRouterPrimarySettingsLocked(settings Settings, pane, session string) error {
	return sp.planRouterPrimaryLaunchLocked(settings, pane, session, false)
}

func (sp *Super) planRouterPrimaryRecoveryLocked(settings Settings, pane, session string) error {
	return sp.planRouterPrimaryLaunchLocked(settings, pane, session, true)
}

func (sp *Super) planRouterPrimaryLaunchLocked(settings Settings, pane, session string, recovery bool) error {
	next := sp.routerFallback.cleared()
	next.SwitchGen = sp.routerFallback.SwitchGen
	next.Primary = primaryRouterTarget(settings)
	return sp.commitRouterColdSwitchSettingsLocked(next, next.Primary, false, time.Time{}, pane, session, nil, nil, &settings, recovery)
}

func (sp *Super) commitRouterPrimarySettingsLocked(settings Settings) error {
	rt := sp.routerFallback
	if rt.Phase == "" && len(rt.Cooldowns) == 0 && rt.Intent == nil {
		sp.st.Settings = settings
		return nil
	}
	cleared := rt.cleared()
	progress := &routerProgress{turn: sp.routerTurn, fresh: sp.routerFresh, fallback: &cleared, settings: &settings}
	if err := sp.saveDeliveryProgressLocked(nil, nil, nil, progress); err != nil {
		return fmt.Errorf("保存主会话通道设置: %w", err)
	}
	progress.publish(sp)
	return nil
}

func (sp *Super) completeRouterPrimaryRestoreLocked() error {
	rt := sp.routerFallback.clone()
	primary := rt.Primary
	cooldown := rt.Cooldowns[primary.key()]
	if cooldown.LastProbeResult == probeHealthy {
		delete(rt.Cooldowns, primary.key())
	} else if cooldown.Key != "" { // untested: its failures count until a turn ends well
		cooldown.CooldownEnd = time.Time{}
		rt.Cooldowns[primary.key()] = cooldown
	}
	rt.Primary, rt.Current, rt.CurrentSlotID = routerTargetRef{}, routerTargetRef{}, ""
	rt.SwitchGen++
	rt.Active, rt.Phase, rt.Intent, rt.PendingTail = false, "", nil, nil
	rt.RecoveryEntryID, rt.HopsThisOutage = "", 0
	rt.PrimaryReadyNotifiedAt, rt.ReadyDismissedAt = time.Time{}, time.Time{}
	rt.clearSameAlias()
	if err := sp.commitRouterFallbackLocked(rt); err != nil {
		return err
	}
	if notice := sp.routerRestoredNoticeLocked(primary, cooldown, sp.now()); notice != nil {
		sp.notifyRouterTransitionLocked(sp.appendEntryLocked(notice), true)
	}
	return nil
}
