package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const cooldownTestQuota = "API Error: 429 quota exceeded"

// The main assistant, dispatches and small models each keep their own state
// and share one backoff.
func TestFailoverCooldownsShareOneLadder(t *testing.T) {
	type channel struct {
		fail    func(raw string) time.Duration
		succeed func()
	}
	open := map[string]func(t *testing.T, now *time.Time, base int) channel{
		"main assistant": func(t *testing.T, now *time.Time, base int) channel {
			sp := newRouterTestSuper(t, newFakeHerdr(t))
			sp.nowFn = func() time.Time { return *now }
			sp.st.Settings.RouterFailover.Enabled = true
			sp.st.Settings.RouterFailover.BaseCooldownMinutes = base
			target := sp.currentRouterTargetLocked()
			rt := &sp.routerFallback
			rt.Primary = target
			return channel{
				fail: func(raw string) time.Duration {
					sp.setRouterCooldownLocked(rt, target, *now, "quota", raw, nil)
					return rt.Cooldowns[target.key()].CooldownEnd.Sub(*now)
				},
				succeed: func() { *rt = *sp.healthyRouterFallbackLocked() },
			}
		},
		"dispatch": func(t *testing.T, now *time.Time, base int) channel {
			sp := newCooldownDispatchTest(t, now)
			sp.st.Settings.DispatchFailover.BaseCooldownMinutes = base
			w := &Worker{Name: "worker", Kind: "claude"}
			return channel{
				fail: func(raw string) time.Duration {
					sp.recordDispatchQuotaCooldownLocked(workerTargetRef(w), raw)
					return sp.dispatchFailover.Cooldowns[workerTargetRef(w).key()].CooldownEnd.Sub(*now)
				},
				succeed: func() { sp.recordDispatchSuccessLocked(w) },
			}
		},
		"small model": func(t *testing.T, now *time.Time, base int) channel {
			_, h, _ := newExtTestHub(t)
			sm := h.smallModel
			sm.failoverNow = func() time.Time { return *now }
			sm.failoverPolicy.BaseCooldownMinutes = base
			return channel{
				fail: func(raw string) time.Duration {
					failure := &smallModelCallError{httpStatus: 429, message: raw}
					if reset, _ := extractQuotaResetHint(raw, *now); !reset.IsZero() {
						failure.retryAfter = reset.Sub(*now) + 2*time.Minute
					}
					entry, _ := sm.recordTargetFailure("p1", "m1", "sk-1", "", failure)
					return entry.CooldownDuration
				},
				succeed: func() { sm.recordPrimarySuccess("p1", "m1") },
			}
		},
	}
	for name, start := range open {
		for base, want := range map[int][]int{
			5:  {5, 5, 10, 10, 20, 20, 20},
			15: {15, 15, 30, 30, 60, 60, 60},
			60: {60, 60, 60, 60, 60, 60, 60},
		} {
			t.Run(fmt.Sprintf("%s/%dm", name, base), func(t *testing.T) {
				now := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
				ch := start(t, &now, base)
				fails := func(when string, raw string, want time.Duration) {
					t.Helper()
					got := ch.fail(raw)
					if got != want {
						t.Fatalf("%s cooled for %v, want %v", when, got, want)
					}
					now = now.Add(got)
				}
				for i, m := range want {
					fails(fmt.Sprintf("failure %d", i+1), cooldownTestQuota, time.Duration(m)*time.Minute)
				}
				fails("a reset in 3h", cooldownTestQuota+", resets in 3h", 3*time.Hour+2*time.Minute)
				if name != "small model" { // capped at a day there
					fails("a reset in 3 days", cooldownTestQuota+", resets in 3d", 72*time.Hour+2*time.Minute)
				}
				ch.succeed()
				for i, m := range want[:3] {
					fails(fmt.Sprintf("failure %d after a success", i+1), cooldownTestQuota, time.Duration(m)*time.Minute)
				}
			})
		}
	}
}

func newCooldownDispatchTest(t *testing.T, now *time.Time) *Super {
	t.Helper()
	sp, _, _ := newConvRetryTestEnvWithHerdr(t, &Herdr{
		local:  &Machine{Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{},
	})
	sp.nowFn = func() time.Time { return *now }
	seedDispatchFailover(sp, []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "codex", Alias: "cxm"}})
	return sp
}

// Cooldowns saved under the former ladder ran up to a day. Loading them caps
// them like any other, unless the error named the time.
func TestFailoverLoadCapsOldCooldowns(t *testing.T) {
	now := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, tc := range map[string]struct {
		saved routerCooldownEntry
		want  time.Duration
	}{
		"a day, just failed":        {routerCooldownEntry{ExhaustedAt: ago(10 * time.Minute), CooldownEnd: now.Add(23 * time.Hour), CooldownSource: "backoff_ladder"}, 50 * time.Minute},
		"a day, failed 2h ago":      {routerCooldownEntry{ExhaustedAt: ago(2 * time.Hour), CooldownEnd: now.Add(22 * time.Hour), CooldownSource: "backoff_ladder"}, -time.Hour},
		"a day, checked again":      {routerCooldownEntry{ExhaustedAt: ago(9 * time.Hour), LastProbeAt: ago(20 * time.Minute), LastProbeResult: probeLimited, CooldownEnd: now.Add(23 * time.Hour), CooldownSource: "backoff_ladder"}, 40 * time.Minute},
		"a day, clock went back 2h": {routerCooldownEntry{ExhaustedAt: ago(-2 * time.Hour), CooldownEnd: now.Add(26 * time.Hour), CooldownSource: "backoff_ladder"}, time.Hour},
		"30m is within the cap":     {routerCooldownEntry{ExhaustedAt: ago(10 * time.Minute), CooldownEnd: now.Add(20 * time.Minute), CooldownSource: "backoff_ladder"}, 20 * time.Minute},
		"3 days named by the error": {routerCooldownEntry{ExhaustedAt: ago(10 * time.Minute), CooldownEnd: now.Add(72 * time.Hour), CooldownSource: "error_reset_at"}, 72 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			sp := newCooldownDispatchTest(t, &now)
			target := primaryDispatchTarget(sp.st.Settings)
			key := target.key()
			tc.saved.Key, tc.saved.ConsecutiveExhaustions = key, 40
			saved := map[string]routerCooldownEntry{key: tc.saved}
			if err := sp.commitDispatchFailoverLocked(dispatchFailoverRuntime{Cooldowns: saved}); err != nil {
				t.Fatal(err)
			}
			if err := sp.commitRouterFallbackLocked(routerFallbackRuntime{HubInstanceID: "01234567", Cooldowns: saved}); err != nil {
				t.Fatal(err)
			}
			sp.dispatchFailover, sp.routerFallback = dispatchFailoverRuntime{}, routerFallbackRuntime{}
			if err := errors.Join(sp.loadDispatchFailover(), sp.loadRouterFallback()); err != nil {
				t.Fatal(err)
			}
			for channel, got := range map[string]routerCooldownEntry{
				"dispatch": sp.dispatchFailover.Cooldowns[key], "main assistant": sp.routerFallback.Cooldowns[key],
			} {
				if left := got.CooldownEnd.Sub(now); left != tc.want || got.ConsecutiveExhaustions != 40 {
					t.Errorf("%s: %v left after %d failures, want %v", channel, left, got.ConsecutiveExhaustions, tc.want)
				}
			}
			later := sp.dispatchFailover.Cooldowns[key].CooldownEnd.Add(time.Minute)
			if later.Before(now) {
				later = now
			}
			if err := sp.recordDispatchCooldownLocked(target, later, "quota", cooldownTestQuota); err != nil {
				t.Fatal(err)
			}
			if got := sp.dispatchFailover.Cooldowns[key].CooldownEnd.Sub(later); got != time.Hour {
				t.Errorf("the next failure cooled for %v, want 1h", got)
			}
		})
	}
}

// Sessions sharing an account run out of quota together, and a check may still
// find the limit: one cooldown is one step, however many failures it sees.
func TestFailoverCooldownStepsOncePerCooldown(t *testing.T) {
	now := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	limited := routerQuotaProbe{Status: probeLimited}
	type channel struct {
		sp          *Super
		fail, check func(t *testing.T, raw string)
		entry       func() routerCooldownEntry
	}
	open := map[string]func(t *testing.T) channel{
		"dispatch": func(t *testing.T) channel {
			sp := newCooldownDispatchTest(t, &now)
			target := primaryDispatchTarget(sp.st.Settings)
			return channel{
				sp:   sp,
				fail: func(_ *testing.T, raw string) { sp.recordDispatchQuotaCooldownLocked(target, raw) },
				check: func(t *testing.T, raw string) {
					result := limited
					if result.ResetAt, _ = extractQuotaResetHint(raw, now); !result.ResetAt.IsZero() {
						result.Source = "error_reset_at"
					}
					if err := sp.recordDispatchProbeResultsLocked([]routerTargetRef{target}, []routerQuotaProbe{result}, nil, now, now); err != nil {
						t.Error(err)
					}
				},
				entry: func() routerCooldownEntry { return sp.dispatchFailover.Cooldowns[target.key()] },
			}
		},
		"main assistant": func(t *testing.T) channel {
			sp, _, _ := newRouterProbeTest(t, fallbackActive, true)
			sp.nowFn = func() time.Time { return now }
			rt := &sp.routerFallback
			target := rt.Primary
			return channel{
				sp:   sp,
				fail: func(_ *testing.T, raw string) { sp.setRouterCooldownLocked(rt, target, now, "quota", raw, nil) },
				check: func(t *testing.T, raw string) {
					result := limited
					if result.ResetAt, _ = extractQuotaResetHint(raw, now); !result.ResetAt.IsZero() {
						result.Source = "error_reset_at"
					}
					snap, _, err := sp.routerProbeSnapshotLocked()
					if err == nil {
						_, err = sp.commitRouterPrimaryProbeLocked(routerProbeOnly, snap, result, false)
					}
					if err != nil {
						t.Error(err)
					}
				},
				entry: func() routerCooldownEntry { return rt.Cooldowns[target.key()] },
			}
		},
	}
	for name, start := range open {
		t.Run(name, func(t *testing.T) {
			now = time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
			ch := start(t)
			want := func(when string, streak int, left time.Duration) {
				t.Helper()
				if got := ch.entry(); got.ConsecutiveExhaustions != streak || got.CooldownEnd.Sub(now) != left {
					t.Fatalf("%s: step %d, %v left; want step %d, %v", when, got.ConsecutiveExhaustions, got.CooldownEnd.Sub(now), streak, left)
				}
			}
			for i, minutes := range []time.Duration{15, 15, 30} {
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() {
						ch.sp.mu.Lock()
						defer ch.sp.mu.Unlock()
						ch.fail(t, cooldownTestQuota)
					})
				}
				wg.Wait()
				want("8 at once", i+1, minutes*time.Minute)
				now = now.Add(5 * time.Minute)
				ch.fail(t, cooldownTestQuota)
				ch.check(t, "")
				want("a straggler and a check", i+1, (minutes-5)*time.Minute)
				now = ch.entry().CooldownEnd
			}
			ch.check(t, "")
			want("a check after the cooldown", 4, 30*time.Minute)
			ch.check(t, "resets in 3h")
			want("a check that names a later time", 4, 3*time.Hour+2*time.Minute)
			ch.fail(t, cooldownTestQuota+", resets in 1h")
			ch.fail(t, cooldownTestQuota)
			want("failures that name nothing later", 4, 3*time.Hour+2*time.Minute)
			ch.fail(t, cooldownTestQuota+", resets in 5h")
			want("a failure that names a later time", 4, 5*time.Hour+2*time.Minute)
			if got := ch.entry().CooldownSource; got != "error_reset_at" {
				t.Fatalf("source = %q, want the named time", got)
			}
		})
	}
}

// Only a turn whose log states a normal end, on a rested channel, starts its
// ladder over.
func TestDispatchSuccessStartsLadderOver(t *testing.T) {
	const codexDone = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1","last_agent_message":"finished"}}` + "\n"
	for _, tc := range []struct {
		name, end string
		due       time.Duration
		want      int
	}{
		{"finished", codexAssistantLine("finished") + codexDone, -time.Minute, 0},
		{"finished while the channel cools", codexAssistantLine("finished") + codexDone, time.Hour, 5},
		{"interrupted without a word", codexTurnAborted, -time.Minute, 5},
		{"interrupted after progress", codexAssistantLine("still looking") + codexTurnAborted, -time.Minute, 5},
		{"failed after progress", codexAssistantLine("still looking") + codexTurnFailed, -time.Minute, 5},
		{"ended without a word", codexTurnEnded, -time.Minute, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &Worker{Name: "worker-open", Thread: mainThread, Status: "idle"}
			sp, _, write := openTurnWorker(t, w)
			sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "t7", Status: "delivered", Targets: []string{w.Name}, Thread: mainThread})
			key := workerTargetRef(w).key()
			sp.dispatchFailover.Cooldowns = map[string]routerCooldownEntry{key: {Key: key, CooldownEnd: sp.now().Add(tc.due), ConsecutiveExhaustions: 5}}
			write(emptyTurnRollout + askedLine(t, "codex", "t7") + tc.end)
			sp.workerSettled(t.Context(), w, false)
			if got := sp.dispatchFailover.Cooldowns[key].ConsecutiveExhaustions; got != tc.want {
				t.Fatalf("%d failures counted afterwards, want %d", got, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		kind, end string
		want      int
	}{
		"Claude finished":                 {"claude", claudeSaid(`"end_turn"`, "finished") + claudeTurnTime, 0},
		"Claude interrupted":              {"claude", claudeSaid(`"tool_use"`, "still looking") + `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}` + "\n", 5},
		"Antigravity finished":            {"agy", ended("agy", "finished"), 0},
		"Antigravity stopped with a tool": {"agy", agySaid("RUNNING", "", "still looking"), 5},
		"Antigravity without a word":      {"agy", "", 5},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSettleFixture(t, tc.kind, false)
			f.w.Conv, f.w.ConvTrigger, f.w.Thread = "", "", mainThread
			f.sp.st.Triggers = append(f.sp.st.Triggers, &Trigger{ID: "t7", Status: "delivered", Targets: []string{f.w.Name}, Thread: mainThread})
			key := workerTargetRef(f.w).key()
			f.sp.dispatchFailover.Cooldowns = map[string]routerCooldownEntry{key: {Key: key, ConsecutiveExhaustions: 5}}
			f.write(askedLine(t, tc.kind, "t7") + tc.end)
			f.sp.workerSettled(t.Context(), f.w, false)
			if got := f.sp.dispatchFailover.Cooldowns[key].ConsecutiveExhaustions; got != tc.want {
				t.Fatalf("%d failures counted afterwards, want %d", got, tc.want)
			}
		})
	}
}

// A provider may name the time in its error text alone.
func TestSmallModelWaitsForTheTimeInTheError(t *testing.T) {
	now := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		header, body string
		want         time.Duration
	}{
		"in the message":            {"", `{"error":{"message":"You exceeded your quota, resets in 3h"}}`, 3 * time.Hour},
		"try again":                 {"", `{"error":{"message":"Rate limited, please try again in 20m"}}`, 20 * time.Minute},
		"plain text":                {"", "quota exceeded, resets in 2h", 2 * time.Hour},
		"in Chinese":                {"", `{"error":{"message":"额度不足，2小时后重置"}}`, 2 * time.Hour},
		"retry in":                  {"", `{"error":{"message":"Quota exceeded.\nPlease retry in 10h53m20.5s."}}`, 10*time.Hour + 53*time.Minute + 20*time.Second + 500*time.Millisecond},
		"retry in under a minute":   {"", `{"error":{"message":"Please retry in 34.07s."}}`, time.Minute},
		"past the cap":              {"", `{"error":{"message":"resets in 3d"}}`, 24 * time.Hour},
		"the header goes first":     {"600", `{"error":{"message":"resets in 3h"}}`, 10 * time.Minute},
		"neither: the ladder's 15m": {"", `{"error":{"message":"quota exceeded"}}`, 15 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				http.Error(w, tc.body, http.StatusTooManyRequests)
			}))
			defer upstream.Close()
			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			sm.failoverNow = func() time.Time { return now }
			p, err := sm.upsertProvider(SmallModelUpsert{Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: upstream.URL + "/v1", Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := sm.probePrimary(t.Context(), p.ID, "m1", nil, false)
			if err != nil || got.CooldownEnd.Sub(now) != tc.want {
				t.Fatalf("cooled for %v (%v), want %v", got.CooldownEnd.Sub(now), err, tc.want)
			}
		})
	}
}

// A relay answered 502 and quoted its upstream. The channels rest until the
// date in it, untouched, and take the ladder when the date is past or absurd.
func TestFailoverWaitsForTheDateAnUpstreamNamed(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 52, 0, 0, time.UTC)
	const quota = "status code: 429, message: You have exceeded the monthly usage quota. It will reset at "
	for name, tc := range map[string]struct {
		date   string
		want   time.Duration
		ladder bool
	}{
		"midnight, with a T": {"2027-01-01T00:00:00+0800", 7*time.Hour + 8*time.Minute, false},
		"midnight":           {"2027-01-01 00:00:00 +0800 CST", 7*time.Hour + 8*time.Minute, false},
		"past":               {"2026-12-01 00:00:00 +0800 CST", 15 * time.Minute, true},
		"over 35 days out":   {"2027-02-05 00:00:00 +0800 CST", 15 * time.Minute, true},
	} {
		for _, relay := range []string{"", "unexpected status 502 Bad Gateway: ", "API Error: 502 "} {
			t.Run(name+"/"+relay, func(t *testing.T) {
				raw, padded := relay+quota+tc.date, tc.want
				if !tc.ladder {
					padded += 2 * time.Minute // what the main assistant and dispatches add
				}
				main, _, pane := newRouterProbeTest(t, fallbackActive, true)
				clock := now
				main.nowFn = func() time.Time { return clock }
				main.st.Settings.RouterFailover.AutoRestore = true
				rt := &main.routerFallback
				rt.Active, rt.Phase = false, "" // on the primary
				key := main.currentRouterTargetLocked().key()
				main.handleRouterQuotaLocked(pane, "running-session", raw, nil)
				if got := rt.Cooldowns[key].CooldownEnd.Sub(now); got != padded || rt.Phase != fallbackExhausted {
					t.Errorf("main assistant cooled for %v in phase %s, want %v", got, rt.Phase, padded)
				}
				for clock.Before(now.Add(24*time.Hour)) && main.routerPrimaryProbeAllowedLocked(routerProbeAutomatic, liveAgent{}, clock) != nil {
					clock = clock.Add(time.Minute)
				}
				if first := clock.Sub(now); first != padded {
					t.Errorf("main assistant checked its primary after %v, want %v", first, padded)
				}
				dispatch := newCooldownDispatchTest(t, &now)
				target := primaryDispatchTarget(dispatch.st.Settings)
				dispatch.recordDispatchQuotaCooldownLocked(target, raw)
				if got := dispatch.dispatchFailover.Cooldowns[target.key()].CooldownEnd.Sub(now); got != padded {
					t.Errorf("dispatch cooled for %v, want %v", got, padded)
				}
				want := tc.want
				if tc.ladder {
					want = 0 // nothing to follow
				}
				if got := smallModelErrorWait("", []byte(raw), now); got != want {
					t.Errorf("a small model would wait %v, want %v", got, want)
				}
			})
		}
	}
}

// gatewayQuotaBody is what a gateway answered, with HTTP 502. Only error.raw
// names the time.
const gatewayQuotaBody = `{"error":{"code":502,"message":"[upstream error] You have exceeded your usage quota for this period. (agent_plan_request_id: 0217987002517149d5df209348e3631331560e6d6f11409a51949)","raw":"{\"code\":4060,\"error\":\"Code 4060: error, status code: 429, message: You have exceeded the monthly usage quota. It will reset at 2027-01-01 00:00:00 +0800 CST. We recommend upgrading your plan for more quota, or waiting for the reset. Request id: 0217987002517149d5df209348e3631331560e6d6f11409a51949\",\"message\":\"You have exceeded your usage quota for this period. (agent_plan_request_id: 0217987002517149d5df209348e3631331560e6d6f11409a51949)\",\"extra\":null,\"model_call_chain\":[{\"provider_model_name\":\"deepseek-v4.1-flash-1214\",\"error\":\"Code 4060: error, status code: 429, message: You have exceeded the monthly usage quota. It will reset at 2027-01-01 00:00:00 +0800 CST. We recommend upgrading your plan for more quota, or waiting for the reset. Request id: 0217987002517149d5df209348e3631331560e6d6f11409a51949\",\"error_stage\":\"connect\",\"timestamp\":1798700251751}]}","type":"upstream_error"}}`

// A gateway may say one thing in error.message and quote its upstream in
// error.raw. The date there counts, and the quota it names.
func TestSmallModelReadsTheUpstreamErrorAGatewayQuotes(t *testing.T) {
	const midnight = 7*time.Hour + 8*time.Minute
	const upstream = "status code: 429, message: quota exceeded: You have exceeded the monthly usage quota. It will reset at 2027-01-01 00:00:00 +0800 CST"
	outer := "upstream request failed" + strings.Repeat(", see the gateway log", 15) // past what a notice shows
	body := func(message string, raw any) string {
		b, err := json.Marshal(map[string]any{"error": map[string]any{"message": message, "type": "upstream_error", "raw": raw}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for name, tc := range map[string]struct {
		body   string
		want   time.Duration
		reason string
	}{
		"as a gateway sent it":        {gatewayQuotaBody, midnight, ""},
		"text":                        {body(outer, upstream), midnight, "quota"},
		"JSON in text":                {body(outer, `{"error":{"message":"`+upstream+`"}}`), midnight, "quota"},
		"an object":                   {body(outer, map[string]any{"error": map[string]any{"message": upstream}}), midnight, "quota"},
		"no message":                  {body("", upstream), midnight, "quota"},
		"the message goes first":      {body("Please try again in 20m", upstream), 20 * time.Minute, "quota"},
		"neither: the ladder's 15m":   {body(outer, "connection refused"), 15 * time.Minute, "rate_limit"},
		"a past date: the ladder too": {body(outer, "resets at 2026-12-01 00:00:00 +0800 CST"), 15 * time.Minute, "rate_limit"},
	} {
		t.Run(name, func(t *testing.T) {
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				code := http.StatusTooManyRequests
				if tc.body == gatewayQuotaBody {
					code = http.StatusBadGateway
				}
				http.Error(w, tc.body, code)
			}))
			defer gateway.Close()
			_, h, _ := newExtTestHub(t)
			enableSmallModelForTest(t, h)
			sm := h.smallModel
			start := time.Date(2026, 12, 31, 8, 52, 0, 0, time.UTC)
			now := start
			sm.failoverNow = func() time.Time { return now }
			sm.failoverPolicy.Enabled = true
			sm.failoverPolicy.Chain = []SmallModelFallbackSlot{{ID: "s1", Enabled: true, ProviderID: "p2", Model: "m2"}}
			p, err := sm.upsertProvider(SmallModelUpsert{Name: "P1", Protocol: smallModelProtoOpenAIChat, BaseURL: gateway.URL + "/v1", Models: []string{"m1"}, DefaultModel: "m1", APIKey: "sk-1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sm.probePrimary(t.Context(), p.ID, "m1", nil, false); err != nil {
				t.Fatal(err)
			}
			if got := sm.failoverRuntime.Targets[smallModelTargetKey(p.ID, "m1")].Reason; tc.reason != "" && got != tc.reason {
				t.Errorf("cooled for %q, want %q", got, tc.reason)
			}
			for sm.resolveFailoverPlan(p.ID, "m1", false).PrimaryCooling && now.Before(start.Add(24*time.Hour)) {
				now = now.Add(time.Minute)
			}
			if got := now.Sub(start); got != tc.want {
				t.Errorf("tried again after %v, want %v", got, tc.want)
			}
		})
	}
}

// Calls that were under way when the quota ran out may end in the gateway's own
// 503. It never shortens the cooldown, a later date extends it.
func TestSmallModelCooldownOnlyGrows(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	sm := h.smallModel
	now := time.Date(2026, 12, 31, 8, 52, 0, 0, time.UTC)
	sm.failoverNow = func() time.Time { return now }
	for _, step := range []struct {
		code       int
		wait, want time.Duration
	}{
		{http.StatusTooManyRequests, 7 * time.Hour, 7 * time.Hour},
		{http.StatusServiceUnavailable, time.Minute, 7 * time.Hour},
		{http.StatusServiceUnavailable, time.Minute, 7 * time.Hour},
		{http.StatusServiceUnavailable, time.Minute, 7 * time.Hour},
		{http.StatusTooManyRequests, 0, 7 * time.Hour},
		{http.StatusTooManyRequests, 9 * time.Hour, 9 * time.Hour},
	} {
		entry, cooled := sm.recordTargetFailure("p1", "m1", "sk-1", "", &smallModelCallError{httpStatus: step.code, message: "x", retryAfter: step.wait})
		if got := entry.CooldownEnd.Sub(now); !cooled || got != step.want {
			t.Fatalf("HTTP %d asking for %v: cools for %v, want %v", step.code, step.wait, got, step.want)
		}
	}
	sm.recordPrimarySuccess("p1", "m1")
	if entry, _ := sm.recordTargetFailure("p1", "m1", "sk-1", "", &smallModelCallError{httpStatus: http.StatusTooManyRequests, message: "x"}); entry.CooldownEnd.Sub(now) != 15*time.Minute {
		t.Fatalf("after a success it cools for %v, want 15m", entry.CooldownEnd.Sub(now))
	}
}
