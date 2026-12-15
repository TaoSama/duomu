package duomu

import (
	"strings"
	"testing"
)

func TestParseApprovalDoesNotLeakPriorToolOutput(t *testing.T) {
	t.Parallel()

	t.Run("rules_inside_and_below_options_do_not_replace_upper_boundary", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Stop Task (task-9f2a)",
			"  ⎿  Stopped background task task-9f2a",
			"● Read 1 file (ctrl+o to expand)",
			"───────────────────────────────────────────────────────────────────────────────",
			" ☐ Scope  ☐ Confirm  ✔ Submit",
			"",
			"  Which files should we include in the patch?",
			"",
			"  ❯ 1. Changed files only",
			"       Minimal patch set",
			"    2. All tracked files",
			"       Full snapshot",
			"    3. Type something.",
			"───────────────────────────────────────────────────────────────────────────────",
			"    4. Chat about this",
			"───────────────────────────────────────────────────────────────────────────────",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 4 || a.Choices[0].Label != "Changed files only" || a.Choices[3].Label != "Chat about this" {
			t.Fatalf("unexpected choices: %+v", a.Choices)
		}
		if !strings.Contains(a.Question, "Which files should we include in the patch?") {
			t.Fatalf("question missing prompt: %q", a.Question)
		}
		for _, leaked := range []string{"Stop Task", "Stopped background task", "Read 1 file"} {
			if strings.Contains(a.Question, leaked) {
				t.Fatalf("question leaked prior output %q: %q", leaked, a.Question)
			}
		}
	})

	t.Run("titled_rule_supplies_heading_and_upper_boundary", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Stop Task (task-1)",
			"  ⎿  Stopped",
			"╭─ Confirm deployment ──────────────────────────────────────────╮",
			"│  Target: staging",
			"│  ❯ 1. Yes",
			"│    2. No",
			"╰───────────────────────────────────────────────────────────────╯",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want 2", a.Choices)
		}
		if strings.Contains(a.Question, "Stop Task") || strings.Contains(a.Question, "Stopped") {
			t.Fatalf("question crossed titled rule: %q", a.Question)
		}
		if !strings.HasPrefix(a.Question, "  Confirm deployment\n\n  Target: staging") {
			t.Fatalf("titled heading and body indentation changed: %q", a.Question)
		}

		titleOnly := strings.Join([]string{
			"● Stop Task (task-2)",
			"  ⎿  Stopped",
			"╭─ Select an option ────────────────────────────────────────────╮",
			"│ ❯ 1. Option A",
			"│   2. Option B",
			"╰───────────────────────────────────────────────────────────────╯",
		}, "\n")
		if got := parseApproval(titleOnly).Question; got != "Select an option" {
			t.Fatalf("title-only question = %q", got)
		}
	})

	t.Run("missing_upper_rule_uses_tab_bar", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Stop Task (task-1)",
			"  ⎿  Stopped task-1",
			"● Monitor (watch test)",
			"  ⎿  Exited 0",
			"Read 1 file (ctrl+o to expand)",
			"",
			" ← ☒ Step 1  ☐ Scope  ✔ Submit",
			"",
			"  Which scope should we update?",
			"",
			"  ❯ 1. Local only",
			"    2. Workspace",
			"────────────────────────────────────────────────────────────────",
			"    3. Chat about this",
			"Enter to select · ↑/↓ to navigate · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if !strings.Contains(a.Question, "Which scope should we update?") {
			t.Fatalf("question missing prompt: %q", a.Question)
		}
		for _, leaked := range []string{"Stop Task", "Monitor", "Read 1 file", "Exited 0"} {
			if strings.Contains(a.Question, leaked) {
				t.Fatalf("question leaked %q without upper rule: %q", leaked, a.Question)
			}
		}
	})

	t.Run("missing_upper_rule_and_tab_uses_tool_output", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Stop Task (task-1)",
			"  ⎿  Stopped task-1",
			"     exit status 0",
			"● Monitor (watch)",
			"  ⎿  Done",
			"Read 1 file (ctrl+o to expand)",
			"",
			"  Do you want to proceed with the migration?",
			"",
			"  ❯ 1. Yes",
			"    2. No",
			"────────────────────────────────────────────────────────────────",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if strings.TrimSpace(a.Question) != "Do you want to proceed with the migration?" {
			t.Fatalf("question = %q", a.Question)
		}
	})

	t.Run("legitimate_dialog_prose_is_preserved", func(t *testing.T) {
		t.Parallel()
		checks := parseApproval(strings.Join([]string{
			"Changes ready to commit:",
			"✔ All unit tests passed",
			"✔ Lint clean",
			"Do you want to push?",
			"❯ 1. Yes",
			"  2. No",
		}, "\n"))
		if !strings.Contains(checks.Question, "Changes ready to commit:") || !strings.Contains(checks.Question, "All unit tests passed") {
			t.Fatalf("checkmark prose truncated: %q", checks.Question)
		}
		bullets := parseApproval(strings.Join([]string{
			"Security notice:",
			"● This action removes temporary files",
			"Do you want to continue?",
			"❯ 1. Yes",
			"  2. No",
		}, "\n"))
		if !strings.Contains(bullets.Question, "Security notice:") || !strings.Contains(bullets.Question, "temporary files") {
			t.Fatalf("bullet prose truncated: %q", bullets.Question)
		}
	})
}
