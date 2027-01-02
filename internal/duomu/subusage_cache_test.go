package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachUsageHostWithDB(t *testing.T, dir string) (*extHost, func()) {
	t.Helper()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := loadState(db)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	srv := &Server{
		home:  dir,
		herdr: newHerdr("", "test", dir),
	}
	sp := &Super{s: srv, db: db, dir: dir, bin: "collie", st: st, subs: map[chan struct{}]bool{}}
	srv.setSuper(sp)
	h := newExtHost(srv, sp, dir)
	cat, err := extCatalog()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	h.mu.Lock()
	for _, m := range cat {
		if m.ID == featureUsage {
			h.cat[m.ID] = m
		}
	}
	h.mu.Unlock()
	srv.setExt(h)
	if _, err := h.configure(featureUsage, func(x *ExtSetting) { x.Enabled = true }); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return h, func() { db.Close() }
}

func findQuotaRow(hs *extproto.HeaderStatus, label string) *extproto.HeaderStatusRow {
	if hs == nil {
		return nil
	}
	for i := range hs.Sections {
		if hs.Sections[i].Title != "订阅额度" {
			continue
		}
		for j := range hs.Sections[i].Rows {
			if hs.Sections[i].Rows[j].Label == label {
				return &hs.Sections[i].Rows[j]
			}
		}
	}
	return nil
}

func hasBadge(row *extproto.HeaderStatusRow, text string) bool {
	if row == nil {
		return false
	}
	for _, b := range row.Badges {
		if b.Text == text {
			return true
		}
	}
	return false
}

func TestSubUsageHubRestartHydratesPersistedCacheAndOverwritesOnRecovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)

	curNow := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	var mode atomic.Int32 // 0 = initial ok, 1 = 429, 2 = recovered ok with new pcts
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-h1", Email: "c@example.com", PlanDisplay: "Max 5x ($100)", TokenValid: true, TokenExpiresAt: curNow.Add(4 * time.Hour).Format(time.RFC3339)},
					{Provider: "antigravity", AccountHash: "g-h1", Email: "g@example.com", TokenValid: true, TokenExpiresAt: curNow.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			prov := r.URL.Query().Get("provider")
			switch mode.Load() {
			case 1:
				writeJSON(w, 200, subUsageProbeResult{
					RateLimit:  true,
					RetryAfter: 900,
					Account:    &subUsageAccount{Provider: prov, Status: "error", Error: "用量接口请求频率受限，稍后自动重试"},
				})
				return
			case 2:
				if prov == "claude" {
					writeJSON(w, 200, subUsageProbeResult{
						Account: &subUsageAccount{
							Provider: "claude", AccountHash: "c-h1", Email: "c@example.com", PlanDisplay: "Max 5x ($100)", Status: "ok",
							Windows: []subUsageWindow{
								{Kind: "five_hour", Label: "5H", UsedPercent: 30, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
								{Kind: "seven_day", Label: "7D", UsedPercent: 35, ResetsAt: curNow.Add(96 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							},
						},
					})
					return
				}
				writeJSON(w, 200, subUsageProbeResult{
					Account: &subUsageAccount{
						Provider: "antigravity", AccountHash: "g-h1", Email: "g@example.com", PlanDisplay: "G1 Ultra", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "gemini_five_hour", Label: "5H", Scope: "model", ScopedModel: "gemini", UsedPercent: 25, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "gemini_weekly", Label: "7D", Scope: "model", ScopedModel: "gemini", UsedPercent: 15, ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						},
					},
				})
				return
			default:
				if prov == "claude" {
					writeJSON(w, 200, subUsageProbeResult{
						Account: &subUsageAccount{
							Provider: "claude", AccountHash: "c-h1", Email: "c@example.com", PlanDisplay: "Max 5x ($100)", Status: "ok",
							Windows: []subUsageWindow{
								{Kind: "five_hour", Label: "5H", UsedPercent: 12, ResetsAt: curNow.Add(4 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
								{Kind: "seven_day", Label: "7D", UsedPercent: 18, ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							},
						},
					})
					return
				}
				writeJSON(w, 200, subUsageProbeResult{
					Account: &subUsageAccount{
						Provider: "antigravity", AccountHash: "g-h1", Email: "g@example.com", PlanDisplay: "G1 Ultra", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "gemini_five_hour", Label: "5H", Scope: "model", ScopedModel: "gemini", UsedPercent: 18, ResetsAt: curNow.Add(4 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "gemini_weekly", Label: "7D", Scope: "model", ScopedModel: "gemini", UsedPercent: 10, ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						},
					},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Hub #1: warm probe persists lastGood snapshot into herd.db.
	h1, close1 := attachUsageHostWithDB(t, dir)
	h1.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h1.s.usageHub().now = func() time.Time { return curNow }
	slots1 := h1.headerStatuses(context.Background(), "gemini-3-flash", true)
	if len(slots1) != 1 || !strings.Contains(slots1[0].Status.Compact, "5H 82%") || !strings.Contains(slots1[0].Status.Compact, "7D 90%") {
		t.Fatalf("hub #1 initial compact = %q, want 5H 82%% and 7D 90%%", slots1[0].Status.Compact)
	}
	if raw := h1.store.kv(usageCacheKVKey); raw == "" || !strings.Contains(raw, `"c-h1"`) || !strings.Contains(raw, `"g-h1"`) {
		t.Fatalf("expected persisted cache in herd.db, got %q", raw)
	}
	close1()

	// Hub #2 (simulated restart, fresh memory): 45m later (> old 30m limit) with upstream 429.
	curNow = curNow.Add(45 * time.Minute)
	mode.Store(1)
	h2, close2 := attachUsageHostWithDB(t, dir)
	defer close2()
	h2.s.usageHub().now = func() time.Time { return curNow }

	// Step A: node-a hasn't reconnected yet (0 remote nodes online) -> still serves persisted 5H/7D!
	slotsOffline := h2.headerStatuses(context.Background(), "gemini-3-flash", false)
	gemOff := findQuotaRow(slotsOffline[0].Status, "Gemini")
	if gemOff == nil || len(gemOff.Meters) != 2 || !hasBadge(gemOff, "缓存") || !strings.Contains(gemOff.Detail, "节点暂离线") {
		t.Fatalf("hub #2 cold-start offline should keep cached Gemini 5H+7D, got %+v", gemOff)
	}
	clOff := findQuotaRow(slotsOffline[0].Status, "Claude")
	if clOff == nil || len(clOff.Meters) != 2 || !hasBadge(clOff, "缓存") {
		t.Fatalf("hub #2 cold-start offline should keep cached Claude 5H+7D, got %+v", clOff)
	}

	// Step B: node-a connects, upstream hits 429 at +45m (> old 30m limit) -> still serves persisted 5H/7D!
	h2.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	slots429 := h2.headerStatuses(context.Background(), "gemini-3-flash", false)
	gem429 := findQuotaRow(slots429[0].Status, "Gemini")
	if gem429 == nil || len(gem429.Meters) != 2 || !hasBadge(gem429, "缓存") || !strings.Contains(gem429.Detail, "45m 前") {
		t.Fatalf("hub #2 post-restart 429 at +45m should keep cached Gemini 5H+7D, got %+v", gem429)
	}
	if strings.Contains(gem429.Detail, "使用缓存 · 使用缓存") {
		t.Fatalf("stale detail must not duplicate cache prefix: %q", gem429.Detail)
	}

	// Step C: advance past backoff, upstream recovers with new readings -> overwrites cache and clears 缓存 badge.
	curNow = curNow.Add(20 * time.Minute)
	mode.Store(2)
	slotsRec := h2.headerStatuses(context.Background(), "gemini-3-flash", false)
	gemRec := findQuotaRow(slotsRec[0].Status, "Gemini")
	if gemRec == nil || len(gemRec.Meters) != 2 || hasBadge(gemRec, "缓存") || gemRec.Meters[0].Value != "剩 75%" || gemRec.Meters[1].Value != "剩 85%" {
		t.Fatalf("recovered Gemini should overwrite cache with 75%%/85%% and clear 缓存 badge, got %+v", gemRec)
	}
	clRec := findQuotaRow(slotsRec[0].Status, "Claude")
	if clRec == nil || len(clRec.Meters) != 2 || hasBadge(clRec, "缓存") || clRec.Meters[0].Value != "剩 70%" || clRec.Meters[1].Value != "剩 65%" {
		t.Fatalf("recovered Claude should overwrite cache with 70%%/65%%, got %+v", clRec)
	}
}

func TestSubUsageHubPartialWindowResponsePreservesMissing7DAndSkipKeepsCache(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 3, 10, 0, 0, time.UTC)
	var phase atomic.Int32 // 0 = full 4 windows, 1 = partial 5H-only, 2 = Skip, 3 = empty ok

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "antigravity", AccountHash: "g-partial", Email: "u@example.com", TokenValid: true, TokenExpiresAt: curNow.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			switch phase.Load() {
			case 0:
				writeJSON(w, 200, subUsageProbeResult{
					Account: &subUsageAccount{
						Provider: "antigravity", AccountHash: "g-partial", Email: "u@example.com", PlanDisplay: "G1 Ultra", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "gemini_five_hour", Label: "5H", Scope: "model", ScopedModel: "gemini", UsedPercent: 18, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "gemini_weekly", Label: "7D", Scope: "model", ScopedModel: "gemini", UsedPercent: 10, ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "partner_five_hour", Label: "Partner 5H", Scope: "model", ScopedModel: "partner", UsedPercent: 0, ResetsAt: curNow.Add(4 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "partner_weekly", Label: "Partner 7D", Scope: "model", ScopedModel: "partner", UsedPercent: 0, ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						},
					},
				})
			case 1:
				writeJSON(w, 200, subUsageProbeResult{
					Account: &subUsageAccount{
						Provider: "antigravity", AccountHash: "g-partial", Email: "u@example.com", PlanDisplay: "G1 Ultra", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "gemini_five_hour", Label: "5H", Scope: "model", ScopedModel: "gemini", UsedPercent: 25, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
							{Kind: "partner_five_hour", Label: "Partner 5H", Scope: "model", ScopedModel: "partner", UsedPercent: 5, ResetsAt: curNow.Add(4 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						},
					},
				})
			case 2:
				writeJSON(w, 200, subUsageProbeResult{Skip: true})
			case 3:
				writeJSON(w, 200, subUsageProbeResult{
					Account: &subUsageAccount{Provider: "antigravity", AccountHash: "g-partial", Status: "ok"},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = func() time.Time { return curNow }
	h.s.localSubUsageCollector().home = t.TempDir()

	// 0. Full 4 windows establish cache.
	_ = h.headerStatuses(context.Background(), "gemini-3-flash", true)

	// 1. Partial response (only 5H + Partner 5H) preserves 7D and Partner 7D from lastGood while updating 5H.
	curNow = curNow.Add(6 * time.Minute)
	phase.Store(1)
	slotsPartial := h.headerStatuses(context.Background(), "gemini-3-flash", false)
	gem := findQuotaRow(slotsPartial[0].Status, "Gemini")
	if gem == nil || len(gem.Meters) != 4 {
		t.Fatalf("partial 5H-only response must preserve cached 7D + Partner 7D (want 4 meters), got %+v", gem)
	}
	if gem.Meters[0].Label != "5H" || gem.Meters[0].Value != "剩 75%" || gem.Meters[1].Label != "7D" || gem.Meters[1].Value != "剩 90%" {
		t.Fatalf("unexpected merged Gemini meters: %+v", gem.Meters)
	}

	// 2. Skip=true on Antigravity retains cached 4 meters instead of wiping lastGood.
	curNow = curNow.Add(6 * time.Minute)
	phase.Store(2)
	slotsSkip := h.headerStatuses(context.Background(), "gemini-3-flash", false)
	gemSkip := findQuotaRow(slotsSkip[0].Status, "Gemini")
	if gemSkip == nil || len(gemSkip.Meters) != 4 || !hasBadge(gemSkip, "缓存") {
		t.Fatalf("Antigravity Skip must retain cached 4 meters with 缓存 badge, got %+v", gemSkip)
	}

	// 3. Empty ok response (no windows, no credit) retains cached 4 meters.
	curNow = curNow.Add(6 * time.Minute)
	phase.Store(3)
	slotsEmpty := h.headerStatuses(context.Background(), "gemini-3-flash", false)
	gemEmpty := findQuotaRow(slotsEmpty[0].Status, "Gemini")
	if gemEmpty == nil || len(gemEmpty.Meters) != 4 || !hasBadge(gemEmpty, "缓存") {
		t.Fatalf("empty ok response must retain cached 4 meters with 缓存 badge, got %+v", gemEmpty)
	}
}

func TestSubUsageHubNodeInventoryTimeoutFallbackAndLogoutPruning(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 3, 20, 0, 0, time.UTC)
	var invState atomic.Int32 // 0 = ok with claude, 1 = 502 error, 2 = ok with empty accounts (logout)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			switch invState.Load() {
			case 1:
				w.WriteHeader(http.StatusBadGateway)
			case 2:
				writeJSON(w, 200, subUsageInventory{CollectedAt: curNow.Format(time.RFC3339), Accounts: nil})
			default:
				writeJSON(w, 200, subUsageInventory{
					CollectedAt: curNow.Format(time.RFC3339),
					Accounts: []subUsageInventoryItem{
						{Provider: "claude", AccountHash: "c-inv", Email: "u@example.com", TokenValid: true, TokenExpiresAt: curNow.Add(4 * time.Hour).Format(time.RFC3339)},
					},
				})
			}
		case "/api/sub-usage/probe":
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-inv", Email: "u@example.com", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						{Kind: "seven_day", Label: "7D", UsedPercent: 40, ResetsAt: curNow.Add(96 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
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

	// 1. Warm cache.
	_ = h.headerStatuses(context.Background(), "claude-opus-4", true)

	// 2. Inventory returns 502 -> Hub falls back to cached Claude 5H+7D instead of dropping it.
	curNow = curNow.Add(10 * time.Minute)
	invState.Store(1)
	slotsErr := h.headerStatuses(context.Background(), "claude-opus-4", false)
	clErr := findQuotaRow(slotsErr[0].Status, "Claude")
	if clErr == nil || len(clErr.Meters) != 2 || !hasBadge(clErr, "缓存") || !strings.Contains(clErr.Detail, "HTTP 502") {
		t.Fatalf("inventory 502 should serve cached Claude 5H+7D, got %+v", clErr)
	}

	// 3. Inventory returns healthy empty list (user logged out) -> account is NOT resurrected and cache is pruned.
	curNow = curNow.Add(1 * time.Minute)
	invState.Store(2)
	slotsOut := h.headerStatuses(context.Background(), "claude-opus-4", false)
	if row := findQuotaRow(slotsOut[0].Status, "Claude"); row != nil {
		t.Fatalf("logged-out account on healthy node must not be resurrected, got %+v", row)
	}
	if raw := h.store.kv(usageCacheKVKey); strings.Contains(raw, `"c-inv"`) {
		t.Fatalf("logged-out account should be pruned from persisted cache, got %q", raw)
	}
}

func TestSubUsageHubExpiredResetWindowAnnotations(t *testing.T) {
	base := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	snap := subUsageSnapshot{
		CollectedAt: base,
		CachedAccounts: []subUsageAccount{
			{
				Provider:    "claude",
				AccountHash: "c-exp",
				PlanDisplay: "Pro ($20)",
				Status:      "ok",
				Stale:       true,
				CachedAt:    base.Format(time.RFC3339),
				Error:       "使用缓存（4h 前）· 用量接口限流，已自动退避",
				Windows: []subUsageWindow{
					{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: base.Add(1 * time.Hour).Format(time.RFC3339), CheckedAt: base.Format(time.RFC3339)},
					{Kind: "seven_day", Label: "7D", UsedPercent: 40, ResetsAt: base.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: base.Format(time.RFC3339)},
				},
			},
		},
	}
	cfg := subUsageConfig{PercentMode: "remaining", DedupeAccounts: true}

	// At +1h30m: 5H reset 30m ago (<2h -> 已重置), 7D still active (剩 60%).
	hs1 := buildSubUsageHeaderStatus(snap, cfg, "claude-opus-4", base.Add(90*time.Minute))
	row1 := findQuotaRow(&hs1, "Claude")
	if row1 == nil || len(row1.Meters) != 2 {
		t.Fatalf("+90m want 2 meters, got %+v", row1)
	}
	if row1.Meters[0].Label != "5H" || row1.Meters[0].Value != "已重置" || row1.Meters[1].Label != "7D" || row1.Meters[1].Value != "剩 60%" {
		t.Fatalf("+90m unexpected meters: %+v", row1.Meters)
	}

	// At +4h: 5H reset 3h ago (>2h -> 待刷新, no fake %), 7D reset 1h ago (<2h -> 已重置, not dropped!).
	hs2 := buildSubUsageHeaderStatus(snap, cfg, "claude-opus-4", base.Add(4*time.Hour))
	row2 := findQuotaRow(&hs2, "Claude")
	if row2 == nil || len(row2.Meters) != 2 {
		t.Fatalf("+4h want 2 meters (never drop 5H/7D), got %+v", row2)
	}
	if row2.Meters[0].Label != "5H" || row2.Meters[0].Value != "待刷新" || row2.Meters[0].Percent != nil {
		t.Fatalf("+4h 5H should be 待刷新 with nil percent, got %+v", row2.Meters[0])
	}
	if row2.Meters[1].Label != "7D" || row2.Meters[1].Value != "已重置" {
		t.Fatalf("+4h 7D should be 已重置, got %+v", row2.Meters[1])
	}

	// At +6h: both 5H and 7D expired > 2h -> both labeled 待刷新 without misleading percentages.
	hs3 := buildSubUsageHeaderStatus(snap, cfg, "claude-opus-4", base.Add(6*time.Hour))
	row3 := findQuotaRow(&hs3, "Claude")
	if row3 == nil || len(row3.Meters) != 2 || row3.Meters[0].Value != "待刷新" || row3.Meters[1].Value != "待刷新" {
		t.Fatalf("+6h both windows should be 待刷新, got %+v", row3)
	}
	if !strings.Contains(hs3.Compact, "5H 待刷新") || !strings.Contains(hs3.Compact, "7D 待刷新") {
		t.Fatalf("+6h compact should note 待刷新, got %q", hs3.Compact)
	}
}

func TestSubUsageHubConcurrentCollectAndPersistNoRace(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: now.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-race", TokenValid: true, TokenExpiresAt: now.Add(2 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-race", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 15, ResetsAt: now.Add(2 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
						{Kind: "seven_day", Label: "7D", UsedPercent: 22, ResetsAt: now.Add(48 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = getNow
	h.s.localSubUsageCollector().home = t.TempDir()

	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			slots := h.headerStatuses(context.Background(), "claude-opus-4", idx%3 == 0)
			if len(slots) != 1 || slots[0].Status == nil {
				t.Errorf("worker %d got empty slot", idx)
			}
		}(i)
	}
	wg.Wait()
}
