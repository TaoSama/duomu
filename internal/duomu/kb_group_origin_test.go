package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	kbGroupTestDoc  = "https://example.feishu.cn/docx/DocTokenExample01"
	kbGroupTestList = `[{"text":"X 计划","mention":true},{"text":"不给的项目"}`
)

// results searches and returns what was given, by its text.
func (r kbGroupRig) results(query string) map[string]kbGroupResult {
	r.Helper()
	var reply struct{ Results []kbGroupResult }
	if err := json.Unmarshal([]byte(r.search(query)), &reply); err != nil {
		r.Fatal(err)
	}
	got := map[string]kbGroupResult{}
	for _, result := range reply.Results {
		got[result.Text] = result
	}
	return got
}

func (r kbGroupRig) list(lines string) {
	r.Helper()
	r.exec(`UPDATE kv SET v=? WHERE k=?`, `{"enabled":true,"version":1,"block":`+kbGroupTestList+lines+`]}`, kbGroupSettingsKey)
}

func (r kbGroupRig) doc(id, title, link, note string, chats ...string) {
	r.Helper()
	seedKBNode(r.T, r.sp, id, kbKindDoc, title)
	r.exec(`INSERT INTO kb_items(object_id,item_kind,canonical_url,source,source_chat_id,where_name,item_at,tagged_at) VALUES(?,'docs',?,'ext:larkx',?,'周会群',1,1)`,
		id, link, kbGroupChatID(chats[0]))
	for _, chat := range chats {
		r.link(id, kbGroupChatID(chat), "derived_from")
	}
	r.exec(`INSERT INTO kb_entity_meta(object_id,note) VALUES(?,?) ON CONFLICT(object_id) DO UPDATE SET note=excluded.note`, id, note)
}

func (r kbGroupRig) link(from, to, relation string) {
	r.Helper()
	r.exec(`INSERT INTO kb_links(from_id,to_id,relation,updated_at) VALUES(?,?,?,1)`, from, to, relation)
}

func (r kbGroupRig) topic(id, title string, points map[string][]string) {
	r.Helper()
	seedKBNode(r.T, r.sp, id, kbKindTopic, title)
	for text, sources := range points {
		refs := make([]string, len(sources))
		for i, source := range sources {
			refs[i] = fmt.Sprintf(`{"kind":"any","id":%q}`, source)
		}
		r.exec(`INSERT INTO kb_topic_points(topic_id,point_id,path_json,kind,text,sources_json,created_at,updated_at) VALUES(?,?,'["分组标题"]','fact',?,?,1,1)`,
			id, text, text, "["+strings.Join(refs, ",")+"]")
	}
}

// The inbox calls a chat that has no name after whoever wrote in it.
func TestKBGroupNeedsTheGroupsOwnName(t *testing.T) {
	r := newKBGroupRig(t)
	r.chat("sender", "group", "同事丙")
	r.conv("sender", "group", "同事丙", false)
	r.chat("number", "group", "larkx:number")
	r.conv("number", "group", "", false)
	r.chat("gone", "group", "后来删掉的群")
	r.sp.s.currentExt().store.mu.Lock()
	delete(r.sp.s.currentExt().store.convs, "larkx:gone")
	r.sp.s.currentExt().store.mu.Unlock()
	r.chat("blank", "group", " \u3000")
	r.conv("blank", "group", " \u3000", true)
	r.chat("unseen", "group", "\u200b\u2060")
	r.conv("unseen", "group", "\u200b\u2060", true)
	r.chat("spaced", "group", "周会【保 \u200b密】")
	r.conv("spaced", "group", "周会【保 \u200b密】", true)
	r.chat("renamed", "group", "普通群")
	r.conv("renamed", "group", "普通群（保密）", true)
	for _, chat := range []string{"open", "sender", "number", "gone", "blank", "unseen", "spaced", "renamed"} {
		r.project("p-"+chat, "压测"+chat, [2]string{kbGroupChatID(chat), "压测结论来自" + chat})
	}
	r.mark("")
	if got := r.results("压测"); len(got) != 1 || got["压测结论来自open"].Text == "" {
		t.Errorf("given = %v, want only the group whose name is known", got)
	}
}

func TestInboxKnowsAChatsOwnName(t *testing.T) {
	m := &ExtManifest{ID: larkxID}
	c := inboxConversation(m, incomingMsg{Chat: "c", ChatKind: chatGroup, SenderName: "同事丙"}, nil)
	if c.Name != "同事丙" || c.Named {
		t.Errorf("without a name: %q named %t", c.Name, c.Named)
	}
	c = inboxConversation(m, incomingMsg{Chat: "c", ChatName: "同事丙", SenderName: "同事丙"}, &c)
	if !c.Named {
		t.Error("a name from the app was not told apart")
	}
	for _, name := range []string{"", " \u3000\t"} {
		later := inboxConversation(m, incomingMsg{Chat: "c", ChatName: name, SenderName: "同事丁"}, &c)
		if later.Name != "同事丙" || later.Named {
			t.Errorf("after a message with the name %q: %q named %t", name, later.Name, later.Named)
		}
	}
	r := newKBGroupRig(t)
	r.conv("c", chatGroup, "同事丙", false)
	if got, changed, err := r.sp.s.currentExt().store.backfillConvProfile("larkx:c", "同事丙", ""); err != nil || !changed || !got.Named {
		t.Errorf("backfill = %+v, %t, %v", got, changed, err)
	}
}

// A document on the list is withheld under any link to it, and so is all that
// was made from it.
func TestKBGroupDocumentOnTheList(t *testing.T) {
	setup := func(t *testing.T) kbGroupRig {
		r := newKBGroupRig(t)
		r.doc("doc", "压测方案", kbGroupTestDoc, "压测方案摘要", "open")
		r.doc("other", "压测报告", "https://example.feishu.cn/docx/DocTokenExample02", "压测报告摘要", "open")
		r.project("made", "压测项目", [2]string{kbGroupChatID("open"), "压测进展"}, [2]string{kbGroupChatID("open"), "压测见 " + kbGroupTestDoc})
		r.link("made", "doc", "derived_from")
		r.topic("topic", "压测经验", map[string][]string{
			"压测要点甲": {"doc"}, "压测要点乙": {"made"}, "压测要点丙": {kbGroupChatID("open"), "doc"}, "压测要点丁": {kbGroupChatID("open")}})
		return r
	}
	r := setup(t)
	r.mark("")
	if got := r.results("压测"); len(got) != 8 {
		t.Fatalf("with nothing of it on the list %d are given: %v", len(got), got)
	}
	for _, link := range []string{
		kbGroupTestDoc, "https://other.feishu.cn/space/docx/DocTokenExample01", kbGroupTestDoc + "/edit?from=x#part", "https://example.feishu.cn/wiki/DocTokenExample01 旧标题",
	} {
		t.Run(link, func(t *testing.T) {
			r := setup(t)
			r.list(`,{"text":"` + link + `"}`)
			r.mark("")
			got := r.results("压测")
			for _, text := range []string{"压测报告摘要", "压测进展", "分组标题\n压测要点丁", "压测要点丁"} {
				delete(got, text)
			}
			if len(got) != 0 {
				t.Errorf("given all the same: %v", got)
			}
		})
	}
}

func TestKBGroupRefusesLinesThatWouldWithholdNothing(t *testing.T) {
	r := newKBGroupRig(t)
	call := kbGroupOwnerCall(r)
	for _, tc := range []struct {
		text    string
		mention bool
		code    string
	}{
		{"https://example.com/docx/DocTokenExample01", false, kbGroupLineLink},
		{"https://example.feishu.cn/calendar/DocTokenExample01", false, kbGroupLineLink},
		{"旧标题 " + kbGroupTestDoc, false, kbGroupLineLink},
		{kbGroupTestDoc + "，旧标题", false, kbGroupLineLink},
		{"example.feishu.cn/docx/DocTokenExample01", false, kbGroupLineLink},
		{kbGroupTestDoc, true, kbGroupLineLink},
		{"7000000000000000001，旧群名", false, kbGroupLineChat},
		{"旧群名 7000000000000000001", false, kbGroupLineChat},
		{"7000000000000000001", true, kbGroupLineChat},
		{"……", false, kbGroupLineShort},
		{"甲", true, kbGroupLineShort},
		{strings.Repeat("长", kbGroupBlockRunes+1), false, kbGroupLineLong},
	} {
		code, reply := call(http.MethodPost, kbGroupSettings{Version: 1, Block: []kbGroupBlock{{Text: "好的一行"}, {}, {Text: tc.text, Mention: tc.mention}}})
		if code != http.StatusUnprocessableEntity || reply["code"] != tc.code || reply["line"] != float64(3) {
			t.Errorf("%q = %d %v, want %s in line 3", tc.text, code, reply, tc.code)
		}
		if strings.Contains(fmt.Sprint(reply), tc.text) {
			t.Errorf("the reply repeats the line: %v", reply)
		}
	}
}

func kbGroupOwnerCall(r kbGroupRig) func(method string, body any) (int, map[string]any) {
	return func(method string, body any) (int, map[string]any) {
		r.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			r.Fatal(err)
		}
		if method == http.MethodPost && !bytes.Contains(raw, []byte(`"departments"`)) {
			raw = fmt.Appendf(nil, `%s,"departments":%q}`, bytes.TrimSuffix(raw, []byte("}")), r.departments())
		}
		req := httptest.NewRequest(method, "/api/super/kb/group", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+r.sp.s.token)
		rec := httptest.NewRecorder()
		r.mux.ServeHTTP(rec, req)
		reply := map[string]any{}
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			r.Fatalf("%s: %v", rec.Body, err)
		}
		return rec.Code, reply
	}
}

// departments is what the page gets with the list of departments.
func (r kbGroupRig) departments() string {
	r.Helper()
	view, err := r.sp.s.askerDepartmentsView(r.Context())
	if err != nil {
		r.Fatal(err)
	}
	return view.Digest
}

// Saving the settings vouches for the departments too, so it takes the very
// list that is in force now.
func TestKBGroupSettingsAreSavedWithTheDepartmentsShown(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
	r.mark("")
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	shown := r.departments()
	// The standby has as many departments, confirmed at the same time.
	r.exec(`UPDATE kv SET v=replace(v,'"1001"','"1002"') WHERE k=?`, askerDepartmentsKey)
	r.sp.s.ha = &haManager{role: "primary", cfg: HAConfig{LastTransition: &HATransition{Epoch: 3}}}
	call := kbGroupOwnerCall(r)
	_, view := call(http.MethodGet, nil)
	save := func(departments string) (int, map[string]any) {
		return call(http.MethodPost, map[string]any{"enabled": true, "version": view["version"], "takeover": view["takeover"],
			"departments": departments, "block": []kbGroupBlock{{Text: "X 计划", Mention: true}, {Text: "不给的项目"}}})
	}
	for name, digest := range map[string]string{"not read": "", "another": shown} {
		if code, reply := save(digest); code != http.StatusConflict || reply["code"] != "changed" {
			t.Errorf("departments %s: %d %v", name, code, reply)
		}
		if got := r.results("压测"); len(got) != 0 {
			t.Errorf("departments %s: given %v", name, got)
		}
	}
	if code, reply := save(r.departments()); code != http.StatusOK || reply["departments"] != nil {
		t.Errorf("the ones in force: %d %v", code, reply)
	}
}

// One bad line voids the whole list, and the page says so.
func TestKBGroupDamagedList(t *testing.T) {
	for name, stored := range map[string]string{
		"a line too short":       `[{"text":"X 计划","mention":true},{"text":"甲","mention":true}]`,
		"a line with nothing":    `[{"text":"X 计划","mention":true},{"text":""}]`,
		"a link to nowhere":      `[{"text":"X 计划","mention":true},{"text":"https://example.com/a"}]`,
		"a line of no type":      `[{"text":"X 计划","mention":true},{"text":7}]`,
		"a list that is no list": `"X 计划"`,
		"no list at all":         `null`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupCheckRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
			r.mark("")
			r.exec(`UPDATE kv SET v=? WHERE k=?`, `{"enabled":true,"version":4,"block":`+stored+`}`, kbGroupSettingsKey)
			if got := r.results("压测"); len(got) != 0 {
				t.Errorf("given %v", got)
			}
			call := kbGroupOwnerCall(r)
			code, view := call(http.MethodGet, nil)
			if code != http.StatusOK || view["problem"] != kbGroupListDamaged {
				t.Fatalf("the page gets %d %v", code, view)
			}
			code, _ = call(http.MethodPost, map[string]any{"enabled": false, "version": view["version"], "block": []kbGroupBlock{{Text: "X 计划", Mention: true}, {Text: "不给的项目"}}})
			if _, view = call(http.MethodGet, nil); code != http.StatusOK || view["problem"] != nil {
				t.Errorf("after saving: %d %v", code, view)
			}
			if err := r.check(); err != nil {
				t.Fatal(err)
			}
			if code, reply := call(http.MethodPost, map[string]any{"enabled": true, "version": view["version"], "block": view["block"]}); code != http.StatusOK {
				t.Fatalf("after recount: %d %v", code, reply)
			}
			if got := r.results("压测"); len(got) != 1 {
				t.Errorf("after saving given %v", got)
			}
		})
	}
}

// A hub that took over can have an older list than the owner saved last.
func TestKBGroupWaitsForTheOwnerAfterATakeover(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
	r.mark("")
	call := kbGroupOwnerCall(r)
	block := []kbGroupBlock{{Text: "X 计划", Mention: true}, {Text: "不给的项目"}}
	for i, epoch := range []uint64{3, 4} { // over to the standby and back
		if got := r.results("压测"); len(got) != 1 {
			t.Fatalf("before the switch: %v", got)
		}
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		_, before := call(http.MethodGet, nil)
		r.sp.s.ha = &haManager{role: "primary", cfg: HAConfig{LastTransition: &HATransition{Epoch: epoch, Action: "promote", Stage: "committed"}}}
		if got := r.results("压测"); len(got) != 0 {
			t.Errorf("switch %d: a list that may be old was used: %v", i, got)
		}
		_, view := call(http.MethodGet, nil)
		if view["problem"] != kbGroupTakeover {
			t.Errorf("switch %d: the page gets %v", i, view)
		}
		if code, reply := call(http.MethodPost, map[string]any{"enabled": true, "version": before["version"], "takeover": before["takeover"], "block": block}); code != http.StatusConflict || reply["code"] != "changed" {
			t.Errorf("switch %d: a page from before it saved: %d %v", i, code, reply)
		}
		if code, _ := call(http.MethodPost, map[string]any{"enabled": true, "version": view["version"], "takeover": view["takeover"], "block": block}); code != http.StatusOK {
			t.Fatalf("switch %d: save = %d", i, code)
		}
	}
	if got := r.results("压测"); len(got) != 1 {
		t.Errorf("after the owner looked: %v", got)
	}
	r.exec(`DELETE FROM kv WHERE k=?`, kbGroupSettingsKey)
	if _, view := call(http.MethodGet, nil); view["problem"] != nil {
		t.Errorf("there is nothing to check before the first list: %v", view)
	}
}

// Nothing in the document itself names the project it was filed under.
func TestKBGroupDocumentOfAnExcludedProject(t *testing.T) {
	for name, change := range map[string]func(kbGroupRig){
		"by its name":  func(r kbGroupRig) { r.exec(`UPDATE kb_objects SET title='不给的项目' WHERE object_id='p'`) },
		"by a mention": func(r kbGroupRig) { r.exec(`UPDATE kb_objects SET title='X计划二期' WHERE object_id='p'`) },
		"by an alias": func(r kbGroupRig) {
			r.exec(`INSERT INTO kb_entity_meta(object_id,aliases_json) VALUES('p','["不给的项目"]') ON CONFLICT(object_id) DO UPDATE SET aliases_json=excluded.aliases_json`)
		},
		"by one merged in": func(r kbGroupRig) {
			r.project("old", "不给的项目")
			r.exec(`UPDATE kb_objects SET status='trashed' WHERE object_id='old'`)
			r.exec(`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,created_at) VALUES('m','project','p','old','',1)`)
		},
	} {
		for _, direction := range [][2]string{{"doc", "p"}, {"p", "doc"}} {
			t.Run(name+" from "+direction[0], func(t *testing.T) {
				r := newKBGroupRig(t)
				r.doc("doc", "压测方案", kbGroupTestDoc, "压测方案摘要", "open")
				r.project("p", "普通项目")
				r.link(direction[0], direction[1], kbLinkItem)
				r.topic("topic", "压测经验", map[string][]string{"压测要点": {"doc"}})
				r.mark("")
				if got := r.results("压测"); len(got) != 2 {
					t.Fatalf("before: %v", got)
				}
				change(r)
				r.mark("")
				if got := r.results("压测"); len(got) != 0 {
					t.Errorf("given %v", got)
				}
			})
		}
	}
}

// The name of a project or topic can come from any conversation it was built
// from, a direct chat included.
func TestKBGroupNamesOnlyFromWhatMayBeGiven(t *testing.T) {
	r := newKBGroupRig(t)
	open, dm := kbGroupChatID("open"), kbGroupChatID("dm")
	r.project("mixed", "鲸鱼", [2]string{open, "压测进展公开"}, [2]string{dm, "压测私下说的"})
	r.project("clean", "群里起的名字", [2]string{open, "压测进展二"})
	r.topic("t-mixed", "海豚", map[string][]string{"压测要点公开": {open}, "压测要点私下": {dm}})
	r.topic("t-clean", "群里起的主题", map[string][]string{"压测要点二": {open}})
	r.topic("t-listed", "名单里来的主题", map[string][]string{"压测要点三": {open}, "压测要点四": {"hidden"}})
	r.project("hidden", "不给的项目", [2]string{open, "压测进展三"})
	// What only once went into them counts too.
	r.topic("t-before", "早先的主题", map[string][]string{"压测要点五": {open}})
	r.project("before", "早先的项目", [2]string{open, "压测进展四"})
	r.exec(`INSERT INTO kb_generated(node_id,source_id,input_hash,body) VALUES('t-before',?,'',''),('before',?,'','')`, dm, dm)
	r.mark("")
	got := r.results("压测")
	want := map[string]string{"压测进展公开": "", "压测进展二": "群里起的名字", "压测要点公开": "", "分组标题\n压测要点二": "群里起的主题", "压测要点三": "", "压测要点五": "", "压测进展四": ""}
	for text, title := range want {
		if given, ok := got[text]; !ok || given.Title != title {
			t.Errorf("%q: given %t under %q, want %q", text, ok, given.Title, title)
		}
	}
	if len(got) != len(want) {
		t.Errorf("given %v", got)
	}
	for _, query := range []string{"鲸鱼", "海豚"} {
		if got := r.results(query); len(got) != 0 {
			t.Errorf("a name that isn't given can be searched for: %q finds %v", query, got)
		}
	}
	if _, raw := r.lastLog(); strings.ContainsAny(raw, "鲸豚私") {
		t.Errorf("the log has it: %s", raw)
	}
}

// Without a summary there is nothing that could be a quotation.
func TestKBGroupDocumentWithoutSummary(t *testing.T) {
	r := newKBGroupRig(t)
	r.doc("doc", "压测方案", kbGroupTestDoc, "", "open")
	r.doc("hidden", "压测X计划", "https://example.feishu.cn/docx/DocTokenExample02", "", "open")
	r.mark("")
	got := r.results("压测")
	if len(got) != 1 || got[""].Title != "压测方案" || got[""].URL != kbGroupTestDoc {
		t.Errorf("given %v, want the title and link of the one", got)
	}
}

// Merging keeps the older conversation's number only on its own archive.
func TestKBGroupMergedArchives(t *testing.T) {
	for merged, change := range map[string]func(kbGroupRig){
		"dm":     func(kbGroupRig) {},
		"secret": func(kbGroupRig) {},
		"second": func(r kbGroupRig) { r.list(`,{"text":"7000000000000000002"}`) },
	} {
		t.Run(merged, func(t *testing.T) {
			r := newKBGroupRig(t)
			r.chat("7000000000000000002", "group", "另一个群")
			r.project("p", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
			if merged == "second" {
				merged = "7000000000000000002"
			}
			r.exec(`UPDATE kb_objects SET status='trashed' WHERE object_id=?`, kbGroupChatID(merged))
			r.exec(`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,created_at) VALUES('m','chat',?,?,'',1)`, kbGroupChatID("open"), kbGroupChatID(merged))
			change(r)
			r.mark("")
			if got := r.results("压测"); len(got) != 0 {
				t.Errorf("given %v", got)
			}
		})
	}
}

// What was found under one state of things doesn't go out under another.
func TestKBGroupSearchChecksAgainBeforeItAnswers(t *testing.T) {
	member := larkRequest{Actor: larkMember, OtherTrigger: true, Sender: kbGroupTestInsider}
	for name, change := range map[string]func(kbGroupRig){
		"switched off": func(r kbGroupRig) {
			r.exec(`UPDATE kv SET v=json_set(v,'$.enabled',json('false'),'$.version',2) WHERE k=?`, kbGroupSettingsKey)
		},
		"a line was added": func(r kbGroupRig) {
			r.exec(`UPDATE kv SET v=json_set(v,'$.block[#]',json('{"text":"压测"}'),'$.version',2) WHERE k=?`, kbGroupSettingsKey)
		},
		"the list broke":          func(r kbGroupRig) { r.exec(`UPDATE kv SET v='{' WHERE k=?`, kbGroupSettingsKey) },
		"departments changed":     func(r kbGroupRig) { r.exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsKey) },
		"departments broke":       func(r kbGroupRig) { r.exec(`UPDATE kv SET v='{' WHERE k=?`, askerDepartmentsKey) },
		"the group was renamed":   func(r kbGroupRig) { r.conv("open", chatGroup, "【保密】周会群", true) },
		"the group lost its name": func(r kbGroupRig) { r.conv("open", chatGroup, "周会群", false) },
		"another request": func(r kbGroupRig) {
			r.ask(member)
			r.sp.mu.Lock()
			defer r.sp.mu.Unlock()
			r.sp.st.Triggers[0].ID, r.worker.ConvTrigger = "ask2", "ask2"
		},
		"the assistant ended": func(r kbGroupRig) {
			r.sp.mu.Lock()
			defer r.sp.mu.Unlock()
			r.worker.Ended = true
		},
		"the hub changed": func(r kbGroupRig) {
			r.sp.s.ha = &haManager{role: "primary", cfg: HAConfig{LastTransition: &HATransition{Epoch: 3}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
			r.mark("")
			changed := false
			*r.during = func() { changed = true; change(r) }
			if body := r.search("压测"); !changed || strings.Contains(body, "压测") {
				t.Errorf("changed during the search %t, got %s", changed, body)
			}
			if summary, raw := r.lastLog(); strings.Contains(raw, "压测") || strings.Contains(summary, "给了") {
				t.Errorf("log = %q %q", summary, raw)
			}
		})
	}
}

// The same request can search again; what let it through the first time has to
// hold every time.
func TestKBGroupChecksTheDepartmentsEveryTime(t *testing.T) {
	r := newKBGroupRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测甲通过"})
	r.mark("")
	asked := 0
	*r.during = func() { asked++ }
	good, err := kbKVString(r.sp.db, askerDepartmentsKey)
	if err != nil {
		t.Fatal(err)
	}
	given := func(step string, want, wantAsked int) {
		t.Helper()
		if got := r.results("压测"); len(got) != want || asked != wantAsked {
			t.Errorf("%s: given %v, asked %d times", step, got, asked)
		}
	}
	given("first", 1, 1)
	given("again", 1, 1)
	r.exec(`UPDATE kv SET v='{' WHERE k=?`, askerDepartmentsKey)
	given("damaged", 0, 1)
	r.exec(`UPDATE kv SET v=json_set(?,'$.departments',json('[]')) WHERE k=?`, good, askerDepartmentsKey)
	given("empty", 0, 1)
	r.exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsKey)
	given("gone", 0, 1)
	storeAskerDepartments(t, r.sp.db, askerDepartmentsKey, "1002")
	given("another list", 1, 2)
	r.exec(`UPDATE kv SET v=json_set(v,'$.takeover',3) WHERE k=?`, kbGroupSettingsKey)
	r.sp.s.ha = &haManager{role: "primary", cfg: HAConfig{LastTransition: &HATransition{Epoch: 3}}}
	given("after a takeover", 1, 3)
}

// A document that isn't given isn't linked to either.
func TestKBGroupLinksToDocumentsThatAreNotGiven(t *testing.T) {
	const second = "https://example.feishu.cn/docx/DocTokenExample02"
	for name, tc := range map[string]struct {
		change func(kbGroupRig)
		want   []string
	}{
		"both given":          {func(kbGroupRig) {}, []string{"压测公开进展", "压测见 " + kbGroupTestDoc, "压测见 " + second, "压测方案摘要", "压测报告摘要"}},
		"confidential group":  {func(r kbGroupRig) { r.link("doc", kbGroupChatID("secret"), "derived_from") }, []string{"压测公开进展", "压测见 " + second, "压测报告摘要"}},
		"title on the list":   {func(r kbGroupRig) { r.exec(`UPDATE kb_objects SET title='X计划方案' WHERE object_id='doc'`) }, []string{"压测公开进展", "压测见 " + second, "压测报告摘要"}},
		"hidden by the owner": {func(r kbGroupRig) { r.exec(`UPDATE kb_objects SET status='trashed' WHERE object_id='doc'`) }, []string{"压测公开进展", "压测见 " + second, "压测报告摘要"}},
		"one links to another": {func(r kbGroupRig) {
			r.link("doc", kbGroupChatID("secret"), "derived_from")
			r.exec(`UPDATE kb_entity_meta SET note=? WHERE object_id='other'`, "压测报告，方案见 "+kbGroupTestDoc)
		}, []string{"压测公开进展"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupRig(t)
			open := kbGroupChatID("open")
			r.doc("doc", "压测方案", kbGroupTestDoc, "压测方案摘要", "open")
			r.doc("other", "压测报告", second, "压测报告摘要", "open")
			r.project("p", "压测", [2]string{open, "压测公开进展"}, [2]string{open, "压测见 " + kbGroupTestDoc}, [2]string{open, "压测见 " + second})
			tc.change(r)
			r.mark("")
			got := r.results("压测")
			for _, text := range tc.want {
				if _, ok := got[text]; !ok {
					t.Errorf("%q is missing", text)
				}
				delete(got, text)
			}
			if len(got) != 0 {
				t.Errorf("given all the same: %v", got)
			}
		})
	}
	// The same document is filed once for each host it was linked under.
	for _, order := range [][]string{{"example", "other"}, {"other", "example"}} {
		for _, why := range []string{"secret", "trashed"} {
			t.Run(fmt.Sprintf("filed twice, %s, %v", why, order), func(t *testing.T) {
				r := newKBGroupRig(t)
				for _, host := range order {
					r.doc(host, "压测方案", strings.Replace(kbGroupTestDoc, "example", host, 1), "压测方案摘要", "open")
				}
				if why == "trashed" {
					r.exec(`UPDATE kb_objects SET status='trashed' WHERE object_id='other'`)
				} else {
					r.link("other", kbGroupChatID("secret"), "derived_from")
				}
				r.project("p", "压测", [2]string{kbGroupChatID("open"), "压测见 " + kbGroupTestDoc})
				r.mark("")
				if got := r.results("压测"); len(got) != 0 {
					t.Errorf("given %v", got)
				}
			})
		}
	}
	t.Run("a chain", func(t *testing.T) {
		r := newKBGroupRig(t)
		link := func(i int) string { return fmt.Sprintf("https://example.feishu.cn/docx/DocTokenChain%03d", i) }
		const last = 12
		for i := range last + 1 {
			r.doc(fmt.Sprintf("d%02d", i), "压测报告", link(i), "压测见 "+link(i+1), "open")
		}
		r.link(fmt.Sprintf("d%02d", last), kbGroupChatID("secret"), "derived_from")
		r.mark("")
		if got := r.results("压测"); len(got) != 0 {
			t.Errorf("given %v", got)
		}
	})
	t.Run("not checked yet", func(t *testing.T) {
		r := newKBGroupRig(t)
		r.project("p", "压测", [2]string{kbGroupChatID("open"), "压测见 " + kbGroupTestDoc})
		r.mark("")
		r.doc("doc", "压测方案", kbGroupTestDoc, "压测方案摘要", "open")
		if got := r.results("压测"); len(got) != 0 {
			t.Errorf("given %v", got)
		}
	})
}

// The checks that read the conversations count for the links as well.
func TestKBGroupLinksToDocumentsRefusedByTheirConversation(t *testing.T) {
	const said = "压测这事我先说两句" // in every conversation of the rig
	for name, tc := range map[string]struct {
		from, note, reason string
		change             func(kbGroupRig)
	}{
		"quoted from the same group": {"open", said, kbGroupQuoted, func(kbGroupRig) {}},
		"another group's conversation is gone": {"second", "压测方案摘要", kbGroupUnreadable, func(r kbGroupRig) {
			r.exec(`UPDATE kb_objects SET path='chats/gone.md' WHERE object_id=?`, kbGroupChatID("second"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupRig(t)
			r.chat("second", "group", "另一个群")
			open := kbGroupChatID("open")
			r.doc("doc", "压测方案", kbGroupTestDoc, tc.note, tc.from)
			// Links to the document only by way of another one.
			r.doc("other", "压测报告", "https://example.feishu.cn/docx/DocTokenExample02", "压测报告，方案见 "+kbGroupTestDoc, "open")
			r.project("p", "压测", [2]string{open, "压测公开进展"}, [2]string{open, "压测整理好的进展见 " + kbGroupTestDoc},
				[2]string{open, "压测报告见 https://example.feishu.cn/docx/DocTokenExample02"})
			r.topic("t", "压测经验", map[string][]string{"压测要点见 " + kbGroupTestDoc: {open}})
			tc.change(r)
			r.mark("")
			body := r.search("压测")
			if !strings.Contains(body, "压测公开进展") {
				t.Errorf("the line without a link is missing: %s", body)
			}
			for _, hidden := range []string{"DocTokenExample", tc.note, "整理好的进展", "压测要点", "压测报告"} {
				if strings.Contains(body, hidden) {
					t.Errorf("%q is given: %s", hidden, body)
				}
			}
			if _, raw := r.lastLog(); !strings.Contains(raw, tc.reason) {
				t.Errorf("the log does not tell %q:\n%s", tc.reason, raw)
			}
		})
	}
}

// The heading and the reason next to a quotation don't make it another text.
func TestKBGroupQuotedPoint(t *testing.T) {
	const said = "压测这事我先说两句"
	r := newKBGroupRig(t)
	open := kbGroupChatID("open")
	r.topic("t", "压测经验", map[string][]string{said: {open}, "压测整理好的要点": {open}, "压测另一个要点": {open}})
	r.exec(`UPDATE kb_topic_points SET why=? WHERE point_id='压测另一个要点'`, said)
	r.mark("")
	body := r.search("压测")
	if !strings.Contains(body, "压测整理好的要点") || strings.Contains(body, said) {
		t.Errorf("given %s", body)
	}
}

// A title that isn't given can still be what a group itself wrote. That line is
// given if all it comes from may be, and not at all otherwise.
func TestKBGroupWordsOfAWithheldTitle(t *testing.T) {
	r := newKBGroupRig(t)
	open, dm := kbGroupChatID("open"), kbGroupChatID("dm")
	r.topic("t", "鲸鱼", map[string][]string{"鲸鱼公开的要点": {open}, "鲸鱼混来的要点": {open, dm}, "鲸鱼私下的要点": {dm}})
	r.mark("")
	got := r.results("鲸鱼")
	if len(got) != 1 {
		t.Fatalf("given %v, want only the line a group wrote", got)
	}
	for text, result := range got {
		if !strings.Contains(text, "鲸鱼公开的要点") || result.Title != "" {
			t.Errorf("given %q under %q", text, result.Title)
		}
	}
}
