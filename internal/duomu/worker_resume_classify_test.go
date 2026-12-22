package duomu

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWorkerScreenStopToRecoveryDecisions(t *testing.T) {
	base := time.Date(2026, 12, 7, 7, 47, 0, 0, time.UTC)

	t.Run("prefixless region, locked-account, and Error:401/403 hand off immediately", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
			want   string
		}{
			{"codex region en", "■ User location is not supported for the API use\n›", "User location is not supported for the API use"},
			{"codex region zh", "■ 当前网络出口落在了该引擎不支持的地区\n›", "当前网络出口落在了该引擎不支持的地区"},
			{"codex account switch", "■ 当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号\n›", "当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号"},
			{"gateway account switch", "∷ 当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号\n❯", "当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号"},
			{"generic Error 403", "■ Error: 403\n›", "Error: 403"},
			{"generic Error 401", "■ Error: 401\n›", "Error: 401"},
			{"antigravity account verification", "● Edited 4 files\n⚠ Verification Required\nError ID: test-error-121\n›", "Verification Required"},
			{"generic Error paren 403", "■ Error: (403)\n›", "Error: (403)"},
			{"generic Error 409", "■ Error: 409\n›", "Error: 409"},
			{"marked bare 403", "■ 403\n›", "403"},
			{"marked bare 401", "■ 401\n›", "401"},
			{"prefixed 409", "∷ API Error: 409 当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号。请使用有权访问原账号的 API key\n❯", "API Error: 409 当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号。请使用有权访问原账号的 API key"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := agentStopLine(tc.screen, "")
				if msg != tc.want {
					t.Fatalf("agentStopLine(%q) = %q, want %q", tc.screen, msg, tc.want)
				}
				if got := classifyStop(msg); got != stopHandOff {
					t.Fatalf("classifyStop(%q) = %d, want stopHandOff", msg, got)
				}
				sp, w := resumeTestSuper()
				sp.workerStoppedLocked(w, msg, "", base)
				if !w.ResumeAt.IsZero() || w.Resumed != 0 || w.recovery() != "error" {
					t.Fatalf("%s: must hand off without retry: resumeAt=%v resumed=%d recovery=%q", tc.name, w.ResumeAt, w.Resumed, w.recovery())
				}
				if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "stopped on an error from its agent") {
					t.Fatalf("%s: Router heard %q", tc.name, heard)
				}
			})
		}
		for _, direct := range []string{"■ Error: 403", "■ 403", "■ 401"} {
			if got := classifyStop(direct); got != stopHandOff {
				t.Fatalf("classifyStop(%q) = %d, want stopHandOff", direct, got)
			}
		}
		for _, incidental := range []string{
			"API Error: step at index 403 failed: operation canceled",
			"executor error; stopped after 403 ms",
		} {
			if got := classifyStop(incidental); got != stopBlip {
				t.Fatalf("classifyStop(%q) = %d, want stopBlip", incidental, got)
			}
		}
	})

	t.Run("locked-account 429 anchors to explicit UTC time, handles >200B lines, and falls back to relative duration", func(t *testing.T) {
		shortScreen := "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 11:02 UTC (in 3h15m)\n❯"
		longScreen := "∷ API Error: Request rejected (429) · " + strings.Repeat("该会话绑定的账号当前额度不足请等待额度恢复，", 8) + "可于 11:02 UTC (in 3h15m)\n❯"
		wantAt := time.Date(2026, 12, 7, 11, 3, 0, 0, time.UTC)

		// Same diagnostic read at 07:47 UTC and 07:50 UTC (3 minutes later) must both plan 11:03 UTC.
		for _, tc := range []struct {
			name    string
			screen  string
			readAt  time.Time
			clipped bool
		}{
			{"short at 07:47", shortScreen, base, false},
			{"short read 3m later at 07:50", shortScreen, base.Add(3 * time.Minute), false},
			{"long >200B at 07:47", longScreen, base, true},
			{"long >200B read 3m later at 07:50", longScreen, base.Add(3 * time.Minute), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := agentStopLine(tc.screen, "")
				if msg == "" {
					t.Fatal("agentStopLine missed locked-account 429")
				}
				sp, w := resumeTestSuper()
				sp.workerStoppedLocked(w, msg, "", tc.readAt)
				if !w.ResumeAt.Equal(wantAt) || w.Resumed != 1 {
					t.Fatalf("plan %v resumed %d, want %v (1)", w.ResumeAt, w.Resumed, wantAt)
				}
				heard := routerHeard(sp)
				if len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") || !strings.Contains(heard[0], "duomu stop w1") {
					t.Fatalf("Router heard %q", heard)
				}
				if tc.clipped && (strings.Contains(heard[0], "可于 11:02 UTC") || !strings.Contains(heard[0], "…")) {
					t.Fatalf("long diagnostic was not clipped in Router notice: %q", heard[0])
				}
			})
		}

		// Without an explicit clock, relative "(in 3h15m)" is used.
		relScreen := "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 (in 3h15m)\n❯"
		sp, w := resumeTestSuper()
		sp.workerStoppedLocked(w, agentStopLine(relScreen, ""), "", base)
		if !w.ResumeAt.Equal(base.Add(3*time.Hour+15*time.Minute+resumeAfterReset)) || w.Resumed != 1 || len(routerHeard(sp)) != 1 {
			t.Fatalf("relative-only 429: plan %v resumed %d heard %q", w.ResumeAt, w.Resumed, routerHeard(sp))
		}
	})

	t.Run("503 auth service unavailable still retries after 20s", func(t *testing.T) {
		for _, screen := range []string{
			"■ API Error: 503 authentication service is unavailable\n›",
			"■ API Error: 503; the upstream authentication service is unavailable\n›",
			"■ Error: 403; HTTP 503 Service Unavailable\n›",
		} {
			msg := agentStopLine(screen, "")
			if msg == "" {
				t.Fatalf("agentStopLine(%q) returned empty", screen)
			}
			sp, w := resumeTestSuper()
			sp.workerStoppedLocked(w, msg, "", base)
			if !w.ResumeAt.Equal(base.Add(routerRetryWait[0])) || w.Resumed != 1 || len(routerHeard(sp)) != 0 {
				t.Fatalf("%q: resumeAt=%v resumed=%d heard=%q, want 20s retry", screen, w.ResumeAt, w.Resumed, routerHeard(sp))
			}
		}
	})

	t.Run("summary exclusion and non-error lines stay ignored", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			screen  string
			summary string
		}{
			{"summary matches region en", "■ User location is not supported for the API use\n›", "看到报错 User location is not supported for the API use"},
			{"summary matches region zh", "■ 当前网络出口落在了该引擎不支持的地区\n›", "日志提示当前网络出口落在了该引擎不支持的地区"},
			{"summary matches account switch", "■ 当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号\n›", "根因是当前请求与会话绑定的账号或路由不一致；该会话不允许切换账号"},
			{"bash tool command not found", "  ⎿  bash: foo: command not found\n⏺ 已排查\n❯", "已排查"},
			{"codex indented tool cross output", "• Ran run_checks\n  └ check output follows\n    ✗ command not found\n• 已切换到备用命令并通过。\n›", "已切换到备用命令并通过。"},
			{"codex indented tool square output", "• Ran run_checks\n  └ check output follows\n    ■ command not found\n• 已切换到备用命令并通过。\n›", "已切换到备用命令并通过。"},
			{"unindented non-provider cross", "✗ command not found\n›", ""},
			{"soft warning with permanent phrase", "⚠ Warning: model not found; falling back to default\n❯", ""},
			{"agy command preview quotes account verification", "● Ran 3 commands (rg \"verify your account\")\n  排查完成\n›", "排查完成"},
			{"agy thought preview quotes account verification", "○ Thought for 3m (verification required)\n  排查完成\n›", "排查完成"},
			{"soft warning with rate limit and tree detail", "⚠ Warning: rate limit approaching\n  └ recovered after API Error: connection reset\n❯", ""},
			{"ordinary assistant prose", "⏺ 当前网络出口落在了该引擎不支持的地区\n❯", ""},
			{"codex tool output 409", "• Ran smoke\n  └ upstream fixture\n    ■ API Error: 409 当前请求与会话绑定账号不一致\n›", ""},
			{"codex tool output 403 ms", "• Ran smoke\n  └ upstream fixture\n    ■ step failed after 403 ms\n›", ""},
			{"orphaned indented 403 ms", "    ■ step failed after 403 ms\n›", ""},
			{"orphaned indented tree before claude marker", "  └ upstream fixture\n  ⎿  API Error: 409 当前请求与会话绑定账号不一致\n›", ""},
			{"claude tool block 409 and 429", "⏺ Bash(smoke)\n  ⎿  API Error: 409 当前请求与会话绑定账号不一致\n     API Error: 429 Too Many Requests\n❯", ""},
			{"claude tool block with blank line before indented 409", "⏺ Bash(smoke)\n  ⎿  check finished\n\n     ■ API Error: 409 当前请求与会话绑定账号不一致\n❯", ""},
			{"codex tool block with blank line before indented 409", "• Ran smoke\n  └ upstream fixture\n\n    ■ API Error: 409 当前请求与会话绑定账号不一致\n›", ""},
			{"long codex tool block over 12 lines", "• Ran smoke\n  └ header\n" + strings.Repeat("    ok line\n", 15) + "    ■ API Error: 409 当前请求与会话绑定账号不一致\n›", ""},
			{"indented prose quoting 409 and 429", "⏺ 排查结论：\n  ■ API Error: 409 当前请求与会话绑定账号不一致\n  API Error: 429 Too Many Requests\n❯", ""},
			{"older stop superseded by assistant reply", "■ API Error: 429 Too Many Requests\n• 已恢复并完成任务。\n›", ""},
		} {
			if got := agentStopLine(tc.screen, tc.summary); got != "" {
				t.Errorf("%s: agentStopLine = %q, want empty", tc.name, got)
			}
		}
	})

	t.Run("standalone diagnostics after tool blocks and warnings still match", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
			want   string
			stop   agentStop
		}{
			{"codex 409 after tool block", "• Ran smoke\n  └ ok\n■ API Error: 409 当前请求与会话绑定账号不一致\n›", "API Error: 409 当前请求与会话绑定账号不一致", stopHandOff},
			{"claude unindented 529 after tool block", "⏺ Read(notes.md)\n  ⎿  Read 24 lines\n⎿  API Error: 529 overloaded\n❯", "API Error: 529 overloaded", stopBlip},
			{"claude standalone 503 after blank-separated tool block", "⏺ Bash(smoke)\n  ⎿  check finished\n\n  ⎿  API Error: 503 authentication service is unavailable\n❯", "API Error: 503 authentication service is unavailable", stopBlip},
			{"claude indented overload after soft warning", "⚠ Warning: model fallback\n  ⎿  API Error: Overloaded\n❯", "API Error: Overloaded", stopBlip},
			{"non-warning alert 409", "⚠ API Error: 409 当前请求与会话绑定账号不一致\n›", "API Error: 409 当前请求与会话绑定账号不一致", stopHandOff},
			{"hard-wrapped claude 429 with reset on continuation", "⏺ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足\n  可于 11:02 UTC (in 3h15m)\n❯", "API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 可于 11:02 UTC (in 3h15m)", stopQuota},
			{"hard-wrapped top-level 429 with 4-space reset continuation", "∷ API Error: Request rejected (429) · usage limit reached\n    可于 11:02 UTC (in 3h15m)\n❯", "API Error: Request rejected (429) · usage limit reached 可于 11:02 UTC (in 3h15m)", stopQuota},
			{"hard-wrapped standalone claude 429 with reset continuation", "  ⎿  API Error: Request rejected (429) · 该会话绑定的账号当前额度不足\n     可于 11:02 UTC (in 3h15m)\n❯", "API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 可于 11:02 UTC (in 3h15m)", stopQuota},
			{"hard-wrapped standalone claude 429 after tool block", "⏺ Bash(smoke)\n  ⎿  check finished\n\n  ⎿  API Error: Request rejected (429) · 该会话绑定的账号当前额度不足\n     可于 11:02 UTC (in 3h15m)\n❯", "API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 可于 11:02 UTC (in 3h15m)", stopQuota},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := agentStopLine(tc.screen, "")
				if got != tc.want {
					t.Fatalf("agentStopLine = %q, want %q", got, tc.want)
				}
				if kind := classifyStop(got); kind != tc.stop {
					t.Fatalf("classifyStop(%q) = %d, want %d", got, kind, tc.stop)
				}
			})
		}
	})

	t.Run("long 429 stops before adjacent indented 409 and standalone 503 after tool retries 20s", func(t *testing.T) {
		long429 := "∷ API Error: Request rejected (429) · " + strings.Repeat("该会话绑定的账号当前额度不足请等待额度恢复，", 9) + "可于 11:02 UTC (in 3h15m)"
		for _, extra := range []string{
			"\n    ■ API Error: 409 当前请求与会话绑定账号不一致\n❯",
			"\n    HTTP 409 Conflict; resets 11:02 UTC\n❯",
		} {
			msg := agentStopLine(long429+extra, "")
			if strings.Contains(msg, "409") || !strings.Contains(msg, "可于 11:02 UTC (in 3h15m)") {
				t.Fatalf("long 429 swallowed adjacent indented 409 (%q): %q", extra, msg)
			}
			sp, w := resumeTestSuper()
			sp.workerStoppedLocked(w, msg, "", base)
			wantAt := time.Date(2026, 12, 7, 11, 3, 0, 0, time.UTC)
			if !w.ResumeAt.Equal(wantAt) || w.Resumed != 1 || w.RuntimeError {
				t.Fatalf("plan %v resumed %d err=%v, want %v (1)", w.ResumeAt, w.Resumed, w.RuntimeError, wantAt)
			}
			if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
				t.Fatalf("Router heard %q", heard)
			}
		}

		// Standalone 503 after a blank-separated tool block keeps its 20s retry.
		screen503 := "⏺ Bash(smoke)\n  ⎿  check finished\n\n  ⎿  API Error: 503 authentication service is unavailable\n❯"
		msg503 := agentStopLine(screen503, "")
		if msg503 != "API Error: 503 authentication service is unavailable" {
			t.Fatalf("503 after tool block = %q", msg503)
		}
		sp2, w2 := resumeTestSuper()
		sp2.workerStoppedLocked(w2, msg503, "", base)
		if !w2.ResumeAt.Equal(base.Add(routerRetryWait[0])) || w2.Resumed != 1 || len(routerHeard(sp2)) != 0 {
			t.Fatalf("503 after tool block: plan %v resumed %d heard %q", w2.ResumeAt, w2.Resumed, routerHeard(sp2))
		}
	})
}

func TestWorkerDetectsWrappedJSONError(t *testing.T) {
	const first = `{"error":{"message":"unsupported`
	const second = `_option","type":"invalid_request_error"}}`
	for _, marker := range []string{"■", "∷", "⚠"} {
		screen := marker + " " + first + "\n  " + second + "\n›"
		if got := agentStopLine(screen, ""); got != first+second || classifyStop(got) != stopHandOff {
			t.Errorf("wrapped %s diagnostic = %q, want permanent error %q", marker, got, first+second)
		}
		if got := agentStopLine("• Ran command\n  "+screen, ""); got != "" {
			t.Errorf("indented tool output produced diagnostic %q", got)
		}
	}
	const generic = `{"error":{"message":"provider failed"}}`
	if got := agentStopLine("■ {\"error\":\n  {\"message\":\"provider failed\"}}\n›", ""); got != generic || classifyStop(got) != stopBlip {
		t.Errorf("generic provider diagnostic = %q, want transient error %q", got, generic)
	}
}

func TestWorkerAgentErrorReadsUnwrappedLong429(t *testing.T) {
	const prefix = "∷ API Error: Request rejected (429) · "
	const suffix = "可于 11:02 UTC (in 3h15m)"
	body := strings.Repeat("该会话绑定的账号当前额度不足请等待额度恢复，", 8)
	logicalLine := prefix + body + suffix
	// Simulate narrow terminal soft-wrap splitting the diagnostic before the reset clause.
	wrappedScreen := prefix + body + "\n" + suffix + "\n❯"
	unwrappedScreen := logicalLine + "\n❯"

	var mu sync.Mutex
	var seenSources []string

	f := newFakeHerdr(t)
	pane := f.add("wA", "one", "w1", "claude", t.TempDir())
	sp := newRouterTestSuper(t, f)
	sp.s.herdr.local.conn.dial = func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.NewDecoder(server).Decode(&req); err != nil {
				return
			}
			src, _ := req.Params["source"].(string)
			mu.Lock()
			seenSources = append(seenSources, src)
			mu.Unlock()
			text := wrappedScreen
			if src == "recent_unwrapped" {
				text = unwrappedScreen
			}
			json.NewEncoder(server).Encode(map[string]any{
				"id":     req.ID,
				"result": map[string]any{"read": map[string]any{"text": text}},
			})
		}()
		return client, nil
	}
	w := &Worker{Name: "w1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
	sp.st.Workers[w.Name] = w

	msg := sp.workerAgentError(t.Context(), w, "")
	mu.Lock()
	sources := append([]string(nil), seenSources...)
	mu.Unlock()
	if len(sources) != 1 || sources[0] != "recent_unwrapped" {
		t.Fatalf("pane.read sources = %v, want [recent_unwrapped]", sources)
	}
	if !strings.Contains(msg, suffix) {
		t.Fatalf("workerAgentError lost reset clause: %q", msg)
	}

	readAt := time.Date(2026, 12, 8, 7, 47, 0, 0, time.UTC)
	wantAt := time.Date(2026, 12, 8, 11, 3, 0, 0, time.UTC)
	sp.workerStoppedLocked(w, msg, "", readAt)
	if !w.ResumeAt.Equal(wantAt) || w.Resumed != 1 {
		t.Fatalf("plan %v resumed %d, want %v (1)", w.ResumeAt, w.Resumed, wantAt)
	}
	if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
		t.Fatalf("Router heard %q", heard)
	}
}

func TestResetTimeSameDayAtAndAfterResetMinute(t *testing.T) {
	const withRel = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 11:02 UTC (in 3h15m)"
	const midnightWithRel = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 01:02 UTC (in 3h15m)"
	const preMidnightWithRel = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 23:58 UTC (in 3h15m)"
	const clockOnly = "API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 11:02 UTC 后重试"

	utc := func(d, h, m, s int) time.Time { return time.Date(2026, 12, d, h, m, s, 0, time.UTC) }
	for _, tc := range []struct {
		name   string
		line   string
		readAt time.Time
		wantAt time.Time
	}{
		{"before reset 07:47", withRel, utc(8, 7, 47, 0), utc(8, 11, 3, 0)},
		{"before reset 07:50", withRel, utc(8, 7, 50, 0), utc(8, 11, 3, 0)},
		{"at exact reset minute 11:02:00", withRel, utc(8, 11, 2, 0), utc(8, 11, 3, 0)},
		{"inside reset minute 11:02:30", withRel, utc(8, 11, 2, 30), utc(8, 11, 3, 30)},
		{"after reset minute 11:03:00", withRel, utc(8, 11, 3, 0), utc(8, 11, 4, 0)},
		{"delayed read 11:30:00", withRel, utc(8, 11, 30, 0), utc(8, 11, 31, 0)},
		{"midnight crossing before midnight", midnightWithRel, utc(7, 21, 47, 0), utc(8, 1, 3, 0)},
		{"midnight crossing delayed before midnight", midnightWithRel, utc(7, 21, 55, 0), utc(8, 1, 3, 0)},
		{"midnight crossing at reset minute", midnightWithRel, utc(8, 1, 2, 0), utc(8, 1, 3, 0)},
		{"midnight crossing after reset minute", midnightWithRel, utc(8, 1, 3, 0), utc(8, 1, 4, 0)},
		{"pre-midnight reset read just after midnight", preMidnightWithRel, utc(9, 0, 1, 0), utc(9, 0, 2, 0)},
		{"near-24h ambiguous clock read 3m after reset without anchor falls back to today", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)", utc(8, 0, 5, 0), utc(8, 0, 6, 0)},
		{"near-24h ambiguous clock read 8m after reset without anchor falls back to today", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)", utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		{"near-24h reset read 1m after actual reset", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)", utc(8, 0, 3, 0), utc(8, 0, 4, 0)},
		{"near-24h reset read at exact reset minute", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)", utc(8, 0, 2, 0), utc(8, 0, 3, 0)},
		{"near-24h ambiguous clock read 15m past reset without anchor falls back to today", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h45m)", utc(7, 0, 17, 0), utc(7, 0, 18, 0)},
		{"full-day reset near midnight read 1m after reset", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 23:59 UTC (in 23h57m)", utc(9, 0, 0, 0), utc(9, 0, 1, 0)},
		{"full-day ambiguous reset near midnight without anchor falls back to today", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 23:59 UTC (in 23h57m)", utc(9, 0, 2, 0), utc(9, 0, 3, 0)},
		{"clock-only at exact reset minute", clockOnly, utc(8, 11, 2, 0), utc(8, 11, 3, 0)},
		{"clock-only 1m after reset minute", clockOnly, utc(8, 11, 3, 0), utc(8, 11, 4, 0)},
		{"clock-only hours past rolls to tomorrow", clockOnly, utc(8, 14, 0, 0), utc(9, 11, 3, 0)},
		{"weekday at exact reset minute stays today", "You've hit your weekly limit · resets Mon 12:00am", utc(7, 0, 0, 0), utc(7, 0, 1, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, w := resumeTestSuper()
			sp.workerStoppedLocked(w, tc.line, "", tc.readAt)
			if !w.ResumeAt.Equal(tc.wantAt) || w.Resumed != 1 {
				t.Fatalf("plan %v resumed %d, want %v (1)", w.ResumeAt, w.Resumed, tc.wantAt)
			}
			if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
				t.Fatalf("Router heard %q", heard)
			}
		})
	}

	// Paired immediate vs delayed post-reset reads anchored to the trusted
	// turn-stop time (workerBackgroundWait.StopAt).
	const near24h = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)"
	occurredAt := utc(7, 0, 5, 0)
	for _, tc := range []struct {
		name     string
		line     string
		stopAt   time.Time
		readAt   time.Time
		wantAt   time.Time
	}{
		{"anchored immediate read", near24h, occurredAt, utc(7, 0, 5, 0), utc(8, 0, 3, 0)},
		{"anchored 1m after reset", near24h, occurredAt, utc(8, 0, 3, 0), utc(8, 0, 4, 0)},
		{"anchored 3m after reset", near24h, occurredAt, utc(8, 0, 5, 0), utc(8, 0, 6, 0)},
		{"anchored 8m after reset (past ambiguous clock)", near24h, occurredAt, utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		{"anchored full-day near midnight stays today", "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 23:59 UTC (in 23h57m)", utc(9, 0, 2, 0), utc(9, 0, 2, 0), utc(10, 0, 0, 0)},
		{"pure relative wait ignores old StopAt", "You've hit your usage limit. try again in 2 hours.", utc(8, 8, 0, 0), utc(8, 11, 0, 0), utc(8, 13, 1, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, w := resumeTestSuper()
			w.Background = &workerBackgroundWait{Since: tc.stopAt, StopAt: tc.stopAt}
			sp.workerStoppedLocked(w, tc.line, "", tc.readAt)
			if !w.ResumeAt.Equal(tc.wantAt) || w.Resumed != 1 {
				t.Fatalf("plan %v resumed %d, want %v (1)", w.ResumeAt, w.Resumed, tc.wantAt)
			}
			if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
				t.Fatalf("Router heard %q", heard)
			}
		})
	}
}

func TestWorkerSettledStaleBackgroundAndDelayedFirstTick(t *testing.T) {
	t.Run("stale 3h background wait does not shrink fresh relative 2h quota", func(t *testing.T) {
		_, sp, p := simAgent(t)
		now := time.Now()
		w := &Worker{
			Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1",
			CreatedAt:  now.Add(-4 * time.Hour),
			Background: &workerBackgroundWait{Hash: "bg-1", Since: now.Add(-3 * time.Hour), clearAt: now.Add(-backgroundFooterGrace)},
		}
		sp.st.Workers[w.Name] = w
		p.sim, p.status = false, "idle"
		p.detection = "finished background check"
		p.screen = "∷ You've hit your usage limit. try again in 2 hours.\n❯"

		before := time.Now()
		sp.workerSettled(t.Context(), w, false)
		wait := w.ResumeAt.Sub(before)
		if wait < 2*time.Hour || wait > 2*time.Hour+2*time.Minute || w.Resumed != 1 {
			t.Fatalf("stale Background.Since shrank relative wait: resumeAt=%v wait=%v resumed=%d", w.ResumeAt, wait, w.Resumed)
		}
	})

	t.Run("tick first-observed completion past near-24h reset falls back bounded; live transition anchors to tomorrow", func(t *testing.T) {
		for _, liveObserved := range []bool{false, true} {
			name := "delayed first observation"
			if liveObserved {
				name = "live working transition"
			}
			t.Run(name, func(t *testing.T) {
				_, sp, p := simAgent(t)
				sp.st.Settings.Paused = false
				nowUTC := time.Now().UTC().Truncate(time.Minute)
				clock := nowUTC.Add(-3 * time.Minute).Format("15:04")
				w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "wA:p1", CreatedAt: time.Now().Add(-25 * time.Hour)}
				sp.st.Workers[w.Name] = w
				p.sim = false
				p.detection = "working"
				p.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"
				if liveObserved {
					p.status = "working"
					sp.tick(t.Context())
				}
				p.status = "idle"
				sp.tick(t.Context())
				w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
				sp.tick(t.Context())

				wait := time.Until(w.ResumeAt)
				if liveObserved {
					if wait < 23*time.Hour || wait > 24*time.Hour+2*time.Minute {
						t.Fatalf("live transition planned %v (in %v), want tomorrow (~23h58m)", w.ResumeAt, wait)
					}
				} else if wait < 30*time.Second || wait > 2*time.Minute {
					t.Fatalf("delayed first observation planned %v (in %v), want bounded ~1m fallback", w.ResumeAt, wait)
				}
			})
		}
	})
}
