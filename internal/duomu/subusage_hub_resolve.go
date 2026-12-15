package duomu

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
)

func (u *subUsageHub) resolveUniqueAccount(ctx context.Context, key string, cands []probeCandidate, cfg subUsageConfig, fresh bool, now time.Time) subUsageAccount {
	u.mu.Lock()
	st := u.acctState[key]
	if st == nil {
		st = &acctCacheEntry{}
		u.acctState[key] = st
	}
	if ids := candidateMachineIDs(cands); len(ids) > 0 {
		st.machines = ids
	}
	authUnblocked := false
	for _, c := range cands {
		bkey := key + "@" + c.machineID
		if blockedExp, blocked := u.authBlocked[bkey]; blocked {
			if c.item.TokenValid && c.item.TokenExpiresAt != "" && c.item.TokenExpiresAt != blockedExp {
				delete(u.authBlocked, bkey)
				authUnblocked = true
			}
		}
	}
	// A renewed OAuth token advances TokenExpiresAt and lifts the authBlocked
	// marker. When the cached account is still expired/hidden, the RefreshEvery
	// TTL must not keep serving the stale invisible state for up to 5 minutes:
	// bypass the cache short-circuits and re-probe immediately. Visible cached
	// quota keeps the normal TTL throttle.
	forceReprobeAfterUnblock := authUnblocked &&
		(st.acct.Status == "expired" || isHiddenSubAccount(st.acct))

	earlyBackoffRetry := len(cands) > 0 && isClaudeOrAgyProvider(cands[0].item.Provider)
	if earlyBackoffRetry {
		if !forceReprobeAfterUnblock && !st.backoffUntil.IsZero() && now.Before(st.backoffUntil) {
			out := u.cachedOrErrorLocked(st, cands, now, st.lastErr, subUsageErrorStaleMax)
			canManualRetry := fresh && isHiddenSubAccount(out) && (st.fetchedAt.IsZero() || now.Sub(st.fetchedAt) >= subUsageManualCool)
			if !canManualRetry {
				u.mu.Unlock()
				return out
			}
		}
		if !forceReprobeAfterUnblock && !st.fetchedAt.IsZero() && st.backoffUntil.IsZero() {
			age := now.Sub(st.fetchedAt)
			if (!fresh && age < cfg.RefreshEvery) || (fresh && age < subUsageManualCool) {
				out, _ := pruneStaleSubWindows(st.acct, st.lastGoodAt, now, subUsageErrorStaleMax)
				if out.Stale && st.lastGood != nil {
					out.Error = formatSubUsageStaleError(st.lastGoodAt, now, st.lastErr)
				}
				u.mu.Unlock()
				return out
			}
		}
	} else {
		if !forceReprobeAfterUnblock && !st.fetchedAt.IsZero() {
			age := now.Sub(st.fetchedAt)
			if (!fresh && age < cfg.RefreshEvery) || (fresh && age < subUsageManualCool) {
				out, _ := pruneStaleSubWindows(st.acct, st.lastGoodAt, now, subUsageErrorStaleMax)
				if out.Stale && st.lastGood != nil {
					out.Error = formatSubUsageStaleError(st.lastGoodAt, now, st.lastErr)
				}
				u.mu.Unlock()
				return out
			}
		}
		if !forceReprobeAfterUnblock && !st.backoffUntil.IsZero() && now.Before(st.backoffUntil) {
			out := u.cachedOrErrorLocked(st, cands, now, st.lastErr, subUsageErrorStaleMax)
			u.mu.Unlock()
			return out
		}
	}

	lastMachine := st.lastMachine
	var eligible []probeCandidate
	for _, c := range cands {
		if !c.item.TokenValid {
			continue
		}
		if _, blocked := u.authBlocked[key+"@"+c.machineID]; blocked {
			continue
		}
		eligible = append(eligible, c)
	}
	u.mu.Unlock()

	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if a.local != b.local {
			return !a.local
		}
		if a.item.FromKeychain != b.item.FromKeychain {
			return !a.item.FromKeychain
		}
		aKey, bKey := subUsageMachineKey(a.machineID, a.local), subUsageMachineKey(b.machineID, b.local)
		aSticky, bSticky := aKey == lastMachine && lastMachine != "", bKey == lastMachine && lastMachine != ""
		if aSticky != bSticky {
			return aSticky
		}
		if !a.expiresAt.Equal(b.expiresAt) {
			return a.expiresAt.After(b.expiresAt)
		}
		return strings.ToLower(a.machineName) < strings.ToLower(b.machineName)
	})

	if len(eligible) == 0 {
		return u.resolveExpiredAccount(ctx, key, st, cands, cfg, now)
	}
	return u.probeEligibleCandidates(ctx, key, st, cands, eligible, cfg, now)
}

func (u *subUsageHub) resolveExpiredAccount(ctx context.Context, key string, st *acctCacheEntry, cands []probeCandidate, cfg subUsageConfig, now time.Time) subUsageAccount {
	for _, c := range cands {
		if c.item.HasSnapshot {
			proxyURL := resolveSubUsageProxy(cfg.ProxyURL, c.machineID, c.machineName, c.local)
			res, err := u.probeMachine(ctx, c, proxyURL)
			if err == nil && res.Account != nil && len(res.Account.Windows) > 0 {
				u.mu.Lock()
				st.acct = cloneSubAccount(*res.Account)
				st.fetchedAt = now
				st.backoffUntil = time.Time{}
				u.mu.Unlock()
				return *res.Account
			}
		}
	}
	u.mu.Lock()
	expiredAcct := buildInventoryFallbackAccount(cands, "expired", "等待本机 Agent 刷新")
	if st.lastGood != nil {
		if cp, ok := buildCachedSubAccountWithin(*st.lastGood, st.lastGoodAt, now, subUsageHubStaleMax, "等待本机 Agent 刷新"); ok {
			st.acct = cp
			st.lastErr = "等待本机 Agent 刷新"
			st.fetchedAt = now
			st.backoffUntil = time.Time{}
			u.mu.Unlock()
			return cp
		}
	}
	prevHidden := isHiddenSubAccount(st.acct) && st.acct.Status == expiredAcct.Status
	st.acct = expiredAcct
	st.fetchedAt = now
	st.backoffUntil = time.Time{}
	u.mu.Unlock()
	if isHiddenSubAccount(expiredAcct) && !prevHidden {
		log.Printf("subusage: hide %s (%s): %s", key, expiredAcct.Status, sanitizeSubUsageText(expiredAcct.Error))
	}
	return expiredAcct
}

func (u *subUsageHub) probeEligibleCandidates(ctx context.Context, key string, st *acctCacheEntry, cands, eligible []probeCandidate, cfg subUsageConfig, now time.Time) subUsageAccount {
	var lastErr string
	skipNoWindow := false
	for _, cand := range eligible {
		proxyURL := resolveSubUsageProxy(cfg.ProxyURL, cand.machineID, cand.machineName, cand.local)
		res, err := u.probeMachine(ctx, cand, proxyURL)
		if err != nil {
			lastErr = "节点采集超时"
			continue
		}
		if res.Skip {
			if !cand.claudeEndpoint {
				// The account exists in this machine's inventory but the upstream
				// returned no readable quota windows yet (cold start, proxy/region
				// difference). Keep trying the other machines hosting the same
				// account; only degrade once every candidate has been tried.
				skipNoWindow = true
				continue
			}
			u.mu.Lock()
			hadGood := st.lastGood != nil
			*st = acctCacheEntry{fetchedAt: now, machines: st.machines}
			if hadGood {
				u.markCacheDirtyLocked()
			}
			u.mu.Unlock()
			return subUsageAccount{}
		}
		if res.AuthFailed {
			u.mu.Lock()
			u.authBlocked[key+"@"+cand.machineID] = cand.item.TokenExpiresAt
			u.mu.Unlock()
			lastErr = "等待本机 Agent 刷新"
			continue
		}
		if res.RateLimit {
			u.mu.Lock()
			st.rateLimitCount++
			st.backoffUntil = now.Add(rateLimitBackoff(st.rateLimitCount, res.RetryAfter))
			st.lastErr = "用量接口限流，已自动退避"
			out := u.cachedOrErrorLocked(st, cands, now, st.lastErr, subUsageErrorStaleMax)
			st.acct = out
			st.fetchedAt = now
			u.mu.Unlock()
			if isHiddenSubAccount(out) {
				log.Printf("subusage: hide %s (%s): %s", key, out.Status, sanitizeSubUsageText(out.Error))
			}
			return out
		}
		if res.Account != nil && (res.Account.Status == "ok" || res.Account.Status == "limited") {
			return u.recordProbeSuccess(st, cand, *res.Account, now)
		}
		if res.Account != nil && res.Account.Error != "" {
			lastErr = res.Account.Error
		}
	}
	if skipNoWindow {
		return u.recordSkipNoWindow(st, cands, now)
	}
	return u.recordProbeFailure(key, st, cands, eligible, lastErr, now)
}

// recordSkipNoWindow clears an expired backoff timestamp so the RefreshEvery
// TTL, rather than repeated probes, throttles later no-window rounds.
func (u *subUsageHub) recordSkipNoWindow(st *acctCacheEntry, cands []probeCandidate, now time.Time) subUsageAccount {
	const skipReason = "上游暂未返回额度窗口"
	u.mu.Lock()
	defer u.mu.Unlock()
	st.backoffUntil = time.Time{}
	out := u.cachedOrErrorLocked(st, cands, now, skipReason, subUsageErrorStaleMax)
	st.lastErr = skipReason
	st.acct = out
	st.fetchedAt = now
	return out
}

func (u *subUsageHub) recordProbeSuccess(st *acctCacheEntry, cand probeCandidate, raw subUsageAccount, now time.Time) subUsageAccount {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !subAccountHasQuota(raw) {
		// A reachable probe returned no readable windows (same transient
		// empty-window condition as Skip): drop any expired backoff marker so
		// the RefreshEvery TTL, not a stale backoffUntil, throttles retries.
		st.backoffUntil = time.Time{}
		if st.lastGood != nil {
			if out, ok := buildCachedSubAccountWithin(*st.lastGood, st.lastGoodAt, now, subUsageErrorStaleMax, "上游暂未返回额度窗口"); ok {
				st.lastErr = "上游暂未返回额度窗口"
				st.acct = out
				st.fetchedAt = now
				return out
			}
		}
		acct := cloneSubAccount(raw)
		st.acct = acct
		st.fetchedAt = now
		return acct
	}
	acct := mergeSubUsageAccountWindows(raw, st.lastGood, st.lastGoodAt, now)
	mkey := subUsageMachineKey(cand.machineID, cand.local)
	st.acct = acct
	st.fetchedAt = now
	cp := cleanGoodSubAccount(acct, now)
	st.lastGood = &cp
	st.lastGoodAt = now
	st.lastMachine = mkey
	st.lastMachineName = cand.machineName
	st.machines = normalizeMachineIDs(st.machines, mkey)
	st.lastErr = ""
	st.backoffUntil = time.Time{}
	st.rateLimitCount = 0
	st.failCount = 0
	u.markCacheDirtyLocked()
	return acct
}

func (u *subUsageHub) recordProbeFailure(key string, st *acctCacheEntry, cands, eligible []probeCandidate, lastErr string, now time.Time) subUsageAccount {
	u.mu.Lock()
	allAuthBlocked := true
	for _, cand := range eligible {
		if _, blocked := u.authBlocked[key+"@"+cand.machineID]; !blocked {
			allAuthBlocked = false
			break
		}
	}
	if allAuthBlocked {
		out := buildInventoryFallbackAccount(cands, "expired", "等待本机 Agent 刷新")
		if st.lastGood != nil {
			if cp, ok := buildCachedSubAccountWithin(*st.lastGood, st.lastGoodAt, now, subUsageHubStaleMax, "等待本机 Agent 刷新"); ok {
				out = cp
			}
		}
		st.acct = out
		st.lastErr = "等待本机 Agent 刷新"
		st.fetchedAt = now
		st.backoffUntil = time.Time{}
		u.mu.Unlock()
		if isHiddenSubAccount(out) {
			log.Printf("subusage: hide %s (%s): %s", key, out.Status, sanitizeSubUsageText(out.Error))
		}
		return out
	}
	st.failCount++
	st.backoffUntil = now.Add(transientBackoff(st.failCount))
	if lastErr == "" {
		lastErr = "暂不可达，稍后自动重试"
	}
	st.lastErr = stripSubUsageCachePrefix(lastErr)
	out := u.cachedOrErrorLocked(st, cands, now, st.lastErr, subUsageErrorStaleMax)
	st.acct = out
	st.fetchedAt = now
	u.mu.Unlock()
	if isHiddenSubAccount(out) {
		log.Printf("subusage: hide %s (%s): %s", key, out.Status, sanitizeSubUsageText(out.Error))
	}
	return out
}

func (u *subUsageHub) cachedOrErrorLocked(st *acctCacheEntry, cands []probeCandidate, now time.Time, errMsg string, maxStale time.Duration) subUsageAccount {
	if st.lastGood != nil {
		if cp, ok := buildCachedSubAccountWithin(*st.lastGood, st.lastGoodAt, now, maxStale, errMsg); ok {
			return cp
		}
	}
	return buildInventoryFallbackAccount(cands, "error", stripSubUsageCachePrefix(errMsg))
}

func buildInventoryFallbackAccount(cands []probeCandidate, status, errMsg string) subUsageAccount {
	var first subUsageInventoryItem
	if len(cands) > 0 {
		first = cands[0].item
	}
	email := first.Email
	plan, planRaw, planDisp := first.Plan, first.PlanRaw, first.PlanDisplay
	for _, c := range cands {
		if email == "" && c.item.Email != "" {
			email = c.item.Email
		}
		if planDisp == "" && c.item.PlanDisplay != "" {
			plan, planRaw, planDisp = c.item.Plan, c.item.PlanRaw, c.item.PlanDisplay
		}
	}
	return subUsageAccount{
		Provider:    first.Provider,
		AccountHash: first.AccountHash,
		Email:       email,
		Plan:        plan,
		PlanRaw:     planRaw,
		PlanDisplay: planDisp,
		Status:      status,
		Error:       errMsg,
	}
}
