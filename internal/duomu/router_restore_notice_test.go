package duomu

import (
	"strings"
	"testing"
	"time"
)

// With automatic restore a cooldown that ends is Duomu's own business: a day of
// checks that still find the limit stays silent, and the switch back says so
// once. With "notify only" the end of the cooldown is the one thing it says.
func TestRouterRestoreNotices(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		phase                 string
		auto                  bool
		level                 string
		wantDay, wantRestored int
	}{
		{"automatic from a backup", fallbackActive, true, "", 0, 1},
		{"automatic after every channel ran out", fallbackExhausted, true, "quiet", 0, 1},
		{"notify only", fallbackActive, false, "", 1, 0},
		{"automatic, important notices only", fallbackActive, true, "quiet", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := newRouterProbeTest(t, tc.phase, tc.phase == fallbackActive)
			st := &sp.st.Settings
			st.NotifyWebhook = "http://127.0.0.1:1/unused"
			st.NotifyLevel = tc.level
			st.RouterFailover.AutoRestore = tc.auto
			start := sp.now()
			now := start
			sp.nowFn = func() time.Time { return now }
			rt := &sp.routerFallback
			if tc.phase == fallbackActive {
				rt.Current, rt.CurrentSlotID = routerTargetRef{SlotID: "backup", Kind: "claude"}, "backup"
			} else {
				rt.PendingTail = &coldSwitchTailRef{Gen: rt.SwitchGen, CreatedAt: now, CutoffEntryN: 1}
			}
			sp.setRouterCooldownLocked(rt, rt.Primary, now, "quota", cooldownTestQuota, nil)
			probe := func(status string) {
				t.Helper()
				snap, _, err := sp.routerProbeSnapshotLocked()
				if err != nil {
					t.Fatal(err)
				}
				purpose := routerProbeAutomatic
				if !tc.auto {
					purpose = routerProbeRestore
				}
				if _, err := sp.commitRouterPrimaryProbeLocked(purpose, snap, routerQuotaProbe{Status: status}, false); err != nil {
					t.Fatal(err)
				}
			}
			probes := 0
			for ; now.Sub(start) < 24*time.Hour; now = now.Add(time.Minute) {
				sp.advanceRouterCooldownLocked(now)
				if tc.auto && !rt.Cooldowns[rt.Primary.key()].CooldownEnd.After(now) {
					probe(probeLimited)
					probes++
				}
			}
			if len(sp.notifyBuf) != tc.wantDay || (tc.auto && probes < 20) {
				t.Fatalf("a day without recovery: %d checks, %d notices, want %d: %+v", probes, len(sp.notifyBuf), tc.wantDay, sp.notifyBuf)
			}

			sp.notifyBuf = nil
			now = rt.Cooldowns[rt.Primary.key()].CooldownEnd.Add(time.Minute)
			sp.advanceRouterCooldownLocked(now)
			probe(probeHealthy)
			if len(sp.notifyBuf) != 0 {
				t.Fatalf("announced before the switch back: %+v", sp.notifyBuf)
			}
			if tc.phase == fallbackActive {
				if err := sp.selectAgentLocked(*sp.routerSwitch); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := coldRouterPass(t, sp); err != nil {
					t.Fatal(err)
				}
			}
			if rt.Active || rt.Phase != "" {
				t.Fatalf("not back on the primary: %+v", rt)
			}
			if len(sp.notifyBuf) != tc.wantRestored {
				t.Fatalf("switch back sent %d notices, want %d: %+v", len(sp.notifyBuf), tc.wantRestored, sp.notifyBuf)
			}
			for _, n := range sp.notifyBuf {
				if e, _ := sp.entryLocked(n.routerEntry); e == nil || !strings.Contains(n.text, "已恢复并切回") {
					t.Fatalf("notice = %+v, want one that links to the main chat", n)
				}
			}
		})
	}
}
