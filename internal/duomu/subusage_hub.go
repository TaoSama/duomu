package duomu

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type subUsageMachineNode struct {
	ID          string
	Name        string
	Local       bool
	Online      bool
	Unsupported bool // older node without /api/sub-usage/inventory
	Error       string
	Today       tokenDayStats
	Report      subUsageMachineReport
}

type subUsageSnapshot struct {
	CollectedAt    time.Time
	Machines       []subUsageMachineNode
	CachedAccounts []subUsageAccount
	TransientEmpty bool
	FreshTimedOut  bool
}

type acctCacheEntry struct {
	acct            subUsageAccount
	fetchedAt       time.Time
	lastGood        *subUsageAccount
	lastGoodAt      time.Time
	lastMachine     string
	lastMachineName string
	machines        []string
	lastErr         string
	backoffUntil    time.Time
	rateLimitCount  int
	failCount       int
}

// subUsageHub orchestrates two-phase dedupe-before-probe collection across
// hub + every online node:
//  1. Pure local inventory (GET /api/sub-usage/inventory, zero upstream calls)
//  2. Deduplicate by (provider, account_hash) and pick 1 valid machine per account
//  3. Targeted probe (GET /api/sub-usage/probe) on the 1 selected machine, with
//     failover to another machine of the same account on 401/network failure,
//     exponential backoff on 429/5xx, and zero OAuth refresh side effects.
type subUsageHub struct {
	s          *Server
	boundStore atomic.Pointer[extStore] // extStore pinned to this hub's creation generation
	now        func() time.Time
	roundWait  time.Duration // optional per-round budget override for tests; defaults to extHeaderStatusWait
	retired    atomic.Bool

	storeMu      sync.Mutex
	mu           sync.Mutex
	acctState    map[string]*acctCacheEntry // account key → cached probe state
	authBlocked  map[string]string          // key+"@"+machineID → blocked token_expires_at marker
	inFlight     *subUsageCollection
	lastSnap     *subUsageSnapshot
	cacheLoaded  bool
	cacheGen     uint64
	persistedGen uint64
}

func (s *Server) usageHub() *subUsageHub {
	s.subUsageMu.Lock()
	defer s.subUsageMu.Unlock()
	if s.subUsageAgg == nil {
		hub := &subUsageHub{
			s:           s,
			now:         time.Now,
			acctState:   map[string]*acctCacheEntry{},
			authBlocked: map[string]string{},
		}
		if ext := s.currentExt(); ext != nil && ext.store != nil {
			hub.boundStore.Store(ext.store)
		}
		s.subUsageAgg = hub
	}
	return s.subUsageAgg
}

func (u *subUsageHub) resetCache() {
	u.mu.Lock()
	clear(u.acctState)
	clear(u.authBlocked)
	u.lastSnap = nil
	u.cacheLoaded = true
	u.cacheGen++
	gen := u.cacheGen
	u.mu.Unlock()
	u.clearPersistedCache(gen)
}

// Presentation choices are applied after collection, independently for each caller.
type subUsageCollectionKey struct {
	dedupe  bool
	refresh time.Duration
	proxy   string
}

type subUsageCollection struct {
	key      subUsageCollectionKey
	fresh    bool
	timedOut bool
	done     chan struct{}
	snapshot subUsageSnapshot // published by closing done
}

func (u *subUsageHub) waitBudget() time.Duration {
	if u.roundWait > 0 {
		return u.roundWait
	}
	return extHeaderStatusWait
}

func (u *subUsageHub) collect(ctx context.Context, cfg subUsageConfig, fresh bool) subUsageSnapshot {
	u.ensureCacheLoaded(u.now())
	key := subUsageCollectionKey{cfg.DedupeAccounts, cfg.RefreshEvery, cfg.ProxyURL}
	budget := u.waitBudget()
	// Waiting on an incompatible in-flight round (e.g. a background fresh=false poll)
	// uses its own queue budget so a queued forced refresh (fresh=true) still gets
	// a full, independent round budget once its own collection starts.
	var queueTimer *time.Timer
	defer func() {
		if queueTimer != nil {
			queueTimer.Stop()
		}
	}()

	for ctx.Err() == nil {
		u.mu.Lock()
		flight := u.inFlight
		if flight == nil {
			flight = &subUsageCollection{key: key, fresh: fresh, done: make(chan struct{})}
			u.inFlight = flight
			// The collection is shared. Each caller owns only its wait.
			go u.runCollection(context.WithoutCancel(ctx), cfg, fresh, flight)
		}
		u.mu.Unlock()

		compatible := flight.key == key && (!fresh || flight.fresh)
		var timeoutCh <-chan time.Time
		var roundTimer *time.Timer
		if compatible {
			roundTimer = time.NewTimer(budget)
			timeoutCh = roundTimer.C
		} else {
			if queueTimer == nil {
				queueTimer = time.NewTimer(budget)
			}
			timeoutCh = queueTimer.C
		}

		select {
		case <-flight.done:
			if roundTimer != nil {
				roundTimer.Stop()
			}
			if compatible && ctx.Err() == nil {
				if fresh && flight.timedOut {
					return u.collectionTimeoutFallback(true)
				}
				return cloneUsageSnapshot(flight.snapshot)
			}
			// A different configuration or freshness requirement needs its own round.
		case <-timeoutCh:
			if roundTimer != nil {
				roundTimer.Stop()
			}
			return u.collectionTimeoutFallback(fresh)
		case <-ctx.Done():
			if roundTimer != nil {
				roundTimer.Stop()
			}
			return u.collectionTimeoutFallback(fresh)
		}
	}
	return u.collectionTimeoutFallback(fresh)
}

func (u *subUsageHub) runCollection(ctx context.Context, cfg subUsageConfig, fresh bool, flight *subUsageCollection) {
	ctx, cancel := context.WithTimeout(ctx, u.waitBudget())
	defer cancel()
	snap := u.runTwoPhase(ctx, cfg, fresh)
	timedOut := ctx.Err() != nil

	u.mu.Lock()
	needPersist := u.cacheGen > u.persistedGen
	u.mu.Unlock()
	if needPersist {
		u.persistCache(snap.CollectedAt)
	}

	u.mu.Lock()
	flight.snapshot = snap
	flight.timedOut = timedOut
	u.lastSnap = &snap
	u.inFlight = nil
	close(flight.done)
	u.mu.Unlock()
}

func (u *subUsageHub) collectionTimeoutFallback(fresh bool) subUsageSnapshot {
	if fresh {
		return subUsageSnapshot{
			CollectedAt:   u.now(),
			FreshTimedOut: true,
		}
	}
	return u.collectionFallback()
}

func (u *subUsageHub) collectionFallback() subUsageSnapshot {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	if u.lastSnap == nil {
		return u.fallbackSnapshotLocked(now)
	}
	out := pruneUsageSnapshot(cloneUsageSnapshot(*u.lastSnap), now)
	if !snapshotHasAccounts(out) {
		out.TransientEmpty = true
	}
	return out
}

type invTarget struct {
	node subUsageMachineNode
	inv  subUsageInventory
}

type probeCandidate struct {
	machineID      string
	machineName    string
	local          bool
	claudeEndpoint bool
	item           subUsageInventoryItem
	expiresAt      time.Time
}

func accountGroupKey(prov, accountHash, machineID string, dedupe bool) string {
	prov = strings.ToLower(strings.TrimSpace(prov))
	h := strings.ToLower(strings.TrimSpace(accountHash))
	if dedupe && h != "" {
		return prov + ":" + h
	}
	return prov + "@m:" + machineID + ":" + h
}

func (u *subUsageHub) runTwoPhase(ctx context.Context, cfg subUsageConfig, fresh bool) subUsageSnapshot {
	now := u.now()
	var targets []Machine
	if u.s != nil && u.s.herdr != nil {
		for _, m := range u.s.herdr.Machines() {
			if m.Local || m.Online {
				targets = append(targets, m)
			}
		}
	}

	// Phase 1: Pure local inventory across all online machines (zero upstream calls).
	invResults := make([]invTarget, len(targets))
	var wg sync.WaitGroup
	for i, m := range targets {
		wg.Add(1)
		go func(idx int, mc Machine) {
			defer wg.Done()
			name := mc.Name
			if mc.Local && name == "" {
				name = "hub"
			}
			t := invTarget{
				node: subUsageMachineNode{
					ID:     mc.ID,
					Name:   name,
					Local:  mc.Local,
					Online: true,
				},
			}
			if mc.Local {
				t.inv = u.s.localSubUsageCollector().inventory(ctx)
				t.node.Today = t.inv.Today
				invResults[idx] = t
				return
			}
			inv, statusCode, err := u.fetchNodeInventory(ctx, mc.ID)
			if err != nil {
				t.node.Error = "节点读取超时或隧道断开"
				invResults[idx] = t
				return
			}
			if statusCode == http.StatusNotFound {
				t.node.Unsupported = true
				t.node.Error = "节点版本较旧，升级后支持订阅用量"
				invResults[idx] = t
				return
			}
			if statusCode < 200 || statusCode >= 300 {
				t.node.Error = fmt.Sprintf("节点返回 HTTP %d", statusCode)
				invResults[idx] = t
				return
			}
			t.inv = inv
			t.node.Today = inv.Today
			invResults[idx] = t
		}(i, m)
	}
	wg.Wait()

	// Phase 2: Run non-Claude probes (Codex, Antigravity) in parallel with Claude
	// endpoint probes so slow endpoints never starve other providers' deadline.
	addGroup := func(groups map[string][]probeCandidate, keys *[]string, r invTarget, it subUsageInventoryItem) {
		k := accountGroupKey(it.Provider, it.AccountHash, r.node.ID, cfg.DedupeAccounts)
		if _, exists := groups[k]; !exists {
			*keys = append(*keys, k)
		}
		exp, _ := parseSubTime(it.TokenExpiresAt)
		groups[k] = append(groups[k], probeCandidate{
			machineID:   r.node.ID,
			machineName: r.node.Name,
			local:       r.node.Local,
			item:        it,
			expiresAt:   exp,
		})
	}

	otherGroups := map[string][]probeCandidate{}
	var otherKeys []string
	for _, r := range invResults {
		if r.node.Error != "" || r.node.Unsupported {
			continue
		}
		for _, it := range r.inv.Accounts {
			prov := strings.ToLower(strings.TrimSpace(it.Provider))
			if prov == "" || prov == "claude" {
				continue
			}
			it.Provider = prov
			addGroup(otherGroups, &otherKeys, r, it)
		}
	}
	sort.Strings(otherKeys)

	resolved := make(map[string]subUsageAccount, len(otherKeys))
	var resMu sync.Mutex
	var endpointAccounts []subUsageAccount
	var pwg sync.WaitGroup

	for _, key := range otherKeys {
		cands := otherGroups[key]
		pwg.Add(1)
		go func(k string, cs []probeCandidate) {
			defer pwg.Done()
			acct := u.resolveUniqueAccount(ctx, k, cs, cfg, fresh, now)
			resMu.Lock()
			resolved[k] = acct
			resMu.Unlock()
		}(key, cands)
	}

	pwg.Add(1)
	go func() {
		defer pwg.Done()
		endpointAccounts = u.resolveClaudeEndpoints(ctx, invResults, cfg, fresh, now)

		claudeGroups := map[string][]probeCandidate{}
		var claudeKeys []string
		for i, r := range invResults {
			if r.node.Error != "" || r.node.Unsupported || endpointAccounts[i].Provider != "" {
				continue
			}
			for _, it := range r.inv.Accounts {
				if strings.ToLower(strings.TrimSpace(it.Provider)) != "claude" {
					continue
				}
				it.Provider = "claude"
				addGroup(claudeGroups, &claudeKeys, r, it)
			}
		}
		sort.Strings(claudeKeys)

		var cwg sync.WaitGroup
		for _, key := range claudeKeys {
			cands := claudeGroups[key]
			cwg.Add(1)
			go func(k string, cs []probeCandidate) {
				defer cwg.Done()
				acct := u.resolveUniqueAccount(ctx, k, cs, cfg, fresh, now)
				resMu.Lock()
				resolved[k] = acct
				resMu.Unlock()
			}(key, cands)
		}
		cwg.Wait()
	}()
	pwg.Wait()

	// Map the single deduplicated probe result back to every machine that hosts it.
	knownProvs := []string{"claude", "codex", "antigravity"}
	healthyByProvider := make(map[string]map[string]bool, len(knownProvs))
	failedByProvider := make(map[string]map[string]string, len(knownProvs))
	for _, p := range knownProvs {
		healthyByProvider[p] = map[string]bool{}
		failedByProvider[p] = map[string]string{}
	}
	resolvedKeys := make(map[string]bool, len(resolved))
	for k := range resolved {
		resolvedKeys[k] = true
	}
	transientFailure := false
	nodes := make([]subUsageMachineNode, len(invResults))
	for i, r := range invResults {
		n := r.node
		mkey := subUsageMachineKey(n.ID, n.Local)
		n.Report.CollectedAt = now.UTC().Format(time.RFC3339)
		n.Report.Today = n.Today
		n.Report.TodayTokens = n.Today.Tokens
		if n.Error == "" && !n.Unsupported {
			for _, p := range knownProvs {
				if msg := strings.TrimSpace(r.inv.ProviderErrors[p]); msg != "" {
					failedByProvider[p][mkey] = msg
					transientFailure = true
				} else {
					healthyByProvider[p][mkey] = true
				}
			}
			if r.inv.ClaudeEndpoint {
				resolvedKeys[accountGroupKey(claudeEndpointProvider, "", n.ID, false)] = true
			}
			if acct := endpointAccounts[i]; acct.Provider != "" {
				if isHiddenSubAccount(acct) {
					if acct.Status == "error" {
						transientFailure = true
					}
				} else {
					n.Report.Accounts = append(n.Report.Accounts, acct)
				}
			}
			for _, it := range r.inv.Accounts {
				prov := strings.ToLower(strings.TrimSpace(it.Provider))
				if prov == "" || (prov == "claude" && endpointAccounts[i].Provider != "") {
					continue
				}
				k := accountGroupKey(prov, it.AccountHash, n.ID, cfg.DedupeAccounts)
				resolvedKeys[k] = true
				acct, ok := resolved[k]
				if !ok || acct.Provider == "" {
					transientFailure = true
					continue
				}
				if isHiddenSubAccount(acct) {
					if acct.Status == "error" {
						transientFailure = true
					}
					continue
				}
				if acct.Status == "ok" && !subAccountHasQuota(acct) {
					transientFailure = true
					continue
				}
				cp := cloneSubAccount(acct)
				if cp.Email == "" && it.Email != "" {
					cp.Email = it.Email
				}
				if cp.PlanDisplay == "" && it.PlanDisplay != "" {
					cp.PlanDisplay = it.PlanDisplay
				}
				n.Report.Accounts = append(n.Report.Accounts, cp)
			}
		} else if n.Error != "" {
			transientFailure = true
			for _, p := range knownProvs {
				failedByProvider[p][mkey] = n.Error
			}
		}
		nodes[i] = n
	}

	u.mu.Lock()
	cachedAccounts, pruned := u.collectOfflineCachedAccountsLocked(now, resolvedKeys, healthyByProvider, failedByProvider)
	if pruned {
		u.markCacheDirtyLocked()
	}
	u.mu.Unlock()

	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Local != nodes[j].Local {
			return !nodes[i].Local // show agent machines before hub
		}
		return strings.ToLower(nodes[i].Name) < strings.ToLower(nodes[j].Name)
	})

	return subUsageSnapshot{
		CollectedAt:    now,
		Machines:       nodes,
		CachedAccounts: cachedAccounts,
		TransientEmpty: transientFailure,
	}
}

func pruneUsageAccount(a subUsageAccount, snapAt, now time.Time) (subUsageAccount, bool) {
	fallbackAt := snapAt
	if t, ok := parseSubTime(a.CachedAt); ok {
		fallbackAt = t
	}
	if a.Stale && (fallbackAt.IsZero() || now.Sub(fallbackAt) > subUsageErrorStaleMax) {
		return subUsageAccount{}, false
	}
	hadWindows := len(a.Windows) > 0
	pruned, prunedWins := pruneStaleSubWindows(a, fallbackAt, now, subUsageErrorStaleMax)
	if (a.Stale || prunedWins || hadWindows) && !subAccountHasQuota(pruned) {
		return subUsageAccount{}, false
	}
	return pruned, true
}

func pruneUsageSnapshot(snap subUsageSnapshot, now time.Time) subUsageSnapshot {
	for i := range snap.Machines {
		accs := snap.Machines[i].Report.Accounts
		if len(accs) == 0 {
			continue
		}
		kept := make([]subUsageAccount, 0, len(accs))
		for _, a := range accs {
			if p, ok := pruneUsageAccount(a, snap.CollectedAt, now); ok {
				kept = append(kept, p)
			}
		}
		snap.Machines[i].Report.Accounts = kept
	}
	if len(snap.CachedAccounts) > 0 {
		kept := make([]subUsageAccount, 0, len(snap.CachedAccounts))
		for _, a := range snap.CachedAccounts {
			if p, ok := pruneUsageAccount(a, snap.CollectedAt, now); ok {
				kept = append(kept, p)
			}
		}
		snap.CachedAccounts = kept
	}
	return snap
}

func snapshotHasAccounts(snap subUsageSnapshot) bool {
	if len(snap.CachedAccounts) > 0 {
		return true
	}
	for _, m := range snap.Machines {
		if len(m.Report.Accounts) > 0 {
			return true
		}
	}
	return false
}
