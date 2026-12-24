package duomu

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const agyScreenshotTruncatedQuotaDialog = `
  4. Continue with another available model (/model)
  5. Not now
❯ 6. Wait until quota resets tomorrow at 1:08 AM

↑/↓ Navigate · Enter Confirm · Esc Cancel
auto · Claude Opus 5.5 · high
`

const agyFullQuotaDialogOpus = `
Quota limit reached
You've reached your Claude Opus 5.5 quota limit. Resets tomorrow at 1:08 AM.

❯ 1. Upgrade to keep going
  2. Use AI credits
  3. Add AI credits
  4. Continue with another available model (/model)
  5. Not now
  6. Wait until quota resets tomorrow at 1:08 AM

↑/↓ Navigate · Enter Confirm · Esc Cancel
auto · Claude Opus 5.5 · high
`

func TestAgyQuotaExhaustedDialogClassification(t *testing.T) {
	positive := []struct {
		name      string
		screen    string
		wantReset string
	}{
		{
			name:      "screenshot truncated choices 4-6",
			screen:    agyScreenshotTruncatedQuotaDialog,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name:      "full opus quota dialog",
			screen:    agyFullQuotaDialogOpus,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name: "gemini model quota dialog with relative reset",
			screen: `
Quota limit reached
You've reached your Gemini 4 Neon quota limit. Resets in 3h 20m.

❯ 1. Upgrade to keep going
  2. Continue with another available model (/model)
  3. Not now
  4. Wait until quota resets in 3h 20m

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
			wantReset: "resets in 3h 20m",
		},
		{
			name: "gpt partner quota dialog with date reset and unnumbered cursor menu",
			screen: `
Quota limit reached
You've reached your GPT-5.4 quota limit.

❯ Continue with another available model (/model)
  Not now
  Wait until quota resets on Mon at 9:30 AM

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
			wantReset: "Mon at 9:30 AM",
		},
		{
			name: "no reset timestamp upgrade + switch model menu",
			screen: `
Quota limit reached
You've reached your Claude Sonnet 5.5 quota limit.

❯ 1. Upgrade to keep going
  2. Switch model (/model)
  3. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "out of AI credits recovery menu",
			screen: `
Out of AI credits
Your AI credits balance is too low to continue.

❯ 1. Add AI credits
  2. Continue with another available model (/model)
  3. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "narrow wrapped choices 4-6",
			screen: `
  4. Continue with another available
     model (/model)
  5. Not now
❯ 6. Wait until quota resets
     tomorrow at 1:08 AM

Esc to cancel
`,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name: "stale HTTP 500 in scrollback above quota dialog does not veto classification",
			screen: `
API Error: 500 Internal Server Error
connection reset by peer

Quota limit reached
You've reached your Claude Opus 5.5 quota limit.

  4. Continue with another available model (/model)
  5. Not now
❯ 6. Wait until quota resets tomorrow at 1:08 AM

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name: "localized chinese quota dialog with tomorrow reset",
			screen: `
模型配额已用尽

❯ 1. 继续使用其他可用模型 (/model)
  2. 暂不
  3. 等待配额明天 1:08 重置

Esc 取消
`,
			wantReset: "明天 1:08",
		},
		{
			name: "localized chinese AI credits exhausted dialog",
			screen: `
AI 积分不足
您的 AI 积分余额不足，无法继续。

❯ 1. 购买 AI 积分
  2. 切换其他模型 (/model)
  3. 暂不

Esc 取消
`,
		},
		{
			name: "narrow wrap between quota and resets in last option",
			screen: `
  4. Continue with another
     available model (/model)
  5. Not now
❯ 6. Wait until quota
     resets tomorrow at 1:08 AM

Esc to cancel
`,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name: "narrow wrap inside time phrase with indented footer excluded",
			screen: `
  4. Continue with another available
     model (/model)
  5. Not now
❯ 6. Wait until quota resets
     tomorrow at
     1:08 AM
  auto · Claude Opus 5.5 · high

Esc to cancel
`,
			wantReset: "tomorrow at 1:08 AM",
		},
		{
			name: "narrow wrap on last switch-model option without reset time",
			screen: `
Quota limit reached
You've reached your Claude Opus 5.5 quota limit.

❯ 1. Upgrade to keep going
  2. Not now
  3. Continue with another
     available model (/model)

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "localized chinese headless menu with mid-word CJK wrap in last option",
			screen: `
  4. 继续使用其他可用模型 (/model)
  5. 暂不
❯ 6. 等待配
     额明天 1:08 重置

Esc 取消
`,
			wantReset: "明天 1:08",
		},
		{
			name: "localized chinese headless menu with mid-word CJK wrap across multiple options and Chinese footer",
			screen: `
  4. 继续使用其他可
     用模型 (/model)
  5. 暂
     不
❯ 6. 等待配
     额明天 1:08
     重置
  auto · Opus 5.5 · 思考 高

Esc 取消
`,
			wantReset: "明天 1:08",
		},
		{
			name: "localized chinese wrapped header and AI credits choice",
			screen: `
AI 积
分不足

❯ 1. 购买 AI 积
     分
  2. 切换其他
     模型（/model）
  3. 暂不

Esc 取消
`,
		},
	}

	for _, tc := range positive {
		t.Run("match/"+tc.name, func(t *testing.T) {
			dlg, ok := visibleApproval(tc.screen)
			if !ok {
				t.Fatalf("fixture did not parse as visibleApproval: %+v", dlg)
			}
			raw, matched := agyQuotaExhaustedDialog(dlg)
			if !matched {
				t.Fatalf("agyQuotaExhaustedDialog = false for %+v", dlg)
			}
			if verdict := classifyRouterQuotaError(raw); verdict != quotaSingleAccount {
				t.Fatalf("classifyRouterQuotaError(%q) = %v, want quotaSingleAccount", raw, verdict)
			}
			if tc.wantReset != "" {
				now := time.Date(2026, 12, 22, 22, 2, 0, 0, time.Local)
				reset, hint := extractQuotaResetHint(raw, now)
				if reset.IsZero() || !strings.Contains(strings.ToLower(hint), strings.ToLower(tc.wantReset)) {
					t.Fatalf("extractQuotaResetHint(%q) = (%v, %q), want reset matching %q", raw, reset, hint, tc.wantReset)
				}
			}
		})
	}

	negative := []struct {
		name   string
		screen string
	}{
		{
			name: "normal tool approval mentioning quota strings in command",
			screen: `
Allow calling this tool?
Run: rg "Wait until quota resets tomorrow at 1:08 AM" && echo "Quota limit reached"

❯ 1. Yes, allow once
  2. Yes, allow for this task
  3. No

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "interactive /model picker",
			screen: `
Select model (/model)

❯ 1. Gemini 4 Neon (High)
  2. Claude Opus 5.5 (High)
  3. Claude Sonnet 5.5 (Medium)

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "CLI update prompt with Not now",
			screen: `
Update available: v2.1.0

❯ 1. Update now
  2. Skip until next version
  3. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "folder trust prompt",
			screen: `
Accessing workspace:
/tmp/project

Do you trust the contents of this project?

❯ 1. Yes, I trust this folder
  2. No

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "onboarding plan selection without quota exhaustion",
			screen: `
Select available subscription

❯ 1. Upgrade to a Google AI plan for higher usage limits
  2. Limited usage at no cost with Google Workspace
  3. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "region restricted prompt with switch model option",
			screen: `
User location is not supported for the API use.

❯ 1. Continue with another available model (/model)
  2. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "model not found prompt with switch model option",
			screen: `
Model not found: claude-opus-9

❯ 1. Continue with another available model (/model)
  2. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "stale quota header above current CLI update prompt",
			screen: `
Quota limit reached

Update available: v2.1.0

❯ 1. Update now
  2. Skip until next version
  3. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "stale quota header above current permission prompt",
			screen: `
Quota limit reached

Allow running shell command?

❯ 1. Yes, allow once
  2. Not now

↑/↓ Navigate · Enter Confirm · Esc Cancel
`,
		},
		{
			name: "chinese permission prompt mentioning quota text",
			screen: `
允许执行该命令？
模型配额已用尽

❯ 1. 允许本次
  2. 允许此任务
  3. 拒绝

Esc 取消
`,
		},
		{
			name: "chinese folder trust prompt",
			screen: `
访问工作目录：
/tmp/project

❯ 1. 信任此目录
  2. 暂不

Esc 取消
`,
		},
		{
			name: "stale chinese quota header above chinese update prompt",
			screen: `
模型配额已用尽

发现新版本 v2.2.0

❯ 1. 立即更新
  2. 跳过此版本
  3. 暂不

Esc 取消
`,
		},
		{
			name: "wrapped chinese folder trust prompt under quota text",
			screen: `
模型配额已用尽

❯ 1. 信任
     此目录
  2. 暂不

Esc 取消
`,
		},
		{
			name: "wrapped chinese update prompt under stale quota text",
			screen: `
模型配额已用尽

发现新版本 v2.2.0

❯ 1. 立即
     更新
  2. 跳过此
     版本
  3. 暂不
  auto · Opus 5.5 · 思考 高

Esc 取消
`,
		},
	}

	for _, tc := range negative {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			dlg, ok := visibleApproval(tc.screen)
			if !ok {
				t.Fatalf("negative fixture did not parse as visibleApproval: %+v", dlg)
			}
			if raw, matched := agyQuotaExhaustedDialog(dlg); matched {
				t.Fatalf("unexpected match on non-quota dialog: raw=%q dlg=%+v", raw, dlg)
			}
		})
	}
}

func TestExtractQuotaResetHintTomorrowAndVariants(t *testing.T) {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip(err)
	}
	loc := time.Local

	t.Run("evening before midnight", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 22, 2, 0, 0, loc)
		cases := []struct {
			raw  string
			want time.Time
		}{
			{
				raw:  "Wait until quota resets tomorrow at 1:08 AM",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "You've reached your Claude Opus 5.5 quota limit. Resets tomorrow at 1:08 AM.",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets today at 11:30 PM",
				want: time.Date(2026, 12, 22, 23, 30, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets at 1:08 AM",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets tomorrow at 01:08",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets tomorrow at 12:00 AM",
				want: time.Date(2026, 12, 23, 0, 0, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets tomorrow at 12:30 PM",
				want: time.Date(2026, 12, 23, 12, 30, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets tomorrow at 1:08 AM (Asia/Shanghai)",
				want: time.Date(now.In(sh).Year(), now.In(sh).Month(), now.In(sh).Day(), 1, 8, 0, 0, sh).AddDate(0, 0, 1),
			},
			{
				raw:  "Wait until quota resets tomorrow at 1:08 AM UTC",
				want: time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 1, 8, 0, 0, time.UTC).AddDate(0, 0, 1),
			},
			{
				raw:  "Wait until quota resets on Mon at 1:08 AM",
				want: time.Date(2026, 12, 28, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Wait until quota resets Mon, Dec 28 at 1:08 AM",
				want: time.Date(2026, 12, 28, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Quota resets automatically.\nWait until quota resets tomorrow at 1:08 AM",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "Quota limit reached. Resets\nWait until quota resets tomorrow at 1:08 AM",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "等待配额明天 1:08 重置",
				want: time.Date(2026, 12, 23, 1, 8, 0, 0, loc),
			},
			{
				raw:  "等待配额今天 23:30 重置",
				want: time.Date(2026, 12, 22, 23, 30, 0, 0, loc),
			},
		}
		for _, c := range cases {
			got, hint := extractQuotaResetHint(c.raw, now)
			if !got.Equal(c.want) || hint == "" {
				t.Errorf("%q: got (%v, %q), want (%v, non-empty)", c.raw, got, hint, c.want)
			}
		}

		// Past "today" time must not silently bump to tomorrow.
		if got, _ := extractQuotaResetHint("Wait until quota resets today at 9:00 PM", now); !got.IsZero() {
			t.Errorf("past today clock bumped unexpectedly: %v", got)
		}
		if got, _ := extractQuotaResetHint("等待配额今天 21:00 重置", now); !got.IsZero() {
			t.Errorf("past chinese today clock bumped unexpectedly: %v", got)
		}
		// Invalid 12-hour clock must not parse.
		if got, _ := extractQuotaResetHint("Wait until quota resets tomorrow at 13:08 AM", now); !got.IsZero() {
			t.Errorf("invalid 13:08 AM parsed as %v", got)
		}
		// Invalid explicit IANA timezone must be rejected rather than falling back to local time.
		if got, _ := extractQuotaResetHint("Wait until quota resets tomorrow at 1:08 AM (Mars/Olympus)", now); !got.IsZero() {
			t.Errorf("invalid explicit timezone parsed as %v", got)
		}
	})

	t.Run("lowercase explicit utc and gmt honor UTC not local timezone", func(t *testing.T) {
		now := time.Date(2026, 12, 31, 20, 2, 0, 0, sh) // 2026-12-31 12:02 UTC
		for _, raw := range []string{
			"Wait until quota resets tomorrow at 1:08 AM utc",
			"Wait until quota resets tomorrow at 1:08 AM (utc)",
			"Wait until quota resets tomorrow at 1:08 AM gmt",
		} {
			got, hint := extractQuotaResetHint(raw, now)
			want := time.Date(2027, 1, 1, 1, 8, 0, 0, time.UTC)
			if !got.Equal(want) || hint == "" {
				t.Errorf("%q: got (%v, %q), want (%v, non-empty)", raw, got, hint, want)
			}
		}
		if got, ok := resetTime("Wait until quota resets tomorrow at 1:08 AM utc", now); !ok || !got.Equal(time.Date(2027, 1, 1, 1, 8, 0, 0, time.UTC)) {
			t.Errorf("resetTime lowercase utc = (%v, %v), want 2027-01-01 01:08 UTC", got, ok)
		}
		if got, ok := resetTime("Wait until quota resets tomorrow at 1:08 AM (Mars/Olympus)", now); ok {
			t.Errorf("resetTime invalid zone unexpectedly succeeded: %v", got)
		}
	})

	t.Run("bare resets at end of line does not swallow next line on NYE", func(t *testing.T) {
		now := time.Date(2026, 12, 31, 22, 2, 0, 0, loc)
		got, hint := extractQuotaResetHint("Quota limit reached. Resets\nWait until quota resets tomorrow at 1:08 AM", now)
		want := time.Date(2027, 1, 1, 1, 8, 0, 0, loc)
		if !got.Equal(want) || hint == "" {
			t.Fatalf("bare resets line swallowed next line: got (%v, %q), want (%v, non-empty)", got, hint, want)
		}
	})

	t.Run("after midnight tomorrow still means next calendar day", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 0, 30, 0, 0, loc)
		got, _ := extractQuotaResetHint("Wait until quota resets tomorrow at 1:08 AM", now)
		want := time.Date(2026, 12, 23, 1, 8, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("after midnight tomorrow: got %v want %v", got, want)
		}
	})

	t.Run("new years eve rollover", func(t *testing.T) {
		now := time.Date(2026, 12, 31, 22, 2, 0, 0, loc)
		got, _ := extractQuotaResetHint("Wait until quota resets tomorrow at 1:08 AM", now)
		want := time.Date(2027, 1, 1, 1, 8, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("new year rollover: got %v want %v", got, want)
		}
	})
}

func TestRouterAgyQuotaDialogTriggersFailoverAndRestoresAfterProbe(t *testing.T) {
	clearAgyProbeEnv(t)

	loc := time.Local
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 22, 22, 2, 0, 0, loc)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	st := &sp.st.Settings
	st.RouterKind = "antigravity"
	st.RouterModel = "claude-opus-5-5-high"
	st.AutoApproveCommand = true
	st.RouterFailover = defaultRouterFailoverPolicy()
	st.RouterFailover.Enabled = true
	st.RouterFailover.Chain = []RouterFallbackTarget{{
		ID:          "backup-codex",
		Enabled:     true,
		Kind:        "codex",
		AccountMode: RouterAccountSingle,
	}}

	oldPane := f.add("old-ws", routerLabel, routerName, "agy", sp.routerCwd(""))
	f.mu.Lock()
	f.panes[oldPane].session = "agy-sess-1"
	f.panes[oldPane].status = "blocked"
	f.panes[oldPane].screen = agyScreenshotTruncatedQuotaDialog
	f.mu.Unlock()

	// Active unsettled turn + queued backlog (like the 23 queued events in production).
	sp.routerTurn = &routerTurn{Pane: oldPane, StartedAt: now.Add(-time.Minute), LastAt: now.Add(-10 * time.Second), Triggers: []string{"t1"}}
	queued := queueRouterChat(t, sp, "queued human request while agy dialog blocked")

	sp.tick(t.Context())

	rt := sp.routerFallback
	if rt.Phase != fallbackSwitching || rt.Intent == nil || rt.Intent.TargetSlotID != "backup-codex" {
		t.Fatalf("expected failover to backup-codex, got fallback=%+v", rt)
	}
	if rt.Intent.OldPane != oldPane || rt.Intent.OldSession != "agy-sess-1" {
		t.Fatalf("switch intent lost old pane/session: %+v", rt.Intent)
	}
	primary := primaryRouterTarget(*st)
	cd := rt.Cooldowns[primary.key()]
	wantCooldownEnd := time.Date(2026, 12, 23, 1, 10, 0, 0, loc) // 01:08 + 2m skew buffer
	if !cd.CooldownEnd.Equal(wantCooldownEnd) || cd.CooldownSource != "error_reset_at" {
		t.Fatalf("primary cooldown = %+v, want CooldownEnd=%v source=error_reset_at", cd, wantCooldownEnd)
	}
	if sp.routerTurn == nil || !sp.routerTurn.Failed || sp.routerTurn.FailClass != "quota" {
		t.Fatalf("active turn should be marked failed/quota for handoff: %+v", sp.routerTurn)
	}
	if queued.Status != "queued" {
		t.Fatalf("queued trigger should stay queued for backup delivery: %+v", queued)
	}
	// Modal should be dismissed with Esc (best-effort) so it doesn't stay blocked.
	f.mu.Lock()
	keys := append([]string(nil), f.panes[oldPane].sentKeys...)
	f.mu.Unlock()
	if len(keys) == 0 || keys[len(keys)-1] != "esc" {
		t.Fatalf("expected Esc sent to dismiss quota dialog, got keys=%v", keys)
	}

	// Dialog push must be suppressed while failover owns the Router pane.
	wp, err := newWebPush(sp.db)
	must(t, err)
	sp.push = wp
	if notes := sp.dialogNotes(t.Context(), []string{oldPane}); len(notes) != 0 {
		t.Fatalf("expected dialog push suppressed during failover, got %+v", notes)
	}

	// Execute cold-switch pass: old blocked pane is closed and backup-codex launches.
	if err := sp.reconcileColdSwitchPass(t.Context(), sp.routerFallback.HubInstanceID, *sp.routerFallback.Intent); err != nil {
		t.Fatalf("reconcileColdSwitchPass: %v", err)
	}
	if f.panes[oldPane] != nil {
		t.Fatalf("old blocked agy pane should be closed after cold switch")
	}
	if !sp.routerFallback.Active || sp.routerFallback.CurrentSlotID != "backup-codex" {
		t.Fatalf("backup channel not active after cold switch: %+v", sp.routerFallback)
	}
	newPane := sp.routerFallback.Intent.NewPane
	if p := f.panes[newPane]; p == nil || p.kind != "codex" {
		t.Fatalf("expected new codex backup pane, got %+v", p)
	}
	// Finish awaiting receipt so primary probe/restore can run once cooldown expires.
	sp.mu.Lock()
	sp.routerFallback.Intent = nil
	sp.routerFallback.PendingTail = nil
	sp.routerTurn = nil
	f.panes[newPane].session = "codex-sess-1"
	sp.mu.Unlock()

	// Advance past cooldown (01:10) and probe primary via `agy usage --json` (partner pool healthy).
	nextNow := time.Date(2026, 12, 23, 1, 11, 0, 0, loc)
	nowMu.Lock()
	now = nextNow
	nowMu.Unlock()
	sp.mu.Lock()
	sp.advanceRouterCooldownLocked(nextNow)
	sp.mu.Unlock()
	if sp.routerFallback.Phase != fallbackReady {
		t.Fatalf("expected primary ready after cooldown expiry, got phase=%q", sp.routerFallback.Phase)
	}

	usageJSON := fmt.Sprintf(`{
		"status": "SUCCESS",
		"command": {
			"name": "usage",
			"data": {
				"groups": [
					{
						"name": "Gemini Models",
						"buckets": [
							{"id":"gemini-5h","window":"5h","remaining_fraction":0.8,"reset_time":%q},
							{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.7,"reset_time":%q}
						]
					},
					{
						"name": "Claude and GPT models",
						"buckets": [
							{"id":"3p-5h","window":"5h","remaining_fraction":0.95,"reset_time":%q},
							{"id":"3p-weekly","window":"weekly","remaining_fraction":0.9,"reset_time":%q}
						]
					}
				]
			}
		}
	}`, nextNow.Add(4*time.Hour).Format(time.RFC3339), nextNow.Add(96*time.Hour).Format(time.RFC3339),
		nextNow.Add(5*time.Hour).Format(time.RFC3339), nextNow.Add(120*time.Hour).Format(time.RFC3339))
	sp.s.home = installFakeAgyScript(t, fmt.Sprintf("cat <<'JSON'\n%s\nJSON", usageJSON))

	res, err := sp.runRouterPrimaryProbe(t.Context(), routerProbeOnly)
	if err != nil {
		t.Fatalf("runRouterPrimaryProbe: %v", err)
	}
	if res.Status != probeHealthy {
		t.Fatalf("primary partner probe after reset = %+v, want healthy", res)
	}
}

func TestRouterAgyQuotaDialogDisabledFailoverAndNonQuotaUntouched(t *testing.T) {
	t.Run("failover disabled leaves quota dialog for human", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.RouterKind = "antigravity"
		sp.st.Settings.RouterFailover.Enabled = false

		pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
		f.mu.Unlock()

		sp.tick(t.Context())
		if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
			t.Fatalf("failover disabled must not switch: %+v", sp.routerFallback)
		}
		f.mu.Lock()
		keys := append([]string(nil), f.panes[pane].sentKeys...)
		f.mu.Unlock()
		if len(keys) != 0 {
			t.Fatalf("failover disabled must not press keys: %v", keys)
		}
	})

	t.Run("normal approval dialog never triggers failover", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.RouterKind = "antigravity"
		sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle}}

		pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = `
Allow calling this tool?
Command: echo "Wait until quota resets tomorrow at 1:08 AM"

❯ 1. Yes, allow once
  2. Yes, allow for this task
  3. No

↑/↓ Navigate · Enter Confirm · Esc Cancel
`
		f.mu.Unlock()

		sp.tick(t.Context())
		if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
			t.Fatalf("normal permission dialog triggered failover: %+v", sp.routerFallback)
		}
	})

	t.Run("all channels exhausted dismisses dialog and suppresses confirmation push", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.RouterKind = "antigravity"
		sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
		sp.st.Settings.RouterFailover.Enabled = true

		pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = agyFullQuotaDialogOpus
		f.mu.Unlock()

		sp.tick(t.Context())
		if sp.routerFallback.Phase != fallbackExhausted || sp.routerFallback.RecoveryEntryID == "" {
			t.Fatalf("expected fallbackExhausted with recovery entry, got %+v", sp.routerFallback)
		}
		f.mu.Lock()
		keys := append([]string(nil), f.panes[pane].sentKeys...)
		f.mu.Unlock()
		if len(keys) == 0 || keys[len(keys)-1] != "esc" {
			t.Fatalf("expected Esc to dismiss blocked dialog on exhaustion, got %v", keys)
		}
		wp, err := newWebPush(sp.db)
		must(t, err)
		sp.push = wp
		if notes := sp.dialogNotes(t.Context(), []string{pane}); len(notes) != 0 {
			t.Fatalf("expected confirmation push suppressed on exhausted failover, got %+v", notes)
		}
	})

	t.Run("non-agy pane is ignored by agy quota dialog handler", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.RouterKind = "claude"
		sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle}}

		pane := f.add("ws", routerLabel, routerName, "claude", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
		f.mu.Unlock()

		sp.tick(t.Context())
		if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
			t.Fatalf("non-agy router pane should not trigger agy dialog failover: %+v", sp.routerFallback)
		}
	})

	t.Run("persistence failure does not send Esc or claim handled", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.st.Settings.RouterKind = "antigravity"
		sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
		sp.st.Settings.RouterFailover.Enabled = true
		sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle}}

		pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
		f.mu.Unlock()

		// Close SQLite to force failover persistence failure.
		_ = sp.db.Close()

		handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"})
		if handled {
			t.Fatalf("expected checkRouterQuotaDialog=false when persistence fails")
		}
		if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
			t.Fatalf("failed persistence leaked fallback state: %+v", sp.routerFallback)
		}
		f.mu.Lock()
		keys := append([]string(nil), f.panes[pane].sentKeys...)
		f.mu.Unlock()
		if len(keys) != 0 {
			t.Fatalf("persistence failure must not send Esc to terminal, got keys=%v", keys)
		}
	})

	t.Run("dismiss verifies dialog signature before sending Esc", func(t *testing.T) {
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
		origDlg, ok := visibleApproval(agyScreenshotTruncatedQuotaDialog)
		if !ok {
			t.Fatal("fixture did not parse")
		}
		sig := askSig(origDlg)

		// Scenario A: Dialog already changed to a normal approval before Esc is sent.
		f.mu.Lock()
		f.panes[pane].status = "blocked"
		f.panes[pane].screen = `
Allow calling this tool?

❯ 1. Yes, allow once
  2. No

↑/↓ Navigate · Enter Confirm · Esc Cancel
`
		f.mu.Unlock()
		sp.dismissRouterQuotaDialog(t.Context(), pane, sig)
		f.mu.Lock()
		keys := append([]string(nil), f.panes[pane].sentKeys...)
		f.mu.Unlock()
		if len(keys) != 0 {
			t.Fatalf("changed dialog must not receive delayed Esc, got keys=%v", keys)
		}

		// Scenario B: Human already submitted the same sig (recorded in s.dialogs).
		f.mu.Lock()
		f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
		f.mu.Unlock()
		sp.s.dialogs.mu.Lock()
		sp.s.dialogs.panes = map[string]dialogSubmission{pane: {redraw: map[string]time.Time{sig: time.Now().Add(dialogRedraw)}}}
		sp.s.dialogs.mu.Unlock()
		sp.dismissRouterQuotaDialog(t.Context(), pane, sig)
		f.mu.Lock()
		keys = append([]string(nil), f.panes[pane].sentKeys...)
		f.mu.Unlock()
		if len(keys) != 0 {
			t.Fatalf("already-submitted dialog must not receive duplicate Esc, got keys=%v", keys)
		}
	})

	t.Run("manual dialog submission in flight or waiting for redraw blocks failover persistence", func(t *testing.T) {
		newQuotaPane := func(t *testing.T) (*fakeHerdr, *Super, string, string) {
			t.Helper()
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true
			sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
				{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle},
			}
			pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
			f.mu.Unlock()
			dlg, ok := visibleApproval(agyScreenshotTruncatedQuotaDialog)
			if !ok {
				t.Fatal("fixture did not parse")
			}
			return f, sp, pane, askSig(dlg)
		}

		t.Run("manual submission in flight", func(t *testing.T) {
			f, sp, pane, _ := newQuotaPane(t)
			sp.s.dialogs.mu.Lock()
			sp.s.dialogs.panes = map[string]dialogSubmission{pane: {busy: true}}
			sp.s.dialogs.mu.Unlock()

			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"})
			if handled {
				t.Fatalf("expected checkRouterQuotaDialog=false while manual submission is in flight")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("manual submission in flight must not persist failover intent: %+v", sp.routerFallback)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[pane].sentKeys...)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("manual submission in flight must not send keys, got %v", keys)
			}
			sp.s.dialogs.mu.Lock()
			stillBusy := sp.s.dialogs.panes[pane].busy
			sp.s.dialogs.mu.Unlock()
			if !stillBusy {
				t.Fatalf("expected in-flight busy flag to remain intact")
			}
		})

		t.Run("manual submission waiting for redraw", func(t *testing.T) {
			f, sp, pane, sig := newQuotaPane(t)
			redrawUntil := time.Now().Add(dialogRedraw)
			sp.s.dialogs.mu.Lock()
			sp.s.dialogs.panes = map[string]dialogSubmission{pane: {redraw: map[string]time.Time{sig: redrawUntil}}}
			sp.s.dialogs.mu.Unlock()

			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"})
			if handled {
				t.Fatalf("expected checkRouterQuotaDialog=false while waiting for manual submission redraw")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("redraw window must not persist failover intent: %+v", sp.routerFallback)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[pane].sentKeys...)
			f.mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("redraw window must not send keys, got %v", keys)
			}
			sp.s.dialogs.mu.Lock()
			got := sp.s.dialogs.panes[pane]
			sp.s.dialogs.mu.Unlock()
			if got.busy || !got.redraw[sig].Equal(redrawUntil) {
				t.Fatalf("expected redraw guard preserved, got %+v", got)
			}
		})

		t.Run("expired manual submission redraw allows failover", func(t *testing.T) {
			f, sp, pane, sig := newQuotaPane(t)
			sp.s.dialogs.mu.Lock()
			sp.s.dialogs.panes = map[string]dialogSubmission{
				pane: {redraw: map[string]time.Time{sig: time.Now().Add(-time.Second)}},
			}
			sp.s.dialogs.mu.Unlock()

			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"})
			if !handled {
				t.Fatalf("expected failover to proceed once redraw window expired")
			}
			if sp.routerFallback.Phase != fallbackSwitching || sp.routerFallback.Intent == nil || sp.routerFallback.Intent.State != coldSwitchPlanned {
				t.Fatalf("expected planned failover intent after redraw expiry, got %+v", sp.routerFallback)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[pane].sentKeys...)
			f.mu.Unlock()
			if len(keys) == 0 || keys[len(keys)-1] != "esc" {
				t.Fatalf("expected Esc after failover persistence, got %v", keys)
			}
		})

		t.Run("deterministic human submitDialog racing with checkRouterQuotaDialog", func(t *testing.T) {
			f, sp, pane, sig := newQuotaPane(t)
			entered := make(chan struct{})
			proceed := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := sp.s.submitDialog(t.Context(), pane, dialogSelection{
					Sig:      sig,
					Choice:   "Continue with another available model (/model)",
					NoUnfold: true,
					beforeSend: func() error {
						close(entered)
						<-proceed
						return nil
					},
				}, false)
				done <- err
			}()

			<-entered
			if handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"}); handled {
				t.Fatalf("checkRouterQuotaDialog must back off while submitDialog is in flight")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("in-flight submitDialog must block failover persistence: %+v", sp.routerFallback)
			}
			close(proceed)
			if err := <-done; err != nil {
				t.Fatalf("submitDialog failed: %v", err)
			}

			// Immediately after submitDialog finishes, screen still displays the old menu
			// pending terminal redraw: checkRouterQuotaDialog must still back off.
			if handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: pane, Kind: "agy", Status: "blocked"}); handled {
				t.Fatalf("checkRouterQuotaDialog must back off during submitDialog redraw window")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("redraw window after submitDialog must block failover persistence: %+v", sp.routerFallback)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[pane].sentKeys...)
			f.mu.Unlock()
			for _, k := range keys {
				if k == "esc" {
					t.Fatalf("manual submission path must never receive auto Esc, got keys=%v", keys)
				}
			}
		})

		newRemoteQuotaPane := func(t *testing.T, wrapNode func(http.Handler) http.Handler) (*fakeHerdr, *Super, *Server, string, string, string) {
			t.Helper()
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true
			sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{
				{ID: "backup", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle},
			}
			localPane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[localPane].status = "blocked"
			f.panes[localPane].screen = agyScreenshotTruncatedQuotaDialog
			f.mu.Unlock()

			node := &Server{herdr: sp.s.herdr, node: true}
			routes := node.NodeRoutes()
			if wrapNode != nil {
				routes = wrapNode(routes)
			}
			hub, machine := remoteNode(t, f, routes, true)
			sp.s.herdr = hub
			sp.st.Settings.RouterMachine = machine.ID
			remotePane := join(localPane, machine.ID)
			dlg, ok := visibleApproval(agyScreenshotTruncatedQuotaDialog)
			if !ok {
				t.Fatal("fixture did not parse")
			}
			return f, sp, node, localPane, remotePane, askSig(dlg)
		}

		t.Run("remote manual submission waiting for redraw blocks failover and extra Esc", func(t *testing.T) {
			f, sp, node, localPane, remotePane, sig := newRemoteQuotaPane(t, nil)

			picked, err := sp.answerPane(t.Context(), remotePane, byYou, dialogSelection{
				Sig:    sig,
				Choice: "Continue with another available model (/model)",
			})
			if err != nil {
				t.Fatalf("remote answerPane failed: %v", err)
			}
			if picked != "Continue with another available model (/model)" {
				t.Fatalf("picked = %q, want switch model choice", picked)
			}
			if writes := f.count("pane.send_keys"); writes != 1 {
				t.Fatalf("node pane.send_keys = %d, want 1 after manual choice", writes)
			}
			node.dialogs.mu.Lock()
			nodeSub := node.dialogs.panes[localPane]
			node.dialogs.mu.Unlock()
			if !time.Now().Before(nodeSub.redraw[sig]) {
				t.Fatalf("expected node to record recent sig=%q, got %+v", sig, nodeSub)
			}

			// Terminal has not redrawn yet (still shows old quota dialog).
			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: remotePane, Kind: "agy", Status: "blocked"})
			if handled {
				t.Fatalf("expected checkRouterQuotaDialog=false during remote redraw window")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("remote redraw window must not persist failover intent: %+v", sp.routerFallback)
			}
			if writes := f.count("pane.send_keys"); writes != 1 {
				t.Fatalf("remote redraw window must not send extra Esc, pane.send_keys = %d", writes)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[localPane].sentKeys...)
			f.mu.Unlock()
			for _, k := range keys {
				if k == "esc" {
					t.Fatalf("remote manual submission must not receive auto Esc, got keys=%v", keys)
				}
			}
		})

		t.Run("remote manual submission in flight and redraw both block failover", func(t *testing.T) {
			entered := make(chan struct{})
			proceed := make(chan struct{})
			var unblockOnce sync.Once
			unblock := func() { unblockOnce.Do(func() { close(proceed) }) }
			defer unblock()
			f, sp, _, _, remotePane, sig := newRemoteQuotaPane(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/decide") {
						close(entered)
						select {
						case <-proceed:
						case <-r.Context().Done():
							return
						}
					}
					next.ServeHTTP(w, r)
				})
			})

			done := make(chan error, 1)
			go func() {
				_, err := sp.s.submitPaneDialog(t.Context(), remotePane, dialogSelection{
					Sig:    sig,
					Choice: "Continue with another available model (/model)",
					By:     byYou,
				})
				done <- err
			}()

			<-entered
			if handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: remotePane, Kind: "agy", Status: "blocked"}); handled {
				t.Fatalf("checkRouterQuotaDialog must back off while remote /decide is in flight")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("in-flight remote /decide must not persist failover intent: %+v", sp.routerFallback)
			}
			if writes := f.count("pane.send_keys"); writes != 0 {
				t.Fatalf("expected 0 writes while /decide is blocked, got %d", writes)
			}

			unblock()
			if err := <-done; err != nil {
				t.Fatalf("remote submitPaneDialog failed: %v", err)
			}
			if writes := f.count("pane.send_keys"); writes != 1 {
				t.Fatalf("expected 1 write after remote /decide completes, got %d", writes)
			}

			// Immediately after remote /decide completes, before terminal redraw.
			if handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: remotePane, Kind: "agy", Status: "blocked"}); handled {
				t.Fatalf("checkRouterQuotaDialog must back off during remote redraw window")
			}
			if sp.routerFallback.Phase != "" || sp.routerFallback.Intent != nil {
				t.Fatalf("remote redraw window must not persist failover intent: %+v", sp.routerFallback)
			}
			if writes := f.count("pane.send_keys"); writes != 1 {
				t.Fatalf("remote redraw window must not append Esc, got %d writes", writes)
			}
		})

		t.Run("remote quota dialog without manual submission still triggers failover and Esc", func(t *testing.T) {
			f, sp, _, localPane, remotePane, _ := newRemoteQuotaPane(t, nil)

			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: remotePane, Kind: "agy", Status: "blocked"})
			if !handled {
				t.Fatalf("expected remote quota dialog without manual submission to trigger failover")
			}
			if sp.routerFallback.Phase != fallbackSwitching || sp.routerFallback.Intent == nil ||
				sp.routerFallback.Intent.State != coldSwitchPlanned || sp.routerFallback.Intent.OldPane != remotePane {
				t.Fatalf("expected planned failover intent for remote pane %s, got %+v", remotePane, sp.routerFallback)
			}
			if writes := f.count("pane.send_keys"); writes != 1 {
				t.Fatalf("expected 1 Esc write on remote pane, got %d", writes)
			}
			f.mu.Lock()
			keys := append([]string(nil), f.panes[localPane].sentKeys...)
			f.mu.Unlock()
			if len(keys) == 0 || keys[len(keys)-1] != "esc" {
				t.Fatalf("expected Esc sent to remote pane, got %v", keys)
			}
		})

		t.Run("remote manual submission after redraw expiry allows failover", func(t *testing.T) {
			f, sp, _, _, remotePane, sig := newRemoteQuotaPane(t, nil)
			if _, err := sp.answerPane(t.Context(), remotePane, byYou, dialogSelection{
				Sig:    sig,
				Choice: "Continue with another available model (/model)",
			}); err != nil {
				t.Fatalf("remote answerPane failed: %v", err)
			}
			// Simulate redraw window expiring while the quota dialog stayed stuck.
			sp.s.dialogs.mu.Lock()
			if d, ok := sp.s.dialogs.panes[remotePane]; ok {
				d.redraw[sig] = time.Now().Add(-time.Second)
			}
			sp.s.dialogs.mu.Unlock()

			handled := sp.checkRouterQuotaDialog(t.Context(), liveAgent{Pane: remotePane, Kind: "agy", Status: "blocked"})
			if !handled {
				t.Fatalf("expected failover after remote redraw window expires")
			}
			if sp.routerFallback.Phase != fallbackSwitching || sp.routerFallback.Intent == nil || sp.routerFallback.Intent.State != coldSwitchPlanned {
				t.Fatalf("expected planned failover intent after redraw expiry, got %+v", sp.routerFallback)
			}
			if writes := f.count("pane.send_keys"); writes != 2 {
				t.Fatalf("expected manual choice + Esc after redraw expiry (2 writes), got %d", writes)
			}
		})
	})

	t.Run("dialog push suppression boundaries", func(t *testing.T) {
		normalApproval := `
Allow calling this tool?

❯ 1. Yes, allow once
  2. No

↑/↓ Navigate · Enter Confirm · Esc Cancel
`
		// 1. Exhausted Claude Router with a real approval dialog must still push.
		t.Run("exhausted non-agy router real approval still pushes", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "claude"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true
			sp.routerFallback.Phase = fallbackExhausted

			pane := f.add("ws", routerLabel, routerName, "claude", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = normalApproval
			f.mu.Unlock()

			notes := sp.dialogNotes(t.Context(), []string{pane})
			if len(notes) != 1 {
				t.Fatalf("expected 1 push for real Claude approval during fallbackExhausted, got %+v", notes)
			}
		})

		// 2. Failover disabled with stale fallbackExhausted phase must still push agy quota dialog.
		t.Run("failover disabled pushes even if stale phase existed", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover.Enabled = false
			sp.routerFallback.Phase = fallbackExhausted

			pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
			f.mu.Unlock()

			notes := sp.dialogNotes(t.Context(), []string{pane})
			if len(notes) != 1 {
				t.Fatalf("expected 1 push when failover is disabled, got %+v", notes)
			}
		})

		// 3. New backup pane during awaiting_receipt showing a real approval must still push.
		t.Run("new backup pane real approval still pushes", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true

			newPane := f.add("ws-new", routerGenLabel("01234567", 2), routerName, "codex", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[newPane].status = "blocked"
			f.panes[newPane].screen = normalApproval
			f.mu.Unlock()
			sp.routerFallback = routerFallbackRuntime{
				HubInstanceID: "01234567",
				SwitchGen:     2,
				Active:        true,
				Phase:         fallbackActive,
				Intent: &routerSwitchIntent{
					Gen:     2,
					State:   coldSwitchAwaitingReceipt,
					OldPane: "ws-old:p1",
					NewPane: newPane,
				},
			}

			notes := sp.dialogNotes(t.Context(), []string{newPane})
			if len(notes) != 1 {
				t.Fatalf("expected 1 push for real approval on new backup pane, got %+v", notes)
			}
		})

		// 4. Normal auto-failover window keeps suppressing AGY quota dialog pushes.
		t.Run("normal failover window suppresses agy quota dialog", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true

			pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
			f.mu.Unlock()

			if notes := sp.dialogNotes(t.Context(), []string{pane}); len(notes) != 0 {
				t.Fatalf("expected AGY quota dialog suppressed during normal failover window, got %+v", notes)
			}
		})

		// 5. Active cascade probe keeps suppressing AGY quota dialog pushes when unpaused.
		t.Run("active cascade probe suppresses agy quota dialog", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true

			pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
			f.mu.Unlock()
			sp.routerFallback.CascadeProbe = true
			sp.routerFallback.CascadePane = pane

			if notes := sp.dialogNotes(t.Context(), []string{pane}); len(notes) != 0 {
				t.Fatalf("expected AGY quota dialog suppressed during active cascade probe, got %+v", notes)
			}
		})

		// 6. Protection windows where failover will not take over must allow AGY quota dialog pushes.
		for _, tc := range []struct {
			name  string
			setup func(sp *Super, pane string)
		}{
			{
				name: "paused router allows agy quota dialog push",
				setup: func(sp *Super, _ string) {
					sp.st.Settings.Paused = true
				},
			},
			{
				name: "paused router with pending cascade probe allows agy quota dialog push",
				setup: func(sp *Super, pane string) {
					sp.st.Settings.Paused = true
					sp.routerFallback.CascadeProbe = true
					sp.routerFallback.CascadePane = pane
				},
			},
			{
				name: "paused router with planned cold switch intent allows agy quota dialog push",
				setup: func(sp *Super, pane string) {
					sp.st.Settings.Paused = true
					sp.routerFallback.Phase = fallbackSwitching
					sp.routerFallback.Intent = &routerSwitchIntent{
						Gen:     1,
						State:   coldSwitchPlanned,
						OldPane: pane,
					}
				},
			},
			{
				name: "handover window allows agy quota dialog push",
				setup: func(sp *Super, _ string) {
					sp.handover = &handover{}
				},
			},
			{
				name: "dream window allows agy quota dialog push",
				setup: func(sp *Super, _ string) {
					sp.dream = &dreamRun{}
				},
			},
			{
				name: "manual router switch window allows agy quota dialog push",
				setup: func(sp *Super, _ string) {
					sp.routerSwitch = &routerSelection{Kind: "codex"}
				},
			},
			{
				name: "busy sending router allows agy quota dialog push",
				setup: func(sp *Super, _ string) {
					sp.routerSending = true
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				wp, err := newWebPush(sp.db)
				must(t, err)
				sp.push = wp
				sp.st.Settings.RouterKind = "antigravity"
				sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
				sp.st.Settings.RouterFailover.Enabled = true

				pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
				f.mu.Lock()
				f.panes[pane].status = "blocked"
				f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
				f.mu.Unlock()
				tc.setup(sp, pane)

				notes := sp.dialogNotes(t.Context(), []string{pane})
				if len(notes) != 1 {
					t.Fatalf("expected 1 push for AGY quota dialog during %s, got %+v", tc.name, notes)
				}
				if !notes[0].routerDialog || !notes[0].routerAgyQuota {
					t.Fatalf("expected routerDialog and routerAgyQuota markers preserved, got %+v", notes[0])
				}
			})
		}

		// 7. Paused router with planned cold switch intent also allows normal approval push on old pane,
		// while unpaused planned intent still suppresses it.
		t.Run("paused planned cold switch allows normal approval on old pane and unpaused suppresses", func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			wp, err := newWebPush(sp.db)
			must(t, err)
			sp.push = wp
			sp.st.Settings.RouterKind = "antigravity"
			sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
			sp.st.Settings.RouterFailover.Enabled = true

			pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
			f.mu.Lock()
			f.panes[pane].status = "blocked"
			f.panes[pane].screen = normalApproval
			f.mu.Unlock()
			sp.st.Settings.Paused = true
			sp.routerFallback.Phase = fallbackSwitching
			sp.routerFallback.Intent = &routerSwitchIntent{
				Gen:     1,
				State:   coldSwitchPlanned,
				OldPane: pane,
			}

			notes := sp.dialogNotes(t.Context(), []string{pane})
			if len(notes) != 1 {
				t.Fatalf("expected 1 push for paused planned cold switch old pane, got %+v", notes)
			}
			// Once unpaused before dispatch, readyDialogPushes must drop the stale old-pane push.
			sp.push.mu.Lock()
			sp.push.status[pane] = "blocked"
			sp.push.mu.Unlock()
			sp.seenAt = time.Time{}
			sp.st.Settings.Paused = false
			if ready := sp.readyDialogPushes(notes); len(ready) != 0 {
				t.Fatalf("expected stale old-pane push dropped after unpausing, got %+v", ready)
			}
			// Direct dialogNotes while unpaused also suppresses old pane.
			sp.push.answered(pane)
			if notes := sp.dialogNotes(t.Context(), []string{pane}); len(notes) != 0 {
				t.Fatalf("expected unpaused planned cold switch old pane suppressed, got %+v", notes)
			}
		})

		// 8. Cross-window send-time recheck: queued AGY quota push prepared during a protection window
		// must be dropped by readyDialogPushes if failover resumes ownership before send,
		// and delivered if the protection window remains active.
		for _, tc := range []struct {
			name      string
			setup     func(sp *Super, pane string)
			recover   func(sp *Super, pane string)
			wantReady int
		}{
			{
				name: "paused quota push dropped once unpaused before send",
				setup: func(sp *Super, _ string) {
					sp.st.Settings.Paused = true
				},
				recover: func(sp *Super, _ string) {
					sp.st.Settings.Paused = false
				},
				wantReady: 0,
			},
			{
				name: "handover quota push dropped once handover finishes before send",
				setup: func(sp *Super, _ string) {
					sp.handover = &handover{}
				},
				recover: func(sp *Super, _ string) {
					sp.handover = nil
				},
				wantReady: 0,
			},
			{
				name: "dream quota push dropped once dream finishes before send",
				setup: func(sp *Super, _ string) {
					sp.dream = &dreamRun{}
				},
				recover: func(sp *Super, _ string) {
					sp.dream = nil
				},
				wantReady: 0,
			},
			{
				name: "paused quota push dropped if failover exhausted before send",
				setup: func(sp *Super, _ string) {
					sp.st.Settings.Paused = true
				},
				recover: func(sp *Super, _ string) {
					sp.routerFallback.Phase = fallbackExhausted
				},
				wantReady: 0,
			},
			{
				name: "paused quota push stays ready when still paused at send time",
				setup: func(sp *Super, _ string) {
					sp.st.Settings.Paused = true
				},
				recover:   func(*Super, string) {},
				wantReady: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHerdr(t)
				sp := newRouterTestSuper(t, f)
				wp, err := newWebPush(sp.db)
				must(t, err)
				sp.push = wp
				sp.seenAt = time.Time{}
				sp.st.Settings.RouterKind = "antigravity"
				sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
				sp.st.Settings.RouterFailover.Enabled = true

				pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
				f.mu.Lock()
				f.panes[pane].status = "blocked"
				f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
				f.mu.Unlock()
				sp.push.mu.Lock()
				sp.push.status[pane] = "blocked"
				sp.push.mu.Unlock()
				tc.setup(sp, pane)

				prepared := sp.dialogNotes(t.Context(), []string{pane})
				if len(prepared) != 1 {
					t.Fatalf("expected 1 prepared push during protection window, got %+v", prepared)
				}
				tc.recover(sp, pane)
				ready := sp.readyDialogPushes(prepared)
				if len(ready) != tc.wantReady {
					t.Fatalf("readyDialogPushes = %d (%+v), want %d", len(ready), ready, tc.wantReady)
				}
			})
		}
	})

	t.Run("backup agy channel hitting quota dialog cascades to next spare", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 22, 2, 0, 0, time.Local)
		f := newFakeHerdr(t)
		sp := newRouterTestSuper(t, f)
		sp.nowFn = func() time.Time { return now }
		st := &sp.st.Settings
		st.RouterKind = "antigravity"
		st.RouterModel = "claude-opus-5-5-high"
		st.RouterFailover = defaultRouterFailoverPolicy()
		st.RouterFailover.Enabled = true
		st.RouterFailover.Chain = []RouterFallbackTarget{
			{ID: "backup-agy", Enabled: true, Kind: "antigravity", Model: "gemini-4-neon-high", AccountMode: RouterAccountSingle},
			{ID: "backup-codex", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle},
		}
		primary := primaryRouterTarget(*st)
		sp.routerFallback = routerFallbackRuntime{
			HubInstanceID: "01234567",
			SwitchGen:     2,
			Active:        true,
			Phase:         fallbackActive,
			Primary:       primary,
			Current:       st.RouterFailover.Chain[0].target(),
			CurrentSlotID: "backup-agy",
			HopsThisOutage: 1,
			Cooldowns: map[string]routerCooldownEntry{
				primary.key(): {Key: primary.key(), CooldownEnd: now.Add(3 * time.Hour)},
			},
		}
		backupPane := f.add("ws-b1", routerGenLabel("01234567", 2), routerName, "agy", sp.routerCwd(""))
		f.mu.Lock()
		f.panes[backupPane].status = "blocked"
		f.panes[backupPane].session = "agy-b1-sess"
		f.panes[backupPane].screen = agyFullQuotaDialogOpus
		f.mu.Unlock()

		sp.tick(t.Context())
		if sp.routerFallback.Phase != fallbackSwitching || sp.routerFallback.Intent == nil || sp.routerFallback.Intent.TargetSlotID != "backup-codex" {
			t.Fatalf("backup agy quota dialog did not cascade to backup-codex: %+v", sp.routerFallback)
		}
	})
}

func TestAgyPlainQuotaAndCreditsErrorsClassified(t *testing.T) {
	now := time.Date(2026, 12, 22, 22, 2, 0, 0, time.Local)
	for _, screen := range []string{
		"You've reached your Claude Opus 5.5 quota limit. Resets tomorrow at 1:08 AM.\n❯",
		"⚠ You've reached your Gemini 4 Neon quota limit. Resets in 2h 15m.\n❯",
		"Your AI credits balance is too low to continue.\n❯",
		"Out of AI credits\n❯",
	} {
		msg, _, _ := routerScreenErrorFull(screen, false, true)
		if msg == "" {
			t.Errorf("routerScreenErrorFull(%q) = empty, want quota diagnostic", screen)
			continue
		}
		if verdict := classifyRouterQuotaError(msg); verdict != quotaSingleAccount {
			t.Errorf("classifyRouterQuotaError(%q) = %v, want quotaSingleAccount", msg, verdict)
		}
	}
	got, _ := extractQuotaResetHint("You've reached your Claude Opus 5.5 quota limit. Resets tomorrow at 1:08 AM.", now)
	want := time.Date(2026, 12, 23, 1, 8, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Fatalf("extractQuotaResetHint plain agy line = %v, want %v", got, want)
	}
}
