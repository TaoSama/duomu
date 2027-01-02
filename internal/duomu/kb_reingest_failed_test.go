package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type kbReingestCountingModel struct {
	calls int
	lanes map[string]int
}

func (m *kbReingestCountingModel) CompleteJSON(_ context.Context, r kbModelRequest) (json.RawMessage, error) {
	m.calls++
	if m.lanes == nil {
		m.lanes = map[string]int{}
	}
	m.lanes[r.Lane]++
	switch r.Lane {
	case kbLaneCompress:
		return json.RawMessage(`{"summary":"s","one_line":"o","importance":"P2","relevance":50,"points":[]}`), nil
	case kbLaneTopic:
		return json.RawMessage(`{"points":[]}`), nil
	default:
		return json.RawMessage(`{"projects":[],"candidates":[]}`), nil
	}
}

func dropSearchDocsProjectColumnForTest(t *testing.T, db *sql.DB) {
	t.Helper()
	stmts := []string{
		`DROP INDEX IF EXISTS search_docs_project`,
		`ALTER TABLE search_docs DROP COLUMN project`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("drop search_docs.project (%s): %v", s, err)
		}
	}
}

func exhaustOutboxRetriesForTest(t *testing.T, in *kbIngest, eventID string) {
	t.Helper()
	for i := 0; i < kbOutboxMaxAttempts; i++ {
		if _, err := in.engine.db.Exec(`UPDATE kb_outbox SET next_at=0 WHERE event_id=? AND status=?`, eventID, kbOutboxPending); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(context.Background(), 20); err != nil {
			t.Fatal(err)
		}
	}
	var st string
	var att int
	if err := in.engine.db.QueryRow(`SELECT status, attempt FROM kb_outbox WHERE event_id=?`, eventID).Scan(&st, &att); err != nil {
		t.Fatal(err)
	}
	if st != kbOutboxFailed || att != kbOutboxMaxAttempts {
		t.Fatalf("expected failed attempt=%d for %s, got status=%s attempt=%d", kbOutboxMaxAttempts, eventID, st, att)
	}
}

func insertLegacyFailedOutboxForTest(t *testing.T, db *sql.DB, ev kbEvent, createdAt int64) string {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	id := ev.Source + ":" + ev.Ref + ":" + ev.MsgID
	if _, err := db.Exec(
		`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at) VALUES(?,?,?,?,?,8,0,?)`,
		id, ev.Source, ev.Ref, string(raw), kbOutboxFailed, createdAt,
	); err != nil {
		t.Fatal(err)
	}
	return id
}

func postKBReingestHTTP(t *testing.T, h http.Handler, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/super/kb/outbox/reingest", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func runAllKBLanesForTest(t *testing.T, e *kbEngine) {
	t.Helper()
	ctx := context.Background()
	if err := e.ingest.drainDue(ctx, 50); err != nil {
		t.Fatal(err)
	}
	if err := e.ingest.scheduleGeneration(); err != nil {
		t.Fatal(err)
	}
	if err := e.ingest.runDueJobs(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tagDueItemsIfDue(ctx, e.clock().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dedupeProjectsIfDue(ctx, e.clock().Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func enableGroupRuleForTest(t *testing.T, e *kbEngine) {
	t.Helper()
	rules := e.currentRules()
	r := rules.ChatRules[kbRuleGroup]
	r.Enabled = true
	rules.ChatRules[kbRuleGroup] = r
	if _, err := e.saveRules(rules); err != nil {
		t.Fatal(err)
	}
}

func TestKBReingestFailedOldPathsCannotNewEndpointCan(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	srv := sp.s
	startKBEngineByHand(t, sp)
	e := sp.kb
	enableGroupRuleForTest(t, e)
	in := e.ingest

	model := &kbReingestCountingModel{}
	e.executor = model

	// Seed an existing chat that has already been compressed so we verify
	// re-ingesting historical failed messages does not re-trigger generation.
	existingEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-existing", ChatName: "Existing Team",
		MsgID: "m0", Sender: "Alice", ChatKind: "group",
		Text: "existing baseline message alpha", At: time.Now().Add(-2 * time.Hour),
	}
	if err := in.enqueue(existingEv); err != nil {
		t.Fatal(err)
	}
	if err := in.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	existingOID := kbObjectIDFor(existingEv)
	var existingInputHash string
	if err := sp.db.QueryRow(`SELECT input_hash FROM kb_objects WHERE object_id=?`, existingOID).Scan(&existingInputHash); err != nil {
		t.Fatal(err)
	}
	// Mark existing generation as already compressed.
	now := time.Now().Unix()
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('done-c1','compress',?,?, 'done', ?, ?, ?)`,
		existingOID, "compress:"+existingOID+":"+existingInputHash, existingInputHash, now-600, now-600); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
		VALUES('done-t1','topic',?,?, 'done', ?, ?, ?), ('done-p1','project',?,?, 'done', ?, ?, ?)`,
		existingOID, "topic:"+existingOID+":"+existingInputHash, existingInputHash, now-600, now-600,
		existingOID, "project:"+existingOID+":"+existingInputHash, existingInputHash, now-600, now-600); err != nil {
		t.Fatal(err)
	}

	// Simulate the search_docs.project missing column fault.
	dropSearchDocsProjectColumnForTest(t, sp.db)

	ev1 := kbEvent{
		Source: "ext:larkx", Ref: "chat-existing", ChatName: "Existing Team",
		MsgID: "m1", Sender: "Bob", ChatKind: "group",
		Text: "reingest unique keyword cobalt-771 and doc https://example.feishu.cn/docx/AbCdEfGhIj123",
		At:   time.Now().Add(-90 * time.Minute),
	}
	ev2 := kbEvent{
		Source: "ext:larkx", Ref: "chat-new", ChatName: "New Channel",
		MsgID: "m2", Sender: "Carol", ChatKind: "dm",
		Text: "reingest unique keyword saffron-882",
		At:   time.Now().Add(-80 * time.Minute),
	}
	ev3 := kbEvent{
		Source: "ext:larkx", Ref: "chat-new", ChatName: "New Channel",
		MsgID: "m3", Sender: "Carol", ChatKind: "dm",
		Text: "", // view-only / empty text
		At:   time.Now().Add(-79 * time.Minute),
	}
	ids := []string{
		ev1.Source + ":" + ev1.Ref + ":" + ev1.MsgID,
		ev2.Source + ":" + ev2.Ref + ":" + ev2.MsgID,
		ev3.Source + ":" + ev3.Ref + ":" + ev3.MsgID,
	}
	for _, ev := range []kbEvent{ev1, ev2, ev3} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		exhaustOutboxRetriesForTest(t, in, id)
		reason, ok, err := kbOutboxFailReason(sp.db, id)
		if err != nil || !ok || reason != kbOutboxReasonMissingSearchProject {
			t.Fatalf("fail reason for %s = (%q, %v, %v), want %q", id, reason, ok, err, kbOutboxReasonMissingSearchProject)
		}
	}

	// While project column is still missing, the new endpoint must refuse with 409.
	mux := http.NewServeMux()
	srv.kbRoutes(mux)
	if rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: ids}); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 while project column missing, got %d %s", rec.Code, rec.Body.String())
	}

	// Fix schema: restore search_docs.project column.
	if err := migrateSearchDocsProject(sp.db); err != nil {
		t.Fatal(err)
	}

	// Old paths CANNOT recover failed outbox rows.
	for _, ev := range []kbEvent{ev1, ev2, ev3} {
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := in.drainDue(context.Background(), 20); err != nil {
		t.Fatal(err)
	}
	if err := in.retryGeneration(); err != nil {
		t.Fatal(err)
	}
	var failedCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_outbox WHERE status=?`, kbOutboxFailed).Scan(&failedCount); err != nil {
		t.Fatal(err)
	}
	if failedCount != 3 {
		t.Fatalf("old paths should leave all 3 rows failed, got %d", failedCount)
	}

	// New master-only endpoint recovers all 3 rows with 0 model calls.
	rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: ids})
	if rec.Code != http.StatusOK {
		t.Fatalf("reingest HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.NoGenerate || resp.Reason != kbOutboxReasonMissingSearchProject {
		t.Fatalf("unexpected header: %+v", resp)
	}
	if resp.Summary.Stored != 3 || resp.Summary.Rejected != 0 || resp.Summary.Failed != 0 {
		t.Fatalf("unexpected summary: %+v results=%+v", resp.Summary, resp.Results)
	}
	if resp.Before.OutboxFailed != 3 || resp.After.OutboxFailed != 0 ||
		resp.After.OutboxStored != resp.Before.OutboxStored+3 ||
		resp.After.Receipts != resp.Before.Receipts+3 {
		t.Fatalf("before/after mismatch: before=%+v after=%+v", resp.Before, resp.After)
	}

	// Audit record is persisted in kv without schema change.
	rawAudit, err := kbKVString(sp.db, kbReingestAuditKey)
	if err != nil || rawAudit == "" {
		t.Fatalf("missing audit kv: %q err=%v", rawAudit, err)
	}
	var outboxCols int
	if err := sp.db.QueryRow(`SELECT count(*) FROM pragma_table_info('kb_outbox')`).Scan(&outboxCols); err != nil || outboxCols != 8 {
		t.Fatalf("kb_outbox column count = %d err=%v, want unchanged 8", outboxCols, err)
	}

	// Both text messages are searchable via kbSearch.
	for _, kw := range []string{"cobalt-771", "saffron-882"} {
		hits, err := e.kbSearch(context.Background(), kw, "", 10, false)
		if err != nil || len(hits) != 1 {
			t.Fatalf("kbSearch(%q) = %d hits err=%v, want 1", kw, len(hits), err)
		}
		extHits, err := e.kbSearch(context.Background(), kw, "", 10, true)
		if err != nil || len(extHits) != 0 {
			t.Fatalf("external kbSearch(%q) = %d hits err=%v, want 0", kw, len(extHits), err)
		}
	}

	// Background generation, item tagging, and project dedupe trigger 0 model calls.
	if _, err := sp.db.Exec(`UPDATE kb_objects SET last_seen_at=last_seen_at-7200 WHERE kind='chat'`); err != nil {
		t.Fatal(err)
	}
	runAllKBLanesForTest(t, e)
	if model.calls != 0 {
		t.Fatalf("expected 0 model calls after no-generate reingest, got %d (%v)", model.calls, model.lanes)
	}
	var pendingJobs int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kb_jobs WHERE status=?`, kbJobPending).Scan(&pendingJobs); err != nil {
		t.Fatal(err)
	}
	if pendingJobs != 0 {
		t.Fatalf("expected 0 pending kb_jobs, got %d", pendingJobs)
	}
}

func TestKBReingestFailedAuthAndValidation(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	srv := sp.s
	startKBEngine(t, sp)
	enableGroupRuleForTest(t, sp.kb)
	mux := http.NewServeMux()
	srv.kbRoutes(mux)

	// Add a paired browser device token to verify non-master tokens get 403.
	devTok := "browser-device-token-123"
	srv.auths = newAuth(sp.db, srv.token)
	srv.auths.devices[hashToken(devTok)] = &Device{ID: "dev-1", Kind: "browser"}

	// No token -> 401.
	if rec := postKBReingestHTTP(t, mux, "", kbReingestFailedRequest{EventIDs: []string{"a:b:c"}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	// Browser device token -> 403.
	if rec := postKBReingestHTTP(t, mux, devTok, kbReingestFailedRequest{EventIDs: []string{"a:b:c"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-master status = %d, want 403", rec.Code)
	}
	// Empty list -> 400.
	if rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: []string{}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty list status = %d, want 400", rec.Code)
	}
	// More than 20 IDs -> 400.
	tooMany := make([]string, kbReingestFailedMaxBatch+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("ext:larkx:chat-1:m%d", i)
	}
	if rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: tooMany}); rec.Code != http.StatusBadRequest {
		t.Fatalf("21 ids status = %d, want 400", rec.Code)
	}
	// Unsupported reason -> 400.
	if rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{
		EventIDs: []string{"ext:larkx:chat-1:m1"}, Reason: "disk_full",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad reason status = %d, want 400", rec.Code)
	}
	// Invalid legacy window parameters -> 400.
	now := time.Now().Unix()
	for _, bad := range []kbReingestFailedRequest{
		{EventIDs: []string{"ext:larkx:chat-1:m1"}, LegacyCreatedAfter: now - 3600},
		{EventIDs: []string{"ext:larkx:chat-1:m1"}, LegacyCreatedBefore: now - 60},
		{EventIDs: []string{"ext:larkx:chat-1:m1"}, LegacyCreatedAfter: now - 60, LegacyCreatedBefore: now - 120},
		{EventIDs: []string{"ext:larkx:chat-1:m1"}, LegacyCreatedAfter: now - 48*3600, LegacyCreatedBefore: now - 60},
		{EventIDs: []string{"ext:larkx:chat-1:m1"}, LegacyCreatedAfter: now - 60, LegacyCreatedBefore: now + 3600},
	} {
		if rec := postKBReingestHTTP(t, mux, srv.token, bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad legacy window %+v status = %d, want 400 (%s)", bad, rec.Code, rec.Body.String())
		}
	}
	// Exactly 20 IDs -> 200.
	exact20 := make([]string, kbReingestFailedMaxBatch)
	for i := range exact20 {
		exact20[i] = insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
			Source: "ext:larkx", Ref: "chat-20", ChatName: "Batch Twenty",
			MsgID: fmt.Sprintf("m%d", i), Sender: "User", ChatKind: "group",
			Text: fmt.Sprintf("batch-twenty-token-%d", i), At: time.Unix(now-60, 0),
		}, now-60)
		sp.kb.ingest.recordOutboxFailReason(exact20[i], kbOutboxReasonMissingSearchProject)
	}
	rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: exact20})
	if rec.Code != http.StatusOK {
		t.Fatalf("20 ids status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Summary.Stored != 20 {
		t.Fatalf("expected 20 stored, got %+v", resp.Summary)
	}
}

func TestKBReingestFailedRejectsOtherReasonsAndReplayIdempotent(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	srv := sp.s
	startKBEngine(t, sp)
	enableGroupRuleForTest(t, sp.kb)
	in := sp.kb.ingest
	model := &kbReingestCountingModel{}
	sp.kb.executor = model

	now := time.Now().Unix()
	// 1. Valid recorded missing-project failure.
	validRecorded := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-ok", ChatName: "OK Chat",
		MsgID: "m-rec", Sender: "Alice", ChatKind: "group",
		Text: "valid-recorded-signal-111", At: time.Unix(now-100, 0),
	}, now-100)
	in.recordOutboxFailReason(validRecorded, kbOutboxReasonMissingSearchProject)

	// 2. Unrecorded legacy failure (attempt=8, next_at=0, no kv reason):
	// MUST be rejected when no verified legacy time window is provided, and
	// accepted only when explicitly inside a caller-specified legacy window.
	legacyInWindow := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-ok", ChatName: "OK Chat",
		MsgID: "m-leg", Sender: "Alice", ChatKind: "group",
		Text: "valid-legacy-signal-222", At: time.Unix(now-90, 0),
	}, now-90)
	legacyOutWindow := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-ok", ChatName: "OK Chat",
		MsgID: "m-leg-old", Sender: "Alice", ChatKind: "group",
		Text: "must-not-ingest-legacy-outside-window", At: time.Unix(now-5000, 0),
	}, now-5000)

	// 3. Other failure reason recorded in kv (filesystem permission denied),
	// even with created_at inside the legacy window.
	otherReasonID := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-other", ChatName: "Other Err",
		MsgID: "m-perm", Sender: "Bob", ChatKind: "group",
		Text: "must-not-ingest-perm", At: time.Unix(now-80, 0),
	}, now-80)
	in.recordOutboxFailReason(otherReasonID, kbClassifyOutboxError(&os.PathError{Op: "write", Path: "/x", Err: fs.ErrPermission}))

	// 4. Corrupt JSON payload (attempt=0 terminal failure).
	corruptID := "ext:larkx:chat-corrupt:m-bad"
	if _, err := sp.db.Exec(
		`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at) VALUES(?,?,?,?,?,0,0,?)`,
		corruptID, "ext:larkx", "chat-corrupt", "{not-json", kbOutboxFailed, now-70,
	); err != nil {
		t.Fatal(err)
	}
	in.recordOutboxFailReason(corruptID, kbClassifyOutboxError(errors.New("bad json")))

	// 5. Failed with attempt < 8.
	lowAttemptID := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-low", ChatName: "Low Attempt",
		MsgID: "m-low", Sender: "Bob", ChatKind: "group",
		Text: "must-not-ingest-low-attempt", At: time.Unix(now-60, 0),
	}, now-60)
	if _, err := sp.db.Exec(`UPDATE kb_outbox SET attempt=3 WHERE event_id=?`, lowAttemptID); err != nil {
		t.Fatal(err)
	}

	// 6. Failed row that already has a receipt.
	hasReceiptEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-rcpt", ChatName: "Has Receipt",
		MsgID: "m-rcpt", Sender: "Bob", ChatKind: "group",
		Text: "already-has-receipt", At: time.Unix(now-55, 0),
	}
	hasReceiptID := insertLegacyFailedOutboxForTest(t, sp.db, hasReceiptEv, now-55)
	if _, err := sp.db.Exec(
		`INSERT INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts) VALUES(?,?,?,?,?,?,?,?)`,
		hasReceiptEv.Source, hasReceiptEv.Ref, kbObjectIDFor(hasReceiptEv), in.relPath(hasReceiptEv),
		kbHash(hasReceiptEv.Source, hasReceiptEv.Ref, hasReceiptEv.MsgID, hasReceiptEv.Text),
		kbHash(hasReceiptEv.Text), "group", now-55,
	); err != nil {
		t.Fatal(err)
	}

	// 7. Merge cycle failure.
	cycleEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-cycle", ChatName: "Cycle",
		MsgID: "m-cyc", Sender: "Bob", ChatKind: "group",
		Text: "must-not-ingest-cycle", At: time.Unix(now-50, 0),
	}
	cycleID := insertLegacyFailedOutboxForTest(t, sp.db, cycleEv, now-50)
	cycleOID := kbObjectIDFor(cycleEv)
	if _, err := sp.db.Exec(
		`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,split,created_at) VALUES('m-cyc','chat',?,?, 'm.json', 0, ?)`,
		cycleOID, cycleOID, now-50,
	); err != nil {
		t.Fatal(err)
	}

	// 8. Pending and skipped rows.
	pendingID := "ext:larkx:chat-pend:m-pend"
	if _, err := sp.db.Exec(
		`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at) VALUES(?,?,?,?,?,0,0,?)`,
		pendingID, "ext:larkx", "chat-pend", "{}", kbOutboxPending, now-40,
	); err != nil {
		t.Fatal(err)
	}
	skippedID := "ext:larkx:chat-skip:m-skip"
	if _, err := sp.db.Exec(
		`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at) VALUES(?,?,?,?,?,0,0,?)`,
		skippedID, "ext:larkx", "chat-skip", "{}", kbOutboxSkipped, now-30,
	); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	srv.kbRoutes(mux)
	batch := []string{
		validRecorded,
		validRecorded, // duplicate within the same request
		legacyInWindow,
		otherReasonID,
		corruptID,
		lowAttemptID,
		hasReceiptID,
		cycleID,
		pendingID,
		skippedID,
		"ext:larkx:missing:m-404",
	}
	rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: batch})
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// Without a verified legacy window, legacyInWindow is rejected too.
	if resp.Summary.Stored != 1 || resp.Summary.AlreadyStored != 1 || resp.Summary.Rejected != 9 || resp.Summary.Failed != 0 {
		t.Fatalf("unexpected summary: %+v results=%+v", resp.Summary, resp.Results)
	}
	for _, r := range resp.Results {
		if r.Status == "rejected" && strings.TrimSpace(r.Reason) == "" {
			t.Fatalf("rejected item %s missing reason", r.EventID)
		}
		if r.EventID == legacyInWindow && (r.Status != "rejected" || !strings.Contains(r.Reason, "缺少失败原因记录")) {
			t.Fatalf("unrecorded legacy row without window = %+v, want rejected with explanation", r)
		}
	}

	// Also seed another unrecorded legacy row INSIDE the window that is NOT listed
	// in event_ids to prove the time window never pulls in unlisted rows.
	unlistedInWindow := insertLegacyFailedOutboxForTest(t, sp.db, kbEvent{
		Source: "ext:larkx", Ref: "chat-ok", ChatName: "OK Chat",
		MsgID: "m-leg-unlisted", Sender: "Alice", ChatKind: "group",
		Text: "must-not-ingest-unlisted-in-window", At: time.Unix(now-85, 0),
	}, now-85)

	// With an explicit legacy window covering [now-120, now-60]:
	// - legacyInWindow (now-90) is accepted and receipt states it was allowed via legacy window
	// - legacyOutWindow (now-5000) is rejected
	// - otherReasonID (now-80, recorded permission_denied) is STILL rejected
	// - unlistedInWindow (now-85, inside window but NOT in event_ids) stays failed
	winRec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{
		EventIDs:            []string{legacyInWindow, legacyOutWindow, otherReasonID},
		LegacyCreatedAfter:  now - 120,
		LegacyCreatedBefore: now - 60,
	})
	if winRec.Code != http.StatusOK {
		t.Fatalf("legacy window HTTP %d: %s", winRec.Code, winRec.Body.String())
	}
	var winResp kbReingestFailedResponse
	if err := json.Unmarshal(winRec.Body.Bytes(), &winResp); err != nil {
		t.Fatal(err)
	}
	if winResp.Summary.Stored != 1 || winResp.Summary.Rejected != 2 || winResp.Summary.Failed != 0 {
		t.Fatalf("unexpected legacy window summary: %+v results=%+v", winResp.Summary, winResp.Results)
	}
	if winResp.Results[0].EventID != legacyInWindow || winResp.Results[0].Status != "stored" || !strings.Contains(winResp.Results[0].Reason, "时间窗放行") {
		t.Fatalf("legacy window receipt should note window approval: %+v", winResp.Results[0])
	}
	var unlistedStatus string
	if err := sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`, unlistedInWindow).Scan(&unlistedStatus); err != nil || unlistedStatus != kbOutboxFailed {
		t.Fatalf("unlisted legacy row in window was touched: status=%s err=%v", unlistedStatus, err)
	}

	// Replay both stored IDs in a second request -> idempotent already_stored.
	replayRec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: []string{validRecorded, legacyInWindow}})
	if replayRec.Code != http.StatusOK {
		t.Fatalf("replay HTTP %d: %s", replayRec.Code, replayRec.Body.String())
	}
	var replay kbReingestFailedResponse
	if err := json.Unmarshal(replayRec.Body.Bytes(), &replay); err != nil {
		t.Fatal(err)
	}
	if replay.Summary.AlreadyStored != 2 || replay.Summary.Stored != 0 ||
		replay.Before.Receipts != replay.After.Receipts ||
		replay.Before.SearchDocs != replay.After.SearchDocs {
		t.Fatalf("replay mutated state: %+v", replay)
	}

	// Verify rejected items were NOT stored or indexed.
	for _, kw := range []string{"must-not-ingest-perm", "must-not-ingest-low-attempt", "must-not-ingest-cycle", "must-not-ingest-legacy-outside-window"} {
		hits, err := sp.kb.kbSearch(context.Background(), kw, "", 10, false)
		if err != nil || len(hits) != 0 {
			t.Fatalf("rejected keyword %q leaked into search: %d err=%v", kw, len(hits), err)
		}
	}
	runAllKBLanesForTest(t, sp.kb)
	if model.calls != 0 {
		t.Fatalf("expected 0 model calls, got %d", model.calls)
	}
}

func TestKBReingestFailedRespectsVisibilityAndRules(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	srv := sp.s
	startKBEngineByHand(t, sp)
	e := sp.kb
	enableGroupRuleForTest(t, e)
	now := e.clock().Unix()

	// Seed trashed, sensitive, expired, and merged-to-trashed objects.
	seedObj := func(ev kbEvent, status string, sensitive bool, expireAt int64) string {
		oid := kbObjectIDFor(ev)
		store := &kbObjectStore{db: sp.db}
		if err := store.upsert(&kbObject{
			ID: oid, Kind: kbKindChat, Path: e.ingest.relPath(ev), Title: ev.ChatName,
			Status: status, Private: true, Sensitive: sensitive,
			LastSeenAt: now - 3600, UpdatedAt: now - 3600, ExpireAt: expireAt,
		}); err != nil {
			t.Fatal(err)
		}
		return oid
	}

	evTrashed := kbEvent{
		Source: "ext:larkx", Ref: "chat-trashed", ChatName: "Trashed",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-trashed-secret-901", At: time.Unix(now-120, 0),
	}
	trashedOID := seedObj(evTrashed, kbObjectTrashed, false, 0)
	idTrashed := insertLegacyFailedOutboxForTest(t, sp.db, evTrashed, now-120)

	evSensitive := kbEvent{
		Source: "ext:larkx", Ref: "chat-sens", ChatName: "Sensitive",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-sensitive-secret-902", At: time.Unix(now-110, 0),
	}
	sensOID := seedObj(evSensitive, kbObjectActive, true, 0)
	idSensitive := insertLegacyFailedOutboxForTest(t, sp.db, evSensitive, now-110)

	evExpiredObj := kbEvent{
		Source: "ext:larkx", Ref: "chat-expobj", ChatName: "ExpiredObj",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-expired-obj-secret-903", At: time.Unix(now-100, 0),
	}
	expOID := seedObj(evExpiredObj, kbObjectActive, false, now-60)
	idExpiredObj := insertLegacyFailedOutboxForTest(t, sp.db, evExpiredObj, now-100)

	evOldRetention := kbEvent{
		Source: "ext:larkx", Ref: "chat-oldret", ChatName: "OldRetention",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-old-retention-secret-904", At: time.Unix(now-400*86400, 0),
	}
	idOldRetention := insertLegacyFailedOutboxForTest(t, sp.db, evOldRetention, now-400*86400)

	evMergedToTrashed := kbEvent{
		Source: "ext:larkx", Ref: "chat-merged-src", ChatName: "MergedSrc",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-merged-trashed-secret-905", At: time.Unix(now-90, 0),
	}
	if err := e.store.writeText("m.json", `{"merge_id":"m-vis","kind":"chat","primary":"`+trashedOID+`","merged":"`+kbObjectIDFor(evMergedToTrashed)+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(
		`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,split,created_at) VALUES('m-vis','chat',?,?, 'm.json', 0, ?)`,
		trashedOID, kbObjectIDFor(evMergedToTrashed), now-90,
	); err != nil {
		t.Fatal(err)
	}
	idMergedToTrashed := insertLegacyFailedOutboxForTest(t, sp.db, evMergedToTrashed, now-90)

	// Rule override:skip excludes chat-skip-rule.
	rules := e.currentRules()
	rules.Overrides = append(rules.Overrides, kbOverride{Source: "ext:larkx", Ref: "chat-skip-rule", Mode: "skip"})
	if _, err := e.saveRules(rules); err != nil {
		t.Fatal(err)
	}
	evRuleSkip := kbEvent{
		Source: "ext:larkx", Ref: "chat-skip-rule", ChatName: "SkipRule",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-rule-skip-secret-906", At: time.Unix(now-80, 0),
	}
	idRuleSkip := insertLegacyFailedOutboxForTest(t, sp.db, evRuleSkip, now-80)

	// Forgotten source removes its outbox rows completely.
	evForgotten := kbEvent{
		Source: "ext:removed-src", Ref: "chat-rem", ChatName: "RemovedSrc",
		MsgID: "m1", Sender: "A", ChatKind: "group",
		Text: "hidden-forgotten-secret-907", At: time.Unix(now-70, 0),
	}
	idForgotten := insertLegacyFailedOutboxForTest(t, sp.db, evForgotten, now-70)
	if _, err := e.forgetSource("ext:removed-src"); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{idTrashed, idSensitive, idExpiredObj, idOldRetention, idMergedToTrashed, idRuleSkip} {
		e.ingest.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)
	}
	mux := http.NewServeMux()
	srv.kbRoutes(mux)
	rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{
		EventIDs: []string{idTrashed, idSensitive, idExpiredObj, idOldRetention, idMergedToTrashed, idRuleSkip, idForgotten},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	byID := map[string]kbReingestItemResult{}
	for _, r := range resp.Results {
		byID[r.EventID] = r
	}
	if byID[idOldRetention].Status != "expired" || byID[idRuleSkip].Status != "skipped" || byID[idForgotten].Status != "rejected" {
		t.Fatalf("unexpected statuses: %+v", byID)
	}
	for _, id := range []string{idTrashed, idSensitive, idExpiredObj, idMergedToTrashed} {
		if byID[id].Status != "rejected" {
			t.Errorf("line for a hidden archive: %+v", byID[id])
		}
		assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_outbox WHERE status='failed' AND event_id='"+id+"'", 1)
	}

	// Verify none of the hidden objects were revived or unhidden.
	store := &kbObjectStore{db: sp.db}
	if obj, err := store.get(trashedOID); err != nil || obj.Status != kbObjectTrashed {
		t.Fatalf("trashed object revived: %+v err=%v", obj, err)
	}
	if obj, err := store.get(sensOID); err != nil || !obj.Sensitive {
		t.Fatalf("sensitive flag cleared: %+v err=%v", obj, err)
	}
	if obj, err := store.get(expOID); err != nil || obj.ExpireAt != now-60 {
		t.Fatalf("expired deadline extended: %+v err=%v", obj, err)
	}

	// Every single hidden/removed/skipped/expired keyword must be UNSEARCHABLE.
	for _, kw := range []string{
		"hidden-trashed-secret-901",
		"hidden-sensitive-secret-902",
		"hidden-expired-obj-secret-903",
		"hidden-old-retention-secret-904",
		"hidden-merged-trashed-secret-905",
		"hidden-rule-skip-secret-906",
		"hidden-forgotten-secret-907",
	} {
		hits, err := e.kbSearch(context.Background(), kw, "", 10, false)
		if err != nil || len(hits) != 0 {
			t.Fatalf("hidden keyword %q returned %d hits (err=%v), want 0", kw, len(hits), err)
		}
	}
}

func TestKBReingestFailedMidwayRestartAndFileHeal(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node")
	live := filepath.Join(root, "live")
	db := openTestKBRuntimeDB(t, live)
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 2}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	var ids []string
	for i := 0; i < 10; i++ {
		ref := "chat-restart-a"
		if i >= 5 {
			ref = "chat-restart-b"
		}
		ev := kbEvent{
			Source: "ext:larkx", Ref: ref, ChatName: "Restart " + ref,
			MsgID: fmt.Sprintf("m%d", i), Sender: "Alice", ChatKind: "dm",
			Text: fmt.Sprintf("restart-token-%d-unique", i), At: time.Unix(now-300+int64(i), 0),
		}
		id := insertLegacyFailedOutboxForTest(t, db, ev, now-300+int64(i))
		if _, err := db.Exec(`INSERT INTO kv(k,v) VALUES(?,?)`, kbOutboxFailReasonKey(id), kbOutboxReasonMissingSearchProject); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	openRuntime := func() (*kbOwnerRuntime, *kbReingestCountingModel) {
		o := &kbOwnerRuntime{root: root}
		if err := o.openLocked(2); err != nil {
			t.Fatal(err)
		}
		if err := o.engine.bringUp(context.Background()); err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		o.renewLeaseLocked()
		o.mu.Unlock()
		o.engine.mu.Lock()
		o.engine.status = kbStatusOn
		o.engine.mu.Unlock()
		m := &kbReingestCountingModel{}
		o.engine.executor = m
		return o, m
	}

	// Phase 1: reingest first 5 IDs, then simulate file loss & process restart.
	rt1, m1 := openRuntime()
	resp1, err := rt1.reingestFailed(context.Background(), 2, kbReingestFailedRequest{EventIDs: ids[:5]})
	if err != nil {
		t.Fatal(err)
	}
	if resp1.Summary.Stored != 5 {
		t.Fatalf("phase 1 stored=%d, want 5", resp1.Summary.Stored)
	}
	relA := "chats/ext-larkx/chat-restart-a/messages.md"
	if err := os.Remove(rt1.engine.store.path(relA)); err != nil {
		t.Fatal(err)
	}
	if err := rt1.closeLocked(); err != nil {
		t.Fatal(err)
	}
	if m1.calls != 0 {
		t.Fatalf("phase 1 model calls = %d, want 0", m1.calls)
	}

	// Phase 2: fresh runtime after restart; replay all 10 IDs (5 overlap + 5 remaining).
	rt2, m2 := openRuntime()
	defer rt2.closeLocked()
	resp2, err := rt2.reingestFailed(context.Background(), 2, kbReingestFailedRequest{EventIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	if resp2.Summary.AlreadyStored != 5 || resp2.Summary.Stored != 5 || resp2.After.OutboxFailed != 0 || resp2.After.Receipts != 10 {
		t.Fatalf("phase 2 unexpected result: %+v", resp2)
	}
	// Materialized file for chat-restart-a was self-healed on replay.
	if !rt2.engine.store.exists(relA) {
		t.Fatal("materialized file was not healed on replay after restart")
	}
	// All 10 messages searchable, 0 model calls after running all lanes.
	for i := 0; i < 10; i++ {
		hits, err := rt2.engine.kbSearch(context.Background(), fmt.Sprintf("restart-token-%d-unique", i), "", 10, false)
		if err != nil || len(hits) != 1 {
			t.Fatalf("token %d hits=%d err=%v, want 1", i, len(hits), err)
		}
	}
	if _, err := rt2.engine.db.Exec(`UPDATE kb_objects SET last_seen_at=last_seen_at-7200 WHERE kind='chat'`); err != nil {
		t.Fatal(err)
	}
	runAllKBLanesForTest(t, rt2.engine)
	if m2.calls != 0 {
		t.Fatalf("expected 0 model calls after restart, got %d (%v)", m2.calls, m2.lanes)
	}

	// A genuinely new live message later still works and restores normal generation.
	liveEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-restart-b", ChatName: "Restart chat-restart-b",
		MsgID: "m-live", Sender: "Alice", ChatKind: "dm",
		Text: "new-live-message-after-backfill", At: time.Now(),
	}
	if err := rt2.engine.ingest.enqueue(liveEv); err != nil {
		t.Fatal(err)
	}
	if err := rt2.engine.ingest.drainDue(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var inputHash string
	if err := rt2.engine.db.QueryRow(`SELECT input_hash FROM kb_objects WHERE object_id=?`, kbObjectIDFor(liveEv)).Scan(&inputHash); err != nil || inputHash == "" {
		t.Fatalf("live message should populate input_hash, got %q err=%v", inputHash, err)
	}
}

func TestKBReingestFailedPlacementRemoteNode(t *testing.T) {
	sp, p, node, m, mux := kbTestPlacement(t)
	if err := p.requestMove(t.Context(), m.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		stepKBPlacement(t, p)
		v := p.view.Load()
		if v.Machine == m.ID && v.Stage == kbPlacementReady && v.Status == kbStatusOn {
			break
		}
	}
	v := p.view.Load()
	if v.Machine != m.ID || v.Stage != kbPlacementReady || v.Status != kbStatusOn {
		t.Fatalf("remote owner did not become ready: %+v", v)
	}
	node.mu.RLock()
	nodeDB := node.engine.db
	nodeEngine := node.engine
	node.mu.RUnlock()

	model := &kbReingestCountingModel{}
	nodeEngine.executor = model

	now := time.Now().Unix()
	ev := kbEvent{
		Source: "ext:larkx", Ref: "chat-remote", ChatName: "Remote Chat",
		MsgID: "m1", Sender: "Alice", ChatKind: "dm",
		Text: "remote-node-backfill-keyword-555", At: time.Unix(now-60, 0),
	}
	id := insertLegacyFailedOutboxForTest(t, nodeDB, ev, now-60)
	nodeEngine.ingest.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)

	// Non-master token must be rejected.
	if res := callKBPlacement(mux, http.MethodPost, "/api/super/kb/outbox/reingest", "wrong-tok", fmt.Sprintf(`{"event_ids":[%q]}`, id)); res.Code != http.StatusUnauthorized && res.Code != http.StatusForbidden {
		t.Fatalf("unauthorized status = %d", res.Code)
	}
	// Master token forwards across the node tunnel and re-ingests cleanly.
	res := callKBPlacement(mux, http.MethodPost, "/api/super/kb/outbox/reingest", "test-tok", fmt.Sprintf(`{"event_ids":[%q]}`, id))
	if res.Code != http.StatusOK {
		t.Fatalf("remote reingest HTTP %d: %s", res.Code, res.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(res.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Summary.Stored != 1 || resp.After.OutboxFailed != 0 || resp.After.Receipts != resp.Before.Receipts+1 {
		t.Fatalf("unexpected remote response: %+v", resp)
	}
	hits, err := nodeEngine.kbSearch(context.Background(), "remote-node-backfill-keyword-555", "", 10, false)
	if err != nil || len(hits) != 1 {
		t.Fatalf("remote search hits=%d err=%v, want 1", len(hits), err)
	}
	runAllKBLanesForTest(t, nodeEngine)
	if model.calls != 0 {
		t.Fatalf("expected 0 model calls on remote node, got %d", model.calls)
	}
	_ = sp
}


func TestKBReingestFailedSchemaUpgradeRestartZeroCallsAndPreservesPending(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node")
	live := filepath.Join(root, "live")
	db := openTestKBRuntimeDB(t, live)
	if err := writeKBOwnerRecord(live, kbOwnerRecord{Epoch: 3}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	openRuntime := func() (*kbOwnerRuntime, *kbReingestCountingModel) {
		o := &kbOwnerRuntime{root: root}
		if err := o.openLocked(3); err != nil {
			t.Fatal(err)
		}
		if err := o.engine.bringUp(context.Background()); err != nil {
			t.Fatal(err)
		}
		o.mu.Lock()
		o.renewLeaseLocked()
		o.mu.Unlock()
		o.engine.mu.Lock()
		o.engine.status = kbStatusOn
		o.engine.mu.Unlock()
		m := &kbReingestCountingModel{}
		o.engine.executor = m
		return o, m
	}

	rt1, m1 := openRuntime()
	e := rt1.engine
	in := e.ingest
	now := e.clock().Unix()

	// Seed a baseline compressed chat helper.
	seedCompressedChat := func(ref, msgID string, ts int64, compressStatus string) (string, string) {
		ev := kbEvent{
			Source: "ext:larkx", Ref: ref, ChatName: "Chat " + ref,
			MsgID: msgID, Sender: "Alice", ChatKind: "dm",
			Text: "baseline message " + ref, At: time.Unix(ts, 0),
		}
		if err := in.enqueue(ev); err != nil {
			t.Fatal(err)
		}
		evID := ev.Source + ":" + ev.Ref + ":" + ev.MsgID
		if _, err := e.db.Exec(`UPDATE kb_outbox SET created_at=? WHERE event_id=?`, ts, evID); err != nil {
			t.Fatal(err)
		}
		if err := in.drainDue(context.Background(), 20); err != nil {
			t.Fatal(err)
		}
		oid := kbObjectIDFor(ev)
		var ih string
		if err := e.db.QueryRow(`SELECT input_hash FROM kb_objects WHERE object_id=?`, oid).Scan(&ih); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.Exec(`INSERT INTO kb_entity_meta(object_id, covered_ts, covered_event_id, compress_partial, updated_at)
			VALUES(?,?,?,0,?) ON CONFLICT(object_id) DO UPDATE SET covered_ts=excluded.covered_ts, covered_event_id=excluded.covered_event_id, compress_partial=0`,
			oid, ts, evID, ts); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.Exec(`INSERT INTO kb_jobs(job_id,lane,object_id,dedupe_key,status,input_hash,created_at,updated_at)
			VALUES(?, 'compress', ?, ?, ?, ?, ?, ?),
			      (?, 'topic', ?, ?, 'done', ?, ?, ?),
			      (?, 'project', ?, ?, 'done', ?, ?, ?)`,
			"c-"+ref, oid, "compress:"+oid+":"+ih, compressStatus, ih, ts, ts,
			"t-"+ref, oid, "topic:"+oid+":"+ih, ih, ts, ts,
			"p-"+ref, oid, "project:"+oid+":"+ih, ih, ts, ts,
		); err != nil {
			t.Fatal(err)
		}
		return oid, evID
	}

	// Chat A: compressed & clean -> backfilled rows after watermark MUST advance watermark.
	oidA, _ := seedCompressedChat("chat-wm-clean", "m0", now-1000, kbJobDone)
	evA1 := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-clean", ChatName: "Chat chat-wm-clean",
		MsgID: "m1", Sender: "Bob", ChatKind: "dm",
		Text: "watermark-clean-backfill-1", At: time.Unix(now-500, 0),
	}
	evA2 := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-clean", ChatName: "Chat chat-wm-clean",
		MsgID: "m2", Sender: "Bob", ChatKind: "dm",
		Text: "watermark-clean-backfill-2", At: time.Unix(now-400, 0),
	}
	idA1 := insertLegacyFailedOutboxForTest(t, e.db, evA1, now-500)
	idA2 := insertLegacyFailedOutboxForTest(t, e.db, evA2, now-400)
	in.recordOutboxFailReason(idA1, kbOutboxReasonMissingSearchProject)
	in.recordOutboxFailReason(idA2, kbOutboxReasonMissingSearchProject)

	// Chat B: compressed, PLUS an existing un-compressed stored message after watermark.
	// Backfilling a later failed row MUST NOT advance watermark past the normal stored message.
	oidB, wmEventB := seedCompressedChat("chat-wm-normal-stored", "m0", now-1000, kbJobDone)
	normalEvB := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-normal-stored", ChatName: "Chat chat-wm-normal-stored",
		MsgID: "m-normal", Sender: "Carol", ChatKind: "dm",
		Text: "normal message waiting for compress", At: time.Unix(now-600, 0),
	}
	if err := in.enqueue(normalEvB); err != nil {
		t.Fatal(err)
	}
	normalIDB := normalEvB.Source + ":" + normalEvB.Ref + ":" + normalEvB.MsgID
	if _, err := e.db.Exec(`UPDATE kb_outbox SET created_at=? WHERE event_id=?`, now-600, normalIDB); err != nil {
		t.Fatal(err)
	}
	// Restore done job for the updated input_hash to simulate a legacy backlog after watermark.
	if err := in.drainDue(context.Background(), 20); err != nil {
		t.Fatal(err)
	}
	var ihB string
	if err := e.db.QueryRow(`SELECT input_hash FROM kb_objects WHERE object_id=?`, oidB).Scan(&ihB); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE kb_jobs SET input_hash=?, status='done' WHERE object_id=? AND lane='compress'`, ihB, oidB); err != nil {
		t.Fatal(err)
	}
	evBFailed := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-normal-stored", ChatName: "Chat chat-wm-normal-stored",
		MsgID: "m-fail", Sender: "Bob", ChatKind: "dm",
		Text: "failed-after-normal-stored", At: time.Unix(now-400, 0),
	}
	idBFailed := insertLegacyFailedOutboxForTest(t, e.db, evBFailed, now-400)
	in.recordOutboxFailReason(idBFailed, kbOutboxReasonMissingSearchProject)

	// Chat C: compressed, PLUS a pending live outbox message between watermark and backfilled row.
	oidC, wmEventC := seedCompressedChat("chat-wm-pending-outbox", "m0", now-1000, kbJobDone)
	pendingEvC := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-pending-outbox", ChatName: "Chat chat-wm-pending-outbox",
		MsgID: "m-pend", Sender: "Carol", ChatKind: "dm",
		Text: "pending live message", At: time.Unix(now-600, 0),
	}
	if err := in.enqueue(pendingEvC); err != nil {
		t.Fatal(err)
	}
	pendingIDC := pendingEvC.Source + ":" + pendingEvC.Ref + ":" + pendingEvC.MsgID
	if _, err := e.db.Exec(`UPDATE kb_outbox SET created_at=?, next_at=? WHERE event_id=?`, now-600, now+3600, pendingIDC); err != nil {
		t.Fatal(err)
	}
	evCFailed := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-pending-outbox", ChatName: "Chat chat-wm-pending-outbox",
		MsgID: "m-fail", Sender: "Bob", ChatKind: "dm",
		Text: "failed-after-pending-outbox", At: time.Unix(now-400, 0),
	}
	idCFailed := insertLegacyFailedOutboxForTest(t, e.db, evCFailed, now-400)
	in.recordOutboxFailReason(idCFailed, kbOutboxReasonMissingSearchProject)

	// Chat D: latest compress job is still pending -> watermark MUST NOT advance.
	oidD, wmEventD := seedCompressedChat("chat-wm-job-pending", "m0", now-1000, kbJobPending)
	evDFailed := kbEvent{
		Source: "ext:larkx", Ref: "chat-wm-job-pending", ChatName: "Chat chat-wm-job-pending",
		MsgID: "m-fail", Sender: "Bob", ChatKind: "dm",
		Text: "failed-while-compress-pending", At: time.Unix(now-400, 0),
	}
	idDFailed := insertLegacyFailedOutboxForTest(t, e.db, evDFailed, now-400)
	in.recordOutboxFailReason(idDFailed, kbOutboxReasonMissingSearchProject)

	// Execute reingest for all 5 failed rows.
	resp, err := rt1.reingestFailed(context.Background(), 3, kbReingestFailedRequest{
		EventIDs: []string{idA1, idA2, idBFailed, idCFailed, idDFailed},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Summary.Stored != 5 {
		t.Fatalf("stored=%d, want 5 (%+v)", resp.Summary.Stored, resp)
	}

	// Verify watermarks:
	// - Chat A advanced to (now-400, idA2).
	// - Chats B, C, D did NOT advance past their original watermarks.
	checkWM := func(oid string, wantTS int64, wantEventID string) {
		t.Helper()
		var gotTS int64
		var gotID string
		if err := e.db.QueryRow(`SELECT covered_ts, covered_event_id FROM kb_entity_meta WHERE object_id=?`, oid).Scan(&gotTS, &gotID); err != nil {
			t.Fatal(err)
		}
		if gotTS != wantTS || gotID != wantEventID {
			t.Fatalf("watermark(%s) = (%d, %q), want (%d, %q)", oid, gotTS, gotID, wantTS, wantEventID)
		}
	}
	checkWM(oidA, now-400, idA2)
	checkWM(oidB, now-1000, wmEventB)
	checkWM(oidC, now-1000, wmEventC)
	checkWM(oidD, now-1000, wmEventD)

	// Now isolate Chat A's schema-upgrade restart check: remove Chats B/C/D
	// from the DB so only Chat A's backfilled state is evaluated across the
	// simulated kb_schema_version bump -> restart -> repairKBCompressBacklogTx.
	for _, oid := range []string{oidB, oidC, oidD} {
		if _, err := e.db.Exec(`DELETE FROM kb_jobs WHERE object_id=?`, oid); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.Exec(`DELETE FROM kb_objects WHERE object_id=?`, oid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.Exec(`DELETE FROM kb_outbox WHERE event_id=?`, pendingIDC); err != nil {
		t.Fatal(err)
	}
	// Simulate an older schema version before restart so bringUp runs repairKBCompressBacklogTx.
	if _, err := e.db.Exec(`UPDATE kv SET v='9' WHERE k=?`, kbSchemaKey); err != nil {
		t.Fatal(err)
	}
	if err := rt1.closeLocked(); err != nil {
		t.Fatal(err)
	}
	if m1.calls != 0 {
		t.Fatalf("phase 1 calls=%d, want 0", m1.calls)
	}

	rt2, m2 := openRuntime()
	defer rt2.closeLocked()
	// Confirm schema migration ran back up to current version.
	if ver, err := kbKVString(rt2.engine.db, kbSchemaKey); err != nil || ver != fmt.Sprintf("%d", kbSchemaVersion) {
		t.Fatalf("schema version after restart = %q err=%v, want %d", ver, err, kbSchemaVersion)
	}
	if _, err := rt2.engine.db.Exec(`UPDATE kb_objects SET last_seen_at=last_seen_at-7200 WHERE kind='chat'`); err != nil {
		t.Fatal(err)
	}
	runAllKBLanesForTest(t, rt2.engine)
	if m2.calls != 0 {
		t.Fatalf("expected 0 model calls after schema-upgrade restart, got %d (%v)", m2.calls, m2.lanes)
	}
	var compressStatus string
	var compressPartial int
	if err := rt2.engine.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=? AND lane='compress' ORDER BY rowid DESC LIMIT 1`, oidA).Scan(&compressStatus); err != nil {
		t.Fatal(err)
	}
	if err := rt2.engine.db.QueryRow(`SELECT compress_partial FROM kb_entity_meta WHERE object_id=?`, oidA).Scan(&compressPartial); err != nil {
		t.Fatal(err)
	}
	if compressStatus != kbJobDone || compressPartial != 0 {
		t.Fatalf("Chat A reopened on upgrade restart: status=%s compress_partial=%d", compressStatus, compressPartial)
	}
	for _, kw := range []string{"watermark-clean-backfill-1", "watermark-clean-backfill-2"} {
		hits, err := rt2.engine.kbSearch(context.Background(), kw, "", 10, false)
		if err != nil || len(hits) != 1 {
			t.Fatalf("search %q after upgrade restart = %d err=%v, want 1", kw, len(hits), err)
		}
	}
}

func TestKBReingestFailedBatchAuditAndPartialAbortResume(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	e := sp.kb
	in := e.ingest
	now := e.clock().Unix()

	makeIDs := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := 0; i < n; i++ {
			ev := kbEvent{
				Source: "ext:larkx", Ref: "chat-audit-" + prefix, ChatName: "Audit " + prefix,
				MsgID: fmt.Sprintf("m%d", i), Sender: "Alice", ChatKind: "dm",
				Text: fmt.Sprintf("secret-body-%s-%d", prefix, i), At: time.Unix(now-200+int64(i), 0),
			}
			id := insertLegacyFailedOutboxForTest(t, sp.db, ev, now-200+int64(i))
			in.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)
			out[i] = id
		}
		return out
	}

	// 1. Two separate batches must BOTH keep independent audit records in kv.
	b1 := makeIDs("b1", 3)
	b2 := makeIDs("b2", 3)
	r1, err := e.reingestFailed(context.Background(), kbReingestFailedRequest{EventIDs: b1})
	if err != nil || r1.Summary.Stored != 3 || r1.BatchID == "" {
		t.Fatalf("batch 1 failed: resp=%+v err=%v", r1, err)
	}
	r2, err := e.reingestFailed(context.Background(), kbReingestFailedRequest{EventIDs: b2})
	if err != nil || r2.Summary.Stored != 3 || r2.BatchID == "" || r2.BatchID == r1.BatchID {
		t.Fatalf("batch 2 failed: resp=%+v err=%v", r2, err)
	}

	readAudit := func(batchID string) kbReingestAuditRecord {
		t.Helper()
		raw, err := kbKVString(sp.db, kbReingestAuditPrefix+batchID)
		if err != nil || raw == "" {
			t.Fatalf("missing batch audit %s: err=%v", batchID, err)
		}
		if strings.Contains(raw, "secret-body-") {
			t.Fatalf("batch audit %s leaked message body: %s", batchID, raw)
		}
		var rec kbReingestAuditRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	a1 := readAudit(r1.BatchID)
	a2 := readAudit(r2.BatchID)
	if len(a1.Items) != 3 || a1.Items[0].EventID != b1[0] || a1.Items[0].Status != "stored" || a1.Items[0].EventIDHash == "" {
		t.Fatalf("unexpected batch 1 audit: %+v", a1)
	}
	if len(a2.Items) != 3 || a2.Items[0].EventID != b2[0] || a2.Items[0].Status != "stored" {
		t.Fatalf("unexpected batch 2 audit: %+v", a2)
	}

	// 2. Mid-batch timeout/cancel returns partial results (not nil error),
	// marks remaining IDs as not_processed, persists audit, and resumes on retry.
	b3 := makeIDs("abort", 6)
	ctx, cancel := context.WithCancel(context.Background())
	e.reingestAfterItemHook = func(idx int) {
		if idx == 1 {
			cancel()
		}
	}
	rAbort, err := e.reingestFailed(ctx, kbReingestFailedRequest{EventIDs: b3})
	e.reingestAfterItemHook = nil
	if err != nil {
		t.Fatalf("aborted batch returned error instead of partial response: %v", err)
	}
	if !rAbort.Aborted || rAbort.AbortReason == "" {
		t.Fatalf("expected aborted=true with reason, got %+v", rAbort)
	}
	if rAbort.Summary.Stored != 2 || rAbort.Summary.NotProcessed != 4 || len(rAbort.Results) != 6 {
		t.Fatalf("unexpected partial summary: %+v results=%+v", rAbort.Summary, rAbort.Results)
	}
	if rAbort.After.Receipts != rAbort.Before.Receipts+2 || rAbort.After.OutboxFailed != rAbort.Before.OutboxFailed-2 {
		t.Fatalf("partial before/after mismatch: before=%+v after=%+v", rAbort.Before, rAbort.After)
	}
	for i := 0; i < 6; i++ {
		want := "stored"
		if i >= 2 {
			want = "not_processed"
		}
		if rAbort.Results[i].EventID != b3[i] || rAbort.Results[i].Status != want {
			t.Fatalf("result[%d] = %+v, want event=%s status=%s", i, rAbort.Results[i], b3[i], want)
		}
	}
	aAbort := readAudit(rAbort.BatchID)
	if !aAbort.Aborted || len(aAbort.Items) != 6 || aAbort.Items[1].Status != "stored" || aAbort.Items[2].Status != "not_processed" {
		t.Fatalf("unexpected aborted audit: %+v", aAbort)
	}

	// Re-submit the exact same 6 IDs with a live context -> first 2 already_stored, last 4 stored.
	rResume, err := e.reingestFailed(context.Background(), kbReingestFailedRequest{EventIDs: b3})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if rResume.Aborted || rResume.Summary.AlreadyStored != 2 || rResume.Summary.Stored != 4 || rResume.Summary.NotProcessed != 0 {
		t.Fatalf("unexpected resume response: %+v", rResume)
	}
	if rResume.After.Receipts != rResume.Before.Receipts+4 {
		t.Fatalf("resume receipts mismatch: before=%d after=%d", rResume.Before.Receipts, rResume.After.Receipts)
	}
	var batchCount int
	if err := sp.db.QueryRow(`SELECT count(*) FROM kv WHERE k LIKE ?`, kbReingestAuditPrefix+"%").Scan(&batchCount); err != nil || batchCount != 4 {
		t.Fatalf("distinct batch audit count = %d err=%v, want 4", batchCount, err)
	}
}

func TestKBReingestFailedErrorReceiptsHideHiddenObjectAndRollbackStatus(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	srv := sp.s
	startKBEngine(t, sp)
	e := sp.kb
	now := e.clock().Unix()

	// Seed a trashed primary chat and merge another source into it.
	trashedEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-hidden-primary-secret-999", ChatName: "Hidden Primary",
		MsgID: "m0", Sender: "A", ChatKind: "dm", Text: "hidden", At: time.Unix(now-200, 0),
	}
	trashedOID := kbObjectIDFor(trashedEv)
	if err := (&kbObjectStore{db: sp.db}).upsert(&kbObject{
		ID: trashedOID, Kind: kbKindChat, Path: e.ingest.relPath(trashedEv), Title: trashedEv.ChatName,
		Status: kbObjectTrashed, Private: true, LastSeenAt: now - 200, UpdatedAt: now - 200,
	}); err != nil {
		t.Fatal(err)
	}
	mergedEv := kbEvent{
		Source: "ext:larkx", Ref: "chat-merged-into-hidden", ChatName: "Merged Source",
		MsgID: "m1", Sender: "A", ChatKind: "dm", Text: "reingest error test", At: time.Unix(now-100, 0),
	}
	mergedOID := kbObjectIDFor(mergedEv)
	if err := e.store.writeText("m-err.json", `{"merge_id":"m-err","kind":"chat","primary":"`+trashedOID+`","merged":"`+mergedOID+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(
		`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,split,created_at) VALUES('m-err','chat',?,?, 'm-err.json', 0, ?)`,
		trashedOID, mergedOID, now-100,
	); err != nil {
		t.Fatal(err)
	}
	id := insertLegacyFailedOutboxForTest(t, sp.db, mergedEv, now-100)
	e.ingest.recordOutboxFailReason(id, kbOutboxReasonMissingSearchProject)

	mux := http.NewServeMux()
	srv.kbRoutes(mux)

	// Hidden: refused before anything is written, and the reply does not name it.
	hidden := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: []string{id}})
	if body := hidden.Body.String(); !strings.Contains(body, `"rejected":1`) || strings.Contains(body, trashedOID) {
		t.Fatalf("line for a hidden archive: %s", body)
	}
	assertKBSourceTestCount(t, sp.db, "SELECT count(*) FROM kb_receipts", 0)
	if _, err := sp.db.Exec("UPDATE kb_objects SET status='active' WHERE object_id=?", trashedOID); err != nil {
		t.Fatal(err)
	}

	// Case 1 (P2-2): Failure inside transaction (receipt insert error) MUST NOT leak hidden primary object_id.
	if _, err := sp.db.Exec(`CREATE TEMP TRIGGER fail_receipt_once BEFORE INSERT ON kb_receipts BEGIN SELECT RAISE(ABORT, 'injected receipt error'); END`); err != nil {
		t.Fatal(err)
	}
	rec := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: []string{id}})
	if _, err := sp.db.Exec(`DROP TRIGGER IF EXISTS temp.fail_receipt_once`); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), trashedOID) {
		t.Fatalf("failure receipt leaked hidden object_id %q: %s", trashedOID, rec.Body.String())
	}
	var resp kbReingestFailedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Status != "failed" || resp.Results[0].ObjectID != "" {
		t.Fatalf("unexpected failure result: %+v", resp.Results)
	}

	// Case 2 (P2-3): Concurrent receipt insert conflict (INSERT OR IGNORE returns 0 rows)
	// rolls back kb_outbox, so response MUST report status="failed" (NOT "already_stored")
	// and MUST NOT leak hidden object_id.
	lineHash := kbHash(mergedEv.Source, mergedEv.Ref, mergedEv.MsgID, mergedEv.Text)
	bodyHash := kbHash(mergedEv.Text)
	trigSQL := fmt.Sprintf(
		`CREATE TEMP TRIGGER race_receipt_conflict AFTER UPDATE OF status ON kb_outbox WHEN NEW.event_id='%s' AND NEW.status='stored' BEGIN INSERT OR IGNORE INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts) VALUES('%s','%s','%s','%s','%s','%s','dm',%d); END`,
		id, mergedEv.Source, mergedEv.Ref, trashedOID, e.ingest.relPath(mergedEv), lineHash, bodyHash, now-100,
	)
	if _, err := sp.db.Exec(trigSQL); err != nil {
		t.Fatal(err)
	}
	rec2 := postKBReingestHTTP(t, mux, srv.token, kbReingestFailedRequest{EventIDs: []string{id}})
	if _, err := sp.db.Exec(`DROP TRIGGER IF EXISTS temp.race_receipt_conflict`); err != nil {
		t.Fatal(err)
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("conflict HTTP %d: %s", rec2.Code, rec2.Body.String())
	}
	if strings.Contains(rec2.Body.String(), trashedOID) {
		t.Fatalf("conflict receipt leaked hidden object_id %q: %s", trashedOID, rec2.Body.String())
	}
	var resp2 kbReingestFailedResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if len(resp2.Results) != 1 || resp2.Results[0].Status != "failed" || resp2.Results[0].ObjectID != "" {
		t.Fatalf("receipt conflict returned %+v, want status=failed object_id=''", resp2.Results)
	}
	var outboxStatus string
	if err := sp.db.QueryRow(`SELECT status FROM kb_outbox WHERE event_id=?`, id).Scan(&outboxStatus); err != nil {
		t.Fatal(err)
	}
	if outboxStatus != kbOutboxFailed {
		t.Fatalf("outbox status after rollback = %s, want failed", outboxStatus)
	}
}
