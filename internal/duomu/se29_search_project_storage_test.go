package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const legacySearchDocsNoProjectSchema = `
CREATE TABLE search_docs (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	doc_id     TEXT NOT NULL UNIQUE,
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
	content='',
	contentless_delete=1,
	tokenize='unicode61 remove_diacritics 2'
);
`

func createLegacySearchDocsDB(t *testing.T, dbPath string, withKV bool, existingDocID, existingKind string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open raw legacy db: %v", err)
	}
	defer raw.Close()
	ddl := legacySearchDocsNoProjectSchema
	if withKV {
		ddl = `CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);` + ddl
	}
	if _, err := raw.Exec(ddl); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if _, err := raw.Exec(
		`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		existingDocID, existingKind, "Legacy title", "Legacy body", "meta", `{}`, 100, 1.0, "legacy-hash",
	); err != nil {
		t.Fatalf("seed legacy search_docs row: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw legacy db: %v", err)
	}
}

func assertSearchDocsProjectMigratedAndWritable(t *testing.T, db *sql.DB, existingDocID, newDocID, kind string) {
	t.Helper()
	hasProject, err := tableHasColumn(db, "search_docs", "project")
	if err != nil || !hasProject {
		t.Fatalf("search_docs missing project column after migration: has=%v err=%v", hasProject, err)
	}
	var idxCount int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name='search_docs_project'`).Scan(&idxCount); err != nil || idxCount != 1 {
		t.Fatalf("search_docs_project index missing after migration: count=%d err=%v", idxCount, err)
	}
	var legacyProject string
	if err := db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, existingDocID).Scan(&legacyProject); err != nil {
		t.Fatalf("query migrated legacy row: %v", err)
	}
	if legacyProject != "" {
		t.Fatalf("expected legacy row project='', got %q", legacyProject)
	}

	inserted := searchDoc{
		DocID:     newDocID,
		Kind:      kind,
		Title:     "Alpha note",
		Body:      "Alpha body content",
		RouteJSON: `{"kind":"test"}`,
		Project:   "proj-alpha",
		TS:        200,
	}.withHash()
	if err := upsertSearchDoc(db, inserted); err != nil {
		t.Fatalf("upsertSearchDoc insert after migration: %v", err)
	}
	var gotProject string
	if err := db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, newDocID).Scan(&gotProject); err != nil {
		t.Fatalf("read inserted project: %v", err)
	}
	if gotProject != "proj-alpha" {
		t.Fatalf("expected project %q, got %q", "proj-alpha", gotProject)
	}

	updated := inserted
	updated.Project = "proj-beta"
	updated.Body = "Updated body content"
	updated = updated.withHash()
	if err := upsertSearchDoc(db, updated); err != nil {
		t.Fatalf("upsertSearchDoc update after migration: %v", err)
	}
	if err := db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, newDocID).Scan(&gotProject); err != nil {
		t.Fatalf("read updated project: %v", err)
	}
	if gotProject != "proj-beta" {
		t.Fatalf("expected updated project %q, got %q", "proj-beta", gotProject)
	}
}

func TestOpenNodeSearchDBMigratesLegacySearchDocsProject(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), nodeSessionSearchDBFilename)
	createLegacySearchDocsDB(t, dbPath, false, "session:legacy-1", "session_turn")

	db, err := openNodeSearchDB(dbPath)
	if err != nil {
		t.Fatalf("openNodeSearchDB: %v", err)
	}
	defer db.Close()

	assertSearchDocsProjectMigratedAndWritable(t, db, "session:legacy-1", "session:new-1", "session_turn")
}

func TestOpenKBRuntimeDBMigratesLegacySearchDocsProject(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), kbRuntimeDBFile)
	createLegacySearchDocsDB(t, dbPath, true, "kb:topic:legacy-1", searchKindKB)

	db, err := openKBRuntimeDB(dbPath)
	if err != nil {
		t.Fatalf("openKBRuntimeDB: %v", err)
	}
	defer db.Close()

	assertSearchDocsProjectMigratedAndWritable(t, db, "kb:topic:legacy-1", "kb:topic:new-1", searchKindKB)
}

func triggerMissingProjectColumnSQLiteError(t *testing.T) error {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open memory sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(legacySearchDocsNoProjectSchema); err != nil {
		t.Fatalf("init legacy schema: %v", err)
	}
	err = upsertSearchDoc(db, searchDoc{
		DocID: "kb:topic:t1", Kind: searchKindKB, Title: "T", Body: "B", Project: "p", TS: 1,
	}.withHash())
	if err == nil {
		t.Fatal("expected SQLite missing-column error")
	}
	return err
}

func triggerSQLiteBusyError(t *testing.T) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "busy.sqlite")
	locker, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open locker db: %v", err)
	}
	defer locker.Close()
	if _, err := locker.Exec(`CREATE TABLE probe(v INT)`); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	tx, err := locker.Begin()
	if err != nil {
		t.Fatalf("begin locker tx: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO probe(v) VALUES(1)`); err != nil {
		t.Fatalf("locker insert: %v", err)
	}

	contender, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open contender db: %v", err)
	}
	defer contender.Close()
	_, err = contender.Exec(`INSERT INTO probe(v) VALUES(2)`)
	if err == nil {
		t.Fatal("expected SQLITE_BUSY error")
	}
	return err
}

func TestKBJobFailureClassifiesStorageErrorsAndSanitizesReason(t *testing.T) {
	const privateSecret = "private-archive-excerpt-never-leak"

	sqlErr := triggerMissingProjectColumnSQLiteError(t)
	wrappedSQL := fmt.Errorf("topic=%q: %w", privateSecret, sqlErr)
	diag := kbJobFailure(wrappedSQL, 1700000100)
	if diag.Code != kbJobErrorStorage {
		t.Fatalf("expected code %q, got %q", kbJobErrorStorage, diag.Code)
	}
	if diag.HTTPStatus != 0 {
		t.Fatalf("expected http status 0, got %d", diag.HTTPStatus)
	}
	if !strings.Contains(diag.Reason, "sqlite(1):") || !strings.Contains(diag.Reason, "no column named project") {
		t.Fatalf("expected sanitized sqlite reason, got %q", diag.Reason)
	}
	if strings.Contains(diag.Reason, privateSecret) {
		t.Fatalf("storage reason leaked outer error text: %q", diag.Reason)
	}
	if !isKBNonRetryableStorageError(wrappedSQL) {
		t.Fatalf("SQLITE_ERROR missing column must be non-retryable")
	}
	encoded := diag.encode()
	decoded := decodeKBJobDiagnostic(encoded)
	if decoded.Code != kbJobErrorStorage || decoded.At != 1700000100 || decoded.HTTPStatus != 0 || decoded.Reason != diag.Reason {
		t.Fatalf("encode/decode mismatch: encoded=%q decoded=%+v want=%+v", encoded, decoded, diag)
	}

	pathErr := &fs.PathError{Op: "write", Path: "/secret/user/" + privateSecret + "/summary.md", Err: syscall.ENOSPC}
	fsDiag := kbJobFailure(pathErr, 1700000101)
	if fsDiag.Code != kbJobErrorStorage {
		t.Fatalf("expected fs error code %q, got %q", kbJobErrorStorage, fsDiag.Code)
	}
	if !strings.HasPrefix(fsDiag.Reason, "fs(write):") || strings.Contains(fsDiag.Reason, privateSecret) || strings.Contains(fsDiag.Reason, "/secret/") {
		t.Fatalf("unexpected sanitized fs reason: %q", fsDiag.Reason)
	}
	if !isKBNonRetryableStorageError(pathErr) {
		t.Fatalf("ENOSPC path error must be non-retryable")
	}

	opaqueStorage := kbStorageError{errors.New(privateSecret)}
	opaqueDiag := kbJobFailure(opaqueStorage, 1700000102)
	if opaqueDiag.Code != kbJobErrorStorage || strings.Contains(opaqueDiag.Reason, privateSecret) || opaqueDiag.Reason == "" {
		t.Fatalf("opaque storage error must redact raw text: %+v", opaqueDiag)
	}

	// Model/validation/timeout errors wrapped in kbStorageError keep their own classification.
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "invalid_result", err: kbStorageError{kbInvalidResult{errors.New("bad output")}}, want: kbJobErrorInvalidResult},
		{name: "project_empty_summary", err: kbStorageError{errKBProjectRefreshEmptySummary}, want: kbJobErrorProjectSummary},
		{name: "timeout", err: kbStorageError{context.DeadlineExceeded}, want: kbJobErrorTimeout},
	} {
		if got := kbJobFailure(tc.err, 1700000103).Code; got != tc.want {
			t.Fatalf("%s: got code %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestKBJobBackoffStorageFailureNonRetryableVsTransient(t *testing.T) {
	const privateSecret = "sensitive-topic-text-do-not-log"
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	obj := kbJobObject(t, sp)

	var jobID string
	if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE object_id=?`, obj.ID).Scan(&jobID); err != nil {
		t.Fatal(err)
	}

	// 1. Non-retryable SQLite schema error: classified as storage_failed,
	//    preserves sanitized reason in logs and last_error, and fails terminally
	//    on attempt 0 instead of burning further LLM calls.
	sqlErr := fmt.Errorf("apply %s: %w", privateSecret, triggerMissingProjectColumnSQLiteError(t))
	var logs bytes.Buffer
	prevWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevWriter) })

	sp.kb.ingest.backoffJob(kbJob{ID: jobID, Lane: kbLaneTopicMerge, ObjectID: obj.ID, Attempt: 0}, kbStorageError{sqlErr})
	log.SetOutput(prevWriter)

	logOut := logs.String()
	if !strings.Contains(logOut, kbJobErrorStorage) || !strings.Contains(logOut, "sqlite(1):") || !strings.Contains(logOut, "no column named project") {
		t.Fatalf("expected storage_failed with sanitized sqlite reason in log, got %q", logOut)
	}
	if strings.Contains(logOut, kbJobErrorGeneric) || strings.Contains(logOut, privateSecret) {
		t.Fatalf("log must not misclassify as generation_failed or leak secret: %q", logOut)
	}

	var status, lastErr string
	if err := sp.db.QueryRow(`SELECT status, last_error FROM kb_jobs WHERE job_id=?`, jobID).Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != kbJobFailed {
		t.Fatalf("non-retryable SQLite schema error must fail immediately without retrying LLM, got status=%q", status)
	}
	if strings.Contains(lastErr, kbJobErrorGeneric) || strings.Contains(lastErr, privateSecret) {
		t.Fatalf("persisted last_error leaked secret or misclassified: %q", lastErr)
	}
	diag := decodeKBJobDiagnostic(lastErr)
	if diag.Code != kbJobErrorStorage || !strings.Contains(diag.Reason, "sqlite(1):") || !strings.Contains(diag.Reason, "no column named project") {
		t.Fatalf("unexpected decoded diagnostic: %+v (raw=%q)", diag, lastErr)
	}

	// 2. Transient SQLITE_BUSY error: still classified as storage_failed with
	//    sanitized sqlite(5) reason, but stays pending with backoff retry.
	if err := sp.kb.ingest.enqueueJob(kbLaneCompress, obj.ID, "hash-busy"); err != nil {
		t.Fatal(err)
	}
	var busyJobID string
	if err := sp.db.QueryRow(`SELECT job_id FROM kb_jobs WHERE input_hash='hash-busy'`).Scan(&busyJobID); err != nil {
		t.Fatal(err)
	}
	busyErr := triggerSQLiteBusyError(t)
	sp.kb.ingest.backoffJob(kbJob{ID: busyJobID, Lane: kbLaneCompress, ObjectID: obj.ID, Attempt: 0}, busyErr)

	var busyStatus, busyLastErr string
	var busyAttempt int
	var busyNext int64
	if err := sp.db.QueryRow(`SELECT status, attempt, next_run_at, last_error FROM kb_jobs WHERE job_id=?`, busyJobID).
		Scan(&busyStatus, &busyAttempt, &busyNext, &busyLastErr); err != nil {
		t.Fatal(err)
	}
	if busyStatus != kbJobPending || busyAttempt != 1 || busyNext <= 0 {
		t.Fatalf("SQLITE_BUSY should retry with backoff, got status=%q attempt=%d next=%d", busyStatus, busyAttempt, busyNext)
	}
	busyDiag := decodeKBJobDiagnostic(busyLastErr)
	if busyDiag.Code != kbJobErrorStorage || !strings.Contains(busyDiag.Reason, "sqlite(5):") {
		t.Fatalf("unexpected SQLITE_BUSY diagnostic: %+v (raw=%q)", busyDiag, busyLastErr)
	}
}

func TestKBProcessJobApplyStorageErrorDoesNotRetryLLM(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	// Stop background loop so we drive runDueJobs deterministically.
	sp.kb.cancel()
	sp.kb.wg.Wait()

	obj := kbJobObject(t, sp)
	// Inject a failing BEFORE UPDATE/INSERT trigger on kb_entity_meta to simulate
	// an unretryable local SQLite storage failure (SQLITE_CONSTRAINT / RAISE(ABORT))
	// during applyCompressBatch after the model already succeeded.
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_entity_meta_write BEFORE INSERT ON kb_entity_meta BEGIN
		SELECT RAISE(ABORT, 'simulated schema storage fault');
	END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_entity_meta_update BEFORE UPDATE ON kb_entity_meta BEGIN
		SELECT RAISE(ABORT, 'simulated schema storage fault');
	END`); err != nil {
		t.Fatalf("create update trigger: %v", err)
	}

	fake := &kbFakeExecutor{
		replies: []json.RawMessage{
			json.RawMessage(`{"summary":"valid summary","importance":"P2","relevance":50}`),
			json.RawMessage(`{"summary":"valid summary","importance":"P2","relevance":50}`),
		},
	}
	sp.kb.executor = fake

	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatalf("first runDueJobs: %v", err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("expected exactly 1 model call on first run, got %d", len(fake.calls))
	}

	var status, lastErr string
	if err := sp.db.QueryRow(`SELECT status, last_error FROM kb_jobs WHERE object_id=? AND lane=?`, obj.ID, kbLaneCompress).
		Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != kbJobFailed {
		t.Fatalf("expected terminal failed status after non-retryable storage error, got %q", status)
	}
	diag := decodeKBJobDiagnostic(lastErr)
	if diag.Code != kbJobErrorStorage || !strings.Contains(diag.Reason, "simulated schema storage fault") {
		t.Fatalf("expected storage_failed diagnostic, got %+v (raw=%q)", diag, lastErr)
	}

	// A second scheduler tick must not invoke the model again.
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatalf("second runDueJobs: %v", err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("non-retryable storage failure must not trigger further LLM calls, got %d calls", len(fake.calls))
	}
}
