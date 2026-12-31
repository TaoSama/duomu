package duomu

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// A check that fails by itself, say on an expired login, waits like a limit.
func TestRouterResumeBacksOffAfterFailedChecks(t *testing.T) {
	sp, backup, now := newExhaustedRouterTest(t, true)
	start := sp.routerFallback.Cooldowns[backup.key()].CooldownEnd
	*now = start
	var checks []int
	for ; now.Sub(start) < 24*time.Hour; *now = now.Add(time.Minute) {
		if target, ok := sp.recoveredRouterSpareLocked(*now); ok {
			checks = append(checks, int(now.Sub(start).Minutes()))
			if err := sp.finishRouterSpareCheckLocked(target, routerQuotaProbe{Status: probeError}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(checks) != 26 || !slices.Equal(checks[:5], []int{0, 15, 45, 75, 135}) || len(sp.notifyBuf) != 0 {
		t.Fatalf("a day of failed checks: %d at minutes %v, notices %+v", len(checks), checks, sp.notifyBuf)
	}
}

const (
	permissionScreen = "Bash command\n\n  rm -rf build\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel"
	backgroundScreen = "● Running tests in the background\n\n❯ \n  ⏵⏵ bypass permissions on · 1 shell"
	claudeLimitMenu  = "What do you want to do?\n\n❯ 1. Stop and wait for limit to reset\n  2. Upgrade your plan\n\nEnter to confirm · Esc to cancel"

	codexMenuFooter = "\n\n› 1. Yes\n  2. No\n\n  Press enter to confirm or esc to go back"
	codexUsageMenu  = "  Usage limit reached\n  You've reached your usage limit. Request increase?" + codexMenuFooter
	codexCreditMenu = "  You've reached your workspace credit limit\n  Your workspace is out of credits. Notify owner?" + codexMenuFooter
	codexRateMenu   = "  Approaching rate limits\n  Switch to gpt-5.4-mini for lower credit usage?\n\n› 1. Switch to gpt-5.4-mini\n  2. Keep current model\n\n  Press enter to confirm or esc to go back"
)

// claudeAsks is a question the agent asks, with the choices it thought of.
func claudeAsks(question string, choices ...string) string {
	var b strings.Builder
	b.WriteString(" ☐ Quota\n\n" + question + "\n\n")
	for i, c := range append(choices, "Type something.", "Chat about this") {
		cursor := "  "
		if i == 0 {
			cursor = "❯ "
		}
		fmt.Fprintf(&b, "%s%d. %s\n", cursor, i+1, c)
	}
	return b.String() + "\nEnter to select · ↑/↓ to navigate · Esc to cancel"
}

// newOutageRouterTest has a main session in its pane, every channel out, and a
// backup that just recovered.
func newOutageRouterTest(t *testing.T, status, screen string) (sp *Super, f *fakeHerdr, pane string, now *time.Time) {
	t.Helper()
	sp, f, pane = newRouterProbeTest(t, fallbackExhausted, true)
	clock := sp.now()
	sp.nowFn = func() time.Time { return clock }
	policy := &sp.st.Settings.RouterFailover
	policy.AutoRestore = true
	policy.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "claude"}}
	f.mu.Lock()
	f.panes[pane].status, f.panes[pane].screen = status, screen
	f.mu.Unlock()
	if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
		t.Fatal(err)
	}
	rt := &sp.routerFallback
	rt.PendingTail = &coldSwitchTailRef{Gen: rt.SwitchGen, CreatedAt: clock, CutoffEntryN: 1}
	rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{Key: rt.Primary.key(), CooldownEnd: clock.Add(72 * time.Hour)}
	return sp, f, pane, &clock
}

// takeOver switches to the backup and reports whether the old pane is still
// there and the new session runs in another one.
func takeOver(t *testing.T, sp *Super, f *fakeHerdr, pane string, between func()) (kept bool) {
	t.Helper()
	target, ok := sp.recoveredRouterSpareLocked(sp.now())
	if !ok {
		t.Fatal("no backup to carry on with")
	}
	if err := sp.finishRouterSpareCheckLocked(target, routerQuotaProbe{Status: probeHealthy}); err != nil {
		t.Fatal(err)
	}
	if between != nil {
		between()
	}
	if err := coldRouterPass(t, sp); err != nil {
		t.Fatal(err)
	}
	rt := sp.routerFallback
	if !rt.Active || rt.CurrentSlotID != "backup" || rt.Intent.NewPane == "" || rt.Intent.NewPane == pane {
		t.Fatalf("the backup did not take over: %+v", rt)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.panes[pane] != nil
}

// After every channel ran out, a session that works holds the switch off for two
// hours, then its pane stays open. A command in the background holds nothing
// off and keeps its pane. A menu about the quota or a login does neither.
func TestRouterResumeLeavesWorkRunning(t *testing.T) {
	const maxWait = routerInUseMax
	for name, tc := range map[string]struct {
		kind, status, screen string
		wait                 time.Duration
		kept                 bool
	}{
		"idle":                       {"claude", "idle", "❯ ", 0, false},
		"the Antigravity quota menu": {"agy", "blocked", agyFullQuotaDialogOpus, 0, false},
		"the Claude quota menu":      {"claude", "blocked", claudeLimitMenu, 0, false},
		"Codex: usage limit":         {"codex", "blocked", codexUsageMenu, 0, false},
		"Codex: workspace credits":   {"codex", "blocked", codexCreditMenu, 0, false},
		"Codex: close to the limit":  {"codex", "blocked", codexRateMenu, 0, false},
		"a login menu":               {"codex", "blocked", codexLoginScreen, 0, false},
		"a login behind a bad proxy": {"codex", "blocked", codexLoginScreen + "\nProxy Authentication Required (407)", 0, false},
		"a background server":        {"claude", "idle", backgroundScreen, 0, true},
		"a turn":                     {"claude", "working", "", maxWait, true},
		"compacting":                 {"claude", compacting, "", maxWait, true},
		"a permission dialog":        {"claude", "blocked", permissionScreen, maxWait, true},
		"a dialog shown as idle":     {"claude", "idle", permissionScreen, maxWait, true},
		"a dialog nobody can read":   {"claude", "blocked", "", maxWait, true},
		"asks: wait for the reset":   {"claude", "blocked", claudeAsks("The quota ran out. How should I go on?", "Wait until the limit resets", "Stop here"), maxWait, true},
		"asks: switch the model":     {"claude", "blocked", claudeAsks("Quota limit reached. What now?", "Switch model (/model)", "Upgrade to keep going"), maxWait, true},
		"asks in the menu's words":   {"claude", "blocked", claudeAsks("What do you want to do?", "Stop and wait for limit to reset", "Upgrade your plan"), maxWait, true},
		"another title":              {"claude", "blocked", strings.Replace(claudeLimitMenu, "What do you want to do?", "How should the job handle this?", 1), maxWait, true},
		"another CLI's menu":         {"claude", "blocked", codexUsageMenu, maxWait, true},
		"Codex runs a command":       {"codex", "blocked", "  Would you like to run the following command?\n\n  $ echo Approaching rate limits\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel", maxWait, true},
		"typing on the page":         {"claude", "idle", "❯ ", maxWait, true},
		"text not sent, Claude":      {"claude", "idle", "❯ half a thought", 0, true},
		"text not sent, Codex":       {"codex", "idle", "› half a thought", 0, true},
		"text not sent, Antigravity": {"agy", "idle", "> half a thought", 0, true},
		"a ! command":                {"claude", "idle", "● Done.\n\n────\n! make deploy\n────\n  ! for bash mode", 0, true},
		"an unknown page":            {"claude", "idle", "Welcome\n\nSomething new to read", 0, true},
		"a blank screen":             {"claude", "idle", "", 0, true},
		"empty, Codex":               {"codex", "idle", workerIdleScreen("codex"), 0, false},
		"empty, Antigravity":         {"agy", "idle", workerIdleScreen("agy"), 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			typing := name == "typing on the page"
			sp, f, pane, now := newOutageRouterTest(t, tc.status, tc.screen)
			f.mu.Lock()
			f.panes[pane].kind = tc.kind
			f.mu.Unlock()
			if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
				t.Fatal(err)
			}
			start := *now
			for now.Sub(start) < 24*time.Hour {
				if typing {
					sp.webTyping = map[string]time.Time{"tab": now.Add(time.Second)}
				}
				if !sp.routerInUse(t.Context()) {
					break
				}
				*now = now.Add(time.Minute)
			}
			if got := now.Sub(start); got != tc.wait {
				t.Fatalf("the switch waited %v, want %v", got, tc.wait)
			}
			if kept := takeOver(t, sp, f, pane, nil); kept != tc.kept {
				t.Fatalf("the old pane stays open: %v, want %v", kept, tc.kept)
			}
			said := slices.ContainsFunc(sp.st.Entries, func(e *Entry) bool { return strings.Contains(e.Text, "没有关闭") })
			if said != tc.kept {
				t.Fatalf("told that the old pane stays open: %v, want %v", said, tc.kept)
			}
		})
	}
}

// The next look after the work ends lets the switch go, however long it waited,
// and new work gets the full time again.
func TestRouterResumeGoesOnceWorkEnds(t *testing.T) {
	for name, tc := range map[string]struct{ status, screen string }{
		"a dialog": {"blocked", permissionScreen},
		"a turn":   {"working", ""},
	} {
		t.Run(name, func(t *testing.T) {
			sp, f, pane, now := newOutageRouterTest(t, "idle", "❯ ")
			look := func(status, screen string) bool {
				f.mu.Lock()
				f.panes[pane].status, f.panes[pane].screen = status, screen
				f.mu.Unlock()
				if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
					t.Fatal(err)
				}
				return sp.routerInUse(t.Context())
			}
			for _, wait := range []time.Duration{time.Second, routerInUseMax - time.Minute} {
				if !look(tc.status, tc.screen) {
					t.Fatal("did not wait for the work")
				}
				*now = now.Add(wait)
				if !look(tc.status, tc.screen) {
					t.Fatalf("stopped waiting after %v", wait)
				}
				*now = now.Add(time.Second)
				if look("idle", "❯ ") {
					t.Fatalf("still waits right after the work ended, %v in", wait)
				}
			}
		})
	}
}

// Work that starts after the switch was planned is safe too.
func TestRouterResumeLooksAgainBeforeItCloses(t *testing.T) {
	sp, f, pane, _ := newOutageRouterTest(t, "idle", "❯ ")
	if !takeOver(t, sp, f, pane, func() {
		f.mu.Lock()
		f.panes[pane].screen = backgroundScreen
		f.mu.Unlock()
	}) {
		t.Fatal("closed a pane with a command in the background")
	}
	if ws := sp.routerFallback.PreservedWorkspaces; len(ws) != 1 {
		t.Fatalf("the kept workspace is not protected: %v", ws)
	}
	sp.closeOwnRouterWorkspaces(t.Context(), "", "", "")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panes[pane] == nil || f.panes[sp.routerFallback.Intent.NewPane] == nil {
		t.Fatal("a later cleanup closed the kept pane or the new one")
	}
}

// The primary's own check waits alike: after an outage up to the limit, and
// while a backup works for as long as a command runs.
func TestRouterRestoreLeavesWorkRunning(t *testing.T) {
	for _, tc := range []struct {
		phase, screen string
		after         bool // may it be checked once the limit is over
	}{{fallbackExhausted, permissionScreen, true}, {fallbackReady, backgroundScreen, false}} {
		t.Run(tc.phase, func(t *testing.T) {
			sp, _, _, now := newOutageRouterTest(t, "idle", tc.screen)
			rt := &sp.routerFallback
			rt.Phase = tc.phase
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{Key: rt.Primary.key(), CooldownEnd: now.Add(-time.Minute)}
			start := *now
			for ; now.Sub(start) <= routerInUseMax; *now = now.Add(time.Minute) {
				_, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeAutomatic)
				checked := !rt.Cooldowns[rt.Primary.key()].LastProbeAt.IsZero()
				if want := tc.after && now.Sub(start) >= routerInUseMax; checked != want {
					t.Fatalf("after %v: checked %v, want %v (%v)", now.Sub(start), checked, want, err)
				}
				if !checked && !errors.Is(err, errRouterProbeBusy) {
					t.Fatalf("after %v: %v", now.Sub(start), err)
				}
			}
		})
	}
}

// What changes while the backup is checked counts too.
func TestRouterResumeRechecksAfterTheCheck(t *testing.T) {
	for name, change := range map[string]func(sp *Super, f *fakeHerdr, pane string){
		"nothing": nil,
		"the backup is switched off": func(sp *Super, _ *fakeHerdr, _ string) {
			sp.st.Settings.RouterFailover.Chain[0].Enabled = false
		},
		"the user types": func(sp *Super, _ *fakeHerdr, _ string) {
			sp.webTyping = map[string]time.Time{"tab": sp.now().Add(time.Minute)}
		},
		"a dialog comes up": func(_ *Super, f *fakeHerdr, pane string) {
			f.mu.Lock()
			f.panes[pane].screen = permissionScreen
			f.mu.Unlock()
		},
		"the pane works again": func(_ *Super, f *fakeHerdr, pane string) {
			f.mu.Lock()
			f.panes[pane].status = "working"
			f.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			installRouterProbeCodex(t)
			sp, f, pane := newRouterProbeTest(t, fallbackExhausted, true)
			entered, release := make(chan struct{}), make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				close(entered)
				<-release
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"r","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)
			}))
			defer upstream.Close()
			config := fmt.Sprintf("model_provider=\"fx\"\n[model_providers.fx]\nname=\"fx\"\nbase_url=%q\nenv_key=\"OPENAI_API_KEY\"\nwire_api=\"responses\"\n", upstream.URL+"/v1")
			t.Setenv("OPENAI_API_KEY", "fixture-key")
			if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			policy := &sp.st.Settings.RouterFailover
			policy.AutoRestore = true
			policy.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "codex", Model: "fixture-model", AccountMode: RouterAccountSingle}}
			sp.st.Settings.RouterKind, sp.st.Settings.RouterModel = "claude", ""
			rt := &sp.routerFallback
			rt.Primary = primaryRouterTarget(sp.st.Settings)
			rt.PendingTail = &coldSwitchTailRef{Gen: rt.SwitchGen, CreatedAt: sp.now(), CutoffEntryN: 1}
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{Key: rt.Primary.key(), CooldownEnd: sp.now().Add(72 * time.Hour)}
			done := make(chan struct{})
			go func() { defer close(done); sp.resumeRouterOnSpare(t.Context()) }()
			select {
			case <-entered:
			case <-done:
				t.Fatal("the backup was never checked")
			}
			if change != nil {
				sp.mu.Lock()
				change(sp, f, pane)
				sp.mu.Unlock()
			}
			close(release)
			<-done
			if switched := rt.Intent != nil; switched != (change == nil) {
				t.Fatalf("switched to the backup: %v", switched)
			}
		})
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

// A pane that a switch left open keeps its name, "collie", and its folder. No
// later launch may take it for the current main session.
func TestRouterKeptPaneIsNotTakenBack(t *testing.T) {
	restart := func(t *testing.T, sp *Super, _ *fakeHerdr, _ string) {
		if err := sp.RestartRouter(t.Context()); err != nil {
			t.Fatal(err)
		}
		waitRouterLaunch(t, sp)
	}
	exit := func(t *testing.T, sp *Super, f *fakeHerdr, current string) {
		f.mu.Lock()
		delete(f.ws, f.panes[current].ws)
		delete(f.panes, current)
		f.mu.Unlock()
		sp.mu.Lock()
		sp.invalidateRouterLiveLocked()
		sp.routerLaunchAt = time.Time{}
		sp.mu.Unlock()
		launchRouter(t, sp)
	}
	dream := func(t *testing.T, sp *Super, _ *fakeHerdr, _ string) {
		if err := sp.StartDream(t.Context(), "test"); err != nil {
			t.Fatal(err)
		}
		var run *dreamRun
		for until := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			sp.mu.Lock()
			run = sp.dream
			started := run != nil && run.started
			sp.mu.Unlock()
			if started {
				break
			}
			if run == nil || time.Now().After(until) {
				t.Fatal("the dream did not start")
			}
		}
		sp.finishDream(t.Context(), run, false)
		waitRouterLaunch(t, sp)
	}
	for name, relaunch := range map[string]func(*testing.T, *Super, *fakeHerdr, string){"restart": restart, "nightly dream": dream, "the backup exits": exit} {
		for _, switches := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s after %d switches", name, switches), func(t *testing.T) {
				sp, f, pane, now := newOutageRouterTest(t, "idle", backgroundScreen)
				rt := &sp.routerFallback
				var kept []string
				for range switches {
					if !takeOver(t, sp, f, pane, nil) {
						t.Fatal("the old pane was closed")
					}
					kept = append(kept, pane)
					pane = rt.Intent.NewPane
					f.mu.Lock()
					f.panes[pane].screen = backgroundScreen
					f.mu.Unlock()
					*now = now.Add(time.Hour)
					if len(kept) < switches { // the backup runs out, then recovers
						if err := sp.refreshRouterProbeSource(t.Context()); err != nil {
							t.Fatal(err)
						}
						rt.Phase, rt.Active, rt.CurrentSlotID, rt.Intent = fallbackExhausted, false, "", nil
					}
				}
				rt.Intent, rt.PendingTail = nil, nil // the new session took the handoff
				sp.mu.Lock()
				err := sp.saveRouterFallbackLocked()
				sp.routerFallback = routerFallbackRuntime{} // the hub restarts
				sp.invalidateRouterLiveLocked()
				sp.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				if err := sp.loadRouterFallback(); err != nil {
					t.Fatal(err)
				}
				if live, ok := sp.liveAgents(t.Context()); !ok || live[routerName].Pane != pane {
					t.Fatalf("after a hub restart the main session is %q, want %q", live[routerName].Pane, pane)
				}

				for round := range 2 {
					relaunch(t, sp, f, pane)
					live, _ := sp.liveAgents(t.Context())
					current := live[routerName].Pane
					if current == "" || slices.Contains(kept, current) {
						t.Fatalf("round %d: the main session is %q, kept panes %v", round, current, kept)
					}
					routers := 0
					f.mu.Lock()
					for id, p := range f.panes {
						if validRouterName(p.name) && !slices.Contains(kept, id) {
							routers++
						}
					}
					for _, id := range kept {
						if f.panes[id] == nil {
							t.Errorf("round %d: closed the kept pane %s", round, id)
						}
					}
					f.mu.Unlock()
					if routers != 1 {
						t.Fatalf("round %d: %d main sessions besides the kept ones", round, routers)
					}
					pane = current
				}
			})
		}
	}
}

// The record lasts as long as the pane, even if the user renames its workspace.
func TestRouterForgetsAKeptPaneOnceItCloses(t *testing.T) {
	sp, f, pane, _ := newOutageRouterTest(t, "idle", backgroundScreen)
	if !takeOver(t, sp, f, pane, nil) {
		t.Fatal("the old pane was closed")
	}
	prune := func() {
		all, err := sp.listRouterWorkspaces(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		sp.prunePreservedRouterWorkspaces(all)
	}
	f.mu.Lock()
	ws := f.panes[pane].ws
	f.ws[ws] = "my old session"
	f.mu.Unlock()
	prune()
	if sp.routerFallback.KeptPanes[pane] != ws {
		t.Fatal("renaming its workspace lost the kept pane")
	}
	f.mu.Lock()
	delete(f.panes, pane)
	delete(f.ws, ws)
	f.mu.Unlock()
	prune()
	if len(sp.routerFallback.KeptPanes) != 0 {
		t.Fatalf("still remembers a closed pane: %v", sp.routerFallback.KeptPanes)
	}
}
