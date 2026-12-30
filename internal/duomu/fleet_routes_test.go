package duomu

import (
	"sync/atomic"
	"testing"
	"time"
)

// An agent.list sampled before a worker's pane closed may answer after it.
// That answer must not hand the freed name back to the closed pane, or the
// next worker launched under the name gets renamed.
func TestLateAgentListDoesNotRestoreClosedWorkerName(t *testing.T) {
	const name = "job"
	claude, workerName, cwd := "claude", name, t.TempDir()
	agentIn := func(pane string) Agent {
		return Agent{PaneID: pane, WorkspaceID: "w1", Name: &workerName, Agent: &claude, Cwd: &cwd, AgentStatus: "idle"}
	}
	const oldPane, newPane = "w1:p1", "w1:p2"
	var hold, reopened atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})

	h := newHerdr("", "test", t.TempDir())
	h.local.conn.dial = pipeHerdrDial(func(method string) (any, *HerdrError) {
		switch method {
		case "agent.list":
			pane := oldPane
			if reopened.Load() {
				pane = newPane
			}
			if hold.CompareAndSwap(true, false) {
				close(held)
				<-release
			}
			return map[string]any{"agents": []Agent{agentIn(pane)}}, nil
		case "pane.close":
			return map[string]any{}, nil
		default:
			return nil, &HerdrError{Code: "unsupported", Message: method}
		}
	})
	list := func() error {
		_, _, err := h.AgentsListed(t.Context())
		return err
	}
	if err := list(); err != nil {
		t.Fatal(err)
	}
	if got := h.listedPaneOfName(name); got != oldPane {
		t.Fatalf("before close: %q is in %q, want %q", name, got, oldPane)
	}

	hold.Store(true)
	late := make(chan error, 1)
	go func() { late <- list() }()
	select {
	case <-held:
	case err := <-late:
		t.Fatalf("agent.list returned before it was held: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("agent.list did not start")
	}
	closeErr := h.closeWorkerPane(t.Context(), oldPane, name, "")
	close(release)
	if err := <-late; err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if h.hasName(name) {
		t.Fatalf("late agent.list gave %q back to closed pane %q", name, h.listedPaneOfName(name))
	}

	reopened.Store(true)
	if err := list(); err != nil {
		t.Fatal(err)
	}
	if got := h.listedPaneOfName(name); got != newPane {
		t.Fatalf("list sampled after close: %q is in %q, want %q", name, got, newPane)
	}
}
