package collie

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestKBTopicContributionRoundTripsTheSummaryRendering(t *testing.T) {
	points := []KBPoint{
		{Kind: "decision", Path: []string{"发布"}, Text: "先发灰度", Why: "降低风险", When: "2026-12-11"},
		{Kind: "practice", Path: []string{"发布"}, Text: "按清单走（含回滚）", Why: "少漏步骤"},
		{Kind: "pitfall", Path: []string{"功能测试", "连通测试"}, Text: "群内@唤起偶发失败", When: "2026-12-10"},
		{Kind: "fact", Path: []string{"功能测试", "连通测试"}, Text: "延迟 2s"},
		{Kind: "question", Path: []string{"排期"}, Text: "何时上线？"},
		// A model may list a point directly under the topic after subtopic points.
		{Kind: "concept", Text: "直属主题的点"},
	}
	body, err := RenderKBTopicSummary(KBSummaryInput{Name: "主题", Groups: kbTopicSummaryGroups(points)})
	if err != nil {
		t.Fatal(err)
	}
	got := parseKBTopicContribution(body)
	for i := range got {
		if len(got[i].Path) == 0 {
			got[i].Path = nil
		}
	}
	// The direct point reads back first, under no subtopic.
	want := append([]KBPoint{points[len(points)-1]}, points[:len(points)-1]...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v\nbody:\n%s", got, want, body)
	}
}

func TestKBMapServesTopicPointsWithTheirArchives(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Now().Unix()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	object := func(id, kind, title, status string, updated, expire int64) {
		exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at,expire_at) VALUES(?,?,?,?,?,?,?)`,
			id, kind, "p/"+id, title, status, updated, expire)
	}
	contribute := func(node, source, body string, points ...KBPoint) {
		stored := ""
		if points != nil {
			raw, err := json.Marshal(points)
			if err != nil {
				t.Fatal(err)
			}
			stored = string(raw)
		}
		exec(`INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES(?,?,?,?,?)`,
			node, source, kbDerivedLinkRelation, kbLinkActive, now)
		exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body,points) VALUES(?,?,?,?,?)`, node, source, "h", body, stored)
	}
	object("topic-a", kbKindTopic, "发布", kbObjectActive, now, 0)
	object("topic-empty", kbKindTopic, "空主题", kbObjectActive, now-10, 0)
	object("topic-gone", kbKindTopic, "已删", kbObjectTrashed, now, 0)
	object("chat-new", kbKindChat, "新群", kbObjectActive, now, 0)
	object("chat-old", kbKindChat, "旧群", kbObjectActive, now-100, 0)
	object("chat-expired", kbKindChat, "过期群", kbObjectActive, now, now-1)
	object("project-x", kbKindProject, "项目", kbObjectActive, now, 0)
	// Structured points merge on their text: the newest reason, the latest day.
	contribute("topic-a", "chat-new", "# 发布\n\n## 流程\n- 【做法】先发灰度（新理由） · 2026-11-01\n",
		KBPoint{Kind: "practice", Path: []string{"流程"}, Text: "先发灰度", Why: "新理由", When: "2026-11-01"})
	contribute("topic-a", "chat-old", "# 发布\n\n## 流程\n- 【做法】先发灰度（旧理由） · 2026-12-01\n- 【避坑】别周五发\n",
		KBPoint{Kind: "practice", Path: []string{"流程"}, Text: "先发灰度", Why: "旧理由", When: "2026-12-01"},
		KBPoint{Kind: "pitfall", Path: []string{"流程"}, Text: "别周五发"})
	contribute("topic-a", "chat-expired", "# 发布\n- 【事实】过期来源的点\n")
	contribute("topic-a", "project-x", "# 发布\n- 【待决】哪天上线\n")
	contribute("topic-gone", "chat-new", "# 已删\n- 【事实】不应出现\n")

	res := call("GET", "/api/kb/map", nil)
	if res.Code != 200 {
		t.Fatalf("map: %d %s", res.Code, res.Body)
	}
	var got struct {
		Topics []kbMapTopic `json:"topics"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Topics) != 2 || got.Topics[0].ID != "topic-a" || got.Topics[1].ID != "topic-empty" || len(got.Topics[1].Points) != 0 {
		t.Fatalf("topics: %+v", got.Topics)
	}
	a := got.Topics[0]
	if len(a.Points) != 3 {
		t.Fatalf("points: %+v", a.Points)
	}
	first := a.Points[0]
	if first.Text != "先发灰度" || first.Why != "新理由" || first.When != "2026-12-01" || first.Kind != "practice" ||
		!reflect.DeepEqual(first.Path, []string{"流程"}) || first.ID == "" ||
		!reflect.DeepEqual(first.Sources, []kbMapSourceRef{{Kind: kbKindChat, ID: "chat-new", Day: "2026-11-01"}, {Kind: kbKindChat, ID: "chat-old", Day: "2026-12-01"}}) {
		t.Fatalf("merged point: %+v", first)
	}
	// Same-age archives tie-break by id: chat-new, project-x, then chat-old.
	if a.Points[1].Kind != "question" || len(a.Points[1].Sources) != 0 || a.Points[1].Path == nil || a.Points[2].Kind != "pitfall" {
		t.Fatalf("other points: %+v", a.Points[1:])
	}
	if !reflect.DeepEqual(a.Links, []kbMapLink{{Kind: kbKindChat, ID: "chat-new", Name: "新群"}, {Kind: kbKindChat, ID: "chat-old", Name: "旧群"}}) {
		t.Fatalf("links: %+v", a.Links)
	}
}

// The map and the topic page's summary read the same window: distinct bodies,
// newest first, ties broken by the body, then every live archive behind them.
func TestKBMapAndSummaryShareTheContributionWindow(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	now := time.Now().Unix()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := sp.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at) VALUES(?,?,?,?,?,?)`,
		"topic-w", kbKindTopic, "p/topic-w", "窗口", kbObjectActive, now)
	contribute := func(source string, updated int64, body string) {
		exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at) VALUES(?,?,?,?,?,?)`,
			source, kbKindChat, "p/"+source, source, kbObjectActive, updated)
		exec(`INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES(?,?,?,?,?)`,
			"topic-w", source, kbDerivedLinkRelation, kbLinkActive, now)
		exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES(?,?,?,?)`, "topic-w", source, "h", body)
	}
	// The newest dozen archives all repeat body A, in the same second; B is older.
	for i := range kbMapContributionsPerTopic {
		contribute(fmt.Sprintf("chat-a%02d", i), now, "# 窗口\n- 【事实】甲")
	}
	contribute("chat-b", now-10, "# 窗口\n- 【事实】乙")
	contribute("chat-c", now-10, "# 窗口\n- 【事实】丙")

	summary, err := sp.s.kbGeneratedSummary("topic-w")
	if err != nil {
		t.Fatal(err)
	}
	res := call("GET", "/api/kb/map", nil)
	var got struct {
		Topics []kbMapTopic `json:"topics"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Topics) != 1 {
		t.Fatalf("map: %v %s", err, res.Body)
	}
	var texts []string
	for _, p := range got.Topics[0].Points {
		texts = append(texts, p.Text)
	}
	// 乙 and 丙 are equally old: the body breaks the tie, 丙 (U+4E19) first.
	if !reflect.DeepEqual(texts, []string{"甲", "丙", "乙"}) || !strings.Contains(summary, "乙") || !strings.Contains(summary, "丙") {
		t.Fatalf("points %v, summary %q", texts, summary)
	}
	if n := len(got.Topics[0].Points[0].Sources); n != kbMapContributionsPerTopic || len(got.Topics[0].Links) != kbMapContributionsPerTopic+2 {
		t.Fatalf("sources %d, links %d", n, len(got.Topics[0].Links))
	}
}

// A text ending in a parenthesis and a reason render alike. New contributions
// keep their points, and old renderings never merge on a guessed text.
func TestKBMapKeepsParenthesizedTextsApart(t *testing.T) {
	sp, call := newKBTestEnv(t)
	startKBEngine(t, sp)
	source := &kbObject{ID: "chat-p", Kind: kbKindChat, Path: "p/chat-p", Title: "群", InputHash: "h"}
	if _, err := sp.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at,input_hash) VALUES(?,?,?,?,?,?,?)`,
		source.ID, source.Kind, source.Path, source.Title, kbObjectActive, time.Now().Unix(), source.InputHash); err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"points":[
		{"topic":"平台","kind":"fact","path":["客户端"],"text":"支持（安卓）"},
		{"topic":"平台","kind":"fact","path":["客户端"],"text":"支持（苹果）"},
		{"topic":"平台","kind":"fact","path":["客户端"],"text":"支持","why":"苹果"},
		{"topic":"平台","kind":"fact","path":["客户端"],"text":"兼容","why":"旧版"},
		{"topic":"平台","kind":"decision","text":"发布 · 2026-12-01","when":"2026-12-02"}]}`
	if err := sp.kb.ingest.applyTopics(t.Context(), tx, source, json.RawMessage(raw)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// An older contribution with only its rendering: the same two lines.
	var node string
	if err := sp.db.QueryRow(`SELECT node_id FROM kb_generated WHERE source_id=?`, source.ID).Scan(&node); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,status,updated_at) VALUES('chat-old','chat','p/chat-old','旧群','active',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES(?,?,?,?,0)`,
		node, "chat-old", kbDerivedLinkRelation, kbLinkActive); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES(?,?,?,?)`,
		node, "chat-old", "h", "# 平台\n\n## 客户端\n- 【事实】支持（安卓）\n- 【事实】支持（苹果）\n- 【事实】支持（鸿蒙）\n- 【事实】兼容（旧版）\n"); err != nil {
		t.Fatal(err)
	}
	res := call("GET", "/api/kb/map", nil)
	var got struct {
		Topics []kbMapTopic `json:"topics"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || len(got.Topics) != 1 {
		t.Fatalf("map: %v %s", err, res.Body)
	}
	type row struct {
		Text, Why, When string
		Sources         int
	}
	var rows []row
	for _, p := range got.Topics[0].Points {
		rows = append(rows, row{p.Text, p.Why, p.When, len(p.Sources)})
	}
	// Each old line joins the new points written the same way (支持（苹果）
	// reads as both the text and the text with its reason), never merging on
	// the guessed text 支持; the newer contribution's reading wins.
	want := []row{
		{"发布 · 2026-12-01", "", "2026-12-02", 1},
		{"支持（安卓）", "", "", 2}, {"支持（苹果）", "", "", 2}, {"支持", "苹果", "", 1}, {"兼容", "旧版", "", 2},
		{"支持", "鸿蒙", "", 1},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("points:\n got %+v\nwant %+v", rows, want)
	}
}
