package duomu

import (
	"fmt"
	"strings"
	"testing"
)

func TestRecallChatBatch(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	var batch []*Trigger
	for i, text := range []string{"polar beacon\n\n附件：\n/tmp/mock.png", "green comet", "附件：\n/tmp/test.png", "！？", "aurora\n\n[The human picked a card]"} {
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

func TestRecallOptionDelivery(t *testing.T) {
	for _, tc := range []struct {
		text         string
		answer, pick bool
		want         string
	}{
		{"  polar beacon  ", false, false, ""},
		{"polar beacon", false, true, ""},
		{"polar beacon", true, false, ""},
		{"polar beacon details", false, false, "polar beacon details"},
		{"different topic", true, false, "different topic"},
	} {
		sp, _, call := newPendingTestEnv(t)
		prompt, _, err := sp.reply(mainThread, "choose a comet", "", []string{"polar beacon", "sunrise"}, false, nil, nil, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		rec := call("POST", "/api/super/say", map[string]any{"text": tc.text, "re": prompt.ID, "answer": tc.answer, "pick": tc.pick})
		if rec.Code != 200 {
			t.Fatal(rec.Body.String())
		}
		tr := sp.st.Triggers[len(sp.st.Triggers)-1]
		entry, _ := sp.entryLocked(tr.Ref)
		if entry == nil || entry.Answer != tc.answer || !strings.HasPrefix(tr.Text, "[In reply to ") {
			t.Fatalf("unexpected delivery %+v %+v", entry, tr)
		}
		_, q, _, ok := sp.deliveryResolvedScopeContext([]*Trigger{tr}, nil)
		if !ok || q != tc.want {
			t.Fatalf("%+v query=%q", tc, q)
		}
	}
}

func TestRecallStartupFiles(t *testing.T) {
	sp, _, _ := newProjectScopeTestEnv(t)
	for i, rel := range []string{"instructions.md", "messages.md", "notes/index.md", "tasks/open.md"} {
		word := fmt.Sprintf("aurora%d", i)
		writeTestMemNote(t, sp, rel, "# "+word+"\n"+word)
		if b, m := sp.BuildAutoRecallBlock("", "", word); b != "" || m != nil {
			t.Fatalf("%s recalled: %s", rel, b)
		}
	}
	if _, err := sp.db.Exec("DROP TABLE search_fts"); err != nil {
		t.Fatal(err)
	}
	if got := sp.recallMemoryByKeywords(extractRecallKeywords("quasar"), "", false, "", 500); len(got) != 0 {
		t.Fatal(got)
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
