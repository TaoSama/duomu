package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runShellExitErr(t *testing.T, script string) error {
	t.Helper()
	_, err := exec.Command("sh", "-c", script).Output()
	if err == nil {
		t.Fatalf("expected non-nil error for %q", script)
	}
	return err
}

func TestSubUsageDarwinKeychainTrueMissingVsFault(t *testing.T) {
	exit44Clean := runShellExitErr(t, `echo "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain." >&2; exit 44`)
	exit44SearchFault := runShellExitErr(t, `echo "security: SecKeychainSearchCreateFromAttributes: A keychain cannot be found." >&2; echo "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain." >&2; exit 44`)
	exit36 := runShellExitErr(t, `exit 36`)

	if got := darwinKeychainExitState(nil, nil); got != credOK {
		t.Fatalf("nil err = %v, want credOK", got)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil }); got != credMissing {
		t.Fatalf("exit 44 + errSecItemNotFound = %v, want credMissing", got)
	}
	verifyCalled := false
	if got := darwinKeychainExitState(exit44SearchFault, func() (int, error) {
		verifyCalled = true
		return darwinErrSecItemNotFound, nil
	}); got != credFailed || verifyCalled {
		t.Fatalf("exit 44 with search-create stderr = (%v, called=%v), want (credFailed, false)", got, verifyCalled)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return -25308, nil }); got != credFailed {
		t.Fatalf("exit 44 + errSecInteractionNotAllowed = %v, want credFailed", got)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return -25294, nil }); got != credFailed {
		t.Fatalf("exit 44 + errSecNoSuchKeychain = %v, want credFailed", got)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return -25293, nil }); got != credFailed {
		t.Fatalf("exit 44 + errSecAuthFailed = %v, want credFailed", got)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return 0, nil }); got != credFailed {
		t.Fatalf("exit 44 + errSecSuccess (item exists) = %v, want credFailed", got)
	}
	if got := darwinKeychainExitState(exit44Clean, func() (int, error) { return 0, errors.New("osascript timeout") }); got != credFailed {
		t.Fatalf("exit 44 + probe error = %v, want credFailed", got)
	}
	if got := darwinKeychainExitState(exit36, func() (int, error) { return darwinErrSecItemNotFound, nil }); got != credFailed {
		t.Fatalf("exit 36 = %v, want credFailed", got)
	}

	// Clean install with genuine errSecItemNotFound (-25300) must report healthy empty, not fault.
	cleanDir := t.TempDir()
	cleanHome := t.TempDir()
	hClean, closeClean := attachUsageHostWithDB(t, cleanDir)
	defer closeClean()
	cClean := hClean.s.localSubUsageCollector()
	cClean.home = cleanHome
	cClean.claudeEnvFn = nil
	cClean.readClaudeKeychainFn = readLocalKeychainSecret
	cClean.readCodexKeychainFn = readLocalKeychainSecret
	cClean.readKeychainMetaFn = readLocalKeychainMeta
	cClean.readKeychainSecretFn = readLocalKeychainAccountSecret
	cClean.readKeychainSecretStatusFn = func(_ context.Context, _, _ string) ([]byte, subUsageCredState) {
		return nil, darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil })
	}
	cClean.readKeychainMetaStatusFn = func(_ context.Context, _, _ string) (keychainMeta, subUsageCredState) {
		return keychainMeta{}, darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil })
	}
	slotsClean := hClean.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(slotsClean) != 1 || slotsClean[0].State != "ok" || slotsClean[0].Status == nil || slotsClean[0].Status.Compact != "用量 · 未检测到订阅" {
		t.Fatalf("clean install with true errSecItemNotFound must be ok empty, got %+v", slotsClean)
	}

	// Warm account: Keychain fault retains cache & KV; confirmed errSecItemNotFound clears both.
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	t.Setenv("HOME", home)

	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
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
		[]byte(`{"oauthAccount":{"emailAddress":"kc44@example.com","accountUuid":"uuid-kc-44"}}`), 0o600); err != nil {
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

	// mode: 0=ok, 1=fault(exit 44 + -25308), 2=confirmed missing(exit 44 + -25300)
	var kcMode atomic.Int32
	h, closeDB := attachUsageHostWithDB(t, dir)
	defer closeDB()
	col := h.s.localSubUsageCollector()
	col.home = home
	col.claudeEnvFn = nil
	col.now = getNow
	col.client = rewriteHTTPClient(upstream.URL, nil)
	col.readClaudeKeychainFn = readLocalKeychainSecret
	col.readCodexKeychainFn = readLocalKeychainSecret
	col.readKeychainMetaFn = readLocalKeychainMeta
	col.readKeychainSecretFn = readLocalKeychainAccountSecret
	col.readKeychainSecretStatusFn = func(_ context.Context, service, _ string) ([]byte, subUsageCredState) {
		switch kcMode.Load() {
		case 1:
			return nil, darwinKeychainExitState(exit44Clean, func() (int, error) { return -25308, nil })
		case 2:
			return nil, darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil })
		default:
			if strings.HasPrefix(service, "Claude Code-credentials") {
				return []byte(fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-kc44","expiresAt":%d,"subscriptionType":"max","rateLimitTier":"default_claude_max_5x"}}`,
					getNow().Add(4*time.Hour).UnixMilli())), credOK
			}
			return nil, darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil })
		}
	}
	col.readKeychainMetaStatusFn = func(_ context.Context, _, _ string) (keychainMeta, subUsageCredState) {
		if kcMode.Load() == 1 {
			return keychainMeta{}, darwinKeychainExitState(exit44Clean, func() (int, error) { return -25308, nil })
		}
		return keychainMeta{}, darwinKeychainExitState(exit44Clean, func() (int, error) { return darwinErrSecItemNotFound, nil })
	}
	h.s.usageHub().now = getNow

	slots1 := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if row := findQuotaRow(slots1[0].Status, "Claude"); row == nil || len(row.Meters) != 2 {
		t.Fatalf("warm Claude from Keychain should have 5H+7D, got %+v", row)
	}

	col.mu.Lock()
	col.agyKeychain = agyKeychainCacheEntry{set: true, cdat: "c1", mdat: "m1", accountHash: "g-44"}
	col.mu.Unlock()

	// Folded exit 44 fault (-25308): retain Antigravity meta, Claude cache, and SQLite KV.
	advanceNow(10 * time.Minute)
	kcMode.Store(1)
	inv := col.inventory(context.Background())
	for _, prov := range []string{"claude", "codex", "antigravity"} {
		if inv.ProviderErrors[prov] == "" {
			t.Fatalf("folded exit 44 fault must set ProviderErrors[%q], got %+v", prov, inv.ProviderErrors)
		}
	}
	col.mu.Lock()
	agyKept := col.agyKeychain.set && col.agyKeychain.accountHash == "g-44"
	col.mu.Unlock()
	if !agyKept {
		t.Fatal("Keychain fault must not wipe Antigravity metadata cache")
	}
	slots2 := h.headerStatuses(context.Background(), "claude-opus-4", true)
	row2 := findQuotaRow(slots2[0].Status, "Claude")
	if row2 == nil || len(row2.Meters) != 2 || !hasBadge(row2, "缓存") || !strings.Contains(row2.Detail, "本地凭据读取失败") {
		t.Fatalf("Keychain fault must retain cached Claude 5H+7D, got %+v", row2)
	}
	if raw := h.store.kv(usageCacheKVKey); !strings.Contains(raw, subUsageLocalMachineID) {
		t.Fatalf("Keychain fault must retain persisted KV, got %q", raw)
	}

	// Confirmed logout (exit 44 + errSecItemNotFound -25300): clears Claude cache and SQLite KV.
	advanceNow(10 * time.Minute)
	kcMode.Store(2)
	slots3 := h.headerStatuses(context.Background(), "claude-opus-4", true)
	if len(slots3) != 1 || slots3[0].State != "ok" || slots3[0].Status == nil || slots3[0].Status.Compact != "用量 · 未检测到订阅" {
		t.Fatalf("confirmed logout must clear cache and emit ok empty, got %+v", slots3)
	}
	if raw := h.store.kv(usageCacheKVKey); raw != "" {
		t.Fatalf("confirmed logout must delete persisted KV, got %q", raw)
	}
}

func TestSubUsageTimeoutReusingLastSnapPrunesExpiredWindows(t *testing.T) {
	h := setupUsageTestHost(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	uh := h.s.usageHub()
	uh.now = func() time.Time { return now }

	block1 := make(chan struct{})
	expiredWinAt := now.Add(-(24*time.Hour + time.Minute))
	uh.mu.Lock()
	uh.cacheLoaded = true
	uh.inFlight = &subUsageCollection{done: block1}
	uh.lastSnap = &subUsageSnapshot{
		CollectedAt: now.Add(-2 * time.Minute),
		CachedAccounts: []subUsageAccount{{
			Provider: "claude", AccountHash: "c-exp", PlanDisplay: "Pro ($20)", Status: "ok",
			Stale: true, CachedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
			Error: "使用缓存（2h 前）· 用量接口限流，已自动退避",
			Windows: []subUsageWindow{
				{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: expiredWinAt.Format(time.RFC3339)},
			},
		}},
	}
	uh.mu.Unlock()

	cctx1, cancel1 := context.WithCancel(context.Background())
	cancel1()
	slots1 := h.headerStatuses(cctx1, "claude-opus-4", false)
	close(block1)
	if len(slots1) != 1 || slots1[0].State != "error" || slots1[0].Status == nil || slots1[0].Status.Compact != "用量 · 暂不可用" {
		t.Fatalf("expired lastSnap on timeout must emit state=error unavailable, got %+v", slots1)
	}
	if row := findQuotaRow(slots1[0].Status, "Claude"); row != nil {
		t.Fatalf("expired 24h1m 5H window must be dropped from drawer, got %+v", row)
	}

	block2 := make(chan struct{})
	exact24h := now.Add(-24 * time.Hour)
	over24h := now.Add(-(24*time.Hour + time.Second))
	uh.mu.Lock()
	uh.inFlight = &subUsageCollection{done: block2}
	uh.lastSnap = &subUsageSnapshot{
		CollectedAt: now.Add(-2 * time.Minute),
		Machines: []subUsageMachineNode{{
			ID: "node-a", Name: "node-a", Online: true,
			Report: subUsageMachineReport{
				Accounts: []subUsageAccount{{
					Provider: "claude", AccountHash: "c-boundary", PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 20, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: exact24h.Format(time.RFC3339)},
						{Kind: "seven_day", Label: "7D", UsedPercent: 50, ResetsAt: now.Add(72 * time.Hour).Format(time.RFC3339), CheckedAt: over24h.Format(time.RFC3339), Stale: true},
					},
				}},
			},
		}},
	}
	uh.mu.Unlock()

	cctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	slots2 := h.headerStatuses(cctx2, "claude-opus-4", false)
	close(block2)
	if len(slots2) != 1 || slots2[0].State != "ok" {
		t.Fatalf("boundary lastSnap on timeout should stay ok with 5H, got %+v", slots2)
	}
	row2 := findQuotaRow(slots2[0].Status, "Claude")
	if row2 == nil || len(row2.Meters) != 1 || row2.Meters[0].Label != "5H" {
		t.Fatalf("timeout lastSnap must keep exact 24h 5H and prune 24h+1s 7D, got %+v", row2)
	}
}

func TestSubUsagePersistedCacheStripsEmailAndMigratesLegacyDB(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COLLIE_HOME", dir)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	const secretEmail = "alice.secret@example.com"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sub-usage/inventory":
			writeJSON(w, 200, subUsageInventory{
				CollectedAt: now.Format(time.RFC3339),
				Today: tokenDayStats{
					Tokens:     12000,
					ByProvider: map[string]tokenDayStats{"claude": {Tokens: 12000, Requests: 4}},
				},
				Accounts: []subUsageInventoryItem{{
					Provider: "claude", AccountHash: "c-email-1", Email: secretEmail,
					PlanDisplay: "Pro ($20)", TokenValid: true, TokenExpiresAt: now.Add(4 * time.Hour).Format(time.RFC3339),
				}},
			})
		case "/api/sub-usage/probe":
			writeJSON(w, 200, subUsageProbeResult{
				Account: &subUsageAccount{
					Provider: "claude", AccountHash: "c-email-1", Email: secretEmail,
					PlanDisplay: "Pro ($20)", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 15, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h1, close1 := attachUsageHostWithDB(t, dir)
	c1 := h1.s.localSubUsageCollector()
	c1.home = t.TempDir()
	c1.claudeEnvFn = nil
	c1.readClaudeKeychainFn = nil
	c1.readCodexKeychainFn = nil
	c1.readKeychainMetaFn = nil
	h1.s.herdr.attach(&Machine{ID: "node-m", Name: "node-m", Online: true, client: rewriteHTTPClient(srv.URL, nil)})
	h1.s.usageHub().now = func() time.Time { return now }

	// 1. Live view keeps the email in the machine breakdown sublabel.
	slotsLive := h1.headerStatuses(context.Background(), "claude-opus-4", true)
	foundLiveEmail := false
	for _, sec := range slotsLive[0].Status.Sections {
		if sec.Title == "node-m" {
			for _, r := range sec.Rows {
				if r.Sublabel == secretEmail {
					foundLiveEmail = true
				}
			}
		}
	}
	if !foundLiveEmail {
		t.Fatalf("live machine section should still show email sublabel, got %+v", slotsLive[0].Status.Sections)
	}

	// 2. Persisted SQLite subusage_cache_v1 must NOT contain the email.
	rawKV := h1.store.kv(usageCacheKVKey)
	if rawKV == "" || strings.Contains(rawKV, secretEmail) {
		t.Fatalf("persisted subusage_cache_v1 must be non-empty and strip email, got %q", rawKV)
	}
	var parsed persistedSubUsageCache
	if err := json.Unmarshal([]byte(rawKV), &parsed); err != nil {
		t.Fatalf("unmarshal persisted cache: %v", err)
	}

	// 3. Legacy SQLite entry containing Email MUST be migrated on cold offline restart
	// so reading subusage_cache_v1 directly has no email and keeps original SavedAt.
	legacy := parsed
	for k, item := range legacy.Entries {
		item.Account.Email = secretEmail
		legacy.Entries[k] = item
	}
	b, _ := json.Marshal(legacy)
	if err := h1.store.writeKV(usageCacheKVKey, string(b)); err != nil {
		t.Fatal(err)
	}
	close1()

	h2, close2 := attachUsageHostWithDB(t, dir)
	defer close2()
	c2 := h2.s.localSubUsageCollector()
	c2.home = t.TempDir()
	c2.claudeEnvFn = nil
	c2.readClaudeKeychainFn = nil
	c2.readCodexKeychainFn = nil
	c2.readKeychainMetaFn = nil
	h2.s.usageHub().now = func() time.Time { return now.Add(5 * time.Minute) }

	// Offline cold start (node-m is offline): renders cached Claude AND rewrites SQLite without email.
	slotsOffline := h2.headerStatuses(context.Background(), "claude-opus-4", false)
	if row := findQuotaRow(slotsOffline[0].Status, "Claude"); row == nil || !hasBadge(row, "缓存") {
		t.Fatalf("offline cold start should serve cached Claude, got %+v", row)
	}
	migratedRaw := h2.store.kv(usageCacheKVKey)
	if migratedRaw == "" || strings.Contains(migratedRaw, secretEmail) {
		t.Fatalf("legacy SQLite entry must be rewritten without email on cold boot, got %q", migratedRaw)
	}
	var migrated persistedSubUsageCache
	if err := json.Unmarshal([]byte(migratedRaw), &migrated); err != nil {
		t.Fatalf("unmarshal migrated cache: %v", err)
	}
	for k, item := range migrated.Entries {
		if item.Account.Email != "" {
			t.Fatalf("migrated entry %q still has Email=%q", k, item.Account.Email)
		}
		if !item.SavedAt.Equal(now) {
			t.Fatalf("migrated entry %q SavedAt = %v, want original %v", k, item.SavedAt, now)
		}
	}
}

func TestSubUsageCodexPartialStaleMonthlyWindowText(t *testing.T) {
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	kind, monthLabel := codexWindowKindLabel(30 * 86400)
	if kind != "monthly" || monthLabel != "月" {
		t.Fatalf("codexWindowKindLabel(30d) = (%q, %q), want (monthly, 月)", kind, monthLabel)
	}
	snap := subUsageSnapshot{
		CollectedAt: now,
		Machines: []subUsageMachineNode{{
			ID: "node-c", Name: "node-c", Online: true,
			Report: subUsageMachineReport{
				Accounts: []subUsageAccount{{
					Provider: "codex", AccountHash: "x-month", PlanDisplay: "Pro", Status: "ok",
					Windows: []subUsageWindow{
						{Kind: "five_hour", Label: "5H", UsedPercent: 15, ResetsAt: now.Add(3 * time.Hour).Format(time.RFC3339), CheckedAt: now.Format(time.RFC3339)},
						{Kind: kind, Label: monthLabel, UsedPercent: 40, ResetsAt: now.Add(240 * time.Hour).Format(time.RFC3339), CheckedAt: now.Add(-4 * time.Hour).Format(time.RFC3339), Stale: true},
					},
				}},
			},
		}},
	}
	hs := buildSubUsageHeaderStatus(snap, subUsageConfig{PercentMode: "remaining", DedupeAccounts: true}, "gpt-5.4", now)
	row := findQuotaRow(&hs, "Codex")
	if row == nil || row.Detail != "部分窗口使用缓存（月 4h 前）" {
		t.Fatalf("Codex partial monthly detail = %+v, want 部分窗口使用缓存（月 4h 前）", row)
	}
}
