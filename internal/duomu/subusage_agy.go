package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"
)

var defaultAgyBaseURLs = []string{
	"https://daily-cloudcode-pa.googleapis.com",
	"https://cloudcode-pa.googleapis.com",
}

type agyLoadCodeAssistResp struct {
	CurrentTier *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"currentTier"`
	PaidTier *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"paidTier"`
	CloudAICompanionProject json.RawMessage `json:"cloudaicompanionProject"`
}

type agyQuotaSummaryResp struct {
	Groups []struct {
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Buckets     []struct {
			BucketID          string   `json:"bucketId"`
			DisplayName       string   `json:"displayName"`
			Window            string   `json:"window"` // "5h" | "weekly"
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTime         string   `json:"resetTime"`
			Disabled          bool     `json:"disabled"`
		} `json:"buckets"`
	} `json:"groups"`
}

type agyFetchModelsResp struct {
	Models map[string]struct {
		DisplayName string `json:"displayName"`
		QuotaInfo   *struct {
			RemainingFraction *float64 `json:"remainingFraction"`
			ResetTime         string   `json:"resetTime"`
		} `json:"quotaInfo"`
	} `json:"models"`
}

func (c *subUsageCollector) probeAntigravity(ctx context.Context, now time.Time, expectedHash string) subUsageProbeResult {
	loc, ok := c.resolveAgyForProbe(ctx, now, expectedHash)
	if !ok {
		return subUsageProbeResult{}
	}
	if expectedHash != "" && loc.accountHash != "" && !strings.EqualFold(expectedHash, loc.accountHash) {
		return subUsageProbeResult{}
	}
	acct := &subUsageAccount{
		Provider:    "antigravity",
		AccountHash: loc.accountHash,
		Email:       loc.email,
		Status:      "ok",
	}
	if !loc.tokenValid {
		acct.Status = "expired"
		acct.Error = "等待本机 Agent 刷新"
		return subUsageProbeResult{Account: acct, AuthFailed: true}
	}

	ua := fmt.Sprintf("antigravity/hub/3.0.0 %s/%s", runtime.GOOS, runtime.GOARCH)
	var (
		baseUsed  string
		projectID string
		lastCode  int
		lastErr   error
		rl        agyRateLimitTracker
	)
	loadBody, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"ideType":    "ANTIGRAVITY",
			"platform":   "PLATFORM_UNSPECIFIED",
			"pluginType": "GEMINI",
		},
	})

	for _, base := range c.agyURLs {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if base == "" {
			continue
		}
		reqCtx := ctx
		var reqCancel context.CancelFunc
		if rl.hit {
			var ok bool
			reqCtx, reqCancel, ok = agyRateLimitFallbackContext(ctx)
			if !ok {
				break
			}
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/v1internal:loadCodeAssist", bytes.NewReader(loadBody))
		if err != nil {
			if reqCancel != nil {
				reqCancel()
			}
			lastErr = err
			continue
		}
		req.Header.Set("Authorization", "Bearer "+loc.accessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", ua)
		code, hdr, body, err := c.doJSONWithHeaders(reqCtx, req)
		reqCtxExpired := reqCtx.Err() != nil
		if reqCancel != nil {
			reqCancel()
		}
		// Extract 429 + Retry-After before checking body read errors so a
		// stalled body on a fallback endpoint cannot discard a longer Retry-After.
		if rl.record(code, hdr, now) {
			if reqCtxExpired {
				break
			}
			continue
		}
		if err != nil {
			lastErr = err
			if rl.hit && reqCtxExpired {
				break
			}
			continue
		}
		lastCode = code
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			if rl.hit {
				continue
			}
			acct.Status = "expired"
			acct.Error = "等待本机 Agent 刷新"
			return subUsageProbeResult{Account: acct, AuthFailed: true}
		}
		if code < 200 || code >= 300 {
			continue
		}
		var lr agyLoadCodeAssistResp
		if parseSubUsageJSON(body, &lr) != nil {
			continue
		}
		tierID, tierName := "", ""
		if lr.PaidTier != nil && strings.TrimSpace(lr.PaidTier.ID) != "" {
			tierID = strings.TrimSpace(lr.PaidTier.ID)
			tierName = strings.TrimSpace(lr.PaidTier.Name)
		} else if lr.CurrentTier != nil {
			tierID = strings.TrimSpace(lr.CurrentTier.ID)
			tierName = strings.TrimSpace(lr.CurrentTier.Name)
		}
		acct.Plan = tierID
		acct.PlanRaw = tierID
		acct.PlanDisplay = formatSubPlanDisplay("antigravity", tierID, tierID, tierName)
		projectID = parseAgyProjectID(lr.CloudAICompanionProject)
		baseUsed = base
		break
	}

	if baseUsed == "" {
		if res, ok := rl.result(acct); ok {
			return res
		}
		acct.Status = "error"
		if lastCode > 0 {
			acct.Error = fmt.Sprintf("用量接口返回 HTTP %d", lastCode)
		} else if lastErr != nil {
			acct.Error = "请求用量接口超时或网络不可达"
		} else {
			acct.Error = "未能连接 Antigravity 用量接口"
		}
		return subUsageProbeResult{Account: acct}
	}

	modelsBody, _ := json.Marshal(map[string]any{"project": projectID})
	checkedAt := now.UTC().Format(time.RFC3339)

	postAgy := func(reqCtx context.Context, path string) agyCallRes {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseUsed+path, bytes.NewReader(modelsBody))
		if err != nil {
			return agyCallRes{err: err}
		}
		req.Header.Set("Authorization", "Bearer "+loc.accessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", ua)
		code, hdr, body, err := c.doJSONWithHeaders(reqCtx, req)
		return agyCallRes{code: code, hdr: hdr, body: body, err: err}
	}

	// Reserve return margin before ctx expires so slow quota calls cannot cause
	// hub RPC cancellation; after a prior 429, use the stricter fallback budget.
	var fetchCtx context.Context
	var fetchCancel context.CancelFunc
	if rl.hit {
		var ok bool
		fetchCtx, fetchCancel, ok = agyRateLimitFallbackContext(ctx)
		if !ok {
			res, _ := rl.result(acct)
			return res
		}
	} else {
		fetchCtx, fetchCancel = agySupplementContext(ctx)
	}
	defer fetchCancel()
	sumCtx, sumCancel := context.WithCancel(fetchCtx)
	defer sumCancel()
	modCtx, modCancel := context.WithCancel(fetchCtx)
	defer modCancel()

	// Query summary (5H + 7D for Gemini & Partner) and available models (per-model
	// 5H + reset times) in parallel, then merge so partial summary responses (e.g.
	// Partner-only groups or omitted resetTime) keep all available windows.
	sumCh := make(chan agyCallRes, 1)
	modCh := make(chan agyCallRes, 1)
	go func() { sumCh <- postAgy(sumCtx, "/v1internal:retrieveUserQuotaSummary") }()
	go func() { modCh <- postAgy(modCtx, "/v1internal:fetchAvailableModels") }()

	var sumRes, modRes agyCallRes
	var sumWins, modWins []subUsageWindow
	var invalidPools map[string]bool
	var sumOK, modOK, gotSum, gotMod bool
	var backfillTimer *time.Timer
	var backfillCh <-chan time.Time
	defer func() {
		if backfillTimer != nil {
			backfillTimer.Stop()
		}
	}()
	for !gotSum || !gotMod {
		var sCh <-chan agyCallRes
		if !gotSum {
			sCh = sumCh
		}
		var mCh <-chan agyCallRes
		if !gotMod {
			mCh = modCh
		}
		select {
		case sumRes = <-sCh:
			gotSum = true
			if sumRes.err == nil && sumRes.code >= 200 && sumRes.code < 300 {
				var sw agyQuotaSummaryWire
				if parseSubUsageJSON(sumRes.body, &sw) == nil {
					sumOK = true
					sr, sumInvalid := sw.toSummaryAndInvalid()
					sumWins = parseAgyQuotaSummary(sr, checkedAt)
					invalidPools = mergeInvalidPools(invalidPools, sumInvalid)
					if !gotMod && !c.agyStrictModels && agySummaryHasQuota(sumWins) {
						// Check non-blockingly if models already finished so we merge
						// reset times for free when fast, without stalling on slow models.
						select {
						case modRes = <-modCh:
							gotMod = true
							if modRes.err == nil && modRes.code >= 200 && modRes.code < 300 {
								var mw agyFetchModelsWire
								if parseSubUsageJSON(modRes.body, &mw) == nil {
									modOK = true
									mr, modInvalid := mw.toModelsAndInvalid()
									modWins = parseAgyFetchModels(mr, checkedAt)
									invalidPools = mergeInvalidPools(invalidPools, modInvalid)
								} else {
									invalidPools = mergeInvalidPools(invalidPools, map[string]bool{"*": true})
								}
							}
						default:
						}
					}
					if !gotMod && !c.agyStrictModels && agySummaryHasQuota(sumWins) {
						wait := agyOptionalBackfillWait(fetchCtx, sumWins)
						if wait <= 0 {
							modCancel()
							gotMod = true
						} else {
							backfillTimer = time.NewTimer(wait)
							backfillCh = backfillTimer.C
						}
					}
				} else {
					invalidPools = mergeInvalidPools(invalidPools, map[string]bool{"*": true})
				}
			}
		case modRes = <-mCh:
			gotMod = true
			if modRes.err == nil && modRes.code >= 200 && modRes.code < 300 {
				var mw agyFetchModelsWire
				if parseSubUsageJSON(modRes.body, &mw) == nil {
					modOK = true
					mr, modInvalid := mw.toModelsAndInvalid()
					modWins = parseAgyFetchModels(mr, checkedAt)
					invalidPools = mergeInvalidPools(invalidPools, modInvalid)
				} else {
					invalidPools = mergeInvalidPools(invalidPools, map[string]bool{"*": true})
				}
			}
		case <-backfillCh:
			modCancel()
			gotMod = true
		case <-fetchCtx.Done():
			sumCancel()
			modCancel()
			drainAgyCalls(ctx, &sumRes, &modRes, &gotSum, &gotMod, sumCh, modCh)
		}
	}

	// Strict router probes must observe both quota endpoints before trusting a
	// healthy verdict; a slow, errored, or timed-out endpoint cannot be masked
	// by the other endpoint returning healthy first.
	if c.agyStrictModels && (!sumOK || !modOK) {
		invalidPools = mergeInvalidPools(invalidPools, map[string]bool{"*": true})
	}

	wins, limited, availAt := mergeAgyWindows(sumWins, modWins, now)
	if len(wins) > 0 {
		acct.Windows = wins
		if limited {
			acct.Status = "limited"
			acct.AvailableAt = availAt
		}
		return subUsageProbeResult{Account: acct, invalidPools: invalidPools}
	}

	rl.record(sumRes.code, sumRes.hdr, now)
	rl.record(modRes.code, modRes.hdr, now)
	if res, ok := rl.result(acct); ok {
		return res
	}

	if sumRes.code == http.StatusUnauthorized || sumRes.code == http.StatusForbidden ||
		modRes.code == http.StatusUnauthorized || modRes.code == http.StatusForbidden {
		acct.Status = "expired"
		acct.Error = "等待本机 Agent 刷新"
		return subUsageProbeResult{Account: acct, AuthFailed: true}
	}
	if sumOK && modOK {
		return subUsageProbeResult{Skip: true, invalidPools: invalidPools}
	}

	acct.Status = "error"
	switch {
	case modRes.code > 0 && (modRes.code < 200 || modRes.code >= 300):
		acct.Error = fmt.Sprintf("模型额度接口返回 HTTP %d", modRes.code)
	case sumRes.code > 0 && (sumRes.code < 200 || sumRes.code >= 300):
		acct.Error = fmt.Sprintf("模型额度接口返回 HTTP %d", sumRes.code)
	case modRes.err != nil || sumRes.err != nil || fetchCtx.Err() != nil:
		acct.Error = "拉取模型额度超时"
	default:
		acct.Error = "模型额度返回格式无法解析"
	}
	return subUsageProbeResult{Account: acct}
}

const (
	agySupplementReturnMargin = 200 * time.Millisecond
	agyResetBackfillWait      = 1500 * time.Millisecond
	agyResetBackfillMinRemain = 2 * time.Second
)

func agySupplementContext(ctx context.Context) (context.Context, context.CancelFunc) {
	dl, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	rem := time.Until(dl)
	if rem <= 40*time.Millisecond {
		return context.WithCancel(ctx)
	}
	margin := agySupplementReturnMargin
	if q := rem / 4; q < margin {
		margin = q
	}
	return context.WithDeadline(ctx, dl.Add(-margin))
}

// agySummaryHasQuota reports whether retrieveUserQuotaSummary already returned
// Gemini quota (e.g. 5H/7D/Partner), making fetchAvailableModels only an
// optional reset-time backfill that should not stall the probe.
func agySummaryHasQuota(wins []subUsageWindow) bool {
	for _, w := range wins {
		if w.Kind == "gemini_five_hour" {
			return true
		}
	}
	return false
}

// agyOptionalBackfillWait returns how long to wait for fetchAvailableModels to
// backfill a missing Partner 5H window or missing Gemini 5H reset time once
// summary already provided Gemini quota. Returns 0 (cancel immediately) when
// summary already carries both Gemini 5H (with reset time) and Partner 5H, or
// when remaining budget cannot afford cross-node RTT overhead.
func agyOptionalBackfillWait(ctx context.Context, wins []subUsageWindow) time.Duration {
	var hasGemReset, hasPartner5H bool
	for _, w := range wins {
		if w.Kind == "gemini_five_hour" && w.ResetsAt != "" {
			hasGemReset = true
		}
		if w.Kind == "partner_five_hour" {
			hasPartner5H = true
		}
	}
	if hasGemReset && hasPartner5H {
		return 0
	}
	dl, ok := ctx.Deadline()
	if !ok {
		return agyResetBackfillWait
	}
	avail := time.Until(dl) - agyResetBackfillMinRemain
	if avail <= 0 {
		return 0
	}
	if avail < agyResetBackfillWait {
		return avail
	}
	return agyResetBackfillWait
}
