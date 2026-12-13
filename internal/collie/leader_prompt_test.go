package collie

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestLeaderPromptMatchesRunType(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const bin = "/opt/test tools/collie"
	sp.s.herdr.remote["node-1"] = &Machine{ID: "node-1", Bin: bin, Online: true}
	for _, tc := range []struct {
		name, kind, primitive, parent string
		want, absent                  []string
	}{
		{"parent", "claude", "/goal", "", []string{"DONE:", "BLOCKED:", shellQuote(bin) + " spawn --parent run-1", shellQuote(bin) + " list", shellQuote(bin) + " send", shellQuote(bin) + " stop"}, nil},
		{"loop", "codex", "/loop", "", []string{"BLOCKED:", "spawn --parent"}, nil},
		{"native delegation", "claude", "/ultracode", "", []string{"DONE:", "BLOCKED:"}, []string{"spawn --parent"}},
		{"child", "codex", "", "root", []string{"DONE:"}, []string{"BLOCKED:", "spawn --parent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := sp.leaderLaunchArgs(leaderRun{ID: "run-1", Kind: tc.kind, Primitive: tc.primitive, Parent: tc.parent, Machine: "node-1"})
			var prompt string
			if tc.kind == "claude" {
				i := slices.Index(args, "--append-system-prompt")
				if i < 0 || i+1 == len(args) {
					t.Fatal("missing Claude system prompt")
				}
				prompt = args[i+1]
				if strings.ContainsAny(prompt, "\r\n") {
					t.Fatalf("Claude --append-system-prompt must be single-line for herdr shell encoding: %q", prompt)
				}
			} else {
				raw, ok := strings.CutPrefix(args[len(args)-1], "developer_instructions=")
				if !ok {
					t.Fatalf("missing Codex developer instructions: %q", args)
				}
				if err := json.Unmarshal([]byte(raw), &prompt); err != nil {
					t.Fatal(err)
				}
			}
			mustInclude(t, prompt, shellQuote(bin)+" report <<'EOF'")
			mustInclude(t, prompt, tc.want...)
			for _, phrase := range tc.absent {
				if strings.Contains(prompt, phrase) {
					t.Errorf("unexpected guidance %q in %s", phrase, prompt)
				}
			}
		})
	}
}

func TestLeaderDoneWaitsForChildrenAndLeavesLoopActive(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)
	loop := addLeaderTreeRun(t, sp, "loop", "")
	loop.Primitive = "/loop"
	parent := addLeaderTreeRun(t, sp, "parent", "")
	child := addLeaderTreeRun(t, sp, "child", parent.ID)
	report := func(run leaderRun, id, text, state string) {
		t.Helper()
		if err := sp.leaderReportLocked(run, leaderOp{Actor: run.ID, Request: id}, text); err != nil {
			t.Fatal(err)
		}
		got := sp.leaders.runs[run.ID]
		if got.State != state || got.Report != text {
			t.Fatalf("%s: state=%s, report=%q, want state=%s and report=%q", run.ID, got.State, got.Report, state, text)
		}
	}
	report(loop, "iteration", "Checked three inputs. Next check in 15 minutes.", "running")
	report(sp.leaders.runs[loop.ID], "mistaken-done", "DONE: checked three inputs", "running")
	report(parent, "before-child", "DONE: still waiting for child evidence", "running")
	report(child, "child-done", "DONE: checked the report", "completed")
	report(sp.leaders.runs[parent.ID], "parent-done", "DONE: verified the overall result", "completed")
}
