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
		if got := codexQueuePreview(screen); !slices.Equal(got, want) {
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
		if got := codexQueuePreview(screen); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("wrapped steering header across narrow terminal", func(t *testing.T) {
		screen := strings.Join([]string{
			"• Working (8s • esc to interrupt)",
			"",
			"• Messages to be submitted after next tool call (press esc to interrupt and",
			"  send immediately)",
			"  ↳ follow-up after narrow wrap",
			"",
			"› Ask Codex to do anything",
		}, "\n")
		want := []string{"follow-up after narrow wrap"}
		if got := codexQueuePreview(screen); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("filters internal Duomu events without leaking 4-space arrows or hiding literal mentions", func(t *testing.T) {
		screen := strings.Join([]string{
			"• Working (18s • esc to interrupt)",
			"",
			"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
			"  ↳ [collie] Session start. Read ROUTER.md first.",
			"    Then handle the events below.",
			"    …",
			"  ↳ [collie] 1 new event",
			"    #t789 · chat:main",
			"    ↳ private event body",
			"  ↳ #t42 · chat:main · ping",
			"  ↳ You are worker test-w, managed by Duomu",
			"  ↳ <task-notification>internal</task-notification>",
			"  ↳ [collie] 继续 (resume-1)：你上一轮被模型 API 的错误打断了",
			"  ↳ [collie] 是什么意思？",
			"  ↳ explain [collie] please",
			"  ↳ 真实的人类追问",
			"",
			"• Queued follow-up inputs",
			"  ? 1 question",
			"    ⇧← to answer",
			"",
			"› Ask Codex to do anything",
		}, "\n")
		want := []string{
			"[collie] 是什么意思？",
			"explain [collie] please",
			"真实的人类追问",
		}
		if got := codexQueuePreview(screen); !slices.Equal(got, want) {
			t.Fatalf("codexQueuePreview() = %q, want %q", got, want)
		}
	})

	t.Run("two identical follow-ups keep second visible after first is taken", func(t *testing.T) {
		tr := newTranscript("", "codex")
		tr.msgs = []*Message{
			{Kind: "user", Text: "run build"},
			{Kind: "tool", Name: "shell"},
		}
		var q codexQueueTracker
		if got := q.preview([]string{"ping", "ping"}, tr); !slices.Equal(got, []string{"ping", "ping"}) {
			t.Fatalf("initial two identical = %q", got)
		}
		// Codex takes the first "ping" and removes it from the screen queue.
		tr.msgs = append(tr.msgs, &Message{Kind: "user", Text: "ping"})
		if got := q.preview([]string{"ping"}, tr); !slices.Equal(got, []string{"ping"}) {
			t.Fatalf("remaining identical after screen update = %q, want [ping]", got)
		}

		// Stale screen variant: screen still shows both "ping"s on the tick the first lands in transcript.
		tr2 := newTranscript("", "codex")
		tr2.msgs = []*Message{{Kind: "user", Text: "run build"}, {Kind: "tool", Name: "shell"}}
		var q2 codexQueueTracker
		if got := q2.preview([]string{"ping", "ping"}, tr2); !slices.Equal(got, []string{"ping", "ping"}) {
			t.Fatalf("initial stale variant = %q", got)
		}
		tr2.msgs = append(tr2.msgs, &Message{Kind: "user", Text: "ping"})
		if got := q2.preview([]string{"ping", "ping"}, tr2); !slices.Equal(got, []string{"ping"}) {
			t.Fatalf("stale tick = %q, want [ping]", got)
		}
		// Next tick screen catches up to 1 "ping": must still show it.
		if got := q2.preview([]string{"ping"}, tr2); !slices.Equal(got, []string{"ping"}) {
			t.Fatalf("after catchup = %q, want [ping]", got)
		}

		// First load when first "ping" is already recorded and second is still queued.
		var qFirst codexQueueTracker
		if got := qFirst.preview([]string{"ping"}, tr); !slices.Equal(got, []string{"ping"}) {
			t.Fatalf("first load with recorded ping = %q, want [ping]", got)
		}
	})

	t.Run("two follow-ups sharing a long beginning never hide the waiting one", func(t *testing.T) {
		const (
			prefixPreview = "第一行内容\n第二行内容\n第三行内容\n…"
			msgA          = "第一行内容\n第二行内容\n第三行内容\n第四行方案A\n第五行方案A"
		)
		tr := newTranscript("", "codex")
		tr.msgs = []*Message{
			{Kind: "user", Text: "start"},
			{Kind: "tool", Name: "shell"},
		}
		var q codexQueueTracker
		if got := q.preview([]string{prefixPreview, prefixPreview}, tr); !slices.Equal(got, []string{prefixPreview, prefixPreview}) {
			t.Fatalf("initial pair = %q", got)
		}
		// First is taken into transcript, screen now shows only the second's cut-off preview.
		tr.msgs = append(tr.msgs, &Message{Kind: "user", Text: msgA})
		if got := q.preview([]string{prefixPreview}, tr); !slices.Equal(got, []string{prefixPreview}) {
			t.Fatalf("second sharing beginning hidden after first taken: %q", got)
		}

		// Even if first was recorded earlier in the same turn and second is queued later, never hide it.
		tr.msgs = append(tr.msgs, &Message{Kind: "assistant", Text: "working on A"}, &Message{Kind: "tool", Name: "shell"})
		if got := q.preview(nil, tr); len(got) != 0 {
			t.Fatalf("empty queue = %q", got)
		}
		if got := q.preview([]string{prefixPreview}, tr); !slices.Equal(got, []string{prefixPreview}) {
			t.Fatalf("later message sharing beginning hidden: %q", got)
		}

		// Fresh load after A is already in transcript while B is queued with the same truncated prefix.
		var qFirst codexQueueTracker
		if got := qFirst.preview([]string{prefixPreview}, tr); !slices.Equal(got, []string{prefixPreview}) {
			t.Fatalf("first load sharing beginning hidden: %q", got)
		}

		// Same-tick race: A was queued alone, then A is taken and B is queued in the same tick.
		tr3 := newTranscript("", "codex")
		tr3.msgs = []*Message{{Kind: "user", Text: "start"}, {Kind: "tool", Name: "shell"}}
		var q3 codexQueueTracker
		_ = q3.preview([]string{prefixPreview}, tr3)
		tr3.msgs = append(tr3.msgs, &Message{Kind: "user", Text: msgA})
		if got := q3.preview([]string{prefixPreview}, tr3); !slices.Equal(got, []string{prefixPreview}) {
			t.Fatalf("ambiguous cut-off preview suppressed on same-tick take: %q", got)
		}
	})

	t.Run("same text sent again later in the same open turn is shown", func(t *testing.T) {
		tr := newTranscript("", "codex")
		tr.msgs = []*Message{
			{Kind: "user", Text: "run build"},
			{Kind: "tool", Name: "shell"},
		}
		var q codexQueueTracker
		if got := q.preview([]string{"status?"}, tr); !slices.Equal(got, []string{"status?"}) {
			t.Fatalf("first queue = %q", got)
		}
		// Codex takes "status?" and emits more tool output in the same open turn (TurnDone == false).
		tr.msgs = append(tr.msgs, &Message{Kind: "user", Text: "status?"})
		if got := q.preview([]string{"status?"}, tr); len(got) != 0 {
			t.Fatalf("stale duplicate not suppressed on take tick: %q", got)
		}
		tr.msgs = append(tr.msgs, &Message{Kind: "assistant", Text: "still building"}, &Message{Kind: "tool", Name: "shell"})
		if got := q.preview(nil, tr); len(got) != 0 {
			t.Fatalf("cleared queue = %q", got)
		}
		// Human sends "status?" a second time in the same open turn: must be shown!
		if got := q.preview([]string{"status?"}, tr); !slices.Equal(got, []string{"status?"}) {
			t.Fatalf("same text sent again later in turn was hidden: %q", got)
		}
		// Fresh page load while the second "status?" is queued must also show it.
		var qReload codexQueueTracker
		if got := qReload.preview([]string{"status?"}, tr); !slices.Equal(got, []string{"status?"}) {
			t.Fatalf("reload with repeated text in same turn = %q", got)
		}
	})

	t.Run("deduction persists across consecutive stale screen reads until entry leaves screen or resets", func(t *testing.T) {
		tr := newTranscript("", "codex")
		tr.msgs = []*Message{
			{Kind: "user", Text: "run build"},
			{Kind: "tool", Name: "shell"},
		}
		var q codexQueueTracker
		if got := q.preview([]string{"A", "B"}, tr); !slices.Equal(got, []string{"A", "B"}) {
			t.Fatalf("initial = %q", got)
		}
		// A lands in transcript, screen is still stale [A, B] for two consecutive reads.
		tr.msgs = append(tr.msgs, &Message{Kind: "user", Text: "A"})
		if got := q.preview([]string{"A", "B"}, tr); !slices.Equal(got, []string{"B"}) {
			t.Fatalf("first stale read = %q, want [B]", got)
		}
		if got := q.preview([]string{"A", "B"}, tr); !slices.Equal(got, []string{"B"}) {
			t.Fatalf("second consecutive stale read = %q, want [B]", got)
		}
		// Once A actually leaves the screen, the deduction retires.
		if got := q.preview([]string{"B"}, tr); !slices.Equal(got, []string{"B"}) {
			t.Fatalf("after A leaves screen = %q, want [B]", got)
		}
		if len(q.pendingDeduct) != 0 {
			t.Fatalf("pendingDeduct not cleared after A left screen: %v", q.pendingDeduct)
		}
		// Sending A again later in the same open turn shows it again.
		if got := q.preview([]string{"B", "A"}, tr); !slices.Equal(got, []string{"B", "A"}) {
			t.Fatalf("re-queued A after retirement = %q, want [B A]", got)
		}

		// Reset clears pending deductions (session change / loss of visibility).
		tr.msgs = append(tr.msgs, &Message{Kind: "user", Text: "B"})
		if got := q.preview([]string{"B", "A"}, tr); !slices.Equal(got, []string{"A"}) {
			t.Fatalf("stale B before reset = %q, want [A]", got)
		}
		q.reset()
		if got := q.preview([]string{"B", "A"}, tr); !slices.Equal(got, []string{"B", "A"}) {
			t.Fatalf("first frame after reset = %q, want [B A]", got)
		}
	})

	t.Run("quoted headings in output or code are not parsed as a queue and real items mentioning heading text survive", func(t *testing.T) {
		// Delivery & display must both reject quoted non-heading prose and preserve
		// real queued items whose body mentions "messages to be submitted".
		falseConfirm := strings.Join([]string{
			"• Here are messages to be submitted by the example:",
			"  ↳ [collie] 1 new event #t789 · chat:main",
			"",
			"› ",
		}, "\n")
		if raw := codexQueuedRaw(falseConfirm); len(raw) != 0 {
			t.Fatalf("codexQueuedRaw(falseConfirm) = %q, want empty", raw)
		}
		if raw := codexChatQueuedRaw(falseConfirm); len(raw) != 0 {
			t.Fatalf("codexChatQueuedRaw(falseConfirm) = %q, want empty", raw)
		}
		if receiptOnScreenWithBaseline(falseConfirm, "codex", "t789", nil) {
			t.Fatalf("receiptOnScreenWithBaseline(falseConfirm) = true, want false")
		}

		falseUI := strings.Join([]string{
			"• Here are messages to be submitted by the example:",
			"  print(123)",
			"",
			"› ",
		}, "\n")
		if raw := codexQueuedRaw(falseUI); len(raw) != 0 {
			t.Fatalf("codexQueuedRaw(falseUI) = %q, want empty", raw)
		}
		if got := codexQueuePreview(falseUI); len(got) != 0 {
			t.Fatalf("codexQueuePreview(falseUI) = %q, want empty", got)
		}

		lostConfirm := strings.Join([]string{
			"• Queued follow-up inputs",
			"  ↳ [collie] 1 new event #t789 · chat:main check messages to be submitted tomorrow",
			"",
			"› ",
		}, "\n")
		if !receiptOnScreenWithBaseline(lostConfirm, "codex", "t789", nil) {
			t.Fatalf("receiptOnScreenWithBaseline(lostConfirm) = false, want true")
		}
		if got := codexQueuePreview(lostConfirm); len(got) != 0 {
			t.Fatalf("codexQueuePreview(lostConfirm) = %q, want empty (internal event)", got)
		}

		lostAnon := strings.Join([]string{
			"• Queued follow-up inputs",
			"  ↳ check messages to be submitted tomorrow",
			"",
			"› ",
		}, "\n")
		if !screenHasQueued("codex", lostAnon) {
			t.Fatalf("screenHasQueued(codex, lostAnon) = false, want true")
		}
		if got := codexQueuePreview(lostAnon); !slices.Equal(got, []string{"check messages to be submitted tomorrow"}) {
			t.Fatalf("codexQueuePreview(lostAnon) = %q", got)
		}

		cases := []struct {
			name   string
			screen string
		}{
			{
				name: "go code quoting messages to be submitted",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					"  func isCodexQueueHeader(line string) bool {",
					`    return strings.Contains(low, "messages to be submitted") ||`,
					`      strings.Contains(low, "queued follow-up")`,
					"  }",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "indented diff quoting heading and arrow",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					"  • Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"    ↳ [collie] 1 new event #t789 · chat:main",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "indented queued follow-up heading inside tool output",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					"  • Queued follow-up inputs",
					"    ↳ [collie] 1 new event #t789 · chat:main",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "flush-left prose quoting heading text",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					`• Checked "Messages to be submitted after next tool call" in prompt_queue.go`,
					"  next line of explanation",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "flush-left bullet prose with queued prefix",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					"• Queued 3 tasks for later",
					"  details line",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "queued follow-up heading without arrow marker",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  plain prose without queue arrow",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "quoted continuation line without heading above",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					`  return strings.Contains(low, "interrupt and send immediately")`,
					"  [collie] 1 new event #t789 · chat:main",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "quoted heading separated from composer by later output",
				screen: strings.Join([]string{
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ [collie] 1 new event #t789 · chat:main",
					"• Done explaining the heading format.",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
			{
				name: "quoted edit hint inside code",
				screen: strings.Join([]string{
					"• Working (10s • esc to interrupt)",
					"",
					`  if strings.Contains(low, "edit queued") {`,
					"    return true",
					"  }",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if raw := codexChatQueuedRaw(tc.screen); len(raw) != 0 {
					t.Fatalf("codexChatQueuedRaw() = %q, want empty", raw)
				}
				if got := codexQueuePreview(tc.screen); len(got) != 0 {
					t.Fatalf("codexQueuePreview() = %q, want empty", got)
				}
			})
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
