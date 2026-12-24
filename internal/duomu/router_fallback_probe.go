package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

const (
	routerProbeTTL        = time.Minute
	routerAutoRestoreWait = 10 * time.Minute
)

var (
	errRouterProbeChanged = errors.New("主会话或启动设置已变化，请重新试探")
	errRouterProbeBusy    = errors.New("主会话正在处理其他操作，请稍后再试")
)

type routerProbeSnapshot struct {
	SwitchGen     uint64
	SettingsHash  [sha256.Size]byte
	Phase         string
	ActivePane    string
	ActiveSession string
}

type routerPrimaryProbeCache struct {
	targetKey string
	snap      routerProbeSnapshot
	at        time.Time
	result    routerQuotaProbe
}

type routerProbePurpose uint8

const (
	routerProbeOnly routerProbePurpose = iota
	routerProbeRestore
	routerProbeRestoreSkip
	routerProbeAutomatic
	routerProbeCascade
)

type routerProbeBinding struct {
	SwitchGen *uint64
	Primary   *routerFallbackTargetView
}

func (b *routerProbeBinding) matchesLocked(rt routerFallbackRuntime) bool {
	if b == nil || b.SwitchGen == nil || b.Primary == nil {
		return false
	}
	return *b.SwitchGen == rt.SwitchGen && *b.Primary == fallbackTargetView(rt.Primary)
}

func (sp *Super) invalidateRouterPrimaryProbeLocked() { sp.routerProbeCache = nil }

func (sp *Super) routerProbeSnapshotLocked() (routerProbeSnapshot, liveAgent, error) {
	st := sp.st.Settings
	payload, err := json.Marshal(struct {
		Primary        routerTargetRef
		Policy         RouterFailoverPolicy
		AskPermissions bool
	}{primaryRouterTarget(st), st.RouterFailover, st.AskPermissions})
	if err != nil {
		return routerProbeSnapshot{}, liveAgent{}, err
	}
	var pane string
	var agent liveAgent
	if sp.s != nil && sp.s.herdr != nil {
		pane = sp.listedRouterPaneLocked()
		cached, ok := sp.cachedRouterLiveLocked(time.Now())
		if pane != "" && (!ok || cached.Pane != pane) {
			return routerProbeSnapshot{}, liveAgent{}, errRouterProbeChanged
		}
		if ok && cached.Pane == pane {
			agent = cached
		}
	}
	rt := sp.routerFallback
	return routerProbeSnapshot{
		SwitchGen: rt.SwitchGen, SettingsHash: sha256.Sum256(payload), Phase: rt.Phase,
		ActivePane: pane, ActiveSession: agent.Session,
	}, agent, nil
}

func (sp *Super) refreshRouterProbeSource(ctx context.Context) error {
	if sp.s == nil || sp.s.herdr == nil {
		return errRouterProbeChanged
	}
	id := sp.routerCacheIdentity()
	ctx, cancel := context.WithTimeout(ctx, superLiveAgentsTimeout)
	defer cancel()
	list, answered, _, sampledAt, err := sp.s.herdr.agentsListedDetailed(ctx)
	if err != nil || !answered[id.machine] {
		return errors.New("无法确认主会话所在电脑的状态")
	}
	byName := sp.byName(list)
	sp.recordRouterLive(id, byName, answered, sampledAt)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.routerIdentityCurrentLocked(id, sampledAt[id.machine]) {
		return errRouterProbeChanged
	}
	// The sampled Router and fleet action index must agree before the result
	// may be committed.
	if a := byName[routerName]; a.Pane != sp.listedRouterPaneLocked() {
		return errRouterProbeChanged
	}
	return nil
}

func (sp *Super) routerPrimaryProbeAllowedLocked(purpose routerProbePurpose, agent liveAgent, now time.Time) error {
	rt := sp.routerFallback
	if !sp.st.Settings.RouterFailover.Enabled || rt.Primary.Kind == "" {
		return errRouterProbeChanged
	}
	if sp.routerStartupCancelled || sp.routerSwitch != nil || sp.handover != nil || sp.dream != nil || sp.routerRestarting ||
		sp.routerLaunching || sp.st.Settings.Paused || sp.routerBusySendingLocked() {
		return errRouterProbeBusy
	}
	switch purpose {
	case routerProbeAutomatic:
		if !sp.st.Settings.RouterFailover.AutoRestore || !rt.ReadyDismissedAt.IsZero() {
			return errRouterProbeChanged
		}
		if rt.Phase == fallbackExhausted {
			cooldown := rt.Cooldowns[rt.Primary.key()].CooldownEnd
			if cooldown.IsZero() || cooldown.After(now) {
				return errRouterProbeChanged
			}
			return nil
		}
		if rt.Phase != fallbackReady || !rt.Active {
			return errRouterProbeChanged
		}
		if rt.ActivatedAt.IsZero() || now.Sub(rt.ActivatedAt) < routerAutoRestoreWait || sp.hasActiveRouterTurnLocked() ||
			!sp.webTypingUntilLocked(now).IsZero() || (agent.Status != "idle" && agent.Status != "done") ||
			(rt.Intent != nil && rt.Intent.State != coldSwitchAwaitingReceipt) {
			return errRouterProbeBusy
		}
		for _, t := range sp.st.Triggers {
			if t.Status == "queued" && !t.HoldForHuman && (len(t.Targets) == 0 || slices.Contains(t.Targets, routerName)) {
				return errRouterProbeBusy
			}
		}
	case routerProbeCascade:
		if rt.Phase != fallbackSwitching || !rt.CascadeProbe || rt.Intent != nil {
			return errRouterProbeChanged
		}
	default:
		if rt.Phase != fallbackExhausted && (!rt.Active || (rt.Phase != fallbackActive && rt.Phase != fallbackReady)) {
			return errRouterProbeChanged
		}
	}
	return nil
}

func (sp *Super) routerPrimaryCachedLocked(target routerTargetRef, snap routerProbeSnapshot, now time.Time) *routerPrimaryProbeCache {
	cache := sp.routerProbeCache
	if cache == nil {
		return nil
	}
	if cache.targetKey != target.key() || cache.snap != snap || now.Before(cache.at) || now.Sub(cache.at) > routerProbeTTL {
		sp.invalidateRouterPrimaryProbeLocked()
		return nil
	}
	return cache
}

func (sp *Super) runRouterPrimaryProbe(ctx context.Context, purpose routerProbePurpose) (routerQuotaProbe, error) {
	return sp.runRouterPrimaryProbeWithBinding(ctx, purpose, nil)
}

func (sp *Super) runRouterPrimaryProbeWithBinding(ctx context.Context, purpose routerProbePurpose, binding *routerProbeBinding) (routerQuotaProbe, error) {
	sp.mu.Lock()
	if sp.routerProbeRunning {
		sp.mu.Unlock()
		return routerQuotaProbe{}, errRouterProbeBusy
	}
	if purpose == routerProbeRestoreSkip && !binding.matchesLocked(sp.routerFallback) {
		sp.mu.Unlock()
		return routerQuotaProbe{}, errRouterProbeChanged
	}
	if purpose == routerProbeAutomatic {
		rt, now := sp.routerFallback, sp.now()
		previous := rt.Cooldowns[rt.Primary.key()]
		agent, _ := sp.cachedRouterLiveLocked(time.Now())
		if err := sp.routerPrimaryProbeAllowedLocked(purpose, agent, now); err != nil {
			sp.mu.Unlock()
			return routerQuotaProbe{}, err
		}
		if sp.routerProbeCache == nil && !previous.LastProbeAt.Before(now.Add(-routerProbeTTL)) {
			sp.mu.Unlock()
			return routerQuotaProbe{}, errRouterProbeBusy
		}
	}
	sp.routerProbeRunning = true
	sp.mu.Unlock()
	defer func() {
		sp.mu.Lock()
		sp.routerProbeRunning = false
		sp.mu.Unlock()
	}()
	if err := sp.refreshRouterProbeSource(ctx); err != nil {
		return routerQuotaProbe{}, err
	}
	sp.mu.Lock()
	now := sp.now()
	snap, agent, err := sp.routerProbeSnapshotLocked()
	if err == nil {
		err = sp.routerPrimaryProbeAllowedLocked(purpose, agent, now)
	}
	rt := sp.routerFallback
	if err == nil && purpose == routerProbeRestoreSkip && !binding.matchesLocked(rt) {
		err = errRouterProbeChanged
	}
	target := rt.Primary
	cache := sp.routerPrimaryCachedLocked(target, snap, now)
	if err == nil && purpose == routerProbeAutomatic && cache == nil &&
		!rt.Cooldowns[target.key()].LastProbeAt.Before(now.Add(-routerProbeTTL)) {
		err = errRouterProbeBusy
	}
	if err != nil {
		sp.mu.Unlock()
		return routerQuotaProbe{}, err
	}
	if cache != nil {
		result, err := sp.commitRouterPrimaryProbeWithBindingLocked(purpose, snap, cache.result, true, binding)
		sp.mu.Unlock()
		return result, err
	}
	// The evidence belongs to the account that produced the quota error. A
	// pooled alias can route a new session elsewhere, so keep testing it.
	var account *subUsageAccount
	if target.AccountMode == RouterAccountSingle {
		account = sp.routerFallbackUsageAccount(target, rt.LastConfirmedAccount)
		if account == nil {
			account = sp.routerPreviouslyBoundUsageAccount(target, rt.Cooldowns[target.key()])
		}
	}
	sp.mu.Unlock()
	result := sp.probeRouterTarget(ctx, target, account)
	if err := sp.refreshRouterProbeSource(ctx); err != nil {
		return routerQuotaProbe{}, err
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.commitRouterPrimaryProbeWithBindingLocked(purpose, snap, result, false, binding)
}

func (sp *Super) probeRouterTarget(ctx context.Context, target routerTargetRef, account *subUsageAccount) routerQuotaProbe {
	model := sp.routerProbeModelPool(target)
	reset, kind, source := computeBlockingResetAt(sp.now(), time.Time{}, account, model)
	if !reset.IsZero() {
		return routerQuotaProbe{
			Status: probeLimited, Reason: "该通道仍受额度限制", ResetAt: reset, ResetWindowKind: kind, Source: source,
		}
	}
	result := sp.s.routerQuotaProbeOn(ctx, target, sp.routerCwd(target.Machine))
	if result.Status == probeLimited {
		prevReset, prevKind, prevSource := result.ResetAt, result.ResetWindowKind, result.Source
		reset, kind, source := computeBlockingResetAt(sp.now(), prevReset, account, model)
		if reset.After(prevReset) || (prevSource == "" && !reset.IsZero()) {
			result.ResetAt, result.ResetWindowKind, result.Source = reset, kind, source
		} else {
			result.ResetAt, result.ResetWindowKind, result.Source = prevReset, prevKind, prevSource
		}
	}
	if target.AccountMode == RouterAccountSingle {
		if provider := sp.routerProbeProvider(target); provider != "" {
			acct := sp.routerCachedQuotaAccount(target, func(a subUsageAccount) bool {
				b := a.EndpointBinding
				return b != nil && b.Provider == provider && b.Accounts > 1
			})
			result.SuggestPool = result.SuggestPool || !routerQuotaAccountSample(acct, sp.now()).IsZero()
		}
	} else {
		result.SuggestPool = false
	}
	return result
}

func (sp *Super) routerPreviouslyBoundUsageAccount(target routerTargetRef, previous routerCooldownEntry) *subUsageAccount {
	if previous.AccountKey == "" || target.AccountMode != RouterAccountSingle {
		return nil
	}
	at := strings.LastIndexByte(previous.AccountKey, ':')
	if at <= 0 || at == len(previous.AccountKey)-1 {
		return nil
	}
	provider, hash := previous.AccountKey[:at], previous.AccountKey[at+1:]
	if provider != sp.routerProbeProvider(target) {
		return nil
	}
	return sp.routerCachedQuotaAccount(target, func(a subUsageAccount) bool {
		if a.AccountHash != hash {
			return false
		}
		if a.EndpointBinding == nil {
			return provider == kinds[target.Kind]
		}
		return a.EndpointBinding.Provider == provider && a.EndpointBinding.SessionHash != "" && a.EndpointBinding.Accounts == 1
	})
}

func (sp *Super) commitRouterPrimaryProbeLocked(purpose routerProbePurpose, snap routerProbeSnapshot, result routerQuotaProbe, cached bool) (routerQuotaProbe, error) {
	return sp.commitRouterPrimaryProbeWithBindingLocked(purpose, snap, result, cached, nil)
}

func (sp *Super) commitRouterPrimaryProbeWithBindingLocked(purpose routerProbePurpose, snap routerProbeSnapshot, result routerQuotaProbe, cached bool, binding *routerProbeBinding) (routerQuotaProbe, error) {
	current, agent, err := sp.routerProbeSnapshotLocked()
	if err != nil || current != snap {
		sp.invalidateRouterPrimaryProbeLocked()
		return routerQuotaProbe{}, errRouterProbeChanged
	}
	now := sp.now()
	if err := sp.routerPrimaryProbeAllowedLocked(purpose, agent, now); err != nil {
		return routerQuotaProbe{}, err
	}
	rt := sp.routerFallback
	if purpose == routerProbeRestoreSkip && !binding.matchesLocked(rt) {
		return routerQuotaProbe{}, errRouterProbeChanged
	}
	target := rt.Primary
	next := rt.clone()
	if !cached {
		key := target.key()
		cd := next.Cooldowns[key]
		cd.Key, cd.LastProbeAt, cd.LastProbeResult = key, now, result.Status
		switch result.Status {
		case probeHealthy:
			cd.ConsecutiveExhaustions = 0
		case probeLimited:
			policy := sp.st.Settings.RouterFailover
			cooldownEnd := now.Add(routerCooldownDuration(policy, now, result.ResetAt, cd.ConsecutiveExhaustions))
			if cooldownEnd.After(cd.CooldownEnd) {
				cd.CooldownEnd = cooldownEnd
				cd.CooldownSource, cd.ResetWindowKind = "backoff_ladder", ""
				if policy.RespectReset && !result.ResetAt.IsZero() {
					cd.CooldownSource, cd.ResetWindowKind = result.Source, result.ResetWindowKind
				}
			}
			cd.ConsecutiveExhaustions++
			result.ResetWindowKind = cd.ResetWindowKind
			next.PrimaryReadyNotifiedAt, next.ReadyDismissedAt = time.Time{}, time.Time{}
			if next.Phase == fallbackReady {
				next.Phase = fallbackActive
			}
			result.CooldownEnd = cd.CooldownEnd
		case probeError, probeUnsupported:
			result.CooldownEnd = cd.CooldownEnd
		}
		if next.Cooldowns == nil {
			next.Cooldowns = map[string]routerCooldownEntry{}
		}
		next.Cooldowns[key] = cd
	}
	// A true restore consumes the proof in the same critical section that
	// selects its destination. Plain manual restore does not silently skip
	// probing when a remote/unknown target turns out unsupported; the caller
	// must confirm skip-probe bound to the current target and switch generation.
	canRestore := result.Status == probeHealthy ||
		(result.Status == probeUnsupported && (purpose == routerProbeRestoreSkip || purpose == routerProbeAutomatic || purpose == routerProbeCascade))
	needsColdRestore := snap.ActivePane == "" && (rt.PendingTail != nil || sp.hasActiveRouterTurnLocked())
	if canRestore && purpose != routerProbeOnly &&
		(snap.Phase == fallbackExhausted || purpose == routerProbeCascade || needsColdRestore) {
		target.SlotID = ""
		next.CascadeProbe = false
		if cd, ok := next.Cooldowns[target.key()]; ok {
			cd.CooldownEnd = time.Time{}
			next.Cooldowns[target.key()] = cd
		}
		err := sp.planRouterColdSwitchLocked(next, target, false, time.Time{}, snap.ActivePane, snap.ActiveSession)
		return result, err
	}
	if !cached {
		if err := sp.commitRouterFallbackLocked(next); err != nil {
			return routerQuotaProbe{}, err
		}
		if result.Status == probeHealthy {
			sp.routerProbeCache = &routerPrimaryProbeCache{targetKey: target.key(), snap: snap, at: now, result: result}
		}
	}
	if canRestore && purpose != routerProbeOnly {
		skipHandover := snap.ActivePane == "" || sp.skipRouterHandoverLocked(agent)
		if snap.ActiveSession == "" && !skipHandover {
			return routerQuotaProbe{}, errRouterProbeBusy
		}
		if err := sp.queueRouterPrimaryRestoreLocked(target, snap.ActivePane, snap.ActiveSession, now); err != nil {
			return routerQuotaProbe{}, err
		}
		result.Handover = !skipHandover
		result.Waiting = result.Handover && (sp.hasActiveRouterTurnLocked() || (agent.Status != "idle" && agent.Status != "done"))
	}
	return result, nil
}

func (sp *Super) autoRestorePrimaryRouter(ctx context.Context) {
	if _, err := sp.runRouterPrimaryProbe(ctx, routerProbeAutomatic); err != nil &&
		!errors.Is(err, errRouterProbeBusy) && !errors.Is(err, errRouterProbeChanged) && ctx.Err() == nil {
		log.Printf("automatic router quota probe: %v", err)
	}
}

func (sp *Super) probePrimaryForCascade(ctx context.Context) bool {
	result, err := sp.runRouterPrimaryProbe(ctx, routerProbeCascade)
	if err != nil && !errors.Is(err, errRouterProbeBusy) && !errors.Is(err, errRouterProbeChanged) && ctx.Err() == nil {
		log.Printf("cascade router quota probe: %v", err)
	}
	return err == nil && (result.Status == probeHealthy || result.Status == probeUnsupported)
}
