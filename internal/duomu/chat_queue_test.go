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

	t.Run("real captured Codex screens with shift-left and other key hints across wide and narrow widths", func(t *testing.T) {
		// Replayed from real Codex CLI captures (100/32/26/24/20/16 cols) with invented text.
		cases := []struct {
			name   string
			screen string
			want   []string
		}{
			{
				name: "captured wide screen with compact shift+left hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt) · 1 background terminal running · /ps to view · /stop to close",
					"",
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ check the staging logs next",
					"",
					"• Queued follow-up inputs",
					"  ↳ summarize the retry counts",
					"  ↳ verify dark theme spacing",
					"    shift+← edit last queued message",
					"",
					"› Ask Codex to do anything",
					"",
					"  gpt-5 · Context 0% used",
				}, "\n"),
				want: []string{
					"check the staging logs next",
					"summarize the retry counts",
					"verify dark theme spacing",
				},
			},
			{
				name: "captured wide screen with spaced shift + left hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt) · 1 background terminal running · /ps to view · /stop to close",
					"",
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ alpha steering item",
					"",
					"• Queued follow-up inputs",
					"  ↳ beta follow-up item",
					"  ↳ gamma follow-up item",
					"    shift + ← edit last queued message",
					"",
					"› Ask Codex to do anything",
					"",
					"  gpt-5 · Context 0% used",
				}, "\n"),
				want: []string{
					"alpha steering item",
					"beta follow-up item",
					"gamma follow-up item",
				},
			},
			{
				name: "captured 32-col terminal clips hint mid-word",
				screen: strings.Join([]string{
					"• Working (5s • esc to interrup…",
					"",
					"• Queued follow-up inputs",
					"  ↳ beta follow-up item",
					"  ↳ gamma follow-up item",
					"    shift + ← edit last queued m",
					"",
					"› Ask Codex to do anything",
					"",
					"  gpt-5 · Context 0% used",
				}, "\n"),
				want: []string{
					"beta follow-up item",
					"gamma follow-up item",
				},
			},
			{
				name: "captured 26-col terminal clips hint mid-word",
				screen: strings.Join([]string{
					"• Working (6s • esc to in…",
					"",
					"• Queued follow-up inputs",
					"  ↳ beta follow-up item",
					"  ↳ gamma follow-up item",
					"    shift + ← edit last qu",
					"",
					"› Ask Codex to do anythin",
				}, "\n"),
				want: []string{
					"beta follow-up item",
					"gamma follow-up item",
				},
			},
			{
				name: "captured 20-col terminal clips hint to edit l",
				screen: strings.Join([]string{
					"• Working (6s • esc…",
					"",
					"• Queued follow-up",
					"  inputs",
					"  ↳ beta follow-up",
					"    item",
					"  ↳ gamma follow-up",
					"    item",
					"    shift + ← edit l",
					"",
					"› Ask Codex to do a",
				}, "\n"),
				want: []string{
					"beta follow-up\nitem",
					"gamma follow-up\nitem",
				},
			},
			{
				name: "captured 16-col terminal clips hint while keeping wrapped shift+left inside human text",
				screen: strings.Join([]string{
					"• Working (4s •…",
					"",
					"• Queued follow-",
					"  up inputs",
					"  ↳ please check",
					"    shift+← edit",
					"    last queued",
					"    …",
					"    shift + ← ed",
					"",
					"› Ask Codex to",
				}, "\n"),
				want: []string{
					"please check\nshift+← edit\nlast queued\n…",
				},
			},
			{
				name: "narrow terminal wraps hint onto two lines",
				screen: strings.Join([]string{
					"• Working (5s • esc to inter…",
					"",
					"• Queued follow-up inputs",
					"  ↳ check metrics after run",
					"    shift+← edit last queued",
					"    message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"check metrics after run"},
			},
			{
				name: "other key bindings",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ symbol shift hint item",
					"    ⇧← edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"symbol shift hint item"},
			},
			{
				name: "custom ctrl+shift keymap hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ custom keymap item",
					"    ctrl + shift + e edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"custom keymap item"},
			},
			{
				name: "ellipsis clipped hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ ellipsis hint item",
					"    ⌥↑ edit last queued…",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"ellipsis hint item"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := codexQueuePreview(tc.screen); !slices.Equal(got, tc.want) {
					t.Fatalf("codexQueuePreview() = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("human messages containing hint words stay whole", func(t *testing.T) {
		cases := []struct {
			name   string
			screen string
			want   []string
		}{
			{
				name: "single-line message is literally the hint text",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ shift+← edit last queued message",
					"    shift+← edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"shift+← edit last queued message"},
			},
			{
				name: "last multiline message ends with literal hint line above Codex footer",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ Please inspect this footer text:",
					"    shift+← edit last queued message",
					"    shift+← edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"Please inspect this footer text:\nshift+← edit last queued message"},
			},
			{
				name: "earlier multiline message contains literal hint line",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Queued follow-up inputs",
					"  ↳ Check this line:",
					"    shift+← edit last queued message",
					"  ↳ And old hint:",
					"    alt + ↑ edit last queued message",
					"  ↳ Third queued item",
					"    shift+← edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{
					"Check this line:\nshift+← edit last queued message",
					"And old hint:\nalt + ↑ edit last queued message",
					"Third queued item",
				},
			},
			{
				name: "prose mentioning edit last queued message without key binding stays whole",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ Why does the UI show:",
					"    edit last queued message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"Why does the UI show:\nedit last queued message"},
			},
			{
				name: "wide terminal continuation with short prefix or extra words is not mistaken for clipped hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt) · 1 background terminal running · /ps to view · /stop to close",
					"",
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ Check this short note:",
					"    shift+← ed",
					"  ↳ And this sentence:",
					"    shift+← edit last queued message leaked into chat",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{
					"Check this short note:\nshift+← ed",
					"And this sentence:\nshift+← edit last queued message leaked into chat",
				},
			},
			{
				name: "wide terminal two-line human message is not mistaken for wrapped hint",
				screen: strings.Join([]string{
					"• Working (4s • esc to interrupt) · 1 background terminal running · /ps to view · /stop to close",
					"",
					"• Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"  ↳ First line",
					"    shift+← edit last queued",
					"    message",
					"",
					"› Ask Codex to do anything",
				}, "\n"),
				want: []string{"First line\nshift+← edit last queued\nmessage"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := codexQueuePreview(tc.screen); !slices.Equal(got, tc.want) {
					t.Fatalf("codexQueuePreview() = %q, want %q", got, tc.want)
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
