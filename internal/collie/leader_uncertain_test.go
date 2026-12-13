package collie

import (
	"testing"
	"time"
)

func newUncertainLeaderForRecheck(t *testing.T, primitive string, sentAgo time.Duration) (*Super, *fakeHerdr, leaderRun) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)

	run := addLeaderTreeRun(t, sp, "uncertain", "")
	run.Kind, run.Primitive = "claude", primitive
	run.State = "uncertain"
	run.SentAt = time.Now().Add(-sentAgo)
	pane := f.add(run.Workspace, run.Name, run.Name, "claude", "/")
	run.Pane = pane
	f.panes[pane].screen = "──────────────\n❯\n──────────────\n"
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	return sp, f, run
}

func settleLeaderTicks(t *testing.T, sp *Super) {
	t.Helper()
	sp.tickLeaders(t.Context())
	deadline := time.Now().Add(5 * time.Second)
	for {
		sp.mu.Lock()
		busy := len(sp.leaders.busy)
		sp.mu.Unlock()
		if busy == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("leader recheck tick did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}

func assertNoLeaderResend(t *testing.T, f *fakeHerdr) {
	t.Helper()
	for _, method := range []string{"agent.prompt", "pane.send_text", "pane.send_keys"} {
		if n := f.count(method); n != 0 {
			t.Fatalf("%s calls = %d, recheck must be read-only", method, n)
		}
	}
}

func TestLeaderUncertainRecheckAcceptsLateReceiptWithoutResend(t *testing.T) {
	for _, tc := range []struct {
		name      string
		primitive string
		receipt   string
	}{
		{name: "goal", primitive: "/goal", receipt: "● Goal active Objective: check build\n"},
		{name: "loop", primitive: "/loop", receipt: "● CronCreate(*/2 * * * *: check)\n  ⎿  Scheduled 56adf098 (Every 2 minutes)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, run := newUncertainLeaderForRecheck(t, tc.primitive, leaderActivationWindow+time.Second)
			settleLeaderTicks(t, sp)
			if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
				t.Fatalf("initial screen changed state to %q", got.State)
			}

			f.panes[run.Pane].screen = tc.receipt
			sp.mu.Lock()
			sp.leaders.recheckAt[run.ID] = time.Time{}
			sp.mu.Unlock()
			settleLeaderTicks(t, sp)

			got := sp.leaders.runs[run.ID]
			if got.State != "running" || got.Evidence != "已收到原生回执" {
				t.Fatalf("late receipt state = %q evidence = %q, want running/已收到原生回执", got.State, got.Evidence)
			}
			assertNoLeaderResend(t, f)
		})
	}
}

func TestLeaderUncertainRecheckWithoutReceiptStaysUncertainAndThrottled(t *testing.T) {
	for _, primitive := range []string{"/goal", "/loop", "/ultracode"} {
		t.Run(primitive, func(t *testing.T) {
			sp, f, run := newUncertainLeaderForRecheck(t, primitive, leaderActivationWindow+time.Second)
			before := f.count("pane.read")
			settleLeaderTicks(t, sp)
			if f.count("pane.read") == before {
				t.Fatal("uncertain run was not read")
			}
			if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
				t.Fatalf("no-receipt state = %q, want uncertain", got.State)
			}
			assertNoLeaderResend(t, f)

			afterFirst := f.count("pane.read")
			settleLeaderTicks(t, sp)
			if f.count("pane.read") != afterFirst {
				t.Fatalf("second immediate tick reread the pane: %d -> %d", afterFirst, f.count("pane.read"))
			}
		})
	}
}

func TestLeaderUncertainRecheckStopsAtWindow(t *testing.T) {
	sp, f, run := newUncertainLeaderForRecheck(t, "/loop", leaderUncertainRecheckWindow+time.Minute)
	before := f.count("pane.read")
	settleLeaderTicks(t, sp)
	if f.count("pane.read") != before {
		t.Fatal("run past the recheck window was read")
	}
	if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
		t.Fatalf("state = %q, want uncertain after the window", got.State)
	}
	assertNoLeaderResend(t, f)
}
