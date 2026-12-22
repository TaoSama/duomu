package duomu

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Local subscription usage collection: each machine (hub or node) reads only
// its own locally signed-in agent credentials (Claude Code, Codex, Antigravity)
// in two phases so the hub deduplicates accounts BEFORE any upstream API call:
//
//  1. GET /api/sub-usage/inventory — pure local credential & metadata scan
//     (zero upstream network calls; returns non-secret account hashes, tier
//     hints, token expiry timestamps, and today's local token/cache stats).
//  2. GET /api/sub-usage/probe?provider=...&account_hash=... — targeted
//     read-only usage query on the single machine selected by the hub for a
//     given account. Never refreshes OAuth tokens and never writes credential
//     files or Keychain entries. Raw tokens never leave the machine.

const (
	subUsageLocalTTL     = 45 * time.Second
	subUsageProviderWait = 24 * time.Second
	subUsageStaleKeep    = 30 * time.Minute
	subUsageMaxRespBytes = 4 << 20
	subUsageExpiryLeeway = time.Minute
)

// subUsageInventory is what GET /api/sub-usage/inventory returns (Phase 1, zero network calls).
type subUsageInventory struct {
	CollectedAt    string                  `json:"collected_at"`
	Today          tokenDayStats           `json:"today,omitempty"`
	Accounts       []subUsageInventoryItem `json:"accounts"`
	ClaudeEndpoint bool                    `json:"claude_endpoint,omitempty"`
	ProviderErrors map[string]string       `json:"provider_errors,omitempty"`
}

// subUsageInventoryItem describes one locally signed-in agent subscription
// without making any upstream network call and without exposing any credentials.
type subUsageInventoryItem struct {
	Provider       string `json:"provider"` // claude | codex | antigravity
	AccountHash    string `json:"account_hash,omitempty"`
	Email          string `json:"email,omitempty"`
	Plan           string `json:"plan,omitempty"`
	PlanRaw        string `json:"plan_raw,omitempty"`
	PlanDisplay    string `json:"plan_display,omitempty"`
	TokenValid     bool   `json:"token_valid"`                // locally checked access token validity
	TokenExpiresAt string `json:"token_expires_at,omitempty"` // RFC3339 when known
	HasSnapshot    bool   `json:"has_snapshot,omitempty"`     // local offline snapshot available (e.g. Codex rollout)
	FromKeychain   bool   `json:"from_keychain,omitempty"`    // credential lives in OS Keychain (avoid unnecessary probes when file-backed machine exists)
}

// subUsageProbeResult is what GET /api/sub-usage/probe returns (Phase 2).
type subUsageProbeResult struct {
	Account    *subUsageAccount `json:"account,omitempty"`
	RateLimit  bool             `json:"rate_limit,omitempty"`  // HTTP 429
	RetryAfter int              `json:"retry_after,omitempty"` // seconds from Retry-After header
	AuthFailed bool             `json:"auth_failed,omitempty"` // HTTP 401/403 or locally expired
	Skip       bool             `json:"skip,omitempty"`        // endpoint has no current account this round

	// Unexported probe-local diagnostics: pools ("gemini", "partner", or "*")
	// where any source reported an invalid/out-of-range or unparseable quota entry.
	invalidPools map[string]bool
}

// subUsageMachineReport is what GET /api/sub-usage returns for one machine.
type subUsageMachineReport struct {
	CollectedAt string            `json:"collected_at"`
	TodayTokens int64             `json:"today_tokens,omitempty"`
	Today       tokenDayStats     `json:"today,omitempty"`
	Accounts    []subUsageAccount `json:"accounts"`
}

// subUsageAccount is one locally signed-in agent subscription on one machine.
// It contains only display metadata and quota numbers — never credentials.
type subUsageAccount struct {
	Provider        string                   `json:"provider"` // claude | codex | antigravity
	AccountHash     string                   `json:"account_hash,omitempty"`
	Label           string                   `json:"label,omitempty"`
	Email           string                   `json:"email,omitempty"`
	Plan            string                   `json:"plan,omitempty"`
	PlanRaw         string                   `json:"plan_raw,omitempty"`
	PlanDisplay     string                   `json:"plan_display,omitempty"`
	Status          string                   `json:"status"` // ok | limited | expired | error
	Error           string                   `json:"error,omitempty"`
	Stale           bool                     `json:"stale,omitempty"`
	CachedAt        string                   `json:"cached_at,omitempty"`
	AvailableAt     string                   `json:"available_at,omitempty"` // RFC3339 when limited/cooldown
	Windows         []subUsageWindow         `json:"windows,omitempty"`
	Credit          *subUsageCredit          `json:"credit,omitempty"`
	EndpointBinding *subUsageEndpointBinding `json:"endpoint_binding,omitempty"`
}

// subUsageEndpointBinding carries the non-secret provenance of a gateway
// usage reading across the node tunnel. It never includes the session ID,
// base URL or access token.
type subUsageEndpointBinding struct {
	Provider    string `json:"provider"`
	SessionHash string `json:"session_hash"`
	Accounts    int    `json:"accounts"`
}

// subUsageWindow is one quota window (e.g. 5H, 7D, Gemini 5H, Partner 5H).
type subUsageWindow struct {
	Kind        string  `json:"kind"`
	Label       string  `json:"label"`
	Scope       string  `json:"scope,omitempty"` // "" (account-wide) | "model"
	ScopedModel string  `json:"scoped_model,omitempty"`
	UsedPercent float64 `json:"used_percent"` // 0..100
	ResetsAt    string  `json:"resets_at,omitempty"`
	CheckedAt   string  `json:"checked_at,omitempty"`
	Stale       bool    `json:"stale,omitempty"`
}

// subUsageCredit represents an optional credit balance or overage pool.
type subUsageCredit struct {
	Left  float64 `json:"left"`
	Limit float64 `json:"limit,omitempty"`
	Unit  string  `json:"unit,omitempty"` // credits | USD
}

// subUsageCollector gathers local agent subscription inventory & targeted probes.
type subUsageCollector struct {
	home     string
	cacheDir string
	sysmon   *sysMonitor
	client   *http.Client
	now      func() time.Time

	claudeURL       string
	codexURL        string
	agyURLs         []string
	agyStrictModels bool // when true, always await fetchAvailableModels (within backfill wait) to validate cross-source integrity

	readClaudeKeychainFn       func(ctx context.Context, service string) ([]byte, bool)
	readCodexKeychainFn        func(ctx context.Context, service string) ([]byte, bool)
	readKeychainMetaFn         func(ctx context.Context, service, account string) (keychainMeta, bool)
	readKeychainSecretFn       func(ctx context.Context, service, account string) ([]byte, bool)
	readKeychainMetaStatusFn   func(ctx context.Context, service, account string) (keychainMeta, subUsageCredState)
	readKeychainSecretStatusFn func(ctx context.Context, service, account string) ([]byte, subUsageCredState)
	claudeEnvFn                func(ctx context.Context) (map[string]string, bool) // Claude Code's environment, false when unread; nil: official usage only
	claudeSessionFn            func() string                                       // latest live Claude Code session ID

	mu               sync.Mutex
	cached           *subUsageMachineReport
	cachedAt         time.Time
	lastGood         map[string]cachedSubAccount // provider → last good reading for transient fallback
	proxyClients     map[string]*http.Client     // normalized proxy spec → cached http.Client
	agyKeychain      agyKeychainCacheEntry       // cached non-secret metadata for macOS Keychain Antigravity token
	agyKeychainRetry map[keychainMeta]time.Time  // per-(cdat,mdat) short cooldown after transient Keychain -w read failure
	inFlight         chan struct{}
	claudeEP         claudeEndpoint
	claudeEPAt       time.Time
	claudeEPRead     bool   // a read of claudeEP is under way
	claudeMeGone     string // base URL whose /me/usage answered 404
}

type keychainMeta struct {
	cdat string
	mdat string
}

type agyKeychainCacheEntry struct {
	set         bool
	cdat        string
	mdat        string
	email       string
	accountHash string
	expiresAt   time.Time
	failed      bool
}

const agyKeychainReadFailTTL = time.Minute

func (c *subUsageCollector) pruneAgyKeychainRetryLocked(now time.Time) {
	for k, until := range c.agyKeychainRetry {
		if !now.Before(until) {
			delete(c.agyKeychainRetry, k)
		}
	}
}

func (c *subUsageCollector) agyKeychainReadCoolingLocked(meta keychainMeta, now time.Time) bool {
	c.pruneAgyKeychainRetryLocked(now)
	return now.Before(c.agyKeychainRetry[meta])
}

func (c *subUsageCollector) recordAgyKeychainReadFailure(meta keychainMeta, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agyKeychainRetry == nil {
		c.agyKeychainRetry = map[keychainMeta]time.Time{}
	}
	c.pruneAgyKeychainRetryLocked(now)
	if until := now.Add(agyKeychainReadFailTTL); until.After(c.agyKeychainRetry[meta]) {
		c.agyKeychainRetry[meta] = until
	}
}

type subUsageProxyCtxKey struct{}

type cachedSubAccount struct {
	acct subUsageAccount
	at   time.Time
}

func newSubUsageCollector(home string, sysmon *sysMonitor) *subUsageCollector {
	return &subUsageCollector{
		home:                       home,
		sysmon:                     sysmon,
		client:                     subUsageHTTPClient(subUsageProviderWait),
		now:                        time.Now,
		claudeURL:                  defaultClaudeUsageURL,
		codexURL:                   defaultCodexUsageURL,
		agyURLs:                    append([]string(nil), defaultAgyBaseURLs...),
		readClaudeKeychainFn:       readLocalKeychainSecret,
		readCodexKeychainFn:        readLocalKeychainSecret,
		readKeychainMetaFn:         readLocalKeychainMeta,
		readKeychainSecretFn:       readLocalKeychainAccountSecret,
		readKeychainMetaStatusFn:   readLocalKeychainMetaStatus,
		readKeychainSecretStatusFn: readLocalKeychainAccountSecretStatus,
		lastGood:                   map[string]cachedSubAccount{},
		proxyClients:               map[string]*http.Client{},
	}
}

func (s *Server) localSubUsageCollector() *subUsageCollector {
	s.subUsageMu.Lock()
	defer s.subUsageMu.Unlock()
	if s.subUsage == nil {
		s.subUsage = newSubUsageCollector(s.home, s.sysmon)
		s.subUsage.cacheDir = collieDir()
		c := s.subUsage
		c.claudeEnvFn = func(ctx context.Context) (map[string]string, bool) { return readClaudeEnv(ctx, c.home) }
		c.claudeSessionFn = s.latestClaudeSession
	}
	return s.subUsage
}

func (s *Server) getSubUsage(w http.ResponseWriter, r *http.Request) {
	fresh := r.URL.Query().Get("fresh") == "1" || (r.URL.Query().Has("fresh") && r.URL.Query().Get("fresh") == "")
	rep := s.localSubUsageCollector().collect(r.Context(), fresh)
	writeJSON(w, 200, rep)
}

func (s *Server) getSubUsageInventory(w http.ResponseWriter, r *http.Request) {
	inv := s.localSubUsageCollector().inventory(r.Context())
	writeJSON(w, 200, inv)
}

func (s *Server) getSubUsageProbe(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	prov := strings.ToLower(strings.TrimSpace(q.Get("provider")))
	hash := strings.ToLower(strings.TrimSpace(q.Get("account_hash")))
	proxy := strings.TrimSpace(q.Get("proxy"))
	ctx := r.Context()
	if rawMS := strings.TrimSpace(q.Get("timeout_ms")); rawMS != "" {
		if ms, err := strconv.Atoi(rawMS); err == nil && ms > 0 {
			d := time.Duration(ms) * time.Millisecond
			if d < subUsageProviderWait {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, d)
				defer cancel()
			}
		}
	}
	res := s.localSubUsageCollector().probeOne(ctx, prov, hash, proxy)
	writeJSON(w, 200, res)
}

// inventory performs Phase 1: pure local file/Keychain inspection with zero
// upstream network calls.
func (c *subUsageCollector) inventory(ctx context.Context) subUsageInventory {
	now := c.now()
	_, _, claudeEndpoint := c.claudeEndpointLive()
	var items []subUsageInventoryItem
	var provErrs map[string]string
	recordReadErr := func(prov string, st subUsageCredState) {
		if st == credFailed {
			if provErrs == nil {
				provErrs = map[string]string{}
			}
			provErrs[prov] = "本地凭据读取失败"
		}
	}
	if it, st := c.inventoryClaudeWithStatus(ctx, now); it != nil {
		items = append(items, *it)
	} else {
		recordReadErr("claude", st)
	}
	if it, st := c.inventoryCodexWithStatus(ctx, now); it != nil {
		items = append(items, *it)
	} else {
		recordReadErr("codex", st)
	}
	if it, st := c.inventoryAntigravityWithStatus(ctx, now); it != nil {
		items = append(items, *it)
	} else {
		recordReadErr("antigravity", st)
	}
	if items == nil {
		items = []subUsageInventoryItem{}
	}
	var today tokenDayStats
	if c.sysmon != nil && c.sysmon.meter != nil {
		today = c.sysmon.meter.todayDetail(now)
	}
	return subUsageInventory{
		CollectedAt:    now.UTC().Format(time.RFC3339),
		Today:          today,
		Accounts:       items,
		ClaudeEndpoint: claudeEndpoint,
		ProviderErrors: provErrs,
	}
}

// probeOne performs Phase 2: targeted read-only usage fetch for a single
// provider/account_hash on this machine. Never refreshes tokens or writes files.
func (c *subUsageCollector) probeOne(ctx context.Context, provider, expectedHash, proxySpec string) subUsageProbeResult {
	now := c.now()
	pctx, cancel := context.WithTimeout(ctx, subUsageProviderWait)
	defer cancel()
	if proxySpec = normalizeSubUsageProxyURL(proxySpec); proxySpec != "" {
		pctx = context.WithValue(pctx, subUsageProxyCtxKey{}, proxySpec)
	}

	var res subUsageProbeResult
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "claude":
		res = c.probeClaude(pctx, now, expectedHash)
	case claudeEndpointProvider:
		res = c.probeClaudeEndpoint(pctx)
	case "codex":
		res = c.probeCodex(pctx, now, expectedHash)
	case "antigravity":
		res = c.probeAntigravity(pctx, now, expectedHash)
	default:
		return subUsageProbeResult{}
	}
	if res.Account != nil {
		res.Account.Error = sanitizeSubUsageText(res.Account.Error)
	}
	return res
}

func (c *subUsageCollector) collect(ctx context.Context, fresh bool) subUsageMachineReport {
	for {
		c.mu.Lock()
		now := c.now()
		if !fresh && c.cached != nil && now.Sub(c.cachedAt) < subUsageLocalTTL {
			out := cloneMachineReport(*c.cached)
			c.mu.Unlock()
			return out
		}
		if c.inFlight != nil {
			wait := c.inFlight
			c.mu.Unlock()
			select {
			case <-wait:
				fresh = false
				continue
			case <-ctx.Done():
				c.mu.Lock()
				if c.cached != nil {
					out := cloneMachineReport(*c.cached)
					c.mu.Unlock()
					return out
				}
				c.mu.Unlock()
				return subUsageMachineReport{CollectedAt: now.UTC().Format(time.RFC3339), Accounts: []subUsageAccount{}}
			}
		}
		done := make(chan struct{})
		c.inFlight = done
		c.mu.Unlock()

		rep := c.probeAll(ctx)

		c.mu.Lock()
		c.cached = &rep
		c.cachedAt = c.now()
		c.inFlight = nil
		close(done)
		out := cloneMachineReport(rep)
		c.mu.Unlock()
		return out
	}
}

func (c *subUsageCollector) probeAll(ctx context.Context) subUsageMachineReport {
	now := c.now()
	providers := []string{"claude", "codex", "antigravity"}
	results := make([]*subUsageAccount, len(providers))
	cacheKeys := make([]string, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func(idx int, prov string) {
			defer wg.Done()
			cacheKeys[idx] = prov
			if prov == "claude" {
				if res := c.probeOne(ctx, claudeEndpointProvider, "", ""); !res.Skip && res.Account != nil {
					if res.Account.Status != "error" {
						results[idx] = res.Account
						cacheKeys[idx] = claudeEndpointProvider
						return
					}
					c.mu.Lock()
					prev, hasGood := c.lastGood[claudeEndpointProvider]
					c.mu.Unlock()
					if hasGood && now.Sub(prev.at) <= subUsageStaleKeep {
						results[idx] = res.Account
						cacheKeys[idx] = claudeEndpointProvider
						return
					}
					log.Printf("subusage: hide claude-endpoint error (local): %s", sanitizeSubUsageText(res.Account.Error))
				}
			}
			results[idx] = c.probeOne(ctx, prov, "", "").Account
		}(i, p)
	}
	wg.Wait()

	accounts := make([]subUsageAccount, 0, len(providers))
	c.mu.Lock()
	for i, a := range results {
		if a == nil {
			continue
		}
		a.Error = sanitizeSubUsageText(a.Error)
		if a.Status == "ok" || a.Status == "limited" {
			if subAccountHasQuota(*a) {
				if prev, ok := c.lastGood[cacheKeys[i]]; ok {
					merged := mergeSubUsageAccountWindows(*a, &prev.acct, prev.at, now)
					a = &merged
				}
				c.lastGood[cacheKeys[i]] = cachedSubAccount{acct: cleanGoodSubAccount(*a, now), at: now}
			} else if prev, ok := c.lastGood[cacheKeys[i]]; ok && now.Sub(prev.at) <= subUsageErrorStaleMax {
				fallback := buildCachedSubAccount(prev.acct, prev.at, now, "上游暂未返回额度窗口")
				fallback.Error = "使用缓存：上游暂未返回额度窗口"
				a = &fallback
			}
		} else if a.Status == "error" && len(a.Windows) == 0 {
			if prev, ok := c.lastGood[cacheKeys[i]]; ok && now.Sub(prev.at) <= subUsageErrorStaleMax {
				fallback := buildCachedSubAccount(prev.acct, prev.at, now, a.Error)
				if a.Error != "" {
					fallback.Error = "使用缓存：" + a.Error
				}
				a = &fallback
			}
		}
		if isHiddenSubAccount(*a) {
			log.Printf("subusage: hide %s (%s, local): %s", a.Provider, a.Status, a.Error)
			continue
		}
		accounts = append(accounts, *a)
	}
	c.mu.Unlock()

	var today tokenDayStats
	if c.sysmon != nil && c.sysmon.meter != nil {
		today = c.sysmon.meter.todayDetail(now)
	}
	return subUsageMachineReport{
		CollectedAt: now.UTC().Format(time.RFC3339),
		TodayTokens: today.Tokens,
		Today:       today,
		Accounts:    accounts,
	}
}
