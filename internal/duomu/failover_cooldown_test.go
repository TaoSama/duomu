package duomu

import (
	"errors"
	"fmt"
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
			sp.recordDispatchQuotaCooldownLocked(target, cooldownTestQuota)
			if got := sp.dispatchFailover.Cooldowns[key].CooldownEnd.Sub(now); got != time.Hour {
				t.Errorf("the next failure cooled for %v, want 1h", got)
			}
		})
	}
}

// Only a turn that ends well on a rested channel starts its ladder over; one
// still running from before the quota ran out proves nothing.
func TestDispatchSuccessStartsLadderOver(t *testing.T) {
	w := &Worker{Name: "worker-open", Kind: "codex", Thread: mainThread, Status: "idle"}
	sp, _, write := openTurnWorker(t, w)
	key := workerTargetRef(w).key()
	streak := func(due time.Time) {
		sp.dispatchFailover.Cooldowns = map[string]routerCooldownEntry{key: {Key: key, CooldownEnd: due, ConsecutiveExhaustions: 5}}
	}
	write(codexTurnStarted + emptyTurnRollout + codexAssistantLine("finished") + codexTurnEnded)
	streak(sp.now().Add(time.Hour))
	sp.workerSettled(t.Context(), w, false)
	if got := sp.dispatchFailover.Cooldowns[key]; got.ConsecutiveExhaustions != 5 {
		t.Fatalf("a turn ending during the cooldown cleared the streak: %+v", got)
	}
	streak(sp.now().Add(-time.Minute))
	sp.workerSettled(t.Context(), w, false)
	if got := sp.dispatchFailover.Cooldowns[key]; got.ConsecutiveExhaustions != 0 {
		t.Fatalf("a finished turn kept the streak: %+v", got)
	}
}
