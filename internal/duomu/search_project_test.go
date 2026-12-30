package duomu

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestStrictProjectSearchIsolationAcrossChatMemoryAndWorkers(t *testing.T) {
	sp, _, call := newProjectScopeTestEnv(t)

	// Map topic-a -> alpha, topic-b -> beta.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "topic-a",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "topic-b",
		Project: "beta",
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	sp.mu.Lock()
	eAlpha := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Topic:  "topic-a",
		Cwd:    "/work/alpha",
		Text:   "Investigate sharedtoken timeout in alpha service",
		At:     now.Add(-3 * time.Minute),
	}
	// Topic-linked entry with empty Cwd must still resolve project via topic->project mapping during saveState.
	eAlphaTopicOnly := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "collie",
		Thread: mainThread,
		Topic:  "topic-a",
		Text:   "Follow-up sharedtoken finding bound by topic only",
		At:     now.Add(-2 * time.Minute),
	}
	eBeta := &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "user",
		Thread: mainThread,
		Topic:  "topic-b",
		Cwd:    "/work/beta",
		Text:   "Investigate sharedtoken timeout in beta service",
		At:     now.Add(-1 * time.Minute),
	}
	sp.st.Entries = append(sp.st.Entries, eAlpha, eAlphaTopicOnly, eBeta)
	sp.st.Workers["wk-alpha"] = &Worker{
		Name:      "wk-alpha",
		Kind:      "claude",
		Thread:    mainThread,
		Topic:     "topic-a",
		Cwd:       "/work/alpha",
		PaneID:    "p-alpha",
		Status:    "working",
		Task:      "Fix sharedtoken timeout in alpha",
		CreatedAt: now.Add(-2 * time.Minute),
	}
	sp.st.Workers["wk-beta"] = &Worker{
		Name:      "wk-beta",
		Kind:      "claude",
		Thread:    mainThread,
		Topic:     "topic-b",
		Cwd:       "/work/beta",
		PaneID:    "p-beta",
		Status:    "working",
		Task:      "Fix sharedtoken timeout in beta",
		CreatedAt: now.Add(-1 * time.Minute),
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	writeTestMemNote(t, sp, "notes/alpha.md", "# alpha\n- sharedtoken retry rule for alpha\n")
	writeTestMemNote(t, sp, "notes/beta.md", "# beta\n- sharedtoken secret rule for beta\n")

	// 1. Non-strict search sees all three entries (two alpha + one beta).
	allChat, err := sp.SearchScoped(mainThread, "sharedtoken", 20, searchScopeChat, "")
	if err != nil {
		t.Fatalf("SearchScoped: %v", err)
	}
	if len(allChat.Results) != 3 {
		t.Fatalf("non-strict chat hits = %d, want 3", len(allChat.Results))
	}

	// 2. Strict search on alpha isolates chat entries strictly to alpha (including topic-only empty-Cwd entry).
	alphaChat, err := sp.SearchScopedWithOptions(mainThread, "sharedtoken", 20, searchScopeChat, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("SearchScopedWithOptions chat: %v", err)
	}
	if len(alphaChat.Results) != 2 {
		t.Fatalf("strict alpha chat results = %+v, want 2 alpha entries", alphaChat.Results)
	}
	for _, r := range alphaChat.Results {
		if r.ID == eBeta.ID {
			t.Fatalf("strict alpha search leaked beta entry: %+v", r)
		}
	}

	// 3. Strict search on alpha isolates memory docs strictly to notes/alpha.md.
	alphaMem, err := sp.SearchScopedWithOptions("", "sharedtoken", 20, searchScopeMemory, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("SearchScopedWithOptions memory: %v", err)
	}
	if len(alphaMem.Results) != 1 || alphaMem.Results[0].ID != "notes/alpha.md" {
		t.Fatalf("strict alpha memory results = %+v, want only notes/alpha.md", alphaMem.Results)
	}

	// 4. Strict BrowseChat isolates empty-query chat browse to alpha.
	browseAlpha, err := sp.BrowseChatWithOptions(mainThread, 20, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("BrowseChatWithOptions: %v", err)
	}
	if len(browseAlpha.Results) != 2 {
		t.Fatalf("strict alpha browse results = %+v, want 2 alpha entries", browseAlpha.Results)
	}
	for _, r := range browseAlpha.Results {
		if r.ID == eBeta.ID {
			t.Fatalf("strict alpha browse leaked beta entry: %+v", r)
		}
	}

	// 5. HTTP GET /api/super/search?q=sharedtoken&project=alpha&strict_project_scope=1&workers=1 isolates both chat and workers.
	q := url.Values{
		"q":                    {"sharedtoken"},
		"scope":                {"chat"},
		"workers":              {"1"},
		"project":              {"alpha"},
		"strict_project_scope": {"1"},
	}
	rec := call("GET", "/api/super/search?"+q.Encode(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super/search status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp SearchResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode search response: %v", err)
	}
	if !resp.StrictProjectScope || resp.Project != "alpha" {
		t.Fatalf("expected strict metadata in response: %+v", resp)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("HTTP strict chat results = %+v, want 2 alpha entries", resp.Results)
	}
	for _, r := range resp.Results {
		if r.ID == eBeta.ID {
			t.Fatalf("HTTP strict alpha search leaked beta entry: %+v", r)
		}
	}
	if len(resp.Workers) != 1 || resp.Workers[0].Name != "wk-alpha" {
		t.Fatalf("HTTP strict workers = %+v, want only wk-alpha", resp.Workers)
	}
}

func TestOpenDBMigratesLegacySearchDocsWithoutProjectColumn(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE search_docs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		doc_id TEXT NOT NULL UNIQUE,
		kind TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		body TEXT NOT NULL DEFAULT '',
		meta TEXT NOT NULL DEFAULT '',
		route_json TEXT NOT NULL DEFAULT '{}',
		ts INTEGER NOT NULL DEFAULT 0,
		boost REAL NOT NULL DEFAULT 0,
		hash TEXT NOT NULL DEFAULT ''
	);`)
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB failed on legacy search_docs: %v", err)
	}
	defer db.Close()

	var has int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_docs') WHERE name='project'`).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if has != 1 {
		t.Fatalf("expected project column migrated, got count=%d", has)
	}
}

func TestStrictProjectSearchRejectsAmbiguousSharedTopicConflictsAndInvalidProject(t *testing.T) {
	sp, _, call := newProjectScopeTestEnv(t)

	// Explicitly bind topic-alpha -> alpha. Leave shared-sprint UNBOUND across alpha & beta.
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:               "project",
		Name:               "alpha",
		StrictProjectScope: boolPtr(true),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.SetProjectScopeConfig(ProjectScopeConfig{
		Kind:    "topic",
		Name:    "topic-alpha",
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	sp.mu.Lock()
	// Shared unconfigured topic spanning alpha, beta, and an entry with no Cwd.
	eSharedAlpha := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "shared-sprint", Cwd: "/work/alpha", Text: "ambigtoken alpha task", At: now.Add(-5 * time.Minute)}
	eSharedBeta := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "shared-sprint", Cwd: "/work/beta", Text: "ambigtoken beta task", At: now.Add(-4 * time.Minute)}
	eSharedNoCwd := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Topic: "shared-sprint", Text: "ambigtoken shared summary without cwd", At: now.Add(-3 * time.Minute)}
	// Conflicting entity: topic explicitly bound to alpha, but Cwd is beta -> excluded from BOTH strict alpha and strict beta.
	eConflict := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "topic-alpha", Cwd: "/work/beta", Text: "ambigtoken conflicting cwd vs topic", At: now.Add(-2 * time.Minute)}
	sp.st.Entries = append(sp.st.Entries, eSharedAlpha, eSharedBeta, eSharedNoCwd, eConflict)

	sp.st.Workers["wk-shared-alpha"] = &Worker{Name: "wk-shared-alpha", Kind: "claude", Thread: mainThread, Topic: "shared-sprint", Cwd: "/work/alpha", PaneID: "p-sa", Status: "working", Task: "ambigtoken alpha worker", CreatedAt: now.Add(-5 * time.Minute)}
	sp.st.Workers["wk-shared-beta"] = &Worker{Name: "wk-shared-beta", Kind: "claude", Thread: mainThread, Topic: "shared-sprint", Cwd: "/work/beta", PaneID: "p-sb", Status: "working", Task: "ambigtoken beta worker", CreatedAt: now.Add(-4 * time.Minute)}
	sp.st.Workers["wk-conflict"] = &Worker{Name: "wk-conflict", Kind: "claude", Thread: mainThread, Topic: "topic-alpha", Cwd: "/work/beta", PaneID: "p-cf", Status: "working", Task: "ambigtoken conflict worker", CreatedAt: now.Add(-2 * time.Minute)}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// 1. Strict alpha finds ONLY eSharedAlpha (not eSharedBeta, not eSharedNoCwd, not eConflict).
	alphaRes, err := sp.SearchScopedWithOptions(mainThread, "ambigtoken", 20, searchScopeChat, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("strict alpha search: %v", err)
	}
	if len(alphaRes.Results) != 1 || alphaRes.Results[0].ID != eSharedAlpha.ID {
		t.Fatalf("strict alpha results = %+v, want only %s", alphaRes.Results, eSharedAlpha.ID)
	}

	// 2. Strict beta finds ONLY eSharedBeta (not eConflict whose topic is alpha).
	betaRes, err := sp.SearchScopedWithOptions(mainThread, "ambigtoken", 20, searchScopeChat, "", searchOptions{
		Project:            "beta",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("strict beta search: %v", err)
	}
	if len(betaRes.Results) != 1 || betaRes.Results[0].ID != eSharedBeta.ID {
		t.Fatalf("strict beta results = %+v, want only %s", betaRes.Results, eSharedBeta.ID)
	}

	// 3. HTTP strict search rejects missing or invalid project name with 400 (never falls back to global).
	for _, rawQ := range []string{
		"q=ambigtoken&strict_project_scope=1",
		"q=ambigtoken&strict_project_scope=1&project=../bad",
		"browse=1&strict_project_scope=1&project=",
	} {
		rec := call("GET", "/api/super/search?"+rawQ, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/super/search?%s status=%d, want 400 body=%s", rawQ, rec.Code, rec.Body.String())
		}
	}

	// 4. Authoritative bookmark project attribution: alpha entry -> "alpha"; conflict & unknown -> "".
	for _, bmReq := range []map[string]any{
		{"title": "Alpha BM", "content": "alpha note", "source_entry_id": eSharedAlpha.ID, "source_topic": "shared-sprint"},
		{"title": "Conflict BM", "content": "conflict note", "source_entry_id": eConflict.ID, "source_topic": "topic-alpha"},
		{"title": "Unknown BM", "content": "alpha keyword in title only", "tags": []string{"alpha"}, "source_topic": "shared-sprint"},
	} {
		rec := call("POST", "/api/super/bookmarks", bmReq)
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/super/bookmarks status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	listRec := call("GET", "/api/super/bookmarks", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/super/bookmarks status=%d", listRec.Code)
	}
	var bmResp struct {
		Items []Bookmark `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &bmResp); err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]string{}
	for _, b := range bmResp.Items {
		byTitle[b.Title] = b.Project
	}
	if byTitle["Alpha BM"] != "alpha" {
		t.Fatalf("Alpha BM project = %q, want alpha", byTitle["Alpha BM"])
	}
	if byTitle["Conflict BM"] != "" {
		t.Fatalf("Conflict BM project = %q, want empty (excluded on conflict)", byTitle["Conflict BM"])
	}
	if byTitle["Unknown BM"] != "" {
		t.Fatalf("Unknown BM project = %q, want empty (shared topic + tag/title guess excluded)", byTitle["Unknown BM"])
	}
}

func TestLegacySearchIndexV1DoneBackfillsHistoricalProjectAttribution(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a legacy historical entry + search_docs row with project='' AND
	// mark search_index_v1='done' (WITHOUT search_index_project_v1).
	histEntry := &Entry{
		ID:     "e1",
		Role:   "user",
		Thread: mainThread,
		Topic:  "legacy-alpha",
		Cwd:    "/work/alpha",
		Text:   "historical legacytoken message before upgrade",
		At:     time.Now().Add(-72 * time.Hour),
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeEntry(tx, histEntry); err != nil {
		t.Fatal(err)
	}
	legacyDoc := searchDocForEntry(histEntry, nil)
	legacyDoc.Project = ""
	legacyDoc = legacyDoc.withHash()
	if err := upsertSearchDoc(tx, legacyDoc); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?, 'done') ON CONFLICT(k) DO UPDATE SET v=excluded.v`, searchBackfillMarker); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	// First startup after upgrade: backfill MUST run because search_index_project_v1 is absent.
	sp, err := openTestSuper(t, nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Force entry outside in-memory working set to prove backfill reads from SQLite history.
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.mu.Unlock()
	sp.startSearchBackfill()
	sp.waitForSearchBackfill()

	strictRes, err := sp.SearchScopedWithOptions(mainThread, "legacytoken", 20, searchScopeChat, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("first upgrade strict search: %v", err)
	}
	if len(strictRes.Results) != 1 || strictRes.Results[0].ID != "e1" {
		t.Fatalf("expected historical entry e1 after project backfill, got %+v", strictRes.Results)
	}
	if !searchBackfillMarkersComplete(sp.db) {
		t.Fatalf("expected both search_index_v1 and search_index_project_v1 marked done")
	}
	sp.stopSearchBackfill()
	_ = sp.db.Close()

	// Reopen: markers are complete, backfill is skipped, and strict search still finds e1.
	sp2, err := openTestSuper(t, nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sp2.stopSearchBackfill()
		_ = sp2.db.Close()
	}()
	if !searchBackfillMarkersComplete(sp2.db) {
		t.Fatalf("expected markers complete on reopen")
	}
	sp2.startSearchBackfill()
	sp2.waitForSearchBackfill()
	strictRes2, err := sp2.SearchScopedWithOptions(mainThread, "legacytoken", 20, searchScopeChat, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	if err != nil {
		t.Fatalf("reopen strict search: %v", err)
	}
	if len(strictRes2.Results) != 1 || strictRes2.Results[0].ID != "e1" {
		t.Fatalf("expected historical entry e1 on reopen, got %+v", strictRes2.Results)
	}
}
