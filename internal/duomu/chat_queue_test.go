package duomu

import (
	"slices"
	"strings"
	"testing"
)

func TestClaudeQueuePreview(t *testing.T) {
	tr := newTranscript("", "claude")
	check := func(want ...string) {
		t.Helper()
		if got := tr.claudeQueuePreview(); !slices.Equal(got, want) {
			t.Fatalf("queue = %q, want %q", got, want)
		}
		if len(tr.msgs) != 0 {
			t.Fatalf("queue operation changed transcript: %+v", tr.msgs)
		}
	}
	for _, row := range []string{
		`{"type":"queue-operation","operation":"enqueue","content":"<task-notification>internal</task-notification>"}`,
		`{"type":"queue-operation","operation":"enqueue","content":"same"}`,
		`{"type":"queue-operation","operation":"enqueue","content":"between"}`,
		`{"type":"queue-operation","operation":"enqueue","content":"same","commandUuid":"third"}`,
		`{"type":"queue-operation","operation":"enqueue","content":[{"type":"text","text":"with attachment"}]}`,
		`{"type":"queue-operation","operation":"enqueue","content":"subagent","isSidechain":true}`,
	} {
		tr.claudeLine([]byte(row))
	}
	check("same", "between", "same", "with attachment")
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"remove","commandUuid":"third"}`))
	check("same", "between", "with attachment")
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"dequeue"}`)) // internal event
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"dequeue"}`))
	check("between", "with attachment")
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"popAll","content":"between"}`))
	tr.claudeLine([]byte(`{"type":"queue-operation","operation":"popAll","content":"with attachment"}`))
	check()
}

func TestAgyQueuePreview(t *testing.T) {
	const screen = `▸ Earlier tool output
  ⎿ Tip: expand the steps to see tool output
▸ first message
▸ second message... (alt+m to send immediately)
─────────────────────────────
> unsent draft
─────────────────────────────
  Press up to edit queued messages              auto · Gemini 4 Neon · high`
	if got := agyQueuePreview(screen); !slices.Equal(got, []string{"first message", "second message..."}) {
		t.Fatalf("queue = %q", got)
	}
	sending := strings.Replace(screen, "─────────────────────────────", "  ⎿  Sending to agent...\n─────────────────────────────", 1)
	if got := agyQueuePreview(sending); !slices.Equal(got, []string{"first message", "second message..."}) {
		t.Fatalf("sending queue = %q", got)
	}
	const cleared = screen + "\n─────────────────────────────\n>\n─────────────────────────────\n? for shortcuts"
	if got := agyQueuePreview(cleared); len(got) != 0 {
		t.Fatalf("queue showed stale rows: %q", got)
	}
}

func TestAgyMultiSelectApproval(t *testing.T) {
	const screen = `Question
─────────────────────────────

Question 1/1: Choose colors

  1. [ ] Red
> 2. [x] Blue
  3. [ ] Green
  4. Write-in...

  ↑/↓ Navigate · space Toggle · enter Submit · esc Skip
esc to cancel                     auto · Gemini 4 Neon · high`
	a, ok := visibleApproval(screen)
	if !ok {
		t.Fatalf("not recognized as an approval: %+v", a)
	}
	for _, tc := range []struct {
		choice string
		keys   []string
	}{
		{"1", []string{"up", "space", "enter"}},
		{"Blue", []string{"enter"}},
		{"3", []string{"down", "space", "enter"}},
	} {
		got, ok := pickChoice(a, tc.choice)
		if !ok || !slices.Equal(got.Keys, tc.keys) {
			t.Errorf("choice %q = %+v, want %v", tc.choice, got, tc.keys)
		}
	}
}

func TestAgyWrappedCommandApproval(t *testing.T) {
	const menu = `Run this command?
> 1. Yes, run command
  2. Yes, and always allow in this conversation for commands that start with '/xxxhome/example-user/.local/bin/collie'
  3. Yes, and always allow for commands that start with '/xxxhome/example-user/.local/bin/collie' (Persist to
settings.json)
  4. No, cancel

  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command
esc to cancel                                                                               auto · Gemini 4 Neon · high`
	for _, tc := range []struct{ name, before string }{
		{"t21557", `Earlier review output wraps across the available columns.
   Summary: 1. Quiet receipts 2. Shell jobs 3. Switching 4. Quotas
   ⋯ (2 lines hidden)

`},
		{"t22630", `Reason: the auto-run safety check did not reach a decision
Requesting permission for:
   /home/example-user/.local/bin/collie report --worker review <<'EOF'
   Review changes requested.
   1. Check the existing tests
   EOF

`},
		{"t22650", `Requesting permission for:
   /home/example-user/.local/bin/collie report --worker review --re t1 <<'EOF'
   Check the status and response before closing the pane.
   Details: /home/example-user/Workspaces/review/report.md
   EOF

`},
		{"t22690", `The reference was raised by another session.
Requesting permission for:
   /home/example-user/.local/bin/collie report --worker review --re t2 <<'EOF'
   PASS: all review checks passed.
   EOF

`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := visibleApproval(tc.before + menu)
			if !ok || len(a.Choices) != 4 {
				t.Fatalf("approval choices = %+v, detected = %v", a.Choices, ok)
			}
			if got := a.Choices[2]; got.Desc != "" || !strings.HasSuffix(got.Label, "(Persist to settings.json)") {
				t.Errorf("wrapped choice = %+v", got)
			}
			for _, tc := range []struct {
				pick string
				keys []string
			}{
				{"1", []string{"enter"}},
				{"4", []string{"down", "down", "down", "enter"}},
			} {
				c, ok := pickChoice(a, tc.pick)
				if !ok || !slices.Equal(c.Keys, tc.keys) {
					t.Errorf("choice %q = %+v, want %v", tc.pick, c, tc.keys)
				}
			}
		})
	}
}

func TestApprovalFlushLeftContinuation(t *testing.T) {
	const narrow = `Review the proposed change to the file?
> 1. Apply
  2. Keep the existing terminal session and
continue working in the same directory
  3. Cancel

  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand
command
esc to cancel                               auto`
	a, ok := visibleApproval(narrow)
	if !ok || len(a.Choices) != 3 || a.Choices[1].Label != "Keep the existing terminal session and continue working in the same directory" {
		t.Fatalf("narrow approval = %+v, detected = %v", a.Choices, ok)
	}

	for _, body := range []string{
		"Separate prose",
		"\n" + strings.Repeat("x", 48),
	} {
		screen := "> 1. Continue\n" + body + "\n  2. Cancel\n\nEnter to confirm · Esc to cancel"
		if a, ok := visibleApproval(screen); ok {
			t.Errorf("unrelated prose was absorbed into a menu: %+v", a)
		}
	}
}
