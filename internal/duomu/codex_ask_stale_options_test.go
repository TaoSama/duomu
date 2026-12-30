package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCodexStaleOptionsDoNotLeakIntoNewQuestion(t *testing.T) {
	t.Parallel()

	t.Run("stale options above queued follow-up header with free-form new question", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"  1. A",
			"  2. B",
			"",
			"• Queued follow-up inputs",
			"",
			"  What release note should we publish?",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible {
			t.Fatalf("stale options were treated as a visible dialog: choices=%+v question=%q", a.Choices, a.Question)
		}
		if len(a.Choices) != 0 {
			t.Fatalf("parseApproval leaked stale choices: %+v", a.Choices)
		}
		if !strings.Contains(a.Question, "What release note should we publish?") {
			t.Fatalf("question lost current prompt: %q", a.Question)
		}
		for _, stale := range []string{"1. A", "2. B"} {
			if strings.Contains(a.Question, stale) {
				t.Fatalf("question leaked stale option %q: %q", stale, a.Question)
			}
		}
		if _, left := screenLeftDialog("codex", screen); left {
			t.Fatal("free-form question with submit hint must remain blocked")
		}
	})

	t.Run("stale cursor options above queued follow-up header with free-form input line", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"? Which deployment target?",
			"",
			"  › 1. Staging",
			"    2. Production",
			"",
			"• Working (18s • esc to interrupt)",
			"",
			"• Queued follow-up inputs",
			"",
			"  Please enter the custom tag name:",
			"  Type your answer",
			"",
			"  enter submit   ^] skip   shift+→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("expected no choices for free-form follow-up, got visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "Please enter the custom tag name:") {
			t.Fatalf("question = %q, want current prompt", a.Question)
		}
	})

	t.Run("stale options above blank-separated new free-form question without queued header", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Which option do you want?",
			"  1. A",
			"  2. B",
			"",
			"What branch name should we use?",
			"",
			"enter submit   ^] skip   shift+→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("stale options above new question leaked: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "What branch name should we use?") {
			t.Fatalf("question = %q, want current prompt", a.Question)
		}
		if strings.Contains(a.Question, "1. A") || strings.Contains(a.Question, "2. B") {
			t.Fatalf("question leaked stale options: %q", a.Question)
		}
	})

	t.Run("stale options above horizontal rule and new free-form question", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Which color?",
			"  1. A",
			"  2. B",
			"────────────────────────────────────────────────────────",
			"What filename should I write?",
			"",
			"enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("stale options above rule leaked: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "What filename should I write?") {
			t.Fatalf("question = %q, want current prompt", a.Question)
		}
	})

	t.Run("stale options under question 1/2 do not leak into free-form question 2/2", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Question 1/2 (2 unanswered)",
			"Which mode?",
			"  1. Fast",
			"  2. Thorough",
			"",
			"Question 2/2 (1 unanswered)",
			"Any extra notes?",
			"  Type your answer (optional)",
			"",
			"enter to submit · esc to interrupt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("question 1/2 options leaked into question 2/2: visible=%v choices=%+v", visible, a.Choices)
		}
		if !strings.Contains(a.Question, "Any extra notes?") || strings.Contains(a.Question, "Fast") {
			t.Fatalf("question = %q, want only question 2/2", a.Question)
		}
	})

	t.Run("ambiguous single-choice new question does not fall back to stale options", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"  1. A",
			"  2. B",
			"",
			"• Queued follow-up inputs",
			"",
			"  Confirm target?",
			"  › 1. Only one choice",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("expected no choices when current question is unreadable, got visible=%v choices=%+v", visible, a.Choices)
		}
	})

	t.Run("indented free-form prompt with cursor input line is not a cursor menu", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"  1. A",
			"  2. B",
			"",
			"• Queued follow-up inputs",
			"",
			"  Enter the branch name:",
			"  › Type your answer",
			"",
			"  enter submit   ⌃] skip   ⇧→ main prompt",
		}, "\n")

		a, visible := visibleApproval(screen)
		if visible || len(a.Choices) != 0 {
			t.Fatalf("free-form prompt with cursor input parsed as menu: visible=%v choices=%+v", visible, a.Choices)
		}
	})
}

func TestCodexSameOptionCountDifferentQuestions(t *testing.T) {
	t.Parallel()

	q1 := strings.Join([]string{
		"• Queued follow-up inputs",
		"",
		"  Which color do you prefer?",
		"",
		"  › 1. A",
		"    2. B",
		"",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")

	q2SameLabels := strings.Join([]string{
		"  Which color do you prefer?",
		"  1. A",
		"  2. B",
		"",
		"• Working (9s • esc to interrupt)",
		"",
		"• Queued follow-up inputs",
		"",
		"  Which release channel do you want?",
		"",
		"  › 1. A",
		"    2. B",
		"",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")

	q2DifferentLabels := strings.Join([]string{
		"  Which color do you prefer?",
		"  1. A",
		"  2. B",
		"",
		"• Queued follow-up inputs",
		"",
		"  Which size do you prefer?",
		"",
		"  › 1. Small",
		"    2. Large",
		"",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")

	a1, ok1 := visibleApproval(q1)
	a2Same, ok2Same := visibleApproval(q2SameLabels)
	a2Diff, ok2Diff := visibleApproval(q2DifferentLabels)
	if !ok1 || !ok2Same || !ok2Diff {
		t.Fatalf("visible = (%v, %v, %v), want all true", ok1, ok2Same, ok2Diff)
	}
	if !slices.Equal(choiceLabels(a2Diff), []string{"Small", "Large"}) {
		t.Fatalf("q2 different labels choices = %v, want [Small Large]", choiceLabels(a2Diff))
	}
	if strings.Contains(a2Diff.Question, "Which color") || !strings.Contains(a2Diff.Question, "Which size") {
		t.Fatalf("q2 different labels question = %q", a2Diff.Question)
	}
	if strings.Contains(a2Same.Question, "Which color") || !strings.Contains(a2Same.Question, "Which release channel") {
		t.Fatalf("q2 same labels question = %q", a2Same.Question)
	}
	if askSig(a1) == askSig(a2Same) {
		t.Fatalf("same-option-count different questions produced identical signature %q", askSig(a1))
	}
	if askSig(a1) == askSig(a2Diff) {
		t.Fatalf("different questions produced identical signature %q", askSig(a1))
	}
}

func TestCodexAskGuidesToSessionWhenChoicesUnreliable(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	f.mu.Lock()
	f.panes[w.PaneID].kind = "codex"
	f.panes[w.PaneID].screen = strings.Join([]string{
		"  1. A",
		"  2. B",
		"",
		"• Queued follow-up inputs",
		"",
		"  What release note should we publish?",
		"",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")
	f.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/panes/{id}/ask", sp.s.paneAsk)
	req := httptest.NewRequest(http.MethodGet, "/api/panes/"+w.PaneID+"/ask", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ask status = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Asking bool `json:"asking"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Asking {
		t.Fatalf("paneAsk must return asking=false when only stale options exist: %s", rec.Body.String())
	}

	sp.workerDialog(t.Context(), w)
	sp.mu.Lock()
	last := sp.lastAskLocked(w.PaneID)
	status := w.Status
	sp.mu.Unlock()
	if status != "blocked" {
		t.Fatalf("worker status = %q, want blocked", status)
	}
	if last == nil || last.Ask == nil {
		t.Fatal("expected blocked worker ask entry so user can open the session")
	}
	if len(last.Ask.Choices) != 0 || last.Ask.Sig != "" {
		t.Fatalf("worker ask entry leaked stale choices: choices=%v sig=%q", last.Ask.Choices, last.Ask.Sig)
	}
	if writes := f.count("pane.send_keys"); writes != 0 {
		t.Fatalf("workerDialog sent %d keys, want 0", writes)
	}
}

func TestCodexSubmitRejectsWhenQuestionChangesBeforeSubmit(t *testing.T) {
	q1 := strings.Join([]string{
		"• Queued follow-up inputs",
		"",
		"  Which color do you prefer?",
		"",
		"  › 1. A",
		"    2. B",
		"",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")

	cases := []struct {
		name       string
		nextScreen string
	}{
		{
			name: "switched to free-form question while stale options remain above",
			nextScreen: strings.Join([]string{
				"  Which color do you prefer?",
				"  1. A",
				"  2. B",
				"",
				"• Queued follow-up inputs",
				"",
				"  What custom label should we use?",
				"",
				"  enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
		},
		{
			name: "switched to another question with identical option labels",
			nextScreen: strings.Join([]string{
				"• Queued follow-up inputs",
				"",
				"  Which release channel do you prefer?",
				"",
				"  › 1. A",
				"    2. B",
				"",
				"  enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
		},
		{
			name: "switched to another question with different options",
			nextScreen: strings.Join([]string{
				"• Queued follow-up inputs",
				"",
				"  Which size do you prefer?",
				"",
				"  › 1. Small",
				"    2. Large",
				"",
				"  enter submit   ⌃] skip   ⇧→ main prompt",
			}, "\n"),
		},
	}

	a1, ok := visibleApproval(q1)
	if !ok {
		t.Fatal("initial Codex question must be visible")
	}
	sig1 := askSig(a1)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, w, _ := decisionTestSuper(t)
			f.mu.Lock()
			f.panes[w.PaneID].kind = "codex"
			f.panes[w.PaneID].screen = tc.nextScreen
			f.mu.Unlock()

			code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "A", "sig": sig1})
			if code != http.StatusConflict {
				t.Fatalf("status = %d (%v), want 409 Conflict", code, out)
			}
			errMsg, _ := out["error"].(string)
			if !strings.Contains(errMsg, "变化") {
				t.Fatalf("error = %q, want explanation that the dialog changed", errMsg)
			}
			if writes := f.count("pane.send_keys"); writes != 0 {
				t.Fatalf("sent %d keystrokes after question changed, want 0", writes)
			}
		})
	}
}

func TestCodexOrdinarySingleQuestionStillWorks(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	screen := readDialogFixture(t, "codex-question-expanded")
	f.mu.Lock()
	f.panes[w.PaneID].kind = "codex"
	f.panes[w.PaneID].screen = screen
	f.mu.Unlock()

	a, ok := visibleApproval(screen)
	if !ok {
		t.Fatalf("single Codex question not visible: %+v", a)
	}
	if a.Truncated {
		t.Fatalf("single Codex question marked truncated: %+v", a)
	}
	if !slices.Equal(choiceLabels(a), []string{"Red", "Green", "Blue", "Other"}) {
		t.Fatalf("choices = %v, want [Red Green Blue Other]", choiceLabels(a))
	}
	if strings.TrimSpace(a.Question) != "Which color do you prefer?" {
		t.Fatalf("question = %q", a.Question)
	}
	noBlank := strings.Join([]string{
		"• Queued follow-up inputs",
		"  Updated 2 files in staging.",
		"  Which color do you prefer?",
		"  › 1. Red",
		"    2. Blue",
		"  enter submit   ⌃] skip   ⇧→ main prompt",
	}, "\n")
	if anb, oknb := visibleApproval(noBlank); !oknb || anb.Truncated || !strings.Contains(anb.Question, "Updated 2 files") {
		t.Fatalf("tight queued question regressed: ok=%v truncated=%v q=%q", oknb, anb.Truncated, anb.Question)
	}
	code, out := decide(t, sp, map[string]any{"pane": w.PaneID, "choice": "Blue", "sig": askSig(a)})
	if code != http.StatusOK || out["picked"] != "Blue" {
		t.Fatalf("decide = %d %v", code, out)
	}
	f.mu.Lock()
	keys := slices.Clone(f.panes[w.PaneID].sentKeys)
	f.mu.Unlock()
	if !slices.Equal(keys, []string{"down", "down", "enter"}) {
		t.Fatalf("sentKeys = %v, want [down down enter]", keys)
	}
}

func TestClaudeDialogsUnchanged(t *testing.T) {
	t.Parallel()

	t.Run("ask user question box with descriptions and separator rules", func(t *testing.T) {
		t.Parallel()
		a, ok := visibleApproval(askBox)
		if !ok {
			t.Fatalf("Claude askBox not visible: %+v", a)
		}
		want := []string{"Red", "Blue", "Green", "Type something.", "Chat about this"}
		if !slices.Equal(choiceLabels(a), want) {
			t.Fatalf("choices = %v, want %v", choiceLabels(a), want)
		}
		if a.Choices[0].Desc != "warm" || a.Choices[2].Desc != "fresh" {
			t.Fatalf("option descriptions regressed: %+v", a.Choices)
		}
		if !strings.HasSuffix(a.Question, "Which color for the button?") {
			t.Fatalf("question = %q", a.Question)
		}
	})

	t.Run("multi-tab ask user question ignores stale numbered list above tabs", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Previous summary:",
			"  1. Old item",
			"  2. Another old item",
			"───────────────────────────────────────────────────────────────────────",
			" ☐ Scope  ☐ Confirm  ✔ Submit",
			"",
			"  Which files should we include?",
			"",
			"  ❯ 1. Changed files only",
			"       Minimal patch set",
			"    2. All tracked files",
			"       Full snapshot",
			"    3. Type something.",
			"───────────────────────────────────────────────────────────────────────",
			"    4. Chat about this",
			"───────────────────────────────────────────────────────────────────────",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		a, ok := visibleApproval(screen)
		if !ok {
			t.Fatalf("Claude multi-tab question not visible: %+v", a)
		}
		want := []string{"Changed files only", "All tracked files", "Type something.", "Chat about this"}
		if !slices.Equal(choiceLabels(a), want) {
			t.Fatalf("choices = %v, want %v", choiceLabels(a), want)
		}
		if strings.Contains(a.Question, "Old item") {
			t.Fatalf("question leaked old items: %q", a.Question)
		}
	})

	t.Run("bash approval and folder trust remain visible", func(t *testing.T) {
		t.Parallel()
		for name, screen := range map[string]string{
			"wrapped bash/read approval": wrappedMenu,
			"folder trust":               readDialogFixture(t, "claude-folder-trust"),
			"cursor trust":               cursorTrust,
		} {
			a, ok := visibleApproval(screen)
			if !ok || len(a.Choices) < 2 {
				t.Errorf("%s regressed: ok=%v choices=%+v", name, ok, a.Choices)
			}
		}
	})
}
