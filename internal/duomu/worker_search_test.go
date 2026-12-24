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

func TestSuperSearchBrowseOrdersByTimeAcrossLiveAndEndedAndPagesMessages(t *testing.T) {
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
	if len(page1.Workers) != 2 || page1.Workers[0].HistoryID != "h-newer" || page1.Workers[1].PaneID != "pane-live" {
		t.Fatalf("browse must order workers purely by timestamp desc (newer archived before older live): %+v", page1.Workers)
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

	rows, err := sp.db.Query("EXPLAIN QUERY PLAN "+browseEntriesThreadSQL, mainThread, int64(1<<62), int64(1<<62), 10)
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
	if !strings.Contains(joined, "entries_search_thread_at_n") || strings.Contains(joined, "TEMP B-TREE") || strings.Contains(joined, "SCAN ") {
		t.Fatalf("browse query must use partial index entries_search_thread_at_n without temp B-tree or scan:\n%s", joined)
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

func TestSuperSearchBrowseMixesLiveAndArchivedByGlobalRecency(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now()
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "h-newest", Name: "archived-newest", Title: "最新归档任务", Machine: "node-b", Session: "s-arch-1", Kind: "claude", Ended: now.Add(-1500 * time.Millisecond)},
		{ID: "h-middle", Name: "archived-middle", Title: "中间归档任务", Machine: "node-b", Session: "s-arch-2", Kind: "claude", Ended: now.Add(-20 * time.Second)},
		{ID: "h-oldest", Name: "archived-oldest", Title: "更早归档任务", Machine: "node-b", Session: "s-arch-3", Kind: "claude", Ended: now.Add(-2 * time.Hour)},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = make(map[string]*Worker, 58)
	for i := 0; i < 55; i++ {
		name := "live-worker-" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
		sp.st.Workers[name] = &Worker{
			Name: name, Task: "活跃任务", PaneID: "pane-" + name, Session: "s-" + name,
			Kind: "codex", CreatedAt: now.Add(-time.Duration(i) * time.Second), Thread: mainThread,
		}
	}
	sp.st.Workers["archived-newest"] = &Worker{
		Name: "archived-newest", Task: "已归档最新", Machine: "node-b", Session: "s-arch-1",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-time.Hour), Thread: mainThread,
	}
	sp.st.Workers["archived-middle"] = &Worker{
		Name: "archived-middle", Task: "已归档中间", Machine: "node-b", Session: "s-arch-2",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-2 * time.Hour), Thread: mainThread,
	}
	sp.st.Workers["archived-oldest"] = &Worker{
		Name: "archived-oldest", Task: "已归档最旧", Machine: "node-b", Session: "s-arch-3",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-3 * time.Hour), Thread: mainThread,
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
	if len(got.Workers) != maxSearchLimit {
		t.Fatalf("browse=1 returned %d workers, want %d", len(got.Workers), maxSearchLimit)
	}
	// Global recency must interleave archived-newest between live-aa (0s)/live-ab (1s) and live-ac (2s),
	// without per-group truncation pushing newer live workers out for 2h-old archived-oldest.
	if got.Workers[0].Name != "live-worker-aa" || got.Workers[1].Name != "live-worker-ab" || got.Workers[2].Name != "archived-newest" {
		t.Fatalf("top 3 workers = [%s, %s, %s], want [live-worker-aa, live-worker-ab, archived-newest]",
			got.Workers[0].Name, got.Workers[1].Name, got.Workers[2].Name)
	}
	for i := 1; i < len(got.Workers); i++ {
		if got.Workers[i].At.After(got.Workers[i-1].At) {
			t.Fatalf("workers not monotonically descending at %d: %v after %v", i, got.Workers[i].At, got.Workers[i-1].At)
		}
		if got.Workers[i].Name == "archived-oldest" {
			t.Fatalf("2h-old archived worker should not displace fresher workers under global time cap")
		}
	}
}

func TestWorkerSearchUsesLatestActivityTimeAndHandlesZeroTimestamps(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().Truncate(time.Second)
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "h-recent-end", Name: "ended-recent", Title: "同步任务回归", Session: "s-end", Kind: "claude", Ended: now.Add(-2 * time.Minute)},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = map[string]*Worker{
		"live-reported": {
			Name: "live-reported", Task: "同步任务回报", PaneID: "pane-rep", Session: "s-rep",
			Kind: "codex", CreatedAt: now.Add(-2 * time.Hour), ReportAt: now.Add(-1 * time.Minute), Thread: mainThread,
		},
		"ended-recent": {
			Name: "ended-recent", Task: "同步任务结束", Session: "s-end",
			Kind: "claude", Ended: true, CreatedAt: now.Add(-4 * time.Hour), Thread: mainThread,
		},
		"live-zero-ts": {
			Name: "live-zero-ts", Task: "同步任务无时间", PaneID: "pane-zero", Session: "s-zero",
			Kind: "codex", Thread: mainThread,
		},
		"tie-b": {
			Name: "tie-b", Task: "同步任务同秒B", PaneID: "pane-tb", Session: "s-tb",
			Kind: "codex", CreatedAt: now.Add(-5 * time.Minute), Thread: mainThread,
		},
		"tie-a": {
			Name: "tie-a", Task: "同步任务同秒A", PaneID: "pane-ta", Session: "s-ta",
			Kind: "codex", CreatedAt: now.Add(-5 * time.Minute), Thread: mainThread,
		},
	}
	sp.mu.Unlock()

	r := call(http.MethodGet, "/api/super/search?q="+url.QueryEscape("同步任务")+"&workers=1", nil)
	if r.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", r.Code, r.Body.String())
	}
	var got SearchResult
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, w := range got.Workers {
		names = append(names, w.Name)
	}
	want := []string{"live-reported", "ended-recent", "tie-a", "tie-b", "live-zero-ts"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("query worker order = %v, want %v (hits=%+v)", names, want, got.Workers)
	}
	if !got.Workers[0].At.Equal(now.Add(-1 * time.Minute)) {
		t.Fatalf("live-reported At = %v, want ReportAt %v", got.Workers[0].At, now.Add(-1*time.Minute))
	}
	if !got.Workers[1].At.Equal(now.Add(-2 * time.Minute)) {
		t.Fatalf("ended-recent At = %v, want Ended %v", got.Workers[1].At, now.Add(-2*time.Minute))
	}
	if !got.Workers[4].At.IsZero() {
		t.Fatalf("live-zero-ts At = %v, want zero time last", got.Workers[4].At)
	}
}

func TestSuperSearchLooseCJKChatPreservesGlobalDescendingTimeAcrossPages(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		// Older entry has much higher BM25 frequency + topic match for loose CJK bigrams "甲乙" / "丙丁",
		// while newer entries match fewer occurrences. Under scope=chat, chronological DESC must win.
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "甲乙 丙丁", Text: "甲乙 甲乙 甲乙 丙丁 丙丁 甲乙 丙丁 旧高相关", At: now.Add(-60 * 24 * time.Hour)},
		{ID: "e2", Role: "user", Thread: mainThread, Text: "甲乙 中间时间消息", At: now.Add(-5 * time.Minute)},
		{ID: "e3", Role: "collie", Thread: mainThread, Text: "丙丁 最新时间消息", At: now.Add(-1 * time.Minute)},
	}
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	fetch := func(cursor string) SearchResult {
		t.Helper()
		u := "/api/super/search?q=" + url.QueryEscape("甲乙丙丁") + "&limit=1"
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		r := call(http.MethodGet, u, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", u, r.Code, r.Body.String())
		}
		var out SearchResult
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	p1 := fetch("")
	if len(p1.Results) != 1 || p1.Results[0].ID != "e3" || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("loose CJK page1 = %+v, want e3 with cursor", p1)
	}
	// Insert a newer matching message between page 1 and page 2: keyset cursor must not duplicate e3 or reverse time.
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: "e4", Role: "user", Thread: mainThread, Text: "甲乙 翻页期间新消息", At: now})
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	p2 := fetch(p1.NextCursor)
	if len(p2.Results) != 1 || p2.Results[0].ID != "e2" || !p2.HasMore || p2.NextCursor == "" {
		t.Fatalf("loose CJK page2 = %+v, want e2 with cursor", p2)
	}
	p3 := fetch(p2.NextCursor)
	if len(p3.Results) != 1 || p3.Results[0].ID != "e1" || p3.HasMore {
		t.Fatalf("loose CJK page3 = %+v, want e1 with hasMore=false", p3)
	}
}

func TestBrowseChatOrdersByTimeDescendingEvenWhenEntryIDsOutOfOrder(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	base := time.Now().UTC().Truncate(time.Second)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "ID最小但时间最新", At: base.Add(-1 * time.Minute)},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "时间最旧", At: base.Add(-5 * time.Minute)},
		{ID: "e3", Role: "user", Thread: mainThread, Text: "同秒最早", At: base.Add(-2 * time.Minute)},
		{ID: "e4", Role: "collie", Thread: mainThread, Text: "同秒500ms", At: base.Add(-2*time.Minute + 500*time.Millisecond)},
		{ID: "e5", Role: "user", Thread: mainThread, Text: "同秒100ms但ID最大", At: base.Add(-2*time.Minute + 100*time.Millisecond)},
	}
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	var got []string
	var times []time.Time
	cursor := ""
	for page := 0; page < 10; page++ {
		res, err := sp.BrowseChat(mainThread, 2, cursor)
		if err != nil {
			t.Fatalf("BrowseChat page %d: %v", page, err)
		}
		for _, hit := range res.Results {
			got = append(got, hit.ID)
			times = append(times, hit.At)
		}
		if !res.HasMore {
			break
		}
		if res.NextCursor == "" {
			t.Fatalf("page %d hasMore=true without cursor", page)
		}
		cursor = res.NextCursor
	}
	want := []string{"e1", "e4", "e5", "e3", "e2"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("BrowseChat cross-page order = %v, want %v", got, want)
	}
	for i := 1; i < len(times); i++ {
		if times[i].After(times[i-1]) {
			t.Fatalf("BrowseChat time reversal at %d: %v after %v", i, times[i], times[i-1])
		}
	}
}

func TestSuperSearchTaskStatusFilterBeforeTruncation(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.loaded = true
	history.list = []*Ended{
		{ID: "h-arch-1", Name: "arch-one", Title: "归档任务一", Machine: "node-b", Session: "s-arch-1", Kind: "claude", Ended: now.Add(-2 * time.Hour)},
		{ID: "h-arch-2", Name: "arch-two", Title: "归档任务二", Machine: "node-b", Session: "s-arch-2", Kind: "claude", Ended: now.Add(-3 * time.Hour)},
	}
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})

	sp.mu.Lock()
	sp.st.Workers = make(map[string]*Worker, 58)
	for i := 0; i < 55; i++ {
		name := "live-active-" + string(rune('a'+(i/26))) + string(rune('a'+(i%26)))
		sp.st.Workers[name] = &Worker{
			Name: name, Task: "近期活跃任务", PaneID: "pane-" + name, Session: "s-" + name,
			Kind: "codex", Status: "working", CreatedAt: now.Add(-time.Hour),
			ReportAt: now.Add(-time.Duration(i+1) * time.Second), Thread: mainThread,
		}
	}
	sp.st.Workers["blocked-old"] = &Worker{
		Name: "blocked-old", Task: "老的待确认任务", PaneID: "pane-blocked", Session: "s-blocked",
		Kind: "codex", Status: "blocked", CreatedAt: now.Add(-4 * time.Hour), Thread: mainThread,
	}
	sp.st.Entries = []*Entry{
		{
			ID: "e-blocked-ask", Role: "collie", Thread: mainThread, At: now.Add(-4 * time.Hour),
			Ask: &DialogAsk{Pane: "pane-blocked", Sig: "sig-blocked-old"},
		},
	}
	sp.st.Workers["arch-one"] = &Worker{
		Name: "arch-one", Task: "归档回归一", Machine: "node-b", Session: "s-arch-1",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-5 * time.Hour), Thread: mainThread,
	}
	sp.st.Workers["arch-two"] = &Worker{
		Name: "arch-two", Task: "归档回归二", Machine: "node-b", Session: "s-arch-2",
		Kind: "claude", Ended: true, CreatedAt: now.Add(-6 * time.Hour), Thread: mainThread,
	}
	sp.mu.Unlock()

	queryWorkers := func(raw string) []WorkerSearchHit {
		t.Helper()
		r := call(http.MethodGet, "/api/super/search?"+raw, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET /api/super/search?%s = %d: %s", raw, r.Code, r.Body.String())
		}
		var out SearchResult
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Workers
	}

	archived := queryWorkers("q=&workers=1&task_q=&task_status=history")
	if len(archived) != 2 || archived[0].HistoryID != "h-arch-1" || archived[1].HistoryID != "h-arch-2" {
		t.Fatalf("task_status=history squeezed out by 55 active workers: got %+v", archived)
	}
	ended := queryWorkers("q=&workers=1&task_q=&task_status=ended")
	if len(ended) != 2 || ended[0].HistoryID != "h-arch-1" || ended[1].HistoryID != "h-arch-2" {
		t.Fatalf("task_status=ended squeezed out by 55 active workers: got %+v", ended)
	}
	blocked := queryWorkers("q=&workers=1&task_q=&task_status=blocked")
	if len(blocked) != 1 || blocked[0].Name != "blocked-old" {
		t.Fatalf("task_status=blocked squeezed out by 55 active workers: got %+v", blocked)
	}
}

func TestSuperSearchSubMillisecondOrderAcrossBrowseAndQueryPages(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	base := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	// Same millisecond: e2 has larger n=2 but earlier (+100µs), e1 has smaller n=1 but newer (+900µs).
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "微秒精度回归 新消息九百", At: base.Add(900 * time.Microsecond)},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "微秒精度回归 旧消息一百", At: base.Add(100 * time.Microsecond)},
	}
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	fetch := func(raw string) SearchResult {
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

	// Empty browse: page 1 must return +900µs (e1), page 2 must return +100µs (e2).
	b1 := fetch("q=&browse=1&limit=1")
	if len(b1.Results) != 1 || b1.Results[0].ID != "e1" || !b1.HasMore || b1.NextCursor == "" {
		t.Fatalf("browse sub-ms page1 = %+v, want e1 (+900us) with cursor", b1)
	}
	b2 := fetch("q=&browse=1&limit=1&cursor=" + url.QueryEscape(b1.NextCursor))
	if len(b2.Results) != 1 || b2.Results[0].ID != "e2" || b2.HasMore {
		t.Fatalf("browse sub-ms page2 = %+v, want e2 (+100us) with hasMore=false", b2)
	}

	// Keyword search: page 1 must return +900µs (e1), page 2 must return +100µs (e2).
	q1 := fetch("q=" + url.QueryEscape("微秒精度回归") + "&limit=1")
	if len(q1.Results) != 1 || q1.Results[0].ID != "e1" || !q1.HasMore || q1.NextCursor == "" {
		t.Fatalf("query sub-ms page1 = %+v, want e1 (+900us) with cursor", q1)
	}
	q2 := fetch("q=" + url.QueryEscape("微秒精度回归") + "&limit=1&cursor=" + url.QueryEscape(q1.NextCursor))
	if len(q2.Results) != 1 || q2.Results[0].ID != "e2" || q2.HasMore {
		t.Fatalf("query sub-ms page2 = %+v, want e2 (+100us) with hasMore=false", q2)
	}
}

func TestSuperSearchActiveStatusIncludesQuietAskWorkerBodyKeyword(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)

	sp.mu.Lock()
	sp.st.Workers = map[string]*Worker{
		"quiet-ask-worker": {
			Name:      "quiet-ask-worker",
			Task:      "排查静默确认专属正文关键词",
			PaneID:    "pane-quiet-1",
			Session:   "s-quiet-1",
			Kind:      "codex",
			Status:    "blocked",
			CreatedAt: now.Add(-10 * time.Minute),
			Thread:    mainThread,
		},
		"defer-ask-worker": {
			Name:      "defer-ask-worker",
			Task:      "排查延迟静默专属正文关键词",
			PaneID:    "pane-defer-1",
			Session:   "s-defer-1",
			Kind:      "codex",
			Status:    "blocked",
			CreatedAt: now.Add(-10 * time.Minute),
			Thread:    mainThread,
		},
		"human-ask-worker": {
			Name:      "human-ask-worker",
			Task:      "排查人工确认专属正文关键词",
			PaneID:    "pane-human-1",
			Session:   "s-human-1",
			Kind:      "codex",
			Status:    "blocked",
			CreatedAt: now.Add(-10 * time.Minute),
			Thread:    mainThread,
		},
	}
	sp.st.Entries = []*Entry{
		{
			ID:     "e1",
			Role:   "collie",
			Thread: mainThread,
			At:     now.Add(-1 * time.Minute),
			Ask: &DialogAsk{
				Pane:       "pane-quiet-1",
				Sig:        "sig-quiet-1",
				GraceUntil: now.Add(time.Minute),
			},
		},
		{
			ID:     "e2",
			Role:   "collie",
			Thread: mainThread,
			At:     now.Add(-1 * time.Minute),
			Ask: &DialogAsk{
				Pane: "pane-human-1",
				Sig:  "sig-human-1",
			},
		},
	}
	sp.mu.Unlock()

	queryWorkers := func(raw string) []WorkerSearchHit {
		t.Helper()
		r := call(http.MethodGet, "/api/super/search?"+raw, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("GET /api/super/search?%s = %d: %s", raw, r.Code, r.Body.String())
		}
		var out SearchResult
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Workers
	}

	// Without status filter, body keyword finds the quiet-ask worker.
	unfiltered := queryWorkers("q=&workers=1&task_q=" + url.QueryEscape("静默确认专属正文关键词"))
	if len(unfiltered) != 1 || unfiltered[0].Name != "quiet-ask-worker" {
		t.Fatalf("unfiltered body query = %+v, want [quiet-ask-worker]", unfiltered)
	}
	// With task_status=active, quiet-ask worker must match snapshot's "working"/active bucket.
	active := queryWorkers("q=&workers=1&task_q=" + url.QueryEscape("静默确认专属正文关键词") + "&task_status=active")
	if len(active) != 1 || active[0].Name != "quiet-ask-worker" {
		t.Fatalf("task_status=active missed quiet-ask worker: got %+v", active)
	}
	// Bypass worker blocked without an explicit human ask yet is also quiet_ask=true in snapshot.
	activeDefer := queryWorkers("q=&workers=1&task_q=" + url.QueryEscape("延迟静默专属正文关键词") + "&task_status=active")
	if len(activeDefer) != 1 || activeDefer[0].Name != "defer-ask-worker" {
		t.Fatalf("task_status=active missed defer-ask worker: got %+v", activeDefer)
	}
	// With task_status=blocked, quiet-ask worker must NOT appear, while human-blocked worker MUST appear.
	blockedQuiet := queryWorkers("q=&workers=1&task_q=" + url.QueryEscape("静默确认专属正文关键词") + "&task_status=blocked")
	if len(blockedQuiet) != 0 {
		t.Fatalf("task_status=blocked should exclude quiet-ask worker: got %+v", blockedQuiet)
	}
	blockedHuman := queryWorkers("q=&workers=1&task_q=" + url.QueryEscape("人工确认专属正文关键词") + "&task_status=blocked")
	if len(blockedHuman) != 1 || blockedHuman[0].Name != "human-ask-worker" {
		t.Fatalf("task_status=blocked missed human-blocked worker: got %+v", blockedHuman)
	}
}
