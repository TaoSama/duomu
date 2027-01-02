package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lifecycleFixture(t *testing.T) *Server {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	s := withTestSuper(&Server{home: t.TempDir()}, &Super{db: db})
	t.Setenv("CODEX_HOME", filepath.Join(s.home, ".codex"))
	return s
}

func lifecyclePage(t *testing.T, s *Server, group, kind, before string) ([]sessionLifecycle, string) {
	t.Helper()
	query := url.Values{"group": {group}, "kind": {kind}, "before": {before}}
	w := httptest.NewRecorder()
	s.listLifecycle(w, httptest.NewRequest(http.MethodGet, sessionLifecyclePath+"?"+query.Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var result struct {
		Sessions []sessionLifecycle `json:"sessions"`
		Next     string             `json:"next"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result.Sessions, result.Next
}

func TestLifecyclePagesAndVersionedManualArchive(t *testing.T) {
	s := lifecycleFixture(t)
	now := time.Now()
	for i := 0; i < 23; i++ {
		s.recordStopped(&Ended{Kind: "codex", Session: fmt.Sprintf("s%d", i), Ended: now.Add(time.Duration(i) * time.Second)})
	}
	s.recordStopped(&Ended{Kind: "claude", Session: "other", Ended: now})
	page, cursor := lifecyclePage(t, s, "stopped", "codex", "")
	tail, next := lifecyclePage(t, s, "stopped", "codex", cursor)
	if len(page) != 20 || len(tail) != 3 || next != "" || page[0].Session != "s22" || tail[2].Session != "s0" {
		t.Fatalf("pages: %d and %d, next %q", len(page), len(tail), next)
	}

	mark := func(body string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.setMark(w, httptest.NewRequest(http.MethodPost, "/api/marks", strings.NewReader(body)))
		if w.Code != status {
			t.Fatalf("setMark: %d %s", w.Code, w.Body)
		}
	}
	mark(`{"key":"|codex|s22","collie_archived":true,"archive":{"name":"Session title"}}`, http.StatusOK)
	mark(`{"key":"|claude|manual-only","collie_archived":true,"archive":{"name":"Before stopping","cwd":"/work"}}`, http.StatusOK)
	archived, _ := lifecyclePage(t, s, "archived", "", "")
	if len(archived) != 2 {
		t.Fatalf("archived: %+v", archived)
	}
	var row sessionLifecycle
	for _, current := range archived {
		if current.Session == "s22" {
			row = current
		}
	}
	if row.ID != page[0].ID || row.StoppedAt.IsZero() || row.ArchivedAt.IsZero() {
		t.Fatalf("archive lost stable identity or stopped origin: %+v", row)
	}
	mark(`{"key":"|codex|s22","collie_archived":true}`, http.StatusOK)
	mark(fmt.Sprintf(`{"key":"|codex|s22","collie_archived":false,"expected_version":%d}`, row.Version), http.StatusConflict)
	mark(fmt.Sprintf(`{"key":"|codex|s22","collie_archived":false,"expected_version":%d}`, row.Version+1), http.StatusOK)
	page, _ = lifecyclePage(t, s, "stopped", "codex", "")
	if page[0].ID != row.ID {
		t.Fatalf("restored record changed identity: %+v", page[0])
	}

	s.recordSessionRunning("codex", "", "s22")
	page, _ = lifecyclePage(t, s, "stopped", "codex", "")
	if page[0].ID == row.ID {
		t.Fatal("live session remained stopped")
	}
}

func TestCodexNativeArchiveListsAndReadsRollout(t *testing.T) {
	s := lifecycleFixture(t)
	const id = "38d7f3d4-6dda-405f-9712-31eaed874f33"
	archive := filepath.Join(s.codexHome(), "archived_sessions")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(archive, "rollout-2026-10-30T15-01-03-"+id+".jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"agent_message\",\"message\":\"A response\"}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, _ := lifecyclePage(t, s, "archived", "", "")
	if len(rows) != 1 || rows[0].Session != id || rows[0].NativeAt.IsZero() || !rows[0].ArchivedAt.IsZero() {
		t.Fatalf("native archive list: %+v", rows)
	}
	got, format := s.findTranscript("codex", "id", id, "", "")
	if got != path || format != "codex" {
		t.Fatalf("archived transcript lookup: %q, %q", got, format)
	}
	if err := s.saveNativeArchiveSnapshot(t.Context(), nativeArchiveSnapshot{}); err != nil {
		t.Fatal(err)
	}
	rows, _ = lifecyclePage(t, s, "archived", "", "")
	if len(rows) != 0 {
		t.Fatalf("native archive remained after a fresh empty snapshot: %+v", rows)
	}
}

func TestLifecycleMigratesExistingMarksAndHistory(t *testing.T) {
	s := lifecycleFixture(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	marks := fmt.Sprintf(`{"|claude|old":{"collie_archived":true,"unread":true,"at":%q,"archive":{"name":"Old archive"}}}`, now)
	history := fmt.Sprintf(`[{"id":"old-random","kind":"claude","session":"stopped","ended":%q}]`, now)
	if _, err := s.currentSuper().db.Exec(`DELETE FROM kv WHERE k='session_lifecycle_migrated';
		INSERT INTO kv (k,v) VALUES('session_marks',?),('ended_sessions',?)`, marks, history); err != nil {
		t.Fatal(err)
	}
	if err := migrateSessionLifecycle(s.currentSuper().db); err != nil {
		t.Fatal(err)
	}
	if err := migrateSessionLifecycle(s.currentSuper().db); err != nil {
		t.Fatal(err)
	}
	archived, _ := lifecyclePage(t, s, "archived", "", "")
	stopped, _ := lifecyclePage(t, s, "stopped", "", "")
	if len(archived) != 1 || archived[0].Title != "Old archive" || len(stopped) != 1 || stopped[0].ID == "old-random" {
		t.Fatalf("migration: %v %v", archived, stopped)
	}
}

func TestNativeArchiveCombinesCodexIndexAndLegacyRollouts(t *testing.T) {
	s := lifecycleFixture(t)
	const indexed = "38d7f3d4-6dda-405f-9712-31eaed874f31"
	const unarchived = "38d7f3d4-6dda-405f-9712-31eaed874f32"
	const legacy = "38d7f3d4-6dda-405f-9712-31eaed874f33"
	archive := filepath.Join(s.codexHome(), "archived_sessions")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{indexed, unarchived, legacy} {
		name := filepath.Join(archive, "rollout-2026-10-30T15-01-03-"+id+".jsonl")
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(s.codexHome(), "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = db.Exec(`CREATE TABLE threads(id TEXT, archived INTEGER, title TEXT, cwd TEXT, updated_at_ms INTEGER);
		INSERT INTO threads VALUES(?,1,'Indexed archive','/project',1000),(?,0,'Restored','/project',1000)`, indexed, unarchived)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.refreshNativeArchiveInventory(ctx)
	rows, _ := lifecyclePage(t, s, "archived", "codex", "")
	if len(rows) != 2 || rows[0].Session != legacy || rows[1].Title != "Indexed archive" {
		t.Fatalf("merged native archives after a cancelled request: %+v", rows)
	}
}

func TestNativeArchiveKeepsRecordsFromIncompleteEngine(t *testing.T) {
	s := lifecycleFixture(t)
	ctx := t.Context()
	first := nativeArchiveSnapshot{rows: []nativeArchive{{Kind: "agy", ID: "agy-session", At: 1}, {Kind: "codex", ID: "codex-session", At: 1}}}
	if err := s.saveNativeArchiveSnapshot(ctx, first); err != nil {
		t.Fatal(err)
	}
	partial := nativeArchiveSnapshot{incomplete: []string{"agy"}}
	if err := s.saveNativeArchiveSnapshot(ctx, partial); err != nil {
		t.Fatal(err)
	}
	s.nativeInventory.at = time.Now()
	rows, _ := lifecyclePage(t, s, "archived", "", "")
	if len(rows) != 1 || rows[0].Kind != "agy" {
		t.Fatalf("incomplete snapshot cleared the wrong records: %+v", rows)
	}
}

func TestNativeArchiveNodePaginationRetriesChangedIndex(t *testing.T) {
	s := lifecycleFixture(t)
	s.nativeIndex.catalog.incomplete = []string{"agy"}
	for i := range nativeArchivePageSize + 1 {
		s.nativeIndex.catalog.rows = append(s.nativeIndex.catalog.rows, nativeArchive{Kind: "codex", ID: fmt.Sprintf("row-%d", i), At: 1})
	}
	s.nativeIndex.at = time.Now()
	firstPages := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if req.URL.Query().Get("start") == "" {
			firstPages++
		} else if firstPages == 1 {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "index changed"})
			return w.Result(), nil
		}
		s.nodeNativeArchives(w, req)
		return w.Result(), nil
	})}
	result, err := fetchNodeArchives(t.Context(), client)
	if err != nil || len(result.rows) != nativeArchivePageSize+1 || firstPages != 2 ||
		len(result.incomplete) != 1 || result.incomplete[0] != "agy" {
		t.Fatalf("paginated native archives: %d rows, %d starts, incomplete %v, %v", len(result.rows), firstPages, result.incomplete, err)
	}
}

func TestLifecycleCountsAndRecordedStopReason(t *testing.T) {
	s := lifecycleFixture(t)
	s.recordStopped(&Ended{Kind: "claude", Session: "failed", Ended: time.Now(), StopReason: "runtime_error"})
	if err := writeLocalArchive(t.Context(), s.currentSuper().db, "|codex|manual", nil, 1); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.lifecycleCounts(w, httptest.NewRequest(http.MethodGet, sessionLifecyclePath+"/counts?kind=claude", nil))
	var counts map[string]int
	if err := json.Unmarshal(w.Body.Bytes(), &counts); w.Code != 200 || err != nil || counts["stopped"] != 1 || counts["archived"] != 0 {
		t.Fatalf("filtered counts: %d %s, %v", w.Code, w.Body.String(), err)
	}
	rows, _ := lifecyclePage(t, s, "stopped", "", "")
	if len(rows) != 1 || rows[0].StopReason != "runtime_error" {
		t.Fatalf("stored stop reason: %+v", rows)
	}
}

func TestAgyNativeArchiveUsesMetadataWhenOtherEngineFails(t *testing.T) {
	s := lifecycleFixture(t)
	root := filepath.Join(s.home, ".gemini", "antigravity")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	agy, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := agy.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = agy.Exec(`CREATE TABLE conversations_fts(conversation_id TEXT, chunk_index INTEGER, archived INTEGER);
		CREATE TABLE conversation_summaries(conversation_id TEXT, title TEXT, preview TEXT, workspace_uris TEXT, last_modified_time TEXT);
		INSERT INTO conversations_fts VALUES('archived',-1,1),('active',-1,0);
		INSERT INTO conversation_summaries VALUES('archived','','Summary','["file:///project"]','2026-11-01 12:00:00');`)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.codexHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.codexHome(), "state_5.sqlite"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog := s.readNativeArchives(t.Context())
	if len(catalog.incomplete) != 1 || catalog.incomplete[0] != "codex" || len(catalog.rows) != 1 {
		t.Fatalf("partial native catalog: %+v", catalog)
	}
	row := catalog.rows[0]
	if row.Title != "Summary" || row.Cwd != "/project" || row.Surface != surfaceDesktop ||
		row.At != time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("Antigravity archive metadata: %+v", row)
	}
}

func TestLifecycleTracksSuccessfulArchiveWritesThroughOlderNode(t *testing.T) {
	s := lifecycleFixture(t)
	s.herdr = newHerdr("", "hub", s.home)
	const machine, id = "node", "session"
	const key = machine + "|codex|" + id
	if err := writeLocalArchive(t.Context(), s.currentSuper().db, key, nil, 1); err != nil {
		t.Fatal(err)
	}
	s.herdr.attach(&Machine{ID: machine, Online: true, client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["kind"] != "codex" {
			t.Fatalf("forwarded archive body: %+v, %v", body, err)
		}
		w := httptest.NewRecorder()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "note": ""})
		return w.Result(), nil
	})}})
	mux := http.NewServeMux()
	for _, route := range []string{sessionArchiveRoute, sessionUnarchiveRoute} {
		mux.Handle(route, s.routed(func(http.ResponseWriter, *http.Request) {
			t.Fatal("archive request handled on the hub")
		}))
	}
	for _, action := range []string{"archive", "unarchive"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"@"+machine+"/"+action, strings.NewReader(`{"kind":"codex"}`)))
		var at int64
		err := s.currentSuper().db.QueryRow(`SELECT native FROM session_lifecycle WHERE key=?`, key).Scan(&at)
		if w.Code != 200 || err != nil || (at > 0) != (action == "archive") {
			t.Fatalf("%s through older node: %d %s, native=%d, %v", action, w.Code, w.Body, at, err)
		}
	}
}

func TestLifecycleCountsReadOnlyTheHubCatalog(t *testing.T) {
	s := lifecycleFixture(t)
	const id = "38d7f3d4-6dda-405f-9712-31eaed874f33"
	archiveDir := filepath.Join(s.codexHome(), "archived_sessions")
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveDir, "rollout-2026-10-30T15-01-03-"+id+".jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	archiveCount := func() int {
		t.Helper()
		w := httptest.NewRecorder()
		s.lifecycleCounts(w, httptest.NewRequest(http.MethodGet, sessionLifecyclePath+"/counts?kind=codex", nil))
		var result map[string]int
		if err := json.Unmarshal(w.Body.Bytes(), &result); w.Code != http.StatusOK || err != nil {
			t.Fatalf("counts: %d %s: %v", w.Code, w.Body.String(), err)
		}
		return result["archived"]
	}
	lifecyclePage(t, s, "stopped", "codex", "")
	if got := archiveCount(); got != 0 {
		t.Fatalf("counts or stopped list enumerated native archives: %d", got)
	}
	rows, _ := lifecyclePage(t, s, "archived", "codex", "")
	if got := archiveCount(); len(rows) != 1 || rows[0].Session != id || got != 1 {
		t.Fatalf("archive list did not refresh the Hub catalog: rows=%+v count=%d", rows, got)
	}
}
