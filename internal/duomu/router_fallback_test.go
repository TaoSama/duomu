package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRouterQuotaDiagnostics(t *testing.T) {
	for raw, want := range map[string]routerQuotaVerdict{
		"API Error: 429 20 requests per minute":        quotaNone,
		"API Error: 429; try again in 15s":             quotaNone,
		"API Error: 403 insufficient_quota":            quotaNone,
		"HTTP 503 quota exhausted":                     quotaNone,
		"API Error: request timed out":                 quotaNone,
		"API Error: location is not supported":         quotaNone,
		"API Error: 429 account pool exhausted":        quotaPoolExhausted,
		"暂无可用账号":                                       quotaPoolExhausted,
		"HTTP 429 该会话绑定的账号暂不可用":                        quotaSingleAccount,
		"HTTP 409 不允许切换账号":                             quotaSingleAccount,
		"API Error: weekly limit, resets in 2d 5h":     quotaSingleAccount,
		"API Error: 429 quota exceeded, TPM threshold": quotaSingleAccount,
	} {
		if got := classifyRouterQuotaError(raw); got != want {
			t.Errorf("%q: got %d want %d", raw, got, want)
		}
	}
}

func TestRouterQuotaResetHintAndLadder(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local)
	for raw, want := range map[string]time.Time{
		"resets in 2d 5h":                     now.Add(53 * time.Hour),
		"resets in 3h15m":                     now.Add(3*time.Hour + 15*time.Minute),
		"可于 11:02 UTC (in 3h15m)":             now.Add(3*time.Hour + 15*time.Minute),
		"3 天后重置":                              now.Add(72 * time.Hour),
		"resets at 2026-12-24T08:00:00+08:00": time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		"12月24日 08:00":                        time.Date(2026, 12, 24, 8, 0, 0, 0, time.Local),
		"明日 09:00":                            time.Date(2026, 12, 22, 9, 0, 0, 0, time.Local),
		"resets at 09:00":                     time.Date(2026, 12, 22, 9, 0, 0, 0, time.Local),
		"resets at 09:00 CST":                 {},
		"resets at 01/02 09:00":               {},
	} {
		got, hint := extractQuotaResetHint(raw, now)
		if !got.Equal(want) || hint == "" {
			t.Errorf("%q: got %v %q want %v and a hint", raw, got, hint, want)
		}
	}
	policy := defaultRouterFailoverPolicy()
	if got := routerCooldownDuration(policy, now, now.Add(168*time.Hour-time.Minute), 0); got != 168*time.Hour {
		t.Errorf("168h cap after skew buffer: %s", got)
	}
	for i, want := range []time.Duration{15 * time.Minute, time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if got := routerCooldownDuration(policy, now, time.Time{}, i); got != want {
			t.Errorf("ladder step %d: got %s want %s", i, got, want)
		}
	}
	for _, base := range []int{15, 30, 60} {
		policy.BaseCooldownMinutes = base
		var previous time.Duration
		for i := 0; i < 8; i++ {
			delay := routerCooldownDuration(policy, now, time.Time{}, i)
			if delay > 24*time.Hour || (previous < 24*time.Hour && delay <= previous) {
				t.Fatalf("base=%d step=%d regressed from %s to %s", base, i, previous, delay)
			}
			previous = delay
		}
	}
}

func TestRouterFailoverSettingsRetryWhitelist(t *testing.T) {
	for _, where := range []string{"primary", "spare"} {
		for _, mode := range []RouterAccountMode{RouterAccountSingle, RouterAccountPool} {
			for _, retries := range []int{-2, -1, 0, 1, 2, 3, 4, 5} {
				t.Run(fmt.Sprintf("%s/%s/%d", where, mode, retries), func(t *testing.T) {
					sp := newRouterTestSuper(t, newFakeHerdr(t))
					t.Cleanup(sp.routerFilesWG.Wait)
					st := cloneSettings(sp.st.Settings)
					st.RouterFailover.Enabled = true
					if where == "primary" {
						st.RouterFailover.PrimaryAccountMode, st.RouterFailover.PrimarySameAliasRetries = mode, retries
					} else {
						st.RouterFailover.Chain = []RouterFallbackTarget{{
							ID: "spare", Enabled: true, Kind: "claude", Alias: "reserve", Model: "old-model",
							Args: []string{"--verbose"}, AccountMode: mode, SameAliasMaxRetries: retries,
						}}
					}
					payload, err := json.Marshal(map[string]any{"settings": st})
					must(t, err)
					raw := string(payload)
					if mode == RouterAccountPool && retries == 0 {
						if where == "primary" {
							raw = strings.Replace(raw, `"primary_account_mode":"pool"`, `"primary_account_mode":"pool","primary_same_alias_retries":0`, 1)
						} else {
							raw = strings.Replace(raw, `"account_mode":"pool"`, `"account_mode":"pool","same_alias_max_retries":0`, 1)
						}
					}
					res := httptest.NewRecorder()
					sp.s.superSaveSettings(res, httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(raw)))
					want := http.StatusBadRequest
					if (mode == RouterAccountSingle && retries == 0) ||
						(mode == RouterAccountPool && (retries == -1 || retries >= 1 && retries <= 3)) {
						want = http.StatusOK
					}
					if res.Code != want {
						t.Fatalf("settings %d want %d: %s", res.Code, want, res.Body.String())
					}
					if want == http.StatusOK && where == "spare" {
						got := sp.st.Settings.RouterFailover.Chain[0]
						if got.Model != "" || len(got.Args) != 0 {
							t.Fatalf("alias retained direct launch args: %+v", got)
						}
					}
				})
			}
		}
	}
}

func TestRouterFallbackUnlimitedHealthyAndStormBoundary(t *testing.T) {
	now := time.Now()
	target := routerTargetRef{Kind: "codex", Alias: "pool", AccountMode: RouterAccountPool, SameAliasMaxRetries: -1}
	var rt routerFallbackRuntime
	for i := 0; i < 12; i++ {
		rt.SameAliasSessionHealthy = true
		wait, reason := rt.recordSameAlias(now.Add(time.Duration(i)*time.Minute), target, quotaSingleAccount, nil)
		if wait != 15*time.Second || reason != "" {
			t.Fatalf("healthy rotation %d: wait=%s reason=%q", i+1, wait, reason)
		}
	}
	if rt.SameAliasTotalRotations != 12 || rt.SameAliasConsecutiveFails != 0 || len(rt.RecentTransitions) != 0 {
		t.Fatalf("healthy rotations polluted failure state: %+v", rt)
	}
	rt.RecentTransitions = append(rt.RecentTransitions, routerTransitionStamp{now, fallbackCrossSlot})
	for i, want := range []time.Duration{15, 15, 30, 60} {
		wait, reason := rt.recordSameAlias(now, target, quotaSingleAccount, nil)
		if reason != "" || wait != want*time.Second || rt.SameAliasConsecutiveFails != i+1 {
			t.Fatalf("instant failure %d: wait=%s reason=%q state=%+v", i+1, wait, reason, rt)
		}
	}
	wait, reason := rt.recordSameAlias(now, target, quotaSingleAccount, nil)
	if wait != 0 || reason != "same_alias_storm_cap" || rt.SameAliasConsecutiveFails != 5 || len(rt.RecentTransitions) != 5 || !rt.canAutoTransitionLocked(now) {
		t.Fatalf("fifth failure wait=%s reason=%q state=%+v", wait, reason, rt)
	}
	rt.RecentTransitions = append(rt.RecentTransitions, routerTransitionStamp{now, fallbackCrossSlot})
	if rt.canAutoTransitionLocked(now) || !rt.canAutoTransitionLocked(now.Add(time.Hour)) {
		t.Fatal("hourly cutoff did not apply exclusively to the sliding window")
	}
}

func TestRouterFallbackFiniteRetryAndAccountEvidence(t *testing.T) {
	now := time.Now()
	for _, maxRetries := range []int{1, 2, 3} {
		target := routerTargetRef{Kind: "claude", Alias: "pool", AccountMode: RouterAccountPool, SameAliasMaxRetries: maxRetries}
		var rt routerFallbackRuntime
		for i := 0; i < maxRetries; i++ {
			if wait, reason := rt.recordSameAlias(now, target, quotaSingleAccount, nil); wait == 0 || reason != "" {
				t.Fatalf("retry %d/%d: %s %q", i+1, maxRetries, wait, reason)
			}
		}
		if _, reason := rt.recordSameAlias(now, target, quotaSingleAccount, nil); reason != "same_alias_cap_reached" {
			t.Fatalf("finite retries=%d reason=%q", maxRetries, reason)
		}
		rt.SameAliasSessionHealthy = true
		if wait, reason := rt.recordSameAlias(now.Add(2*time.Minute), target, quotaSingleAccount, nil); reason != "" || wait == 0 || rt.SameAliasAttempts != 1 {
			t.Fatalf("stable healthy round did not reset finite retries: %v %q %+v", wait, reason, rt)
		}
	}
	old := &confirmedAccountEvidence{Machine: "node", EndpointProvider: "proxy", SessionID: "first", PoolKey: "claude", AccountHash: "verified"}
	target := routerTargetRef{Kind: "claude", Alias: "pool", AccountMode: RouterAccountPool, SameAliasMaxRetries: -1}
	next := *old
	rt := routerFallbackRuntime{LastConfirmedAccount: old}
	if _, reason := rt.recordSameAlias(now, target, quotaSingleAccount, &next); reason != "" {
		t.Fatalf("same session does not prove account reallocation: %s", reason)
	}
	another := next
	another.SessionID = "second"
	if _, reason := rt.recordSameAlias(now, target, quotaSingleAccount, &another); reason != "same_account_repeat" {
		t.Fatalf("verified repeat reason=%q", reason)
	}
	if _, reason := rt.recordSameAlias(now, target, quotaPoolExhausted, nil); reason != "pool_exhausted" {
		t.Fatalf("whole pool reason=%q", reason)
	}
}

func TestRouterFallbackColdPlanSurvivesReloadAndProtectsQueuedTurn(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	policy := defaultRouterFailoverPolicy()
	policy.Enabled = true
	policy.Chain = []RouterFallbackTarget{{ID: "reserve", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle}}
	sp.st.Settings.RouterFailover = policy
	original := queueRouterChat(t, sp, "pending human request")
	sp.routerTurn = &routerTurn{Pane: "old", Triggers: []string{"previous"}, Rejected: []string{original.ID}}
	if !sp.handleRouterQuotaLocked("old", "before", "API Error: 429 weekly limit, resets in 2d 5h", []*Trigger{original}) {
		t.Fatal("hard quota rejection not intercepted")
	}
	first := sp.routerFallback
	if first.Phase != fallbackSwitching || first.Intent == nil || first.Intent.TargetSlotID != "reserve" || first.PendingTail == nil {
		t.Fatalf("expected planned switch to reserve: %+v", first)
	}
	primary := primaryRouterTarget(sp.st.Settings)
	if next := first.Cooldowns[primary.key()].CooldownEnd; !next.Equal(now.Add(53*time.Hour + 2*time.Minute)) {
		t.Fatalf("cooldown end = %s", next)
	}
	sp.routerFallback, sp.routerTurn = routerFallbackRuntime{}, nil
	must(t, sp.loadRouterFallback())
	must(t, sp.loadRouterTurn())
	if sp.routerFallback.SwitchGen != first.SwitchGen || sp.routerFallback.Intent.OldSession != "before" ||
		sp.routerFallback.HubInstanceID != first.HubInstanceID || !sp.routerFallbackBlocksDelivery() ||
		sp.routerTurn == nil || len(sp.routerTurn.Rejected) > 0 || original.Status != "queued" {
		t.Fatalf("reload fallback=%+v turn=%+v trigger=%+v", sp.routerFallback, sp.routerTurn, original)
	}
}

func TestRouterFallbackExhaustionBlocksDemandAndDream(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Settings.RouterFailover.Enabled = true
	original := queueRouterChat(t, sp, "keep pending")
	if !sp.handleRouterQuotaLocked("", "", "API Error: 429 account pool exhausted", []*Trigger{original}) ||
		!sp.isFallbackExhaustedLocked() || !sp.routerFallbackBlocksDelivery() {
		t.Fatalf("expected exhausted gate: %+v", sp.routerFallback)
	}
	if err := sp.StartDream(t.Context(), "manual"); err == nil || !strings.Contains(err.Error(), "通道已耗尽") {
		t.Fatalf("manual Dream gate: %v", err)
	}
	sp.tick(t.Context())
	if original.Status != "queued" || sp.routerLaunching || sp.routerFallback.RecoveryEntryID == "" {
		t.Fatalf("exhausted tick altered waiting work: %+v / %+v", original, sp.routerFallback)
	}
}
