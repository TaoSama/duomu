package duomu

import (
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestApprovalFooterWhitelistRegressions(t *testing.T) {
	t.Run("non-numeric window or used prompt below warning status rejects stale submit", func(t *testing.T) {
		q1 := strings.Join([]string{
			"• Queued follow-up inputs",
			"  Which environment?",
			"  › 1. A",
			"    2. B",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		for _, tc := range []struct {
			name   string
			prompt string
		}{
			{"flush Deployment window", "Deployment window"},
			{"indented Deployment window", "  Deployment window"},
			{"flush Maintenance window", "Maintenance window"},
			{"indented Maintenance window", "  Maintenance window"},
			{"flush Memory used", "Memory used"},
			{"indented Disk used", "  Disk used"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "codex"
				f.panes[w.PaneID].screen = q1
				f.mu.Unlock()

				sig1, a1 := readAsk(t, sp, w.PaneID)
				if len(a1.Choices) != 2 {
					t.Fatalf("initial choices = %+v", a1.Choices)
				}

				nextScreen := strings.Join([]string{
					q1,
					"",
					"⚠ 2 warnings",
					tc.prompt,
					"  enter submit   ⌃] skip   ⇧→ main prompt",
				}, "\n")
				f.mu.Lock()
				f.panes[w.PaneID].screen = nextScreen
				f.mu.Unlock()

				if a, visible := visibleApproval(nextScreen); visible || len(a.Choices) != 0 {
					t.Fatalf("stale menu survived under %q: visible=%v choices=%+v", tc.prompt, visible, a.Choices)
				}
				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "A", "sig": sig1})
				if code != http.StatusConflict {
					t.Fatalf("stale A under %q = %d (%v), want 409 Conflict", tc.prompt, code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes under %q, want 0", writes, tc.prompt)
				}
			})
		}
	})

	t.Run("proxy 407 footer with via URL preserves choices while trailing question still rejects", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("testdata", "codex-question-expanded-linux.txt"))
		if err != nil {
			t.Fatal(err)
		}
		base := strings.TrimRight(string(raw), "\n")
		withProxy := base + "\nError: 407 Proxy Authentication Required via http://127.0.0.1:7890"

		sp, f, w, _ := decisionTestSuper(t)
		f.mu.Lock()
		f.panes[w.PaneID].kind = "codex"
		f.panes[w.PaneID].screen = withProxy
		f.mu.Unlock()

		sig, a := readAsk(t, sp, w.PaneID)
		want := []string{"电子表格（推荐）", "Markdown 表格", "纯文本", "Other"}
		if !slices.Equal(choiceLabels(a), want) {
			t.Fatalf("choices with proxy via URL = %v, want %v", choiceLabels(a), want)
		}
		code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": want[0], "sig": sig})
		if code != http.StatusOK {
			t.Fatalf("valid submit with proxy via URL = %d (%v), want 200", code, out)
		}

		// Trailing question or non-URL prose after the same proxy line must reject.
		for _, bad := range []string{
			base + "\n\nError: 407 Proxy Authentication Required via http://127.0.0.1:7890?\n  enter submit   ^] skip   shift+→ main prompt",
			base + "\n\nHow do we fix Error: 407 Proxy Authentication Required via http://127.0.0.1:7890?\n  enter submit   ^] skip   shift+→ main prompt",
			base + "\n\nError: 407 Proxy Authentication Required via the office proxy\n  enter submit   ^] skip   shift+→ main prompt",
		} {
			f.mu.Lock()
			f.panes[w.PaneID].screen = bad
			f.mu.Unlock()
			before := f.count("pane.send_keys")
			if aBad, visible := visibleApproval(bad); visible || len(aBad.Choices) != 0 {
				t.Fatalf("stale menu survived under %q: visible=%v choices=%+v", bad, visible, aBad.Choices)
			}
			code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": want[0], "sig": sig})
			if code != http.StatusConflict {
				t.Fatalf("stale submit = %d (%v), want 409", code, out)
			}
			if got := f.count("pane.send_keys") - before; got != 0 {
				t.Fatalf("sent %d keystrokes, want 0", got)
			}
		}
	})

	t.Run("wrapped whitelisted footer segments rejoin before full validation", func(t *testing.T) {
		t.Parallel()
		raw, err := os.ReadFile(filepath.Join("testdata", "codex-question-expanded.txt"))
		if err != nil {
			t.Fatal(err)
		}
		codexWrapped := strings.TrimRight(string(raw), "\n") + "\n  ⚠ 2 warnings · f2 to\n  view"
		aCodex, ok := visibleApproval(codexWrapped)
		if !ok || !slices.Equal(choiceLabels(aCodex), []string{"Red", "Green", "Blue", "Other"}) {
			t.Fatalf("codex wrapped f2 to/view rejected: ok=%v choices=%v", ok, choiceLabels(aCodex))
		}

		agyWrapped := strings.TrimRight(realAgyPendingEdit, "\n") + " ·\n  2 subagent(s)"
		aAgy, ok := visibleApproval(agyWrapped)
		if !ok || !slices.Equal(choiceLabels(aAgy), []string{"Yes, accept this change", "No, reject this change"}) {
			t.Fatalf("agy wrapped 2 subagent(s) rejected: ok=%v choices=%v", ok, choiceLabels(aAgy))
		}
	})

	t.Run("random prose sentences after any real status footer never keep stale options clickable", func(t *testing.T) {
		q1 := strings.Join([]string{
			"• Queued follow-up inputs",
			"  Which environment?",
			"  › 1. A",
			"    2. B",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		footers := []string{
			"⚠ 2 warnings",
			"⚠ 3 warnings · f2 to view",
			"← for agents · ? for shortcuts                                           ⚠ 3 warnings · f2 to view",
			"GPT-6.2 Astra medium fast · Context 4% used · weekly 93% left · 21.1K used · 258K window",
			"esc to cancel                                                            auto · Gemini 4 Neon · high",
			"auto · Claude Opus 5.5 · high",
			"HTTP 407 Proxy Authentication Required",
			"Error: 407 Proxy Authentication Required via http://127.0.0.1:7890",
			" ⚠ Claude Code will automatically block this request in 1:30, to avoid holding up an unattended session",
		}

		subjects := []string{
			"Deployment", "Maintenance", "Release", "Branch", "Cluster", "Service",
			"Account", "Database", "Pipeline", "Target", "Summary", "Rollout",
			"Publish", "Migrate", "Staging", "Production", "Backup", "Worker",
		}
		nouns := []string{
			"window", "used", "left", "warnings", "view", "subagent", "high",
			"auto", "name", "tag", "notes", "reason", "proxy", "407", "path", "mode",
		}
		verbs := []string{
			"Enter", "Choose", "Confirm", "Provide", "Describe", "Explain",
			"Select", "Specify", "Check", "Verify", "请输入", "请确认", "填写",
		}
		indents := []string{"", "  ", "    "}

		rng := rand.New(rand.NewSource(20261230))
		sp, f, w, _ := decisionTestSuper(t)
		f.mu.Lock()
		f.panes[w.PaneID].kind = "codex"
		f.panes[w.PaneID].screen = q1
		f.mu.Unlock()
		sig1, _ := readAsk(t, sp, w.PaneID)

		for i := 0; i < 120; i++ {
			footer := footers[i%len(footers)]
			indent := indents[rng.Intn(len(indents))]
			var sentence string
			switch i % 6 {
			case 0:
				sentence = fmt.Sprintf("%s %s", subjects[rng.Intn(len(subjects))], nouns[rng.Intn(len(nouns))])
			case 1:
				sentence = fmt.Sprintf("%s the %s %s", verbs[rng.Intn(len(verbs))], strings.ToLower(subjects[rng.Intn(len(subjects))]), nouns[rng.Intn(len(nouns))])
			case 2:
				sentence = fmt.Sprintf("%s %s via %s", subjects[rng.Intn(len(subjects))], nouns[rng.Intn(len(nouns))], strings.ToLower(subjects[rng.Intn(len(subjects))]))
			case 3:
				sentence = fmt.Sprintf("· %s %s", subjects[rng.Intn(len(subjects))], nouns[rng.Intn(len(nouns))])
			case 4:
				sentence = []string{"high", "auto", "used", "view", "2 subagent(s)", "Gemini 4 Neon", "258K window", "21.1K used"}[i/6%8]
			default:
				sentence = fmt.Sprintf("%s当前%s说明", verbs[len(verbs)-1-rng.Intn(3)], nouns[rng.Intn(len(nouns))])
			}
			screen := strings.Join([]string{
				q1,
				"",
				footer,
				indent + sentence,
				"  enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n")

			if a, visible := visibleApproval(screen); visible || len(a.Choices) != 0 {
				t.Fatalf("case %d: stale menu survived after footer %q + %q: visible=%v choices=%+v", i, footer, indent+sentence, visible, a.Choices)
			}
			// Also spot-check HTTP submit rejection on a spread of generated cases.
			if i < 18 {
				f.mu.Lock()
				f.panes[w.PaneID].screen = screen
				f.mu.Unlock()
				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "A", "sig": sig1})
				if code != http.StatusConflict {
					t.Fatalf("case %d: stale submit after %q + %q = %d (%v), want 409", i, footer, indent+sentence, code, out)
				}
			}
		}
		if writes := f.count("pane.send_keys"); writes != 0 {
			t.Fatalf("sent %d keystrokes across random prose suite, want 0", writes)
		}
	})

	t.Run("new line before or after Claude wrapped countdown rejects stale Yes", func(t *testing.T) {
		head := []string{
			"────────────────────────────────────────────────────────────────────────────────",
			" Bash command",
			"   echo very-long-command-line-that-widens-terminal-width-beyond-the-footer-wrap-column",
			" Do you want to proceed?",
			" ❯ 1. Yes",
			"   2. No",
			"",
			" Esc to cancel · Tab to amend ·",
			" ctrl+e to explain",
		}
		countdown := []string{
			" ⚠ Claude Code will automatically block this request in 1:30,",
			" to avoid holding up an unattended session",
		}
		baseScreen := strings.Join(append(append([]string(nil), head...), countdown...), "\n")

		prompts := []struct {
			name string
			line string
		}{
			{"Chinese question", "是否发布到生产环境？"},
			{"colon branch prompt", "Enter the branch name:"},
			{"numeric window prose", "200K window used by the job"},
			{"English question", "Should I push this change?"},
			{"plain command prose", "git push origin main"},
		}
		positions := []string{"before", "after"}

		for _, pos := range positions {
			for _, p := range prompts {
				t.Run(pos+"_"+p.name, func(t *testing.T) {
					sp, f, w, _ := decisionTestSuper(t)
					f.mu.Lock()
					f.panes[w.PaneID].kind = "claude"
					f.panes[w.PaneID].screen = baseScreen
					f.mu.Unlock()

					sigBase, aBase := readAsk(t, sp, w.PaneID)
					if !slices.Equal(choiceLabels(aBase), []string{"Yes", "No"}) {
						t.Fatalf("base choices = %v, want [Yes No]", choiceLabels(aBase))
					}

					lines := append([]string(nil), head...)
					if pos == "before" {
						lines = append(lines, p.line)
						lines = append(lines, countdown...)
					} else {
						lines = append(lines, countdown...)
						lines = append(lines, p.line)
					}
					nextScreen := strings.Join(lines, "\n")

					f.mu.Lock()
					f.panes[w.PaneID].screen = nextScreen
					f.mu.Unlock()

					if a, visible := visibleApproval(nextScreen); visible || len(a.Choices) != 0 {
						t.Fatalf("stale Yes survived with %q %s countdown: visible=%v choices=%+v", p.line, pos, visible, a.Choices)
					}
					code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "Yes", "sig": sigBase})
					if code != http.StatusConflict {
						t.Fatalf("stale Yes with %q %s countdown = %d (%v), want 409 Conflict", p.line, pos, code, out)
					}
					if writes := f.count("pane.send_keys"); writes != 0 {
						t.Fatalf("sent %d keystrokes with %q %s countdown, want 0", writes, p.line, pos)
					}
				})
			}
		}
	})
}
