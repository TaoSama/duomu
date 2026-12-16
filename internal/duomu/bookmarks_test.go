package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newBookmarkTestEnv(t *testing.T) (*Super, *Server, func(method, path string, body any) *httptest.ResponseRecorder) {
	t.Helper()
	sp, _, _ := newPendingTestEnv(t)
	srv := sp.s
	mux := http.NewServeMux()
	srv.superRoutes(mux)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: srv.token})
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	return sp, srv, call
}

func TestBookmarksCRUDAndSortOrder(t *testing.T) {
	sp, srv, call := newBookmarkTestEnv(t)

	// Empty list is an explicit JSON array, not null.
	rec := call("GET", "/api/super/bookmarks", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET bookmarks: status %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != `{"items":[]}`+"\n" {
		t.Fatalf("empty body = %q, want %q", got, `{"items":[]}`+"\n")
	}

	// Reject empty content (400) and invalid JSON (400).
	if rec := call("POST", "/api/super/bookmarks", map[string]any{"content": "   "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty content status = %d, want 400", rec.Code)
	}
	if rec := call("POST", "/api/super/bookmarks/nonexistent", map[string]any{"title": "nope"}); rec.Code != http.StatusNotFound {
		t.Fatalf("update missing id status = %d, want 404", rec.Code)
	}

	// Create first bookmark with empty title -> auto-derived from content.
	v0 := srv.bookmarksVer()
	if v0 == 0 {
		t.Fatal("bookmarksVer should initialize to non-zero epoch")
	}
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
	if srv.bookmarksVer() <= v0 {
		t.Fatal("bookmarksVersion did not increment on create")
	}
	// Bookmark mutations must NOT mark Super state dirty.
	sp.mu.Lock()
	dirtyAfterCreate := sp.dirty
	sp.mu.Unlock()
	if dirtyAfterCreate {
		t.Fatal("bookmark create unexpectedly set sp.dirty=true")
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

	// Pin & edit c1, also sending read-only fields that must be ignored.
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID, map[string]any{
		"pinned":          true,
		"title":           "订单分页稳定排序",
		"note":            "列表查询统一加主键兜底",
		"tags":            []string{"sql", "稳定排序"},
		"source_query":    "恶意篡改原提问",
		"content":         "恶意篡改正文快照",
		"source_entry_id": "e999",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update 1: status %d body=%s", rec.Code, rec.Body.String())
	}

	// Empty title update is rejected.
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID, map[string]any{"title": "   "})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty title update status = %d, want 400", rec.Code)
	}

	// List order: pinned c1 first, then unpinned c2; read-only source fields stayed intact.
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
	if listed.Items[0].SourceQuery != "分页为什么重复？" || listed.Items[0].SourceEntryID != "e10" || !strings.Contains(listed.Items[0].Content, "id DESC") {
		t.Fatalf("read-only fields were overwritten on update: %+v", listed.Items[0])
	}

	// Delete c1; deleting again returns 404.
	vBeforeDel := srv.bookmarksVer()
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID+"/delete", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	if srv.bookmarksVer() <= vBeforeDel {
		t.Fatal("bookmarksVersion did not increment on delete")
	}
	rec = call("POST", "/api/super/bookmarks/"+c1.Item.ID+"/delete", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("second delete status = %d, want 404", rec.Code)
	}
}

func TestBookmarksDeduplication(t *testing.T) {
	_, _, call := newBookmarkTestEnv(t)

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
	sp, _, call := newBookmarkTestEnv(t)
	db := sp.db

	// Seed entries in herd.db:
	// - e100 (topic "活跃话题") exists -> ok
	// - e150 (topic "手工关闭话题") exists in DB, but topic is manually closed -> archived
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
	insertEntry(&Entry{ID: "e150", Role: "collie", Thread: mainThread, Topic: "手工关闭话题", Text: "已归档话题正文", At: now})
	insertEntry(&Entry{ID: "e200", Role: "collie", Thread: mainThread, Topic: "归档话题", Text: "已移除消息", At: now, Removed: true})
	insertEntry(&Entry{ID: "e201", Role: "collie", Thread: mainThread, Topic: "归档话题", Text: "归档里还在的另一条", At: now})

	sp.mu.Lock()
	if sp.topicManualClosed == nil {
		sp.topicManualClosed = map[string]manualCloseRecord{}
	}
	sp.topicManualClosed["手工关闭话题"] = manualCloseRecord{ClosedAt: now}
	sp.mu.Unlock()

	for _, payload := range []map[string]any{
		{"title": "BM-OK", "content": "快照1", "source_entry_id": "e100", "source_topic": "活跃话题", "source_query": "原问题", "source_query_entry_id": "e99"},
		{"title": "BM-CLOSED", "content": "快照1b", "source_entry_id": "e150", "source_topic": "手工关闭话题"},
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
	if byTitle["BM-CLOSED"].SourceStatus != "archived" || byTitle["BM-CLOSED"].Content != "快照1b" {
		t.Fatalf("BM-CLOSED status = %+v", byTitle["BM-CLOSED"])
	}
	if byTitle["BM-ARCH"].SourceStatus != "archived" || byTitle["BM-ARCH"].Content != "快照2" {
		t.Fatalf("BM-ARCH status = %+v", byTitle["BM-ARCH"])
	}
	if byTitle["BM-MISS"].SourceStatus != "missing" || byTitle["BM-MISS"].SourceQueryStatus != "missing" || byTitle["BM-MISS"].Content != "快照3" {
		t.Fatalf("BM-MISS status = %+v", byTitle["BM-MISS"])
	}
}

func TestBookmarksStatusQueryErrorReturns500(t *testing.T) {
	t.Run("list_entry_query_error", func(t *testing.T) {
		sp, _, call := newBookmarkTestEnv(t)
		rec := call("POST", "/api/super/bookmarks", map[string]any{
			"title":           "仅触发 entry 查询",
			"content":         "正文快照",
			"source_entry_id": "e500",
			"source_topic":    "",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("seed create status = %d body=%s", rec.Code, rec.Body.String())
		}
		if _, err := sp.db.Exec(`DROP TABLE entries`); err != nil {
			t.Fatal(err)
		}
		if rec := call("GET", "/api/super/bookmarks", nil); rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET bookmarks on entry query error status = %d, want 500 body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list_topic_query_error", func(t *testing.T) {
		sp, _, call := newBookmarkTestEnv(t)
		rec := call("POST", "/api/super/bookmarks", map[string]any{
			"title":           "仅触发 topic 查询",
			"content":         "正文快照",
			"source_entry_id": "",
			"source_topic":    "某归档话题",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("seed create status = %d body=%s", rec.Code, rec.Body.String())
		}
		if _, err := sp.db.Exec(`DROP TABLE entries`); err != nil {
			t.Fatal(err)
		}
		if rec := call("GET", "/api/super/bookmarks", nil); rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET bookmarks on topic query error status = %d, want 500 body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create_and_update_enrich_error", func(t *testing.T) {
		sp, _, call := newBookmarkTestEnv(t)
		rec := call("POST", "/api/super/bookmarks", map[string]any{
			"title":           "待更新书签",
			"content":         "正文快照",
			"source_entry_id": "e501",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("seed create status = %d body=%s", rec.Code, rec.Body.String())
		}
		var created struct {
			Item Bookmark `json:"item"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.db.Exec(`DROP TABLE entries`); err != nil {
			t.Fatal(err)
		}
		if rec := call("POST", "/api/super/bookmarks", map[string]any{
			"title":           "新建时查询失败",
			"content":         "另一段正文",
			"source_entry_id": "e502",
		}); rec.Code != http.StatusInternalServerError {
			t.Fatalf("POST create on DB error status = %d, want 500 body=%s", rec.Code, rec.Body.String())
		}
		if rec := call("POST", "/api/super/bookmarks/"+created.Item.ID, map[string]any{
			"title": "更新时查询失败",
		}); rec.Code != http.StatusInternalServerError {
			t.Fatalf("POST update on DB error status = %d, want 500 body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestBookmarksConcurrentCreateAndSubscribeRace(t *testing.T) {
	sp, _, call := newBookmarkTestEnv(t)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Concurrent SSE subscribe/unsubscribe goroutines mutating sp.subs under sp.mu.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					ch, unsub := sp.subscribe()
					select {
					case <-ch:
					default:
					}
					unsub()
				}
			}
		}()
	}

	// Concurrent bookmark create/list/delete calls.
	for i := 0; i < 16; i++ {
		rec := call("POST", "/api/super/bookmarks", map[string]any{
			"title":   fmt.Sprintf("并发书签-%d", i),
			"content": fmt.Sprintf("并发正文-%d", i),
		})
		if rec.Code != http.StatusOK {
			close(stop)
			wg.Wait()
			t.Fatalf("create %d status = %d body=%s", i, rec.Code, rec.Body.String())
		}
		if rec := call("GET", "/api/super/bookmarks", nil); rec.Code != http.StatusOK {
			close(stop)
			wg.Wait()
			t.Fatalf("list %d status = %d", i, rec.Code)
		}
	}

	close(stop)
	wg.Wait()
}

func TestBookmarksSSEVersionFrameOnly(t *testing.T) {
	sp, srv, call := newBookmarkTestEnv(t)
	srv.herdr = newHerdr("", "test", sp.dir)
	srv.herdr.local.conn.dial = newFakeHerdr(t).dial
	secret := "TOP_SECRET_BOOKMARK_TEXT_DO_NOT_LEAK"
	if rec := call("POST", "/api/super/bookmarks", map[string]any{
		"title":   "私密书签标题",
		"content": secret,
	}); rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/events", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: srv.token})
	rec := httptest.NewRecorder()
	srv.streamState(rec, req)

	body := rec.Body.String()
	wantEvent := fmt.Sprintf("event: bookmarks-version\ndata: %d\n\n", srv.bookmarksVer())
	if !strings.Contains(body, wantEvent) {
		t.Fatalf("SSE stream missing %q; got:\n%s", wantEvent, body)
	}
	if strings.Contains(body, secret) || strings.Contains(body, "私密书签标题") {
		t.Fatalf("SSE stream leaked bookmark content:\n%s", body)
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

	doReq := func(method, path, bearer, cookieTok, paneHeader, paneVal string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookieTok != "" {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: cookieTok})
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		if paneHeader != "" {
			req.Header.Set(paneHeader, paneVal)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated -> 401.
	if rec := doReq("GET", "/api/super/bookmarks", "", "", "", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthed GET status = %d, want 401", rec.Code)
	}
	// Master token via CLI Authorization: Bearer (not browser cookie) -> 403.
	if rec := doReq("GET", "/api/super/bookmarks", srv.token, "", "", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("master Bearer GET status = %d, want 403", rec.Code)
	}
	// Agent pane caller with cookie + X-Duomu-Pane -> 403.
	if rec := doReq("GET", "/api/super/bookmarks", "", srv.token, "X-Duomu-Pane", "router:p1", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("agent X-Duomu-Pane GET status = %d, want 403", rec.Code)
	}
	// Legacy X-Collie-Pane header -> 403.
	if rec := doReq("POST", "/api/super/bookmarks", "", srv.token, "X-Collie-Pane", "worker:p1", map[string]any{"content": "x"}); rec.Code != http.StatusForbidden {
		t.Fatalf("agent X-Collie-Pane POST status = %d, want 403", rec.Code)
	}
	// Non-browser paired machine -> 403.
	if rec := doReq("GET", "/api/super/bookmarks", nodeTok, "", "", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("machine node GET status = %d, want 403", rec.Code)
	}
	// Master token via same-origin browser cookie -> 200.
	if rec := doReq("GET", "/api/super/bookmarks", "", srv.token, "", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("master cookie GET status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	// Paired browser device -> 200.
	if rec := doReq("GET", "/api/super/bookmarks", browserTok, "", "", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("browser device GET status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
}
