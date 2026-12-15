package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestWriteMessagesBidirectionalTenTurns(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	var entries []*Entry
	seq := 1
	add := func(role, text string, mins int) {
		entries = append(entries, &Entry{
			ID:     fmt.Sprintf("e%d", seq),
			Role:   role,
			Thread: mainThread,
			Text:   text,
			At:     base.Add(time.Duration(mins) * time.Minute),
		})
		seq++
	}

	for turn := 1; turn <= 12; turn++ {
		add("user", fmt.Sprintf("人类问题-%02d", turn), turn*3)
		add("event", fmt.Sprintf("worker event %02d", turn), turn*3+1)
		add("collie", fmt.Sprintf("Collie回复-%02d", turn), turn*3+2)
	}
	sp.mu.Lock()
	sp.st.Entries = entries
	sp.mu.Unlock()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)

	if !strings.HasPrefix(got, recentMessagesHeader+"\n") {
		t.Fatalf("unexpected header:\n%s", got)
	}
	for _, dropped := range []string{"人类问题-01", "Collie回复-01", "人类问题-02", "Collie回复-02", "worker event"} {
		if strings.Contains(got, dropped) {
			t.Fatalf("expected %q to be excluded:\n%s", dropped, got)
		}
	}
	prevIdx := -1
	for turn := 3; turn <= 12; turn++ {
		u := fmt.Sprintf("[Human] [chat:main] 人类问题-%02d", turn)
		c := fmt.Sprintf("[Collie] [chat:main] Collie回复-%02d", turn)
		ui := strings.Index(got, u)
		ci := strings.Index(got, c)
		if ui < 0 || ci < 0 {
			t.Fatalf("turn %d missing (%q or %q):\n%s", turn, u, c, got)
		}
		if ui <= prevIdx || ci <= ui {
			t.Fatalf("turn %d out of oldest-first order:\n%s", turn, got)
		}
		prevIdx = ci
	}
}

func TestWriteMessagesFidelityCJKRunesLinesAndFiltering(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	cjk400 := strings.Repeat("测", 400) // 1200 bytes, <= 550 runes: must stay intact
	cjk620 := strings.Repeat("字", 620) // > 550 runes: clipped to 550 runes with ellipsis
	lines14 := strings.Join([]string{
		"L1", "", "", "L2", "L3", "L4", "L5", "L6", "L7", "L8", "L9", "L10", "L11", "L12",
	}, "\r\n")

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: cjk400, At: base},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: cjk620, At: base.Add(time.Minute)},
		{ID: "e3", Role: "collie", Thread: mainThread, Text: lines14, At: base.Add(2 * time.Minute)},
		{ID: "e4", Role: "user", Thread: mainThread, Text: "查一下日志\n\n附件：\n/tmp/secret/upload.png\n\n[The human picked where this runs: spawn with --kind codex]", At: base.Add(3 * time.Minute)},
		{ID: "e5", Role: "user", Thread: mainThread, Text: "已撤回内容", Removed: true, At: base.Add(4 * time.Minute)},
		{ID: "e6", Role: "user", Thread: wbAskThread, Text: "工作台私密提问", At: base.Add(5 * time.Minute)},
		{ID: "e7", Role: "collie", Thread: mainThread, Text: "   ", SilentAck: true, At: base.Add(6 * time.Minute)},
		{ID: "e8", Role: "collie", Thread: mainThread, Text: "已收到并处理", At: base.Add(7 * time.Minute)},
	}
	sp.mu.Unlock()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)

	if !strings.Contains(got, cjk400) {
		t.Fatalf("400-rune CJK message was unexpectedly truncated:\n%s", got)
	}
	wantClipped := strings.Repeat("字", recentMessageMaxRunes-1) + "…"
	if !strings.Contains(got, wantClipped) || strings.Contains(got, strings.Repeat("字", recentMessageMaxRunes)) {
		t.Fatalf("expected 550-rune clipped CJK body (len=%d):\n%s", utf8.RuneCountInString(wantClipped), got)
	}
	if !strings.Contains(got, "L1\n\n  L2\n  L3") {
		t.Fatalf("expected preserved multiline formatting with collapsed blank line:\n%s", got)
	}
	if strings.Contains(got, "L11") || !strings.Contains(got, "L9…") {
		t.Fatalf("expected 10-line cap (L1 + blank + L2..L9 = 10 lines) with ellipsis:\n%s", got)
	}
	if !strings.Contains(got, "[Human] [chat:main] 查一下日志 📎") {
		t.Fatalf("expected cleaned humanText with attachment icon:\n%s", got)
	}
	for _, forbidden := range []string{"/tmp/secret/upload.png", "The human picked", "已撤回内容", "工作台私密提问"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("forbidden content %q leaked into messages.md:\n%s", forbidden, got)
		}
	}
	if !strings.Contains(got, "已收到并处理") {
		t.Fatalf("expected final Collie reply:\n%s", got)
	}
}

func TestWriteMessagesExactRuneCapAndFileByteBudget(t *testing.T) {
	lines := make([]string, 11)
	for i := range 9 {
		lines[i] = strings.Repeat("甲", 54)
	}
	lines[9] = strings.Repeat("乙", 55)
	lines[10] = "extra-line-11"
	exact550 := strings.Join(lines, "\n")
	if got := utf8.RuneCountInString(strings.Join(lines[:10], "\n")); got != recentMessageMaxRunes {
		t.Fatalf("test fixture setup expected 550 runes in first 10 lines, got %d", got)
	}
	formatted := formatConversationEntryBody(&Entry{Role: "collie", Text: exact550}, recentMessageMaxRunes, recentMessageMaxLines)
	if n := utf8.RuneCountInString(formatted); n != recentMessageMaxRunes {
		t.Fatalf("line-truncated exact-550-rune body should be %d runes including ellipsis, got %d", recentMessageMaxRunes, n)
	}
	if !strings.HasSuffix(formatted, "…") {
		t.Fatalf("expected trailing ellipsis on line-truncated body: %q", formatted)
	}

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	hugeThread := "t-" + strings.Repeat("长", 1000)
	sp.mu.Lock()
	for turn := 1; turn <= 10; turn++ {
		prefix := fmt.Sprintf("T%02d-", turn)
		payload := prefix + strings.Repeat("😀", recentMessageMaxRunes-len(prefix))
		sp.st.Entries = append(sp.st.Entries,
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: hugeThread, Text: payload, At: base.Add(time.Duration(turn*3) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: hugeThread, Text: payload, At: base.Add(time.Duration(turn*3+1) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: hugeThread, Text: payload, At: base.Add(time.Duration(turn*3+2) * time.Minute)},
		)
	}
	sp.mu.Unlock()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > recentMessagesMaxBytes {
		t.Fatalf("messages.md exceeded byte budget: got %d bytes, max %d", len(raw), recentMessagesMaxBytes)
	}
	got := string(raw)
	if !strings.Contains(got, "T10-") {
		t.Fatalf("newest turn T10 must be preserved within budget:\n%s", got)
	}
	if strings.Contains(got, "T01-") {
		t.Fatalf("oldest turn T01 should be dropped under 4-byte budget pressure (len=%d)", len(raw))
	}
	if strings.Contains(got, strings.Repeat("长", 100)) {
		t.Fatalf("oversized thread header was not capped:\n%s", got[:min(len(got), 400)])
	}
}
