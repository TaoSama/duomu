package collie

import (
	"strings"
	"testing"
)

// A worker's ordinary reply can discuss HTTP status codes and quote commands.
// The TUI strips inline Markdown and soft-wraps at the column width, while the
// JSONL summary keeps the raw marks; such prose must never be read as a provider
// stop diagnostic, even when it sits past the twelve-line tail window.
func TestAgentStopLineIgnoresHTTPStatusInAssistantProse(t *testing.T) {
	prose := "未能核实线上 Collie 最近一次 /goal 的失败原因。Hub 首页返回 HTTP 200，Leader 详情接口返回 HTTP 401，当前没有可用的授"
	var screen strings.Builder
	screen.WriteString("• " + prose + "\n")
	for i := 0; i < 15; i++ {
		screen.WriteString("普通后续输出行 ")
		screen.WriteString(string(rune('a' + i)))
		screen.WriteString("\n")
	}
	summary := "未能核实线上 Collie 最近一次 `/goal` 的失败原因。Hub 首页返回 HTTP 200，Leader 详情接口返回 HTTP 401，当前没有可用的授权信息。"
	if got := agentStopLine(screen.String(), summary); got != "" {
		t.Fatalf("assistant prose with HTTP 401 misread as stop: %q", got)
	}

	// The same wording without a matching summary is still ordinary prose, not
	// a CLI diagnostic, and the explicit-HTTP bypass must not resurrect it.
	if got := agentStopLine(screen.String(), "一份完全不同内容的任务摘要"); got != "" {
		t.Fatalf("assistant prose misread as stop without summary match: %q", got)
	}

	// English hand-off wording inside an assistant bullet stays prose as well.
	english := "● The probe shows the leader endpoint answers HTTP 403 forbidden for this token.\n" +
		strings.Repeat("more ordinary output\n", 15)
	if got := agentStopLine(english, ""); got != "" {
		t.Fatalf("english assistant prose misread as stop: %q", got)
	}
}

func TestAgentStopLineKeepsRealAssistantGlyphDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
		want   string
	}{
		{
			"claude api error after assistant glyph",
			"⏺ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足\n  可于 11:02 UTC (in 3h15m)\n❯",
			"API Error: Request rejected (429) · 该会话绑定的账号当前额度不足 可于 11:02 UTC (in 3h15m)",
		},
		{
			"login wall after assistant glyph",
			"● Please run /login · API Error: 403 Forbidden\n❯",
			"Please run /login · API Error: 403 Forbidden",
		},
		{
			"bare 429 after assistant glyph",
			"⏺ 429\n❯",
			"429",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentStopLine(tc.screen, ""); got != tc.want {
				t.Fatalf("agentStopLine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAgentStopLineSummaryMatchNormalizesMarkdownAndWrapping(t *testing.T) {
	// A real marked diagnostic whose text the worker then quotes in its own
	// report: TUI output dropped the backticks and wrapped the line, while the
	// summary kept the raw Markdown.
	screen := "■ API Error: 403 forbidden while calling `/goal`\n" +
		"⏺ 已确认报错 API Error: 403 forbidden while calling /goal 是权限\n" +
		"问题，准备换令牌重试。\n❯"
	summary := "已确认报错 API Error: 403 forbidden while calling `/goal` 是权限问题，准备换令牌重试。"
	if got := agentStopLine(screen, summary); got != "" {
		t.Fatalf("normalized summary should exclude the quoted diagnostic: %q", got)
	}
}

func TestNormalizeStopProse(t *testing.T) {
	got := normalizeStopProse("line  with\tbackticks `code` and *bold* / under_score\n  folded  ")
	want := "line with backticks code and bold / underscore folded"
	if got != want {
		t.Fatalf("normalizeStopProse = %q, want %q", got, want)
	}
}

// A genuine explicit CLI diagnostic (regardless of its leading glyph) must
// stay a stop even when the worker's earlier summary quotes the same text with
// inline Markdown: normalization reconciles ordinary assistant prose only,
// never an explicit diagnostic.
func TestAgentStopLineKeepsMarkedDiagnosticQuotedInSummary(t *testing.T) {
	summary := "看到 `API Error:` 429 Too Many Requests，准备稍后重试"
	for _, screen := range []string{
		"■ API Error: 429 Too Many Requests\n›",
		"• API Error: 429 Too Many Requests\n›",
		"⏺ API Error: 429 Too Many Requests\n❯",
	} {
		if got := agentStopLine(screen, summary); got != "API Error: 429 Too Many Requests" {
			t.Fatalf("explicit diagnostic dropped via summary match for %q: %q", screen, got)
		}
	}
}

// Ordinary assistant prose still gets normalized away when its summary keeps
// the raw Markdown; only explicit diagnostics bypass normalization.
func TestAgentStopLineStillNormalizesPlainAssistantProse(t *testing.T) {
	screen := "• 未能核实，接口返回 HTTP 401，当前没有可用的授\n›"
	summary := "未能核实，接口返回 `HTTP 401`，当前没有可用的授权"
	if got := agentStopLine(screen, summary); got != "" {
		t.Fatalf("plain assistant prose should normalize against summary: %q", got)
	}
}

// All three assistant bullets render provider errors; the Codex bullet must be
// recognized through the same explicit-diagnostic gate as the Claude glyphs.
func TestAgentStopLineDetectsBulletAPIErrorAcrossGlyphs(t *testing.T) {
	for _, line := range []string{
		"• API Error: 429 Too Many Requests\n›",
		"• API Error: 403 Forbidden\n›",
		"● API Error: 529 overloaded\n❯",
	} {
		if got := agentStopLine(line, ""); got == "" {
			t.Fatalf("bullet API error missed: %q", line)
		}
	}
	// The same bullet with ordinary prose mentioning a code still stays prose.
	prose := "• The endpoint answered HTTP 403 for this token, so I will retry with a new one.\n›"
	if got := agentStopLine(prose, ""); got != "" {
		t.Fatalf("bullet prose misread as a stop: %q", got)
	}
}
