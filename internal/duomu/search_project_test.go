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
