package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBookmarksCRUDAndSortOrder(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	srv := sp.s

	// Empty list is an explicit JSON array, not null.
	rec := call("GET", "/api/super/bookmarks", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bookmarks: status %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"items":[]}`+"\n" {
		t.Fatalf("empty body = %q, want %q", got, `{"items":[]}`+"\n")
	}

	// Create first bookmark with empty title -> auto-derived from content.
	v0 := srv.bookmarksVersion.Load()
	rec = call("POST", "/api/super/bookmarks", map[string]any{
		"content":               "结论：同一秒创建的订单需加 id DESC 排序。\n更多说明",
		"tags":                  []string{"#SQL", "排查", "SQL", "  "},
		"source_entry_id":       "e10",
		"source_topic":          "订单分页",
		"source_role":           "collie",
		"source_query":          "分页为什么重复？",
		"source_query_entry_id": "e9",
		"source_query_who":      "你",
		"selection_mode":        "full",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create 1: status %d body=%s", rec.Code, rec.Body.String())
	}
	var c1 struct {
		Item      Bookmark `json:"item"`
		Duplicate bool     `json:"duplicate"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &c1); err != nil {
		t.Fatal(err)
	}
	if c1.Duplicate {
		t.Fatal("first create marked duplicate")
	}
	if c1.Item.ID == "" || c1.Item.Title != "同一秒创建的订单需加 id DESC 排序。" {
		t.Fatalf("unexpected auto title/id: %+v", c1.Item)
	}
	// Tags preserve case (no case normalization) and dedupe exact matches.
	if len(c1.Item.Tags) != 2 || c1.Item.Tags[0] != "SQL" || c1.Item.Tags[1] != "排查" {
		t.Fatalf("unexpected tags: %#v", c1.Item.Tags)
	}
	if srv.bookmarksVersion.Load() <= v0 {
		t.Fatal("bookmarksVersion did not increment on create")
	}

	// Create second bookmark (excerpt) later.
	sp.mu.Lock()
	sp.nowFn = func() time.Time { return time.Now().Add(2 * time.Second) }
	sp.mu.Unlock()
	rec = call("POST", "/api/super/bookmarks", map[string]any{
		"title":           "第二条摘录",
		"content":         "ORDER BY created_at DESC, id DESC",
		"source_entry_id": "e10",
		"selection_mode":  "excerpt",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("create 2: status %d body=%s", rec.Code, rec.Body.String())
	}
	var c2 struct {
		Item      Bookmark `json:"item"`
		Duplicate bool     `json:"duplicate"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &c2); err != nil {
		t.Fatal(err)
	}
	if c2.Duplicate || c2.Item.ExcerptAnchor != "ORDER BY created_at DESC, id DESC" {
		t.Fatalf("unexpected excerpt item: %+v", c2.Item)
	}

	// Pin the older first bookmark; it should now sort before the newer second one.
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID, map[string]any{
		"pinned": true,
		"title":  "订单分页稳定排序",
		"note":   "列表查询统一加主键兜底",
		"tags":   []string{"sql", "稳定排序"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update 1: status %d body=%s", rec.Code, rec.Body.String())
	}

	// Empty title update is rejected.
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID, map[string]any{"title": "   "})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty title update status = %d, want 400", rec.Code)
	}

	// List order: pinned c1 first, then unpinned c2.
	rec = call("GET", "/api/super/bookmarks", nil)
	var listed struct {
		Items []Bookmark `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 2 || listed.Items[0].ID != c1.Item.ID || listed.Items[1].ID != c2.Item.ID {
		t.Fatalf("unexpected sort order: %+v", listed.Items)
	}
	if !listed.Items[0].Pinned || listed.Items[0].Note != "列表查询统一加主键兜底" {
		t.Fatalf("updated fields missing: %+v", listed.Items[0])
	}

	// Delete c1; deleting again returns 404.
	vBeforeDel := srv.bookmarksVersion.Load()
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID+"/delete", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	if srv.bookmarksVersion.Load() <= vBeforeDel {
		t.Fatal("bookmarksVersion did not increment on delete")
	}
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID+"/delete", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("second delete status = %d, want 404", rec.Code)
	}
}

func TestBookmarksDeduplication(t *testing.T) {
	_, _, call := newPendingTestEnv(t)

	rec := call("POST", "/api/super/bookmarks", map[string]any{
		"content":         "**关键结论**：P99 降到 89ms",
		"source_entry_id": "e42",
		"selection_mode":  "excerpt",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("first create: %d %s", rec.Code, rec.Body.String())
	}
	var first struct {
		Item      Bookmark `json:"item"`
		Duplicate bool     `json:"duplicate"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &first)
	if first.Duplicate {
		t.Fatal("first create should not be duplicate")
	}

	// Same entry, same mode, equivalent plain text -> returns existing row as duplicate.
	rec = call("POST", "/api/super/bookmarks", map[string]any{
		"content":         "关键结论：P99 降到 89ms",
		"source_entry_id": "e42",
		"selection_mode":  "excerpt",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("dup create: %d %s", rec.Code, rec.Body.String())
	}
	var dup struct {
		Item      Bookmark `json:"item"`
		Duplicate bool     `json:"duplicate"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dup)
	if !dup.Duplicate || dup.Item.ID != first.Item.ID {
		t.Fatalf("expected duplicate pointing to %s, got %+v", first.Item.ID, dup)
	}
}

func TestBookmarksSourceStatusDegradation(t *testing.T) {
	_, db, call := newPendingTestEnv(t)

	// Seed entries in herd.db:
	// - e100 (topic "活跃话题") exists -> ok
	// - e200 (topic "归档话题") removed, but e201 in "归档话题" still exists -> archived
	// - e300 (topic "已清理话题") does not exist at all -> missing
	now := time.Now().UTC()
	insertEntry := func(e *Entry) {
		raw, _ := json.Marshal(e)
		if _, err := db.Exec(`INSERT INTO entries(id, n, at, thread, data) VALUES(?,?,?,?,?)`,
			e.ID, idNum(e.ID), e.At.UnixNano(), e.Thread, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	insertEntry(&Entry{ID: "e99", Role: "user", Thread: mainThread, Topic: "活跃话题", Text: "原问题", At: now})
	insertEntry(&Entry{ID: "e100", Role: "collie", Thread: mainThread, Topic: "活跃话题", Text: "活跃正文", At: now})
	insertEntry(&Entry{ID: "e200", Role: "collie", Thread: mainThread, Topic: "归档话题", Text: "已移除消息", At: now, Removed: true})
	insertEntry(&Entry{ID: "e201", Role: "collie", Thread: mainThread, Topic: "归档话题", Text: "归档里还在的另一条", At: now})

	for _, payload := range []map[string]any{
		{"title": "BM-OK", "content": "快照1", "source_entry_id": "e100", "source_topic": "活跃话题", "source_query": "原问题", "source_query_entry_id": "e99"},
		{"title": "BM-ARCH", "content": "快照2", "source_entry_id": "e200", "source_topic": "归档话题"},
		{"title": "BM-MISS", "content": "快照3", "source_entry_id": "e300", "source_topic": "已清理话题", "source_query": "已删除提问", "source_query_entry_id": "e299"},
	} {
		rec := call("POST", "/api/super/bookmarks", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("create %v: %d %s", payload["title"], rec.Code, rec.Body.String())
		}
	}

	rec := call("GET", "/api/super/bookmarks", nil)
	var listed struct {
		Items []Bookmark `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]Bookmark{}
	for _, b := range listed.Items {
		byTitle[b.Title] = b
	}
	if byTitle["BM-OK"].SourceStatus != "ok" || byTitle["BM-OK"].SourceQueryStatus != "ok" {
		t.Fatalf("BM-OK status = %+v", byTitle["BM-OK"])
	}
	if byTitle["BM-ARCH"].SourceStatus != "archived" || byTitle["BM-ARCH"].Content != "快照2" {
		t.Fatalf("BM-ARCH status = %+v", byTitle["BM-ARCH"])
	}
	if byTitle["BM-MISS"].SourceStatus != "missing" || byTitle["BM-MISS"].SourceQueryStatus != "missing" || byTitle["BM-MISS"].Content != "快照3" {
		t.Fatalf("BM-MISS status = %+v", byTitle["BM-MISS"])
	}
}

func TestBookmarksAgentPrivacyIsolation(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	srv := sp.s
	mux := http.NewServeMux()
	srv.superRoutes(mux)

	// Seed paired devices: one browser and one node (machine).
	browserTok := "tok-browser-device"
	nodeTok := "tok-node-machine"
	auth := newAuth(sp.db, srv.token)
	auth.devices[hashToken(browserTok)] = &Device{ID: "d-browser", Name: "Phone", Kind: "browser", Hash: hashToken(browserTok)}
	auth.devices[hashToken(nodeTok)] = &Device{ID: "d-node", Name: "Workstation", Kind: "machine", Hash: hashToken(nodeTok)}
	srv.auths = auth

	doReq := func(method, path, token, paneHeader, paneVal string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if paneHeader != "" {
			req.Header.Set(paneHeader, paneVal)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated -> 401.
	if rec := doReq("GET", "/api/super/bookmarks", "", "", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed GET status = %d, want 401", rec.Code)
	}

	// Agent pane caller with master token + X-Duomu-Pane -> 403.
	if rec := doReq("GET", "/api/super/bookmarks", srv.token, "X-Duomu-Pane", "router:p1", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("agent X-Duomu-Pane GET status = %d, want 403", rec.Code)
	}
	// Legacy X-Collie-Pane header -> 403.
	if rec := doReq("POST", "/api/super/bookmarks", srv.token, "X-Collie-Pane", "worker:p1", map[string]any{"content": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("agent X-Collie-Pane POST status = %d, want 403", rec.Code)
	}
	// Non-browser paired machine -> 403.
	if rec := doReq("GET", "/api/super/bookmarks", nodeTok, "", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("machine node GET status = %d, want 403", rec.Code)
	}
	// Paired browser device -> 200.
	if rec := doReq("GET", "/api/super/bookmarks", browserTok, "", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("browser device GET status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
}
