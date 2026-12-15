package duomu

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// silent1210SubagentRunScreen is the real bottom of an Antigravity pane while
// two parallel subagents are still running (silent-errors daily 2026-12-10,
// #t39416 / decision e39415). The two "● Agent(...)" status rows and the
// "esc to cancel … N subagent(s)" run footer must never become a 2-choice
// BLOCKED dialog.
const silent1210SubagentRunScreen = `>

  ● Agent(research: iOS & TestFlight Reviewer) · Gemini 4 Neon  Messaged Parent Agent · 8m11s
  ● Agent(research: Share Card & Option Composer Reviewer) · Gemini 4 Neon  Comprehensive checks confirm stri... · 9m7s

esc to cancel                                                               auto · Gemini 4 Neon · high · 2 subagent(s)
`

func TestSilent1210ApprovalSubagentRunScreenIsNotDialog(t *testing.T) {
	t.Parallel()

	a := parseApproval(silent1210SubagentRunScreen)
	if len(a.Choices) != 0 {
		t.Fatalf("running subagent rows parsed as choices: %+v", a.Choices)
	}
	if screenAsks(silent1210SubagentRunScreen) {
		t.Fatal("subagent run screen reported as a dialog")
	}
	if _, ok := visibleApproval(silent1210SubagentRunScreen); ok {
		t.Fatal("visibleApproval accepted the subagent run screen")
	}
	if strings.Contains(strings.ToLower(a.Hint), "subagent") {
		t.Fatalf("run footer used as the dialog hint: %q", a.Hint)
	}
}

// The first Agent row of the real capture is exactly 89 runes after the bullet,
// inside cursorRe's old {1,90} window; the second is 115 and was only swallowed
// by the downward extension. The false menu needs both rows: the short upper
// row anchors and the long lower row is absorbed. Length must no longer decide
// whether an Agent status row is a menu cursor.
func TestSilent1210ApprovalSubagentLineLengthBoundary(t *testing.T) {
	t.Parallel()

	// Fixed long second row, 115 runes after the bullet, as in the capture.
	lower := "  ● Agent(research: Share Card & Option Composer Reviewer) · Gemini 4 Neon  Comprehensive checks confirm stri... · 9m7s"
	if got := utf8.RuneCountInString(strings.TrimSpace(strings.TrimPrefix(lower, "  ● "))); got != 115 {
		t.Fatalf("lower row setup length = %d, want 115", got)
	}
	for _, n := range []int{88, 89, 90, 91} {
		upperBody := "Agent(" + strings.Repeat("x", n-7) + ")"
		if got := utf8.RuneCountInString(upperBody); got != n {
			t.Fatalf("test setup: upper body length = %d, want %d", got, n)
		}
		screen := "> \n\n  ● " + upperBody + "\n" + lower + "\n\nesc to cancel    auto · Gemini 4 Neon · high · 2 subagent(s)\n"
		a := parseApproval(screen)
		if len(a.Choices) != 0 {
			t.Errorf("upper body length %d: subagent rows became choices %+v", n, a.Choices)
		}
		if screenAsks(screen) {
			t.Errorf("upper body length %d: screen seen as dialog", n)
		}
	}
}

// Genuine unnumbered cursor menus must keep working after the tool-line skip.
func TestSilent1210ApprovalRealCursorMenusStillAsk(t *testing.T) {
	t.Parallel()

	menus := map[string]string{
		"claude cursor trust": cursorTrust,
		"agy cursor trust":    agyTrust,
		"plain cursor menu": `Choose an option:
❯ Approve and continue
  Deny
Enter to confirm · Esc to cancel`,
		"agy indented cursor menu": `Run this action?
  > Allow once
    Always allow
    Deny
  ↑/↓ Navigate · enter Confirm · esc Cancel`,
	}
	for name, screen := range menus {
		a := parseApproval(screen)
		if len(a.Choices) < 2 {
			t.Errorf("%s: choices = %+v, want at least 2", name, a.Choices)
		}
		if !screenAsks(screen) {
			t.Errorf("%s: real cursor menu not recognized as a dialog", name)
		}
	}
}

// Tool-output rows adjacent to a real cursor menu must not be absorbed as
// extra options by the upward/downward extension.
func TestSilent1210ApprovalMenuExtensionSkipsToolLines(t *testing.T) {
	t.Parallel()

	t.Run("tool row below cursor option", func(t *testing.T) {
		t.Parallel()
		screen := "Choose an option\n❯ Yes\n  No\n  ● Read 3 files\nEnter to confirm · Esc to cancel\n"
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want exactly Yes/No", a.Choices)
		}
		for _, c := range a.Choices {
			if strings.Contains(c.Label, "Read") {
				t.Fatalf("tool row absorbed as choice: %+v", a.Choices)
			}
		}
		if !screenAsks(screen) {
			t.Fatal("real menu with adjacent tool row not recognized")
		}
	})

	t.Run("tool row above cursor option", func(t *testing.T) {
		t.Parallel()
		screen := "  ● Agent(running-check)\n  ❯ Yes\n    No\nEnter to confirm · Esc to cancel\n"
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want exactly Yes/No", a.Choices)
		}
		for _, c := range a.Choices {
			if strings.Contains(c.Label, "Agent") {
				t.Fatalf("agent status row absorbed as choice: %+v", a.Choices)
			}
		}
		if !screenAsks(screen) {
			t.Fatal("real menu above tool row not recognized")
		}
	})
}

// A titled permission box must keep its heading even when the body contains
// dotless tool-summary rows such as "Updated 2 files". The old heuristic cut
// from the last such row and wiped the "Bash command" heading, which made
// isPermissionApproval fall back to false and silently disable auto-approve.
func TestSilent1210ApprovalTitledRuleKeepsHeadingPastSummaryRows(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"╭─ Bash command ───────────────────────────────────────────────────────╮",
		"│ Updated 2 files",
		"│ Deleted 3 files",
		"│ Ran 4 commands",
		"│ Do you want to proceed?",
		"│ ❯ 1. Yes",
		"│   2. No",
		"╰───────────────────────────────────────────────────────────────────────╯",
	}, "\n")

	a := parseApproval(screen)
	if len(a.Choices) != 2 {
		t.Fatalf("choices = %+v, want 2", a.Choices)
	}
	if !strings.Contains(a.Question, "Bash command") {
		t.Fatalf("titled heading wiped by summary rows: %q", a.Question)
	}
	if !strings.Contains(a.Question, "Do you want to proceed?") {
		t.Fatalf("question body lost: %q", a.Question)
	}
	if !screenAsks(screen) {
		t.Fatal("titled bash approval not recognized as a dialog")
	}
	if !isPermissionApproval(a) {
		t.Fatalf("titled bash approval no longer classified as permission: %q", a.Question)
	}
}

// The run footer is identified by the subagent count even when it also carries
// the generic "auto ·" model line; a plain model status line without the count
// stays an ordinary status line and must not be flagged as a run bar.
func TestSilent1210ApprovalRunningBarPattern(t *testing.T) {
	t.Parallel()

	if !approvalRunningBarRe.MatchString("esc to cancel   auto · Gemini 4 Neon · high · 2 subagent(s)") {
		t.Error("real subagent run footer not matched")
	}
	if !approvalRunningBarRe.MatchString("esc to cancel · 3 subagents") {
		t.Error("plural subagent count footer not matched")
	}
	if approvalRunningBarRe.MatchString("auto · Gemini 4 Carbon · high") {
		t.Error("plain model status line must not match the subagent run bar")
	}
}
