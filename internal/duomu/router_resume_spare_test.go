package duomu

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newExhaustedRouterTest has a primary that is out for three days and one
// backup that only cools on the ladder.
func newExhaustedRouterTest(t *testing.T, auto bool) (sp *Super, backup routerTargetRef, now *time.Time) {
	t.Helper()
	sp, _, _ = newRouterProbeTest(t, fallbackExhausted, false)
	clock := sp.now()
	sp.nowFn = func() time.Time { return clock }
	st := &sp.st.Settings
	st.RouterKind, st.RouterModel = "claude", ""
	st.NotifyWebhook = "http://127.0.0.1:1/unused"
	st.RouterFailover.AutoRestore = auto
	st.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "codex", Model: "fixture-model", AccountMode: RouterAccountSingle}}
	backup = st.RouterFailover.Chain[0].target()
	rt := &sp.routerFallback
	rt.Primary = primaryRouterTarget(*st)
	rt.PendingTail = &coldSwitchTailRef{Gen: rt.SwitchGen, CreatedAt: clock, CutoffEntryN: 1}
	sp.setRouterCooldownLocked(rt, rt.Primary, clock, "quota", cooldownTestQuota+", resets in 3d", nil)
	sp.setRouterCooldownLocked(rt, backup, clock, "quota", cooldownTestQuota, nil)
	return sp, backup, &clock
}

func TestRouterResumesOnFirstRecoveredBackup(t *testing.T) {
	fixture := installRouterProbeCodex(t)
	sp, backup, now := newExhaustedRouterTest(t, true)
	rt := &sp.routerFallback
	sp.resumeRouterOnSpare(t.Context())
	if _, err := os.Stat(filepath.Join(fixture, "calls")); err == nil || rt.Intent != nil {
		t.Fatalf("checked a backup that still cools: %+v", rt.Intent)
	}
	*now = rt.Cooldowns[backup.key()].CooldownEnd
	sp.resumeRouterOnSpare(t.Context())
	if rt.Intent == nil || !rt.Intent.TargetActive || rt.Intent.TargetSlotID != "backup" || rt.PendingTail == nil {
		t.Fatalf("did not carry on with the recovered backup: %+v", rt)
	}
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	if !rt.Active || rt.Phase != fallbackActive || rt.CurrentSlotID != "backup" || len(sp.notifyBuf) != 1 {
		t.Fatalf("after the switch: active=%v phase=%s notices=%+v", rt.Active, rt.Phase, sp.notifyBuf)
	}
}

// A backup that is still limited costs one quiet check per cooldown. One that
// passes its check and then fails again announces the outage no second time.
func TestRouterResumeStaysQuiet(t *testing.T) {
	sp, backup, now := newExhaustedRouterTest(t, true)
	rt := &sp.routerFallback
	start, checks := *now, 0
	for ; now.Sub(start) < 24*time.Hour; *now = now.Add(time.Minute) {
		sp.advanceRouterCooldownLocked(*now)
		if target, ok := sp.recoveredRouterSpareLocked(*now); ok {
			checks++
			if err := sp.finishRouterSpareCheckLocked(target, routerQuotaProbe{Status: probeLimited}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if checks != 26 || len(sp.notifyBuf) != 0 || rt.Intent != nil || rt.Phase != fallbackExhausted {
		t.Fatalf("a day still limited: %d checks, notices %+v, phase %s", checks, sp.notifyBuf, rt.Phase)
	}

	for round := range 3 {
		*now = rt.Cooldowns[backup.key()].CooldownEnd.Add(time.Hour)
		target, ok := sp.recoveredRouterSpareLocked(*now)
		if !ok {
			t.Fatalf("round %d: no backup to carry on with", round)
		}
		if err := sp.finishRouterSpareCheckLocked(target, routerQuotaProbe{Status: probeHealthy}); err != nil {
			t.Fatal(err)
		}
		if err := coldRouterPass(t, sp); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Minute)
		sp.handleRouterQuotaLocked(rt.Intent.NewPane, "", cooldownTestQuota, nil)
		if rt.Phase != fallbackExhausted {
			t.Fatalf("round %d: phase %s after the backup failed", round, rt.Phase)
		}
	}
	if len(sp.notifyBuf) != 1 {
		t.Fatalf("one outage sent %d notices: %+v", len(sp.notifyBuf), sp.notifyBuf)
	}
	rt.Phase, rt.Intent = fallbackActive, nil
	if healthy := sp.healthyRouterFallbackLocked(); healthy == nil || healthy.ResumeNotice != "" {
		t.Fatalf("a turn that ended well did not close the outage: %+v", healthy)
	}
}

func TestRouterResumeLeavesOtherOutagesAlone(t *testing.T) {
	for name, change := range map[string]func(sp *Super, now time.Time){
		"notify only":          func(sp *Super, _ time.Time) { sp.st.Settings.RouterFailover.AutoRestore = false },
		"paused":               func(sp *Super, _ time.Time) { sp.st.Settings.Paused = true },
		"a backup that is off": func(sp *Super, _ time.Time) { sp.st.Settings.RouterFailover.Chain[0].Enabled = false },
		"not out of channels":  func(sp *Super, _ time.Time) { sp.routerFallback.Phase = fallbackActive },
		"a primary due for a check": func(sp *Super, now time.Time) {
			rt := &sp.routerFallback
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{Key: rt.Primary.key(), CooldownEnd: now}
		},
		"four switches this hour": func(sp *Super, now time.Time) {
			for range 4 {
				sp.routerFallback.RecentTransitions = append(sp.routerFallback.RecentTransitions, routerTransitionStamp{now, fallbackCrossSlot})
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			sp, backup, now := newExhaustedRouterTest(t, true)
			*now = sp.routerFallback.Cooldowns[backup.key()].CooldownEnd
			if _, ok := sp.recoveredRouterSpareLocked(*now); !ok {
				t.Fatal("the backup should be ready")
			}
			change(sp, *now)
			if _, ok := sp.recoveredRouterSpareLocked(*now); ok {
				t.Fatal("carried on by itself")
			}
		})
	}
}

// A primary whose quota cannot be checked goes back untested: nothing says it
// recovered, and its failures keep counting until a turn ends well.
func TestRouterUntestedPrimaryIsNotAnnounced(t *testing.T) {
	sp, _, _ := newRouterProbeTest(t, fallbackActive, true)
	st := &sp.st.Settings
	st.NotifyWebhook = "http://127.0.0.1:1/unused"
	st.RouterFailover.AutoRestore = true
	now := sp.now()
	sp.nowFn = func() time.Time { return now }
	rt := &sp.routerFallback
	primary := rt.Primary
	for i, want := range []time.Duration{15, 15, 30, 30, 60, 60} {
		rt.Primary, rt.Active, rt.Phase, rt.ActivatedAt = primary, true, fallbackActive, now.Add(-time.Hour)
		rt.Current, rt.CurrentSlotID = routerTargetRef{SlotID: "backup", Kind: "claude"}, "backup"
		sp.setRouterCooldownLocked(rt, primary, now, "quota", cooldownTestQuota, nil)
		if left := rt.Cooldowns[primary.key()].CooldownEnd.Sub(now); left != want*time.Minute {
			t.Fatalf("failure %d cooled for %v, want %dm", i+1, left, want)
		}
		now = rt.Cooldowns[primary.key()].CooldownEnd
		sp.advanceRouterCooldownLocked(now)
		snap, _, err := sp.routerProbeSnapshotLocked()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.commitRouterPrimaryProbeLocked(routerProbeAutomatic, snap, routerQuotaProbe{Status: probeUnsupported}, false); err != nil {
			t.Fatal(err)
		}
		if err := sp.selectAgentLocked(*sp.routerSwitch); err != nil {
			t.Fatal(err)
		}
		sp.routerSwitch = nil
	}
	if len(sp.notifyBuf) != 0 {
		t.Fatalf("announced an untested primary: %+v", sp.notifyBuf)
	}
}
