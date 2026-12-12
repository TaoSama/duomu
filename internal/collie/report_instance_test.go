package collie

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newV2ReportFixture(t *testing.T) (*Super, string) {
	t.Helper()
	sp := newReportReceiptFixture(t)
	w := sp.st.Workers["worker-1"]
	w.InstanceID = uuid.NewString()
	w.SummaryTitle = "Fix pagination regression"
	w.Session = "private-native-session"
	if err := sp.persistWorkerRegistrationLocked(w); err != nil {
		t.Fatal(err)
	}
	return sp, w.InstanceID
}

func newReportID(t *testing.T) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id.String()
}

func postV2Report(sp *Super, instance, report, worker, text string) (int, map[string]any) {
	payload, err := json.Marshal(map[string]string{"instance_id": instance, "report_id": report, "worker": worker, "text": text})
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/super/report/v2", strings.NewReader(string(payload)))
	req.Header.Set("Authorization", "Bearer report-test-token")
	rec := httptest.NewRecorder()
	sp.s.superReportV2(rec, req)
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		panic(err)
	}
	return rec.Code, response
}

func TestReportV2SourceSnapshotAndReplay(t *testing.T) {
	sp, instance := newV2ReportFixture(t)
	report := newReportID(t)
	status, first := postV2Report(sp, instance, report, "worker-1", "regression passed")
	if status != http.StatusOK || first["replayed"] != false || first["instance_id"] != instance || first["report_id"] != report {
		t.Fatalf("first V2 report: %d %+v", status, first)
	}
	entry := sp.st.Entries[0]
	source := entry.ReportSource
	if source == nil || source.Title != "Fix pagination regression" || source.Agent != "Codex" || source.Machine == "" ||
		source.Worker != "worker-1" || !source.CreatedAt.Equal(sp.st.Workers["worker-1"].CreatedAt) || source.PaneID != "wA:p1" || source.Session != "private-native-session" {
		t.Fatalf("durable source snapshot: %+v", source)
	}
	public := sp.receiptEntriesLocked(sp.st.Entries, map[string]receiptMachine{}, nil)
	if public[0].ReportSource.Session != "" || entry.ReportSource.Session != "private-native-session" {
		t.Fatalf("browser source leaked or mutated durable entry: public=%+v durable=%+v", public[0].ReportSource, entry.ReportSource)
	}
	encoded, err := json.Marshal(public[0].ReportSource)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-native-session") {
		t.Fatalf("browser source contains native session: %s", encoded)
	}

	oldWorker := *sp.st.Workers["worker-1"]
	replacement := &Worker{Name: "worker-1", Kind: "codex", Thread: "chat:replacement", InstanceID: uuid.NewString(), CreatedAt: time.Now()}
	sp.st.Workers["worker-1"] = replacement
	if err := sp.persistWorkerRegistrationLocked(replacement); err != nil {
		t.Fatal(err)
	}
	status, replay := postV2Report(sp, instance, report, "worker-1", "regression passed")
	if status != http.StatusOK || replay["replayed"] != true || replay["trigger_id"] != first["trigger_id"] || replay["entry_id"] != first["entry_id"] {
		t.Fatalf("old instance replay: %d %+v", status, replay)
	}
	stored := loadEntryByID(sp.db, entry.ID)
	if stored == nil || stored.ReportSource == nil || stored.ReportSource.Title != source.Title {
		t.Fatalf("replayed report changed original title snapshot: %+v", stored)
	}
	status, stale := postV2Report(sp, instance, newReportID(t), "worker-1", "late unsubmitted report")
	if status != http.StatusConflict || stale["code"] != "stale_instance" {
		t.Fatalf("stale instance: %d %+v", status, stale)
	}
	status, conflict := postV2Report(sp, instance, report, "worker-1", "changed body")
	if status != http.StatusConflict || conflict["code"] != "report_conflict" {
		t.Fatalf("report conflict: %d %+v", status, conflict)
	}
	if replacement.LastReport != "" || oldWorker.LastReport != "regression passed" {
		t.Fatalf("replacement updated or original lost: replacement=%q original=%q", replacement.LastReport, oldWorker.LastReport)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 1 || entries != 1 || receipts != 1 {
		t.Fatalf("V2 replay rows: triggers=%d entries=%d receipts=%d", triggers, entries, receipts)
	}
}

func TestReportV2BindingAndExpiryFailures(t *testing.T) {
	sp, instance := newV2ReportFixture(t)
	if status, response := postV2Report(sp, uuid.NewString(), newReportID(t), "", "unknown"); status != http.StatusNotFound || response["code"] != "unknown_instance" {
		t.Errorf("unknown instance: %d %+v", status, response)
	}
	if status, response := postV2Report(sp, instance, newReportID(t), "another-worker", "mismatch"); status != http.StatusConflict || response["code"] != "worker_mismatch" {
		t.Errorf("worker mismatch: %d %+v", status, response)
	}
	req := reportRequest{Protocol: reportV2Protocol, Principal: instance, AuthPrincipal: "dev:another", InstanceID: instance,
		RequestID: newReportID(t), Text: "wrong computer"}
	if _, _, err := sp.submitReport(t.Context(), req); !errors.Is(err, errReportInstanceAuth) {
		t.Errorf("cross-computer instance: %v", err)
	}

	oldID, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	millis := time.Now().Add(-reportRetryWindow - time.Hour).UnixMilli()
	for i := range 6 {
		oldID[i] = byte(millis >> (40 - 8*i))
	}
	if status, response := postV2Report(sp, instance, oldID.String(), "worker-1", "expired"); status != http.StatusConflict || response["code"] != "report_expired" {
		t.Errorf("expired report: %d %+v", status, response)
	}
	if triggers, entries, receipts := reportCounts(t, sp.db); triggers != 0 || entries != 0 || receipts != 0 {
		t.Fatalf("failed V2 requests wrote rows: %d %d %d", triggers, entries, receipts)
	}
}

func TestReportV2DeletedThreadAndInputValidation(t *testing.T) {
	sp, instance := newV2ReportFixture(t)
	worker := sp.st.Workers["worker-1"]
	worker.Thread = "chat:deleted"
	if status, response := postV2Report(sp, instance, newReportID(t), "worker-1", "missing thread"); status != http.StatusConflict || response["code"] != "thread_deleted" {
		t.Errorf("deleted thread: %d %+v", status, response)
	}
	for _, test := range []struct {
		name, instance, report, text string
		want                         int
	}{
		{"instance version", newReportID(t), newReportID(t), "text", http.StatusBadRequest},
		{"uppercase instance", strings.ToUpper(instance), newReportID(t), "text", http.StatusBadRequest},
		{"report version", instance, uuid.NewString(), "text", http.StatusBadRequest},
		{"empty text", instance, newReportID(t), "  ", http.StatusUnprocessableEntity},
		{"large text", instance, newReportID(t), strings.Repeat("x", reportV2MaxTextBytes+1), http.StatusUnprocessableEntity},
	} {
		t.Run(test.name, func(t *testing.T) {
			if status, _ := postV2Report(sp, test.instance, test.report, "worker-1", test.text); status != test.want {
				t.Errorf("status %d, want %d", status, test.want)
			}
		})
	}
}
