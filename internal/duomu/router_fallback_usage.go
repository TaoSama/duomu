package duomu

import (
	"strings"
	"time"
)

const routerQuotaFreshness = 15 * time.Minute

func routerQuotaCheckedAt(raw string, now time.Time) (time.Time, bool) {
	at, valid := parseSubTime(raw)
	return at, valid && !at.After(now) && now.Sub(at) <= routerQuotaFreshness
}

// computeBlockingResetAt is shared by quota errors and both probe layers.
// The caller supplies an account only when its identity has been proven.
func computeBlockingResetAt(now, errResetAt time.Time, acct *subUsageAccount, targetModelPool string) (resetAt time.Time, windowKind, source string) {
	if errResetAt.After(now) {
		resetAt, source = errResetAt, "error_reset_at"
	}
	if acct == nil || acct.Stale {
		return
	}
	if len(acct.Windows) == 0 {
		if _, fresh := routerQuotaCheckedAt(acct.CachedAt, now); acct.Status == "limited" && fresh {
			if at, ok := parseSubTime(acct.AvailableAt); ok && at.After(now) && at.After(resetAt) {
				resetAt, source = at, "subusage_window"
			}
		}
		return
	}
	for _, w := range acct.Windows {
		if w.Stale || w.UsedPercent < 99 || (w.Scope != "" && (w.Scope != "model" || targetModelPool == "" || w.ScopedModel != targetModelPool)) {
			continue
		}
		if _, fresh := routerQuotaCheckedAt(orStr(w.CheckedAt, acct.CachedAt), now); !fresh {
			continue
		}
		if at, ok := parseSubTime(w.ResetsAt); ok && at.After(now) && !at.Before(resetAt) {
			resetAt, windowKind, source = at, w.Kind, "subusage_window"
		}
	}
	return
}

func routerQuotaAccountSample(acct *subUsageAccount, now time.Time) (latest time.Time) {
	if acct == nil || acct.Stale {
		return
	}
	if at, fresh := routerQuotaCheckedAt(acct.CachedAt, now); fresh {
		latest = at
	}
	for _, w := range acct.Windows {
		if at, fresh := routerQuotaCheckedAt(w.CheckedAt, now); !w.Stale && fresh && at.After(latest) {
			latest = at
		}
	}
	return
}

func (sp *Super) routerFallbackUsageAccount(target routerTargetRef, ev *confirmedAccountEvidence) *subUsageAccount {
	if ev == nil || ev.AccountHash == "" || ev.SessionID == "" || ev.Machine != target.Machine {
		return nil
	}
	provider := sp.routerProbeProvider(target)
	if provider == "" {
		return nil
	}
	return sp.routerCachedQuotaAccount(target, func(a subUsageAccount) bool {
		if !strings.EqualFold(a.AccountHash, ev.AccountHash) {
			return false
		}
		if a.EndpointBinding != nil {
			return (target.Alias == "" || provider == ev.EndpointProvider) && a.EndpointBinding.Provider == ev.EndpointProvider &&
				a.EndpointBinding.SessionHash == hashAccountKey("session", ev.SessionID)
		}
		// Usage from a provider's own account endpoint cannot match a custom gateway.
		return provider == ev.EndpointProvider && provider == kinds[target.Kind]
	})
}

func (sp *Super) routerFallbackSessionEvidence(target routerTargetRef, session string, now time.Time) *confirmedAccountEvidence {
	if session == "" {
		return nil
	}
	provider := sp.routerProbeProvider(target)
	if provider == "" {
		return nil
	}
	sessionHash := hashAccountKey("session", session)
	a := sp.routerCachedQuotaAccount(target, func(a subUsageAccount) bool {
		return a.EndpointBinding != nil && (target.Alias == "" || a.EndpointBinding.Provider == provider) &&
			a.EndpointBinding.SessionHash == sessionHash
	})
	if at := routerQuotaAccountSample(a, now); !at.IsZero() && a.AccountHash != "" {
		return &confirmedAccountEvidence{
			Machine: target.Machine, EndpointProvider: a.EndpointBinding.Provider, SessionID: session,
			AccountHash: a.AccountHash, PoolKey: sp.routerProbeModelPool(target), Source: "subusage_session", CapturedAt: at,
		}
	}
	return nil
}

func (sp *Super) routerProbeProvider(target routerTargetRef) string {
	if sp.s == nil {
		return ""
	}
	if target.Alias == "" {
		// A bare Claude launcher can get its endpoint from its settings or
		// environment. Session-bound usage records must carry that endpoint.
		return routerEndpointProvider(target.Kind, "")
	}
	snap, ok := sp.s.aliases.get(target.Machine)
	if !ok || snap.err != "" {
		return ""
	}
	for _, a := range snap.rep.Aliases {
		if a.Name == target.Alias && a.Kind == kinds[target.Kind] && a.BaseURL != "" && a.BaseURL != hiddenVal && !shellOnly(a.BaseURL) {
			return routerEndpointProvider(target.Kind, a.BaseURL)
		}
	}
	return ""
}

func (sp *Super) routerCachedQuotaAccount(target routerTargetRef, matches func(subUsageAccount) bool) *subUsageAccount {
	if sp.s == nil {
		return nil
	}
	u := sp.s.usageHub()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastSnap == nil {
		return nil
	}
	provider := routerQuotaAccountNamespace(target.Kind)
	for _, machine := range u.lastSnap.Machines {
		if !machine.Online || (target.Machine == "" && !machine.Local) || (target.Machine != "" && machine.ID != target.Machine) {
			continue
		}
		for _, a := range machine.Report.Accounts {
			if !a.Stale && a.Provider == provider && matches(a) {
				out := cloneSubAccount(a)
				return &out
			}
		}
	}
	return nil
}

func routerTargetModelPool(target routerTargetRef) string {
	model := strings.ToLower(target.Model)
	if kinds[target.Kind] == "agy" && model != "" {
		if strings.HasPrefix(model, "gemini") {
			return "gemini"
		}
		return "partner"
	}
	return model
}

func (sp *Super) routerProbeModelPool(target routerTargetRef) string {
	if target.Model == "" && target.Alias != "" && sp.s != nil {
		if snap, ok := sp.s.aliases.get(target.Machine); ok && snap.err == "" {
			for _, a := range snap.rep.Aliases {
				if a.Name == target.Alias && a.Kind == kinds[target.Kind] {
					target.Model = orStr(a.Runs, a.Model)
					break
				}
			}
		}
	}
	return routerTargetModelPool(target)
}
