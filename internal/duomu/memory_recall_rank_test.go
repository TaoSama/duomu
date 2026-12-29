package duomu

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func fixedRecallEnv(t *testing.T) (*Super, time.Time) {
	t.Helper()
	sp, _, _ := newProjectScopeTestEnv(t)
	now := time.Date(2031, 12, 28, 0, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time { return now }
	return sp, now
}

func TestRecallLateTermsAndEvidence(t *testing.T) {
	var prose strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&prose, "分析不同数据来源%c，", rune('一'+i))
	}
	q := extractRecallKeywords(prose.String() + "星云采样，orion-x.md 昨天")
	words := map[string]bool{}
	for _, term := range q.terms {
		words[term.word] = true
	}
	if !words["orion-x"] || !words["星云采样"] || words["昨天"] || len(q.terms) > recallKeywordLimit {
		t.Fatal(q)
	}
	sp, _ := fixedRecallEnv(t)
	writeTestMemNote(t, sp, "notes/prism.md", "# 光谱仪器\n星轨 nebular 推荐 实现 功能")
	for _, query := range []string{"光谱仪器如何操作", "推荐 实现 功能", "nebula", "星轨", "是不是有点", "昨天 12-25", ""} {
		if b, _ := sp.BuildAutoRecallBlock("", "", query); b != "" {
			t.Fatalf("%s: %s", query, b)
		}
	}
	if _, m := sp.BuildAutoRecallBlock("", "", "光谱 星轨"); m == nil {
		t.Fatal("independent topics missed")
	}
}

func TestRecallTemporalSelection(t *testing.T) {
	sp, now := fixedRecallEnv(t)
	// Three documents (two headings plus one body mention) fit the 2% limit.
	for i := 0; i < 150; i++ {
		writeTestMemNote(t, sp, fmt.Sprintf("notes/filler%d.md", i), "# Commonplace\nordinary")
	}
	const recent = "tasks/done/new.md"
	const old = "tasks/done/old.md"
	writeTestMemNote(t, sp, old, "# heliograph\n2020-03-04\ncalibration")
	writeTestMemNote(t, sp, "notes/ambient.md", "# ambient\n2031-12-27\nheliograph")
	check := func(query, want string) {
		t.Helper()
		block, m := sp.BuildAutoRecallBlock("", "", query)
		if want == "" {
			if m != nil {
				t.Fatalf("%s unexpected %s", query, block)
			}
			return
		}
		if m == nil || len(m.Hits) != 1 || m.Hits[0].Path != want || !strings.Contains(block, "20") {
			t.Fatalf("%s want %s got %s", query, want, block)
		}
	}
	check("昨天 heliograph", old)
	check("上周 heliograph", old)
	check("昨天 irrelevant", "")
	check("commonplace", "")
	writeTestMemNote(t, sp, recent, "# heliograph\n2031-12-25\noptics")
	check("昨天 heliograph", recent)
	check("12-25 heliograph", recent)
	check("2020-03-04 heliograph", old)
	check("heliograph", "")
	check("之前 heliograph", "")
	check("上次 heliograph", "")
	check("06-01 heliograph", "")
	writeTestMemNote(t, sp, recent, "# heliograph\n2031-12-12\noptics")
	check("上周 heliograph", recent)
	check("昨天 heliograph", "")
	writeTestMemNote(t, sp, old, "# heliograph\n2031-12-11\noptics")
	check("上周 heliograph", "")
	if got := sp.recallDocumentTime(old, "2020-03-04", now.UnixMilli(), now); got.Year() != 2020 {
		t.Fatalf("refreshed mtime won: %v", got)
	}
	if got := sp.recallDocumentTime(old, "no date", now.UnixMilli(), now); !got.Equal(now) {
		t.Fatal(got)
	}
	sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: "t42", At: now.AddDate(-1, 0, 0)})
	if got := sp.recallDocumentTime(old, "see #t42", now.UnixMilli(), now); got.Year() != 2030 {
		t.Fatal(got)
	}
}

func TestRecallAgeAndScope(t *testing.T) {
	sp, now := fixedRecallEnv(t)
	writeTestMemNote(t, sp, "tasks/done/past.md", "# journal\n2019-01-01\nquartz beacon")
	writeTestMemNote(t, sp, "notes/evergreen.md", "# records\n2019-01-01\ncarbon mirror")
	if b, _ := sp.BuildAutoRecallBlock("", "", "quartz beacon"); b != "" {
		t.Fatal(b)
	}
	_, m := sp.BuildAutoRecallBlock("", "", "carbon mirror")
	if m == nil {
		t.Fatal("long-lived knowledge missed")
	}
	sp.routerRecall.record("t7", &routerRecallAttempt{Order: 1, Meta: m, Confirmed: true}, now)
	if b, _ := sp.BuildAutoRecallBlock("", "", "carbon mirror"); b != "" {
		t.Fatal("repeated", b)
	}
	if b, _ := sp.BuildAutoRecallBlock("topic:second", "", "carbon mirror"); b == "" {
		t.Fatal("suppressed another scope")
	}
	sp.nowFn = func() time.Time { return now.Add(recallRepeatWindow + time.Second) }
	if b, _ := sp.BuildAutoRecallBlock("", "", "carbon mirror"); b == "" {
		t.Fatal("suppression did not expire")
	}
}

func TestRecallReranksBeforeCap(t *testing.T) {
	sp, _ := fixedRecallEnv(t)
	for _, name := range []string{"orion", "corona", "draco"} {
		writeTestMemNote(t, sp, "notes/"+name+".md", "# log\n"+name)
	}
	if _, m := sp.BuildAutoRecallBlock("", "", "orion corona draco"); m == nil || len(m.Hits) != 2 {
		t.Fatal(m)
	}
	// A named archive must outrank body-only hits even when presented last.
	candidates := []recallCandidate{
		{hit: AutoRecallHit{Path: "notes/a.md"}, score: 7, anchor: "ice", body: "ice"},
		{hit: AutoRecallHit{Path: "notes/b.md"}, score: 6, anchor: "ice", body: "ice"},
		{hit: AutoRecallHit{Path: "tasks/done/c.md"}, score: 13, entity: "polar", anchor: "polar", body: "polar"},
	}
	hits := sp.selectRecall(recallQuery{}, candidates, 500)
	if len(hits) != 1 || hits[0].Path != "tasks/done/c.md" {
		t.Fatal(hits)
	}
}

func TestRecallDirectRepeatAndTaskClock(t *testing.T) {
	sp, now := fixedRecallEnv(t)
	writeTestMemNote(t, sp, "notes/aurora.md", "# aurora\nsecurity")
	_, m := sp.BuildAutoRecallBlock("project:aurora", "aurora", "aurora")
	if m == nil || m.Mode != "direct" {
		t.Fatal(m)
	}
	sp.routerRecall.record("t8", &routerRecallAttempt{Order: 1, Meta: m, Confirmed: true}, now)
	if b, _ := sp.BuildAutoRecallBlock("project:aurora", "aurora", "aurora"); b != "" {
		t.Fatal("repeated direct note", b)
	}
	sp.st.TaskFollowups = map[string]*TaskFollowup{"tasks/observation.md": {ClosedAt: now.AddDate(-3, 0, 0)}}
	if at := sp.recallDocumentTime("tasks/done/observation.md", "2031-12-27", now.UnixMilli(), now); at.Year() != 2028 {
		t.Fatal(at)
	}
}
