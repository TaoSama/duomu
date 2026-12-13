package collie

import (
	"context"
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
	// Fixtures start already uncertain; let their first scheduled read run now.
	sp.mu.Lock()
	sp.leaders.recheckAt[run.ID] = time.Time{}
	sp.mu.Unlock()
	return sp, f, run
}

func settleLeaderTicks(t *testing.T, sp *Super) {
	t.Helper()
	sp.tickLeaders(t.Context())
	waitUntil(t, 5*time.Second, func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(sp.leaders.busy) == 0
	})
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
		{name: "loop legacy created", primitive: "/loop", receipt: "● Scheduled job abcd created\n"},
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
	for _, primitive := range []string{"/goal", "/loop"} {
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

func TestLeaderUncertainRecheckSkipsTypesWithoutScreenReceipts(t *testing.T) {
	for _, primitive := range []string{"/ultracode", ""} {
		t.Run(primitive, func(t *testing.T) {
			sp, f, run := newUncertainLeaderForRecheck(t, primitive, leaderActivationWindow+time.Second)
			before := f.count("pane.read")
			sp.tickLeaders(t.Context())
			sp.mu.Lock()
			_, busy := sp.leaders.busy[run.ID]
			sp.mu.Unlock()
			if busy {
				t.Fatal("unsupported uncertain run claimed leader I/O")
			}
			if id, admitted := sp.claimLeaderPaneInput(run.Pane); !admitted {
				t.Fatal("unsupported uncertain run blocked human input with 409")
			} else if id != "" {
				sp.releaseLeaderIO(id)
			}
			if f.count("pane.read") != before {
				t.Fatal("unsupported uncertain run read the pane")
			}
			if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
				t.Fatalf("state = %q, want uncertain", got.State)
			}
			assertNoLeaderResend(t, f)
		})
	}
}

func TestLeaderUncertainRecheckPrecedesPreparedChildReport(t *testing.T) {
	sp, f, run := newUncertainLeaderForRecheck(t, "/goal", leaderActivationWindow+time.Second)
	f.panes[run.Pane].status = "working"
	f.panes[run.Pane].screen = "● Goal active Objective: check build\n"
	child := addLeaderTreeRun(t, sp, "child-report", run.ID)
	op := leaderOp{Actor: child.ID, Request: "child-report-1", Action: "report", State: "prepared", Target: run.ID, Text: "child result"}
	if err := sp.saveLeaderLocked(nil, &op); err != nil {
		t.Fatal(err)
	}

	settleLeaderTicks(t, sp)
	if got := sp.leaders.runs[run.ID]; got.State != "running" {
		t.Fatalf("prepared child report starved the due receipt check: state=%q", got.State)
	}
	assertNoLeaderResend(t, f)
}

func TestLeaderUncertainRecheckRejectsFailedReceipts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		primitive string
		screen    string
	}{
		{name: "goal not active", primitive: "/goal", screen: "● No Active Goal found.\n"},
		{name: "goal set failed", primitive: "/goal", screen: "● Goal set failed: permission denied\n"},
		{name: "loop invalid expression", primitive: "/loop", screen: "● Scheduled job failed: invalid expression\n"},
		{name: "loop failed status", primitive: "/loop", screen: "● Scheduled job failed\n"},
		{name: "loop legacy failed id", primitive: "/loop", screen: "● Scheduled task failed.\n"},
		{name: "loop not created without was", primitive: "/loop", screen: "● Scheduled job not created\n"},
		{name: "loop cron not created", primitive: "/loop", screen: "● cron task not created\n"},
		{name: "loop cron never created", primitive: "/loop", screen: "● cron job never created\n"},
		{name: "loop tab negated creation", primitive: "/loop", screen: "● Scheduled job\tnot created\n"},
		{name: "loop was not created", primitive: "/loop", screen: "● Scheduled job was not created.\n"},
		{name: "loop recurring task not created", primitive: "/loop", screen: "● Scheduled recurring task not created: permission denied\n"},
		{name: "loop task pending", primitive: "/loop", screen: "● Scheduled task pending.\n"},
		{name: "loop job disabled", primitive: "/loop", screen: "● Scheduled job disabled.\n"},
		{name: "loop recurring job disabled", primitive: "/loop", screen: "● Scheduled recurring job disabled.\n"},
		{name: "loop bare legacy id", primitive: "/loop", screen: "● Scheduled task abcd\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, run := newUncertainLeaderForRecheck(t, tc.primitive, leaderActivationWindow+time.Second)
			f.panes[run.Pane].screen = tc.screen
			settleLeaderTicks(t, sp)
			if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
				t.Fatalf("failure receipt changed state to %q (%q)", got.State, got.Evidence)
			}
			assertNoLeaderResend(t, f)
		})
	}
}

func TestLeaderUncertainReadResultAfterDeadlineIsIgnored(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sentAgo  time.Duration
		canceled bool
	}{
		{name: "read crossed recheck window", sentAgo: leaderUncertainRecheckWindow + 50*time.Millisecond},
		{name: "context canceled", sentAgo: time.Second, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, run := newUncertainLeaderForRecheck(t, "/loop", time.Second)
			run.SentAt = time.Now().Add(-tc.sentAgo)
			ctx := t.Context()
			if tc.canceled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			sp.reconcileLeaderRead(ctx, run, true, "● Scheduled 56adf098 (Every 2 minutes)\n")
			if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
				t.Fatalf("late read result changed state to %q", got.State)
			}
			assertNoLeaderResend(t, f)
		})
	}
}

func TestLeaderUncertainRecheckContextEndsAtWindow(t *testing.T) {
	sp, f, run := newUncertainLeaderForRecheck(t, "/goal", leaderUncertainRecheckWindow-time.Second)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f.readEntered = entered
	f.readGate = release
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	sp.tickLeaders(t.Context())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("recheck did not reach pane.read")
	}
	waitUntil(t, 5*time.Second, func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return !sp.leaders.busy[run.ID]
	})
	close(release)
	if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
		t.Fatalf("blocked recheck changed state to %q", got.State)
	}
	if n := f.count("agent.get"); n != 0 {
		t.Fatalf("uncertain recheck made %d agent.get calls, want 0", n)
	}
}

func TestLeaderStoppingStillSettlesPreparedOpBeforeClose(t *testing.T) {
	sp, f, run := newUncertainLeaderForRecheck(t, "/goal", time.Second)
	run.State = "stopping"
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}
	op := leaderOp{Actor: "child-report", Request: "stop-order", Action: "report", State: "prepared", Target: run.ID, Text: "child result"}
	if err := sp.saveLeaderLocked(nil, &op); err != nil {
		t.Fatal(err)
	}

	settleLeaderTicks(t, sp)
	if got := sp.leaders.runs[run.ID]; got.State != "stopped" {
		t.Fatalf("stopping run state = %q, want stopped", got.State)
	}
	var state string
	if err := sp.db.QueryRow(`SELECT json_extract(data, '$.state') FROM leader_ops WHERE actor_instance = ? AND request_id = ?`, op.Actor, op.Request).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "uncertain" {
		t.Fatalf("prepared op state = %q, want uncertain during revoked stop", state)
	}
	assertNoLeaderResend(t, f)
}

func TestLeaderUncertainRecheckStopsAtWindow(t *testing.T) {
	sp, f, run := newUncertainLeaderForRecheck(t, "/loop", leaderUncertainRecheckWindow+time.Minute)
	sp.mu.Lock()
	sp.leaders.recheckAt[run.ID] = time.Now()
	sp.mu.Unlock()
	before := f.count("pane.read")
	settleLeaderTicks(t, sp)
	if f.count("pane.read") != before {
		t.Fatal("run past the recheck window was read")
	}
	sp.mu.Lock()
	_, retained := sp.leaders.recheckAt[run.ID]
	sp.mu.Unlock()
	if retained {
		t.Fatal("expired recheck throttle was retained")
	}
	if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
		t.Fatalf("state = %q, want uncertain after the window", got.State)
	}
	assertNoLeaderResend(t, f)
}
