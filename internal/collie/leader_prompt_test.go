package collie

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		{"parent", "claude", "/goal", "", []string{"DONE:", "BLOCKED:", shellQuote(bin) + " spawn --parent run-1", shellQuote(bin) + " list", shellQuote(bin) + " send", shellQuote(bin) + " stop"}, []string{"<<'EOF'"}},
		{"loop-claude", "claude", "/loop", "", []string{"BLOCKED:", "spawn --parent"}, []string{"<<'EOF'"}},
		{"loop", "codex", "/loop", "", []string{"BLOCKED:", "spawn --parent"}, nil},
		{"native delegation", "claude", "/ultracode", "", []string{"DONE:", "BLOCKED:"}, []string{"spawn --parent", "<<'EOF'"}},
		{"child-claude", "claude", "", "root", []string{"DONE:"}, []string{"BLOCKED:", "spawn --parent", "<<'EOF'"}},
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
				mustInclude(t, prompt, "`printf '%s\\n' 'Your report' | "+shellQuote(bin)+" report`")
			} else {
				raw, ok := strings.CutPrefix(args[len(args)-1], "developer_instructions=")
				if !ok {
					t.Fatalf("missing Codex developer instructions: %q", args)
				}
				if err := json.Unmarshal([]byte(raw), &prompt); err != nil {
					t.Fatal(err)
				}
				mustInclude(t, prompt, shellQuote(bin)+" report <<'EOF'\nYour report\nEOF")
			}
			mustInclude(t, prompt, tc.want...)
			for _, phrase := range tc.absent {
				if strings.Contains(prompt, phrase) {
					t.Errorf("unexpected guidance %q in %s", phrase, prompt)
				}
			}
		})
	}
}

func TestLeaderPromptReportExamplesWorkInShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test")
	}
	dir := t.TempDir()
	// Include a space in the binary path to exercise shell quoting too.
	binDir := filepath.Join(dir, "test tools")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "argv.txt")
	stdinFile := filepath.Join(dir, "stdin.txt")
	bin := filepath.Join(binDir, "collie")
	script := "#!/bin/sh\n: > " + shellQuote(argsFile) + "\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> " + shellQuote(argsFile) + "; done\ncat > " + shellQuote(stdinFile) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.herdr.remote["node-1"] = &Machine{ID: "node-1", Bin: bin, Online: true}

	claudeArgs := sp.leaderLaunchArgs(leaderRun{ID: "run-1", Kind: "claude", Primitive: "/goal", Machine: "node-1"})
	ci := slices.Index(claudeArgs, "--append-system-prompt")
	if ci < 0 || ci+1 >= len(claudeArgs) {
		t.Fatalf("missing Claude system prompt: %q", claudeArgs)
	}
	claudePrompt := claudeArgs[ci+1]
	_, afterTick, ok := strings.Cut(claudePrompt, "`")
	if !ok {
		t.Fatalf("Claude prompt missing backtick-delimited report example: %q", claudePrompt)
	}
	claudeCmd, _, ok := strings.Cut(afterTick, "`")
	if !ok {
		t.Fatalf("Claude prompt missing closing backtick: %q", claudePrompt)
	}

	codexArgs := sp.leaderLaunchArgs(leaderRun{ID: "run-1", Kind: "codex", Primitive: "/goal", Machine: "node-1"})
	raw, ok := strings.CutPrefix(codexArgs[len(codexArgs)-1], "developer_instructions=")
	if !ok {
		t.Fatalf("missing Codex developer instructions: %q", codexArgs)
	}
	var codexPrompt string
	if err := json.Unmarshal([]byte(raw), &codexPrompt); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(codexPrompt, "\n")
	if len(lines) < 4 {
		t.Fatalf("unexpected Codex prompt lines: %q", codexPrompt)
	}
	codexCmd := strings.Join(lines[1:4], "\n")

	shells := []string{"/bin/sh"}
	if bash, err := exec.LookPath("bash"); err == nil {
		shells = append(shells, bash)
	}
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"claude-single-line", claudeCmd},
		{"codex-heredoc", codexCmd},
	} {
		for _, sh := range shells {
			t.Run(tc.name+"/"+filepath.Base(sh), func(t *testing.T) {
				var stderr bytes.Buffer
				c := exec.Command(sh, "-c", tc.cmd)
				c.Stderr = &stderr
				if err := c.Run(); err != nil {
					t.Fatalf("%s failed (%v): stderr=%q cmd=%q", sh, err, stderr.String(), tc.cmd)
				}
				if stderr.Len() != 0 {
					t.Fatalf("%s emitted unexpected stderr=%q for cmd=%q", sh, stderr.String(), tc.cmd)
				}
				gotArgsRaw, err := os.ReadFile(argsFile)
				if err != nil {
					t.Fatal(err)
				}
				gotArgs := strings.Split(strings.TrimSuffix(string(gotArgsRaw), "\n"), "\n")
				if !slices.Equal(gotArgs, []string{"report"}) {
					t.Fatalf("argv = %q, want [\"report\"] (cmd=%q)", gotArgs, tc.cmd)
				}
				gotStdin, err := os.ReadFile(stdinFile)
				if err != nil {
					t.Fatal(err)
				}
				body, err := textArg(gotArgs[1:], bytes.NewReader(gotStdin), false, true)
				if err != nil || strings.TrimSpace(body) != "Your report" {
					t.Fatalf("textArg(args=%q, stdin=%q) = %q, %v; want %q", gotArgs[1:], string(gotStdin), body, err, "Your report")
				}
			})
		}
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
