package duomu

import "testing"

func TestPromiseMatchesPositive(t *testing.T) {
	tests := []string{
		"我会跟进这个修复。",
		"我会盯着这次发布",
		"我会安排一次复查",
		"我会尽快处理这个问题",
		"我稍后再看一下日志",
		"等会儿我再看结果",
		"回头我会确认一下",
		"我 15 点再看一下构建",
		"15 点我再看一下构建",
		"明天中午我会复查一次",
		"我明天复查",
		"明早我来告诉你结果",
		"下周二我会跟进",
		"白天我把卡片发给你",
		"之后再安排一次检查",
		"我之后会把结果发给你",
		"I'll follow up tomorrow.",
		"I will review the result.",
		"I'll monitor the deployment.",
		"I'll get back to you.",
		"我会跟进《发布检查》",
		"我会跟进已发布的构建",
	}
	for _, text := range tests {
		t.Run(text, func(t *testing.T) {
			if got := promiseMatches(text); len(got) == 0 {
				t.Fatalf("promiseMatches(%q) found no promise", text)
			}
		})
	}
}

func TestPromiseMatchesNegative(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{"conditional Chinese", "如果你同意，我会跟进"},
		{"conditional English", "If you agree, I'll follow up."},
		{"unless", "Unless it fails, I'll review it."},
		{"question Chinese", "我会跟进吗？"},
		{"question English", "Should I follow up?"},
		{"negated Chinese", "我不会跟进"},
		{"negated English", "I won't follow up."},
		{"reported Chinese", "他说我会跟进"},
		{"quoted reported Chinese", "用户原话：“我会跟进”"},
		{"reported English", "They said I'll follow up."},
		{"block quote", "> 我会跟进"},
		{"fenced code", "```text\n我会跟进\n```"},
		{"tilde fence", "~~~text\nI'll follow up.\n~~~"},
		{"indented code", "    我会跟进"},
		{"tab code", "\t我会跟进"},
		{"inline code", "示例：`我会跟进`"},
		{"double quoted", `示例："我会跟进"`},
		{"Chinese quoted", "示例：“我会跟进”"},
		{"book title only", "《我会跟进》"},
		{"broad notification", "有结果我会告诉你"},
		{"unrelated preparation", "明早把报告整理好但不发给你"},
		{"already sent", "已经发给你了"},
		{"already followed", "我已经跟进过了"},
		{"present English", "I follow up every day."},
		{"other person English", "You should follow up."},
		{"ordinary reading", "稍后我看电影"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := promiseMatches(tt.text); len(got) != 0 {
				t.Fatalf("promiseMatches(%q) = %q, want none", tt.text, got)
			}
		})
	}
}

func TestPromiseMatchesNormalizeAndDeduplicate(t *testing.T) {
	got := promiseMatches("我会跟进。我会跟进。\nI'LL   follow up. I'll follow up.")
	if len(got) != 2 {
		t.Fatalf("matches = %q, want one Chinese and one English promise", got)
	}
	if got[0] != "我会跟进" || got[1] != "i'll follow up" {
		t.Fatalf("normalized matches = %q", got)
	}
}

func TestPromiseMatchesSkipsOnlyQuotedClause(t *testing.T) {
	got := promiseMatches("示例说“我会复查”。我会跟进实际结果。")
	if len(got) != 1 || got[0] != "我会跟进实际结果" {
		t.Fatalf("matches = %q, want only the actual reply", got)
	}
}

func TestCleanPromiseReplyUnclosedFenceDropsRemainder(t *testing.T) {
	text := "先记录。\n```text\n我会跟进"
	if got := promiseMatches(text); len(got) != 0 {
		t.Fatalf("matches = %q, want fenced remainder ignored", got)
	}
}
