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

func TestCodexQueuePreview(t *testing.T) {
	t.Run("stacked steering and follow-up with wrapped Chinese and truncated multiline", func(t *testing.T) {
		screen := strings.Join([]string{
			"⚠ Skill descriptions were shortened to fit the skills context budget. Codex can still see every skill, but some",
			"  descriptions are shorter.",
			"",
			"• Working (3s • esc to interrupt)",
			"",
			"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
			"  ↳ 这是一条非常长的中文排队测试消息，用来观察终端在宽度有限时如何折行或者截断这段内容并且确认不会丢字或者假装完整显示",
			"    一二三四五六七八九十",
			"",
			"• Queued follow-up inputs",
			"  ↳ 第一行内容",
			"    第二行内容",
			"    第三行内容",
			"    …",
			"    alt + ↑ edit last queued message",
			"",
			"› Ask Codex to do anything",
			"",
			"  gpt-5 · Context 4% used",
		}, "\n")
		want := []string{
			"这是一条非常长的中文排队测试消息，用来观察终端在宽度有限时如何折行或者截断这段内容并且确认不会丢字或者假装完整显示一二三四五六七八九十",
			"第一行内容\n第二行内容\n第三行内容\n…",
		}
		if got := codexQueuePreview(screen, nil); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("end of turn header and wrapped English", func(t *testing.T) {
		screen := strings.Join([]string{
			"• Working (12s • esc to interrupt)",
			"",
			"• Messages to be submitted at end of turn",
			"  ↳ Please check the integration test logs after the current build finishes and report any remaining failure",
			"    details from the output",
			"  ↳ short second follow-up",
			"",
			"› Ask Codex to do anything",
		}, "\n")
		want := []string{
			"Please check the integration test logs after the current build finishes and report any remaining failure details from the output",
			"short second follow-up",
		}
		if got := codexQueuePreview(screen, nil); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("filters internal Duomu events including multiline continuations", func(t *testing.T) {
		screen := strings.Join([]string{
			"• Working (18s • esc to interrupt)",
			"",
			"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
			"  ↳ [collie] Session start. Read ROUTER.md first.",
			"    Then handle the events below.",
			"    …",
			"  ↳ #t42 · chat:main · ping",
			"  ↳ You are worker test-w, managed by Duomu",
			"  ↳ <task-notification>internal</task-notification>",
			"  ↳ 真实的人类追问",
			"",
			"• Queued follow-up inputs",
			"  ? 1 question",
			"    ⇧← to answer",
			"",
			"› Ask Codex to do anything",
		}, "\n")
		want := []string{"真实的人类追问"}
		if got := codexQueuePreview(screen, nil); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("deduplicates against recorded transcript without hiding repeated prompts", func(t *testing.T) {
		tr := newTranscript("", "codex")
		tr.msgs = []*Message{
			{Kind: "user", Text: "continue"},
			{Kind: "assistant", Text: "done turn 1", TurnDone: true},
			{Kind: "user", Text: "run build"},
			{Kind: "tool", Name: "shell"},
			{Kind: "user", Text: "第一行内容\n第二行内容\n第三行内容\n第四行内容\n第五行内容"},
			{Kind: "user", Text: "ping"},
		}
		screen := strings.Join([]string{
			"• Working (10s • esc to interrupt)",
			"",
			"• Queued follow-up inputs",
			"  ↳ 第一行内容",
			"    第二行内容",
			"    第三行内容",
			"    …",
			"  ↳ ping",
			"  ↳ ping",
			"  ↳ continue",
			"  ↳ run build",
			"    alt + ↑ edit",
			"",
			"› Ask Codex to do anything",
		}, "\n")
		// Truncated 5-line msg and one "ping" are already in the current turn;
		// the second "ping", "continue" (from prior completed turn), and
		// "run build" (current turn's own starting prompt with tool after it) remain.
		want := []string{"ping", "continue", "run build"}
		if got := codexQueuePreview(screen, tr); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})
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
