package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRouterFallbackRestoreWithoutSourceSession(t *testing.T) {
	for _, tc := range []struct {
		name             string
		live, tail, turn bool
	}{
		{name: "asleep"},
		{name: "asleep with pending tail", tail: true},
		{name: "asleep with interrupted turn", turn: true},
		{name: "live without session", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := installRouterProbeCodex(t)
			phase, remaining := fallbackActive, 48*time.Hour
			if tc.live {
				phase, remaining = fallbackReady, -time.Minute
			}
			sp, f, oldPane := newRouterProbeTest(t, phase, tc.live)
			rt := &sp.routerFallback
			rt.Active, rt.CurrentSlotID = true, "backup"
			rt.Current = routerTargetRef{SlotID: "backup", Kind: "claude"}
			due := sp.now().Add(remaining)
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{CooldownEnd: due}
			if tc.live {
				rt.PrimaryReadyNotifiedAt = due
				f.mu.Lock()
				f.panes[oldPane].session = ""
				f.mu.Unlock()
			}
			if tc.tail {
				rt.PendingTail = &coldSwitchTailRef{Gen: rt.SwitchGen, CreatedAt: sp.now(), CutoffEntryN: 42}
			}
			if tc.turn {
				sp.routerTurn = &routerTurn{Triggers: []string{"t42"}, Rejected: []string{"t43"}, Failed: true}
			}
			result := restoreRouterViaHTTP(t, sp)
			if result.Handover || result.Waiting {
				t.Fatalf("sessionless restore asked for a memory handover: %+v", result)
			}
			if tc.tail || tc.turn {
				intent := rt.Intent
				if intent == nil || intent.TargetActive || intent.OldPane != "" || rt.PendingTail == nil || rt.PendingTail.Gen != intent.Gen {
					t.Fatalf("asleep restore did not plan cold recovery: %+v", rt)
				}
				if tc.tail && rt.PendingTail.CutoffEntryN != 42 {
					t.Fatal("cold restore replaced the pending tail")
				}
				if tc.turn && (sp.routerTurn == nil || !slices.Equal(sp.routerTurn.Triggers, []string{"t42"}) || len(sp.routerTurn.Rejected) != 0) {
					t.Fatalf("cold restore lost the interrupted turn or its backoff: %+v", sp.routerTurn)
				}
				if err := coldRouterPass(t, sp); err != nil {
					t.Fatal(err)
				}
			} else {
				target := sp.routerSwitch
				if target == nil || target.pane != oldPane || target.session != "" || !target.restorePrimary {
					t.Fatalf("restore did not queue the verified source: %+v", target)
				}
				list, answered, err := sp.s.herdr.AgentsListed(t.Context(), "")
				if err != nil || !answered[""] {
					t.Fatalf("list source: %v", err)
				}
				sp.checkHandover(t.Context(), sp.byName(list), answered, false)
				waitRouterLaunch(t, sp)
			}
			if rt.Active || rt.Phase != "" || sp.routerSwitch != nil || f.count("workspace.create") != 1 || f.count("agent.prompt") != 0 {
				t.Fatalf("primary did not start without a handover prompt: %+v", rt)
			}
			if run := sp.routerRunLocked(); run == nil || (*run)[0] != "fixture-model" {
				t.Fatalf("restored wrong Router: %v", run)
			}
			calls, err := os.ReadFile(filepath.Join(fixture, "calls"))
			if err != nil || string(calls) != "call\n" {
				t.Fatalf("expected one healthy provider inference: %q %v", calls, err)
			}
		})
	}
}

func restoreRouterViaHTTP(t *testing.T, sp *Super) routerQuotaProbe {
	t.Helper()
	w := httptest.NewRecorder()
	sp.s.superRestorePrimaryRouter(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", nil))
	var result routerQuotaProbe
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusAccepted || result.Status != probeHealthy {
		t.Fatalf("restore failed: HTTP %d %s (%v)", w.Code, w.Body.String(), err)
	}
	return result
}

func TestRouterFallbackBackupPoolRotationKeepsPrimaryRecovery(t *testing.T) {
	for _, phase := range []string{fallbackActive, fallbackReady} {
		t.Run(phase, func(t *testing.T) {
			isolateHistory(t)
			installRouterProbeCodex(t)
			sp, f, oldPane := newRouterProbeTest(t, phase, true)
			now := time.Now()
			sp.nowFn = func() time.Time { return now }
			st := &sp.st.Settings
			backup := RouterFallbackTarget{ID: "backup", Enabled: true, Kind: "claude", Alias: "backup-pool", AccountMode: RouterAccountPool, SameAliasMaxRetries: 2}
			st.RouterFailover.Chain = []RouterFallbackTarget{backup}
			st.RouterFailover.AutoRestore = phase == fallbackActive
			rt := &sp.routerFallback
			rt.Current, rt.CurrentSlotID = backup.target(), backup.ID
			activated := now.Add(-time.Hour)
			rt.ActivatedAt = activated
			due := now.Add(48 * time.Hour)
			if phase == fallbackReady {
				due = now.Add(-time.Minute)
				rt.PrimaryReadyNotifiedAt = due
			}
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{CooldownEnd: due}
			if !sp.handleRouterQuotaLocked(oldPane, "running-session", "HTTP 429 该会话绑定的账号暂不可用", nil) || rt.Intent == nil ||
				!rt.Intent.SameAlias || !rt.Intent.TargetActive || rt.Intent.TargetSlotID != backup.ID {
				t.Fatalf("backup pool quota error did not plan a same-alias rotation: %+v", rt)
			}
			saveColdRouterTest(t, sp)
			// Simulate herdr having launched the next generation after closing the old pane.
			intent := *rt.Intent
			if err := sp.updateColdIntent(&intent, func(rt *routerFallbackRuntime) { rt.Intent.State = coldSwitchLaunching }); err != nil {
				t.Fatal(err)
			}
			now = now.Add(fallbackMinSpacing)
			f.mu.Lock()
			delete(f.ws, f.panes[oldPane].ws)
			delete(f.panes, oldPane)
			pane := f.add("rotated-backup", routerGenLabel(rt.HubInstanceID, intent.Gen), routerName, "claude", sp.routerCwd(""))
			f.panes[pane].session, f.panes[pane].sim = "rotated-session", true
			f.mu.Unlock()
			if err := sp.publishColdRouter(t.Context(), rt.HubInstanceID, &intent, "rotated-backup", pane, routerName, ""); err != nil {
				t.Fatal(err)
			}
			saveColdRouterTest(t, sp)
			view := sp.routerFallbackViewLocked(now)
			if view.Phase != phase || view.CurrentSlotID != backup.ID || !view.PrimaryCooldownEnd.Equal(due) ||
				!rt.ActivatedAt.Equal(activated) || !rt.LastSameAliasAt.Equal(now) || view.SameAliasAttempts != 1 {
				t.Fatalf("backup rotation lost primary recovery state: view %+v runtime %+v", view, rt)
			}
			result, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeOnly)
			if err != nil || result.Status != probeHealthy || sp.routerSwitch != nil {
				t.Fatalf("primary probe after backup rotation: %+v %v", result, err)
			}
			if phase == fallbackActive {
				now = due
				sp.advanceRouterCooldownLocked(now)
				if rt.Phase != fallbackReady || !rt.PrimaryReadyNotifiedAt.Equal(due) {
					t.Fatalf("primary did not reach ready after backup rotation: %+v", rt)
				}
				result, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeAutomatic)
				if err != nil || result.Status != probeHealthy || !result.Handover {
					t.Fatalf("automatic restore after backup rotation: %+v %v", result, err)
				}
			} else {
				if result := restoreRouterViaHTTP(t, sp); !result.Handover {
					t.Fatalf("manual restore skipped handover from a live session: %+v", result)
				}
			}
			list, answered, err := sp.s.herdr.AgentsListed(t.Context(), "")
			if err != nil || !answered[""] {
				t.Fatalf("list rotated source: %v", err)
			}
			byName := sp.byName(list)
			sp.checkHandover(t.Context(), byName, answered, false)
			if sp.handover == nil || f.count("agent.prompt") != 1 {
				t.Fatalf("restore did not start the backup memory handover: %+v", sp.handover)
			}
			sp.handover.at = time.Now().Add(-6 * time.Second)
			a := byName[routerName]
			a.CompletionSeq++
			byName[routerName] = a
			sp.checkHandover(t.Context(), byName, answered, false)
			if rt.Intent == nil || rt.Intent.TargetActive || rt.Intent.OldPane != pane || rt.PendingTail == nil {
				t.Fatalf("restore did not plan primary with pending backup tail: %+v", rt)
			}
			if err := coldRouterPass(t, sp); err != nil {
				t.Fatal(err)
			}
			if rt.Active || rt.Phase != "" || rt.Intent.Target.Kind != "codex" {
				t.Fatalf("primary not published after backup rotation: %+v", rt)
			}
		})
	}
}

func TestDirectPrimaryRestoreBypassesQuotaProbe(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle", true: "probing"}[busy], func(t *testing.T) {
			fixture := installRouterProbeCodex(t)
			sp, _, pane := newRouterProbeTest(t, fallbackActive, true)
			sp.routerProbeRunning = busy
			rt := &sp.routerFallback
			rt.Cooldowns[rt.Primary.key()] = routerCooldownEntry{LastProbeResult: probeLimited, ConsecutiveExhaustions: 2}
			policy := &sp.st.Settings.RouterFailover
			policy.Chain = []RouterFallbackTarget{{ID: "a", Kind: "claude", Enabled: false}, {ID: "b", Kind: "claude", Enabled: true}}
			before, err := json.Marshal(policy)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(map[string]any{"skip_probe": true, "switch_gen": rt.SwitchGen, "primary": fallbackTargetView(rt.Primary)})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			sp.s.superRestorePrimaryRouter(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, routerFallbackAPI+"restore", bytes.NewReader(body)))
			var result routerQuotaProbe
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusAccepted || result.Status != restoreRequested {
				t.Fatalf("direct restore: HTTP %d %s (%v)", w.Code, w.Body.String(), err)
			}
			if sw := sp.routerSwitch; sw == nil || !sw.restorePrimary || sw.pane != pane || sw.Model != rt.Primary.Model {
				t.Fatalf("wrong restore target: %+v", sw)
			}
			if _, err := os.Stat(filepath.Join(fixture, "calls")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected provider call: %v", err)
			}
			after, err := json.Marshal(policy)
			if err != nil || !bytes.Equal(before, after) || rt.Cooldowns[rt.Primary.key()].LastProbeResult != probeLimited || sp.routerProbeRunning != busy {
				t.Fatalf("restore changed policy or probe state: %s %v", after, err)
			}
		})
	}
}
