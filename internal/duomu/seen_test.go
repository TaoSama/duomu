package duomu

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSeenPanes(t *testing.T) {
	var sp seenPanes
	if got := sp.status("p1", "done"); got != "done" {
		t.Fatalf("unseen done: %s", got)
	}
	time.Sleep(time.Millisecond)
	sp.mark("p1")
	if got := sp.status("p1", "done"); got != "idle" {
		t.Fatalf("seen done: %s", got)
	}
	// It works again and finishes again: new news, not seen yet.
	sp.status("p1", "working")
	time.Sleep(time.Millisecond)
	if got := sp.status("p1", "done"); got != "done" {
		t.Fatalf("done again: %s", got)
	}
	// Open while it is still working: finishing after that is still news.
	sp.status("p2", "working")
	sp.mark("p2")
	time.Sleep(time.Millisecond)
	if got := sp.status("p2", "done"); got != "done" {
		t.Fatalf("seen before it finished: %s", got)
	}
}

func TestSeenPanesPersistenceAcrossRestartAndReconnect(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	newSP := func() *seenPanes {
		sp := &seenPanes{now: func() time.Time { return now }}
		sp.attachDB(db)
		return sp
	}

	// 1. Initial sync: local pane w1:p1 and remote pane w2:p1@remote are working.
	sp := newSP()
	sp.observe("w1:p1", "working", seenRound{Session: "s-local", CompletionSeq: 0, HasAgent: true})
	sp.observe("w2:p1@remote", "working", seenRound{Session: "s-remote", CompletionSeq: 0, HasAgent: true})
	sp.finishSync(
		map[string]bool{"w1:p1": true, "w2:p1@remote": true},
		map[string]bool{"": true, "remote": true},
		map[string]bool{"": true, "remote": true},
	)

	// 2. Both panes finish round 1 at T1 and T2.
	now = now.Add(2 * time.Minute)
	tLocalDone := now
	st, ds := sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 1, HasAgent: true})
	if st != "done" || !ds.Equal(tLocalDone) {
		t.Fatalf("local done round 1: got (%q, %v), want (done, %v)", st, ds, tLocalDone)
	}

	now = now.Add(3 * time.Minute)
	tRemoteDone := now
	st, ds = sp.observe("w2:p1@remote", "done", seenRound{Session: "s-remote", CompletionSeq: 1, HasAgent: true})
	if st != "done" || !ds.Equal(tRemoteDone) {
		t.Fatalf("remote done round 1: got (%q, %v), want (done, %v)", st, ds, tRemoteDone)
	}

	// 3. Hub restarts at T+10m: both unread panes MUST restore original done_since, not T+10m.
	now = now.Add(10 * time.Minute)
	sp = newSP()
	st, ds = sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 1, HasAgent: true})
	if st != "done" || !ds.Equal(tLocalDone) {
		t.Fatalf("after restart local done_since: got (%q, %v), want (done, %v)", st, ds, tLocalDone)
	}
	st, ds = sp.observe("w2:p1@remote", "done", seenRound{Session: "s-remote", CompletionSeq: 1, HasAgent: true})
	if st != "done" || !ds.Equal(tRemoteDone) {
		t.Fatalf("after restart remote done_since: got (%q, %v), want (done, %v)", st, ds, tRemoteDone)
	}
	sp.finishSync(
		map[string]bool{"w1:p1": true, "w2:p1@remote": true},
		map[string]bool{"": true, "remote": true},
		map[string]bool{"": true, "remote": true},
	)

	// 4. Remote node disconnects (offline), then reconnects 15m later:
	// pruning must NOT drop offline panes, and reconnect must restore original done_since.
	now = now.Add(5 * time.Minute)
	sp.finishSync(
		map[string]bool{"w1:p1": true},
		map[string]bool{"": true},
		map[string]bool{"": true, "remote": false},
	)
	now = now.Add(15 * time.Minute)
	st, ds = sp.observe("w2:p1@remote", "done", seenRound{Session: "s-remote", CompletionSeq: 1, HasAgent: true})
	if st != "done" || !ds.Equal(tRemoteDone) {
		t.Fatalf("after node reconnect remote done_since: got (%q, %v), want (done, %v)", st, ds, tRemoteDone)
	}
	sp.finishSync(
		map[string]bool{"w1:p1": true, "w2:p1@remote": true},
		map[string]bool{"": true, "remote": true},
		map[string]bool{"": true, "remote": true},
	)

	// 5. User reads w1:p1 -> hub restarts -> herdr still reports done for round 1 -> MUST stay idle (no resurrection).
	now = now.Add(2 * time.Minute)
	sp.mark("w1:p1")
	st, ds = sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 1, HasAgent: true})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("immediately after mark seen: got (%q, %v), want (idle, zero)", st, ds)
	}
	now = now.Add(10 * time.Minute)
	sp = newSP()
	st, ds = sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 1, HasAgent: true})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("after restart already-seen round resurrected: got (%q, %v), want (idle, zero)", st, ds)
	}
	sp.finishSync(
		map[string]bool{"w1:p1": true, "w2:p1@remote": true},
		map[string]bool{"": true, "remote": true},
		map[string]bool{"": true, "remote": true},
	)

	// 6. w1:p1 runs again (working) and completes round 2 -> MUST write a new done_since.
	now = now.Add(4 * time.Minute)
	sp.observe("w1:p1", "working", seenRound{Session: "s-local", CompletionSeq: 1, HasAgent: true})
	now = now.Add(3 * time.Minute)
	tLocalRound2 := now
	st, ds = sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 2, HasAgent: true})
	if st != "done" || !ds.Equal(tLocalRound2) {
		t.Fatalf("round 2 completion: got (%q, %v), want (done, %v)", st, ds, tLocalRound2)
	}

	// 7. w1:p1 completes round 3 while hub was down (completion_seq jumps 2 -> 3 without observed working):
	// MUST recognize new unread round on baseline pass without stamping hub restart clock as done_since.
	sp.mark("w1:p1")
	now = now.Add(8 * time.Minute)
	sp = newSP()
	st, ds = sp.observe("w1:p1", "done", seenRound{Session: "s-local", CompletionSeq: 3, HasAgent: true})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("offline round 3 completion: got (%q, %v), want (done, zero)", st, ds)
	}
}

func TestSeenPanesColdStartAndPruning(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	newSP := func() *seenPanes {
		sp := &seenPanes{now: func() time.Time { return now }}
		sp.attachDB(db)
		return sp
	}

	// Cold start: pane is already "done" with no DB history. Must NOT stamp time.Now() as done_since.
	sp := newSP()
	st, ds := sp.observe("w9:p1", "done", seenRound{Session: "", CompletionSeq: 4, HasAgent: true})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("cold-start done pane stamped fake done_since: got (%q, %v), want (done, zero)", st, ds)
	}
	sp.finishSync(map[string]bool{"w9:p1": true}, map[string]bool{"": true}, map[string]bool{"": true})

	// Late-arriving session ID on the same round must backfill without stamping done_since.
	now = now.Add(time.Minute)
	st, ds = sp.observe("w9:p1", "done", seenRound{Session: "sess-9", CompletionSeq: 4, HasAgent: true})
	if st != "done" || !ds.IsZero() {
		t.Fatalf("session backfill changed cold-start done_since: got (%q, %v), want (done, zero)", st, ds)
	}

	// Marking cold-start done pane seen persists across restart and prevents resurrection.
	sp.mark("w9:p1")
	now = now.Add(5 * time.Minute)
	sp = newSP()
	st, ds = sp.observe("w9:p1", "done", seenRound{Session: "sess-9", CompletionSeq: 4, HasAgent: true})
	if st != "idle" || !ds.IsZero() {
		t.Fatalf("cold-start seen pane resurrected after restart: got (%q, %v), want (idle, zero)", st, ds)
	}
	sp.finishSync(map[string]bool{"w9:p1": true}, map[string]bool{"": true}, map[string]bool{"": true})

	// Once closed on an online machine, finishSync prunes the record from memory and DB.
	sp.finishSync(map[string]bool{}, map[string]bool{"": true}, map[string]bool{"": true})
	sp = newSP()
	if len(sp.entries) != 0 {
		t.Fatalf("expected pruned pane_seen table, still have %d entries", len(sp.entries))
	}
}

func TestFanOutAcceptsHerdrTypedListEnvelope(t *testing.T) {
	codex := "codex"
	h := newHerdr("", "hub", t.TempDir())
	h.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "workspace.list":
			return map[string]any{"type": "workspace_list", "workspaces": []Workspace{}}, nil
		case "pane.list":
			return map[string]any{
				"type":  "pane_list",
				"panes": []Pane{{ID: "w1:p1", WorkspaceID: "w1", Agent: &codex, AgentStatus: "done"}},
			}, nil
		case "agent.list":
			return map[string]any{"type": "agent_list", "agents": []Agent{}}, nil
		default:
			return nil, &HerdrError{Code: "unknown", Message: method}
		}
	})

	ctx := context.Background()
	ws, err := h.Workspaces(ctx)
	if err != nil {
		t.Fatalf("Workspaces with type envelope failed: %v", err)
	}
	if len(ws) != 0 {
		t.Fatalf("expected 0 workspaces, got %d", len(ws))
	}
	panes, answered, err := h.PanesListed(ctx)
	if err != nil {
		t.Fatalf("PanesListed with type envelope failed: %v", err)
	}
	if !answered[""] || len(panes) != 1 || panes[0].ID != "w1:p1" {
		t.Fatalf("unexpected PanesListed result: answered=%v panes=%+v", answered, panes)
	}
	if ms := h.Machines(); len(ms) == 0 || !ms[0].Online {
		t.Fatalf("expected local machine online after valid typed herdr responses: %+v", ms)
	}
	if _, err := h.Agents(ctx); err != nil {
		t.Fatalf("Agents with type envelope failed: %v", err)
	}

	// Missing list key or non-array value must still be rejected as an error.
	hBad := newHerdr("", "hub", t.TempDir())
	hBad.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		return map[string]any{"type": "pane_list", "panes": "not-an-array"}, nil
	})
	if _, _, err := hBad.PanesListed(ctx); err == nil {
		t.Fatalf("expected error for non-array panes field")
	}
}
