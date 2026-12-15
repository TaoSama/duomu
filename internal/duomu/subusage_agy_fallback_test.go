package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSubUsageAgyLoadCodeAssist429Fallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 20, 0, 0, time.UTC)
	home := t.TempDir()
	writeTestAgyOAuthToken(t, home, now)

	var srv1Hits, srv2Hits atomic.Int32
	var srv1Mode, srv2Mode atomic.Int32
	// srv1Mode: 0 = 429(120s), 1 = 429(600s), 2 = 401
	// srv2Mode: 0 = 200 ok, 1 = 500, 2 = 429(600s), 3 = 429(120s), 4 = 401, 5 = 403

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			http.NotFound(w, r)
			return
		}
		srv1Hits.Add(1)
		switch srv1Mode.Load() {
		case 1:
			w.Header().Set("Retry-After", "600")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		case 2:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		default:
			w.Header().Set("Retry-After", "120")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		}
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist", "/v1internal:retrieveUserQuotaSummary", "/v1internal:fetchAvailableModels":
		default:
			http.NotFound(w, r)
			return
		}
		srv2Hits.Add(1)
		switch srv2Mode.Load() {
		case 1:
			http.Error(w, "upstream error", http.StatusInternalServerError)
			return
		case 2:
			w.Header().Set("Retry-After", "600")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		case 3:
			w.Header().Set("Retry-After", "120")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		case 4:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		case 5:
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-5h","window":"5h","remainingFraction":1},{"bucketId":"3p-weekly","window":"weekly","remainingFraction":1}]}]}`))
		case "/v1internal:fetchAvailableModels":
			fmt.Fprintf(w, `{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.85,"resetTime":%q}}}}`, now.Add(2*time.Hour).Format(time.RFC3339))
		}
	}))
	defer srv2.Close()

	c := newSubUsageCollector(home, nil)
	c.client = srv1.Client()
	c.now = func() time.Time { return now }
	c.agyURLs = []string{srv1.URL, srv2.URL}

	// Case A: Primary 429(120s), fallback 200 -> succeeds with 3 windows and RateLimit=false.
	srv1Mode.Store(0)
	srv2Mode.Store(0)
	resA := c.probeOne(context.Background(), "antigravity", "", "")
	if resA.RateLimit || resA.AuthFailed || resA.Account == nil || resA.Account.Status != "ok" || len(resA.Account.Windows) != 3 {
		t.Fatalf("Case A: expected fallback success with 3 windows, got %+v (acct=%+v)", resA, resA.Account)
	}
	if srv1Hits.Load() != 1 || srv2Hits.Load() < 3 {
		t.Fatalf("Case A: expected srv1=1 srv2>=3, got %d, %d", srv1Hits.Load(), srv2Hits.Load())
	}

	// Case B: Primary 429(120s), fallback 500 -> preserves RateLimit=true and RetryAfter=120.
	srv2Mode.Store(1)
	resB := c.probeOne(context.Background(), "antigravity", "", "")
	if !resB.RateLimit || resB.AuthFailed || resB.RetryAfter != 120 {
		t.Fatalf("Case B: expected RateLimit=true RetryAfter=120, got %+v", resB)
	}

	// Case C: Primary 429(120s), fallback 429(600s) -> returns max RetryAfter=600.
	srv2Mode.Store(2)
	resC := c.probeOne(context.Background(), "antigravity", "", "")
	if !resC.RateLimit || resC.AuthFailed || resC.RetryAfter != 600 {
		t.Fatalf("Case C: expected RateLimit=true RetryAfter=600, got %+v", resC)
	}

	// Case D: Primary 429(600s), fallback 429(120s) -> still returns max RetryAfter=600.
	srv1Mode.Store(1)
	srv2Mode.Store(3)
	resD := c.probeOne(context.Background(), "antigravity", "", "")
	if !resD.RateLimit || resD.AuthFailed || resD.RetryAfter != 600 {
		t.Fatalf("Case D: expected max RetryAfter=600 when primary is larger, got %+v", resD)
	}

	// Case E: Primary 429(120s), fallback 401 -> preserves RateLimit=true/120s without AuthFailed.
	srv1Mode.Store(0)
	srv2Mode.Store(4)
	resE := c.probeOne(context.Background(), "antigravity", "", "")
	if !resE.RateLimit || resE.AuthFailed || resE.RetryAfter != 120 || resE.Account == nil || resE.Account.Status != "error" {
		t.Fatalf("Case E: fallback 401 after 429 must preserve RateLimit/120s without AuthFailed, got %+v (acct=%+v)", resE, resE.Account)
	}

	// Case F: Primary 429(120s), fallback 403 -> preserves RateLimit=true/120s without AuthFailed.
	srv2Mode.Store(5)
	resF := c.probeOne(context.Background(), "antigravity", "", "")
	if !resF.RateLimit || resF.AuthFailed || resF.RetryAfter != 120 || resF.Account == nil || resF.Account.Status != "error" {
		t.Fatalf("Case F: fallback 403 after 429 must preserve RateLimit/120s without AuthFailed, got %+v (acct=%+v)", resF, resF.Account)
	}

	// Case G: Primary 401 without prior 429 -> retains immediate AuthFailed=true and does not hit fallback.
	srv2Before := srv2Hits.Load()
	srv1Mode.Store(2)
	resG := c.probeOne(context.Background(), "antigravity", "", "")
	if !resG.AuthFailed || resG.RateLimit || resG.Account == nil || resG.Account.Status != "expired" {
		t.Fatalf("Case G: direct 401 without prior 429 must return AuthFailed/expired, got %+v (acct=%+v)", resG, resG.Account)
	}
	if srv2Hits.Load() != srv2Before {
		t.Fatalf("Case G: direct 401 must not call fallback URL, srv2Hits=%d -> %d", srv2Before, srv2Hits.Load())
	}
}

func TestSubUsageAgy429FallbackQuotaFailurePreservesRateLimit(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 0, 22, 0, 0, time.UTC)

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Retry-After", "120")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer primarySrv.Close()

	var quotaMode atomic.Int32
	// 0=both 401, 1=both 403, 2=both 500, 3=both 429(30s), 4=429(600s)+500, 5=both 200 empty, 6=both hang
	hangDone := make(chan struct{})
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
			return
		case "/v1internal:retrieveUserQuotaSummary", "/v1internal:fetchAvailableModels":
		default:
			http.NotFound(w, r)
			return
		}
		switch quotaMode.Load() {
		case 0:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case 1:
			http.Error(w, "forbidden", http.StatusForbidden)
		case 2:
			http.Error(w, "upstream 500", http.StatusInternalServerError)
		case 3:
			w.Header().Set("Retry-After", "30")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		case 4:
			if r.URL.Path == "/v1internal:retrieveUserQuotaSummary" {
				w.Header().Set("Retry-After", "600")
				http.Error(w, "rate limited", http.StatusTooManyRequests)
			} else {
				http.Error(w, "upstream 500", http.StatusInternalServerError)
			}
		case 5:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case 6:
			select {
			case <-r.Context().Done():
			case <-hangDone:
			}
		}
	}))
	defer fallbackSrv.Close()
	defer close(hangDone)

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

	cases := []struct {
		name       string
		mode       int32
		wantRetry  int
		rpcTimeout time.Duration
	}{
		{name: "quota_401", mode: 0, wantRetry: 120, rpcTimeout: 2 * time.Second},
		{name: "quota_403", mode: 1, wantRetry: 120, rpcTimeout: 2 * time.Second},
		{name: "quota_500", mode: 2, wantRetry: 120, rpcTimeout: 2 * time.Second},
		{name: "quota_429_shorter_30s", mode: 3, wantRetry: 120, rpcTimeout: 2 * time.Second},
		{name: "quota_429_longer_600s", mode: 4, wantRetry: 600, rpcTimeout: 2 * time.Second},
		{name: "quota_200_empty", mode: 5, wantRetry: 120, rpcTimeout: 2 * time.Second},
		{name: "quota_hang_bounded", mode: 6, wantRetry: 120, rpcTimeout: 700 * time.Millisecond},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			quotaMode.Store(tc.mode)
			for round := range 3 {
				pctx, pcancel := context.WithTimeout(context.Background(), tc.rpcTimeout)
				res, err := u.probeMachine(pctx, cand, "")
				pcancel()
				if err != nil {
					t.Fatalf("round %d: unexpected RPC error: %v", round+1, err)
				}
				if !res.RateLimit || res.AuthFailed || res.Skip || res.RetryAfter != tc.wantRetry {
					t.Fatalf("round %d: want RateLimit=true AuthFailed=false Skip=false RetryAfter=%d, got %+v",
						round+1, tc.wantRetry, res)
				}
				if res.Account == nil || res.Account.Status != "error" {
					t.Fatalf("round %d: want status=error, got %+v", round+1, res.Account)
				}
			}
		})
	}
}

func TestSubUsageAgyDualEndpointPartialFailureNotSkip(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	home := t.TempDir()
	writeTestAgyOAuthToken(t, home, now)

	var mode atomic.Int32
	// 0: summary 200 {} + models 500
	// 1: summary 500 + models 200 {}
	// 2: summary 200 {} + models timeout
	// 3: summary 200 {} + models 200 invalid JSON
	// 4: summary 200 {} + models 200 {} -> Skip:true
	hangDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			if mode.Load() == 1 {
				http.Error(w, "summary 500", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case "/v1internal:fetchAvailableModels":
			switch mode.Load() {
			case 0:
				http.Error(w, "models 500", http.StatusInternalServerError)
			case 2:
				select {
				case <-r.Context().Done():
				case <-hangDone:
				}
			case 3:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{not-json`))
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(hangDone)

	c := newSubUsageCollector(home, nil)
	c.client = srv.Client()
	c.now = func() time.Time { return now }
	c.agyURLs = []string{srv.URL}

	cases := []struct {
		name      string
		mode      int32
		timeout   time.Duration
		wantSkip  bool
		wantError string
	}{
		{name: "summary_200_empty_models_500", mode: 0, wantSkip: false, wantError: "HTTP 500"},
		{name: "summary_500_models_200_empty", mode: 1, wantSkip: false, wantError: "HTTP 500"},
		{name: "summary_200_empty_models_timeout", mode: 2, timeout: 200 * time.Millisecond, wantSkip: false, wantError: "拉取模型额度超时"},
		{name: "summary_200_empty_models_invalid_json", mode: 3, wantSkip: false, wantError: "无法解析"},
		{name: "both_200_empty_skips", mode: 4, wantSkip: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode.Store(tc.mode)
			ctx := context.Background()
			var cancel context.CancelFunc
			if tc.timeout > 0 {
				ctx, cancel = context.WithTimeout(ctx, tc.timeout)
				defer cancel()
			}
			res := c.probeOne(ctx, "antigravity", "", "")
			if res.Skip != tc.wantSkip {
				t.Fatalf("Skip = %v, want %v (res=%+v, acct=%+v)", res.Skip, tc.wantSkip, res, res.Account)
			}
			if tc.wantSkip {
				if res.Account != nil {
					t.Fatalf("expected nil Account on Skip, got %+v", res.Account)
				}
				return
			}
			if res.Account == nil || res.Account.Status != "error" || !strings.Contains(res.Account.Error, tc.wantError) {
				t.Fatalf("expected status=error containing %q, got %+v", tc.wantError, res.Account)
			}
		})
	}
}

func TestSubUsageAgyDualEndpointPartialFailureKeepsCacheAndFailover(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 12, 40, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		curNow = curNow.Add(d)
		nowMu.Unlock()
	}

	var nodeAMode atomic.Int32 // 0=ok, 1=summary 200 {} + models 500
	nodeAUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			if nodeAMode.Load() == 1 {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini models","buckets":[{"bucketId":"g-5h","window":"5h","remainingFraction":0.8},{"bucketId":"g-7d","window":"weekly","remainingFraction":0.9}]}]}`))
		case "/v1internal:fetchAvailableModels":
			if nodeAMode.Load() == 1 {
				http.Error(w, "upstream 500", http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.8,"resetTime":%q}}}}`, getNow().Add(3*time.Hour).Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	defer nodeAUpstream.Close()

	nodeAHTTP := newTestAgyNodeHTTP(t, curNow, nodeAUpstream.Client(), []string{nodeAUpstream.URL})
	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(nodeAHTTP.URL, nil)})
	u := h.s.usageHub()
	u.now = getNow
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil
	cfg := parseSubUsageConfig(nil)

	findNode := func(snap subUsageSnapshot, id string) *subUsageMachineNode {
		for i := range snap.Machines {
			if snap.Machines[i].ID == id {
				return &snap.Machines[i]
			}
		}
		return nil
	}

	// 1. Warm cache on node-a.
	snap1 := u.runTwoPhase(context.Background(), cfg, true)
	n1 := findNode(snap1, "node-a")
	if n1 == nil || len(n1.Report.Accounts) != 1 || n1.Report.Accounts[0].Stale {
		t.Fatalf("warm collect failed: %+v", snap1.Machines)
	}

	// 2. Single-machine partial failure (summary 200 {} + models 500) must retain
	// lastGood cache and enter error backoff (not Skip).
	advanceNow(6 * time.Minute)
	nodeAMode.Store(1)
	snap2 := u.runTwoPhase(context.Background(), cfg, false)
	n2 := findNode(snap2, "node-a")
	if n2 == nil || len(n2.Report.Accounts) != 1 {
		t.Fatalf("partial failure must keep cached account visible, got %+v", snap2.Machines)
	}
	acct2 := n2.Report.Accounts[0]
	if !acct2.Stale || len(acct2.Windows) < 2 || !strings.Contains(acct2.Error, "HTTP 500") {
		t.Fatalf("partial failure must retain cached windows with HTTP 500 reason, got %+v", acct2)
	}
	key := accountGroupKey("antigravity", hashAccountKey("antigravity", "u@example.com"), "node-a", true)
	u.mu.Lock()
	st := u.acctState[key]
	hasGood := st != nil && st.lastGood != nil
	hasBackoff := st != nil && !st.backoffUntil.IsZero()
	u.mu.Unlock()
	if !hasGood || !hasBackoff {
		t.Fatalf("partial failure must keep lastGood and set transient backoff, hasGood=%v hasBackoff=%v", hasGood, hasBackoff)
	}

	// 3. Multi-machine failover: with healthy node-b hosting the same account,
	// node-a's summary 200 {} + models 500 must fail over to node-b instead of Skip.
	var nodeBProbes atomic.Int32
	nodeBUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			nodeBProbes.Add(1)
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini models","buckets":[{"bucketId":"g-5h","window":"5h","remainingFraction":0.65}]}]}`))
		case "/v1internal:fetchAvailableModels":
			fmt.Fprintf(w, `{"models":{"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.65,"resetTime":%q}}}}`, getNow().Add(2*time.Hour).Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	defer nodeBUpstream.Close()

	nodeBHTTP := newTestAgyNodeHTTP(t, curNow, nodeBUpstream.Client(), []string{nodeBUpstream.URL})
	h.s.herdr.attach(&Machine{ID: "node-b", Name: "node-b", Online: true, client: rewriteHTTPClient(nodeBHTTP.URL, nil)})
	advanceNow(2 * time.Minute) // past 1m transient backoff while node-a is still sticky
	snap3 := u.runTwoPhase(context.Background(), cfg, false)
	if nodeBProbes.Load() == 0 {
		t.Fatalf("expected hub to fail over from node-a partial failure to node-b")
	}
	n3 := findNode(snap3, "node-a")
	if n3 == nil || len(n3.Report.Accounts) != 1 {
		t.Fatalf("unexpected failover snapshot: %+v", snap3.Machines)
	}
	acct3 := n3.Report.Accounts[0]
	if acct3.Stale || acct3.Status != "ok" {
		t.Fatalf("failover to node-b must return fresh live quota, got %+v", acct3)
	}
}
