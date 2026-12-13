package collie

import (
	"encoding/json"
	"reflect"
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
	contribute := func(node, source, body string) {
		exec(`INSERT INTO kb_links(from_id,to_id,relation,state,updated_at) VALUES(?,?,?,?,?)`,
			node, source, kbDerivedLinkRelation, kbLinkActive, now)
		exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES(?,?,?,?)`, node, source, "h", body)
	}
	object("topic-a", kbKindTopic, "发布", kbObjectActive, now, 0)
	object("topic-empty", kbKindTopic, "空主题", kbObjectActive, now-10, 0)
	object("topic-gone", kbKindTopic, "已删", kbObjectTrashed, now, 0)
	object("chat-new", kbKindChat, "新群", kbObjectActive, now, 0)
	object("chat-old", kbKindChat, "旧群", kbObjectActive, now-100, 0)
	object("chat-expired", kbKindChat, "过期群", kbObjectActive, now, now-1)
	object("project-x", kbKindProject, "项目", kbObjectActive, now, 0)
	contribute("topic-a", "chat-new", "# 发布\n\n## 流程\n- 【做法】先发灰度（新理由） · 2026-12-12\n")
	contribute("topic-a", "chat-old", "# 发布\n\n## 流程\n- 【做法】先发灰度（旧理由）\n- 【避坑】别周五发\n")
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
	if first.Text != "先发灰度" || first.Why != "新理由" || first.When != "2026-12-12" || first.Kind != "practice" ||
		!reflect.DeepEqual(first.Path, []string{"流程"}) || len(first.Sources) != 2 ||
		first.Sources[0].ID != "chat-new" || first.Sources[1].ID != "chat-old" || first.ID == "" {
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
