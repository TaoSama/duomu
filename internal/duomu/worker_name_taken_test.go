package duomu

import (
	"context"
	"testing"
)

// A candidate pane that the conclusive pane.list probe proves alive must never
// fall into the dead-workspace branch. A short-variable shadowing of the outer
// alive flag inside the liveness else-branch used to leave the outer flag
// false, so a running agent got its workspace closed.
func TestResolveAgentNameTakenConclusiveLivePaneIsNotClosed(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", t.TempDir())
	// An unknown agent status skips the agent-list fast paths, while pane.list
	// still reports the bound agent kind, which is a conclusive live signal.
	f.panes[pane].status = "unknown"
	sp := newRouterTestSuper(t, f)
	he := &HerdrError{Code: "agent_name_taken",
		Message: "candidates: pane_id=" + pane + ", workspace_id=w1, status=Unknown"}

	rebindPane, _, rebound, retry := sp.s.resolveAgentNameTaken(context.Background(), "", "claude", "worker",
		"/other-repo", "w1:p9", "w1:ws9", startAgentAnchor{}, he)
	if retry || f.count("workspace.close") != 0 {
		t.Fatalf("a conclusively live pane must not be closed: retry=%v closes=%d", retry, f.count("workspace.close"))
	}
	if rebound || rebindPane != "" {
		t.Fatalf("an unrelated live pane must not be rebound: rebound=%v pane=%q", rebound, rebindPane)
	}
}

// The same live pane is a lossless rebind when it matches the launch anchor.
func TestResolveAgentNameTakenLivePaneRebindsOnMatchingAnchor(t *testing.T) {
	f := newFakeHerdr(t)
	cwd := t.TempDir()
	pane := f.add("w1", "one", "worker", "claude", cwd)
	f.panes[pane].status = "unknown"
	sp := newRouterTestSuper(t, f)
	he := &HerdrError{Code: "agent_name_taken",
		Message: "candidates: pane_id=" + pane + ", workspace_id=w1, status=Unknown"}

	rebindPane, rebindWS, rebound, retry := sp.s.resolveAgentNameTaken(context.Background(), "", "claude", "worker",
		cwd, "w1:p9", "w1:ws9", startAgentAnchor{resume: true}, he)
	if !rebound || retry {
		t.Fatalf("matching live pane should rebind without retry: rebound=%v retry=%v", rebound, retry)
	}
	if rebindPane != pane || rebindWS != "w1" {
		t.Fatalf("rebind target = %q/%q, want %q/w1", rebindPane, rebindWS, pane)
	}
	if f.count("workspace.close") != 0 {
		t.Fatalf("rebind must not close any workspace, got %d closes", f.count("workspace.close"))
	}
}
