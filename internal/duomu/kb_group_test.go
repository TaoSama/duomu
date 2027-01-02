package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/google/uuid"
)

func TestKBGroupMention(t *testing.T) {
	for _, tc := range []struct {
		word, text string
		want       bool
	}{
		{"X 计划", "X计划例会", true},
		{"X 计划", "关于ｘ　计划的进展", true},
		{"X 计划", "x-计划", true},
		{"X 计划", "X「计划」", true},
		{"X 计划", "X\u200b计划", true},
		{"X 计划", "test X 计划", true},
		{"X 计划", "计划X 上线", true},
		{"X 计划", "计划 X", true},
		{"X 计划", "AAX 计划", false},
		{"X 计划", "计划 XML 文档", false},
		{"X 计划", "XY 测试", false},
		{"周年庆", "周 年庆活动", true},
		{"周年庆", "每年庆祝", false},
		{"Foo Bar", "foobar v2", true},
		{"Foo Bar", "FOO_BAR", true},
		{"Foo Bar", "foobars", false},
		{"R&D 计划", "R&D 计划", true},
		{"示例：计划", "示例/计划", true},
		{"示例Ⅱ计划", "示例Ⅱ计划", true},
		{"示例计划", "先看示例。计划另说", false},
	} {
		policy, err := newKBGroupPolicy([]kbGroupBlock{{Text: tc.word, Mention: true}})
		if err != nil {
			t.Fatal(err)
		}
		if got := policy.withhold(&kbGroupUnit{kbGroupResult: kbGroupResult{Text: tc.text}}) != ""; got != tc.want {
			t.Errorf("%q in %q = %t, want %t", tc.word, tc.text, got, tc.want)
		}
	}
}

func TestKBGroupPolicyChecksEveryField(t *testing.T) {
	policy, err := newKBGroupPolicy([]kbGroupBlock{{Text: "X 计划", Mention: true}, {Text: "飞书"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		unit kbGroupUnit
		want bool
	}{
		"clean":               {kbGroupUnit{kbGroupResult: kbGroupResult{Title: "压测", Text: "飞书消息已接通"}, kbGroupOrigin: kbGroupOrigin{names: []string{"飞书扩展"}}}, false},
		"title":               {kbGroupUnit{kbGroupResult: kbGroupResult{Title: "X计划排期"}}, true},
		"text":                {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "支持 X 计划"}}, true},
		"alias, group, owner": {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{names: []string{"压测", "支持X计划"}}}, true},
		"exact name":          {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{names: []string{"飞 书"}}}, true},
		"origin":              {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{trouble: kbGroupPrivateChat}}, true},
		"quote":               {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "@甲 看下"}}, true},
		"quote below a path":  {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "结论 / 部署\n@甲 看下"}}, true},
		"archive line":        {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "- [2026-01-02 10:00] 甲: 看下"}}, true},
		"confidential name":   {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{names: []string{"周会群", "【保密】周会群"}}}, true},
		"address in the link": {kbGroupUnit{kbGroupResult: kbGroupResult{URL: "http://10.1.2.3/a"}}, true},
		"password":            {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "密码是 abcd1234"}}, true},
		"machine address":     {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "登录 10.1.2.3 看日志"}}, true},
		"address with port":   {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "连 203.0.113.5:8080"}}, true},
		"version":             {kbGroupUnit{kbGroupResult: kbGroupResult{Text: "16.3.0.1 已推送"}}, false},
	} {
		if got := policy.withhold(&tc.unit); (got != "") != tc.want {
			t.Errorf("%s: withhold = %q, want withheld %t", name, got, tc.want)
		}
	}
}

func TestKBGroupLineByID(t *testing.T) {
	const chat = "7000000000000000001"
	policy, err := newKBGroupPolicy([]kbGroupBlock{
		{Text: chat + " 旧群名"}, {Text: "https://example.feishu.cn/docx/DocTokenExample01?from=x 旧标题"}, {Text: "2026 年计划"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		unit kbGroupUnit
		want bool
	}{
		"the chat, renamed":     {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{ids: []string{"other", kbGroupChatKey(chat)}, names: []string{"新群名"}}}, true},
		"another chat":          {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{ids: []string{kbGroupChatKey(chat + "0")}, names: []string{"旧群名"}}}, false},
		"the document, renamed": {kbGroupUnit{kbGroupResult: kbGroupResult{Title: "新标题", URL: "https://other.feishu.cn/wiki/DocTokenExample01#a"}}, true},
		"another document":      {kbGroupUnit{kbGroupResult: kbGroupResult{Title: "旧标题", URL: "https://example.feishu.cn/docx/DocTokenExample02"}}, false},
		"a name with a number":  {kbGroupUnit{kbGroupOrigin: kbGroupOrigin{names: []string{"2026年计划"}}}, true},
	} {
		if got := policy.withhold(&tc.unit); (got != "") != tc.want {
			t.Errorf("%s: withhold = %q, want withheld %t", name, got, tc.want)
		}
	}
}

func TestKBGroupNamelessGroups(t *testing.T) {
	for title, want := range map[string]bool{
		"张三, 李四, 王五, 赵六等15人": true, "张三, 李四": true, "Zhang San, 李四等5人": true,
		"周会群": false, "压测, 联调和发布": false, "15人小组": false, "告警、演练群": false,
	} {
		if got := kbGroupNamelessRe.MatchString(title); got != want {
			t.Errorf("%q nameless = %t", title, got)
		}
	}
}

func TestKBGroupSettingsNeedAList(t *testing.T) {
	sp, call := newKBTestEnv(t)
	post := func(body any) int { return call("POST", "/api/super/kb/group", body).Code }
	if code := post(kbGroupSettings{Enabled: true}); code != http.StatusUnprocessableEntity {
		t.Errorf("enabling without a list = %d, want 422", code)
	}
	if code := post(kbGroupSettings{Block: []kbGroupBlock{{Text: "A", Mention: true}}}); code != http.StatusUnprocessableEntity {
		t.Errorf("a single letter = %d, want 422", code)
	}
	in := kbGroupSettings{Block: []kbGroupBlock{{Text: " 甲项目 ", Mention: true}, {Text: "甲项目", Mention: true}, {Text: ""}}}
	if code := post(in); code != http.StatusOK {
		t.Fatalf("save = %d", code)
	}
	if code := post(in); code != http.StatusConflict {
		t.Errorf("saving over a newer version = %d, want 409", code)
	}
	cfg, err := sp.kbGroupSettings()
	if err != nil || cfg.Enabled || len(cfg.Block) != 1 || cfg.Block[0].Text != "甲项目" {
		t.Errorf("stored = %+v, %v", cfg, err)
	}
}

// kbGroupRig is a knowledge base with one entry per kind of origin, and an
// assistant that answers another person's request.
type kbGroupRig struct {
	*testing.T
	sp     *Super
	mux    *http.ServeMux
	worker *Worker
	token  string
	during *func() // runs while the asker's department is looked up
}

const (
	kbGroupTestChat    = "ext:larkx:chat_example"
	kbGroupTestInsider = "u1"
)

func newKBGroupRig(t *testing.T) kbGroupRig {
	t.Helper()
	during := func() {}
	sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		during()
		var q extproto.InboxLarkActionRequest
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err
		}
		return extproto.InboxLarkActionResult{InDepartment: method == extproto.MInboxLarkAction &&
			q.Action == "asker_in_department" && slices.Equal(q.UserIDs, []string{kbGroupTestInsider})}, nil
	})
	h.store.convs["larkx:chat_example"] = &InboxConv{Named: true, Name: "示例群", ID: "larkx:chat_example", Ext: larkxID, Chat: "chat_example", Kind: "group"}
	storeAskerDepartments(t, sp.db, askerDepartmentsKey, "1001")
	engine, err := newKBEngine(sp)
	if err != nil {
		t.Fatal(err)
	}
	sp.kb = engine
	startKBEngine(t, sp)
	sp.s.kbRoutes(mux)
	r := kbGroupRig{T: t, sp: sp, mux: mux, during: &during, worker: &Worker{
		Name: "helper", PaneID: "helper:p1", Thread: kbGroupTestChat, Conv: "larkx:chat_example",
		Restricted: true, InstanceID: uuid.NewString(), CreatedAt: time.Now(), ConvTrigger: "ask",
	}}
	sp.mu.Lock()
	sp.st.Workers[r.worker.Name] = r.worker
	sp.mu.Unlock()
	env, err := sp.workerProcessEnv(r.worker, true)
	if err != nil {
		t.Fatal(err)
	}
	r.token = env[callerTokenEnv]
	r.ask(larkRequest{Actor: larkMember, OtherTrigger: true, Sender: kbGroupTestInsider})
	r.exec(`INSERT INTO kv(k,v) VALUES(?,?)`, kbGroupSettingsKey, `{"enabled":true,"version":1,"block":`+kbGroupTestList+`]}`)

	r.chat("open", "group", "周会群")
	r.chat("dm", "dm", "同事甲")
	r.chat("secret", "group", "【保密】周会群")
	r.chat("a", "group", "X计划周会")
	r.chat("unknown", "", "没有类型的会话")
	r.chat("nameless", "group", "张三, 李四等5人")
	return r
}

func (r kbGroupRig) exec(query string, args ...any) {
	r.Helper()
	if _, err := r.sp.db.Exec(query, args...); err != nil {
		r.Fatal(err)
	}
}

// ask replaces the request the assistant is answering.
func (r kbGroupRig) ask(q larkRequest) {
	r.sp.mu.Lock()
	defer r.sp.mu.Unlock()
	r.sp.st.Triggers = []*Trigger{{ID: "ask", At: time.Now(), Source: "ext:" + larkxID, Thread: kbGroupTestChat, From: "同事乙", LarkRequest: &q}}
}

func kbGroupChatID(name string) string { return "ext-larkx-larkx-" + name }

func (r kbGroupRig) chat(name, kind, title string) {
	r.Helper()
	id := kbGroupChatID(name)
	r.conv(name, kind, title, title != "")
	seedKBNode(r.T, r.sp, id, kbKindChat, title)
	var path string
	if err := r.sp.db.QueryRow(`SELECT path FROM kb_objects WHERE object_id=?`, id).Scan(&path); err != nil {
		r.Fatal(err)
	}
	if err := r.sp.kb.store.writeText(path, "- [2026-01-02 10:00] 甲: 压测这事我先说两句，别往外传"); err != nil {
		r.Fatal(err)
	}
	r.exec(`INSERT INTO kb_provenance(object_id,source,ref,first_seen_at,last_seen_at) VALUES(?,'ext:larkx',?,1,1)`, id, "larkx:"+name)
	r.exec(`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,created_at) VALUES(?,'ext:larkx',?,json_object('ChatKind',?),'done',1)`, name, "larkx:"+name, kind)
}

// conv files the conversation in the inbox; named tells whether the app itself
// gave it that name.
func (r kbGroupRig) conv(name, kind, title string, named bool) {
	c := &InboxConv{ID: "larkx:" + name, Ext: larkxID, Chat: name, Name: title, Named: named, Kind: kind}
	st := r.sp.s.currentExt().store
	st.mu.Lock()
	defer st.mu.Unlock()
	st.convs[c.ID] = c
}

func (r kbGroupRig) project(id, title string, lines ...[2]string) {
	r.Helper()
	seedKBNode(r.T, r.sp, id, kbKindProject, title)
	for _, line := range lines {
		r.exec(`INSERT INTO kb_project_log(project_id,source_id,entry_text,created_at) VALUES(?,?,?,1)`, id, line[0], line[1])
	}
}

// mark allows every entry as the model would.
func (r kbGroupRig) mark(reason string) {
	r.Helper()
	cfg, err := r.sp.kbGroupSettings()
	if err != nil {
		r.Fatal(err)
	}
	policy, err := newKBGroupPolicy(cfg.Block)
	if err != nil {
		r.Fatal(err)
	}
	units, err := kbGroupUnits(r.Context(), r.sp.db, time.Now(), policy, func(ref string) string { return r.sp.s.currentExt().kbGroupNames()[ref] })
	if err != nil {
		r.Fatal(err)
	}
	for _, u := range units {
		r.exec(`INSERT OR REPLACE INTO kb_group_marks(ref,digest,reason,marked_at) VALUES(?,?,?,1)`, u.ref, u.digest(policy), reason)
	}
}

func (r kbGroupRig) get(path, token string) (int, string) {
	r.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (r kbGroupRig) search(query string) string {
	r.Helper()
	code, body := r.get(kbGroupSearchPath+"?q="+url.QueryEscape(query), r.token)
	if code != http.StatusOK {
		r.Fatalf("search = %d %s", code, body)
	}
	return body
}

func (r kbGroupRig) lastLog() (summary, raw string) {
	r.Helper()
	if err := r.sp.db.QueryRow(`SELECT summary,json_extract(detail_json,'$.raw') FROM activity_logs WHERE kind=? ORDER BY rowid DESC`, kbGroupLogKind).Scan(&summary, &raw); err != nil {
		r.Fatal(err)
	}
	return summary, raw
}

func TestKBGroupSearchFollowsOrigins(t *testing.T) {
	r := newKBGroupRig(t)
	open := kbGroupChatID("open")
	r.project("clean", "压测", [2]string{open, "压测甲通过"})
	r.project("mixed", "压测二期", [2]string{open, "压测乙通过"}, [2]string{kbGroupChatID("dm"), "压测私下说的"})
	r.project("hidden", "不给的项目", [2]string{open, "压测丙通过"})
	r.project("others", "压测杂项",
		[2]string{kbGroupChatID("secret"), "压测保密的"}, [2]string{kbGroupChatID("a"), "压测丁通过"},
		[2]string{kbGroupChatID("unknown"), "压测不明的"}, [2]string{kbGroupChatID("nameless"), "压测没名字的"}, [2]string{open, "X 计划的压测"}, [2]string{open, "压测密码是 abcd1234"},
		[2]string{open, "压测这事我先说两句"})
	seedKBNode(t, r.sp, "topic", kbKindTopic, "压测经验")
	for i, source := range []string{"clean", "mixed", "hidden", open} {
		r.exec(`INSERT INTO kb_topic_points(topic_id,point_id,kind,text,sources_json,created_at,updated_at) VALUES('topic',?,'fact',?,?,1,1)`,
			fmt.Sprint(i), "压测要点来自"+source, fmt.Sprintf(`[{"kind":"any","id":%q}]`, source))
	}
	r.mark("")
	var reply struct{ Results []kbGroupResult }
	if err := json.Unmarshal([]byte(r.search("压测")), &reply); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, result := range reply.Results {
		got[result.Text] = true
	}
	want := []string{"压测甲通过", "压测乙通过", "压测要点来自clean", "压测要点来自" + open}
	for _, text := range want {
		if !got[text] {
			t.Errorf("%q is missing", text)
		}
	}
	if len(got) != len(want) {
		t.Errorf("results = %v, want only %v", got, want)
	}
	summary, raw := r.lastLog()
	if !strings.Contains(summary, "同事乙") || !strings.Contains(summary, "给了 4 条") {
		t.Errorf("summary = %q", summary)
	}
	for _, reason := range []string{kbGroupPrivateChat, kbGroupSecretName, kbGroupUnknownOrigin, kbGroupNameless, kbGroupQuoted, kbGroupListed, kbGroupSecret} {
		if !strings.Contains(raw, reason) {
			t.Errorf("the log does not tell %q:\n%s", reason, raw)
		}
	}
	for _, private := range []string{"X 计划", "不给的项目", "压测杂项", "私下说的", "abcd1234", "杂项"} {
		if strings.Contains(summary+raw, private) {
			t.Errorf("the log repeats %q, which was withheld:\n%s", private, raw)
		}
	}
}

// Whatever the reason for giving nothing, the assistant reads the same words.
func TestKBGroupSearchFailsClosed(t *testing.T) {
	set := func(v string) func(kbGroupRig) {
		return func(r kbGroupRig) { r.exec(`UPDATE kv SET v=? WHERE k=?`, v, kbGroupSettingsKey) }
	}
	asks := func(q larkRequest) func(kbGroupRig) { return func(r kbGroupRig) { r.ask(q) } }
	nothing := ""
	for _, tc := range []struct {
		name, query string
		change      func(kbGroupRig)
		given       bool
	}{
		{name: "allowed", given: true},
		{name: "no match", query: "没人写过这件事"},
		{name: "empty query", query: " "},
		{name: "no list of departments", change: func(r kbGroupRig) { r.exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsKey) }},
		{name: "no mark yet", change: func(r kbGroupRig) { r.exec(`DELETE FROM kb_group_marks`) }},
		{name: "model withheld it", change: func(r kbGroupRig) { r.mark("对人的评价") }},
		{name: "marks unreadable", change: func(r kbGroupRig) { r.exec(`DROP TABLE kb_group_marks`) }},
		{name: "text changed since the mark", change: func(r kbGroupRig) { r.exec(`UPDATE kb_project_log SET entry_text='压测甲改了'`) }},
		{name: "list changed since the mark", change: set(`{"enabled":true,"block":[{"text":"新词语","mention":true}]}`)},
		{name: "switched off", change: set(`{"enabled":false,"block":[{"text":"X 计划","mention":true},{"text":"不给的项目"}]}`)},
		{name: "no list", change: set(`{"enabled":true,"block":[]}`)},
		{name: "broken settings", change: set(`{`)},
		{name: "never set up", change: func(r kbGroupRig) { r.exec(`DELETE FROM kv WHERE k=?`, kbGroupSettingsKey) }},
		{name: "knowledge base off", change: func(r kbGroupRig) { r.sp.kb.stop() }},
		{name: "another department", change: asks(larkRequest{Actor: larkMember, OtherTrigger: true, Sender: "u2"})},
		{name: "unknown sender", change: asks(larkRequest{Actor: larkUnknown, OtherTrigger: true, Sender: kbGroupTestInsider})},
		{name: "not by the word for others", change: asks(larkRequest{Actor: larkMember, Sender: kbGroupTestInsider})},
		{name: "department unknown", change: func(r kbGroupRig) {
			r.sp.s.currentExt().mu.Lock()
			defer r.sp.s.currentExt().mu.Unlock()
			delete(r.sp.s.currentExt().runs, larkxID)
		}},
		{name: "a comment in a document", change: asks(larkRequest{Actor: larkMember, OtherTrigger: true, Sender: kbGroupTestInsider, Doc: &larkDocReplyRoute{}})},
		{name: "nothing being answered", change: func(r kbGroupRig) { r.worker.ConvTrigger = "" }},
		{name: "log unavailable", change: func(r kbGroupRig) { r.exec(`DROP TABLE activity_logs`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKBGroupRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
			r.mark("")
			if tc.change != nil {
				tc.change(r)
			}
			body := r.search(orStr(tc.query, "压测"))
			if tc.given {
				if !strings.Contains(body, "压测甲通过") {
					t.Errorf("got %s", body)
				}
				return
			}
			if nothing == "" {
				nothing = body
			}
			if strings.HasPrefix(tc.name, "another department") {
				if summary, raw := r.lastLog(); !strings.Contains(summary, "不在可看内部资料的部门") || strings.Contains(raw, "压测") {
					t.Errorf("log = %q %q", summary, raw)
				}
			}
			if body != nothing || !strings.Contains(body, kbGroupNothing) || strings.Contains(body, "压测") {
				t.Errorf("got %s, want %s", body, nothing)
			}
		})
	}
}

// The assistant that may search reaches nothing else of the knowledge base.
func TestKBGroupSearchOpensNothingElse(t *testing.T) {
	r := newKBGroupRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
	r.mark("")
	for _, path := range []string{
		"/api/super/kb/group", "/api/super/kb/group/inspect", "/api/super/kb/settings", "/api/super/kb/search?q=压测", "/api/super/kb/list", "/api/super/kb/show/clean",
		"/api/kb/entries", "/api/kb/entries/clean", "/api/kb/search?q=压测", "/api/super/activity-logs", "/api/kb/group/search?q=压测",
	} {
		if code, body := r.get(path, r.token); code < 400 || strings.Contains(body, "甲通过") {
			t.Errorf("GET %s = %d %s", path, code, body)
		}
	}
	// The master token is not an assistant with a request to answer.
	if _, body := r.get(kbGroupSearchPath+"?q=压测", r.sp.s.token); !strings.Contains(body, kbGroupNothing) {
		t.Errorf("without a request: %s", body)
	}
}

// The list travels with every question, so a change counts at once also when
// another computer holds the knowledge base.
func TestKBGroupSearchOnAnotherComputer(t *testing.T) {
	sp, p, node, m, _ := kbTestPlacement(t)
	if err := p.requestMove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		stepKBPlacement(t, p)
		if v := p.view.Load(); v.Machine == m.ID && v.Stage == kbPlacementReady && v.Status == kbStatusOn {
			break
		}
	}
	node.mu.RLock()
	remote := &Super{s: sp.s, db: node.engine.db, kb: node.engine}
	node.mu.RUnlock()
	sp.s.setExt(&extHost{store: &extStore{convs: map[string]*InboxConv{}}})
	r := kbGroupRig{T: t, sp: remote}
	r.exec(`INSERT INTO kv(k,v) VALUES(?,?)`, kbGroupSettingsKey, `{"block":[{"text":"丙丁","mention":true}]}`)
	r.chat("open", "group", "周会群")
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
	r.mark("")

	groups := sp.s.currentExt().kbGroupNames()
	reply, err := sp.s.kbGroupLookup(t.Context(), kbGroupQuery{Groups: groups, Query: "压测", Block: []kbGroupBlock{{Text: "丙丁", Mention: true}}})
	if err != nil || len(reply.Results) != 1 || reply.Results[0].Text != "压测通过" {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
	reply, err = sp.s.kbGroupLookup(t.Context(), kbGroupQuery{Groups: groups, Query: "压测", Block: []kbGroupBlock{{Text: "丙丁", Mention: true}, {Text: "压测"}}})
	if err != nil || len(reply.Results) != 0 || reply.Withheld[kbGroupListed] != 1 {
		t.Errorf("after adding the name: %+v, %v", reply, err)
	}
	// The checks run where the knowledge base is, with the hub's list.
	saved, err := json.Marshal(kbGroupSettings{Block: []kbGroupBlock{{Text: "丙丁乙", Mention: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := kbPutKV(sp.db, kbGroupSettingsKey, json.RawMessage(saved)); err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, p)
	if block := remote.kb.group.block.Load(); block == nil || len(block.lines) != 1 || block.lines[0].Text != "丙丁乙" {
		t.Errorf("the list on the other computer = %v", block)
	}
	if err := node.pauseEpoch(p.view.Load().Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.s.kbGroupLookup(t.Context(), kbGroupQuery{Groups: groups, Query: "压测", Block: []kbGroupBlock{{Text: "丙丁"}}}); err == nil {
		t.Error("an offline knowledge base must be an error, not an empty answer")
	}
}

func TestKBGroupNoOpSaveDoesNotRelistOrBumpVersion(t *testing.T) {
	r := newKBGroupRig(t)
	call := kbGroupOwnerCall(r)
	_, before := call(http.MethodGet, nil)
	block := []kbGroupBlock{{Text: "不给的项目"}, {Text: "X 计划", Mention: true}} // reordered copy of stored list
	cfg, err := r.sp.kbGroupSettings()
	if err != nil {
		t.Fatal(err)
	}
	r.sp.kb.group.setBlock(cfg.Block, cfg.revision)
	r.sp.kb.group.block.Load().countWithTotals(5, 2, 0)

	code, after := call(http.MethodPost, map[string]any{
		"enabled": true, "version": before["version"], "takeover": before["takeover"], "block": block,
	})
	if code != http.StatusOK {
		t.Fatalf("no-op save = %d %v", code, after)
	}
	if after["version"] != before["version"] {
		t.Errorf("version bumped on no-op save: %v -> %v", before["version"], after["version"])
	}
	if after["allowed"] != float64(5) || after["blocked"] != float64(2) || after["pending"] != float64(0) {
		t.Errorf("counts cleared on no-op save: %v", after)
	}

	// Changing the list while enabled is refused with 409 code=pending; saving with enabled=false bumps version and clears counts.
	changedBlock := append(block, kbGroupBlock{Text: "新屏蔽词", Mention: true})
	code, refused := call(http.MethodPost, map[string]any{
		"enabled": true, "version": before["version"], "takeover": before["takeover"], "block": changedBlock,
	})
	if code != http.StatusConflict || refused["code"] != "pending" {
		t.Errorf("relisted save while enabled = %d %v, want 409 pending", code, refused)
	}
	code, relisted := call(http.MethodPost, map[string]any{
		"enabled": false, "version": before["version"], "takeover": before["takeover"], "block": changedBlock,
	})
	if code != http.StatusOK || relisted["version"] != float64(2) || relisted["pending"] != nil {
		t.Errorf("relisted save = %d %v", code, relisted)
	}
}

func TestKBGroupInspectEndpoint(t *testing.T) {
	r := newKBGroupRig(t)
	open := kbGroupChatID("open")
	r.project("clean", "示例允许项目", [2]string{open, "常规进展更新"})
	r.project("hidden", "不给的项目", [2]string{open, "保密内容不应泄露"})
	r.project("unchecked", "示例待判项目", [2]string{open, "等待小模型检查"})
	// Mark only clean & hidden; leave unchecked unmarked.
	cfg, err := r.sp.kbGroupSettings()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := newKBGroupPolicy(cfg.Block)
	if err != nil {
		t.Fatal(err)
	}
	units, err := kbGroupUnits(r.Context(), r.sp.db, time.Now(), policy, func(ref string) string { return r.sp.s.currentExt().kbGroupNames()[ref] })
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		if u.Title == "示例允许项目" {
			r.exec(`INSERT OR REPLACE INTO kb_group_marks(ref,digest,reason,marked_at) VALUES(?,?,?,1)`, u.ref, u.digest(policy), "")
		}
	}

	// Worker token must be refused.
	if code, _ := r.get("/api/super/kb/group/inspect", r.token); code != http.StatusForbidden {
		t.Errorf("worker inspect = %d, want 403", code)
	}

	// Owner gets full breakdown without raw withheld text.
	code, body := r.get("/api/super/kb/group/inspect", r.sp.s.token)
	if code != http.StatusOK {
		t.Fatalf("owner inspect = %d %s", code, body)
	}
	if strings.Contains(body, "保密内容不应泄露") {
		t.Errorf("inspect leaked withheld text: %s", body)
	}
	var reply kbGroupInspectReply
	if err := json.Unmarshal([]byte(body), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Allowed != 1 || reply.Blocked != 1 || reply.Pending != 1 || len(reply.Items) != 3 {
		t.Errorf("inspect reply = %+v", reply)
	}

	// Filtered query narrows items while still returning totals.
	code, body = r.get("/api/super/kb/group/inspect?q="+url.QueryEscape("待判"), r.sp.s.token)
	if code != http.StatusOK {
		t.Fatalf("filtered inspect = %d %s", code, body)
	}
	reply = kbGroupInspectReply{}
	if err := json.Unmarshal([]byte(body), &reply); err != nil {
		t.Fatal(err)
	}
	if len(reply.Items) != 1 || reply.Items[0].Status != "pending" || reply.Items[0].Title != "示例待判项目" {
		t.Errorf("filtered inspect = %+v", reply)
	}
}
