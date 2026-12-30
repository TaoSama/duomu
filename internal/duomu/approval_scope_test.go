package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func claudeBashHeredocApproval(target, body string) string {
	return strings.Join([]string{
		"────────────────────────────────────────────────────────",
		" Bash command",
		"",
		"   cat > " + target + " <<'EOF'",
		body,
		"   EOF",
		"",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. Yes, and don't ask again for: cat:*",
		"   3. No",
		"",
		" Esc to cancel · Tab to amend · ctrl+e to explain",
	}, "\n")
}

func TestCommandApprovalProtectsQuotedQuestionHeadersAndSyntax(t *testing.T) {
	t.Run("claude bash heredoc with Question 1/2 rejects stale Yes when target changes", func(t *testing.T) {
		bodies := []struct {
			name string
			body string
		}{
			{
				name: "indented Question 1/2",
				body: "   Question 1/2\n   hello",
			},
			{
				name: "flush-left Question 1/2 after blank line",
				body: "\nQuestion 1/2 (1 unanswered)\nhello",
			},
			{
				name: "numbered options, cursor glyph, and Codex/Claude chrome inside heredoc",
				body: strings.Join([]string{
					"   Question 1/2",
					"   1. Fake option A",
					"   2. Fake option B",
					"   › quoted prompt line",
					"   • Queued follow-up inputs",
					"• Working (12s • esc to interrupt)",
					"Welcome to Codex",
					" ☐ Scope  ☐ Confirm  ✔ Submit",
				}, "\n"),
			},
		}

		for _, tc := range bodies {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "claude"
				f.panes[w.PaneID].screen = claudeBashHeredocApproval("a.txt", tc.body)
				f.mu.Unlock()

				sigA, a := readAsk(t, sp, w.PaneID)
				if a.Truncated {
					t.Fatalf("command approval marked truncated: %+v", a)
				}
				if !strings.Contains(a.Question, "cat > a.txt <<'EOF'") {
					t.Fatalf("command header was cropped out of question: %q", a.Question)
				}
				wantChoices := []string{"Yes", "Yes, and don't ask again for: cat:*", "No"}
				if !slices.Equal(choiceLabels(a), wantChoices) {
					t.Fatalf("choices = %v, want %v", choiceLabels(a), wantChoices)
				}

				f.mu.Lock()
				f.panes[w.PaneID].screen = claudeBashHeredocApproval("b.txt", tc.body)
				f.mu.Unlock()

				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "Yes", "sig": sigA})
				if code != http.StatusConflict {
					t.Fatalf("stale Yes on changed heredoc target = %d (%v), want 409 Conflict", code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes after command changed, want 0", writes)
				}
			})
		}
	})

	t.Run("codex command approval with Question 1/2, numbered list, and cursor glyph", func(t *testing.T) {
		makeScreen := func(target string) string {
			return strings.Join([]string{
				"  Would you like to run the following command?",
				"",
				"  $ cat > " + target + " <<'EOF'",
				"  Question 1/2",
				"  1. Alpha",
				"  2. Beta",
				"  › quoted item",
				"  • Queued follow-up inputs",
				"  EOF",
				"",
				"› 1. Yes, proceed (y)",
				"  2. No, and tell Codex what to do differently (esc)",
				"",
				"  Press enter to confirm or esc to cancel",
			}, "\n")
		}

		sp, f, w, _ := decisionTestSuper(t)
		f.mu.Lock()
		f.panes[w.PaneID].kind = "codex"
		f.panes[w.PaneID].screen = makeScreen("a.txt")
		f.mu.Unlock()

		sigA, a := readAsk(t, sp, w.PaneID)
		if a.Truncated || !strings.Contains(a.Question, "cat > a.txt <<'EOF'") {
			t.Fatalf("codex command cropped/truncated: truncated=%v q=%q", a.Truncated, a.Question)
		}
		if !slices.Equal(choiceLabels(a), []string{"Yes, proceed (y)", "No, and tell Codex what to do differently (esc)"}) {
			t.Fatalf("choices = %v", choiceLabels(a))
		}

		f.mu.Lock()
		f.panes[w.PaneID].screen = makeScreen("b.txt")
		f.mu.Unlock()

		code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "1", "sig": sigA})
		if code != http.StatusConflict {
			t.Fatalf("stale choice on changed codex command = %d (%v), want 409", code, out)
		}
		if writes := f.count("pane.send_keys"); writes != 0 {
			t.Fatalf("sent %d keystrokes, want 0", writes)
		}
	})

	t.Run("ruled command dialog without approvalHeadingRe keeps full command when body has Question 1/2", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		f.mu.Lock()
		f.panes[w.PaneID].kind = "claude"
		f.panes[w.PaneID].screen = longDialog("cat > a.txt <<'EOF'\n│\n│ Question 1/2\n│   EOF", 3)
		f.mu.Unlock()

		sigA, a := readAsk(t, sp, w.PaneID)
		if a.Truncated || !strings.Contains(a.Question, "cat > a.txt <<'EOF'") {
			t.Fatalf("ruled dialog cropped: truncated=%v q=%q", a.Truncated, a.Question)
		}

		f.mu.Lock()
		f.panes[w.PaneID].screen = longDialog("cat > b.txt <<'EOF'\n│\n│ Question 1/2\n│   EOF", 3)
		f.mu.Unlock()

		code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "Yes", "sig": sigA})
		if code != http.StatusConflict {
			t.Fatalf("stale Yes on ruled dialog = %d (%v), want 409", code, out)
		}
		if writes := f.count("pane.send_keys"); writes != 0 {
			t.Fatalf("sent %d keystrokes, want 0", writes)
		}
	})

	t.Run("scrolled-off command dialog stays truncated even when body contains Question 1/2 or queued header", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
		}{
			{
				name: "scrolled-off with flush-left Question 1/2",
				screen: strings.Join([]string{
					"   cat > a.txt <<'EOF'",
					"",
					"Question 1/2 (1 unanswered)",
					"   EOF",
					" Do you want to proceed?",
					" ❯ 1. Yes",
					"   2. No",
					" Esc to cancel · Tab to amend",
				}, "\n"),
			},
			{
				name: "scrolled-off with flush-left queued header inside heredoc",
				screen: strings.Join([]string{
					"   cat > a.txt <<'EOF'",
					"• Queued follow-up inputs",
					"   EOF",
					" ❯ 1. Yes",
					"   2. No",
					" Enter to confirm · Esc to cancel",
				}, "\n"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "claude"
				f.panes[w.PaneID].screen = tc.screen
				f.mu.Unlock()

				sig, a := readAsk(t, sp, w.PaneID)
				if !a.Truncated {
					t.Fatalf("scrolled-off command falsely marked complete: q=%q", a.Question)
				}
				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "Yes", "sig": sig})
				if code != http.StatusConflict || out["truncated"] != true {
					t.Fatalf("answering scrolled-off command = %d (%v), want 409 truncated", code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes on truncated dialog, want 0", writes)
				}
			})
		}
	})
}

func TestWrappedLastChoicePreservedAndIncludedInSignature(t *testing.T) {
	t.Run("last choice wrapping with question mark stays visible and fingerprints its continuation", func(t *testing.T) {
		cases := []struct {
			name    string
			screenA string
			screenB string
			pick    string
			wantSub string
		}{
			{
				name: "indented English wrapped last choice ending with question mark",
				screenA: strings.Join([]string{
					"Which behavior do you prefer?",
					"  › 1. Apply immediately",
					"    2. Ask me again before running on",
					"       staging?",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Which behavior do you prefer?",
					"  › 1. Apply immediately",
					"    2. Ask me again before running on",
					"       production?",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				pick:    "2",
				wantSub: "staging?",
			},
			{
				name: "flush-left wrapped last choice ending with question mark",
				screenA: strings.Join([]string{
					"Choose mode:",
					"› 1. Fast",
					"  2. Ask before deploying the build to",
					"staging?",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Choose mode:",
					"› 1. Fast",
					"  2. Ask before deploying the build to",
					"production?",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
				pick:    "2",
				wantSub: "staging?",
			},
			{
				name: "indented Chinese wrapped last choice ending with question mark",
				screenA: strings.Join([]string{
					"请选择权限策略：",
					"  › 1. 仅允许本次执行",
					"    2. 以后每次执行这类部署脚本前都先再次",
					"       确认吗？",
					"",
					"  Enter 确认 · Esc 取消",
				}, "\n"),
				screenB: strings.Join([]string{
					"请选择权限策略：",
					"  › 1. 仅允许本次执行",
					"    2. 以后每次执行这类部署脚本前都先再次",
					"       跳过吗？",
					"",
					"  Enter 确认 · Esc 取消",
				}, "\n"),
				pick:    "2",
				wantSub: "确认吗？",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "codex"
				f.panes[w.PaneID].screen = tc.screenA
				f.mu.Unlock()

				sigA, a := readAsk(t, sp, w.PaneID)
				if len(a.Choices) != 2 {
					t.Fatalf("wrapped last choice lost menu: choices=%+v", a.Choices)
				}
				last := a.Choices[1]
				if !strings.Contains(last.Label+" "+last.Desc, tc.wantSub) {
					t.Fatalf("last choice did not retain wrapped tail %q: label=%q desc=%q", tc.wantSub, last.Label, last.Desc)
				}

				f.mu.Lock()
				f.panes[w.PaneID].screen = tc.screenB
				f.mu.Unlock()

				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": tc.pick, "sig": sigA})
				if code != http.StatusConflict {
					t.Fatalf("stale choice after last-option continuation changed = %d (%v), want 409", code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes after continuation changed, want 0", writes)
				}
			})
		}
	})

	t.Run("last choice continuation changing from staging to production rejects stale B", func(t *testing.T) {
		cases := []struct {
			name    string
			staging string
			prod    string
		}{
			{
				name: "indented continuation/description under B",
				staging: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"       staging",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				prod: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"       production",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name: "flush-left terminal wrap under last option",
				staging: strings.Join([]string{
					"Which target should we use?",
					"› 1. A",
					"  2. B — deploy the release bundle to",
					"staging",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
				prod: strings.Join([]string{
					"Which target should we use?",
					"› 1. A",
					"  2. B — deploy the release bundle to",
					"production",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name: "re-wrapped last option moves words across lines",
				staging: strings.Join([]string{
					"Which target should we use?",
					"› 1. A",
					"  2. B — deploy the release bundle to",
					"staging",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
				prod: strings.Join([]string{
					"Which target should we use?",
					"› 1. A",
					"  2. B — deploy the release bundle to staging",
					"",
					"Enter to confirm · Esc to cancel",
				}, "\n"),
			},
			{
				name: "last option continuation line break or spacing changes",
				staging: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"       deploy",
					"       staging",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				prod: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"       deploy staging",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "codex"
				f.panes[w.PaneID].screen = tc.staging
				f.mu.Unlock()

				sigStaging, a := readAsk(t, sp, w.PaneID)
				if len(a.Choices) != 2 {
					t.Fatalf("choices = %+v", a.Choices)
				}

				f.mu.Lock()
				f.panes[w.PaneID].screen = tc.prod
				f.mu.Unlock()

				choice := "B"
				if a.Choices[1].Label != "B" {
					choice = "2"
				}
				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": choice, "sig": sigStaging})
				if code != http.StatusConflict {
					t.Fatalf("stale B after staging->production = %d (%v), want 409 Conflict", code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes after continuation changed, want 0", writes)
				}
			})
		}
	})
}

func TestNaturalLanguageMentioningKeysIsNotTreatedAsKeyHint(t *testing.T) {
	q1 := strings.Join([]string{
		"Which option?",
		"  › 1. A",
		"    2. B",
		"",
		"  Enter to confirm · Esc to cancel",
	}, "\n")
	a1, ok := visibleApproval(q1)
	if !ok {
		t.Fatal("initial dialog must be visible")
	}
	sig1 := askSig(a1)

	cases := []struct {
		name       string
		nextScreen string
		wantPrompt string
	}{
		{
			name: "Chinese question mentioning Enter and confirm",
			nextScreen: strings.Join([]string{
				"Which option?",
				"  › 1. A",
				"    2. B",
				"",
				"按 Enter 确认删除吗？",
				"",
				"enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
			wantPrompt: "按 Enter 确认删除吗？",
		},
		{
			name: "Chinese statement mentioning Enter and confirm with object",
			nextScreen: strings.Join([]string{
				"Which option?",
				"  › 1. A",
				"    2. B",
				"",
				"按 Enter 确认删除生产数据",
				"",
				"enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
			wantPrompt: "按 Enter 确认删除生产数据",
		},
		{
			name: "English question mentioning Enter and confirm",
			nextScreen: strings.Join([]string{
				"Which option?",
				"  › 1. A",
				"    2. B",
				"",
				"Press Enter to confirm deleting production?",
				"",
				"enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
			wantPrompt: "Press Enter to confirm deleting production?",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.mu.Lock()
			f.panes[w.PaneID].kind = "codex"
			f.panes[w.PaneID].screen = tc.nextScreen
			f.mu.Unlock()

			// Ask endpoint must refuse stale options and guide back to the session.
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/panes/{id}/ask", sp.s.paneAsk)
			req := httptest.NewRequest(http.MethodGet, "/api/panes/"+w.PaneID+"/ask", nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			var askResp struct {
				Asking bool `json:"asking"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &askResp); err != nil {
				t.Fatal(err)
			}
			if askResp.Asking {
				t.Fatalf("paneAsk leaked stale choices under natural-language prompt: %s", rec.Body.String())
			}

			a := parseApproval(tc.nextScreen)
			if len(a.Choices) != 0 || !strings.Contains(a.Question, tc.wantPrompt) {
				t.Fatalf("parseApproval = choices:%+v q:%q, want no choices and %q", a.Choices, a.Question, tc.wantPrompt)
			}

			// Submitting the stale choice A from the prior question must return 409 and send zero keys.
			code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "A", "sig": sig1})
			if code != http.StatusConflict {
				t.Fatalf("stale A under %q = %d (%v), want 409 Conflict", tc.wantPrompt, code, out)
			}
			if writes := f.count("pane.send_keys"); writes != 0 {
				t.Fatalf("sent %d keystrokes for stale A, want 0", writes)
			}
		})
	}
}

func TestQuotedOptionsAndCursorInCodeOrFreeformPrompt(t *testing.T) {
	t.Parallel()

	t.Run("code or quote with numbered list and cursor glyph before free-form question", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"• Queued follow-up inputs",
			"",
			"  Review this snippet before answering:",
			"    1. First quoted line",
			"    2. Second quoted line",
			"    › quoted prompt marker",
			"",
			"  What error message should we return?",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("quoted lines parsed as menu: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "What error message should we return?") {
			t.Fatalf("question = %q", a.Question)
		}
	})

	t.Run("multi-question Codex dialog with choices on question 2/2 ignores question 1/2", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Question 1/2 (2 unanswered)",
			"Which mode?",
			"  1. Fast",
			"  2. Thorough",
			"",
			"Question 2/2 (1 unanswered)",
			"Which environment?",
			"  › 1. Staging",
			"    2. Production",
			"",
			"enter to submit · esc to interrupt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if !visible || a.Truncated {
			t.Fatalf("question 2/2 with choices: visible=%v truncated=%v q=%q", visible, a.Truncated, a.Question)
		}
		if !slices.Equal(choiceLabels(a), []string{"Staging", "Production"}) {
			t.Fatalf("choices = %v, want [Staging Production]", choiceLabels(a))
		}
		if strings.Contains(a.Question, "Fast") || !strings.Contains(a.Question, "Which environment?") {
			t.Fatalf("question = %q", a.Question)
		}
	})

	t.Run("new Codex queued question below historical Bash command isolates old approval", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"────────────────────────────────────────────────────────",
			" Bash command",
			"   git status",
			" Do you want to proceed?",
			"   1. Yes",
			"   2. No",
			"",
			"• Working (6s • esc to interrupt)",
			"",
			"• Queued follow-up inputs",
			"",
			"  What branch should we cut from?",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("historical Bash command leaked into queued question: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "What branch should we cut from?") || strings.Contains(a.Question, "git status") {
			t.Fatalf("question = %q", a.Question)
		}
	})
}

func TestDialogLocalizationWrappedLastChoiceAndFooters(t *testing.T) {
	t.Parallel()

	t.Run("comma-separated standalone key hint preserves dialog choices", func(t *testing.T) {
		t.Parallel()
		a, visible := visibleApproval(routineContinueMenu)
		if !visible {
			t.Fatalf("routineContinueMenu rejected: choices=%+v hint=%q after=%d q=%q", a.Choices, a.Hint, a.after, a.Question)
		}
		if !slices.Equal(choiceLabels(a), []string{"Continue", "Cancel"}) {
			t.Fatalf("choices = %v, want [Continue Cancel]", choiceLabels(a))
		}
	})

	t.Run("new prompt starting with Enter immediately below old key hint is not absorbed as hint continuation", func(t *testing.T) {
		q1 := strings.Join([]string{
			"Which environment?",
			"  › 1. A",
			"    2. B",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")
		a1, ok := visibleApproval(q1)
		if !ok {
			t.Fatal("initial dialog must be visible")
		}
		sig1 := askSig(a1)

		for _, tc := range []struct {
			name   string
			prompt string
		}{
			{"colon freeform prompt starting with Enter", "Enter the branch name:"},
			{"plain freeform prompt starting with Enter", "Enter the branch name"},
			{"indented colon prompt starting with Enter", "    Enter the branch name:"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				nextScreen := strings.Join([]string{
					"Which environment?",
					"  › 1. A",
					"    2. B",
					"  enter submit   ⌃] skip   ⇧→ main prompt",
					tc.prompt,
					"  enter submit   ⌃] skip   ⇧→ main prompt",
				}, "\n")
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "codex"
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

	t.Run("proxy error question and indented prompt below status footer reject stale submit", func(t *testing.T) {
		q1 := strings.Join([]string{
			"Which environment?",
			"  › 1. A",
			"    2. B",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		for _, tc := range []struct {
			name      string
			extra     []string
			wantInQ   string
		}{
			{
				name: "question mentioning HTTP 407 Proxy Authentication Required",
				extra: []string{
					"",
					"How do you resolve HTTP 407 Proxy Authentication Required?",
					"  enter submit   ⌃] skip   ⇧→ main prompt",
				},
				wantInQ: "How do you resolve HTTP 407 Proxy Authentication Required?",
			},
			{
				name: "HTTP 407 status followed by indented prompt",
				extra: []string{
					"",
					"HTTP 407 Proxy Authentication Required",
					"  Enter the branch name",
					"  enter submit   ⌃] skip   ⇧→ main prompt",
				},
				wantInQ: "Enter the branch name",
			},
			{
				name: "warning status followed by indented prompt",
				extra: []string{
					"",
					"⚠ 2 warnings",
					"  Enter the branch name",
					"  enter submit   ⌃] skip   ⇧→ main prompt",
				},
				wantInQ: "Enter the branch name",
			},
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

				nextScreen := q1 + "\n" + strings.Join(tc.extra, "\n")
				f.mu.Lock()
				f.panes[w.PaneID].screen = nextScreen
				f.mu.Unlock()

				a, visible := visibleApproval(nextScreen)
				if visible || len(a.Choices) != 0 {
					t.Fatalf("stale menu survived under %s: visible=%v choices=%+v", tc.name, visible, a.Choices)
				}
				if !strings.Contains(a.Question, tc.wantInQ) {
					t.Fatalf("question = %q, want %q", a.Question, tc.wantInQ)
				}

				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "A", "sig": sig1})
				if code != http.StatusConflict {
					t.Fatalf("stale A under %s = %d (%v), want 409 Conflict", tc.name, code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes under %s, want 0", writes, tc.name)
				}
			})
		}
	})

	t.Run("choice continuation preserves leading indentation, line breaks, and double spaces for both last and non-last options", func(t *testing.T) {
		cases := []struct {
			name    string
			screenA string
			screenB string
			choice  string
		}{
			{
				name: "last option first continuation indent 7 vs 11",
				screenA: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"       staging",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Which target should we use?",
					"  › 1. A",
					"    2. B",
					"           staging",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				choice: "B",
			},
			{
				name: "last option two lines with double spaces in filenames",
				screenA: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"    2. B",
					"       cat 'one  file'",
					"       and  more",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"    2. B",
					"       cat 'one file' and more",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				choice: "B",
			},
			{
				name: "non-last option description line break changes",
				screenA: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"       echo git push origin main",
					"    2. B",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"       echo",
					"       git push origin main",
					"    2. B",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				choice: "A",
			},
			{
				name: "non-last option description indent 7 vs 11",
				screenA: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"       echo ok",
					"    2. B",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				screenB: strings.Join([]string{
					"Which command should we run?",
					"  › 1. A",
					"           echo ok",
					"    2. B",
					"",
					"  Enter to confirm · Esc to cancel",
				}, "\n"),
				choice: "A",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sp, f, w, _ := decisionTestSuper(t)
				f.mu.Lock()
				f.panes[w.PaneID].kind = "codex"
				f.panes[w.PaneID].screen = tc.screenA
				f.mu.Unlock()

				sigA, a := readAsk(t, sp, w.PaneID)
				if len(a.Choices) != 2 {
					t.Fatalf("choices = %+v", a.Choices)
				}
				if tc.name == "last option two lines with double spaces in filenames" {
					wantDesc := "cat 'one  file'\nand  more"
					if a.Choices[1].Desc != wantDesc {
						t.Fatalf("last desc = %q, want %q", a.Choices[1].Desc, wantDesc)
					}
				}
				if tc.name == "last option first continuation indent 7 vs 11" {
					bParsed := parseApproval(tc.screenB)
					if bParsed.Choices[1].Desc != "    staging" {
						t.Fatalf("indented desc = %q, want %q", bParsed.Choices[1].Desc, "    staging")
					}
				}

				f.mu.Lock()
				f.panes[w.PaneID].screen = tc.screenB
				f.mu.Unlock()

				code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": tc.choice, "sig": sigA})
				if code != http.StatusConflict {
					t.Fatalf("stale %s = %d (%v), want 409 Conflict", tc.choice, code, out)
				}
				if writes := f.count("pane.send_keys"); writes != 0 {
					t.Fatalf("sent %d keystrokes, want 0", writes)
				}
			})
		}
	})

	t.Run("Chinese dialog with wrapped last choice and localized hints stays visible", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name     string
			screen   string
			want     []string
			wantDesc string
		}{
			{
				name: "CJK flush-left wrapped last choice with Esc 取消",
				screen: strings.Join([]string{
					"当前模型配额已用尽，请选择后续处理：",
					"  › 1. 切换其他可用模型继续执行当前任务",
					"    2. 等待配额在明天凌晨一点零八分自动重",
					"置并保留上下文",
					"",
					"  Esc 取消",
				}, "\n"),
				want:     []string{"切换其他可用模型继续执行当前任务", "等待配额在明天凌晨一点零八分自动重"},
				wantDesc: "置并保留上下文",
			},
			{
				name: "Chinese hint with action before key name",
				screen: strings.Join([]string{
					"选择导出格式：",
					"  › 1. 电子表格",
					"    2. Markdown",
					"",
					"  确认 (Enter) · 取消 (Esc)",
				}, "\n"),
				want: []string{"电子表格", "Markdown"},
			},
			{
				name: "Chinese Codex queued hint",
				screen: strings.Join([]string{
					"• Queued follow-up inputs",
					"",
					"  请选择部署环境：",
					"  › 1. 预发环境",
					"    2. 生产环境",
					"",
					"  enter 提交   ⌃] 跳过   ⇧→ 主输入框",
				}, "\n"),
				want: []string{"预发环境", "生产环境"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				a, visible := visibleApproval(tc.screen)
				if !visible {
					t.Fatalf("localized dialog rejected: choices=%+v hint=%q after=%d q=%q", a.Choices, a.Hint, a.after, a.Question)
				}
				if !slices.Equal(choiceLabels(a), tc.want) {
					t.Fatalf("choices = %v, want %v", choiceLabels(a), tc.want)
				}
				if tc.wantDesc != "" && a.Choices[len(a.Choices)-1].Desc != tc.wantDesc {
					t.Fatalf("last choice desc = %q, want %q", a.Choices[len(a.Choices)-1].Desc, tc.wantDesc)
				}
			})
		}
	})

	t.Run("unspaced Chinese free-form prompt below short stale options is not mistaken for a wrap", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"  1. A",
			"  2. B",
			"请输入你要发布的目标分支名称：",
			"enter 提交   ⌃] 跳过",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("stale options leaked under Chinese free-form prompt: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "请输入你要发布的目标分支名称：") {
			t.Fatalf("question = %q", a.Question)
		}
	})

	t.Run("Claude wrapped countdown warning and wrapped key hint stay visible", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"────────────────────────────────────────────────────────────────────────────────",
			" Bash command",
			"   echo very-long-command-line-that-widens-terminal-width-beyond-the-footer-wrap-column",
			" Do you want to proceed?",
			" ❯ 1. Yes",
			"   2. No",
			"",
			" Esc to cancel · Tab to amend ·",
			" ctrl+e to explain",
			" ⚠ Claude Code will automatically block this request in 1:30,",
			" to avoid holding up an unattended session",
		}, "\n")

		a, visible := visibleApproval(screen)
		if !visible {
			t.Fatalf("Claude dialog with wrapped footer rejected: choices=%+v after=%d q=%q", a.Choices, a.after, a.Question)
		}
		if !slices.Equal(choiceLabels(a), []string{"Yes", "No"}) {
			t.Fatalf("choices = %v, want [Yes No]", choiceLabels(a))
		}
	})
}
