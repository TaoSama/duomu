package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func topicsTestSuper(t *testing.T) *Super {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	at := time.Date(2026, 12, 6, 9, 30, 0, 0, time.UTC)
	sp.st.Workers = map[string]*Worker{"okr-w": {Name: "okr-w", Kind: "claude", Thread: mainThread, Task: "整理目标", Status: "working", CreatedAt: at}}
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "帮我把话题和目标做出来", At: at},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "好的，派 okr-w 去做", At: at.Add(time.Minute), Re: &Quote{Entry: "e1", Who: "user", Text: "帮我把话题和目标做出来"}},
		{ID: "e3", Role: "event", Thread: mainThread, Text: "派出 okr-w", At: at.Add(2 * time.Minute), Ref: "okr-w", Tone: "spawn"},
		{ID: "e4", Role: "event", Thread: mainThread, Text: "okr-w 回报：完成", At: at.Add(3 * time.Minute), Ref: "okr-w", Tone: "done"},
		{ID: "e5", Role: "collie", Thread: mainThread, Text: "做完了，\n请看", At: at.Add(4 * time.Minute), Options: []string{"好", "再改"}},
		{ID: "e6", Role: "collie", Thread: "t-other", Text: "另一件事", At: at.Add(5 * time.Minute)},
	}
	return sp
}

func topicsTestTriggers() []*Trigger {
	at := time.Date(2026, 12, 6, 9, 40, 0, 0, time.UTC)
	return []*Trigger{
		{ID: "t1", Source: "chat", Thread: mainThread, Text: "继续", At: at, Action: "respond", Ref: "e1"},
		{ID: "t2", Source: "worker", Thread: mainThread, From: "okr-w", Text: "okr-w 回报：完成", At: at, Action: "respond", Ref: "okr-w"},
		{ID: "t3", Source: "webhook:ci", Thread: "t-other", Text: "build ok", At: at, Action: "candidate"},
	}
}

func topicsPromptOutputs(t *testing.T, sp *Super) map[string]string {
	t.Helper()
	out := map[string]string{}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(sp.routerDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, wb := range []bool{false, true} {
		sp.s.ext = &extHost{sets: map[string]ExtSetting{featureWorkbench: {Enabled: wb}}}
		if err := sp.writeRouterFiles(); err != nil {
			t.Fatal(err)
		}
		suffix := map[bool]string{false: "", true: "_wb"}[wb]
		out["router"+suffix+".md"] = readRouterManualAndHelp(t, sp.routerDir(), "topics", "okr", "workbench")
		out["messages"+suffix+".md"] = read(filepath.Join("memory", "messages.md"))
		out["dream"+suffix+".txt"] = sp.renderDreamPrompt(time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC), "/opt/bin/collie")
	}
	sp.s.ext = nil
	legacy := filepath.Join(sp.routerDir(), "memory.md")
	if err := os.WriteFile(legacy, []byte("old memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out["dream_legacy.txt"] = sp.renderDreamPrompt(time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC), "/opt/bin/collie")
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	list := topicsTestTriggers()
	out["delivery_single.txt"] = sp.deliveryPrompt(routerName, "/opt/bin/collie", list[:1], larkDelivery{}, false, 120)
	out["delivery_worker.txt"] = sp.deliveryPrompt(routerName, "/opt/bin/collie", list[1:2], larkDelivery{}, false, 120)
	out["delivery_batch.txt"] = sp.deliveryPrompt(routerName, "/opt/bin/collie", list, larkDelivery{}, false, 120)
	out["delivery_to_worker.txt"] = sp.deliveryPrompt("okr-w", "/opt/bin/collie", list[:1], larkDelivery{}, false, 120)
	return out
}

// giveTopics puts saved topics on the fixture.
func giveTopics(sp *Super) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, e := range sp.st.Entries {
		if e.Thread == mainThread {
			e.Topic = "话题目标"
		}
	}
	sp.st.Workers["okr-w"].Topic = "话题目标"
}

// Prompts always include the topics and goals pieces without any hub toggle.
func TestTopicsPromptsAlwaysIncludeTopicsAndGoals(t *testing.T) {
	sp := topicsTestSuper(t)
	giveTopics(sp)
	now := time.Now()
	sp.mu.Lock()
	for i, e := range sp.st.Entries { // recent, for the active topics line
		e.At = now.Add(time.Duration(i-len(sp.st.Entries)) * time.Minute)
	}
	sp.st.Entries[5].Topic = "另一件事"
	sp.st.Entries[5].Thread = mainThread
	sp.mu.Unlock()
	got := topicsPromptOutputs(t, sp)

	for _, name := range []string{"router.md", "router_wb.md"} {
		if strings.Contains(got[name], "{{") {
			t.Fatalf("%s has a placeholder left", name)
		}
		mustInclude(t, got[name], "reply --topic", "spawn --topic", "memory/okr.md", "（话题：TITLE）", "okr-done.md")
	}

	messages := got["messages.md"]
	mustInclude(t, messages, "[chat:main] [topic: 话题目标] 好的，派 okr-w 去做", "[chat:main] [topic: 另一件事] 另一件事",
		"\nActive topics (last 24h, newest first; reuse verbatim): 另一件事 | 话题目标\n")

	mustInclude(t, got["delivery_single.txt"], "#t1 · chat:main · chat · [topic: 话题目标] · ")
	mustInclude(t, got["delivery_worker.txt"], "#t2 · chat:main · worker · from okr-w · [topic: 话题目标] · ")
	if strings.Count(got["delivery_batch.txt"], "[topic: ") != 2 || strings.Contains(got["delivery_batch.txt"], "t-other · webhook:ci · [topic") {
		t.Fatalf("batch topics:\n%s", got["delivery_batch.txt"])
	}
	if strings.Contains(got["delivery_to_worker.txt"], "[topic:") {
		t.Fatal("a worker's delivery has no topics")
	}

	for name, n := range map[string]string{"dream.txt": "7", "dream_wb.txt": "8"} {
		step := "\n" + strings.ReplaceAll(dreamParts["okr-step"], "{{N}}", n)
		if !strings.Contains(got[name], step+"\n\nThen write") {
			t.Fatalf("%s: goals step %s missing:\n%s", name, n, got[name])
		}
	}
	legacyStep := "\n" + strings.ReplaceAll(dreamParts["okr-step"], "{{N}}", "7")
	if !strings.Contains(got["dream_legacy.txt"], legacyStep) {
		t.Fatalf("legacy dream: goals step missing:\n%s", got["dream_legacy.txt"])
	}
}

func TestSuperTopicReadsMemoryWithoutFlushing(t *testing.T) {
	sp := topicsTestSuper(t)
	sp.mu.Lock()
	entry := sp.addEntryLocked("collie", mainThread, "尚未落库", "", "")
	entry.Topic = "pending"
	entryID := entry.ID
	sp.mu.Unlock()

	res := topicsAPI(t, sp)("GET", "/api/super/topic?name=pending", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "尚未落库") {
		t.Fatalf("memory overlay missing from topic response: %d %s", res.Code, res.Body)
	}
	var persisted int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE id = ?`, entryID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	dirty := sp.dirty
	sp.mu.Unlock()
	if persisted != 0 || !dirty {
		t.Fatalf("read flushed dirty state: persisted=%d dirty=%v", persisted, dirty)
	}
}

func topicsAPI(t *testing.T, sp *Super) func(method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	sp.s.token = "test-tok"
	sp.s.web = fstest.MapFS{}
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	return func(method, path string, body any) *httptest.ResponseRecorder {
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer test-tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
}

// Old persisted SQLite settings with "topics_goals": false load cleanly with
// topics and goals always on, and snapshots still advertise "topics_goals":true
// so already-open pre-upgrade browser tabs keep topics/goals until refreshed.
func TestTopicsLegacyFalseSettingStaysOn(t *testing.T) {
	sp := topicsTestSuper(t)
	giveTopics(sp)
	sp.mu.Lock()
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES('settings','{"router_kind":"claude","worker_kind":"claude","topics_goals":false}') ON CONFLICT(k) DO UPDATE SET v=excluded.v`); err != nil {
		t.Fatal(err)
	}
	sp = reopenRouterHub(t, sp)
	call := topicsAPI(t, sp)

	if strings.Contains(call("GET", "/api/super/settings", nil).Body.String(), `"topics_goals"`) {
		t.Fatal("settings still expose topics_goals after loading legacy false setting")
	}
	if res := call("POST", "/api/super/settings", map[string]any{"settings": map[string]any{"router_kind": "claude", "topics_goals": false}}); res.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", res.Code, res.Body)
	}
	if strings.Contains(call("GET", "/api/super/settings", nil).Body.String(), `"topics_goals"`) {
		t.Fatal("settings still expose topics_goals after legacy POST")
	}
	v := sp.s.superState(context.Background())
	if !v.TopicsGoals || len(v.Topics) == 0 {
		t.Fatalf("snapshot after legacy false upgrade: topics_goals=%v topics=%v", v.TopicsGoals, v.Topics)
	}
	if res := call("GET", "/api/super", nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"topics_goals":true`) {
		t.Fatalf("GET /api/super missing topics_goals:true for pre-upgrade tabs: %d %s", res.Code, res.Body)
	}
	if res := call("GET", "/api/super/topic?name=话题目标", nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "帮我把话题和目标做出来") {
		t.Fatalf("topic read: %d %s", res.Code, res.Body)
	}
	if res := call("GET", "/api/super/memory?area=goals", nil); res.Code != http.StatusOK {
		t.Fatalf("goals read: %d %s", res.Code, res.Body)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	manual := readRouterManualAndHelp(t, sp.routerDir(), "topics", "okr")
	mustInclude(t, manual, "spawn --topic", "memory/okr.md")
	dream := sp.renderDreamPrompt(time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC), "/opt/bin/collie")
	mustInclude(t, dream, "Goals. If memory/okr.md exists")
}

func TestTopicsFollowRepliesWorkersAndQuotes(t *testing.T) {
	sp := topicsTestSuper(t)
	// Collie names a topic answering the human: both are filed under it.
	e, _, err := sp.reply("", "收到", "e1", nil, false, nil, nil, "", "", "  话题\n目标 ")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	human := sp.memEntryLocked("e1").Topic
	sp.mu.Unlock()
	if e.Topic != "话题 目标" || human != "话题 目标" {
		t.Fatalf("reply %q human %q", e.Topic, human)
	}
	// A reply without --topic to a message takes its topic.
	e2, _, _ := sp.reply("", "补充", e.ID, nil, false, nil, nil, "", "", "")
	// The human answering that message too.
	sp.mu.Lock()
	said, _, err := sp.sayLocked("好", e2.ID, "", "")
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if e2.Topic != "话题 目标" || said.Topic != "话题 目标" {
		t.Fatalf("inherited %q / %q", e2.Topic, said.Topic)
	}

	// A worker spawned under a topic: its events carry it, and so does a
	// reply to its report.
	none := ""
	w, started, err := sp.Spawn(SpawnSpec{Kind: "claude", Cwd: "/", Task: "做目标页", Name: "goal-w", Alias: &none, Topic: "目标页"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := sp.Report(context.Background(), "goal-w", "做完了"); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	var spawned, reported *Entry
	for _, x := range sp.st.Entries {
		if x.Ref == "goal-w" && x.Tone == "spawn" {
			spawned = x
		}
		if x.Ref == "goal-w" && x.Tone == "done" {
			reported = x
		}
	}
	report := sp.st.Triggers[len(sp.st.Triggers)-1]
	wTopic := w.Topic
	sp.mu.Unlock()
	if wTopic != "目标页" || spawned == nil || spawned.Topic != "目标页" || reported == nil || reported.Topic != "目标页" {
		t.Fatalf("worker %q spawn %+v report %+v", wTopic, spawned, reported)
	}
	e3, _, _ := sp.reply("", "看过了", report.ID, nil, false, nil, nil, "", "", "")
	if e3.Topic != "目标页" {
		t.Fatalf("reply to a report has topic %q", e3.Topic)
	}
}

func TestTopicsEmptyAndReadAPI(t *testing.T) {
	sp := topicsTestSuper(t)
	call := topicsAPI(t, sp)
	sp.mu.Lock()
	sp.st.Entries, sp.st.Workers = nil, map[string]*Worker{}
	sp.mu.Unlock()
	sp.ensureMemory()
	if b, _ := os.ReadFile(filepath.Join(sp.memDir(), "messages.md")); strings.Contains(string(b), "Active topics") {
		t.Fatal("no topics, yet an active topics line")
	}
	if v := sp.s.superState(context.Background()); !v.TopicsGoals || v.Topics != nil {
		t.Fatalf("empty snapshot: topics_goals=%v topics=%v", v.TopicsGoals, v.Topics)
	}
	res := call("GET", "/api/super/topic?name=无", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"entries":[]`) {
		t.Fatalf("empty topic: %d %s", res.Code, res.Body)
	}
	if res := call("GET", "/api/super/topic", nil); res.Code != http.StatusBadRequest {
		t.Fatalf("no name: %d", res.Code)
	}

	// Saved entries and ones only in memory, oldest first, main chat only.
	sp.reply("", "一", "", nil, false, nil, nil, "", "", "读话题")
	sp.reply("t-side", "旁线", "", nil, false, nil, nil, "", "", "读话题")
	sp.mu.Lock()
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Entries = sp.st.Entries[:0] // trimmed from memory
	sp.mu.Unlock()
	sp.reply("", "二", "", nil, false, nil, nil, "", "", "读话题")
	var got struct{ Entries []Entry }
	res = call("GET", "/api/super/topic?name=读话题", nil)
	if json.Unmarshal(res.Body.Bytes(), &got) != nil || len(got.Entries) != 2 || got.Entries[0].Text != "一" || got.Entries[1].Text != "二" {
		t.Fatalf("topic read: %d %s", res.Code, res.Body)
	}
}

func TestTopicViewsStateAndColors(t *testing.T) {
	sp := topicsTestSuper(t)
	at := time.Now()
	sp.mu.Lock()
	sp.st.Entries = nil
	for i, name := range []string{"甲", "乙", "丙", "丁", "戊", "己", "甲"} {
		sp.st.Entries = append(sp.st.Entries, &Entry{ID: "e" + string(rune('a'+i)), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name})
	}
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: "ex", Role: "collie", Thread: "t-side", Text: "x", At: at, Topic: "旁线"})
	sp.st.Workers["okr-w"].Topic = "乙"
	views := sp.topicViewsLocked([]PendingItem{{ID: "ec"}})
	sp.mu.Unlock()
	if len(views) != 6 {
		t.Fatalf("views: %+v", views)
	}
	byName := map[string]topicView{}
	seenColors := map[int]string{}
	for _, v := range views {
		if v.Color < 1 || v.Color > topicColors {
			t.Fatalf("topic %q color=%d out of 1..%d", v.Name, v.Color, topicColors)
		}
		if prev, dup := seenColors[v.Color]; dup {
			t.Fatalf("topics %q and %q collided on color %d", prev, v.Name, v.Color)
		}
		seenColors[v.Color] = v.Name
		byName[v.Name] = v
	}
	if byName["甲"].Count != 2 {
		t.Fatalf("count: %+v", byName["甲"])
	}
	if byName["乙"].State != topicDoing || byName["乙"].Worker != "okr-w" || byName["丙"].State != topicPending || byName["丁"].State != topicDone {
		t.Fatalf("states: %+v", views)
	}
	if views[0].Name != "丙" || views[1].Name != "乙" {
		t.Fatalf("expected pending then doing first: %+v", views)
	}
}

func TestReplyAndSpawnTopicFlags(t *testing.T) {
	body, err := parseReply([]string{"--topic", "话题", "hi"}, strings.NewReader(""), true)
	if err != nil || body["topic"] != "话题" {
		t.Fatalf("reply --topic: %v %v", body, err)
	}
	body, err = parseReply([]string{"hi"}, strings.NewReader(""), true)
	if _, ok := body["topic"]; err != nil || ok {
		t.Fatalf("reply without --topic sends one: %v", body)
	}
	if cleanTopic(strings.Repeat("长", 40)) != strings.Repeat("长", topicMaxRunes) {
		t.Fatal("topic not capped")
	}
}

// The 目标 tab always reads memory/okr.md and okr-done.md.
func TestGoalsAPIAlwaysEnabled(t *testing.T) {
	sp := topicsTestSuper(t)
	call := topicsAPI(t, sp)
	sp.ensureMemory()
	var got struct{ Files []memFile }
	res := call("GET", "/api/super/memory?area=goals", nil)
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &got) != nil || len(got.Files) != 0 {
		t.Fatalf("no goal files yet: %d %s", res.Code, res.Body)
	}
	os.WriteFile(filepath.Join(sp.memDir(), "okr-done.md"), []byte("## 旧\n- [x] 完成\n"), 0o600)
	os.WriteFile(filepath.Join(sp.memDir(), "okr.md"), []byte("## O1\n- [ ] 目标\n"), 0o600)
	res = call("GET", "/api/super/memory?area=goals", nil)
	if json.Unmarshal(res.Body.Bytes(), &got) != nil || len(got.Files) != 2 || got.Files[0].Name != "okr.md" || got.Files[1].Name != "okr-done.md" || !strings.Contains(got.Files[0].Text, "目标") {
		t.Fatalf("goal files: %s", res.Body)
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("goal files must not be cached")
	}
}

// A topic with an older worker still running and a newer one done is in
// progress, whatever order the workers map gives.
func TestTopicStateWithSeveralWorkers(t *testing.T) {
	sp := topicsTestSuper(t)
	at := time.Now()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Entries = []*Entry{{ID: "e1", Role: "collie", Thread: mainThread, Text: "x", At: at, Topic: "多人"}}
	sp.st.Workers = map[string]*Worker{
		"old": {Name: "old", Status: "working", CreatedAt: at, Topic: "多人"},
		"new": {Name: "new", Status: "done", Ended: true, CreatedAt: at.Add(time.Minute), Topic: "多人"},
	}
	for range 50 {
		v := sp.topicViewsLocked(nil)
		if len(v) != 1 || v[0].State != topicDoing || v[0].Worker != "new" {
			t.Fatalf("views: %+v", v)
		}
	}
}

// A topic read shows memory's copy of an entry: one removed after it was
// saved stays out. It is never cached.
func TestTopicReadUsesMemoryOverSavedCopies(t *testing.T) {
	sp := topicsTestSuper(t)
	call := topicsAPI(t, sp)
	sp.reply("", "留着", "", nil, false, nil, nil, "", "", "撤回")
	gone, _, _ := sp.reply("", "撤掉", "", nil, false, nil, nil, "", "", "撤回")
	sp.flush()
	sp.mu.Lock()
	gone.Removed = true // after the save, before the next one
	sp.mu.Unlock()
	res := call("GET", "/api/super/topic?name=撤回", nil)
	var got struct{ Entries []Entry }
	if json.Unmarshal(res.Body.Bytes(), &got) != nil || len(got.Entries) != 1 || got.Entries[0].Text != "留着" {
		t.Fatalf("removed entry came back: %s", res.Body)
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("topic reads must not be cached")
	}
}

// Goal files: regular files inside memory/ only, bounded, and a read error
// is an error, not an empty file.
func TestGoalFilesStayInsideMemory(t *testing.T) {
	sp := topicsTestSuper(t)
	call := topicsAPI(t, sp)
	sp.ensureMemory()
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("secret"), 0o600)
	if err := os.Symlink(outside, filepath.Join(sp.memDir(), "okr.md")); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(sp.memDir(), "okr-done.md"), 0o700)
	res := call("GET", "/api/super/memory?area=goals", nil)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "secret") || !strings.Contains(res.Body.String(), `"files":[]`) {
		t.Fatalf("a link or directory was read: %d %s", res.Code, res.Body)
	}
	os.Remove(filepath.Join(sp.memDir(), "okr.md"))
	big := "## O1\n" + strings.Repeat("- [ ] x\n", maxGoalBytes/8+100)
	os.WriteFile(filepath.Join(sp.memDir(), "okr.md"), []byte(big), 0o600)
	files, err := sp.goalFiles()
	if err != nil || len(files) != 1 || len(files[0].Text) != maxGoalBytes {
		t.Fatalf("large file: %v %d", err, len(files))
	}
	if os.Geteuid() != 0 { // root reads anything
		os.Chmod(filepath.Join(sp.memDir(), "okr.md"), 0)
		if res := call("GET", "/api/super/memory?area=goals", nil); res.Code == http.StatusOK {
			t.Fatalf("unreadable okr.md: %d %s", res.Code, res.Body)
		}
	}
}

// Renaming a topic records the mapping in SQLite (collapsing chains and
// clearing round-trip self-loops) and exposes it in superView without rewriting
// the human's memory/okr.md file.
func TestOrganizeTopicsRecordsRenameChainAndPersists(t *testing.T) {
	sp := topicsTestSuper(t)
	sp.ensureMemory()
	okrPath := filepath.Join(sp.memDir(), "okr.md")
	origOKR := "## O1\n- [~] **目标**：推进中（话题：旧话题）\n"
	if err := os.WriteFile(okrPath, []byte(origOKR), 0o600); err != nil {
		t.Fatal(err)
	}
	sp.reply("", "进度同步", "", nil, false, nil, nil, "", "", "旧话题")
	sp.flush()

	if _, err := sp.organizeTopics(t.Context(), topicOrganizeRequest{From: "旧话题", To: "中间话题"}); err != nil {
		t.Fatalf("rename 1: %v", err)
	}
	if _, err := sp.organizeTopics(t.Context(), topicOrganizeRequest{From: "中间话题", To: "新话题"}); err != nil {
		t.Fatalf("rename 2: %v", err)
	}
	// Human's okr.md must stay untouched.
	gotOKR, err := os.ReadFile(okrPath)
	if err != nil || string(gotOKR) != origOKR {
		t.Fatalf("okr.md was modified: got %q err=%v", string(gotOKR), err)
	}

	call := topicsAPI(t, sp)
	readRenames := func() map[string]string {
		t.Helper()
		res := call("GET", "/api/super", nil)
		if res.Code != http.StatusOK {
			t.Fatalf("snapshot: %d %s", res.Code, res.Body)
		}
		var snap struct {
			TopicRenames map[string]string `json:"topic_renames"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &snap); err != nil {
			t.Fatalf("unmarshal snapshot: %v", err)
		}
		return snap.TopicRenames
	}

	renames := readRenames()
	if renames["旧话题"] != "新话题" || renames["中间话题"] != "新话题" {
		t.Fatalf("superSnapshot TopicRenames = %+v, want 旧话题/中间话题 -> 新话题", renames)
	}

	// Survives hub restart (reload from SQLite).
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.db.Close() })
	restarted.mu.Lock()
	persisted := restarted.topicRenamesLocked()
	restarted.mu.Unlock()
	if persisted["旧话题"] != "新话题" || persisted["中间话题"] != "新话题" {
		t.Fatalf("after restart TopicRenames = %+v", persisted)
	}

	// Renaming back clears self-loop (旧话题 -> 旧话题 must be dropped).
	if _, err := sp.organizeTopics(t.Context(), topicOrganizeRequest{From: "新话题", To: "旧话题"}); err != nil {
		t.Fatalf("rename back: %v", err)
	}
	renames2 := readRenames()
	if _, selfLoop := renames2["旧话题"]; selfLoop {
		t.Fatalf("expected self-loop for 旧话题 to be removed, got %+v", renames2)
	}
	if renames2["新话题"] != "旧话题" || renames2["中间话题"] != "旧话题" {
		t.Fatalf("after rename back TopicRenames = %+v", renames2)
	}
}
