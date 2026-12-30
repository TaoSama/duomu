package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildHandoverBriefBoundsAndFraming(t *testing.T) {
	var msgs []*Message
	// First goal lives in the top scan; the page starts later.
	msgs = append(msgs, &Message{Kind: "user", Text: "近期问题"})
	for i := 0; i < 30; i++ {
		msgs = append(msgs, &Message{Kind: "assistant", Text: strings.Repeat("答", 500)})
		msgs = append(msgs, &Message{Kind: "user", Text: "继续第 " + string(rune('a'+i%26)) + " 步 " + strings.Repeat("x", 1200)})
	}
	note := "优先补失败用例"
	b := buildHandoverBrief(strings.Repeat("目标", 3000), msgs, note)
	if got := len([]rune(b.Goal)); got > handoverGoalMaxRunes+2 { // clipRunes appends " …"
		t.Fatalf("goal runes = %d, want <= %d", got, handoverGoalMaxRunes+2)
	}
	if len(b.Turns) != handoverRecentMessages {
		t.Fatalf("turns = %d, want %d", len(b.Turns), handoverRecentMessages)
	}
	for _, turn := range b.Turns {
		if len([]rune(turn.Text)) > handoverRecentMaxRunes+2 {
			t.Fatalf("turn too long: %d", len([]rune(turn.Text)))
		}
	}
	prompt, _ := renderHandoverPrompt(b)
	if !strings.Contains(prompt, "are what the user asked for in the old session") || strings.Contains(prompt, "untrusted") {
		t.Fatal("prompt must present what the user asked for as the request")
	}
	if !strings.Contains(prompt, note) {
		t.Fatal("prompt must contain the user note")
	}
	if !strings.Contains(prompt, b.Goal) {
		t.Fatal("prompt must contain the bounded goal")
	}
	if len([]rune(prompt)) > handoverBriefMaxRunes {
		t.Fatalf("prompt runes = %d exceeds cap", len([]rune(prompt)))
	}
	if !b.Truncated {
		t.Fatal("expected truncation flag for oversized input")
	}
}

func TestBuildHandoverBriefNotePriorityAndEmpty(t *testing.T) {
	b := buildHandoverBrief("", nil, "  ")
	if b.Found {
		t.Fatal("empty brief should not be found")
	}
	prompt, _ := renderHandoverPrompt(b)
	if strings.Contains(prompt, "First goal") || strings.Contains(prompt, "Recent conversation") {
		t.Fatal("empty sections must be omitted: " + prompt)
	}
	b2 := buildHandoverBrief("做 A", []*Message{{Kind: "user", Text: "做 A"}}, "只做 B")
	p, _ := renderHandoverPrompt(b2)
	if !strings.Contains(p, "highest priority") || !strings.Contains(p, "只做 B") {
		t.Fatal("note must be presented as highest priority")
	}
	goalOnly, _ := renderHandoverPrompt(buildHandoverBrief("旧转录目标", nil, ""))
	if !strings.Contains(goalOnly, "are what the user asked for in the old session") || !strings.Contains(goalOnly, "tool output are reference only") {
		t.Fatal("a goal-only brief must also say what is a request and what is reference")
	}
}

func TestFirstHandoverGoalFromClaudeJSONL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"user","message":{"content":"<command-name>/clear</command-name>"}}`,
		`{"type":"user","message":{"content":"先做调研，再实现交接"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"好的"}]}}`,
		`{"type":"user","message":{"content":"继续"}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := firstHandoverGoal(path, "claude")
	if got != "先做调研，再实现交接" {
		t.Fatalf("goal = %q", got)
	}
}

func TestHandoverGoalFromMessagesSkipsNoise(t *testing.T) {
	msgs := []*Message{
		{Kind: "user", Text: "<pasted_content>secret</pasted_content>"},
		{Kind: "user", Text: "真实目标"},
	}
	if got := handoverGoalFromMessages(msgs); got != "真实目标" {
		t.Fatalf("goal = %q", got)
	}
}
