package duomu

import (
	"math/rand/v2"
	"time"
)

const (
	marketRateLimitJitterMin = 30 * time.Second
	marketRateLimitJitterMax = 120 * time.Second
	marketBackoffJitter      = 0.15
)

var marketFailureBackoffs = []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, 60 * time.Minute}

func (h *extHost) marketIndexFailed(m *ExtMarket, result marketFetchResult) {
	m.FailCount++
	if result.rateLimited && !result.rateLimitReset.IsZero() {
		m.RateLimitReset = result.rateLimitReset
		jitter := marketRateLimitJitterMin + time.Duration(rand.Float64()*float64(marketRateLimitJitterMax-marketRateLimitJitterMin))
		m.NextCheckAt = result.rateLimitReset.Add(jitter)
		return
	}
	m.NextCheckAt = time.Now().Add(withMarketJitter(marketFailureBackoff(m.FailCount)))
}

func marketFailureBackoff(failures int) time.Duration {
	if failures < 1 {
		failures = 1
	}
	if failures > len(marketFailureBackoffs) {
		failures = len(marketFailureBackoffs)
	}
	return marketFailureBackoffs[failures-1]
}

func withMarketJitter(base time.Duration) time.Duration {
	factor := 1 - marketBackoffJitter + rand.Float64()*2*marketBackoffJitter
	return time.Duration(float64(base) * factor)
}

func marketIndexSucceeded(m *ExtMarket) {
	m.Error = ""
	m.FailCount = 0
	m.RateLimitReset = time.Time{}
	m.NextCheckAt = time.Time{}
}
