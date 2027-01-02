package duomu

import (
	"testing"
	"time"
)

func endingPaneStateVersion(machine string, version uint64, agents ...AgentView) PaneState {
	st := endingPaneState(machine, agents...)
	st.titleVersions = map[string]uint64{machine: version}
	return st
}

func installTitleCacheForTest(t *testing.T, machine string, c *titleCache) {
	t.Helper()
	titles.Lock()
	previous, existed := titles.by[machine]
	titles.by[machine] = c
	titles.Unlock()
	t.Cleanup(func() {
		titles.Lock()
		if existed {
			titles.by[machine] = previous
		} else {
			delete(titles.by, machine)
		}
		titles.Unlock()
	})
}

// Review R4 P1: a live pane can briefly report an empty session id while its
// metadata is unresolved. The first such sample must use the normal miss
// allowance instead of deleting the pane snapshot and stopping the session;
// recovering the id keeps the generation active and resets the count.
// 0s:p1(sess) -> 3s:p1("") -> 6s:p1(sess) -> 9s:p1("") -> 12s:p1("")
func TestProcessEndingsTickEmptySessionIDUsesMissAllowance(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-10"
	watch := newEndingsWatch()
	base := time.Unix(5_000_000, 0)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	assertActive := func(stage string) {
		t.Helper()
		if stopped, exists := stoppedMillis(t, s, machine, "codex", session); exists && stopped != 0 {
			t.Fatalf("%s: active session marked stopped at %d", stage, stopped)
		}
		history.Lock()
		defer history.Unlock()
		for _, e := range history.list {
			if e.Session == session && e.Machine == machine {
				t.Fatalf("%s: active session got a history entry: %+v", stage, e)
			}
		}
	}

	s.processEndingsTick(watch, endingPaneStateVersion(machine, 1, endingAgentView("p1", machine, session)), at(0))
	s.processEndingsTick(watch, endingPaneStateVersion(machine, 2, endingAgentView("p1", machine, "")), at(3))
	assertActive("after one empty session id")
	if _, ok := watch.prev["p1"]; !ok {
		t.Fatal("one empty session id must not discard the tracked pane")
	}

	s.processEndingsTick(watch, endingPaneStateVersion(machine, 3, endingAgentView("p1", machine, session)), at(6))
	assertActive("after the session id recovered")

	// The valid sample reset the miss count: another single empty id is
	// tolerated, while a second distinct metadata refresh confirms closure.
	s.processEndingsTick(watch, endingPaneStateVersion(machine, 4, endingAgentView("p1", machine, "")), at(9))
	assertActive("after the first empty session id of the second outage")
	s.processEndingsTick(watch, endingPaneStateVersion(machine, 5, endingAgentView("p1", machine, "")), at(12))
	stopped, exists := stoppedMillis(t, s, machine, "codex", session)
	if !exists || stopped != at(12).UnixMilli() {
		t.Fatalf("two consecutive empty session ids must close at 12s, got exists=%v stopped=%d", exists, stopped)
	}
}

// Review R1: titlesFor can serve the same cached empty-id result to multiple
// 3s watch ticks. Those ticks are one metadata observation, not consecutive
// independent misses. A later successful refresh with a new version is the
// next observation.
func TestProcessEndingsTickSameTitleVersionCountsEmptyIDOnce(t *testing.T) {
	s := lifecycleFixture(t)
	s.currentSuper().st = &State{Workers: map[string]*Worker{}}
	resetGlobalHistory(t)
	const machine, session = "node-a", "sess-11"
	watch := newEndingsWatch()
	base := time.Unix(6_000_000, 0)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	s.processEndingsTick(watch, endingPaneStateVersion(machine, 1, endingAgentView("p1", machine, session)), at(0))
	emptyCached := endingPaneStateVersion(machine, 2, endingAgentView("p1", machine, ""))
	s.processEndingsTick(watch, emptyCached, at(3))
	s.processEndingsTick(watch, emptyCached, at(6))

	if stopped, exists := stoppedMillis(t, s, machine, "codex", session); exists && stopped != 0 {
		t.Fatalf("the same cached empty-id result stopped the session twice: stopped=%d", stopped)
	}
	p := watch.prev["p1"]
	if p == nil {
		t.Fatal("the same cached empty-id result must not exhaust the pane's miss allowance")
	}
	if p.missed != 1 {
		t.Fatalf("cached result counted %d misses, want 1", p.missed)
	}

	emptyRefreshed := endingPaneStateVersion(machine, 3, endingAgentView("p1", machine, ""))
	s.processEndingsTick(watch, emptyRefreshed, at(9))
	stopped, exists := stoppedMillis(t, s, machine, "codex", session)
	if !exists || stopped != at(9).UnixMilli() {
		t.Fatalf("a distinct empty-id refresh must confirm closure at 9s, got exists=%v stopped=%d", exists, stopped)
	}
}

func TestTitlesForVersionCacheHitKeepsRefreshVersion(t *testing.T) {
	const machine = "title-version-cache-test"
	installTitleCacheForTest(t, machine, &titleCache{
		at: time.Now().Add(time.Minute), version: 41,
		m: map[string]paneSession{"p1": {Session: ""}},
	})

	var s Server
	_, first := s.titlesForVersion(machine, t.Context())
	_, second := s.titlesForVersion(machine, t.Context())
	if first != 41 || second != first {
		t.Fatalf("cache-hit versions = %d, %d; want stable 41", first, second)
	}
	titles.Lock()
	loading := titles.by[machine].loading
	titles.Unlock()
	if loading {
		t.Fatal("fresh cache hits must not start a refresh")
	}
}

// Exercise the real state -> watch handoff: two state builds from the same
// title cache refresh must not look like two empty-id metadata observations.
func TestStateRepeatsCachedEmptySessionWithoutNewMiss(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("w1", "work", "wk-cache", "codex", "/work")
	resetGlobalHistory(t)
	sp.st.Workers = map[string]*Worker{}
	const session = "sess-12"
	cache := &titleCache{
		at: time.Now().Add(time.Minute), version: 1,
		m: map[string]paneSession{pane: {Session: session}},
	}
	installTitleCacheForTest(t, "", cache)
	watch := newEndingsWatch()
	base := time.Unix(7_000_000, 0)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	readState := func() PaneState {
		t.Helper()
		st := sp.s.state(t.Context())
		if !st.OK {
			t.Fatalf("state: %s", st.Error)
		}
		for _, a := range st.Agents {
			if a.PaneID == pane {
				return st
			}
		}
		t.Fatalf("pane %q missing from state agents", pane)
		return PaneState{}
	}

	s := sp.s
	s.processEndingsTick(watch, readState(), at(0))
	titles.Lock()
	cache.m[pane] = paneSession{Session: ""}
	cache.version = 2
	titles.Unlock()

	s.processEndingsTick(watch, readState(), at(3))
	st := readState()
	if got := st.titleVersions[""]; got != 2 {
		t.Fatalf("second state used title version %d, want cached 2", got)
	}
	s.processEndingsTick(watch, st, at(6))

	if stopped, exists := stoppedMillis(t, s, "", "codex", session); exists && stopped != 0 {
		t.Fatalf("two state reads of one cache result stopped the session at %d", stopped)
	}
	p := watch.prev[pane]
	if p == nil || p.missed != 1 {
		t.Fatalf("cached empty result must count exactly one miss, got %+v", p)
	}
}
