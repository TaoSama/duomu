package collie

import (
	"testing"
	"time"
)

func TestLeaderUncertainRecheckNoopSkipsWriteAndNotify(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	reviewLeaderSetup(t, sp)

	run := addLeaderTreeRun(t, sp, "uncertain-noop", "")
	run.Kind, run.Primitive = "claude", "/goal"
	run.State = "activating"
	run.SentAt = time.Now().Add(-leaderActivationWindow - time.Second)
	run.NativeEvidence = 1
	pane := f.add(run.Workspace, run.Name, run.Name, "claude", "/")
	run.Pane = pane
	const oldReceipt = "● Goal active Objective: old\n"
	f.panes[pane].screen = oldReceipt
	if err := sp.saveLeaderLocked(&run, nil); err != nil {
		t.Fatal(err)
	}

	statements := []string{
		`CREATE TABLE leader_test_writes (target TEXT NOT NULL, action TEXT NOT NULL)`,
		`CREATE TRIGGER leader_test_runs_insert AFTER INSERT ON leader_runs
		 BEGIN INSERT INTO leader_test_writes VALUES ('leader_runs', 'insert'); END`,
		`CREATE TRIGGER leader_test_runs_update AFTER UPDATE ON leader_runs
		 BEGIN INSERT INTO leader_test_writes VALUES ('leader_runs', 'update'); END`,
		`CREATE TRIGGER leader_test_ops_insert AFTER INSERT ON leader_ops
		 BEGIN INSERT INTO leader_test_writes VALUES ('leader_ops', 'insert'); END`,
		`CREATE TRIGGER leader_test_ops_update AFTER UPDATE ON leader_ops
		 BEGIN INSERT INTO leader_test_writes VALUES ('leader_ops', 'update'); END`,
	}
	for _, statement := range statements {
		if _, err := sp.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	writeCount := func() int {
		t.Helper()
		var n int
		if err := sp.db.QueryRow(`SELECT count(*) FROM leader_test_writes`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	resetWrites := func() {
		t.Helper()
		if _, err := sp.db.Exec(`DELETE FROM leader_test_writes`); err != nil {
			t.Fatal(err)
		}
	}

	updates, unsubscribe := sp.subscribe()
	defer unsubscribe()
	drainUpdates := func() {
		for {
			select {
			case <-updates:
				continue
			default:
				return
			}
		}
	}

	// Travel through the real activation timeout before measuring no-op reads.
	settleLeaderTicks(t, sp)
	if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
		t.Fatalf("activating timeout state = %q, want uncertain", got.State)
	}
	sp.mu.Lock()
	next := sp.leaders.recheckAt[run.ID]
	sp.mu.Unlock()
	if next.IsZero() {
		t.Fatal("entering uncertain did not schedule the first throttled recheck")
	}
	drainUpdates()
	resetWrites()

	sp.mu.Lock()
	sp.leaders.recheckAt[run.ID] = time.Time{}
	sp.mu.Unlock()
	settleLeaderTicks(t, sp)
	if got := sp.leaders.runs[run.ID]; got.State != "uncertain" {
		t.Fatalf("unchanged screen state = %q, want uncertain", got.State)
	}
	if n := writeCount(); n != 0 {
		t.Fatalf("no-new-receipt recheck wrote %d audited rows", n)
	}
	select {
	case <-updates:
		t.Fatal("no-new-receipt recheck notified subscribers")
	default:
	}

	f.panes[pane].screen = oldReceipt + "● Goal active Objective: new\n"
	sp.mu.Lock()
	sp.leaders.recheckAt[run.ID] = time.Time{}
	sp.mu.Unlock()
	settleLeaderTicks(t, sp)
	if got := sp.leaders.runs[run.ID]; got.State != "running" {
		t.Fatalf("new receipt state = %q, want running", got.State)
	}
	if writeCount() == 0 {
		t.Fatal("running confirmation did not write leader state")
	}
	select {
	case <-updates:
	default:
		t.Fatal("running confirmation did not notify subscribers")
	}
	assertNoLeaderResend(t, f)
}
