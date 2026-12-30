package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSearchTokenizeCJKAndCode(t *testing.T) {
	t.Parallel()

	// Full-width ASCII folding, CJK bigrams + unigrams, camelCase, acronym, digits, paths.
	got := searchIndexText("ＡＢＣ getUserByID HTTPServer task02 internal/collie/search_index.go 预印本抽样 测")
	for _, want := range []string{
		"abc",
		"getuserbyid", "get", "user", "by", "id",
		"httpserver", "http", "server",
		"task02", "task", "02",
		"internal/collie/search_index.go", "internal", "collie", "search", "index", "go",
		"预印", "印本", "本抽", "抽样", "预", "印", "本", "抽", "样",
		"测",
	} {
		if !strings.Contains(" "+got+" ", " "+want+" ") {
			t.Fatalf("searchIndexText missing token %q in:\n%s", want, got)
		}
	}

	// Separator-only runs produce empty output.
	if s := searchIndexText("--- / :: ###"); s != "" {
		t.Fatalf("separator-only text indexed as %q, want empty", s)
	}
	if m, gs := buildFTSQuery("--- ***"); m != "" || len(gs) != 0 {
		t.Fatalf("separator-only query = (%q, %v), want empty", m, gs)
	}

	// Strict query + FTS5 operator safety + prefix wildcard.
	m, _ := buildFTSQuery(`OR NOT "quoted" auth* getUserByID`)
	if m != `"or" "not" "quoted" "auth"* "get user by id"` {
		t.Fatalf("buildFTSQuery = %q", m)
	}

	// Multi-group CJK fallback must join parenthesized groups with explicit AND.
	m, gs := buildFTSQuery("VERIFY-ORDERS 分页验收")
	if m != `"verify orders" "分页 页验 验收"` {
		t.Fatalf("strict mixed query = %q", m)
	}
	fbs := ftsFallbackQueries(gs)
	if len(fbs) != 2 {
		t.Fatalf("expected 2 fallback tiers, got %+v", fbs)
	}
	if fbs[0].loose || fbs[0].query != `"verify orders" AND ("分页" AND "页验" AND "验收")` {
		t.Fatalf("tier-1 fallback = %+v", fbs[0])
	}
	if !fbs[1].loose || fbs[1].query != `"verify orders" AND ("分页" OR "页验" OR "验收")` {
		t.Fatalf("tier-2 fallback = %+v", fbs[1])
	}

	// Verify both fallback queries execute cleanly in SQLite FTS5 without syntax errors.
	db, err := openDB(filepath.Join(t.TempDir(), "tok.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := upsertSearchDoc(db, searchDoc{
		DocID: "entry:e1", Kind: searchKindEntry,
		Title: "分页", Body: "VERIFY-ORDERS 分页检查", RouteJSON: `{"role":"user","thread":"chat:main"}`,
	}.withHash()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{m, fbs[0].query, fbs[1].query} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM search_fts WHERE search_fts MATCH ?`, q).Scan(&n); err != nil {
			t.Fatalf("FTS5 MATCH %q failed: %v", q, err)
		}
	}
}

func TestSearchFTSContentlessSchemaAndMigration(t *testing.T) {
	t.Parallel()

	// 1. Fresh DB uses contentless FTS5.
	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	freshDB, err := openDB(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	var createSQL string
	if err := freshDB.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='search_fts'`).Scan(&createSQL); err != nil {
		t.Fatal(err)
	}
	if !isContentlessSearchFTS(createSQL) {
		t.Fatalf("expected contentless search_fts, got: %s", createSQL)
	}
	freshDB.Close()

	// 2. Legacy DB with implicit-rowid search_docs and content-storing search_fts
	// plus an oversized multi-byte UTF-8 gone-worker body.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", "file:"+legacyPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := `
CREATE TABLE search_docs (
    doc_id     TEXT PRIMARY KEY,
    kind       TEXT NOT NULL,
    title      TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL DEFAULT '',
    meta       TEXT NOT NULL DEFAULT '',
    route_json TEXT NOT NULL DEFAULT '{}',
    ts         INTEGER NOT NULL DEFAULT 0,
    boost      REAL NOT NULL DEFAULT 0,
    hash       TEXT NOT NULL DEFAULT ''
);
CREATE VIRTUAL TABLE search_fts USING fts5(
    doc_id UNINDEXED,
    kind UNINDEXED,
    title,
    meta,
    body,
    tokenize='unicode61 remove_diacritics 2'
);`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	bigGoneBody := "头部关键词needle7711 " + strings.Repeat("中文日志记录测试", 700) + " 尾部截断tail9999"
	if len(bigGoneBody) <= searchGoneWorkerMaxBodyBytes {
		t.Fatalf("test fixture too short: %d", len(bigGoneBody))
	}
	if _, err := rawDB.Exec(`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		"worker:old-gone", searchKindWorker, "old-gone", bigGoneBody, "claude gone",
		`{"scope":"worker","worker":"old-gone","status":"gone","thread":"chat:main"}`, 1700000000000, -0.05, "legacyhash"); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		"entry:e10", searchKindEntry, "迁移验证", "保留历史消息 keep8822", "",
		`{"scope":"chat","thread":"chat:main","role":"collie","n":10}`, 1700000001000, 0.05, "legacyhash2"); err != nil {
		t.Fatal(err)
	}
	rawDB.Close()

	// Re-open through openDB to trigger migrations.
	migrated, err := openDB(legacyPath)
	if err != nil {
		t.Fatalf("openDB on legacy DB failed: %v", err)
	}
	defer migrated.Close()

	hasID, err := tableHasColumn(migrated, "search_docs", "id")
	if err != nil || !hasID {
		t.Fatalf("search_docs missing explicit id column after migration (hasID=%v, err=%v)", hasID, err)
	}
	if err := migrated.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='search_fts'`).Scan(&createSQL); err != nil {
		t.Fatal(err)
	}
	if !isContentlessSearchFTS(createSQL) {
		t.Fatalf("search_fts not migrated to contentless: %s", createSQL)
	}
	var gotBody string
	if err := migrated.QueryRow(`SELECT body FROM search_docs WHERE doc_id='worker:old-gone'`).Scan(&gotBody); err != nil {
		t.Fatal(err)
	}
	if len(gotBody) > searchGoneWorkerMaxBodyBytes || !utf8.ValidString(gotBody) {
		t.Fatalf("gone worker body not safely truncated: len=%d valid=%v", len(gotBody), utf8.ValidString(gotBody))
	}
	if strings.Contains(gotBody, "tail9999") {
		t.Fatalf("expected oversized tail to be truncated")
	}

	// VACUUM must preserve search_docs.id == search_fts.rowid alignment.
	if _, err := migrated.Exec(`VACUUM`); err != nil {
		t.Fatalf("VACUUM failed: %v", err)
	}
	var matchedID string
	if err := migrated.QueryRow(`SELECT d.doc_id FROM search_fts JOIN search_docs d ON d.id = search_fts.rowid WHERE search_fts MATCH '"keep" "8822"'`).Scan(&matchedID); err != nil {
		t.Fatalf("FTS5 query after migration + VACUUM failed: %v", err)
	}
	if matchedID != "entry:e10" {
		t.Fatalf("matched %q, want entry:e10", matchedID)
	}
}

func TestSearchWALCheckpointing(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	for i := 0; i < 40; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
			Text: strings.Repeat("checkpoint-data ", 64), At: time.Now(),
		})
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	now := time.Now()
	mode, _, ran := sp.maybeCheckpointWALWith(now.Add(walPassiveInterval+time.Second), 1<<30, 1<<30)
	if !ran || mode != "PASSIVE" {
		t.Fatalf("passive checkpoint: mode=%q ran=%v, want PASSIVE/true", mode, ran)
	}
	mode, res, ran := sp.maybeCheckpointWALWith(now.Add(walTruncateInterval+time.Minute), 0, 1<<30)
	if !ran || mode != "TRUNCATE" || res.Busy != 0 {
		t.Fatalf("truncate checkpoint: mode=%q res=%+v ran=%v, want TRUNCATE/busy=0/true", mode, res, ran)
	}
	if _, err := walCheckpoint(sp.db, "INVALID"); err == nil {
		t.Fatal("expected error for invalid wal_checkpoint mode")
	}
}

func TestSearchBM25AndBoostRanking(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()

	sp.mu.Lock()
	// Seed background corpus so BM25 IDF for rare query terms is non-degenerate.
	for i := 0; i < 20; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
			Text: "常规巡检背景文档内容记录", At: now.Add(-time.Duration(10+i) * time.Hour),
		})
	}
	eBody := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "普通讨论里提了一句 alpha901 细节", At: now.Add(-2 * time.Hour)}
	ePinned := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "普通讨论里提了一句 alpha901 细节", At: now.Add(-3 * time.Hour)}
	eTitle := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Topic: "alpha901 核心方案", Text: "结论记录", At: now.Add(-4 * time.Hour)}
	sp.st.Entries = append(sp.st.Entries, eBody, ePinned, eTitle)
	sp.st.Workers["wk-active"] = &Worker{Name: "wk-active", Kind: "codex", Thread: mainThread, Status: "blocked", Task: "排查 beta802 超时", CreatedAt: now.Add(-2 * time.Hour)}
	sp.st.Workers["wk-ended"] = &Worker{Name: "wk-ended", Kind: "codex", Thread: mainThread, Status: "gone", Ended: true, Task: "排查 beta802 超时", CreatedAt: now.Add(-2 * time.Hour)}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if err := sp.Pin(ePinned.ID, true); err != nil {
		t.Fatalf("Pin failed: %v", err)
	}

	// Title match ranks above body match; pinned entry ranks above unpinned identical entry.
	res := mustSearchScoped(t, sp, mainThread, "alpha901", 10, searchScopeAll, "")
	pos := map[string]int{}
	for i, h := range res.Results {
		if h.Kind == searchKindEntry {
			pos[h.ID] = i
		}
	}
	if len(pos) < 3 {
		t.Fatalf("expected 3 entry hits, got %+v", res.Results)
	}
	if !(pos[eTitle.ID] < pos[ePinned.ID] && pos[ePinned.ID] < pos[eBody.ID]) {
		t.Fatalf("unexpected ranking order: title=%d pinned=%d body=%d (hits=%+v)", pos[eTitle.ID], pos[ePinned.ID], pos[eBody.ID], res.Results)
	}

	// Blocked/active worker ranks above gone/ended worker with identical text.
	wres := mustSearchScoped(t, sp, mainThread, "beta802", 10, searchScopeWorker, "")
	if len(wres.Results) != 2 || wres.Results[0].ID != "wk-active" || wres.Results[1].ID != "wk-ended" {
		t.Fatalf("worker ranking unexpected: %+v", wres.Results)
	}

	// scope=chat keeps newest-first ordering.
	cres := mustSearchScoped(t, sp, mainThread, "alpha901", 10, searchScopeChat, "")
	if len(cres.Results) != 3 || cres.Results[0].ID != eBody.ID || cres.Results[1].ID != ePinned.ID || cres.Results[2].ID != eTitle.ID {
		t.Fatalf("chat newest-first ordering unexpected: %+v", cres.Results)
	}
}

func TestSearchCrossKindIncrementalPaginationAndDeletion(t *testing.T) {
	t.Parallel()

	sp, _, call := newPendingTestEnv(t)
	sp.ensureMemory()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)

	sp.mu.Lock()
	eOrig := &Entry{
		ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "量子检索专题",
		Text: "排查 gamma5500 并发索引，附件见 ~/reports/gamma5500-report.md",
		Files: []replyFile{
			{Name: "gamma5500-spec.pdf", Path: "/data/specs/gamma5500-spec.pdf"},
		},
		At: now.Add(-3 * time.Hour),
	}
	// Quote-only reply: matches gamma5500 only via Re.Text.
	eQuoteOnly := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "收到，马上处理。",
		Re:   &Quote{Entry: eOrig.ID, Who: "你", Text: "排查 gamma5500 并发索引"},
		At:   now.Add(-2 * time.Hour),
	}
	eToRemove := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "临时草稿 remove7744 待删除",
		At:   now.Add(-90 * time.Minute),
	}
	eOtherThread := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: "webhook:ci#9",
		Text: "外部线程 gamma5500 构建日志 /tmp/gamma5500-ci.log",
		At:   now.Add(-1 * time.Hour),
	}
	sp.st.Entries = append(sp.st.Entries, eOrig, eQuoteOnly, eToRemove, eOtherThread)
	sp.st.Threads["webhook:ci#9"] = &Thread{ID: "webhook:ci#9", Title: "gamma5500 构建", LastAt: now.Add(-1 * time.Hour)}
	sp.st.Workers["wk-gamma"] = &Worker{
		Name: "wk-gamma", Kind: "claude", Thread: "webhook:ci#9", Topic: "量子检索专题",
		Status: "done", Ended: true, Task: "分析 gamma5500 索引耗时", LastReport: "gamma5500 完成", CreatedAt: now.Add(-2 * time.Hour),
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Write memory note + >30 dream journals to verify no 30-file cap.
	notesDir := filepath.Join(sp.memDir(), "notes")
	dreamsDir := filepath.Join(sp.routerDir(), "dreams")
	if err := os.MkdirAll(notesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dreamsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(notesDir, "gamma.md")
	if err := os.WriteFile(notePath, []byte("# Gamma 笔记\n\n记录 gamma5500 调优参数。\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 35; i++ {
		name := time.Date(2026, 10, 1, 4, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02") + "-0400.md"
		body := "# Dream\n\nRoutine tidy.\n"
		if i == 0 {
			body = "# Dream\n\nOldest dream with gamma5500 archive.\n"
		}
		if err := os.WriteFile(filepath.Join(dreamsDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Verify each scope finds its own kind.
	if r := mustSearchScoped(t, sp, mainThread, "gamma5500", 20, searchScopeChat, ""); r.Total != 1 || len(r.Results) != 1 || r.Results[0].ID != eOrig.ID {
		t.Fatalf("chat scope should deduplicate quote-only reply against parent: %+v", r)
	}
	if r := mustSearchScoped(t, sp, mainThread, "gamma5500", 20, searchScopeWorker, ""); len(r.Results) != 1 || r.Results[0].ID != "wk-gamma" {
		t.Fatalf("worker scope = %+v", r)
	}
	if r := mustSearchScoped(t, sp, mainThread, "量子检索", 20, searchScopeTopic, ""); len(r.Results) != 1 || r.Results[0].Kind != searchKindTopic {
		t.Fatalf("topic scope = %+v", r)
	}
	if r := mustSearchScoped(t, sp, mainThread, "gamma5500", 20, searchScopeMemory, ""); len(r.Results) != 2 {
		t.Fatalf("memory scope expected note + oldest dream (2 hits), got %+v", r.Results)
	}
	if r := mustSearchScoped(t, sp, mainThread, "gamma5500-spec.pdf", 20, searchScopeFile, ""); len(r.Results) != 1 || r.Results[0].ID != "/data/specs/gamma5500-spec.pdf" {
		t.Fatalf("file scope = %+v", r)
	}

	// Cursor pagination over scope=all covers every hit without duplicates.
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		r := mustSearchScoped(t, sp, "", "gamma5500", 2, searchScopeAll, cursor)
		for _, h := range r.Results {
			k := h.Kind + ":" + h.ID
			if seen[k] {
				t.Fatalf("duplicate hit across pages: %s", k)
			}
			seen[k] = true
		}
		if !r.HasMore {
			break
		}
		if r.NextCursor == "" {
			t.Fatalf("HasMore=true with empty NextCursor on page %d", page)
		}
		cursor = r.NextCursor
	}
	if len(seen) < 6 {
		t.Fatalf("expected at least 6 cross-kind hits across pages, got %v", seen)
	}

	// CJK bigram fallback: query "量子算法" shares bigram "量子" with "量子检索专题".
	fb := mustSearchScoped(t, sp, mainThread, "量子算法", 10, searchScopeTopic, "")
	if len(fb.Results) == 0 {
		t.Fatalf("expected CJK bigram fallback to recall 量子检索专题")
	}

	// Marking an entry Removed purges it from search.
	if r := mustSearchScoped(t, sp, mainThread, "remove7744", 10, searchScopeChat, ""); len(r.Results) != 1 {
		t.Fatalf("expected remove7744 before removal, got %+v", r)
	}
	sp.mu.Lock()
	eToRemove.Removed = true
	sp.changed()
	sp.mu.Unlock()
	if r := mustSearchScoped(t, sp, mainThread, "remove7744", 10, searchScopeChat, ""); len(r.Results) != 0 {
		t.Fatalf("removed entry still searchable: %+v", r)
	}

	// Memory edit & delete via HTTP API update search immediately.
	saveRec := call(http.MethodPost, "/api/super/memory", map[string]string{"path": "notes/gamma.md", "text": "# Gamma Updated\n\nNew token delta6611.\n"})
	if saveRec.Code != 200 {
		t.Fatalf("save memory = %d: %s", saveRec.Code, saveRec.Body.String())
	}
	if r := mustSearchScoped(t, sp, mainThread, "delta6611", 10, searchScopeMemory, ""); len(r.Results) != 1 {
		t.Fatalf("edited memory not indexed: %+v", r)
	}
	delRec := call(http.MethodPost, "/api/super/memory/delete", map[string]string{"path": "notes/gamma.md"})
	if delRec.Code != 200 {
		t.Fatalf("delete memory = %d: %s", delRec.Code, delRec.Body.String())
	}
	if r := mustSearchScoped(t, sp, mainThread, "delta6611", 10, searchScopeMemory, ""); len(r.Results) != 0 {
		t.Fatalf("deleted memory still indexed: %+v", r)
	}

	// Thread deletion removes its thread, entries, workers, and files from search_docs.
	if _, err := sp.deleteThreads(t.Context(), []string{"webhook:ci#9"}, nil); err != nil {
		t.Fatalf("deleteThreads: %v", err)
	}
	if r := mustSearchScoped(t, sp, "webhook:ci#9", "gamma5500", 10, searchScopeChat, ""); len(r.Results) != 0 {
		t.Fatalf("deleted thread entries still searchable: %+v", r)
	}
	if r := mustSearchScoped(t, sp, mainThread, "wk-gamma", 10, searchScopeWorker, ""); len(r.Results) != 0 {
		t.Fatalf("deleted thread worker still searchable: %+v", r)
	}
	if r := mustSearchScoped(t, sp, mainThread, "gamma5500-ci.log", 10, searchScopeFile, ""); len(r.Results) != 0 {
		t.Fatalf("deleted thread file still searchable: %+v", r)
	}
}

func TestSearchBackfillAbortAndRestartRecovery(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	st := defaultState()
	st.Entries = append(st.Entries, &Entry{
		ID: "e1", Role: "collie", Thread: mainThread, Topic: "重启恢复",
		Text: "历史记录 restart9102 需要回填到 FTS5", At: now,
	})
	st.Workers["wk-restart"] = &Worker{
		Name: "wk-restart", Kind: "codex", Thread: mainThread, Status: "done", Ended: true,
		Task: "核对 restart9102 状态", CreatedAt: now,
	}
	st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
	if err := saveState(db, st, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate an upgraded DB where search_docs/search_fts are empty and marker is unset.
	if _, err := db.Exec(`DELETE FROM search_fts; DELETE FROM search_docs; DELETE FROM kv WHERE k=?`, searchBackfillMarker); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Write a memory file on disk too.
	memDir := filepath.Join(dir, "router", "memory", "notes")
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memDir, "recovery.md"), []byte("# Recovery\n\nrestart9102 memory note\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Aborted backfill must NOT mark search_index_v1 as done.
	db1, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st1, err := loadState(db1)
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	close(stopped)
	spAbort := &Super{dir: dir, db: db1, st: st1, searchStop: stopped, searchHashes: map[string]string{}}
	spAbort.runSearchBackfill()
	var marker string
	err = db1.QueryRow(`SELECT v FROM kv WHERE k=?`, searchBackfillMarker).Scan(&marker)
	if err == nil && marker == "done" {
		t.Fatalf("aborted backfill must not mark %s=done", searchBackfillMarker)
	}
	db1.Close()

	// 2. Restarting with newSuper runs background backfill to completion.
	srv := &Server{herdr: newHerdr("", "hub", dir)}
	sp2, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("newSuper on restart: %v", err)
	}
	defer func() {
		sp2.stopSearchBackfill()
		sp2.waitForSearchBackfill()
		sp2.db.Close()
	}()
	sp2.waitForSearchBackfill()

	if err := sp2.db.QueryRow(`SELECT v FROM kv WHERE k=?`, searchBackfillMarker).Scan(&marker); err != nil || marker != "done" {
		t.Fatalf("expected %s=done after restart backfill, got marker=%q err=%v", searchBackfillMarker, marker, err)
	}
	res := mustSearchScoped(t, sp2, mainThread, "restart9102", 10, searchScopeAll, "")
	kindsFound := map[string]bool{}
	for _, h := range res.Results {
		kindsFound[h.Kind] = true
	}
	for _, want := range []string{searchKindEntry, searchKindWorker, searchKindMemory} {
		if !kindsFound[want] {
			t.Fatalf("restart backfill missing kind %q in %+v", want, res.Results)
		}
	}
}

func TestSearchPermissionIsolation(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	srv := sp.s
	routerPane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))

	// Remote paired node with its own fake herdr and machine device token.
	remoteHerdr := newFakeHerdr(t)
	const nodeID = "node-remote"
	remoteWorkerPane := remoteHerdr.add("r-worker", "Worker", "remote-ok", "codex", "/tmp")
	srv.herdr.attach(&Machine{ID: nodeID, Name: nodeID, Online: true, conn: &herdrConn{dial: remoteHerdr.dial}})

	machineToken := "machine-tok-12345"
	browserToken := "browser-tok-12345"
	srv.auths.mu.Lock()
	srv.auths.devices[hashToken(machineToken)] = &Device{ID: nodeID, Kind: "machine", Name: nodeID}
	srv.auths.devices[hashToken(browserToken)] = &Device{ID: "browser-1", Kind: "browser", Name: "Browser"}
	srv.auths.mu.Unlock()

	now := time.Now()
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "私人主聊机密 secret4410 不要外泄", At: now,
	})
	sp.st.Workers["trusted-main"] = &Worker{Name: "trusted-main", PaneID: "hub:trusted", Thread: mainThread, Status: "working", CreatedAt: now}
	sp.st.Workers["remote-ok"] = &Worker{Name: "remote-ok", Machine: nodeID, PaneID: join(remoteWorkerPane, nodeID), Thread: mainThread, Status: "working", CreatedAt: now}
	sp.st.Workers["restricted-wk"] = &Worker{Name: "restricted-wk", PaneID: "hub:restricted", Thread: mainThread, Restricted: true, Status: "working", CreatedAt: now}
	sp.st.Workers["conv-wk"] = &Worker{Name: "conv-wk", PaneID: "hub:conv", Thread: mainThread, Conv: "larkx:grp1", Status: "working", CreatedAt: now}
	sp.st.Workers["ext-thread-wk"] = &Worker{Name: "ext-thread-wk", PaneID: "hub:ext", Thread: "ext:larkx:grp1", Status: "working", CreatedAt: now}
	sp.st.Workers["lark-anchor-wk"] = &Worker{Name: "lark-anchor-wk", PaneID: "hub:lark", Thread: mainThread, LarkRequestTrigger: "t-ext", Status: "working", CreatedAt: now}
	sp.st.Workers["draft-wk"] = &Worker{Name: "draft-wk", PaneID: "hub:draft", Thread: mainThread, DraftTrigger: "t-draft", Status: "working", CreatedAt: now}
	sp.st.Workers["sub-ext-wk"] = &Worker{Name: "sub-ext-wk", PaneID: "hub:subext", Thread: mainThread, Status: "working", CreatedAt: now}
	sp.st.Workers["ended-wk"] = &Worker{Name: "ended-wk", PaneID: "hub:ended", Thread: mainThread, Status: "done", Ended: true, CreatedAt: now}
	sp.st.Threads["ext:larkx:grp2"] = &Thread{ID: "ext:larkx:grp2", Subscribers: []string{"sub-ext-wk"}, LastAt: now}
	sp.st.Triggers = []*Trigger{
		{ID: "t-main", Source: "chat", Thread: mainThread, Status: "delivered", At: now},
		{ID: "t-ext", Source: larkSource, Thread: "ext:larkx:grp1", Status: "delivered", At: now},
		{ID: "t-draft", Source: inboxDraftSource, Thread: "draft:larkx:grp1", Status: "delivered", At: now},
		{ID: "t-lark-rep", Source: "worker", Thread: mainThread, LarkRequestTrigger: "t-ext", Status: "delivered", At: now},
	}
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t-main"}}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Seed a sensitive memory note too.
	sp.ensureMemory()
	if err := os.WriteFile(filepath.Join(sp.memDir(), "notes", "private.md"), []byte("# Private\n\nsecret4410 private memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = h
	remoteWorkerToken := issueWorkerTokenForTest(t, sp, sp.st.Workers["remote-ok"])

	routes := srv.Routes()
	reqSearch := func(tok, pane, extra string) *httptest.ResponseRecorder {
		u := "/api/super/search?q=secret4410&scope=all" + extra
		if pane != "" {
			u += "&pane=" + url.QueryEscape(pane)
		}
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// Allowed callers: master, browser, hub Router (main turn), hub trusted worker, remote trusted worker.
	for _, tc := range []struct {
		name, tok, pane, extra string
	}{
		{"hub master no pane", srv.token, "", ""},
		{"browser cookie/token with workers=1", browserToken, "", "&scope=chat&workers=1"},
		{"hub Router normal turn", srv.token, routerPane, ""},
		{"hub trusted worker", srv.token, "hub:trusted", ""},
		{"remote trusted worker", remoteWorkerToken, "", ""},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			rec := reqSearch(tc.tok, tc.pane, tc.extra)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d (%s), want 200", rec.Code, rec.Body.String())
			}
			var res SearchResult
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || len(res.Results) == 0 {
				t.Fatalf("expected search hits, got res=%+v err=%v", res, err)
			}
		})
	}

	// Managed callers on paired nodes use their bound credentials.
	remoteRouterToken := launchRouterTokenForTest(t, sp, nodeID)
	sp.mu.Lock()
	sp.routerTurn = &routerTurn{Pane: sp.lastRouterLive.agent.Pane, StartedAt: now, Triggers: []string{"t-main"}}
	sp.mu.Unlock()
	if rec := reqSearch(remoteRouterToken, "", ""); rec.Code != http.StatusOK {
		t.Errorf("remote Router normal turn got %d: %s", rec.Code, rec.Body.String())
	}
	// Restore Router to hub for remaining checks.
	sp.mu.Lock()
	sp.setRouterOn("", "")
	sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{"t-main"}}
	sp.mu.Unlock()

	// Blocked callers: must receive 403 Forbidden and zero leaked data.
	for _, tc := range []struct {
		name, tok, pane string
	}{
		{"remote node without pane", machineToken, ""},
		{"remote node with worker pane", machineToken, remoteWorkerPane},
		{"restricted worker", srv.token, "hub:restricted"},
		{"extension conv worker", srv.token, "hub:conv"},
		{"external thread worker", srv.token, "hub:ext"},
		{"lark anchored worker", srv.token, "hub:lark"},
		{"draft worker", srv.token, "hub:draft"},
		{"worker subscribed to ext thread", srv.token, "hub:subext"},
		{"ended worker pane", srv.token, "hub:ended"},
		{"unrecognized pane", srv.token, "hub:stranger"},
		{"remote unrecognized pane", machineToken, "stranger:p9"},
	} {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			rec := reqSearch(tc.tok, tc.pane, "")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d (%s), want 403", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "secret4410") {
				t.Fatalf("forbidden response leaked secret: %s", rec.Body.String())
			}
		})
	}

	// Router during external / draft / Feishu report turns must be blocked (403),
	// both in active state and while Failed / retrying on the same pane.
	for _, tc := range []struct {
		name      string
		triggerID string
		failed    bool
	}{
		{"router ext turn", "t-ext", false},
		{"router ext turn failed retry", "t-ext", true},
		{"router draft turn", "t-draft", false},
		{"router draft turn failed retry", "t-draft", true},
		{"router lark report turn", "t-lark-rep", false},
		{"router lark report turn failed retry", "t-lark-rep", true},
	} {
		t.Run("deny/"+tc.name, func(t *testing.T) {
			sp.mu.Lock()
			sp.routerTurn = &routerTurn{Pane: routerPane, StartedAt: now, Triggers: []string{tc.triggerID}, Failed: tc.failed}
			sp.mu.Unlock()
			rec := reqSearch(srv.token, routerPane, "")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d (%s), want 403", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "secret4410") {
				t.Fatalf("forbidden response leaked secret: %s", rec.Body.String())
			}
		})
	}

	// Leader capability isolation: client-side leaderCLIAddress rejects search,
	// server /api/super/search rejects valid leader token with 403 (and invalid token with 401),
	// /api/leader/search returns 404.
	t.Run("deny/leader_cli_client_and_server", func(t *testing.T) {
		sp.mu.Lock()
		if sp.leaders.runs == nil {
			sp.leaders.runs = map[string]leaderRun{}
		}
		sp.leaders.runs["leader1"] = leaderRun{
			ID:             "leader1",
			RootID:         "leader1",
			Role:           "leader",
			Pane:           "leader-pane",
			State:          "running",
			Deadline:       now.Add(time.Hour),
			CapabilityHash: hashToken("capsecret"),
		}
		sp.mu.Unlock()

		t.Setenv(leaderCapabilityEnv, "leader1.capsecret")
		t.Setenv("HERDR_PANE_ID", "leader-pane")
		if _, _, err := leaderCLIAddress("/api/super/search?q=secret4410&scope=all", "leader1.capsecret"); err == nil || !strings.Contains(err.Error(), "超出当前任务的范围") {
			t.Fatalf("leaderCLIAddress(search) err = %v, want scope rejection", err)
		}
		if err := cliSearch([]string{"secret4410"}); err == nil || !strings.Contains(err.Error(), "超出当前任务的范围") {
			t.Fatalf("cliSearch under leader capability err = %v, want scope rejection", err)
		}
		recSuper := reqSearch("leader1.capsecret", "leader-pane", "")
		if recSuper.Code != http.StatusForbidden {
			t.Fatalf("GET /api/super/search with active leader token = %d (%s), want 403", recSuper.Code, recSuper.Body.String())
		}
		if strings.Contains(recSuper.Body.String(), "secret4410") {
			t.Fatalf("leader forbidden response leaked secret: %s", recSuper.Body.String())
		}
		recLeaderHdr := httptest.NewRequest(http.MethodGet, "/api/super/search?q=secret4410&scope=all", nil)
		recLeaderHdr.Header.Set("Authorization", "Bearer leader1.capsecret")
		recLeaderHdr.Header.Set("X-Collie-Leader-Pane", "leader-pane")
		rrHdr := httptest.NewRecorder()
		routes.ServeHTTP(rrHdr, recLeaderHdr)
		if rrHdr.Code != http.StatusForbidden {
			t.Fatalf("GET /api/super/search with leader header = %d (%s), want 403", rrHdr.Code, rrHdr.Body.String())
		}
		recBogus := reqSearch("leader1.wrongsecret", "leader-pane", "")
		if recBogus.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/super/search with forged token = %d, want 401", recBogus.Code)
		}
		reqLeader := httptest.NewRequest(http.MethodPost, "/api/leader/search", strings.NewReader(`{"q":"secret4410"}`))
		reqLeader.Header.Set("Authorization", "Bearer leader1.capsecret")
		reqLeader.Header.Set("X-Collie-Leader-Pane", "leader-pane")
		recLeader := httptest.NewRecorder()
		routes.ServeHTTP(recLeader, reqLeader)
		if recLeader.Code != http.StatusNotFound {
			t.Fatalf("POST /api/leader/search = %d, want 404", recLeader.Code)
		}
	})
}

func TestSearchDeleteThreadReconcilesTopicsAndSharedFiles(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	now := time.Now().Add(-time.Minute)

	sp.mu.Lock()
	sp.st.Threads["test:keep"] = &Thread{ID: "test:keep", Title: "Keep Thread", LastAt: now}
	sp.st.Threads["test:gone"] = &Thread{ID: "test:gone", Title: "Gone Thread", LastAt: now.Add(10 * time.Second)}
	eKeep := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: "test:keep", Topic: "sharedtopic88",
		Text: "keep references /tmp/shared88.txt", At: now,
	}
	eGone := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: "test:gone", Topic: "gonetopic99",
		Text: "gone references /tmp/shared88.txt and /tmp/onlygone99.txt", At: now.Add(10 * time.Second),
	}
	eGoneSharedTopic := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: "test:gone", Topic: "sharedtopic88",
		Text: "newer entry in gone thread on shared topic", At: now.Add(20 * time.Second),
	}
	sp.st.Entries = append(sp.st.Entries, eKeep, eGone, eGoneSharedTopic)
	sp.st.Workers["wk-gone-topic"] = &Worker{
		Name: "wk-gone-topic", Thread: "test:gone", Topic: "wkonlytopic77",
		Status: "done", Ended: true, CreatedAt: now.Add(5 * time.Second),
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Seed index via search.
	if r := mustSearchScoped(t, sp, "", "gonetopic99", 10, searchScopeTopic, ""); len(r.Results) != 1 {
		t.Fatalf("expected gonetopic99 before delete, got %+v", r)
	}
	if r := mustSearchScoped(t, sp, "", "wkonlytopic77", 10, searchScopeTopic, ""); len(r.Results) != 1 {
		t.Fatalf("expected wkonlytopic77 before delete, got %+v", r)
	}
	if r := mustSearchScoped(t, sp, "", "shared88.txt", 10, searchScopeFile, ""); len(r.Results) != 1 || r.Results[0].Thread != "test:gone" {
		t.Fatalf("expected shared88.txt routed to newer test:gone before delete, got %+v", r)
	}
	if r := mustSearchScoped(t, sp, "", "sharedtopic88", 10, searchScopeTopic, ""); len(r.Results) != 1 || r.Results[0].Thread != "test:gone" {
		t.Fatalf("expected sharedtopic88 routed to newer test:gone before delete, got %+v", r)
	}

	if _, err := sp.deleteThreads(context.Background(), []string{"test:gone"}, nil); err != nil {
		t.Fatalf("deleteThreads(test:gone): %v", err)
	}

	// Exclusive topic from deleted thread and exclusive worker topic must be purged.
	if r := mustSearchScoped(t, sp, "", "gonetopic99", 10, searchScopeTopic, ""); len(r.Results) != 0 {
		t.Fatalf("stale gonetopic99 remained after thread delete: %+v", r)
	}
	if r := mustSearchScoped(t, sp, "", "wkonlytopic77", 10, searchScopeTopic, ""); len(r.Results) != 0 {
		t.Fatalf("stale wkonlytopic77 remained after worker delete: %+v", r)
	}
	// Exclusive file from deleted thread must be purged.
	if r := mustSearchScoped(t, sp, "", "onlygone99.txt", 10, searchScopeFile, ""); len(r.Results) != 0 {
		t.Fatalf("stale onlygone99.txt remained after thread delete: %+v", r)
	}
	// Shared topic must survive and re-point to surviving test:keep.
	if r := mustSearchScoped(t, sp, "", "sharedtopic88", 10, searchScopeTopic, ""); len(r.Results) != 1 || r.Results[0].Thread != "test:keep" {
		t.Fatalf("sharedtopic88 must survive pointing to test:keep, got %+v", r)
	}
	// Shared file must survive and re-point to surviving test:keep.
	if r := mustSearchScoped(t, sp, "", "shared88.txt", 10, searchScopeFile, ""); len(r.Results) != 1 || r.Results[0].Thread != "test:keep" {
		t.Fatalf("shared88.txt must survive pointing to test:keep, got %+v", r)
	}
}

func TestSearchSyncStaleSnapshotDoesNotResurrectDeletedThread(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()

	sp.mu.Lock()
	sp.st.Threads["test:gone"] = &Thread{ID: "test:gone", Title: "Race Gone", LastAt: now}
	eGone := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: "test:gone", Topic: "racetopic42",
		Text: "ephemeral racetext42 with /tmp/racefile42.txt", At: now,
	}
	sp.st.Entries = append(sp.st.Entries, eGone)
	sp.changed()
	sp.mu.Unlock()

	// Pause syncPendingSearchDocs right after snapshot and before DB write,
	// delete the thread to completion (which flushes & deletes in tx), then
	// release syncPendingSearchDocs.
	paused := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	sp.searchSyncBeforeWrite = func() {
		once.Do(func() {
			close(paused)
			<-release
		})
	}

	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		sp.syncPendingSearchDocs()
	}()

	<-paused
	if _, err := sp.deleteThreads(context.Background(), []string{"test:gone"}, nil); err != nil {
		close(release)
		<-syncDone
		t.Fatalf("deleteThreads during paused sync: %v", err)
	}
	close(release)
	<-syncDone
	sp.searchSyncBeforeWrite = nil

	for _, tc := range []struct {
		scope, q string
	}{
		{searchScopeAll, "racetext42"},
		{searchScopeFile, "racefile42.txt"},
		{searchScopeTopic, "racetopic42"},
		{searchScopeTopic, "Race Gone"},
	} {
		if r := mustSearchScoped(t, sp, "", tc.q, 10, tc.scope, ""); len(r.Results) != 0 {
			t.Fatalf("deleted thread resurrected in scope=%s q=%q: %+v", tc.scope, tc.q, r)
		}
	}
}

func TestSearchQuoteOnlyDedupConsistentAcrossPageSizes(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	now := time.Now().Add(-time.Minute)

	sp.mu.Lock()
	e0 := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "older note quotepage51", At: now}
	e1 := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "primary note quotepage51", At: now.Add(10 * time.Second)}
	e2 := &Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "收到，马上跟进",
		Re: &Quote{Entry: e1.ID, Text: "primary note quotepage51"}, At: now.Add(20 * time.Second),
	}
	sp.st.Entries = append(sp.st.Entries, e0, e1, e2)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	for _, scope := range []string{searchScopeChat, searchScopeAll} {
		full := mustSearchScoped(t, sp, mainThread, "quotepage51", 10, scope, "")
		if full.Total != 2 || len(full.Results) != 2 || full.HasMore {
			t.Fatalf("scope=%s full page = %+v, want 2 hits without quote-only e2", scope, full)
		}
		var fullIDs []string
		for _, h := range full.Results {
			if h.ID == e2.ID {
				t.Fatalf("scope=%s full page included quote-only %s", scope, e2.ID)
			}
			fullIDs = append(fullIDs, h.ID)
		}

		// Paginate with limit=1 and verify identical Total, ordered IDs, and HasMore.
		var pagedIDs []string
		cursor := ""
		for page := 0; page < 5; page++ {
			r := mustSearchScoped(t, sp, mainThread, "quotepage51", 1, scope, cursor)
			if r.Total != full.Total {
				t.Fatalf("scope=%s page %d Total=%d, want %d (res=%+v)", scope, page, r.Total, full.Total, r)
			}
			for _, h := range r.Results {
				pagedIDs = append(pagedIDs, h.ID)
			}
			if !r.HasMore {
				break
			}
			if r.NextCursor == "" {
				t.Fatalf("scope=%s page %d HasMore=true with empty NextCursor", scope, page)
			}
			cursor = r.NextCursor
		}
		if strings.Join(pagedIDs, ",") != strings.Join(fullIDs, ",") {
			t.Fatalf("scope=%s limit=1 ids=%v != limit=10 ids=%v", scope, pagedIDs, fullIDs)
		}
	}
}

func TestSearchScopeAllWithExplicitThread(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	sp.mu.Lock()
	eA := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: "test:a", Text: "threadfilter73 alpha", At: now}
	eB := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: "test:b", Text: "threadfilter73 beta", At: now.Add(time.Second)}
	sp.st.Entries = append(sp.st.Entries, eA, eB)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Empty thread under scope=all searches across all threads.
	allRes := mustSearchScoped(t, sp, "", "threadfilter73", 10, searchScopeAll, "")
	if len(allRes.Results) != 2 {
		t.Fatalf("scope=all without thread = %+v, want 2 hits", allRes)
	}
	// Explicit thread under scope=all filters entry hits to that thread only.
	filtered := mustSearchScoped(t, sp, "test:a", "threadfilter73", 10, searchScopeAll, "")
	if len(filtered.Results) != 1 || filtered.Results[0].ID != eA.ID {
		t.Fatalf("scope=all with thread=test:a = %+v, want only %s", filtered, eA.ID)
	}
}

func TestSearchLatinSubstringAndPrefixRegression(t *testing.T) {
	sp, _, _ := newExtActionCLITest(t)
	srv := sp.s
	sp.ensureMemory()
	now := time.Now().Add(-time.Minute)

	sp.mu.Lock()
	eCollie := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "Collie rollout completed", At: now}
	eCamel := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "getUserByID completed", At: now.Add(10 * time.Second)}
	eQuoteOnly := &Entry{
		ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "好的收到",
		Re: &Quote{Entry: eCollie.ID, Text: "Collie rollout completed"}, At: now.Add(20 * time.Second),
	}
	sp.st.Entries = append(sp.st.Entries, eCollie, eCamel, eQuoteOnly)
	sp.st.Workers["wk-sub-check"] = &Worker{
		Name: "wk-sub-check", Thread: mainThread, Task: "Investigate Collie rollout getUserByID",
		Status: "done", Ended: true, CreatedAt: now.Add(5 * time.Second),
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if err := os.WriteFile(filepath.Join(sp.memDir(), "notes", "rollout.md"), []byte("# Rollout\n\nCollie rollout checklist for getUserByID.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	routes := srv.Routes()
	cases := []struct {
		query  string
		wantID string
	}{
		{"coll", eCollie.ID},
		{"ollie", eCollie.ID},
		{"OLLIE", eCollie.ID},
		{"ollie completed", eCollie.ID},
		{"coll*", eCollie.ID},
		{"getUs", eCamel.ID},
		{"etUs", eCamel.ID},
		{"getUser*", eCamel.ID},
	}
	for _, tc := range cases {
		t.Run("chat/"+tc.query, func(t *testing.T) {
			res := mustSearch(t, sp, mainThread, tc.query, 10)
			if res.Total != 1 || len(res.Results) != 1 || res.Results[0].ID != tc.wantID {
				t.Fatalf("Search(%q) = total=%d results=%+v, want only %s", tc.query, res.Total, res.Results, tc.wantID)
			}
			// Verify the web main-chat HTTP endpoint (?q=...&workers=1) returns the exact same hit.
			req := httptest.NewRequest(http.MethodGet, "/api/super/search?q="+url.QueryEscape(tc.query)+"&workers=1", nil)
			req.Header.Set("Authorization", "Bearer "+srv.token)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP search(%q) = %d (%s)", tc.query, rec.Code, rec.Body.String())
			}
			var apiRes SearchResult
			if err := json.Unmarshal(rec.Body.Bytes(), &apiRes); err != nil {
				t.Fatalf("decode HTTP search(%q): %v", tc.query, err)
			}
			if apiRes.Total != 1 || len(apiRes.Results) != 1 || apiRes.Results[0].ID != tc.wantID {
				t.Fatalf("HTTP search(%q) = total=%d results=%+v, want only %s", tc.query, apiRes.Total, apiRes.Results, tc.wantID)
			}
		})
	}

	// Non-chat scopes also recall Latin prefix and infix substrings.
	for _, tc := range []struct {
		scope, query string
	}{
		{searchScopeAll, "ollie"},
		{searchScopeAll, "getUs"},
		{searchScopeWorker, "ollie"},
		{searchScopeMemory, "ollie"},
		{searchScopeMemory, "getUs"},
	} {
		r := mustSearchScoped(t, sp, "", tc.query, 10, tc.scope, "")
		if len(r.Results) == 0 {
			t.Fatalf("SearchScoped(scope=%s, q=%q) returned 0 hits", tc.scope, tc.query)
		}
	}
}

func TestSearchQuoteOnlyDedupOver300ConsecutiveReplies(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	base := time.Now().Add(-10 * time.Minute)

	sp.mu.Lock()
	eParent := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "origin heavyquote300 payload", At: base}
	sp.st.Entries = append(sp.st.Entries, eParent)
	for i := 0; i < 300; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   "收到确认",
			Re:     &Quote{Entry: eParent.ID, Text: "origin heavyquote300 payload"},
			At:     base.Add(time.Duration(i+1) * time.Second),
		})
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// Exact repro: 1 parent + 300 quote-only replies; limit=10 and limit=1 must match.
	r10 := mustSearchScoped(t, sp, mainThread, "heavyquote300", 10, searchScopeChat, "")
	if r10.Total != 1 || len(r10.Results) != 1 || r10.Results[0].ID != eParent.ID || r10.HasMore || r10.NextCursor != "" {
		t.Fatalf("limit=10 got %+v, want 1 hit (%s) no more", r10, eParent.ID)
	}
	r1 := mustSearchScoped(t, sp, mainThread, "heavyquote300", 1, searchScopeChat, "")
	if r1.Total != 1 || len(r1.Results) != 1 || r1.Results[0].ID != eParent.ID || r1.HasMore || r1.NextCursor != "" {
		t.Fatalf("limit=1 got %+v, want 1 hit (%s) no more", r1, eParent.ID)
	}

	// Add an older matching entry behind eParent to verify multi-page cursor traversal past 300 suppressed rows.
	sp.mu.Lock()
	eOlder := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "earlier heavyquote300 record", At: base.Add(-time.Minute)}
	sp.st.Entries = append(sp.st.Entries, eOlder)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	p1 := mustSearchScoped(t, sp, mainThread, "heavyquote300", 1, searchScopeChat, "")
	if p1.Total != 2 || len(p1.Results) != 1 || p1.Results[0].ID != eParent.ID || !p1.HasMore || p1.NextCursor == "" {
		t.Fatalf("page 1 got %+v, want parent + hasMore + cursor", p1)
	}
	p2 := mustSearchScoped(t, sp, mainThread, "heavyquote300", 1, searchScopeChat, p1.NextCursor)
	if p2.Total != 2 || len(p2.Results) != 1 || p2.Results[0].ID != eOlder.ID || p2.HasMore || p2.NextCursor != "" {
		t.Fatalf("page 2 got %+v, want older + no more", p2)
	}
}

func TestSearchConcurrentRaceSafety(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.ensureMemory()
	now := time.Now()
	sp.mu.Lock()
	e1 := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "并发检索测试 race8801", At: now}
	sp.st.Entries = append(sp.st.Entries, e1)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				switch id % 3 {
				case 0:
					if _, err := sp.SearchScoped(mainThread, "race8801", 10, searchScopeAll, ""); err != nil {
						t.Errorf("concurrent search: %v", err)
					}
				case 1:
					sp.mu.Lock()
					sp.st.Entries = append(sp.st.Entries, &Entry{
						ID: sp.st.nextID("e"), Role: "user", Thread: mainThread,
						Text: "写入 race8801", At: time.Now(),
					})
					sp.changed()
					sp.mu.Unlock()
					sp.flush()
				case 2:
					_ = sp.Pin(e1.ID, i%2 == 0)
					sp.syncMemorySearchDocs()
				}
			}
		}(g)
	}
	wg.Wait()
}
