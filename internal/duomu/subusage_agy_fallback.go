package duomu

import (
	"context"
	"net/http"
	"time"
)

const (
	agyRateLimitFallbackMargin = 300 * time.Millisecond
	agyRateLimitFallbackMax    = 8 * time.Second
	agyCancelDrainWait         = 50 * time.Millisecond
)

type agyCallRes struct {
	code int
	hdr  http.Header
	body []byte
	err  error
}

// agyRateLimitTracker carries confirmed HTTP 429 state and the largest
// Retry-After across loadCodeAssist fallback and follow-up quota calls so
// probing a secondary endpoint never downgrades a known rate limit into
// AuthFailed, a generic error, or a shorter Retry-After.
type agyRateLimitTracker struct {
	hit           bool
	maxRetryAfter int
}

func (r *agyRateLimitTracker) record(code int, hdr http.Header, now time.Time) bool {
	if code != http.StatusTooManyRequests {
		return false
	}
	r.hit = true
	if ra := parseRetryAfterSeconds(hdr, now); ra > r.maxRetryAfter {
		r.maxRetryAfter = ra
	}
	return true
}

func (r *agyRateLimitTracker) result(acct *subUsageAccount) (subUsageProbeResult, bool) {
	if !r.hit {
		return subUsageProbeResult{}, false
	}
	acct.Status = "error"
	acct.Error = "用量接口请求频率受限，稍后自动重试"
	return subUsageProbeResult{Account: acct, RateLimit: true, RetryAfter: r.maxRetryAfter}, true
}

// agyRateLimitFallbackContext bounds a fallback request after an earlier
// endpoint already returned HTTP 429, reserving return margin for cross-node
// RPC delivery so a slow fallback cannot turn a known 429 into a hub timeout.
func agyRateLimitFallbackContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	dl, ok := ctx.Deadline()
	if !ok {
		fctx, cancel := context.WithCancel(ctx)
		return fctx, cancel, true
	}
	rem := time.Until(dl)
	margin := agyRateLimitFallbackMargin
	if third := rem / 3; third > margin {
		margin = third
	}
	budget := rem - margin
	if budget <= 0 {
		return nil, nil, false
	}
	if budget > agyRateLimitFallbackMax {
		budget = agyRateLimitFallbackMax
	}
	fctx, cancel := context.WithTimeout(ctx, budget)
	return fctx, cancel, true
}

// drainAgyCalls waits briefly after canceling in-flight quota calls so any
// response that already delivered HTTP headers (such as 429 + Retry-After)
// before its body read was interrupted is still observed.
func drainAgyCalls(ctx context.Context, sumRes, modRes *agyCallRes, gotSum, gotMod *bool, sumCh, modCh <-chan agyCallRes) {
	timer := time.NewTimer(agyCancelDrainWait)
	defer timer.Stop()
	for !*gotSum || !*gotMod {
		var sCh, mCh <-chan agyCallRes
		if !*gotSum {
			sCh = sumCh
		}
		if !*gotMod {
			mCh = modCh
		}
		select {
		case *sumRes = <-sCh:
			*gotSum = true
		case *modRes = <-mCh:
			*gotMod = true
		case <-timer.C:
			*gotSum, *gotMod = true, true
		case <-ctx.Done():
			*gotSum, *gotMod = true, true
		}
	}
}
