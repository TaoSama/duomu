package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSubUsageHubRemoteAgy429SlowFallbackPreservesRateLimit(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 0, 25, 0, 0, time.UTC)

	var primaryHits, fallbackHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			http.NotFound(w, r)
			return
		}
		primaryHits.Add(1)
		w.Header().Set("Retry-After", "120")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer primarySrv.Close()

	fallbackDone := make(chan struct{})
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			http.NotFound(w, r)
			return
		}
		fallbackHits.Add(1)
		select {
		case <-r.Context().Done():
		case <-fallbackDone:
		}
	}))
	defer fallbackSrv.Close()
	defer close(fallbackDone)

	nodeAHTTP := newTestAgyNodeHTTP(t, curNow, primarySrv.Client(), []string{primarySrv.URL, fallbackSrv.URL})

	var nodeBProbes atomic.Int32
	nodeBHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{
						Provider:       "antigravity",
						AccountHash:    hashAccountKey("antigravity", "u@example.com"),
						Email:          "u@example.com",
						FromKeychain:   true,
						TokenValid:     true,
						TokenExpiresAt: curNow.Add(2 * time.Hour).Format(time.RFC3339),
					},
				},
			})
		case "/api/sub-usage/probe":
			nodeBProbes.Add(1)
			http.Error(w, "should not fail over on 429", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer nodeBHTTP.Close()

	delayProbe := func(req *http.Request) error {
		select {
		case <-req.Context().Done():
			return req.Context().Err()
		case <-time.After(50 * time.Millisecond):
			return nil
		}
	}

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(nodeAHTTP.URL, delayProbe)})
	h.s.herdr.attach(&Machine{ID: "node-b", Name: "node-b", Online: true, client: rewriteHTTPClient(nodeBHTTP.URL, nil)})
	u := h.s.usageHub()
	u.now = func() time.Time { return curNow }
	h.s.localSubUsageCollector().home = t.TempDir()
	cfg := parseSubUsageConfig(nil)

	// 1. Direct probeMachine with 700ms budget + 50ms transit + hanging fallback
	//    must return RateLimit=true RetryAfter=120 without hub-side timeout.
	cand := probeCandidate{
		machineID:   "node-a",
		machineName: "node-a",
		item: subUsageInventoryItem{
			Provider:    "antigravity",
			AccountHash: hashAccountKey("antigravity", "u@example.com"),
		},
	}
	for i := range 3 {
		pctx, pcancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		res, err := u.probeMachine(pctx, cand, "")
		pcancel()
		if err != nil {
			t.Fatalf("round %d: probeMachine timed out or failed instead of preserving 429: %v", i+1, err)
		}
		if !res.RateLimit || res.RetryAfter != 120 {
			t.Fatalf("round %d: expected RateLimit=true RetryAfter=120, got %+v", i+1, res)
		}
	}
	if primaryHits.Load() != 3 || fallbackHits.Load() != 3 {
		t.Fatalf("expected 3 primary + 3 bounded fallback attempts, got primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
	}

	// 2. Through full runTwoPhase with 700ms budget, hub must record account-wide
	//    429 backoff (not network failure) and MUST NOT fail over to node-b.
	u.resetCache()
	rctx, rcancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	_ = u.runTwoPhase(rctx, cfg, true)
	rcancel()
	if nodeBProbes.Load() != 0 {
		t.Fatalf("429 on node-a must not fail over to node-b, got nodeBProbes=%d", nodeBProbes.Load())
	}
	key := accountGroupKey("antigravity", hashAccountKey("antigravity", "u@example.com"), "node-a", true)
	u.mu.Lock()
	st := u.acctState[key]
	rateCount := 0
	var backoffUntil time.Time
	if st != nil {
		rateCount = st.rateLimitCount
		backoffUntil = st.backoffUntil
	}
	u.mu.Unlock()
	if rateCount != 1 || !backoffUntil.After(curNow.Add(4*time.Minute)) {
		t.Fatalf("expected account-wide 429 backoff recorded, got rateLimitCount=%d backoffUntil=%v", rateCount, backoffUntil)
	}

	// 3. When remaining budget <= agyRateLimitFallbackMargin, skip fallback completely and return 429 immediately.
	fbBefore := fallbackHits.Load()
	tightCtx, tightCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	resTight, errTight := u.probeMachine(tightCtx, cand, "")
	tightCancel()
	if errTight != nil || !resTight.RateLimit || resTight.RetryAfter != 120 {
		t.Fatalf("tight budget: expected immediate RateLimit=true RetryAfter=120, got res=%+v err=%v", resTight, errTight)
	}
	if fallbackHits.Load() != fbBefore {
		t.Fatalf("tight budget should skip fallback call, fallbackHits=%d -> %d", fbBefore, fallbackHits.Load())
	}
}

func TestSubUsageAgy429FallbackBodyTimeoutPreservesRetryAfter(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 0, 28, 0, 0, time.UTC)

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Retry-After", "120")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer primarySrv.Close()

	var stallStage atomic.Int32
	// 0 = fallback loadCodeAssist flushes 429/600s headers then stalls body
	// 1 = fallback loadCodeAssist 200 OK, quota summary flushes 429/600s headers then stalls body
	stallDone := make(chan struct{})
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeStalled429 := func() {
			w.Header().Set("Retry-After", "600")
			w.Header().Set("Content-Length", "1024")
			w.WriteHeader(http.StatusTooManyRequests)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-stallDone:
			}
		}
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			if stallStage.Load() == 0 {
				writeStalled429()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			writeStalled429()
		case "/v1internal:fetchAvailableModels":
			http.Error(w, "upstream 500", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fallbackSrv.Close()
	defer close(stallDone)

	nodeHTTP := newTestAgyNodeHTTP(t, curNow, primarySrv.Client(), []string{primarySrv.URL, fallbackSrv.URL})
	delayProbe := func(req *http.Request) error {
		select {
		case <-req.Context().Done():
			return req.Context().Err()
		case <-time.After(50 * time.Millisecond):
			return nil
		}
	}
	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(nodeHTTP.URL, delayProbe)})
	u := h.s.usageHub()
	u.now = func() time.Time { return curNow }
	h.s.localSubUsageCollector().home = t.TempDir()

	cand := probeCandidate{
		machineID:   "node-a",
		machineName: "node-a",
		item: subUsageInventoryItem{
			Provider:    "antigravity",
			AccountHash: hashAccountKey("antigravity", "u@example.com"),
		},
	}

	for _, tc := range []struct {
		name  string
		stage int32
	}{
		{name: "loadCodeAssist_429_600s_stalled_body", stage: 0},
		{name: "quotaSummary_429_600s_stalled_body", stage: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stallStage.Store(tc.stage)
			for round := range 3 {
				pctx, pcancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
				res, err := u.probeMachine(pctx, cand, "")
				pcancel()
				if err != nil {
					t.Fatalf("round %d: probeMachine failed/timed out instead of preserving 429/600s: %v", round+1, err)
				}
				if !res.RateLimit || res.AuthFailed || res.RetryAfter != 600 {
					t.Fatalf("round %d: expected RateLimit=true AuthFailed=false RetryAfter=600, got %+v", round+1, res)
				}
			}
		})
	}
}
