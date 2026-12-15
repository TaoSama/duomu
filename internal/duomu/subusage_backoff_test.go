package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupUsageTestHost(t *testing.T) *extHost {
	t.Helper()
	_, h, _ := newExtTestHub(t)
	cat, err := extCatalog()
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	for _, m := range cat {
		if m.ID == featureUsage {
			h.cat[m.ID] = m
		}
	}
	h.mu.Unlock()
	if _, err := h.configure(featureUsage, func(x *ExtSetting) { x.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	return h
}

func rewriteHTTPClient(target string, onProbe func(req *http.Request) error) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if onProbe != nil && req.URL.Path == "/api/sub-usage/probe" {
				if err := onProbe(req); err != nil {
					return nil, err
				}
			}
			u := *req.URL
			u.Scheme = "http"
			u.Host = strings.TrimPrefix(target, "http://")
			r2 := req.Clone(req.Context())
			r2.URL = &u
			return http.DefaultTransport.RoundTrip(r2)
		}),
	}
}

func writeTestAgyOAuthToken(t *testing.T, home string, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	agyAuth := fmt.Sprintf(`{"token":{"access_token":"ya29.test-agy","expiry":%q},"id_token_email":"u@example.com"}`, now.Add(2*time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), []byte(agyAuth), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newTestAgyNodeHTTP(t *testing.T, now time.Time, client *http.Client, agyURLs []string) *httptest.Server {
	t.Helper()
	nodeHome := t.TempDir()
	writeTestAgyOAuthToken(t, nodeHome, now)
	nodeSrv := &Server{home: nodeHome}
	col := nodeSrv.localSubUsageCollector()
	col.client = client
	col.now = func() time.Time { return now }
	col.agyURLs = agyURLs
	col.readClaudeKeychainFn = nil
	col.readKeychainMetaFn = nil
	col.claudeEnvFn = nil

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sub-usage/inventory", nodeSrv.getSubUsageInventory)
	mux.HandleFunc("GET /api/sub-usage/probe", nodeSrv.getSubUsageProbe)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestSubUsageHubHiddenAgyManualRefreshRecoversFromBackoff(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 0, 15, 0, 0, time.UTC)

	var agyProbes atomic.Int32
	var hit429 atomic.Bool
	hit429.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{
						Provider:       "antigravity",
						AccountHash:    "agy-h1",
						Email:          "u@example.com",
						TokenValid:     true,
						TokenExpiresAt: curNow.Add(2 * time.Hour).Format(time.RFC3339),
					},
				},
			})
		case "/api/sub-usage/probe":
			agyProbes.Add(1)
			if hit429.Load() {
				writeJSON(w, 200, subUsageProbeResult{
					RateLimit:  true,
					RetryAfter: 1200,
					Account:    &subUsageAccount{Provider: "antigravity", AccountHash: "agy-h1", Status: "error", Error: "用量接口请求频率受限，稍后自动重试"},
				})
				return
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider:    "antigravity",
					AccountHash: "agy-h1",
					Email:       "u@example.com",
					PlanDisplay: "G1 Ultra",
					Status:      "ok",
					Windows: []subUsageWindow{
						{Kind: "gemini_five_hour", Label: "5H", Scope: "model", ScopedModel: "gemini", UsedPercent: 12, ResetsAt: curNow.Add(2 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						{Kind: "partner_five_hour", Label: "Partner 5H", Scope: "model", ScopedModel: "partner", UsedPercent: 0, ResetsAt: curNow.Add(5 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						{Kind: "partner_weekly", Label: "Partner 7D", Scope: "model", ScopedModel: "partner", UsedPercent: 0, CheckedAt: curNow.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = func() time.Time { return curNow }
	h.s.localSubUsageCollector().home = t.TempDir()

	// 1. Cold start hits 429 (no lastGood) -> Gemini is hidden and enters 20m backoff.
	slots := h.headerStatuses(context.Background(), "gemini-3-flash", false)
	if agyProbes.Load() != 1 {
		t.Fatalf("initial probe count = %d, want 1", agyProbes.Load())
	}
	if strings.Contains(slots[0].Status.Compact, "Gemini") {
		t.Fatalf("cold-start 429 without lastGood should hide Gemini, got compact=%q", slots[0].Status.Compact)
	}

	// 2. Manual refresh within subUsageManualCool (30s) still respects cooldown.
	hit429.Store(false)
	curNow = curNow.Add(10 * time.Second)
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)
	if agyProbes.Load() != 1 {
		t.Fatalf("fresh=true within 30s manual cooldown must not probe, got %d", agyProbes.Load())
	}

	// 3. Background poll (fresh=false) during 20m backoff still respects backoffUntil.
	curNow = curNow.Add(2 * time.Minute)
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", false)
	if agyProbes.Load() != 1 {
		t.Fatalf("fresh=false during backoff must not probe, got %d", agyProbes.Load())
	}

	// 4. Explicit manual refresh (fresh=true) past 30s cooldown while account is hidden
	//    breaks out of backoffUntil and recovers Gemini immediately.
	slotsRecovered := h.headerStatuses(context.Background(), "gemini-3-flash", true)
	if agyProbes.Load() != 2 {
		t.Fatalf("fresh=true past manual cooldown for hidden account must probe, got %d", agyProbes.Load())
	}
	if len(slotsRecovered[0].Status.Sections) == 0 || len(slotsRecovered[0].Status.Sections[0].Rows) != 1 ||
		slotsRecovered[0].Status.Sections[0].Rows[0].Label != "Gemini" ||
		len(slotsRecovered[0].Status.Sections[0].Rows[0].Meters) != 3 {
		t.Fatalf("expected recovered Gemini 3-row card, got %+v", slotsRecovered[0].Status.Sections)
	}

	// 5. Once lastGood exists, a later 429 retains the visible cached card and
	//    fresh=true during backoff still honors backoffUntil without extra probes.
	curNow = curNow.Add(6 * time.Minute)
	hit429.Store(true)
	slotsCached := h.headerStatuses(context.Background(), "gemini-3-flash", false)
	if agyProbes.Load() != 3 {
		t.Fatalf("post-TTL 429 probe count = %d, want 3", agyProbes.Load())
	}
	if !strings.Contains(slotsCached[0].Status.Compact, "88%") {
		t.Fatalf("429 with fresh lastGood should keep visible 88%% reading, got %q", slotsCached[0].Status.Compact)
	}
	curNow = curNow.Add(2 * time.Minute)
	hit429.Store(false)
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)
	if agyProbes.Load() != 3 {
		t.Fatalf("fresh=true with visible cached card during backoff must not probe, got %d", agyProbes.Load())
	}
}

func TestSubUsageHubHiddenAgyConcurrentFreshAndSustained429Cooldown(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 0, 20, 0, 0, time.UTC)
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

	var agyProbes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: now.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{
						Provider:       "antigravity",
						AccountHash:    "agy-h2",
						Email:          "u@example.com",
						TokenValid:     true,
						TokenExpiresAt: now.Add(2 * time.Hour).Format(time.RFC3339),
					},
				},
			})
		case "/api/sub-usage/probe":
			agyProbes.Add(1)
			time.Sleep(15 * time.Millisecond)
			writeJSON(w, 200, subUsageProbeResult{
				RateLimit:  true,
				RetryAfter: 1200,
				Account:    &subUsageAccount{Provider: "antigravity", AccountHash: "agy-h2", Status: "error", Error: "用量接口请求频率受限，稍后自动重试"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = getNow
	h.s.localSubUsageCollector().home = t.TempDir()

	// 1. Initial cold-start 429 hides account and starts 20m backoff.
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", false)
	if got := agyProbes.Load(); got != 1 {
		t.Fatalf("initial probes = %d, want 1", got)
	}

	// 2. At +30s, 16 concurrent fresh=true requests coalesce to exactly 1 probe under sustained 429.
	advanceNow(subUsageManualCool)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)
		}()
	}
	wg.Wait()
	if got := agyProbes.Load(); got != 2 {
		t.Fatalf("16 concurrent fresh=true at +30s should coalesce to 1 probe (total 2), got %d", got)
	}

	// 3. At +29s (< 30s manual cooldown), concurrent fresh=true requests fire 0 probes.
	advanceNow(subUsageManualCool - time.Second)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)
		}()
	}
	wg.Wait()
	if got := agyProbes.Load(); got != 2 {
		t.Fatalf("fresh=true at +29s must stay cooled down (total 2), got %d", got)
	}

	// 4. At +30s (1s later), manual refresh fires exactly 1 more probe.
	advanceNow(time.Second)
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)
	if got := agyProbes.Load(); got != 3 {
		t.Fatalf("fresh=true at exact +30s boundary should probe once (total 3), got %d", got)
	}
}
