package duomu

import (
	"strings"
	"testing"
)

// TestSilent1210QuotaRealReportBodyNotHardQuota reproduces the 2026-12-09
// live false kill: a healthy worker's own report paragraph quoted a third-party
// CLI's HTTP 429 quota exhaustion and its "retried 12 times then dead" history.
// The text keeps the load-bearing phrases of the incident while generalizing
// internal names; such assistant prose must never be classified as the worker's
// own hard-quota retry loop.
func TestSilent1210QuotaRealReportBodyNotHardQuota(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 17:00 定时报告已汇总，核心结论如下",
		"⚠️ **巡检分身**｜两档定时任务均按时完成并把结果卡送达群，但生产侧第三方 CLI 配额耗尽（HTTP 429）持续阻断自动回复，16:30 档前新增 2 条消息重试 12 次后转 dead，建议补齐或轮换配额。",
	}, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(screen, "整理调度迁移结论"); ok {
		t.Fatalf("assistant report quoting 429/quota/retry history must not trigger hard quota, got %q", msg)
	}
}

// TestSilent1210QuotaMultilineMarkdownReportNotHardQuota covers the real
// terminal-wrap shape: the multi-paragraph Markdown reply only carries the
// bullet on its first row, so later wrapped rows are continuation prose. The
// quota phrase and the narrative retry count sit on different rows inside the
// old ±2 window.
func TestSilent1210QuotaMultilineMarkdownReportNotHardQuota(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 定时巡检报告已生成",
		"⚠️ **巡检分身**｜两档均按时完成，但生产侧第三方 CLI",
		"配额耗尽（HTTP 429）持续阻断自动回复，新增 2 条消息",
		"重试 12 次后转 dead，建议补齐或轮换配额。",
		"## 后续建议",
		"- 补齐配额并观察下一档",
	}, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(screen, "调度迁移收尾"); ok {
		t.Fatalf("multi-line Markdown report must not trigger hard quota, got %q", msg)
	}
}

// TestSilent1210QuotaNarrativeRetryCountsNotBanner locks the narrowed Chinese
// retry status grammar: bare past-tense "重试 N 次" narration is not a CLI
// retry banner, while explicit fractions/ordinals/status words are.
func TestSilent1210QuotaNarrativeRetryCountsNotBanner(t *testing.T) {
	t.Parallel()

	narrative := []string{
		"重试 12 次后转 dead",
		"重试 3 次后仍然失败",
		"已重试 5 次仍未恢复",
		"累计重试 20 次",
		"该消息重试 12 次",
	}
	for _, line := range narrative {
		if workerCLIRetryLoopRe.MatchString(line) {
			t.Fatalf("narrative retry count %q must not match CLI retry banner regex", line)
		}
	}

	banners := []string{
		"正在重试",
		"正在重试中",
		"自动重试",
		"重试中",
		"重试 2/10",
		"重试 2／10",
		"第 3 次重试",
		"Retrying in 30s (attempt 2/10)…",
		"retrying in 4s...",
		"Attempt 3/9",
	}
	for _, line := range banners {
		if !workerCLIRetryLoopRe.MatchString(line) {
			t.Fatalf("explicit CLI retry status %q must match", line)
		}
	}
}

// TestSilent1210QuotaNarrativeReportVariantsNotHardQuota embeds several
// past-tense retry narratives next to quota/429 wording; none may fire.
func TestSilent1210QuotaNarrativeReportVariantsNotHardQuota(t *testing.T) {
	t.Parallel()

	variants := []string{
		"生产侧配额耗尽（HTTP 429），该通道重试 12 次后转 dead。",
		"上游账号配额已耗尽（429），任务已重试 5 次仍失败。",
		"配额耗尽触发 HTTP 429，累计重试 20 次后放弃。",
		"API 429 配额不足，重试了 3 次均被拒绝。",
	}
	for _, body := range variants {
		screen := strings.Join([]string{
			"⏺ 排障总结",
			"**结论**：" + body,
		}, "\n")
		if msg, ok := detectWorkerHardQuotaScreen(screen, "排障报告"); ok {
			t.Fatalf("narrative report %q must not trigger, got %q", body, msg)
		}
	}
}

// TestSilent1210QuotaRealErrorTailAfterMarkdownReportDetected is the boundary
// positive: the same Markdown report is followed by a genuine CLI 429 hard-quota
// error block and retry banner at the tail. The detector must close the
// assistant reply at the error boundary and still abort the worker, selecting
// the CLI error line rather than the report prose.
func TestSilent1210QuotaRealErrorTailAfterMarkdownReportDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 定时巡检报告已生成",
		"⚠️ **巡检分身**｜生产侧第三方 CLI 配额耗尽（HTTP 429）",
		"新增 2 条消息重试 12 次后转 dead，建议补齐配额。",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型或等待重置",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	msg, ok := detectWorkerHardQuotaScreen(screen, "调度迁移收尾")
	if !ok {
		t.Fatal("a genuine CLI hard-quota error tail after a Markdown report must still be detected")
	}
	if !strings.Contains(msg, "额度已用完") {
		t.Fatalf("trigger message should come from the CLI error line, got %q", msg)
	}
}

// TestSilent1210QuotaClaudeCodeRetryLoopDetected covers the authentic Claude
// Code screen shape: boxed API error, Chinese exhaustion line, English retry
// countdown with attempt fraction.
func TestSilent1210QuotaClaudeCodeRetryLoopDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 我先梳理一下改造步骤",
		"一些正常的工作输出内容。",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型或等待重置",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "实现配额管理功能"); !ok {
		t.Fatal("Claude Code 429 hard-quota retry loop must be detected")
	}
}

// TestSilent1210QuotaAntigravityRetryStatusDetected uses the observed
// Antigravity CLI TUI status row (spinner frame + attempt fraction + retry
// countdown) together with a deterministic exhaustion line.
func TestSilent1210QuotaAntigravityRetryStatusDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 我继续处理这个请求",
		"■ API Error: Request rejected (429)",
		"错误：该账号配额已耗尽，请更换账号后再试",
		"⢿  Model unavailable (attempt 1/9), retrying in 4s...",
	}, "\n")
	msg, ok := detectWorkerHardQuotaScreen(screen, "继续任务")
	if !ok {
		t.Fatal("Antigravity 429 retry status with exhausted quota must be detected")
	}
	if !strings.Contains(msg, "配额已耗尽") {
		t.Fatalf("expected the Chinese quota error line, got %q", msg)
	}
}

// TestSilent1210QuotaCodexRetryStatusDetected covers the Codex/OpenAI-style
// 429 diagnostic plus retry countdown and attempt fraction.
func TestSilent1210QuotaCodexRetryStatusDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ working on the fix",
		"error: unexpected status 429 Too Many Requests",
		"You have exceeded your quota. Please upgrade your plan.",
		"retrying in 20s (attempt 3/10)",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "fix the retry logic"); !ok {
		t.Fatal("Codex-style 429 quota retry status must be detected")
	}
}

// TestSilent1210QuotaBareMarkdownWithoutBulletNotHardQuota covers a report
// block whose first row carries no bullet glyph at all: the Markdown markup
// veto alone must reject the quota sentence.
func TestSilent1210QuotaBareMarkdownWithoutBulletNotHardQuota(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"**巡检结论**：生产侧 CLI 配额耗尽（HTTP 429），",
		"该通道重试 12 次后转 dead，建议轮换配额。",
	}, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(screen, "巡检报告"); ok {
		t.Fatalf("bare Markdown report must not trigger hard quota, got %q", msg)
	}
}

// TestSilent1210QuotaRetryBannerBeforeErrorBlockDetected guards the render
// order where the countdown row precedes the boxed error/quota rows. The banner
// must be treated as terminal state and stay in the scan window.
func TestSilent1210QuotaRetryBannerBeforeErrorBlockDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 正在处理请求",
		"Retrying in 30s (attempt 2/10)…",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "配额任务"); !ok {
		t.Fatal("retry banner before the error block must still be detected")
	}
}

// TestSilent1210QuotaChineseOrdinalRetryBannerDetected covers an explicit
// Chinese ordinal retry status at the true error tail.
func TestSilent1210QuotaChineseOrdinalRetryBannerDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 正在重试模型请求",
		"■ API Error: 429",
		"错误：当前模型额度已用完，请更换模型",
		"第 2 次重试（共 10 次）",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "配额任务"); !ok {
		t.Fatal("explicit Chinese ordinal retry banner with quota error must be detected")
	}
}

func TestSilent1210QuotaRequestFailedBoundaryDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 正在处理",
		"Request failed: 429 当前模型配额已耗尽，请更换模型",
		"Retrying in 30s (attempt 2/10)…",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "配额任务"); !ok {
		t.Fatal("Request failed quota diagnostic after an assistant reply must be detected")
	}
}

func TestSilent1210QuotaCountedRetryWithTotalDetected(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 正在处理",
		"■ API Error: 429",
		"错误：当前模型配额已耗尽，请更换模型",
		"重试 3 次（共 10 次）",
	}, "\n")
	if _, ok := detectWorkerHardQuotaScreen(screen, "配额任务"); !ok {
		t.Fatal("Chinese retry status with an explicit total must be detected")
	}
	if workerCLIRetryLoopRe.MatchString("重试 12 次后转 dead") {
		t.Fatal("a past-tense retry narrative must remain excluded")
	}
}

func TestSilent1210QuotaRealCodexErrorHeadersDetected(t *testing.T) {
	t.Parallel()

	for _, header := range []string{
		"■ stream error: unexpected status 429 Too Many Requests",
		"■ unexpected status 429 Too Many Requests",
	} {
		screen := strings.Join([]string{
			"⏺ I finished reading the files",
			header,
			"You have exceeded your quota. Please upgrade your plan.",
			"Retrying in 20s (attempt 2/10)",
		}, "\n")
		msg, ok := detectWorkerHardQuotaScreen(screen, "continue the task")
		if !ok {
			t.Fatalf("real Codex error header %q must close assistant prose and detect quota", header)
		}
		if !strings.Contains(msg, "exceeded your quota") {
			t.Fatalf("real Codex header %q selected %q, want the CLI quota line", header, msg)
		}
	}
}

func TestSilent1210QuotaMarkdownRetryLineStaysReplyProse(t *testing.T) {
	t.Parallel()

	screen := strings.Join([]string{
		"⏺ 定时巡检报告已生成",
		"⚠️ **巡检分身**｜通道正在重试，上游",
		"配额耗尽（HTTP 429）持续阻断自动回复。",
	}, "\n")
	if msg, ok := detectWorkerHardQuotaScreen(screen, "整理巡检报告"); ok {
		t.Fatalf("Markdown retry prose followed by a wrapped quota line must not trigger, got %q", msg)
	}
}
