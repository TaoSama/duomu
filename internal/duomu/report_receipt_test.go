package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func postKeyedReport(sp *Super, body map[string]any) (int, map[string]any) {
	payload, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/super/report", strings.NewReader(string(payload)))
	req.Header.Set("Authorization", "Bearer report-test-token")
	rec := httptest.NewRecorder()
	sp.s.superReport(rec, req)
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		panic(fmt.Sprintf("decode report response %q: %v", rec.Body.String(), err))
	}
	return rec.Code, response
}

func reportCounts(t *testing.T, db *sql.DB) (triggers, entries, receipts int) {
	t.Helper()
	for query, dest := range map[string]*int{
		`SELECT count(*) FROM triggers`:        &triggers,
		`SELECT count(*) FROM entries`:         &entries,
		`SELECT count(*) FROM report_receipts`: &receipts,
	} {
		if err := db.QueryRow(query).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	return
}

func newReportReceiptFixture(t *testing.T) *Super {
	t.Helper()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.s.token = "report-test-token"
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Kind: "codex", Thread: mainThread,
		PaneID: "wA:p1", CreatedAt: time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)}
	return sp
}

func TestReportReceiptReplaysAcrossReplacementAndRestart(t *testing.T) {
	sp := newReportReceiptFixture(t)
	body := map[string]any{"pane": "wA:p1", "text": "  regression passed  ", "request_id": "report-1", "re": "t41"}
	status, first := postKeyedReport(sp, body)
	if status != http.StatusOK || first["replayed"] != false || first["trigger_id"] == "" || first["entry_id"] == "" {
		t.Fatalf("first report: %d %+v", status, first)
	}
	if got := sp.st.Workers["worker-1"].LastReport; got != "regression passed" {
		t.Fatalf("saved report %q", got)
	}

	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: "chat:replacement", PaneID: "wB:p2", CreatedAt: time.Now()}
	status, replay := postKeyedReport(sp, body)
	if status != http.StatusOK || replay["replayed"] != true || replay["trigger_id"] != first["trigger_id"] || replay["entry_id"] != first["entry_id"] || replay["accepted_at"] != first["accepted_at"] {
		t.Fatalf("replayed report: %d %+v, first %+v", status, replay, first)
	}
	if got := sp.st.Workers["worker-1"].LastReport; got != "" {
		t.Fatalf("replay updated replacement: %q", got)
	}
	for _, change := range []map[string]any{
		{"pane": "wA:p1", "text": "changed", "request_id": "report-1", "re": "t41"},
		{"pane": "wA:p1", "text": "  regression passed  ", "request_id": "report-1", "re": "t99"},
		{"worker": "worker-1", "text": "  regression passed  ", "request_id": "report-1", "re": "t41"},
	} {
		if status, response := postKeyedReport(sp, change); status != http.StatusConflict {
			t.Errorf("conflicting request: %d %+v", status, response)
		}
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 1 || entries != 1 || receipts != 1 {
		t.Fatalf("after replays: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}

	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.s.token = sp.s.token
	sp.s.sup = restarted
	status, replay = postKeyedReport(restarted, body)
	if status != http.StatusOK || replay["trigger_id"] != first["trigger_id"] || replay["entry_id"] != first["entry_id"] {
		t.Fatalf("replay after restart: %d %+v", status, replay)
	}
	if triggers, entries, receipts := reportCounts(t, restarted.db); triggers != 1 || entries != 1 || receipts != 1 {
		t.Fatalf("after restart: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
}

func TestReportReceiptConcurrentReplayPublishesOnce(t *testing.T) {
	sp := newReportReceiptFixture(t)
	const callers = 12
	responses := make([]map[string]any, callers)
	statuses := make([]int, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], responses[i] = postKeyedReport(sp, map[string]any{"worker": "worker-1", "text": "one result", "request_id": "concurrent-1"})
		}()
	}
	wg.Wait()
	replays := 0
	for i := range callers {
		if responses[i]["replayed"] == true {
			replays++
		}
		if statuses[i] != http.StatusOK || responses[i]["trigger_id"] != responses[0]["trigger_id"] || responses[i]["entry_id"] != responses[0]["entry_id"] {
			t.Errorf("response %d: status=%d body=%+v", i, statuses[i], responses[i])
		}
	}
	if replays != callers-1 {
		t.Errorf("got %d replay responses, want %d", replays, callers-1)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 1 || entries != 1 || receipts != 1 {
		t.Fatalf("concurrent reports: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
	if len(sp.st.Triggers) != 1 || len(sp.st.Entries) != 1 {
		t.Fatalf("published %d triggers and %d entries", len(sp.st.Triggers), len(sp.st.Entries))
	}
}

func TestReportReceiptRollbackThenRetry(t *testing.T) {
	sp := newReportReceiptFixture(t)
	if _, err := sp.db.Exec(`CREATE TRIGGER reject_report_receipt BEFORE INSERT ON report_receipts
		BEGIN SELECT RAISE(FAIL, 'cannot save report receipt'); END`); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"worker": "worker-1", "text": "atomic", "request_id": "atomic-1"}
	if status, _ := postKeyedReport(sp, body); status != http.StatusServiceUnavailable {
		t.Fatalf("failed transaction status %d", status)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 0 || entries != 0 || receipts != 0 {
		t.Fatalf("rolled back rows: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
	if sp.st.Workers["worker-1"].LastReport != "" || len(sp.st.Triggers) != 0 || len(sp.st.Entries) != 0 {
		t.Fatal("failed transaction changed in-memory report state")
	}
	if _, err := sp.db.Exec(`DROP TRIGGER reject_report_receipt`); err != nil {
		t.Fatal(err)
	}
	if status, response := postKeyedReport(sp, body); status != http.StatusOK || response["replayed"] != false {
		t.Fatalf("retry after rollback: %d %+v", status, response)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 1 || entries != 1 || receipts != 1 {
		t.Fatalf("committed rows: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
}

func TestReportRequestIDsScopeOnlyKeyedCalls(t *testing.T) {
	sp := newReportReceiptFixture(t)
	for _, id := range []string{"same-text-1", "same-text-2"} {
		if status, _ := postKeyedReport(sp, map[string]any{"worker": "worker-1", "text": "repeatable", "request_id": id}); status != http.StatusOK {
			t.Fatalf("keyed report %s: %d", id, status)
		}
	}
	status, legacy := postKeyedReport(sp, map[string]any{"worker": "worker-1", "text": "repeatable"})
	if status != http.StatusOK || len(legacy) != 1 || legacy["ok"] != true {
		t.Fatalf("legacy response: %d %+v", status, legacy)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 3 || entries != 3 || receipts != 2 {
		t.Fatalf("logical reports: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
}

func TestReportReceiptRetention(t *testing.T) {
	sp := newReportReceiptFixture(t)
	now := time.Now()
	for i, at := range []time.Time{now.Add(-reportReceiptRetention - time.Hour), now.Add(-time.Hour)} {
		rec := &reportReceipt{Protocol: reportV1Protocol, Principal: "master", RequestID: fmt.Sprint(i), Digest: "digest",
			WorkerName: "worker-1", WorkerGeneration: "generation", TriggerID: fmt.Sprintf("t%d", i), EntryID: fmt.Sprintf("e%d", i), AcceptedAt: at}
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeReportReceipt(tx, rec); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if err := sp.pruneReportReceipts(now); err != nil {
		t.Fatal(err)
	}
	var ids []string
	rows, err := sp.db.Query(`SELECT request_id FROM report_receipts`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "1" {
		t.Fatalf("retained request IDs %v", ids)
	}
}
