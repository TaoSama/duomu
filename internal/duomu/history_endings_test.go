package duomu

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

// resetGlobalHistory isolates tests that call remember, which writes the
// package-global ended-session list.
func resetGlobalHistory(t *testing.T) {
	t.Helper()
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.list, history.loaded = nil, true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
}

func lifecycleRow(t *testing.T, s *Server, machine, kind, session string) (stopped int64, reason string) {
	t.Helper()
	err := s.currentSuper().db.QueryRow(
		`SELECT stopped, stop_reason FROM session_lifecycle WHERE key=?`,
		sessionKey(machine, kind, session),
	).Scan(&stopped, &reason)
	if err != nil {
		t.Fatalf("load lifecycle row: %v", err)
	}
	return stopped, reason
}

func TestWriteStoppedProtectsAuthoritativeReasonAndClosureTime(t *testing.T) {
	s := lifecycleFixture(t)
	const machine, kind, session = "node-a", "codex", "sess-1"

	first := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	s.recordStopped(&Ended{Kind: kind, Machine: machine, Session: session, Ended: first, StopReason: "hibernated"})

	// A stale watchEndings detection arrives later with an empty reason. On the
	// old UPSERT it wiped the hibernation reason and moved stopped to the later
	// sampling timestamp.
	later := first.Add(10 * time.Second)
	s.recordStopped(&Ended{Kind: kind, Machine: machine, Session: session, Ended: later})
	stopped, reason := lifecycleRow(t, s, machine, kind, session)
	if reason != "hibernated" {
		t.Fatalf("authoritative stop reason overwritten: %q", reason)
	}
	if stopped != first.UnixMilli() {
		t.Fatalf("real close time lost: got %d want %d", stopped, first.UnixMilli())
	}

	// A fresh non-empty reason still wins for the same closed generation.
	s.recordStopped(&Ended{Kind: kind, Machine: machine, Session: session, Ended: later.Add(time.Second), StopReason: "runtime_error"})
	if _, reason = lifecycleRow(t, s, machine, kind, session); reason != "runtime_error" {
		t.Fatalf("newer explicit reason must replace the old one: %q", reason)
	}

	// After the session runs again its stopped marker clears, so its next real
	// closure records the new timestamp instead of keeping the old one.
	s.recordSessionRunning(kind, machine, session)
	reclosed := time.Now().Truncate(time.Millisecond)
	s.recordStopped(&Ended{Kind: kind, Machine: machine, Session: session, Ended: reclosed, StopReason: ""})
	stopped, reason = lifecycleRow(t, s, machine, kind, session)
	if stopped != reclosed.UnixMilli() || reason != "" {
		t.Fatalf("re-closed session should take the fresh stop, got (%d,%q)", stopped, reason)
	}
}

func TestRememberPreservesAuthoritativeClosure(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, kind, session = "node-a", "codex", "sess-2"

	closedAt := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	s.remember(&Ended{Kind: kind, Machine: machine, Session: session, Ended: closedAt, StopReason: "hibernated"})
	s.remember(&Ended{Kind: kind, Machine: machine, Session: session, Ended: closedAt.Add(6 * time.Second)})

	history.Lock()
	var got *Ended
	for _, e := range history.list {
		if e.Kind == kind && e.Session == session && e.Machine == machine {
			got = e
		}
	}
	history.Unlock()
	if got == nil {
		t.Fatal("history entry missing")
	}
	if got.StopReason != "hibernated" {
		t.Fatalf("hibernation reason lost in history: %q", got.StopReason)
	}
	if !got.Ended.Equal(closedAt) {
		t.Fatalf("real close time lost in history: got %v want %v", got.Ended, closedAt)
	}
}

func endingPaneState(machine string, agents ...AgentView) PaneState {
	return PaneState{
		OK:       true,
		Machines: []Machine{{ID: machine, Online: true}},
		Agents:   agents,
	}
}

func endingAgentView(pane, machine, session string) AgentView {
	return AgentView{
		PaneID: pane, Machine: machine, Kind: "codex", Session: session,
		Name: "wk-1", WorkspaceLabel: "work", Cwd: "/work",
	}
}

func TestProcessEndingsTickSecondMissRecordsClosure(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-3"
	watch := newEndingsWatch()
	closedAt := time.Now().Truncate(time.Millisecond)

	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), closedAt)
	s.processEndingsTick(watch, endingPaneState(machine), closedAt.Add(3*time.Second))
	s.processEndingsTick(watch, endingPaneState(machine), closedAt.Add(6*time.Second))

	stopped, _ := lifecycleRow(t, s, machine, "codex", session)
	if stopped != closedAt.Add(6*time.Second).UnixMilli() {
		t.Fatalf("two consecutive misses must record the closure, got stopped=%d", stopped)
	}
}

func TestProcessEndingsTickStalePaneCannotRecloseResumedSession(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-4"
	watch := newEndingsWatch()
	base := time.Now().Truncate(time.Millisecond)

	// Old pane is seen, then misses once.
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), base)
	s.processEndingsTick(watch, endingPaneState(machine), base.Add(3*time.Second))

	// Before the second miss the same session resumes in a new pane: its
	// generation advances and the old pane's pending miss must be dropped.
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), base.Add(6*time.Second))

	var stopped int64
	err := s.currentSuper().db.QueryRow(
		`SELECT stopped FROM session_lifecycle WHERE key=?`,
		sessionKey(machine, "codex", session),
	).Scan(&stopped)
	if err == nil {
		t.Fatalf("resumed session was re-stopped by a stale pane, stopped=%d", stopped)
	}
	history.Lock()
	for _, e := range history.list {
		if e.Session == session && e.Machine == machine {
			t.Fatalf("resumed session got a history entry: %+v", e)
		}
	}
	history.Unlock()

	// A genuine later closure of the new generation still records normally.
	later := base.Add(12 * time.Second)
	s.processEndingsTick(watch, endingPaneState(machine), later.Add(3*time.Second))
	s.processEndingsTick(watch, endingPaneState(machine), later.Add(6*time.Second))
	stopped, _ = lifecycleRow(t, s, machine, "codex", session)
	if stopped != later.Add(6*time.Second).UnixMilli() {
		t.Fatalf("real closure of the resumed generation not recorded, got %d", stopped)
	}
}

func TestProcessEndingsTickKeepsHibernatedClosure(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-5"
	watch := newEndingsWatch()
	hibernatedAt := time.Now().Add(-time.Minute).Truncate(time.Millisecond)

	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), hibernatedAt.Add(-time.Minute))
	// The worker GC hibernates the pane and authoritatively records why.
	s.remember(&Ended{
		Kind: "codex", Machine: machine, Session: session,
		Ended: hibernatedAt, StopReason: "hibernated", WorkerOwned: true,
	})
	// Fleet only notices the missing pane on the following two samples, with a
	// later detection timestamp and no reason of its own.
	s.processEndingsTick(watch, endingPaneState(machine), hibernatedAt.Add(3*time.Second))
	s.processEndingsTick(watch, endingPaneState(machine), hibernatedAt.Add(6*time.Second))

	stopped, reason := lifecycleRow(t, s, machine, "codex", session)
	if reason != "hibernated" || stopped != hibernatedAt.UnixMilli() {
		t.Fatalf("hibernation closure overwritten by stale detection: reason=%q stopped=%d", reason, stopped)
	}
	history.Lock()
	var got *Ended
	for _, e := range history.list {
		if e.Session == session && e.Machine == machine {
			got = e
		}
	}
	history.Unlock()
	if got == nil || got.StopReason != "hibernated" || !got.Ended.Equal(hibernatedAt) {
		t.Fatalf("history lost the hibernation closure: %+v", got)
	}
}

// stoppedMillis reads the stopped stamp without failing when the row is absent.
func stoppedMillis(t *testing.T, s *Server, machine, kind, session string) (stopped int64, exists bool) {
	t.Helper()
	err := s.currentSuper().db.QueryRow(
		`SELECT stopped FROM session_lifecycle WHERE key=?`,
		sessionKey(machine, kind, session),
	).Scan(&stopped)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("load stopped stamp: %v", err)
	}
	return stopped, true
}

// Review R1 P1: while the resumed pane p2 is still sampled, the old pane p1
// finishes its two misses. The monitor must not stop a session that still has a
// live pane, and the later real closure of p2 must record its own time instead
// of keeping the stale write. Sample sequence:
// 0s:p1 -> 3s:p1+p2 -> 6s:p1+p2 -> 9s:p2 -> 12s:p2 -> 15s:empty -> 18s:empty
func TestProcessEndingsTickOverlappingPanesKeepLiveSessionAndRealCloseTime(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-6"
	watch := newEndingsWatch()
	base := time.Unix(1_000_000, 0)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), at(0))
	s.processEndingsTick(watch, endingPaneState(machine,
		endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(3))
	s.processEndingsTick(watch, endingPaneState(machine,
		endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(6))
	// p1 drops out while p2 stays live: p1 now accumulates its two misses.
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), at(9))
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), at(12))

	// p1's second miss lands here, but p2 is still active: no stopped stamp.
	if stopped, exists := stoppedMillis(t, s, machine, "codex", session); exists && stopped != 0 {
		t.Fatalf("live session with an active pane was marked stopped at 12s: stopped=%d", stopped)
	}
	history.Lock()
	for _, e := range history.list {
		if e.Session == session && e.Machine == machine {
			t.Fatalf("live session got a history entry while a pane stayed active: %+v", e)
		}
	}
	history.Unlock()

	// p2 then genuinely closes: its real closure time (18s) must be recorded.
	s.processEndingsTick(watch, endingPaneState(machine), at(15))
	s.processEndingsTick(watch, endingPaneState(machine), at(18))
	stopped, exists := stoppedMillis(t, s, machine, "codex", session)
	if !exists {
		t.Fatal("real closure of the resumed pane was not recorded")
	}
	if stopped != at(18).UnixMilli() {
		t.Fatalf("stopped time locked to the stale pane write: got %d want %d", stopped, at(18).UnixMilli())
	}
}

// Review R2 P1: the resumed pane p2 misses exactly one sample (12s) at the same
// time the old pane p1 reaches its second miss. A single dropped sample must not
// stop the session while a same-generation pane is still tracked, and p2
// coming back under its original pane id must stay active. The real closure is
// only confirmed once p2 itself misses twice in a row.
// 0s:p1 -> 3s:p1+p2 -> 6s:p1+p2 -> 9s:p2 -> 12s:empty -> 15s:p2 -> 18s:empty -> 21s:empty
func TestProcessEndingsTickToleratesSingleMissingSampleOfResumedPane(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-8"
	watch := newEndingsWatch()
	base := time.Unix(3_000_000, 0)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), at(0))
	s.processEndingsTick(watch, endingPaneState(machine,
		endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(3))
	s.processEndingsTick(watch, endingPaneState(machine,
		endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(6))
	// p1 misses once while p2 stays visible.
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), at(9))
	// One empty sample: p1 hits its second miss, p2 its first. No closure yet.
	s.processEndingsTick(watch, endingPaneState(machine), at(12))
	if stopped, exists := stoppedMillis(t, s, machine, "codex", session); exists && stopped != 0 {
		t.Fatalf("single dropped sample stopped the session at 12s: stopped=%d", stopped)
	}
	history.Lock()
	for _, e := range history.list {
		if e.Session == session && e.Machine == machine {
			t.Fatalf("session got a history entry on a single dropped sample: %+v", e)
		}
	}
	history.Unlock()

	// p2 returns under the same pane id: the session stays active, no stopped stamp.
	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), at(15))
	if stopped, exists := stoppedMillis(t, s, machine, "codex", session); exists && stopped != 0 {
		t.Fatalf("returning pane left the session marked stopped: stopped=%d", stopped)
	}

	// p2 then misses twice in a row: the real closure time (21s) is recorded.
	s.processEndingsTick(watch, endingPaneState(machine), at(18))
	s.processEndingsTick(watch, endingPaneState(machine), at(21))
	stopped, exists := stoppedMillis(t, s, machine, "codex", session)
	if !exists {
		t.Fatal("real closure of the resumed pane was not recorded")
	}
	if stopped != at(21).UnixMilli() {
		t.Fatalf("stopped time locked to the premature write: got %d want %d", stopped, at(21).UnixMilli())
	}
}

// Review R1 P2: once no pane snapshot references a session generation anymore,
// its liveGen entry is reclaimed instead of living for the whole hub process.
func TestEndingsWatchReclaimsUnreferencedGenerationKeys(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-7"
	watch := newEndingsWatch()
	key := endingSessionKey(machine, "codex", session)
	base := time.Unix(2_000_000, 0)

	s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), base)
	if _, ok := watch.liveGen[key]; !ok {
		t.Fatal("generation key must exist while a pane is tracked")
	}
	s.processEndingsTick(watch, endingPaneState(machine), base.Add(3*time.Second))
	s.processEndingsTick(watch, endingPaneState(machine), base.Add(6*time.Second))
	if _, ok := watch.liveGen[key]; ok {
		t.Fatal("generation key leaked after every pane snapshot was removed")
	}
}

// Review R3 P1: p1 reaches its second miss at 12s while p2 is still tracked, so
// its closure is deferred and its snapshot removed. If p2 then comes back with
// an empty session id or a different session id, the old session loses its last
// tracked snapshot without ever being stopped. Draining the sample through
// 24s must leave a stop row for the original session in both cases.
// 0s:p1 -> 3s:p1+p2 -> 6s:p1+p2 -> 9s:p2 -> 12s:empty -> 15s:p2 replaced -> 18/21/24s:empty
func TestProcessEndingsTickLastSiblingIdentityLossStopsOriginalSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session string
	}{
		{name: "empty session id", session: ""},
		{name: "new session id", session: "sess-9-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lifecycleFixture(t)
			s.currentSuper().st = &State{Workers: map[string]*Worker{}}
			resetGlobalHistory(t)
			const machine, session = "node-a", "sess-9"
			watch := newEndingsWatch()
			base := time.Unix(4_000_000, 0)
			at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

			s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p1", machine, session)), at(0))
			s.processEndingsTick(watch, endingPaneState(machine,
				endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(3))
			s.processEndingsTick(watch, endingPaneState(machine,
				endingAgentView("p1", machine, session), endingAgentView("p2", machine, session)), at(6))
			s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, session)), at(9))
			s.processEndingsTick(watch, endingPaneState(machine), at(12))
			if _, ok := watch.prev["p1"]; ok {
				t.Fatal("p1 should have exhausted its misses at 12s")
			}
			if _, ok := watch.prev["p2"]; !ok {
				t.Fatal("p2 must remain tracked while its own misses are pending")
			}

			// The last old-session snapshot is deleted (empty id) or overwritten
			// (new id) here. Later empty ticks leave no pane or generation key.
			s.processEndingsTick(watch, endingPaneState(machine, endingAgentView("p2", machine, tc.session)), at(15))
			for sec := 18; sec <= 24; sec += 3 {
				s.processEndingsTick(watch, endingPaneState(machine), at(sec))
			}
			key := endingSessionKey(machine, "codex", session)
			if _, ok := watch.liveGen[key]; ok {
				t.Fatal("test sequence must drain the original generation key")
			}
			stopped, exists := stoppedMillis(t, s, machine, "codex", session)
			if !exists || stopped == 0 {
				t.Fatalf("original session was never stopped after its last snapshot was lost (exists=%v stopped=%d)", exists, stopped)
			}
			if stopped != at(15).UnixMilli() {
				t.Fatalf("closure time = %d, want last representative removal at %d", stopped, at(15).UnixMilli())
			}
		})
	}
}
