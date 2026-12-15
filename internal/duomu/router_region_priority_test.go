package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func readPersistedRouterTurn(t *testing.T, sp *Super) (string, *routerTurn) {
	t.Helper()
	var raw string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k='router_turn'`).Scan(&raw); err != nil {
		t.Fatalf("read kv.router_turn: %v", err)
	}
	var turn *routerTurn
	if err := json.Unmarshal([]byte(raw), &turn); err != nil {
		t.Fatalf("unmarshal kv.router_turn %q: %v", raw, err)
	}
	return raw, turn
}

func TestFirstDeliveryRegionRejectionPersistsFailClassAndUnblocks(t *testing.T) {
	cases := []struct {
		name    string
		errText string
	}{
		{
			name:    "short_39B_region_400",
			errText: "HTTP 400: User location is not supported",
		},
		{
			name:    "long_377B_region_400",
			errText: "Length Required (411); " + strings.Repeat("context ", 36) + "; HTTP 400 Bad Request; location_not_supported",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wait := promptConfirmWait
			promptConfirmWait = 800 * time.Millisecond
			t.Cleanup(func() { promptConfirmWait = wait })

			cur := time.Now().UTC().Add(time.Minute)
			sp.nowFn = func() time.Time { return cur }

			pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
			p := f.panes[pane]
			p.sim, p.status, p.screen = false, "idle", "╭────╮\n│ > \n╰────╯"
			p.onPrompt = func(string) {
				p.seq++
				p.screen = "⚠ Send Message Error\n  ⎿  Failed to start a conversation: " + tc.errText + "\n╭────╮\n│ > \n╰────╯"
			}

			_, tr, err := sp.sayLocked("work", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.deliver(t.Context(), routerName, []*Trigger{tr})

			ev := chatEvents(sp)
			if tr.Status != "failed" || tr.Receipt == nil || tr.Receipt.State != "failed" || f.count("agent.prompt") != 1 {
				t.Fatalf("unexpected first-rejection result: status=%s receipt=%+v prompts=%d", tr.Status, tr.Receipt, f.count("agent.prompt"))
			}
			if !strings.Contains(ev, "代理") || strings.Contains(ev, "鉴权失效") {
				t.Fatalf("unexpected region notice events=%q", ev)
			}
			if sp.routerTurn == nil || !sp.routerTurn.Failed || !sp.routerTurn.Alerted || !sp.routerTurn.RetryAt.IsZero() || sp.routerTurn.FailClass != "region" {
				t.Fatalf("in-memory routerTurn missing region FailClass: %+v", sp.routerTurn)
			}
			if !strings.Contains(sp.routerProblem, "代理") {
				t.Fatalf("in-memory routerProblem missing proxy hint: %q", sp.routerProblem)
			}

			raw, saved := readPersistedRouterTurn(t, sp)
			if raw == "null" || saved == nil || !saved.Failed || !saved.Alerted || saved.FailClass != "region" || !saved.RetryAt.IsZero() {
				t.Fatalf("SQLite kv.router_turn missing FailClass=region: raw=%s parsed=%+v", raw, saved)
			}

			reopened := reopenRouterHub(t, sp)
			reopened.nowFn = func() time.Time { return cur.Add(5 * time.Minute) }
			if reopened.routerTurn == nil || reopened.routerTurn.FailClass != "region" || !reopened.routerTurn.RetryAt.IsZero() || !strings.Contains(reopened.routerProblem, "代理") {
				t.Fatalf("reopened hub lost region classification: turn=%+v problem=%q", reopened.routerTurn, reopened.routerProblem)
			}

			reopened.tick(t.Context())
			if f.count("agent.prompt") != 1 {
				t.Fatalf("reopened hub resent zero-retry region error: prompts=%d", f.count("agent.prompt"))
			}
			rawAfterTick, savedAfterTick := readPersistedRouterTurn(t, reopened)
			if rawAfterTick == "null" || savedAfterTick == nil || savedAfterTick.FailClass != "region" {
				t.Fatalf("tick wiped persisted region FailClass: raw=%s parsed=%+v", rawAfterTick, savedAfterTick)
			}

			// After fixing proxy, a new delivery must reach the idle Router cleanly and clear routerProblem.
			p.sim, p.status, p.onPrompt = true, "idle", nil
			_, nextTr, err := reopened.sayLocked("after proxy switch", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			reopened.tick(t.Context())
			if nextTr.Status != "delivered" || f.count("agent.prompt") != 2 {
				t.Fatalf("subsequent delivery blocked after region rejection: status=%s prompts=%d", nextTr.Status, f.count("agent.prompt"))
			}
			if reopened.routerTurn == nil || reopened.routerTurn.Failed || reopened.routerTurn.FailClass != "" || !slices.Contains(reopened.routerTurn.Triggers, nextTr.ID) {
				t.Fatalf("subsequent delivery did not replace terminal region turn: %+v", reopened.routerTurn)
			}
			if reopened.routerProblem != "" {
				t.Fatalf("subsequent delivery did not clear routerProblem: %q", reopened.routerProblem)
			}
		})
	}
}

func TestExplicitHTTPStatusOverridesPrefixForward505(t *testing.T) {
	for _, tc := range []struct {
		msg      string
		want     routerErrorClass
		wantKind agentStop
	}{
		{"API Error: 505 HTTP Version Not Supported; HTTP 503", routerErrServerTransient, stopBlip},
		{"API Error: 505 HTTP Version Not Supported; HTTP 503 Service Unavailable", routerErrServerTransient, stopBlip},
		{"Send Message Error: 505 HTTP Version Not Supported; HTTP 503", routerErrServerTransient, stopBlip},
		{"API Error: 505 HTTP Version Not Supported; HTTP/1.1 503", routerErrServerTransient, stopBlip},
		{"API Error: 505 HTTP Version Not Supported; status code 503", routerErrServerTransient, stopBlip},
		{"API Error: 505 HTTP Version Not Supported; unexpected status 503", routerErrServerTransient, stopBlip},
		{"API Error: 505 HTTP Version Not Supported", routerErrPermanent, stopBlip},
		{"API Error: HTTP Version Not Supported (505)", routerErrPermanent, stopBlip},
		{"API Error:(413)", routerErrPermanent, stopPayload},
		{"API Error: 413 Payload Too Large; user location is not supported", routerErrPermanent, stopPayload},
	} {
		gotClass, gotKind := classifyRouterFailure(tc.msg)
		if gotClass != tc.want || gotKind != tc.wantKind {
			t.Errorf("classifyRouterFailure(%q) = (%v, %v), want (%v, %v)", tc.msg, gotClass, gotKind, tc.want, tc.wantKind)
		}
	}

	const combo = "API Error: 505 HTTP Version Not Supported; HTTP 503"

	t.Run("settled schedules 20s silent retry and survives reload", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		cur := time.Now().UTC().Add(time.Minute)
		sp.nowFn = func() time.Time { return cur }

		pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
		p := f.panes[pane]
		p.sim = true
		if _, _, err := sp.sayLocked("work", "", "", ""); err != nil {
			t.Fatal(err)
		}
		sp.tick(t.Context())
		entriesBefore := len(sp.st.Entries)

		p.sim, p.status, p.screen = false, "idle", "■ "+combo+"\n❯"
		cur = cur.Add(5 * time.Second)
		sp.routerSettled(t.Context(), pane)

		deadline := cur.Add(20 * time.Second)
		if sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(deadline) || sp.routerTurn.Alerted || len(sp.st.Entries) != entriesBefore {
			t.Fatalf("expected silent 20s retry: turn=%+v newEntries=%d", sp.routerTurn, len(sp.st.Entries)-entriesBefore)
		}

		reopened := reopenRouterHub(t, sp)
		if reopened.routerTurn == nil || !reopened.routerTurn.RetryAt.Equal(deadline) || reopened.routerTurn.Alerted {
			t.Fatalf("reload lost 20s retry deadline: %+v", reopened.routerTurn)
		}
		reopened.nowFn = func() time.Time { return deadline.Add(-time.Millisecond) }
		reopened.routerSettled(t.Context(), pane)
		if f.count("agent.prompt") != 1 {
			t.Fatalf("resent before 20s deadline: prompts=%d", f.count("agent.prompt"))
		}
		reopened.nowFn = func() time.Time { return deadline }
		p.onPrompt = func(s string) { p.said = append(p.said, s); p.seq++ }
		reopened.routerSettled(t.Context(), pane)
		if f.count("agent.prompt") != 2 {
			t.Fatalf("did not resend at 20s deadline: prompts=%d", f.count("agent.prompt"))
		}
	})

	t.Run("existing-turn deliveryRejectedLocked schedules 20s silent retry", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		cur := time.Now().UTC().Add(time.Minute)
		sp.nowFn = func() time.Time { return cur }

		pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
		_, tr, err := sp.sayLocked("work", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		entriesBefore := len(sp.st.Entries)
		sp.mu.Lock()
		sp.routerTurn = &routerTurn{Pane: pane, StartedAt: cur.Add(-time.Second), LastAt: cur.Add(-time.Second), Triggers: []string{"t0"}}
		sp.deliveryRejectedLocked(routerName, pane, []*Trigger{tr}, combo)
		sp.mu.Unlock()

		if tr.Status != "queued" || sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(cur.Add(20*time.Second)) || sp.routerTurn.Alerted || len(sp.st.Entries) != entriesBefore {
			t.Fatalf("expected silent 20s rejected retry: status=%s turn=%+v newEntries=%d", tr.Status, sp.routerTurn, len(sp.st.Entries)-entriesBefore)
		}
	})

	t.Run("first-delivery Prompt rejection schedules 20s silent retry across reload", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		wait := promptConfirmWait
		promptConfirmWait = 800 * time.Millisecond
		t.Cleanup(func() { promptConfirmWait = wait })

		cur := time.Now().UTC().Add(time.Minute)
		sp.nowFn = func() time.Time { return cur }

		pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
		p := f.panes[pane]
		p.sim, p.status, p.screen = false, "idle", "╭────╮\n│ > \n╰────╯"
		p.onPrompt = func(string) {
			p.seq++
			p.screen = "⚠ Send Message Error\n  ⎿  Failed to start a conversation: " + combo + "\n╭────╮\n│ > \n╰────╯"
		}

		_, tr, err := sp.sayLocked("work", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		entriesBefore := len(sp.st.Entries)
		sp.deliver(t.Context(), routerName, []*Trigger{tr})

		deadline := cur.Add(20 * time.Second)
		if tr.Status != "queued" || f.count("agent.prompt") != 1 || sp.routerTurn == nil || !sp.routerTurn.RetryAt.Equal(deadline) || sp.routerTurn.Alerted || len(sp.st.Entries) != entriesBefore {
			t.Fatalf("expected silent 20s first-delivery retry: status=%s prompts=%d turn=%+v newEntries=%d", tr.Status, f.count("agent.prompt"), sp.routerTurn, len(sp.st.Entries)-entriesBefore)
		}

		reopened := reopenRouterHub(t, sp)
		reopened.nowFn = func() time.Time { return deadline.Add(-time.Millisecond) }
		reopened.tick(t.Context())
		if f.count("agent.prompt") != 1 {
			t.Fatalf("resent before 20s deadline after reload: prompts=%d", f.count("agent.prompt"))
		}

		p.sim, p.status, p.onPrompt = true, "idle", nil
		reopened.nowFn = func() time.Time { return deadline }
		reopened.tick(t.Context())
		if f.count("agent.prompt") != 2 {
			t.Fatalf("did not resend at 20s deadline after reload: prompts=%d", f.count("agent.prompt"))
		}
	})
}

func setupFirstRegionRejection(t *testing.T) (*fakeHerdr, *Super, string, time.Time) {
	t.Helper()
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	wait := promptConfirmWait
	promptConfirmWait = 800 * time.Millisecond
	t.Cleanup(func() { promptConfirmWait = wait })

	cur := time.Now().UTC().Add(time.Minute)
	sp.nowFn = func() time.Time { return cur }

	pane := f.add("router", routerLabel, routerName, "agy", sp.routerDir())
	p := f.panes[pane]
	p.log = filepath.Join(t.TempDir(), "existing-session.jsonl")
	if err := os.WriteFile(p.log, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.sim, p.status, p.screen = false, "idle", "╭────╮\n│ > \n╰────╯"
	p.onPrompt = func(string) {
		p.seq++
		p.screen = "⚠ Send Message Error\n  ⎿  Failed to start a conversation: HTTP 400: User location is not supported\n╭────╮\n│ > \n╰────╯"
	}

	_, tr, err := sp.sayLocked("work", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.deliver(t.Context(), routerName, []*Trigger{tr})
	if tr.Status != "failed" || sp.routerTurn == nil || sp.routerTurn.FailClass != "region" {
		t.Fatalf("setup region rejection failed: status=%s turn=%+v", tr.Status, sp.routerTurn)
	}
	return f, sp, pane, cur
}

func TestRegionTerminalTurnPreservesManualSwitchHandover(t *testing.T) {
	f, sp, pane, cur := setupFirstRegionRejection(t)
	reopened := reopenRouterHub(t, sp)
	reopened.nowFn = func() time.Time { return cur.Add(time.Minute) }
	reopened.st.Settings.DreamAt = "off"

	p := f.panes[pane]
	p.sim, p.status, p.onPrompt = true, "idle", nil

	rec := httptest.NewRecorder()
	reopened.s.superSwitchAgent(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"kind":"claude","model":"replacement-model","machine":"","confirm":true}`)))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"handover":true`) || !strings.Contains(rec.Body.String(), `"waiting":false`) {
		t.Fatalf("switch should run memory handover on existing session: code=%d body=%s", rec.Code, rec.Body.String())
	}

	reopened.tick(t.Context())
	if f.count("agent.prompt") != 2 || f.count("workspace.close") != 0 || f.count("agent.start") != 0 {
		t.Fatalf("expected handover prompt without immediate close/start: prompts=%d close=%d start=%d",
			f.count("agent.prompt"), f.count("workspace.close"), f.count("agent.start"))
	}

	// Control: an active failed turn with accepted triggers still skips handover.
	f2 := newFakeHerdr(t)
	sp2 := newRouterTestSuper(t, f2)
	pane2 := f2.add("router", routerLabel, routerName, "agy", sp2.routerDir())
	f2.panes[pane2].log = filepath.Join(t.TempDir(), "active-failed.jsonl")
	if err := os.WriteFile(f2.panes[pane2].log, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sp2.mu.Lock()
	sp2.routerTurn = &routerTurn{Pane: pane2, Triggers: []string{"t1"}, Failed: true, Alerted: true, FailClass: "region"}
	sp2.mu.Unlock()
	rec2 := httptest.NewRecorder()
	sp2.s.superSwitchAgent(rec2, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"kind":"claude","model":"replacement-model","machine":"","confirm":true}`)))
	if rec2.Code != http.StatusAccepted || !strings.Contains(rec2.Body.String(), `"handover":false`) {
		t.Fatalf("active failed turn should still skip handover: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestRegionTerminalTurnClearedOnLateReceiptConfirmation(t *testing.T) {
	f, sp, pane, _ := setupFirstRegionRejection(t)
	reopened := reopenRouterHub(t, sp)

	// Deliver a follow-up whose read-back stays silent so receipt turns "unknown".
	p := f.panes[pane]
	p.sim, p.status, p.screen, p.onPrompt = false, "idle", "╭────╮\n│ > \n╰────╯", nil
	p.dropPrompts = 1

	if _, _, ok := reopened.agentsListed(t.Context()); !ok {
		t.Fatal("agent list failed")
	}
	_, tr2, err := reopened.sayLocked("follow up", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	reopened.deliver(t.Context(), routerName, []*Trigger{tr2})
	expireTestReceipt(t, reopened, tr2, routerName)
	if tr2.Receipt == nil || tr2.Receipt.State != "unknown" {
		t.Fatalf("expected unknown receipt after silent read-back: %+v", tr2.Receipt)
	}
	if !strings.Contains(reopened.routerProblem, "代理") {
		t.Fatalf("expected region problem before late confirmation: %q", reopened.routerProblem)
	}

	// Late confirmation replaces the empty region turn and clears the stale problem.
	reopened.mu.Lock()
	reopened.confirmReceiptLocked(tr2, time.Now())
	problem := reopened.routerProblem
	reopened.mu.Unlock()

	if tr2.Receipt.State != "delivered" || tr2.Status != "delivered" {
		t.Fatalf("late confirmation did not mark delivered: status=%s receipt=%+v", tr2.Status, tr2.Receipt)
	}
	raw, saved := readPersistedRouterTurn(t, reopened)
	if saved == nil || saved.Failed || saved.FailClass != "" || !slices.Contains(saved.Triggers, tr2.ID) {
		t.Fatalf("late confirmation did not replace region turn: raw=%s parsed=%+v", raw, saved)
	}
	if problem != "" {
		t.Fatalf("stale region routerProblem remained after late confirmation: %q", problem)
	}
}

func TestRegionTerminalTurnDoesNotSuppressWatchdog(t *testing.T) {
	f, sp, pane, cur := setupFirstRegionRejection(t)
	reopened := reopenRouterHub(t, sp)
	reopened.nowFn = func() time.Time { return cur.Add(time.Minute) }

	p := f.panes[pane]
	p.sim, p.status, p.screen, p.onPrompt = true, "working", "working on terminal task\n", nil

	list, _, ok := reopened.agentsListed(t.Context())
	if !ok {
		t.Fatal("agent list failed")
	}
	live := reopened.byName(list)

	// First stall triggers nudge (not suppressed by emptyTerminalRegion).
	reopened.watchRouter(t.Context(), live, time.Minute)
	reopened.mu.Lock()
	reopened.routerScreen.since = time.Now().Add(-2 * time.Minute)
	reopened.mu.Unlock()
	reopened.watchRouter(t.Context(), live, time.Minute)

	reopened.mu.Lock()
	nudged := reopened.routerNudged
	reopened.mu.Unlock()
	if !nudged {
		t.Fatal("first stall nudge was suppressed by empty region turn")
	}
	// Wait for the async nudge goroutine to finish cleanly (prevent race with cleanup).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		reopened.mu.Lock()
		sending := reopened.routerSending
		reopened.mu.Unlock()
		if !sending {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Second stall surfaces routerStalledProblem instead of retaining stale proxy hint.
	f.mu.Lock()
	p.status = "working"
	f.mu.Unlock()
	reopened.mu.Lock()
	reopened.routerScreen = screenMark{}
	reopened.mu.Unlock()
	reopened.watchRouter(t.Context(), live, time.Minute)
	reopened.mu.Lock()
	reopened.routerScreen.since = time.Now().Add(-2 * time.Minute)
	reopened.mu.Unlock()
	reopened.watchRouter(t.Context(), live, time.Minute)

	if got := reopened.s.superState(t.Context()).Router.Problem; got != routerStalledProblem {
		t.Fatalf("second stall did not surface routerStalledProblem: got=%q want=%q", got, routerStalledProblem)
	}

	// Control: an active failed turn with triggers still suppresses watchdog.
	f2 := newFakeHerdr(t)
	sp2 := newRouterTestSuper(t, f2)
	pane2 := f2.add("router", routerLabel, routerName, "claude", sp2.routerDir())
	f2.panes[pane2].sim, f2.panes[pane2].status, f2.panes[pane2].screen = true, "working", "stuck output\n"
	sp2.mu.Lock()
	sp2.routerTurn = &routerTurn{Pane: pane2, Triggers: []string{"t1"}, Failed: true, Alerted: true, FailClass: "region"}
	sp2.routerProblem = sp2.routerTurn.problem()
	sp2.routerNudged = true
	sp2.mu.Unlock()
	list2, _, ok := sp2.agentsListed(t.Context())
	if !ok {
		t.Fatal("control agent list failed")
	}
	live2 := sp2.byName(list2)
	sp2.watchRouter(t.Context(), live2, time.Minute)
	sp2.mu.Lock()
	sp2.routerScreen.since = time.Now().Add(-2 * time.Minute)
	sp2.mu.Unlock()
	sp2.watchRouter(t.Context(), live2, time.Minute)
	if got := sp2.s.superState(t.Context()).Router.Problem; got == routerStalledProblem {
		t.Fatalf("active failed turn should still suppress watchdog: got=%q", got)
	}
}
