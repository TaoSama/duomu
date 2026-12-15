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

func TestSubUsageHubLocalLogoutPrunesAndCorruptCredRetains(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv("HOME", home)

	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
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
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(home, ".claude", ".credentials.json")
	validCred := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-local-test-token","expiresAt":%d,"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`,
		getNow().Add(4*time.Hour).UnixMilli())
	if err := os.WriteFile(credPath, []byte(validCred), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"local@example.com","accountUuid":"uuid-local-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := getNow()
		writeJSON(w, 200, map[string]any{
			"five_hour": map[string]any{"utilization": 22.0, "resets_at": n.Add(3 * time.Hour).Format(time.RFC3339)},
			"seven_day": map[string]any{"utilization": 34.0, "resets_at": n.Add(96 * time.Hour).Format(time.RFC3339)},
		})
	}))
	defer upstream.Close()

	// Hub #1: local Hub machine (ID=="", Local==true) collects and persists under __hub__.
	h1, close1 := attachUsageHostWithDB(t, dir)
	c1 := h1.s.localSubUsageCollector()
	c1.home = home
	c1.claudeEnvFn = nil
	c1.now = getNow
	c1.client = rewriteHTTPClient(upstream.URL, nil)
	h1.s.usageHub().now = getNow

	slots1 := h1.headerStatuses(context.Background(), "claude-opus-4", true)
	row1 := findQuotaRow(slots1[0].Status, "Claude")
	if row1 == nil || len(row1.Meters) != 2 {
		t.Fatalf("hub #1 local Claude should have 5H+7D meters, got %+v", row1)
	}
	if raw := h1.store.kv(usageCacheKVKey); !strings.Contains(raw, subUsageLocalMachineID) {
		t.Fatalf("expected persisted cache to tag local Hub with %q, got %q", subUsageLocalMachineID, raw)
	}

	// Corrupt local credential file (read error, NOT confirmed logout) -> must retain cached Claude 5H+7D.
	advanceNow(10 * time.Minute)
	if err := os.WriteFile(credPath, []byte("{corrupted-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	slotsCorrupt := h1.headerStatuses(context.Background(), "claude-opus-4", true)
	rowCorrupt := findQuotaRow(slotsCorrupt[0].Status, "Claude")
	if rowCorrupt == nil || len(rowCorrupt.Meters) != 2 || !hasBadge(rowCorrupt, "缓存") || !strings.Contains(rowCorrupt.Detail, "本地凭据读取失败") {
		t.Fatalf("corrupt local cred must retain cached Claude with 本地凭据读取失败, got %+v", rowCorrupt)
	}
	close1()

	// Healthy logout: remove local credential file and restart Hub -> must prune memory AND herd.db KV.
	advanceNow(5 * time.Minute)
	if err := os.Remove(credPath); err != nil {
		t.Fatal(err)
	}
	h2, close2 := attachUsageHostWithDB(t, dir)
	defer close2()
	c2 := h2.s.localSubUsageCollector()
	c2.home = home
	c2.claudeEnvFn = nil
	c2.now = getNow
	c2.client = rewriteHTTPClient(upstream.URL, nil)
	h2.s.usageHub().now = getNow

	slotsOut := h2.headerStatuses(context.Background(), "claude-opus-4", false)
	if row := findQuotaRow(slotsOut[0].Status, "Claude"); row != nil {
		t.Fatalf("local Hub healthy logout must not resurrect Claude, got %+v", row)
	}
	if raw := h2.store.kv(usageCacheKVKey); raw != "" {
		t.Fatalf("local Hub healthy logout must prune persisted KV, got %q", raw)
	}
	h2.s.usageHub().mu.Lock()
	leftInMem := len(h2.s.usageHub().acctState)
	h2.s.usageHub().mu.Unlock()
	if leftInMem != 0 {
		t.Fatalf("local Hub healthy logout must prune in-memory acctState, left=%d", leftInMem)
	}
}

func TestSubUsageHubSQLiteDeleteFailureRetriesAndNeverResurrects(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)

	curNow := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
	var loggedOut atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			if loggedOut.Load() {
				writeJSON(w, 200, subUsageInventory{CollectedAt: curNow.Format(time.RFC3339)})
				return
			}
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-sql", Email: "sql@example.com", TokenValid: true, TokenExpiresAt: curNow.Add(4 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-sql", Email: "sql@example.com", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 15, ResetsAt: curNow.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
						{Kind: "seven_day", Label: "7D", UsedPercent: 25, ResetsAt: curNow.Add(96 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h1, close1 := attachUsageHostWithDB(t, dir)
	h1.s.localSubUsageCollector().home = t.TempDir()
	h1.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h1.s.usageHub().now = func() time.Time { return curNow }

	// 1. Warm cache.
	_ = h1.headerStatuses(context.Background(), "claude-opus-4", true)
	if raw := h1.store.kv(usageCacheKVKey); !strings.Contains(raw, `"c-sql"`) {
		t.Fatalf("expected persisted cache before delete failure, got %q", raw)
	}

	// 2. Inject SQLite DELETE failure via BEFORE DELETE trigger on kv.
	if _, err := h1.store.db.Exec(`CREATE TRIGGER fail_kv_delete BEFORE DELETE ON kv WHEN OLD.k = 'subusage_cache_v1' BEGIN SELECT RAISE(ABORT, 'disk busy'); END;`); err != nil {
		t.Fatal(err)
	}
	curNow = curNow.Add(5 * time.Minute)
	loggedOut.Store(true)
	_ = h1.headerStatuses(context.Background(), "claude-opus-4", true)
	if raw := h1.store.kv(usageCacheKVKey); raw == "" {
		t.Fatalf("expected delete trigger to block KV deletion on first attempt")
	}

	// 3. Remove trigger; subsequent collect must detect pending dirty gen and retry delete cleanly.
	if _, err := h1.store.db.Exec(`DROP TRIGGER fail_kv_delete;`); err != nil {
		t.Fatal(err)
	}
	curNow = curNow.Add(5 * time.Minute)
	_ = h1.headerStatuses(context.Background(), "claude-opus-4", true)
	if raw := h1.store.kv(usageCacheKVKey); raw != "" {
		t.Fatalf("subsequent collect must retry failed SQLite delete and clear KV, got %q", raw)
	}
	close1()

	// 4. Restart Hub with node-a offline -> logged-out account must NOT resurrect.
	curNow = curNow.Add(5 * time.Minute)
	h2, close2 := attachUsageHostWithDB(t, dir)
	defer close2()
	h2.s.localSubUsageCollector().home = t.TempDir()
	h2.s.usageHub().now = func() time.Time { return curNow }
	slotsRestart := h2.headerStatuses(context.Background(), "claude-opus-4", false)
	if row := findQuotaRow(slotsRestart[0].Status, "Claude"); row != nil {
		t.Fatalf("logged-out account must not resurrect after restart, got %+v", row)
	}
}

func TestSubUsageEmptyAccountHashDoesNotMergeWindows(t *testing.T) {
	now := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	prev7D := subUsageWindow{
		Kind: "seven_day", Label: "7D", UsedPercent: 40,
		ResetsAt:  now.Add(72 * time.Hour).Format(time.RFC3339),
		CheckedAt: now.Add(-1 * time.Hour).Format(time.RFC3339),
	}
	next5H := subUsageWindow{
		Kind: "five_hour", Label: "5H", UsedPercent: 10,
		ResetsAt:  now.Add(4 * time.Hour).Format(time.RFC3339),
		CheckedAt: now.Format(time.RFC3339),
	}

	// Empty AccountHash on both -> must NOT carry over old 7D across unhashed accounts.
	prevEmpty := subUsageAccount{Provider: "claude", AccountHash: "", Status: "ok", Windows: []subUsageWindow{prev7D}}
	resEmpty := mergeSubUsageAccountWindows(
		subUsageAccount{Provider: "claude", AccountHash: "", Status: "ok", Windows: []subUsageWindow{next5H}},
		&prevEmpty, now.Add(-1*time.Hour), now,
	)
	if len(resEmpty.Windows) != 1 || resEmpty.Windows[0].Kind != "five_hour" {
		t.Fatalf("empty AccountHash must not merge windows, got %+v", resEmpty.Windows)
	}

	// Mismatched non-empty AccountHash -> must NOT merge.
	prevA := subUsageAccount{Provider: "claude", AccountHash: "acct-a", Status: "ok", Windows: []subUsageWindow{prev7D}}
	resMismatch := mergeSubUsageAccountWindows(
		subUsageAccount{Provider: "claude", AccountHash: "acct-b", Status: "ok", Windows: []subUsageWindow{next5H}},
		&prevA, now.Add(-1*time.Hour), now,
	)
	if len(resMismatch.Windows) != 1 {
		t.Fatalf("mismatched AccountHash must not merge windows, got %+v", resMismatch.Windows)
	}

	// Matching non-empty AccountHash (case-insensitive) -> merges 7D with Stale=true and frozen CheckedAt.
	resMatch := mergeSubUsageAccountWindows(
		subUsageAccount{Provider: "claude", AccountHash: "ACCT-A", Status: "ok", Windows: []subUsageWindow{next5H}},
		&prevA, now.Add(-1*time.Hour), now,
	)
	if len(resMatch.Windows) != 2 || !resMatch.Windows[1].Stale || resMatch.Windows[1].CheckedAt != prev7D.CheckedAt {
		t.Fatalf("matching AccountHash should merge stale 7D with frozen CheckedAt, got %+v", resMatch.Windows)
	}
}

func TestSubUsagePartialWindowStaleMarkAnd24hEviction(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	var partialOnly atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: curNow.Format(time.RFC3339),
				Accounts: []subUsageInventoryItem{
					{Provider: "claude", AccountHash: "c-part", Email: "p@example.com", TokenValid: true, TokenExpiresAt: curNow.Add(48 * time.Hour).Format(time.RFC3339)},
				},
			})
		case "/api/sub-usage/probe":
			wins := []subUsageWindow{
				{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: curNow.Add(4 * time.Hour).Format(time.RFC3339), CheckedAt: curNow.Format(time.RFC3339)},
			}
			if !partialOnly.Load() {
				// Deliberately omit CheckedAt on initial 7D to test fallback stamping and 24h eviction.
				wins = append(wins, subUsageWindow{
					Kind: "seven_day", Label: "7D", UsedPercent: 40,
					ResetsAt: curNow.Add(120 * time.Hour).Format(time.RFC3339),
				})
			}
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-part", Email: "p@example.com", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: wins,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = func() time.Time { return curNow }
	col := h.s.localSubUsageCollector()
	col.home = t.TempDir()
	col.claudeEnvFn = nil
	col.readClaudeKeychainFn = nil
	col.readCodexKeychainFn = nil
	col.readKeychainMetaFn = nil

	// 1. Establish initial 5H + 7D (7D has empty CheckedAt -> stamped at curNow).
	_ = h.headerStatuses(context.Background(), "claude-opus-4", true)

	// 2. +4h partial refresh (only 5H returned) -> 7D is carried over as stale with explicit markings.
	curNow = curNow.Add(4 * time.Hour)
	partialOnly.Store(true)
	slots4h := h.headerStatuses(context.Background(), "claude-opus-4", true)
	hs4h := slots4h[0].Status
	row4h := findQuotaRow(hs4h, "Claude")
	if row4h == nil || len(row4h.Meters) != 2 {
		t.Fatalf("+4h partial refresh should keep 2 meters, got %+v", row4h)
	}
	if !hasBadge(row4h, "部分缓存") {
		t.Fatalf("+4h partial refresh must mark row with 部分缓存 badge, got %+v", row4h.Badges)
	}
	if !strings.Contains(row4h.Detail, "部分窗口使用缓存") || !strings.Contains(row4h.Detail, "7D 4h 前") {
		t.Fatalf("+4h row detail should explain cached 7D age, got %q", row4h.Detail)
	}
	if !strings.Contains(row4h.Meters[1].Sub, "缓存 4h 前") {
		t.Fatalf("+4h 7D meter should show 缓存 4h 前 in Sub, got %+v", row4h.Meters[1])
	}
	foundStaleItemTip := false
	for _, it := range hs4h.Items {
		if it.Label == "7D" && strings.Contains(it.Tooltip, "缓存 4h 前") {
			foundStaleItemTip = true
		}
	}
	if !foundStaleItemTip {
		t.Fatalf("+4h top-bar 7D item should include 缓存 4h 前 in Tooltip, got %+v", hs4h.Items)
	}
	if !strings.Contains(hs4h.Compact, "部分缓存") || !strings.Contains(hs4h.Subline, "部分缓存") {
		t.Fatalf("+4h mobile compact (%q) and desktop subline (%q) must include 部分缓存", hs4h.Compact, hs4h.Subline)
	}

	// 3. Simulate 28 more hourly 5H-only refreshes (32h total > 24h) -> carried-over 7D must be evicted.
	for i := 0; i < 28; i++ {
		curNow = curNow.Add(1 * time.Hour)
		_ = h.headerStatuses(context.Background(), "claude-opus-4", true)
	}
	slots32h := h.headerStatuses(context.Background(), "claude-opus-4", true)
	row32h := findQuotaRow(slots32h[0].Status, "Claude")
	if row32h == nil || len(row32h.Meters) != 1 || row32h.Meters[0].Label != "5H" {
		t.Fatalf("+32h carried-over 7D must be evicted past 24h, got %+v", row32h)
	}
	if hasBadge(row32h, "部分缓存") {
		t.Fatalf("+32h evicted 7D should clear 部分缓存 badge, got %+v", row32h.Badges)
	}
}

func TestSubUsageHeaderStatusTransientEmptyVsConfirmedEmpty(t *testing.T) {
	h := setupUsageTestHost(t)
	curNow := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	var failInv atomic.Bool
	failInv.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sub-usage/inventory" {
			if failInv.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			writeJSON(w, 200, subUsageInventory{CollectedAt: curNow.Format(time.RFC3339)})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	h.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h.s.usageHub().now = func() time.Time { return curNow }
	col := h.s.localSubUsageCollector()
	col.home = t.TempDir()
	col.claudeEnvFn = nil
	col.readClaudeKeychainFn = nil
	col.readCodexKeychainFn = nil
	col.readKeychainMetaFn = nil

	// Cold start with node inventory failure -> slot.State == "error" so frontend may keep localStorage cache.
	slotsErr := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(slotsErr) != 1 || slotsErr[0].State != "error" {
		t.Fatalf("transient cold-start failure must emit state=error, got %+v", slotsErr)
	}

	// Confirmed healthy empty inventory -> slot.State == "ok" with "用量 · 未检测到订阅" so frontend clears cache.
	curNow = curNow.Add(1 * time.Minute)
	failInv.Store(false)
	slotsEmpty := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(slotsEmpty) != 1 || slotsEmpty[0].State != "ok" || slotsEmpty[0].Status == nil || slotsEmpty[0].Status.Compact != "用量 · 未检测到订阅" {
		t.Fatalf("confirmed empty inventory must emit state=ok empty slot, got %+v", slotsEmpty)
	}
}
