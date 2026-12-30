package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// mustSearchScoped runs SearchScoped and fails the test when the search returns
// a DB/FTS error.
func mustSearchScoped(t *testing.T, sp *Super, thread, query string, limit int, scope, cursor string) SearchResult {
	t.Helper()
	res, err := sp.SearchScoped(thread, query, limit, scope, cursor)
	if err != nil {
		t.Fatalf("SearchScoped(scope=%q, q=%q): %v", scope, query, err)
	}
	return res
}

func mustSearch(t *testing.T, sp *Super, thread, query string, limit int) SearchResult {
	t.Helper()
	return mustSearchScoped(t, sp, thread, query, limit, searchScopeChat, "")
}

// searchFTSCreateSQL mirrors the search_fts table in the schema; the backfill
// retry test drops the table to inject a fault and recreates it to recover.
const searchFTSCreateSQL = `CREATE VIRTUAL TABLE IF NOT EXISTS search_fts USING fts5(
	doc_id UNINDEXED,
	kind UNINDEXED,
	title,
	meta,
	body,
	content='',
	contentless_delete=1,
	tokenize='unicode61 remove_diacritics 2'
)`

// TestSearchScopedPropagatesDBAndFTSErrors requires database and FTS5 query
// failures to surface as Go errors instead of an empty SearchResult.
func TestSearchScopedPropagatesDBAndFTSErrors(t *testing.T) {
	t.Run("closed database", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		_, err := sp.SearchScoped(mainThread, "qz-db-err-5517", 10, searchScopeChat, "")
		if err == nil {
			t.Fatal("SearchScoped on a closed database returned nil error, want DB error")
		}
	})

	t.Run("missing fts table", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		if _, err := db.Exec(`DROP TABLE search_fts`); err != nil {
			t.Fatal(err)
		}
		_, err := sp.SearchScoped(mainThread, "qz-fts-err-5518", 10, searchScopeAll, "")
		if err == nil {
			t.Fatal("SearchScoped with missing search_fts returned nil error, want FTS error")
		}
		if !strings.Contains(err.Error(), "search_fts") {
			t.Fatalf("error %q should mention search_fts", err.Error())
		}
	})

	t.Run("blank query does not touch the database", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		res, err := sp.SearchScoped(mainThread, "   ", 10, searchScopeChat, "")
		if err != nil {
			t.Fatalf("blank query should short-circuit before DB access: %v", err)
		}
		if len(res.Results) != 0 {
			t.Fatalf("blank query returned %d results, want 0", len(res.Results))
		}
	})
}

// TestSuperSearchHTTP5xxAndCLINonZero verifies the error surfaces as HTTP 5xx
// with an error body and that the CLI search path returns the error (the
// production cliDo maps non-2xx responses to a command error, and the CLI
// dispatcher exits non-zero).
func TestSuperSearchHTTP5xxAndCLINonZero(t *testing.T) {
	_, db, call := newPendingTestEnv(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	q := "qz-http-5xx-5519"
	rec := call("GET", "/api/super/search?q="+url.QueryEscape(q)+"&scope=all", nil)
	if rec.Code < 500 {
		t.Fatalf("GET /api/super/search with broken db = %d, want 5xx; body=%s", rec.Code, rec.Body.String())
	}
	var errBody struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody.Error == "" {
		t.Fatalf("5xx response should carry a non-empty {error}: %s", rec.Body.String())
	}
	serverErr := errBody.Error

	// Same mapping as cliDo: non-2xx becomes a returned error carrying the
	// server's JSON error message.
	cliCallStub := func(method, path string, _ any) ([]byte, error) {
		r := call(method, path, nil)
		if r.Code >= 300 {
			return nil, fmt.Errorf("%s", serverErr)
		}
		return r.Body.Bytes(), nil
	}
	var out bytes.Buffer
	err := runSearchCLI([]string{q}, cliCallStub, &out)
	if err == nil {
		t.Fatalf("collie search against a 5xx response should fail, output=%q", out.String())
	}
	if !strings.Contains(err.Error(), serverErr) {
		t.Fatalf("CLI error %q should contain server error %q", err.Error(), serverErr)
	}
}

// TestSearchBackfillRetriesAfterFailureAndConverges proves a failed backfill
// attempt does not permanently disable indexing: the loop backs off (a
// one-millisecond base delay keeps the test fast), retries, and completes once
// the injected FTS fault is repaired.
func TestSearchBackfillRetriesAfterFailureAndConverges(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().Add(-time.Hour)
	st := defaultState()
	st.Entries = append(st.Entries, &Entry{
		ID: "e-retry-1", Role: "collie", Thread: mainThread, Topic: "回填重试",
		Text: "backfill retry convergence token zxretry7721", At: now,
	})
	st.Workers["wk-retry"] = &Worker{
		Name: "wk-retry", Kind: "codex", Thread: mainThread, Status: "done", Ended: true,
		Task: "核对 zxretry7721 回填", CreatedAt: now,
	}
	st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
	if err := saveState(db, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM search_fts; DELETE FROM search_docs; DELETE FROM kv WHERE k=?`, searchBackfillMarker); err != nil {
		t.Fatal(err)
	}
	// Inject a fault that makes the first full backfill attempt fail while
	// leaving the database itself usable for recovery.
	if _, err := db.Exec(`DROP TABLE search_fts`); err != nil {
		t.Fatal(err)
	}
	st1, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp := &Super{
		dir:                     dir,
		db:                      db,
		st:                      st1,
		searchStop:              make(chan struct{}),
		searchHashes:            map[string]string{},
		searchBackfillRetryBase: time.Millisecond,
	}

	var hookMu sync.Mutex
	failedAttempts := 0
	var firstFailure string
	sp.searchBackfillRetryHook = func(attempt int, hookErr error) {
		hookMu.Lock()
		failedAttempts++
		if attempt == 1 {
			firstFailure = hookErr.Error()
		}
		hookMu.Unlock()
		if attempt == 1 {
			if _, err := db.Exec(searchFTSCreateSQL); err != nil {
				t.Errorf("recreate search_fts after first failure: %v", err)
			}
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.runSearchBackfillLoop(sp.searchBackfillFirstDone)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		sp.stopSearchBackfill()
		<-done
		t.Fatal("backfill retry loop did not converge within 30s")
	}

	var marker string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, searchBackfillMarker).Scan(&marker); err != nil || marker != "done" {
		t.Fatalf("marker after retry convergence = %q, err=%v", marker, err)
	}
	hookMu.Lock()
	gotAttempts := failedAttempts
	gotFirst := firstFailure
	hookMu.Unlock()
	if gotAttempts < 1 {
		t.Fatal("expected at least one failed backfill attempt followed by a retry")
	}
	if !strings.Contains(gotFirst, "search_fts") {
		t.Fatalf("first failure should mention search_fts, got %q", gotFirst)
	}
	res, err := sp.SearchScoped(mainThread, "zxretry7721", 10, searchScopeAll, "")
	if err != nil {
		t.Fatalf("search after converged backfill: %v", err)
	}
	if len(res.Results) == 0 {
		t.Fatalf("retried backfill did not index the seeded entry: %+v", res)
	}
	sp.stopSearchBackfill()
}

// TestSearchBackfillLoopStopsOnShutdown ensures the retry loop exits promptly
// when stopSearchBackfill closes the shutdown channel, even while waiting out
// the backoff.
func TestSearchBackfillLoopStopsOnShutdown(t *testing.T) {
	sp := &Super{
		searchStop:              make(chan struct{}),
		searchBackfillRetryBase: time.Hour, // long backoff; shutdown must interrupt it
	}
	// runSearchBackfill on a nil db would panic; close the stop channel before
	// the loop starts so its first check returns.
	sp.stopSearchBackfill()
	done := make(chan struct{})
	go func() {
		defer close(done)
		sp.runSearchBackfillLoop(sp.searchBackfillFirstDone)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("backfill retry loop did not exit after stop")
	}
}

// TestSearchBackfillEmptyDBMarkerFailureRetries covers the empty-database
// startup path in startSearchBackfill: a marker write failure must not close
// searchBackfillDone and give up; the failure enters the retry loop, the
// channel stays open while the first attempt failed, and it closes only after
// the marker is durably written on a later attempt.
func TestSearchBackfillEmptyDBMarkerFailureRetries(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Drop kv so the first backfill attempt can neither read the marker nor
	// write the completion marker.
	if _, err := db.Exec(`DROP TABLE kv`); err != nil {
		t.Fatal(err)
	}
	sp := &Super{
		dir:                     dir,
		db:                      db,
		st:                      defaultState(),
		searchStop:              make(chan struct{}),
		searchHashes:            map[string]string{},
		searchBackfillRetryBase: time.Millisecond,
	}

	var hookMu sync.Mutex
	failedAttempts := 0
	doneOpenDuringFailure := false
	firstDoneClosedDuringFailure := false
	sp.searchBackfillRetryHook = func(attempt int, hookErr error) {
		hookMu.Lock()
		failedAttempts++
		if attempt == 1 {
			doneOpenDuringFailure = !sp.searchBackfillIdle()
			select {
			case <-sp.searchBackfillFirstDone:
				firstDoneClosedDuringFailure = true
			default:
			}
		}
		hookMu.Unlock()
		if attempt == 1 {
			// Repair the injected fault; the next retry must write the marker.
			if _, err := db.Exec(`CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)`); err != nil {
				t.Errorf("recreate kv after first failure: %v", err)
			}
		}
	}

	sp.startSearchBackfill()
	if sp.searchBackfillDone == nil {
		t.Fatal("startSearchBackfill did not publish searchBackfillDone")
	}
	select {
	case <-sp.searchBackfillDone:
	case <-time.After(30 * time.Second):
		sp.stopSearchBackfill()
		t.Fatal("empty-db backfill retry loop did not finish within 30s")
	}

	var marker string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, searchBackfillMarker).Scan(&marker); err != nil || marker != "done" {
		t.Fatalf("marker after empty-db retry = %q, err=%v", marker, err)
	}
	hookMu.Lock()
	gotAttempts, sawDoneOpen := failedAttempts, doneOpenDuringFailure
	sawFirstDoneClosed := firstDoneClosedDuringFailure
	hookMu.Unlock()
	if gotAttempts < 1 {
		t.Fatal("expected the empty-db marker failure to trigger a retry")
	}
	if !sawDoneOpen {
		t.Fatal("searchBackfillDone was closed after the first failed attempt; it must close only after success")
	}
	if !sawFirstDoneClosed {
		t.Fatal("search waiters were not released after the first failed attempt")
	}
	sp.stopSearchBackfill()
}
