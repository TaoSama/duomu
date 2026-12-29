package duomu

import (
	"fmt"
	"strings"
	"testing"
)

func TestRecallChatBatch(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	var batch []*Trigger
	for i, text := range []string{"polar beacon\n\n附件：\n/tmp/mock.png", "green comet", "附件：\n/tmp/test.png", "是的，继续！", "aurora\n\n[The human picked a card]"} {
		id := fmt.Sprintf("e%d", i)
		sp.st.Entries = append(sp.st.Entries, &Entry{ID: id, Role: "user", Thread: mainThread, Text: text, Answer: i == 1})
		batch = append(batch, &Trigger{Source: "chat", Thread: mainThread, Ref: id, Text: "[In reply to what you said earlier: \"other\"]\n" + text})
	}
	for _, source := range []string{"system", "timer", "chat"} {
		batch = append(batch, &Trigger{Source: source, Thread: mainThread, Text: "unexpected"})
	}
	_, q, conflict, ok := sp.deliveryResolvedScopeContext(batch, nil)
	if !ok || conflict || q != "polar beacon\naurora" {
		t.Fatalf("batch query %q conflict=%v ok=%v", q, conflict, ok)
	}
}

func TestRecallPrecisionPool(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	for _, rel := range []string{"instructions.md", "messages.md", "notes/index.md", "tasks/open.md", "tasks/done/old.md"} {
		writeTestMemNote(t, sp, rel, "# 紫色灯塔\nnebula")
	}
	for i := 0; i < 32; i++ {
		writeTestMemNote(t, sp, fmt.Sprintf("notes/filler%d.md", i), "# 常见\nfrequent")
	}
	for _, q := range []string{"", "是不是 有点 不是 123", "nebula", "常见 frequent"} {
		if b, m := sp.BuildAutoRecallBlock("", "", q); b != "" || m != nil {
			t.Fatalf("%q recalled %q", q, b)
		}
	}
	writeTestMemNote(t, sp, "tasks/done/polar-beacon.md", "# archived\ntrace")
	if b, m := sp.BuildAutoRecallBlock("", "", "polar-beacon.md"); m == nil || m.Hits[0].Path != "tasks/done/polar-beacon.md" {
		t.Fatalf("identifier lookup %q", b)
	}
	for _, rel := range []string{"notes/red.md", "notes/blue.md", "tasks/done/gray.md"} {
		writeTestMemNote(t, sp, rel, "# 光谱分析\nquasar detector")
	}
	b, m := sp.BuildAutoRecallBlock("", "", "光谱分析 quasar detector")
	if m == nil || len(m.Hits) != 2 {
		t.Fatalf("expected two notes: %q", b)
	}
	for _, h := range m.Hits {
		if !strings.HasPrefix(h.Path, "notes/") {
			t.Fatalf("boost order: %+v", m.Hits)
		}
	}
	if _, err := sp.db.Exec("DROP TABLE search_fts"); err != nil {
		t.Fatal(err)
	}
	if got := sp.recallMemoryByKeywords([]string{"quasar"}, "", false, "", 500); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestRecallThresholdsAndAnchor(t *testing.T) {
	terms := []recallTerm{{"quantum", 5, true}, {"signal", 2, false}}
	for _, tc := range []struct {
		rel, body string
		score     float64
		want      string
	}{
		{"notes/lab.md", "signal quantum", 3, "quantum"},
		{"notes/lab.md", "quantum", 5, ""},
		{"notes/lab.md", "quantum", 6, "quantum"},
		{"tasks/done/lab.md", "signal quantum", 6, ""},
		{"tasks/done/lab.md", "signal quantum", 7, "quantum"},
		{"tasks/done/lab.md", "quantum", 9, ""},
	} {
		if got := recallAnchor(terms, tc.rel, "lab", tc.body, tc.score, false); got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
}

func TestRecallInlineCitations(t *testing.T) {
	const quote = "[引用 1] 聊天消息 e7 · bot · 10:00\n> irrelevant\n> excerpt\n"
	if got := recallWithoutCitations(quote + "意见：polar\n\n" + quote + "\nbeacon"); got != "polar\nbeacon" {
		t.Fatal(got)
	}
	if got := recallWithoutCitations(quote); got != "" {
		t.Fatal(got)
	}
}
