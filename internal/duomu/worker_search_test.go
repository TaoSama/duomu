package duomu

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSuperSearchWorkerTasks(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	created := now.Add(-48 * time.Hour)
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "other-machine", Name: "verify-orders", Title: "同名 Worker", Machine: "other", Session: "session-a", Kind: "claude", Ended: now},
		{ID: "correct-history", Name: "verify-orders", Title: "分页验收", Machine: "node-a", Session: "session-a", Kind: "claude", Ended: now},
		{ID: "previous-run", Name: "current", Title: "同名旧任务", Session: "previous-session", Kind: "codex", Ended: now},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
	titles.Lock()
	oldTitles := titles.by[""]
	titles.by[""] = &titleCache{m: map[string]paneSession{"pane": {Title: "修复订单分页", Session: "current-session"}}}
	titles.Unlock()
	t.Cleanup(func() {
		titles.Lock()
		titles.by[""] = oldTitles
		titles.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = map[string]*Worker{
		"current":       {Name: "current", Task: strings.Repeat("背景 ", 80) + "订单分页修复 极限页码", PaneID: "pane", Session: "current-session", Kind: "codex", CreatedAt: now, Thread: mainThread, LastReport: "REPORT-SECRET"},
		"verify-orders": {Name: "verify-orders", Task: "订单分页回归", Machine: "node-a", Session: "session-a", Kind: "claude", Ended: true, CreatedAt: created, Thread: mainThread},
		"gone":          {Name: "gone", Task: "订单分页", Session: "missing", Ended: true},
		"external":      {Name: "external", Task: "订单分页", PaneID: "external-pane", Thread: "ext:test"},
		"dedicated":     {Name: "dedicated", Conv: "test:conversation", Task: "订单分页", PaneID: "private-pane", Thread: mainThread},
	}
	sp.st.Entries = []*Entry{{ID: "e1", Role: "user", Thread: mainThread, Text: "请查订单分页", At: now}}
	sp.mu.Unlock()

	read := func(q, more string) SearchResult {
		t.Helper()
		r := call(http.MethodGet, "/api/super/search?q="+url.QueryEscape(q)+more, nil)
		if r.Code != http.StatusOK || strings.Contains(r.Body.String(), "REPORT-SECRET") {
			t.Fatalf("search status=%d body=%s", r.Code, r.Body)
		}
		var got SearchResult
		if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read("订单分页", "&workers=1")
	if got.Total != 1 || len(got.Results) != 1 || got.Results[0].ID != "e1" || len(got.Workers) != 2 {
		t.Fatalf("expected one message and two scoped tasks: %+v", got)
	}
	if live := got.Workers[0]; live.PaneID != "pane" || live.Title != "修复订单分页" || live.HistoryID != "" {
		t.Fatalf("wrong live result: %+v", live)
	}
	if ended := got.Workers[1]; ended.HistoryID != "correct-history" || ended.PaneID != "" {
		t.Fatalf("wrong ended result: %+v", ended)
	}
	if hits := read("VERIFY-ORDERS 分页验收", "&workers=1").Workers; len(hits) != 1 ||
		hits[0].HistoryID != "correct-history" || !strings.Contains(hits[0].Snippet, "verify-orders") {
		t.Fatalf("name and title query: %+v", hits)
	}
	if hits := read("分页修复", "&workers=1").Workers; len(hits) != 1 || !strings.Contains(hits[0].Snippet, "分页修复") || len([]rune(hits[0].Snippet)) > searchSnippetRunes+2 {
		t.Fatalf("query-specific bounded snippet: %+v", hits)
	}
	if hits := read("修复订单分页 极限页码", "&workers=1").Workers; len(hits) != 1 ||
		!strings.Contains(hits[0].Snippet, "极限页码") {
		t.Fatalf("title and late task match: %+v", hits)
	}
	if legacy := read("", "&workers=1"); legacy.Total != 0 || len(legacy.Results) != 0 || len(legacy.Workers) != 1 ||
		legacy.Workers[0].HistoryID != "correct-history" {
		t.Fatalf("legacy empty query without browse=1 should still return only recent openable ended tasks: %+v", legacy)
	}
	browse := read("", "&workers=1&browse=1")
	if len(browse.Results) != 1 || browse.Results[0].ID != "e1" {
		t.Fatalf("browse=1 should return recent main chat messages: %+v", browse)
	}
	if len(browse.Workers) != 2 || browse.Workers[0].PaneID != "pane" || browse.Workers[1].HistoryID != "correct-history" {
		t.Fatalf("browse=1 should list active tasks before archived tasks: %+v", browse.Workers)
	}
	if all := read("进行中", "&workers=1&task_q="); len(all.Workers) != 2 ||
		len([]rune(all.Workers[0].Snippet)) > searchSnippetRunes || all.Workers[0].PaneID != "pane" {
		t.Fatalf("status-only query should search all tasks with bounded snippets: %+v", all.Workers)
	}
	if hits := read("已结束 分页验收", "&workers=1&task_q="+url.QueryEscape("分页验收")).Workers; len(hits) != 1 || hits[0].HistoryID != "correct-history" {
		t.Fatalf("task_q should be independent from the raw message query: %+v", hits)
	}
	for _, more := range []string{"", "&workers=1&thread=ext:test"} {
		if hits := read("订单分页", more).Workers; len(hits) != 0 {
			t.Fatalf("workers requested outside main chat search: %+v", hits)
		}
	}
}

func TestWorkerSearchSnippetWithEmptyBrief(t *testing.T) {
	terms := [][]rune{toLowerRunes("分页")}
	if snippet, ok := workerSearchSnippet("分页检查", "verify-orders", "  ", terms); !ok || snippet != "verify-orders" {
		t.Fatalf("empty task should show its worker name: %q, %v", snippet, ok)
	}
}

func TestSuperSearchBrowseOrdersActiveBeforeNewerEndedAndPagesMessages(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "h-newer", Name: "done-just-now", Title: "刚归档任务", Session: "s-done", Kind: "claude", Ended: now},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
	titles.Lock()
	oldTitles := titles.by[""]
	titles.by[""] = &titleCache{m: map[string]paneSession{"pane-live": {Title: "长跑进行中任务", Session: "s-live"}}}
	titles.Unlock()
	t.Cleanup(func() {
		titles.Lock()
		titles.by[""] = oldTitles
		titles.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = map[string]*Worker{
		"long-running":  {Name: "long-running", Task: "持续进行中的重构任务", PaneID: "pane-live", Session: "s-live", Kind: "codex", CreatedAt: now.Add(-3 * time.Hour), Thread: mainThread},
		"done-just-now": {Name: "done-just-now", Task: "刚结束的巡检", Session: "s-done", Kind: "claude", Ended: true, CreatedAt: now.Add(-10 * time.Minute), Thread: mainThread},
	}
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "第一条主对话", At: now.Add(-3 * time.Minute)},
		{ID: "e2", Role: "event", Thread: mainThread, Text: "系统事件不应出现", At: now.Add(-2 * time.Minute)},
		{ID: "e3", Role: "collie", Thread: "ext:other", Text: "外部线程不应出现", At: now.Add(-90 * time.Second)},
		{ID: "e4", Role: "collie", Thread: mainThread, Text: "**最新回复** 内容", At: now.Add(-1 * time.Minute)},
	}
	sp.mu.Unlock()

	get := func(raw string) SearchResult {
		t.Helper()
		r := call(http.MethodGet, "/api/super/search?"+raw, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET /api/super/search?%s = %d: %s", raw, r.Code, r.Body.String())
		}
		var out SearchResult
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	page1 := get("q=&workers=1&browse=1&limit=1")
	if len(page1.Results) != 1 || page1.Results[0].ID != "e4" || !page1.HasMore || page1.NextCursor == "" {
		t.Fatalf("browse page1 = %+v, want e4 with hasMore", page1)
	}
	if strings.Contains(page1.Results[0].Snippet, "**") || !strings.Contains(page1.Results[0].Snippet, "最新回复") {
		t.Fatalf("browse snippet should be cleaned plain text: %q", page1.Results[0].Snippet)
	}
	if len(page1.Workers) != 2 || page1.Workers[0].PaneID != "pane-live" || page1.Workers[1].HistoryID != "h-newer" {
		t.Fatalf("browse must order live workers before newer archived workers: %+v", page1.Workers)
	}

	page2 := get("q=&workers=1&browse=1&limit=1&cursor=" + url.QueryEscape(page1.NextCursor))
	if len(page2.Results) != 1 || page2.Results[0].ID != "e1" || page2.HasMore {
		t.Fatalf("browse page2 = %+v, want e1 with hasMore=false", page2)
	}
}

func TestBrowseChatUsesEntriesThreadIndexWithoutTempBTree(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	// Flush persisted entries into SQLite and keep a newer unflushed entry plus a
	// removed overlay in memory to verify index-backed pagination + memory merge.
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "最旧主对话", At: now.Add(-5 * time.Minute)},
		{ID: "e2", Role: "collie", Thread: "", Text: "旧空线程主对话", At: now.Add(-4 * time.Minute)},
		{ID: "e3", Role: "user", Thread: mainThread, Text: "会被内存删除的消息", At: now.Add(-3 * time.Minute)},
		{ID: "e4", Role: "event", Thread: mainThread, Text: "事件跳过", At: now.Add(-2 * time.Minute)},
	}
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e3", Role: "user", Thread: mainThread, Text: "会被内存删除的消息", Removed: true, At: now.Add(-3 * time.Minute)},
		{ID: "e5", Role: "collie", Thread: mainThread, Text: "未落盘最新回复", At: now.Add(-1 * time.Minute)},
	}
	sp.mu.Unlock()

	rows, err := sp.db.Query("EXPLAIN QUERY PLAN "+browseEntriesThreadSQL, mainThread, int64(1<<62), 10)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	defer rows.Close()
	var plans []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, detail)
	}
	joined := strings.Join(plans, "\n")
	if !strings.Contains(joined, "entries_search_thread_n") || strings.Contains(joined, "TEMP B-TREE") || strings.Contains(joined, "SCAN ") {
		t.Fatalf("browse query must use partial index entries_search_thread_n without temp B-tree or scan:\n%s", joined)
	}

	p1, err := sp.BrowseChat(mainThread, 2, "")
	if err != nil {
		t.Fatalf("BrowseChat page1: %v", err)
	}
	if len(p1.Results) != 2 || p1.Results[0].ID != "e5" || p1.Results[1].ID != "e2" || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("BrowseChat page1 = %+v, want [e5 e2] with hasMore", p1)
	}
	p2, err := sp.BrowseChat(mainThread, 2, p1.NextCursor)
	if err != nil {
		t.Fatalf("BrowseChat page2: %v", err)
	}
	if len(p2.Results) != 1 || p2.Results[0].ID != "e1" || p2.HasMore {
		t.Fatalf("BrowseChat page2 = %+v, want [e1] with hasMore=false", p2)
	}
}

func TestBrowseChatSparseEventHeavyThreadUsesPartialIndex(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now().UnixMilli()
	const eventCount = 100000
	eventJSON := `{"id":"e0","role":"event","thread":"chat:main","text":"系统事件"}`
	if _, err := sp.db.Exec(`
		WITH RECURSIVE cnt(x) AS (
			SELECT 3
			UNION ALL
			SELECT x + 1 FROM cnt WHERE x < ?
		)
		INSERT INTO entries(id, n, at, thread, data)
		SELECT 'e' || x, x, ? + x, ?, ? FROM cnt`,
		2+eventCount, now, mainThread, eventJSON); err != nil {
		t.Fatal(err)
	}
	var inserted int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM entries WHERE thread = ?`, mainThread).Scan(&inserted); err != nil || inserted != eventCount {
		t.Fatalf("inserted=%d err=%v, want %d", inserted, err, eventCount)
	}

	start := time.Now()
	empty, err := sp.BrowseChat(mainThread, 10, "")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("BrowseChat on 100k event-only thread failed: %v", err)
	}
	if len(empty.Results) != 0 || empty.HasMore {
		t.Fatalf("BrowseChat on event-only thread = %+v, want empty", empty)
	}
	t.Logf("BrowseChat 100k event-only thread: %v", elapsed)
	if elapsed > 100*time.Millisecond {
		t.Fatalf("BrowseChat on 100k event-only thread took %v, want < 100ms (partial index should skip event rows)", elapsed)
	}

	// Add two old chat messages before the 100k events; BrowseChat should still find them in O(log N + K).
	if _, err := sp.db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES
		('e1', 1, ?, ?, '{"id":"e1","role":"user","thread":"chat:main","text":"最早消息"}'),
		('e2', 2, ?, ?, '{"id":"e2","role":"collie","thread":"chat:main","text":"第二条消息"}')`,
		now, mainThread, now+1, mainThread); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	found, err := sp.BrowseChat(mainThread, 10, "")
	elapsed = time.Since(start)
	if err != nil {
		t.Fatalf("BrowseChat with buried chat rows failed: %v", err)
	}
	if len(found.Results) != 2 || found.Results[0].ID != "e2" || found.Results[1].ID != "e1" || found.HasMore {
		t.Fatalf("BrowseChat with buried chat rows = %+v, want [e2 e1]", found)
	}
	t.Logf("BrowseChat 2 buried chat rows under 100k events: %v", elapsed)
	if elapsed > 100*time.Millisecond {
		t.Fatalf("BrowseChat with buried chat rows after 100k events took %v, want < 100ms", elapsed)
	}
}

func TestSuperSearchBrowsePreservesArchivedWithFiftyActiveWorkers(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "h-remote-1", Name: "archived-one", Title: "远端归档任务", Machine: "node-b", Session: "s-arch-1", Kind: "claude", Ended: now.Add(-time.Minute)},
		{ID: "h-remote-2", Name: "archived-two", Title: "远端归档任务二", Machine: "node-b", Session: "s-arch-2", Kind: "claude", Ended: now.Add(-2 * time.Minute)},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = make(map[string]*Worker, 57)
	for i := 0; i < 55; i++ {
		name := "live-worker-" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
		sp.st.Workers[name] = &Worker{
			Name: name, Task: "活跃任务", PaneID: "pane-" + name, Session: "s-" + name,
			Kind: "codex", CreatedAt: now.Add(-time.Duration(i) * time.Second), Thread: mainThread,
		}
	}
	sp.st.Workers["archived-one"] = &Worker{
		Name: "archived-one", Task: "已归档任务一", Machine: "node-b", Session: "s-arch-1",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-time.Hour), Thread: mainThread,
	}
	sp.st.Workers["archived-two"] = &Worker{
		Name: "archived-two", Task: "已归档任务二", Machine: "node-b", Session: "s-arch-2",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-2 * time.Hour), Thread: mainThread,
	}
	sp.mu.Unlock()

	r := call(http.MethodGet, "/api/super/search?q=&workers=1&browse=1", nil)
	if r.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", r.Code, r.Body.String())
	}
	var got SearchResult
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	liveCount, archCount := 0, 0
	for _, w := range got.Workers {
		if w.HistoryID != "" {
			archCount++
		} else {
			liveCount++
		}
	}
	if liveCount == 0 || archCount != 2 {
		t.Fatalf("browse=1 with 55 live workers returned live=%d archived=%d, want live>0 and archived=2", liveCount, archCount)
	}
	if len(got.Workers) > maxSearchLimit {
		t.Fatalf("browse=1 returned %d workers > maxSearchLimit %d", len(got.Workers), maxSearchLimit)
	}
}
