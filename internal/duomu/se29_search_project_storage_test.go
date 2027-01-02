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
	"sync"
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

func downgradeSearchDocsToLegacyNoProject(t *testing.T, dbPath, existingDocID, existingKind string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db to downgrade search_docs: %v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`DROP INDEX IF EXISTS search_docs_project;
		DROP TABLE IF EXISTS search_docs;
		DROP TABLE IF EXISTS search_fts;` + legacySearchDocsNoProjectSchema); err != nil {
		t.Fatalf("downgrade search_docs schema: %v", err)
	}
	if _, err := raw.Exec(
		`INSERT INTO search_docs(doc_id,kind,title,body,meta,route_json,ts,boost,hash) VALUES(?,?,?,?,?,?,?,?,?)`,
		existingDocID, existingKind, "Legacy title", "Legacy body", "meta", `{}`, 100, 1.0, "legacy-hash",
	); err != nil {
		t.Fatalf("seed downgraded search_docs row: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close downgraded db: %v", err)
	}
}

func TestMigrateSearchDocsProjectConcurrentOpen(t *testing.T) {
	t.Run("node_search_db", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), nodeSessionSearchDBFilename)
		createLegacySearchDocsDB(t, dbPath, false, "session:race-legacy", "session_turn")

		const workers = 8
		start := make(chan struct{})
		errs := make([]error, workers)
		dbs := make([]*sql.DB, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				dbs[idx], errs[idx] = openNodeSearchDB(dbPath)
			}(i)
		}
		close(start)
		wg.Wait()

		var first *sql.DB
		for i, db := range dbs {
			if db != nil {
				if first == nil {
					first = db
				} else {
					_ = db.Close()
				}
			}
			if errs[i] != nil {
				t.Errorf("concurrent openNodeSearchDB %d failed: %v", i, errs[i])
			}
		}
		if first == nil {
			t.Fatal("all concurrent openers failed")
		}
		defer first.Close()
		assertSearchDocsProjectMigratedAndWritable(t, first, "session:race-legacy", "session:race-new", "session_turn")
	})

	t.Run("kb_runtime_db", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), kbRuntimeDBFile)
		// Initialize an existing KB runtime DB so kb_* tables are already present,
		// then downgrade search_docs to the pre-project schema.
		initDB, err := openKBRuntimeDB(dbPath)
		if err != nil {
			t.Fatalf("seed kb runtime db: %v", err)
		}
		if err := initDB.Close(); err != nil {
			t.Fatalf("close seed kb runtime db: %v", err)
		}
		downgradeSearchDocsToLegacyNoProject(t, dbPath, "kb:topic:race-legacy", searchKindKB)

		const workers = 8
		start := make(chan struct{})
		errs := make([]error, workers)
		dbs := make([]*sql.DB, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				dbs[idx], errs[idx] = openKBRuntimeDB(dbPath)
			}(i)
		}
		close(start)
		wg.Wait()

		var first *sql.DB
		for i, db := range dbs {
			if db != nil {
				if first == nil {
					first = db
				} else {
					_ = db.Close()
				}
			}
			if errs[i] != nil {
				t.Errorf("concurrent openKBRuntimeDB %d failed: %v", i, errs[i])
			}
		}
		if first == nil {
			t.Fatal("all concurrent openers failed")
		}
		defer first.Close()
		assertSearchDocsProjectMigratedAndWritable(t, first, "kb:topic:race-legacy", "kb:topic:race-new", searchKindKB)
	})

	t.Run("direct_migrate_race", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "direct-race.db")
		createLegacySearchDocsDB(t, dbPath, false, "doc:race-legacy", "entry")

		const workers = 8
		conns := make([]*sql.DB, workers)
		for i := 0; i < workers; i++ {
			db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatalf("open pool %d: %v", i, err)
			}
			db.SetMaxOpenConns(1)
			conns[i] = db
			defer db.Close()
		}

		start := make(chan struct{})
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				errs[idx] = migrateSearchDocsProject(conns[idx])
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Errorf("concurrent migrateSearchDocsProject %d failed: %v", i, err)
			}
		}
		assertSearchDocsProjectMigratedAndWritable(t, conns[0], "doc:race-legacy", "doc:race-new", "entry")
	})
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

func triggerSQLiteRaiseError(t *testing.T, msg string) error {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open memory sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE probe(v INT);
		CREATE TRIGGER reject_probe BEFORE INSERT ON probe BEGIN
			SELECT RAISE(ABORT, '` + strings.ReplaceAll(msg, "'", "''") + `');
		END`); err != nil {
		t.Fatalf("create raise trigger: %v", err)
	}
	_, err = db.Exec(`INSERT INTO probe(v) VALUES(1)`)
	if err == nil {
		t.Fatal("expected SQLite RAISE error")
	}
	return err
}

func triggerSQLiteSyntaxError(t *testing.T, token string) error {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open memory sqlite: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`SELECT FROM "` + strings.ReplaceAll(token, `"`, `""`) + `"`)
	if err == nil {
		t.Fatal("expected SQLite syntax error")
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
	const privatePath = "/private/a/secret-english-body"

	// 1. Missing-column SQLite error retains only strict schema identifier.
	sqlErr := triggerMissingProjectColumnSQLiteError(t)
	wrappedSQL := fmt.Errorf("topic=%q: %w", privateSecret, sqlErr)
	diag := kbJobFailure(wrappedSQL, 1700000100)
	if diag.Code != kbJobErrorStorage {
		t.Fatalf("expected code %q, got %q", kbJobErrorStorage, diag.Code)
	}
	if diag.HTTPStatus != 0 {
		t.Fatalf("expected http status 0, got %d", diag.HTTPStatus)
	}
	if diag.Reason != "sqlite(1): missing column search_docs.project" {
		t.Fatalf("expected allowlisted missing-column reason, got %q", diag.Reason)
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

	// 2. Arbitrary SQLite RAISE message (paths / English body) must NEVER leak.
	raiseErr := triggerSQLiteRaiseError(t, privatePath+" "+privateSecret)
	raiseDiag := kbJobFailure(raiseErr, 1700000101)
	if raiseDiag.Code != kbJobErrorStorage || raiseDiag.Reason != "sqlite(1811): constraint_failed" {
		t.Fatalf("RAISE error must map to fixed code label without raw message, got %+v", raiseDiag)
	}
	if strings.Contains(raiseDiag.Reason, privatePath) || strings.Contains(raiseDiag.Reason, privateSecret) ||
		strings.Contains(raiseDiag.encode(), privatePath) || strings.Contains(raiseDiag.encode(), privateSecret) {
		t.Fatalf("RAISE raw text leaked into diagnostic: %+v", raiseDiag)
	}

	// 3. Unknown SQLite SQLITE_ERROR text (e.g. syntax error containing path) must NEVER leak.
	syntaxErr := triggerSQLiteSyntaxError(t, privatePath)
	syntaxDiag := kbJobFailure(syntaxErr, 1700000102)
	if syntaxDiag.Code != kbJobErrorStorage || syntaxDiag.Reason != "sqlite(1): sql_error" {
		t.Fatalf("unknown SQLITE_ERROR must map to fixed sql_error label, got %+v", syntaxDiag)
	}
	if strings.Contains(syntaxDiag.Reason, privatePath) {
		t.Fatalf("syntax error token leaked into diagnostic: %q", syntaxDiag.Reason)
	}

	// 4. Adversarial missing-column strings with extra prose/paths must not match whitelist.
	for _, raw := range []string{
		"SQL logic error: table foo has no column named bar /private/a (1)",
		"SQL logic error: no such column: /private/a (1)",
		"SQL logic error: no such table: a b c (1)",
	} {
		if got := parseSQLiteMissingSchema(raw); got != "" {
			t.Fatalf("adversarial SQLite message %q must not match schema whitelist, got %q", raw, got)
		}
	}

	// 5. Filesystem errors map Op and Err against fixed allowlists; paths and custom errors never leak.
	pathErr := &fs.PathError{Op: "write", Path: "/secret/user/" + privateSecret + "/summary.md", Err: syscall.ENOSPC}
	fsDiag := kbJobFailure(pathErr, 1700000103)
	if fsDiag.Code != kbJobErrorStorage || fsDiag.Reason != "fs(write): no_space" {
		t.Fatalf("unexpected sanitized fs reason: %+v", fsDiag)
	}
	if !isKBNonRetryableStorageError(pathErr) {
		t.Fatalf("ENOSPC path error must be non-retryable")
	}
	customFSErr := &fs.PathError{Op: privatePath, Path: privatePath, Err: errors.New(privateSecret)}
	customFSDiag := kbJobFailure(customFSErr, 1700000104)
	if customFSDiag.Code != kbJobErrorStorage || customFSDiag.Reason != "fs(io): io_error" {
		t.Fatalf("custom fs error must not leak op/path/err, got %+v", customFSDiag)
	}

	// 6. Opaque kbStorageError redacts arbitrary error text.
	opaqueStorage := kbStorageError{errors.New(privateSecret)}
	opaqueDiag := kbJobFailure(opaqueStorage, 1700000105)
	if opaqueDiag.Code != kbJobErrorStorage || opaqueDiag.Reason != "local_storage_failed" || strings.Contains(opaqueDiag.Reason, privateSecret) {
		t.Fatalf("opaque storage error must redact raw text: %+v", opaqueDiag)
	}

	// 7. Model/validation/timeout/commit-conflict errors keep their own classification even if wrapped.
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "invalid_result", err: kbStorageError{kbInvalidResult{errors.New("bad output")}}, want: kbJobErrorInvalidResult},
		{name: "project_empty_summary", err: kbStorageError{errKBProjectRefreshEmptySummary}, want: kbJobErrorProjectSummary},
		{name: "timeout", err: kbStorageError{context.DeadlineExceeded}, want: kbJobErrorTimeout},
		{name: "commit_conflict", err: kbStorageError{fmt.Errorf("object changed: %w", errKBCommitConflict)}, want: kbJobErrorGeneric},
	} {
		got := kbJobFailure(tc.err, 1700000106)
		if got.Code != tc.want || got.Reason != "" {
			t.Fatalf("%s: got %+v, want code=%q reason=\"\"", tc.name, got, tc.want)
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
	//    preserves allowlisted missing-column reason in logs and last_error,
	//    and fails terminally on attempt 0 instead of burning further LLM calls.
	sqlErr := fmt.Errorf("apply %s: %w", privateSecret, triggerMissingProjectColumnSQLiteError(t))
	var logs bytes.Buffer
	prevWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevWriter) })

	sp.kb.ingest.backoffJob(kbJob{ID: jobID, Lane: kbLaneTopicMerge, ObjectID: obj.ID, Attempt: 0}, kbStorageError{sqlErr})
	log.SetOutput(prevWriter)

	logOut := logs.String()
	if !strings.Contains(logOut, kbJobErrorStorage) || !strings.Contains(logOut, "sqlite(1): missing column search_docs.project") {
		t.Fatalf("expected storage_failed with allowlisted sqlite reason in log, got %q", logOut)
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
	if diag.Code != kbJobErrorStorage || diag.Reason != "sqlite(1): missing column search_docs.project" {
		t.Fatalf("unexpected decoded diagnostic: %+v (raw=%q)", diag, lastErr)
	}

	// 2. Transient SQLITE_BUSY error: still classified as storage_failed with
	//    fixed sqlite(5): database_busy reason, and stays pending with backoff retry.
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
	if busyDiag.Code != kbJobErrorStorage || busyDiag.Reason != "sqlite(5): database_busy" {
		t.Fatalf("unexpected SQLITE_BUSY diagnostic: %+v (raw=%q)", busyDiag, busyLastErr)
	}
}

func TestKBProcessJobApplyStorageErrorDoesNotRetryLLMOrLeakRawMessage(t *testing.T) {
	const rawTriggerSecret = "/private/a secret English archive text"
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	sp.kb.cancel()
	sp.kb.wg.Wait()

	obj := kbJobObject(t, sp)
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_entity_meta_write BEFORE INSERT ON kb_entity_meta BEGIN
		SELECT RAISE(ABORT, '` + rawTriggerSecret + `');
	END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_entity_meta_update BEFORE UPDATE ON kb_entity_meta BEGIN
		SELECT RAISE(ABORT, '` + rawTriggerSecret + `');
	END`); err != nil {
		t.Fatalf("create update trigger: %v", err)
	}

	fake := &kbFakeExecutor{
		replies: []json.RawMessage{
			json.RawMessage(`{"summary":"valid summary","importance":"P2","relevance":50,"points":[]}`),
			json.RawMessage(`{"summary":"valid summary","importance":"P2","relevance":50,"points":[]}`),
		},
	}
	sp.kb.executor = fake

	var logs bytes.Buffer
	prevWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prevWriter) })

	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatalf("first runDueJobs: %v", err)
	}
	log.SetOutput(prevWriter)

	if len(fake.calls) != 1 {
		t.Fatalf("expected exactly 1 model call on first run, got %d", len(fake.calls))
	}
	if strings.Contains(logs.String(), rawTriggerSecret) || strings.Contains(logs.String(), "/private/a") {
		t.Fatalf("raw SQLite RAISE text leaked into log: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "storage_failed") || !strings.Contains(logs.String(), "sqlite(1811): constraint_failed") {
		t.Fatalf("expected sanitized storage_failed log, got %q", logs.String())
	}

	var status, lastErr string
	if err := sp.db.QueryRow(`SELECT status, last_error FROM kb_jobs WHERE object_id=? AND lane=?`, obj.ID, kbLaneCompress).
		Scan(&status, &lastErr); err != nil {
		t.Fatal(err)
	}
	if status != kbJobFailed {
		t.Fatalf("expected terminal failed status after non-retryable storage error, got %q", status)
	}
	if strings.Contains(lastErr, rawTriggerSecret) || strings.Contains(lastErr, "/private/a") {
		t.Fatalf("raw SQLite RAISE text leaked into persisted last_error: %q", lastErr)
	}
	diag := decodeKBJobDiagnostic(lastErr)
	if diag.Code != kbJobErrorStorage || diag.Reason != "sqlite(1811): constraint_failed" {
		t.Fatalf("expected fixed storage_failed diagnostic, got %+v (raw=%q)", diag, lastErr)
	}

	// A second scheduler tick must not invoke the model again.
	if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
		t.Fatalf("second runDueJobs: %v", err)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("non-retryable storage failure must not trigger further LLM calls, got %d calls", len(fake.calls))
	}
}

type kbHookExecutor struct {
	fn func(ctx context.Context, req kbModelRequest) (json.RawMessage, error)
}

func (e kbHookExecutor) CompleteJSON(ctx context.Context, req kbModelRequest) (json.RawMessage, error) {
	return e.fn(ctx, req)
}

func TestKBProcessJobCommitConflictNotClassifiedAsStorageFailed(t *testing.T) {
	t.Run("compress_object_changed_during_model_call", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		sp.kb.cancel()
		sp.kb.wg.Wait()

		obj := kbJobObject(t, sp)
		// Mutate input_hash during the model call so applyCompressBatch's
		// optimistic UPDATE affects 0 rows and returns errKBCommitConflict.
		sp.kb.executor = kbHookExecutor{fn: func(_ context.Context, _ kbModelRequest) (json.RawMessage, error) {
			if _, err := sp.db.Exec(`UPDATE kb_objects SET input_hash='concurrently-mutated' WHERE object_id=?`, obj.ID); err != nil {
				t.Errorf("mutate object during model call: %v", err)
			}
			return json.RawMessage(`{"summary":"valid summary","importance":"P2","relevance":50,"points":[]}`), nil
		}}

		if err := sp.kb.ingest.runDueJobs(context.Background(), 10); err != nil {
			t.Fatalf("runDueJobs: %v", err)
		}

		var status, lastErr string
		var attempt int
		if err := sp.db.QueryRow(`SELECT status, attempt, last_error FROM kb_jobs WHERE object_id=? AND lane=?`, obj.ID, kbLaneCompress).
			Scan(&status, &attempt, &lastErr); err != nil {
			t.Fatal(err)
		}
		if status != kbJobPending || attempt != 1 {
			t.Fatalf("optimistic commit conflict must back off normally, got status=%q attempt=%d", status, attempt)
		}
		diag := decodeKBJobDiagnostic(lastErr)
		if diag.Code != kbJobErrorGeneric || diag.Reason != "" {
			t.Fatalf("optimistic commit conflict must not be classified as storage_failed, got %+v (raw=%q)", diag, lastErr)
		}
	})

	t.Run("project_changed_before_generation_commit", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		sp.kb.cancel()
		sp.kb.wg.Wait()

		obj := kbJobObject(t, sp)
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		// A candidate with empty summary and no matching non-auto project triggers
		// the concurrent-change conflict guard in applyProjects.
		raw := json.RawMessage(`[{"name":"Vanished Project","evidence":"e"}]`)
		err = sp.kb.ingest.applyProjects(context.Background(), tx, obj, raw)
		if !errors.Is(err, errKBCommitConflict) {
			t.Fatalf("expected errKBCommitConflict from applyProjects, got %v", err)
		}
		diag := kbJobFailure(fmt.Errorf("apply projects: %w", err), 1700000200)
		if diag.Code != kbJobErrorGeneric || diag.Reason != "" {
			t.Fatalf("project commit conflict must not classify as storage_failed, got %+v", diag)
		}
	})
}
