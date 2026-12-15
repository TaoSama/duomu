package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newResolveUnitHub builds a subUsageHub wired to a real Herdr registry whose
// remote machines carry scripted HTTP transports, so resolveUniqueAccount can
// be exercised deterministically without httptest servers or upstream calls.
func newResolveUnitHub(t *testing.T) *subUsageHub {
	t.Helper()
	dir := t.TempDir()
	u := &subUsageHub{
		now:         time.Now,
		acctState:   map[string]*acctCacheEntry{},
		authBlocked: map[string]string{},
	}
	u.s = &Server{home: dir, herdr: newHerdr("", "test", dir)}
	return u
}

func scriptedProbeClient(t *testing.T, calls *atomic.Int32, respond func(call int) subUsageProbeResult) *http.Client {
	t.Helper()
	return &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		n := int(calls.Add(1))
		body, err := json.Marshal(respond(n))
		if err != nil {
			t.Fatalf("marshal scripted probe result: %v", err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{},
			Body:       io.NopCloser(bytes.NewReader(body)),
		}, nil
	})}
}

func resolveUnitCandidate(machineID, machineName, expiresAt, provider string) probeCandidate {
	exp, _ := parseSubTime(expiresAt)
	return probeCandidate{
		machineID:   machineID,
		machineName: machineName,
		expiresAt:   exp,
		item: subUsageInventoryItem{
			Provider:       provider,
			AccountHash:    "unit-acc",
			Email:          "u@example.com",
			TokenValid:     true,
			TokenExpiresAt: expiresAt,
		},
	}
}

func resolveOKAccount(provider string, now time.Time, percent float64) *subUsageAccount {
	return &subUsageAccount{
		Provider:    provider,
		AccountHash: "unit-acc",
		Email:       "u@example.com",
		PlanDisplay: "Pro",
		Status:      "ok",
		Windows: []subUsageWindow{{
			Kind:        "five_hour",
			Label:       "5H",
			UsedPercent: percent,
			ResetsAt:    now.Add(2 * time.Hour).Format(time.RFC3339),
			CheckedAt:   now.Format(time.RFC3339),
		}},
	}
}

// TestSubUsageSkipFailoverTriesRemainingMachines requires a healthy later
// machine to win when the first sorted machine has no readable quota windows.
func TestSubUsageSkipFailoverTriesRemainingMachines(t *testing.T) {
	base := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	key := "antigravity:skip-failover"
	exp := base.Add(2 * time.Hour).Format(time.RFC3339)

	var skipCalls, okCalls atomic.Int32
	u := newResolveUnitHub(t)
	u.s.herdr.attach(&Machine{
		ID: "node-a", Name: "node-a", Online: true,
		client: scriptedProbeClient(t, &skipCalls, func(int) subUsageProbeResult {
			return subUsageProbeResult{Skip: true}
		}),
	})
	u.s.herdr.attach(&Machine{
		ID: "node-b", Name: "node-b", Online: true,
		client: scriptedProbeClient(t, &okCalls, func(int) subUsageProbeResult {
			return subUsageProbeResult{Account: resolveOKAccount("antigravity", base, 12)}
		}),
	})

	// Equal expiry + alphabetical names make node-a the first sorted candidate.
	cands := []probeCandidate{
		resolveUnitCandidate("node-a", "node-a", exp, "antigravity"),
		resolveUnitCandidate("node-b", "node-b", exp, "antigravity"),
	}
	out := u.resolveUniqueAccount(context.Background(), key, cands, subUsageConfig{RefreshEvery: 5 * time.Minute}, false, base)

	if skipCalls.Load() != 1 {
		t.Fatalf("Skip machine probes = %d, want 1", skipCalls.Load())
	}
	if okCalls.Load() != 1 {
		t.Fatalf("healthy fallback machine probes = %d, want 1 (Skip must fail over)", okCalls.Load())
	}
	if out.Status != "ok" || len(out.Windows) != 1 || out.Windows[0].UsedPercent != 12 {
		t.Fatalf("expected node-b ok quota to win, got %+v", out)
	}
	u.mu.Lock()
	st := u.acctState[key]
	lastMachine := st.lastMachine
	backoffZero := st.backoffUntil.IsZero()
	u.mu.Unlock()
	if lastMachine != "node-b" {
		t.Fatalf("st.lastMachine = %q, want node-b", lastMachine)
	}
	if !backoffZero {
		t.Fatal("successful failover must clear backoffUntil")
	}
}

// TestSubUsageAllCandidatesSkipDegradesAndReArmsTTL verifies the all-Skip
// fallback and that clearing an expired backoff restores the RefreshEvery TTL.
func TestSubUsageAllCandidatesSkipDegradesAndReArmsTTL(t *testing.T) {
	base := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	key := "antigravity:skip-all"
	exp := base.Add(2 * time.Hour).Format(time.RFC3339)

	var aCalls, bCalls atomic.Int32
	u := newResolveUnitHub(t)
	skipClient := func(calls *atomic.Int32) *http.Client {
		return scriptedProbeClient(t, calls, func(int) subUsageProbeResult {
			return subUsageProbeResult{Skip: true}
		})
	}
	u.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: skipClient(&aCalls)})
	u.s.herdr.attach(&Machine{ID: "node-b", Name: "node-b", Online: true, client: skipClient(&bCalls)})

	cands := []probeCandidate{
		resolveUnitCandidate("node-a", "node-a", exp, "antigravity"),
		resolveUnitCandidate("node-b", "node-b", exp, "antigravity"),
	}
	cfg := subUsageConfig{RefreshEvery: 5 * time.Minute}

	// Seed a past backoff timestamp plus an old fetch.
	u.mu.Lock()
	u.acctState[key] = &acctCacheEntry{
		fetchedAt:    base.Add(-10 * time.Minute),
		backoffUntil: base.Add(-time.Minute),
		lastErr:      "old transient failure",
	}
	u.mu.Unlock()

	out := u.resolveUniqueAccount(context.Background(), key, cands, cfg, false, base)
	if aCalls.Load() != 1 || bCalls.Load() != 1 {
		t.Fatalf("all-Skip round must probe every candidate: a=%d b=%d, want 1/1", aCalls.Load(), bCalls.Load())
	}
	if out.Status != "error" || !strings.Contains(out.Error, "上游暂未返回额度窗口") {
		t.Fatalf("all-Skip must return the no-window error fallback, got %+v", out)
	}
	if !isHiddenSubAccount(out) {
		t.Fatalf("cold all-Skip antigravity account must be hidden, got %+v", out)
	}
	u.mu.Lock()
	st := u.acctState[key]
	backoffCleared := st.backoffUntil.IsZero()
	fetchedAt := st.fetchedAt
	u.mu.Unlock()
	if !backoffCleared {
		t.Fatal("Skip settlement must clear stale backoffUntil")
	}
	if !fetchedAt.Equal(base) {
		t.Fatalf("fetchedAt = %v, want %v", fetchedAt, base)
	}

	// 30s later, inside RefreshEvery: TTL cache must short-circuit with no probes.
	outCached := u.resolveUniqueAccount(context.Background(), key, cands, cfg, false, base.Add(30*time.Second))
	if aCalls.Load() != 1 || bCalls.Load() != 1 {
		t.Fatalf("within RefreshEvery the Skip fallback must be TTL-cached: a=%d b=%d, want 1/1", aCalls.Load(), bCalls.Load())
	}
	if outCached.Status != "error" || !strings.Contains(outCached.Error, "上游暂未返回额度窗口") {
		t.Fatalf("TTL hit must return the cached Skip fallback, got %+v", outCached)
	}

	// Past the 5m TTL: the round probes again (TTL re-armed by the cleanup).
	outRetry := u.resolveUniqueAccount(context.Background(), key, cands, cfg, false, base.Add(6*time.Minute))
	if aCalls.Load() != 2 || bCalls.Load() != 2 {
		t.Fatalf("after RefreshEvery the candidates must be re-probed: a=%d b=%d, want 2/2", aCalls.Load(), bCalls.Load())
	}
	if outRetry.Status != "error" {
		t.Fatalf("second all-Skip round must still degrade to error, got %+v", outRetry)
	}
}

// TestSubUsageAuthBlockedLiftedReprobesImmediately verifies that renewing a
// token lifts authBlocked and bypasses the TTL for an expired/hidden cache.
func TestSubUsageAuthBlockedLiftedReprobesImmediately(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		hidden   bool
	}{
		{name: "antigravity hidden expired", provider: "antigravity", hidden: true},
		{name: "codex expired status", provider: "codex", hidden: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
			key := tc.provider + ":auth-lift"
			expBlocked := "2026-12-09T03:00:00Z"
			expFresh := "2026-12-09T09:00:00Z"
			cfg := subUsageConfig{RefreshEvery: 5 * time.Minute}

			var calls atomic.Int32
			var authFail atomic.Bool
			authFail.Store(true)
			u := newResolveUnitHub(t)
			u.s.herdr.attach(&Machine{
				ID: "node-a", Name: "node-a", Online: true,
				client: scriptedProbeClient(t, &calls, func(int) subUsageProbeResult {
					if authFail.Load() {
						return subUsageProbeResult{AuthFailed: true}
					}
					return subUsageProbeResult{Account: resolveOKAccount(tc.provider, base, 25)}
				}),
			})

			// Phase A: probe reports AuthFailed -> marker stores the old expiry
			// and the account settles as expired/hidden.
			candsBlocked := []probeCandidate{resolveUnitCandidate("node-a", "node-a", expBlocked, tc.provider)}
			outA := u.resolveUniqueAccount(context.Background(), key, candsBlocked, cfg, false, base)
			if calls.Load() != 1 {
				t.Fatalf("phase A probes = %d, want 1", calls.Load())
			}
			if outA.Status != "expired" {
				t.Fatalf("phase A status = %q, want expired", outA.Status)
			}
			if tc.hidden && !isHiddenSubAccount(outA) {
				t.Fatalf("phase A %s expired account must be hidden", tc.provider)
			}
			u.mu.Lock()
			marker := u.authBlocked[key+"@node-a"]
			u.mu.Unlock()
			if marker != expBlocked {
				t.Fatalf("authBlocked marker = %q, want %q", marker, expBlocked)
			}

			// Phase B: inventory now carries the renewed token expiry, only 1m
			// after the expired settlement (inside RefreshEvery); upstream is healthy.
			authFail.Store(false)
			candsFresh := []probeCandidate{resolveUnitCandidate("node-a", "node-a", expFresh, tc.provider)}
			outB := u.resolveUniqueAccount(context.Background(), key, candsFresh, cfg, false, base.Add(time.Minute))
			if calls.Load() != 2 {
				t.Fatalf("phase B probes = %d, want 2: unblock must bypass RefreshEvery TTL", calls.Load())
			}
			if outB.Status != "ok" || len(outB.Windows) != 1 || outB.Windows[0].UsedPercent != 25 {
				t.Fatalf("phase B expected recovered ok quota, got %+v", outB)
			}
			u.mu.Lock()
			_, stillBlocked := u.authBlocked[key+"@node-a"]
			u.mu.Unlock()
			if stillBlocked {
				t.Fatal("authBlocked marker must be deleted when TokenExpiresAt advances")
			}
		})
	}
}

// TestSubUsageAuthUnblockWithVisibleCacheKeepsTTL locks the narrow scope of the
// immediate-reprobe bypass: when the cached account already shows readable
// quota (visible, not expired/hidden), lifting authBlocked only clears the
// marker; the normal RefreshEvery TTL still throttles the next probe.
func TestSubUsageAuthUnblockWithVisibleCacheKeepsTTL(t *testing.T) {
	base := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	key := "claude:visible-lift"
	expBlocked := "2026-12-09T04:00:00Z"
	expFresh := "2026-12-09T10:00:00Z"

	var calls atomic.Int32
	u := newResolveUnitHub(t)
	good := resolveOKAccount("claude", base, 20)
	u.s.herdr.attach(&Machine{
		ID: "node-a", Name: "node-a", Online: true,
		client: scriptedProbeClient(t, &calls, func(int) subUsageProbeResult {
			return subUsageProbeResult{Account: good}
		}),
	})

	u.mu.Lock()
	u.authBlocked[key+"@node-a"] = expBlocked
	u.acctState[key] = &acctCacheEntry{
		acct:       *good,
		lastGood:   good,
		lastGoodAt: base,
		fetchedAt:  base,
	}
	u.mu.Unlock()

	cands := []probeCandidate{resolveUnitCandidate("node-a", "node-a", expFresh, "claude")}
	out := u.resolveUniqueAccount(context.Background(), key, cands, subUsageConfig{RefreshEvery: 5 * time.Minute}, false, base.Add(time.Minute))
	if calls.Load() != 0 {
		t.Fatalf("visible cached quota must keep RefreshEvery TTL, probes = %d, want 0", calls.Load())
	}
	if len(out.Windows) != 1 || out.Windows[0].UsedPercent != 20 {
		t.Fatalf("expected TTL-cached 20%% window, got %+v", out.Windows)
	}
	u.mu.Lock()
	_, blocked := u.authBlocked[key+"@node-a"]
	u.mu.Unlock()
	if blocked {
		t.Fatal("the unblock loop must still clear the stale authBlocked marker")
	}
}
