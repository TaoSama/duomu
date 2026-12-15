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
	if recent := read("", "&workers=1"); recent.Total != 0 || len(recent.Results) != 0 || len(recent.Workers) != 1 ||
		recent.Workers[0].HistoryID != "correct-history" {
		t.Fatalf("empty query should return only recent openable ended tasks: %+v", recent)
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
