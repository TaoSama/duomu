package duomu

import (
	"context"
	"encoding/json"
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

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestSubUsageKeychainCorruptOrMetaFailureRetainsCache(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv("HOME", home)

	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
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

	if err := os.WriteFile(filepath.Join(home, ".claude.json"),
		[]byte(`{"oauthAccount":{"emailAddress":"kc@example.com","accountUuid":"uuid-kc-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		writeJSON(w, 200, map[string]any{
			"five_hour": map[string]any{"utilization": 18.0, "resets_at": n.Add(3 * time.Hour).Format(time.RFC3339)},
			"seven_day": map[string]any{"utilization": 28.0, "resets_at": n.Add(96 * time.Hour).Format(time.RFC3339)},
		})
	}))
	defer upstream.Close()

	var kcCorrupt atomic.Bool
	h, closeDB := attachUsageHostWithDB(t, dir)
	defer closeDB()
	col := h.s.localSubUsageCollector()
	col.home = home
	col.claudeEnvFn = nil
	col.now = getNow
	col.client = rewriteHTTPClient(upstream.URL, nil)
	col.readClaudeKeychainFn = func(_ context.Context, _ string) ([]byte, bool) {
		if kcCorrupt.Load() {
			return []byte("{corrupt-keychain-json"), true
		}
		return []byte(fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-kc-test","expiresAt":%d,"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`,
			getNow().Add(4*time.Hour).UnixMilli())), true
	}
	col.readCodexKeychainFn = func(_ context.Context, _ string) ([]byte, bool) {
		return []byte("{corrupt-codex-keychain"), true
	}
	col.readKeychainMetaStatusFn = func(_ context.Context, _, _ string) (keychainMeta, subUsageCredState) {
		return keychainMeta{}, credFailed
	}
	h.s.usageHub().now = getNow

	// 1. Warm Claude from Keychain (no .credentials.json file on disk).
	slots1 := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if row := findQuotaRow(slots1[0].Status, "Claude"); row == nil || len(row.Meters) != 2 {
		t.Fatalf("initial Keychain Claude should have 5H+7D, got %+v", row)
	}

	// 2. Corrupt Claude Keychain JSON + corrupt Codex Keychain + Antigravity Keychain meta failure.
	// Also pre-seed agyKeychain cache to ensure meta failure does NOT wipe it.
	col.mu.Lock()
	col.agyKeychain = agyKeychainCacheEntry{set: true, cdat: "c1", mdat: "m1", failed: true}
	col.mu.Unlock()

	advanceNow(10 * time.Minute)
	kcCorrupt.Store(true)
	inv := col.inventory(context.Background())
	for _, prov := range []string{"claude", "codex", "antigravity"} {
		if inv.ProviderErrors[prov] == "" {
			t.Fatalf("expected ProviderErrors[%q] on Keychain read fault, got %+v", prov, inv.ProviderErrors)
		}
	}
	col.mu.Lock()
	agyStillSet := col.agyKeychain.set && col.agyKeychain.failed
	col.mu.Unlock()
	if !agyStillSet {
		t.Fatalf("Antigravity Keychain meta failure must not wipe agyKeychain cache")
	}

	// Hub collect must retain cached Claude 5H+7D AND keep persisted KV.
	slots2 := h.headerStatuses(context.Background(), "claude-opus-4", true)
	row2 := findQuotaRow(slots2[0].Status, "Claude")
	if row2 == nil || len(row2.Meters) != 2 || !hasBadge(row2, "缓存") || !strings.Contains(row2.Detail, "本地凭据读取失败") {
		t.Fatalf("corrupt Claude Keychain must retain cached 5H+7D, got %+v", row2)
	}
	if raw := h.store.kv(usageCacheKVKey); !strings.Contains(raw, subUsageLocalMachineID) {
		t.Fatalf("corrupt Claude Keychain must retain persisted KV, got %q", raw)
	}
}

func TestSubUsageOfflineFallbackPrunesExpiredWindowAndMultiAccountPartialStale(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)

	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	savedAt := now.Add(-21 * time.Hour)
	win7DAt := now.Add(-25 * time.Hour) // exceeds 24h ceiling even though account savedAt is 21h ago

	h1, close1 := attachUsageHostWithDB(t, dir)
	payload := persistedSubUsageCache{
		Version: 1,
		Entries: map[string]persistedSubUsageItem{
			"claude:c-mix": {
				SavedAt:     savedAt,
				MachineID:   "node-off",
				MachineName: "node-off",
				Machines:    []string{"node-off"},
				Account: subUsageAccount{
					Provider: "claude", AccountHash: "c-mix", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 10, ResetsAt: now.Add(2 * time.Hour).Format(time.RFC3339), CheckedAt: savedAt.Format(time.RFC3339)},
						{Kind: "seven_day", Label: "7D", UsedPercent: 40, ResetsAt: now.Add(48 * time.Hour).Format(time.RFC3339), CheckedAt: win7DAt.Format(time.RFC3339), Stale: true},
					},
				},
			},
		},
	}
	b, _ := json.Marshal(payload)
	if err := h1.store.writeKV(usageCacheKVKey, string(b)); err != nil {
		t.Fatal(err)
	}
	close1()

	// Simulated Hub restart with node-off offline -> 5H (21h) stays, 7D (25h > 24h) MUST be pruned!
	h, closeDB := attachUsageHostWithDB(t, dir)
	defer closeDB()
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil
	h.s.usageHub().now = func() time.Time { return now }

	slots := h.headerStatuses(context.Background(), "claude-opus-4", false)
	row := findQuotaRow(slots[0].Status, "Claude")
	if row == nil || len(row.Meters) != 1 || row.Meters[0].Label != "5H" {
		t.Fatalf("restart offline fallback must prune 25h-old 7D and keep only 21h-old 5H, got %+v", row)
	}

	// Also verify in-memory offline fallback (without restart) prunes a 25h-old 7D window directly.
	h.s.usageHub().mu.Lock()
	inMemAcct := subUsageAccount{
		Provider: "claude", AccountHash: "c-mix", PlanDisplay: "Pro ($20)", Status: "ok",
		Windows: []subUsageWindow{
			{Kind: "five_hour", Label: "5H", UsedPercent: 10, ResetsAt: now.Add(2 * time.Hour).Format(time.RFC3339), CheckedAt: savedAt.Format(time.RFC3339)},
			{Kind: "seven_day", Label: "7D", UsedPercent: 40, ResetsAt: now.Add(48 * time.Hour).Format(time.RFC3339), CheckedAt: win7DAt.Format(time.RFC3339), Stale: true},
		},
	}
	h.s.usageHub().acctState["claude:c-mix"] = &acctCacheEntry{
		lastGood:    &inMemAcct,
		lastGoodAt:  savedAt,
		lastMachine: "node-off",
		machines:    []string{"node-off"},
	}
	h.s.usageHub().mu.Unlock()
	slotsInMem := h.headerStatuses(context.Background(), "claude-opus-4", true)
	rowInMem := findQuotaRow(slotsInMem[0].Status, "Claude")
	if rowInMem == nil || len(rowInMem.Meters) != 1 || rowInMem.Meters[0].Label != "5H" {
		t.Fatalf("in-memory offline fallback must prune 25h-old 7D and keep only 21h-old 5H, got %+v", rowInMem)
	}

	// Multi-account aggregation: one live 7D + one stale 7D (4h ago) MUST keep partial-stale markers.
	snapMulti := subUsageSnapshot{
		CollectedAt: now,
		Machines: []subUsageMachineNode{{
			ID: "node-a", Name: "node-a", Online: true,
			Report: subUsageMachineReport{
				Accounts: []subUsageAccount{
					{
						Provider: "claude", AccountHash: "c-1", PlanDisplay: "Pro ($20)", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "five_hour", Label: "5H", UsedPercent: 10, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
							{Kind: "seven_day", Label: "7D", UsedPercent: 20, ResetsAt: now.Add(72 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
						},
					},
					{
						Provider: "claude", AccountHash: "c-2", PlanDisplay: "Pro ($20)", Status: "ok",
						Windows: []subUsageWindow{
							{Kind: "five_hour", Label: "5H", UsedPercent: 10, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
							{Kind: "seven_day", Label: "7D", UsedPercent: 60, ResetsAt: now.Add(72 * time.Hour).Format(time.RFC3339), CheckedAt: now.Add(-4 * time.Hour).Format(time.RFC3339), Stale: true},
						},
					},
				},
			},
		}},
	}
	hsMulti := buildSubUsageHeaderStatus(snapMulti, subUsageConfig{PercentMode: "remaining", DedupeAccounts: true}, "claude-opus-4", now)
	rowMulti := findQuotaRow(&hsMulti, "Claude")
	if rowMulti == nil || !hasBadge(rowMulti, "部分缓存") || !strings.Contains(hsMulti.Compact, "部分缓存") {
		t.Fatalf("mixed live+stale 7D across 2 accounts must mark 部分缓存, compact=%q row=%+v", hsMulti.Compact, rowMulti)
	}
	if len(rowMulti.Meters) < 2 || !strings.Contains(rowMulti.Meters[1].Sub, "缓存 4h 前") {
		t.Fatalf("mixed 7D meter must display oldest stale age 缓存 4h 前, got %+v", rowMulti.Meters)
	}
}

func TestSubUsageColdStartAntigravitySkipEmitsErrorNotLoggedOut(t *testing.T) {
	h := setupUsageTestHost(t)
	now := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: now.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "antigravity", AccountHash: "g-cold-skip", Email: "u@example.com", TokenValid: true, TokenExpiresAt: now.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			writeJSON(w, 200, subUsageProbeResult{Skip: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = func() time.Time { return now }
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil

	slots := h.headerStatuses(context.Background(), "gemini-3-flash", true)
	if len(slots) != 1 || slots[0].State != "error" || slots[0].Status == nil {
		t.Fatalf("cold-start Antigravity Skip must emit state=error, got %+v", slots)
	}
	if slots[0].Status.Compact == "用量 · 未检测到订阅" {
		t.Fatalf("cold-start Antigravity Skip must not masquerade as confirmed logout, got compact=%q", slots[0].Status.Compact)
	}
}

func TestSubUsageAllStaleHeaderStatusKeepsOriginalUpdatedAt(t *testing.T) {
	cachedAt := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	now := cachedAt.Add(35 * time.Minute)
	snap := subUsageSnapshot{
		CollectedAt: now,
		CachedAccounts: []subUsageAccount{{
			Provider: "claude", AccountHash: "c-stale", PlanDisplay: "Pro ($20)", Status: "ok",
			Stale: true, CachedAt: cachedAt.Format(time.RFC3339),
			Error: "使用缓存（35m 前）· 用量接口返回格式无法解析",
			Windows: []subUsageWindow{
				{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: cachedAt.Format(time.RFC3339)},
			},
		}},
	}
	hs := buildSubUsageHeaderStatus(snap, subUsageConfig{PercentMode: "remaining", DedupeAccounts: true}, "claude-opus-4", now)
	if hs.UpdatedAt != cachedAt.Format(time.RFC3339) {
		t.Fatalf("all-stale snapshot UpdatedAt = %q, want original cachedAt %q", hs.UpdatedAt, cachedAt.Format(time.RFC3339))
	}
}

func TestSubUsageFreshCollectDoesNotCoalesceIntoNonFreshInFlight(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	var probeCalls atomic.Int32
	var invCalls atomic.Int32
	firstInvStarted := make(chan struct{})
	releaseFirstInv := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			c := invCalls.Add(1)
			if c == 2 {
				close(firstInvStarted)
				<-releaseFirstInv
			}
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: n.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-fresh", Email: "u@example.com", TokenValid: true, TokenExpiresAt: n.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			p := probeCalls.Add(1)
			used := 15.0
			if p >= 2 {
				used = 42.0
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-fresh", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: used, ResetsAt: n.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: n.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	u := h.s.usageHub()
	u.now = getNow
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil

	cfg := subUsageConfig{DedupeAccounts: true, RefreshEvery: 5 * time.Minute}

	// 1. Warm the cache with used=15% (invCalls=1, probeCalls=1).
	warm := u.collect(context.Background(), cfg, false)
	accts := aggregateSubSnapshotAccounts(warm, true, getNow())
	if len(accts) != 1 || accts[0].Windows[0].PctUsed != 15 {
		t.Fatalf("warm collect = %+v, want 15%%", accts)
	}

	// Advance past manual cooldown (30s) while staying inside RefreshEvery (5m):
	// fresh=false serves cache (15%), while fresh=true must re-probe upstream (42%).
	nowMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	nowMu.Unlock()

	// 2. Start a background non-fresh poll (invCalls=2, pauses inside inventory while cached at 15%).
	bgDone := make(chan subUsageSnapshot, 1)
	go func() {
		bgDone <- u.collect(context.Background(), cfg, false)
	}()
	<-firstInvStarted

	// 3. While the fresh=false poll is in-flight, issue a manual fresh=true collect.
	freshWaiting := make(chan struct{}, 1)
	freshDone := make(chan subUsageSnapshot, 1)
	go func() {
		freshDone <- u.collect(usageWaitingContext{context.Background(), freshWaiting}, cfg, true)
	}()
	// Wait deterministically until the fresh caller joins the in-flight select before releasing the background poll.
	<-freshWaiting
	close(releaseFirstInv)

	bgSnap := <-bgDone
	freshSnap := <-freshDone

	bgAccts := aggregateSubSnapshotAccounts(bgSnap, true, getNow())
	freshAccts := aggregateSubSnapshotAccounts(freshSnap, true, getNow())
	if len(bgAccts) != 1 || bgAccts[0].Windows[0].PctUsed != 15 {
		t.Fatalf("background non-fresh collect = %+v, want cached 15%%", bgAccts)
	}
	if len(freshAccts) != 1 || freshAccts[0].Windows[0].PctUsed != 42 {
		t.Fatalf("forced fresh=true collect coalesced onto stale in-flight: got %+v, want fresh 42%%", freshAccts)
	}
	if got := probeCalls.Load(); got != 2 {
		t.Fatalf("probeCalls = %d, want 2 (1 warm + 1 forced fresh)", got)
	}
}

func TestSubUsageFreshCollectGetsIndependentBudgetAfterSlowBackgroundPoll(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	const budget = 200 * time.Millisecond
	const slowStep = 130 * time.Millisecond // 2 * slowStep = 260ms > single budget (200ms)

	var invCalls atomic.Int32
	var probeCalls atomic.Int32
	bgInvStarted := make(chan struct{})
	releaseBgInv := make(chan struct{})
	freshProbeStarted := make(chan struct{})
	releaseFreshProbe := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			if invCalls.Add(1) == 2 {
				close(bgInvStarted)
				select {
				case <-releaseBgInv:
				case <-r.Context().Done():
					return
				}
			}
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: n.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-budget", Email: "u@example.com", TokenValid: true, TokenExpiresAt: n.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			p := probeCalls.Add(1)
			used := 15.0
			if p >= 2 {
				close(freshProbeStarted)
				select {
				case <-releaseFreshProbe:
				case <-r.Context().Done():
					return
				}
				used = 42.0
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-budget", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: used, ResetsAt: n.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: n.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	u := h.s.usageHub()
	u.now = getNow
	u.roundWait = budget
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil

	// 1. Warm cache at 15% (invCalls=1, probeCalls=1).
	warmSlots := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if row := findQuotaRow(warmSlots[0].Status, "Claude"); row == nil || len(row.Meters) == 0 || row.Meters[0].Percent == nil || *row.Meters[0].Percent != 85 {
		t.Fatalf("warm headerStatuses = %+v, want Claude 5H 85%% remaining", warmSlots)
	}

	// Advance past manual cooldown (30s) while remaining inside RefreshEvery (5m).
	nowMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	nowMu.Unlock()

	// 2. Start slow background fresh=false poll (invCalls=2).
	bgDone := make(chan []headerStatusSlot, 1)
	go func() {
		bgDone <- h.headerStatuses(context.Background(), "claude-opus-4", false)
	}()
	<-bgInvStarted

	// 3. Issue manual forced refresh (fresh=true) while background poll is in-flight.
	freshWaiting := make(chan struct{}, 1)
	freshDone := make(chan []headerStatusSlot, 1)
	freshStart := time.Now()
	go func() {
		freshDone <- h.headerStatuses(usageWaitingContext{context.Background(), freshWaiting}, "claude-opus-4", true)
	}()
	<-freshWaiting

	// Let the background poll consume >50% of a single round budget, then finish.
	bgTimer := time.NewTimer(slowStep)
	<-bgTimer.C
	close(releaseBgInv)

	// Once the queued fresh=true probe starts, hold it for another slowStep so total
	// elapsed exceeds a single round budget (> 200ms) while each round stays within budget.
	select {
	case <-freshProbeStarted:
	case slots := <-freshDone:
		close(releaseFreshProbe)
		t.Fatalf("queued fresh=true returned early before probing: %+v", slots)
	case <-time.After(3 * time.Second):
		close(releaseFreshProbe)
		t.Fatal("timed out waiting for queued fresh=true probe to start")
	}
	probeTimer := time.NewTimer(slowStep)
	<-probeTimer.C
	close(releaseFreshProbe)

	bgSlots := <-bgDone
	freshSlots := <-freshDone
	if elapsed := time.Since(freshStart); elapsed <= budget {
		t.Fatalf("expected queued fresh refresh to span > single budget (%v), elapsed=%v", budget, elapsed)
	}

	if bgRow := findQuotaRow(bgSlots[0].Status, "Claude"); bgRow == nil || bgRow.Meters[0].Percent == nil || *bgRow.Meters[0].Percent != 85 {
		t.Fatalf("background fresh=false poll = %+v, want cached 85%% remaining", bgSlots)
	}
	if len(freshSlots) != 1 || freshSlots[0].State != "ok" {
		t.Fatalf("queued fresh=true headerStatuses failed: %+v", freshSlots)
	}
	freshRow := findQuotaRow(freshSlots[0].Status, "Claude")
	if freshRow == nil || len(freshRow.Meters) == 0 || freshRow.Meters[0].Percent == nil || *freshRow.Meters[0].Percent != 58 {
		t.Fatalf("queued fresh=true refresh fell back to stale cache: got %+v, want 58%% remaining (42%% used)", freshRow)
	}
}

func TestSubUsageFreshCollectTimeoutReturnsExplicitErrorNotStaleCache(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	var probeCalls atomic.Int32
	releaseHanging := make(chan struct{})
	defer close(releaseHanging)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: n.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-timeout", Email: "u@example.com", TokenValid: true, TokenExpiresAt: n.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			if probeCalls.Add(1) >= 2 {
				select {
				case <-r.Context().Done():
					return
				case <-releaseHanging:
				}
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-timeout", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 15.0, ResetsAt: n.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: n.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	u := h.s.usageHub()
	u.now = getNow
	u.roundWait = 80 * time.Millisecond
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil

	// 1. Warm cache at 15% used (85% remaining).
	warm := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(warm) != 1 || warm[0].State != "ok" {
		t.Fatalf("warm headerStatuses = %+v, want ok", warm)
	}

	// Advance past manual cooldown (30s) while remaining inside RefreshEvery (5m).
	nowMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	nowMu.Unlock()

	// 2. Forced refresh whose upstream probe hangs past roundWait must return explicit timeout error, not stale cache.
	slots := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(slots) != 1 || slots[0].State != "error" || slots[0].Status != nil || !strings.Contains(slots[0].Error, "超时") {
		t.Fatalf("timed-out forced refresh must return explicit timeout error, got %+v", slots)
	}

	// 3. Advance past transient probe backoff and verify subscription_usage(fresh=true)
	// also returns ErrTimeout instead of silently returning cached text.
	nowMu.Lock()
	curNow = curNow.Add(10 * time.Minute)
	nowMu.Unlock()
	if out, err := h.do(context.Background(), featureUsage, "subscription_usage", map[string]any{"fresh": true}); !extproto.IsCode(err, extproto.ErrTimeout) {
		t.Fatalf("timed-out subscription_usage(fresh=true) = (%+v, %v), want ErrTimeout", out, err)
	}

	// 4. Non-fresh read must still gracefully serve cached data.
	nonFresh := h.headerStatuses(context.Background(), "claude-opus-4", false)
	if len(nonFresh) != 1 || nonFresh[0].State != "ok" || findQuotaRow(nonFresh[0].Status, "Claude") == nil {
		t.Fatalf("non-fresh fallback should still return cached status, got %+v", nonFresh)
	}
}

func TestSubUsageActionFreshGetsIndependentBudgetAfterSlowBackgroundPoll(t *testing.T) {
	h := setupUsageTestHost(t)
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	}

	// Scale both the action's single-round timeout and usageHub's round budget identically (1s),
	// mirroring production's 30s actionWaitDefault / 30s extHeaderStatusWait ratio.
	const budget = 1 * time.Second
	const slowStep = 650 * time.Millisecond // 2 * 650ms = 1.3s > 1s single action timeout

	h.mu.Lock()
	if m := h.cat[featureUsage]; m != nil {
		if a := m.action("subscription_usage"); a != nil {
			a.TimeoutS = 1
		}
	}
	h.mu.Unlock()

	var invCalls atomic.Int32
	var probeCalls atomic.Int32
	bgInvStarted := make(chan struct{})
	releaseBgInv := make(chan struct{})
	freshProbeStarted := make(chan struct{})
	releaseFreshProbe := make(chan struct{})
	var closeBgOnce, closeProbeOnce sync.Once
	defer closeBgOnce.Do(func() { close(releaseBgInv) })
	defer closeProbeOnce.Do(func() { close(releaseFreshProbe) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			if invCalls.Add(1) == 2 {
				close(bgInvStarted)
				select {
				case <-releaseBgInv:
				case <-r.Context().Done():
					return
				}
			}
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: n.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-act-budget", Email: "u@example.com", TokenValid: true, TokenExpiresAt: n.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			p := probeCalls.Add(1)
			used := 15.0
			if p >= 2 {
				close(freshProbeStarted)
				select {
				case <-releaseFreshProbe:
				case <-r.Context().Done():
					return
				}
				used = 42.0
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-act-budget", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: used, ResetsAt: n.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: n.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	u := h.s.usageHub()
	u.now = getNow
	u.roundWait = budget
	h.s.localSubUsageCollector().home = t.TempDir()
	h.s.localSubUsageCollector().claudeEnvFn = nil

	// 1. Warm cache at 15% used (85% remaining).
	if _, err := h.do(context.Background(), featureUsage, "subscription_usage", map[string]any{"fresh": true}); err != nil {
		t.Fatalf("warm subscription_usage action: %v", err)
	}

	nowMu.Lock()
	curNow = curNow.Add(2 * time.Minute)
	nowMu.Unlock()

	// 2. Start slow background fresh=false poll (invCalls=2).
	bgDone := make(chan []headerStatusSlot, 1)
	go func() {
		bgDone <- h.headerStatuses(context.Background(), "claude-opus-4", false)
	}()
	select {
	case <-bgInvStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("background poll did not start")
	}

	// 3. Call real subscription_usage action with fresh=true while background poll is in-flight.
	type actionRes struct {
		out *actionOut
		err error
	}
	freshWaiting := make(chan struct{}, 1)
	freshDone := make(chan actionRes, 1)
	freshStart := time.Now()
	go func() {
		out, err := h.do(usageWaitingContext{context.Background(), freshWaiting}, featureUsage, "subscription_usage", map[string]any{"fresh": true})
		freshDone <- actionRes{out, err}
	}()
	select {
	case <-freshWaiting:
	case res := <-freshDone:
		t.Fatalf("fresh action returned early before waiting: out=%+v err=%v", res.out, res.err)
	case <-time.After(3 * time.Second):
		t.Fatal("fresh action did not join in-flight wait")
	}

	// Background poll consumes 650ms (< 1s budget) then finishes.
	<-time.NewTimer(slowStep).C
	closeBgOnce.Do(func() { close(releaseBgInv) })

	// Queued fresh action probe runs for 650ms (< 1s budget); total ~1.3s > 1s single action timeout.
	select {
	case <-freshProbeStarted:
	case res := <-freshDone:
		t.Fatalf("fresh action terminated before fresh probe started: out=%+v err=%v", res.out, res.err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for queued fresh action probe")
	}
	<-time.NewTimer(slowStep).C
	closeProbeOnce.Do(func() { close(releaseFreshProbe) })

	<-bgDone
	res := <-freshDone
	if res.err != nil {
		t.Fatalf("queued fresh subscription_usage action failed under two-stage budget (elapsed=%v): %v", time.Since(freshStart), res.err)
	}
	if elapsed := time.Since(freshStart); elapsed <= budget {
		t.Fatalf("expected action to span > single budget (%v), elapsed=%v", budget, elapsed)
	}
	if !strings.Contains(res.out.Text, "已用 42%") {
		t.Fatalf("fresh subscription_usage action returned stale cache: %q", res.out.Text)
	}

	// 4. Caller cancellation must still abort promptly instead of waiting for the full action budget.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.do(cctx, featureUsage, "subscription_usage", map[string]any{"fresh": true}); !extproto.IsCode(err, extproto.ErrTimeout) {
		t.Fatalf("canceled fresh subscription_usage action err = %v, want ErrTimeout", err)
	}
}
