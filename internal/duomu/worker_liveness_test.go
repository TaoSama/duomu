package duomu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestParseNameTakenCandidates(t *testing.T) {
	msg := "agent worker-1 is already used; candidates: terminal_id=t1, pane_id=pane-7, workspace_id=ws-7, cwd=/repo, status=Unknown; pane_id=pane-8, workspace_id=ws-8, status=working"
	got := parseNameTakenCandidates(msg, "node-2")
	if len(got) != 2 {
		t.Fatalf("got %d candidates: %+v", len(got), got)
	}
	want0 := nameTakenCandidate{TerminalID: "t1", PaneID: "pane-7@node-2", WorkspaceID: "ws-7@node-2", Cwd: "/repo", Status: "Unknown"}
	if got[0] != want0 {
		t.Fatalf("candidate 0 = %+v, want %+v", got[0], want0)
	}
	if got[1].PaneID != "pane-8@node-2" || got[1].Status != "working" {
		t.Fatalf("candidate 1 = %+v", got[1])
	}

	// Duplicate candidates collapse, and a message without candidates yields nil.
	dup := parseNameTakenCandidates("candidates: pane_id=p1, workspace_id=w1; pane_id=p1, workspace_id=w1", "")
	if len(dup) != 1 {
		t.Fatalf("duplicates not deduped: %+v", dup)
	}
	if parseNameTakenCandidates("agent_name_taken without metadata", "") != nil {
		t.Fatal("metadata-free error should yield no candidates")
	}
}

func TestScreenAgentHeuristics(t *testing.T) {
	if ok, _ := screenHasAgentUI(""); ok {
		t.Fatal("empty screen is not an agent UI")
	}
	working := "some output\n⠋ Searching files…"
	if ok, why := screenHasAgentUI(working); !ok || why != "pane.screen:working" {
		t.Fatalf("working spinner not detected: %v %q", ok, why)
	}
	idle := "result lines\n❯ Try asking about the codebase"
	if ok, _ := screenHasAgentUI(idle); !ok {
		t.Fatal("idle prompt is an agent UI cue")
	}
	shell := "user@host:/repo$ \nuser@host:/repo$ "
	if screenLooksLikeBareShell(shell) != true {
		t.Fatal("shell prompt should look like a bare shell")
	}
	if screenLooksLikeBareShell(idle) {
		t.Fatal("an idle agent prompt is not a bare shell")
	}
}

func TestTitleLooksLikeAgent(t *testing.T) {
	for _, tc := range []struct {
		title, kind string
		want        bool
	}{
		{"✳ Claude Code", "claude", true},
		{"Antigravity — project", "agy", true},
		{"OpenAI Codex task runner", "codex", true},
		{"user@host:/repo", "claude", false},
		{"bash", "claude", false},
		{"", "claude", false},
	} {
		if got := titleLooksLikeAgent(tc.title, tc.kind); got != tc.want {
			t.Errorf("titleLooksLikeAgent(%q) = %v, want %v", tc.title, got, tc.want)
		}
	}
}

func TestCheckPaneLivenessCrossSignals(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", t.TempDir())
	sp := newRouterTestSuper(t, f)

	// An active agent status on an otherwise empty agent binding is alive.
	f.panes[pane].kind = ""
	f.panes[pane].status = "idle"
	if alive, why := sp.s.checkPaneLiveness(context.Background(), pane, "claude", "", "", "", time.Time{}); !alive || !strings.Contains(why, "pane.status") {
		t.Fatalf("idle status should read alive, got %v %q", alive, why)
	}

	// A bare shell screen with no agent binding is not alive.
	f.panes[pane].status = "unknown"
	f.panes[pane].screen = "user@host:/repo$ "
	if alive, _ := sp.s.checkPaneLiveness(context.Background(), pane, "claude", "", "", "bash", time.Time{}); alive {
		t.Fatal("a bare shell pane must not be treated as a live agent")
	}

	// A missing pane is conclusive: not alive, no error.
	if alive, _ := sp.s.checkPaneLiveness(context.Background(), "w1:missing", "claude", "", "", "", time.Time{}); alive {
		t.Fatal("a missing pane cannot be alive")
	}
}

func TestResolveAgentNameTakenClosesDeadWorkspace(t *testing.T) {
	f := newFakeHerdr(t)
	pane := f.add("w1", "one", "worker", "claude", t.TempDir())
	// The stale binding lost its agent: an empty, unknown-status pane with a
	// bare shell screen.
	f.panes[pane].kind = ""
	f.panes[pane].name = ""
	f.panes[pane].emptyName = true
	f.panes[pane].status = "unknown"
	f.panes[pane].screen = "user@host:/repo$ "
	sp := newRouterTestSuper(t, f)
	he := &HerdrError{Code: "agent_name_taken", Message: "candidates: pane_id=" + pane + ", workspace_id=w1, status=Unknown"}

	rebindPane, _, rebound, retry := sp.s.resolveAgentNameTaken(context.Background(), "", "claude", "worker", "/repo", "w1:p9", "w1:ws9", startAgentAnchor{}, he)
	if rebound || rebindPane != "" || !retry {
		t.Fatalf("dead stale binding should be closed for retry, got rebound=%v retry=%v", rebound, retry)
	}
	if f.count("workspace.close") != 1 {
		t.Fatalf("workspace.close calls = %d, want 1", f.count("workspace.close"))
	}
}
