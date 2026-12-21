package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestTickConsumesFreshNodeWatchCacheWithoutRawAgentListRPC(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.st.Settings.Paused = true

	remote := newFakeHerdr(t)
	pane := remote.add("w1", "worker-1", "worker-1", "claude", t.TempDir())

	addOnlineRemoteMachine(sp.s.herdr, "node-a", t.TempDir(), func(ctx context.Context) (net.Conn, error) {
		return remote.dial(ctx)
	})

	// Populate fresh watch snapshot on node-a, matching what a live node watch stream provides.
	mc, err := sp.s.herdr.machine("node-a")
	if err != nil {
		t.Fatal(err)
	}
	agentJSON, err := json.Marshal(map[string]any{
		"agents": []map[string]any{{
			"workspace_id":    "w1@node-a",
			"workspace_label": "worker-1",
			"pane_id":         join(pane, "node-a"),
			"agent":           "claude",
			"name":            "worker-1",
			"agent_status":    "idle",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mc.snap.set(map[string]json.RawMessage{"agent.list": agentJSON})

	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{
		Name:      "worker-1",
		Kind:      "claude",
		Thread:    mainThread,
		Status:    "idle",
		Machine:   "node-a",
		PaneID:    join(pane, "node-a"),
		CreatedAt: time.Now().Add(-time.Minute),
	}
	sp.mu.Unlock()

	sp.tick(t.Context())
	if got := remote.count("agent.list"); got != 0 {
		t.Fatalf("tick sent %d raw agent.list RPCs to node-a despite fresh watch snapshot (want 0)", got)
	}
	// Second tick within dialogCheckTTL must incur zero agent.list and zero detection pane.read RPCs.
	readsAfterTick1 := remote.count("pane.read")
	sp.tick(t.Context())
	if got := remote.count("agent.list"); got != 0 {
		t.Fatalf("2 ticks sent %d raw agent.list RPCs to node-a despite fresh watch snapshot (want 0)", got)
	}
	if got := remote.count("pane.read"); got != readsAfterTick1 {
		t.Fatalf("tick 2 re-read remote idle pane (%d -> %d)", readsAfterTick1, got)
	}
}

func TestTickDoesNotDoubleReadDetectionInFixStatusAndMarkCompacting(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true
	dir := t.TempDir()

	const workerCount = 4
	for i := 0; i < workerCount; i++ {
		name := fmt.Sprintf("worker-%d", i+1)
		pane := f.add(fmt.Sprintf("ws-%d", i+1), name, name, "claude", dir)
		f.panes[pane].status = "idle"
		f.panes[pane].detection = "● OK\n❯"
		sp.mu.Lock()
		sp.st.Workers[name] = &Worker{
			Name:      name,
			Kind:      "claude",
			Thread:    mainThread,
			Status:    "idle",
			PaneID:    pane,
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.mu.Unlock()
	}

	sp.tick(t.Context())
	afterTick1 := f.count("pane.read")
	if afterTick1 > workerCount {
		t.Fatalf("tick 1 issued %d pane.read calls for %d idle workers (double-read across fixListStatus and markCompacting)", afterTick1, workerCount)
	}

	// Second tick within dialogCheckTTL (3s) with unchanged idle panes should reuse cached check.
	sp.tick(t.Context())
	afterTick2 := f.count("pane.read")
	if afterTick2 > workerCount {
		t.Fatalf("2 ticks issued %d pane.read calls for %d unchanged idle workers (want <= %d)", afterTick2, workerCount, workerCount)
	}
}

func TestTickThrottlesWorkingCompactionReadsWithinTTL(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.st.Settings.Paused = true
	dir := t.TempDir()

	const workerCount = 6
	for i := 0; i < workerCount; i++ {
		name := fmt.Sprintf("wk-run-%d", i+1)
		pane := f.add(fmt.Sprintf("ws-run-%d", i+1), name, name, "claude", dir)
		f.panes[pane].status = "working"
		f.panes[pane].detection = "• Working (3s · esc to interrupt)\n❯"
		sp.mu.Lock()
		sp.st.Workers[name] = &Worker{
			Name:      name,
			Kind:      "claude",
			Thread:    mainThread,
			Status:    "working",
			PaneID:    pane,
			CreatedAt: time.Now().Add(-time.Minute),
		}
		sp.mu.Unlock()
	}

	sp.tick(t.Context())
	afterTick1 := f.count("pane.read")
	if afterTick1 != workerCount {
		t.Fatalf("tick 1 issued %d pane.read calls for %d working workers, want %d", afterTick1, workerCount, workerCount)
	}

	// Second tick immediately after (within dialogCheckTTL) should not re-read all 6 working panes.
	sp.tick(t.Context())
	afterTick2 := f.count("pane.read")
	if afterTick2 > workerCount {
		t.Fatalf("2 ticks issued %d pane.read calls for %d steady working workers (want <= %d)", afterTick2, workerCount, workerCount)
	}
}
