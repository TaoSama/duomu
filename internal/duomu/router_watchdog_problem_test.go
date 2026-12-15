package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func triggerTwoWatchdogStalls(t *testing.T, f *fakeHerdr, sp *Super, pane string) {
	t.Helper()
	f.mu.Lock()
	p := f.panes[pane]
	p.sim, p.status, p.screen, p.onPrompt = true, "working", "working step\n", nil
	f.mu.Unlock()

	list, _, ok := sp.agentsListed(t.Context())
	if !ok {
		t.Fatal("agent list failed")
	}
	live := sp.byName(list)

	// First stall: sends Escape + nudge prompt.
	sp.watchRouter(t.Context(), live, time.Minute)
	sp.mu.Lock()
	sp.routerScreen.since = time.Now().Add(-2 * time.Minute)
	sp.mu.Unlock()
	sp.watchRouter(t.Context(), live, time.Minute)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		sending := sp.routerSending
		sp.mu.Unlock()
		if !sending {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Second stall: sets routerStalledProblem while keeping Router working.
	f.mu.Lock()
	p.status = "working"
	f.mu.Unlock()
	sp.mu.Lock()
	sp.routerScreen = screenMark{}
	sp.mu.Unlock()
	sp.watchRouter(t.Context(), live, time.Minute)
	sp.mu.Lock()
	sp.routerScreen.since = time.Now().Add(-2 * time.Minute)
	sp.mu.Unlock()
	sp.watchRouter(t.Context(), live, time.Minute)

	if got := sp.s.superState(t.Context()).Router.Problem; got != routerStalledProblem {
		t.Fatalf("expected routerStalledProblem after 2 stalls, got %q", got)
	}
}

func TestLateReceiptConfirmationPreservesWatchdogStalledProblem(t *testing.T) {
	for _, withRegion := range []bool{false, true} {
		name := "without_prior_region_turn"
		if withRegion {
			name = "with_prior_region_turn"
		}
		t.Run(name, func(t *testing.T) {
			var (
				f    *fakeHerdr
				sp   *Super
				pane string
			)
			if withRegion {
				f, sp, pane, _ = setupFirstRegionRejection(t)
				sp = reopenRouterHub(t, sp)
			} else {
				isolateHistory(t)
				f = newFakeHerdr(t)
				sp = newRouterTestSuper(t, f)
				wait := promptConfirmWait
				promptConfirmWait = 800 * time.Millisecond
				t.Cleanup(func() { promptConfirmWait = wait })
				pane = f.add("router", routerLabel, routerName, "agy", sp.routerDir())
				f.panes[pane].log = filepath.Join(t.TempDir(), "session.jsonl")
				if err := os.WriteFile(f.panes[pane].log, []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// Produce an unknown receipt from a silent read-back.
			f.mu.Lock()
			p := f.panes[pane]
			p.sim, p.status, p.screen, p.onPrompt = false, "idle", "╭────╮\n│ > \n╰────╯", nil
			p.dropPrompts = 1
			f.mu.Unlock()

			if _, _, ok := sp.agentsListed(t.Context()); !ok {
				t.Fatal("agent list failed")
			}
			_, tr, err := sp.sayLocked("check status", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.deliver(t.Context(), routerName, []*Trigger{tr})
			expireTestReceipt(t, sp, tr, routerName)
			if tr.Receipt == nil || tr.Receipt.State != "unknown" {
				t.Fatalf("expected unknown receipt, got %+v", tr.Receipt)
			}

			// Router enters working and hits two watchdog stalls -> routerStalledProblem.
			triggerTwoWatchdogStalls(t, f, sp, pane)

			// Late confirmation via real POST /api/super/reply while Router is still working.
			rec := httptest.NewRecorder()
			sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(
				`{"thread":"chat:main","re":"`+tr.ID+`","text":"progress update"}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("superReply = %d: %s", rec.Code, rec.Body.String())
			}

			if tr.Receipt.State != "delivered" || tr.Status != "delivered" {
				t.Fatalf("late reply did not confirm receipt: status=%s receipt=%+v", tr.Status, tr.Receipt)
			}
			raw, saved := readPersistedRouterTurn(t, sp)
			if saved == nil || saved.Failed || saved.FailClass != "" || !slices.Contains(saved.Triggers, tr.ID) {
				t.Fatalf("SQLite router_turn missing confirmed trigger: raw=%s parsed=%+v", raw, saved)
			}
			if got := sp.s.superState(t.Context()).Router.Problem; got != routerStalledProblem {
				t.Fatalf("late receipt cleared active routerStalledProblem: got=%q want=%q", got, routerStalledProblem)
			}

			// Switch request must still see routerStalledProblem and skip handover.
			sw := httptest.NewRecorder()
			sp.s.superSwitchAgent(sw, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
				`{"kind":"claude","model":"replacement-model","machine":"","confirm":true}`)))
			if sw.Code != http.StatusAccepted || !strings.Contains(sw.Body.String(), `"handover":false`) {
				t.Fatalf("stalled Router should still skip handover: code=%d body=%s", sw.Code, sw.Body.String())
			}
		})
	}
}

func TestNormalDeliveryConfirmationPreservesWatchdogStalledProblem(t *testing.T) {
	for _, withRegion := range []bool{false, true} {
		name := "without_prior_region_turn"
		if withRegion {
			name = "with_prior_region_turn"
		}
		t.Run(name, func(t *testing.T) {
			isolateHistory(t)
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
			f.panes[pane].log = filepath.Join(t.TempDir(), "claude-session.jsonl")
			if err := os.WriteFile(f.panes[pane].log, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if withRegion {
				sp.mu.Lock()
				turn := &routerTurn{Pane: pane, Failed: true, Alerted: true, FailClass: "region", FailReason: "HTTP 400: User location is not supported"}
				if !sp.saveRouterProgressLocked(turn, false) {
					sp.mu.Unlock()
					t.Fatal("save region turn")
				}
				sp.routerProblem = turn.problem()
				sp.mu.Unlock()
			}

			// Watchdog reaches second stall while Claude Router is working.
			triggerTwoWatchdogStalls(t, f, sp, pane)

			// Claude accepts a mid-turn chat message while working.
			_, tr, err := sp.sayLocked("mid-turn chat", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			if tr.Status != "delivered" {
				t.Fatalf("expected mid-turn message delivered, got status=%s", tr.Status)
			}
			if got := sp.s.superState(t.Context()).Router.Problem; got != routerStalledProblem {
				t.Fatalf("normal delivery cleared active routerStalledProblem: got=%q want=%q", got, routerStalledProblem)
			}
		})
	}
}
