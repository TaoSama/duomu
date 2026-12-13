package collie

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The sender claims rows bound to the pairing it was constructed with, so its
// HTTP requests must never follow a pairing that changed underneath it.
func TestReportOutboxDoesNotCrossPairingAfterHubSwitch(t *testing.T) {
	instance, report := uuid.NewString(), newReportID(t)
	var hubAPosts, hubBPosts atomic.Int32
	hubA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubAPosts.Add(1)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hub A unavailable"})
	}))
	defer hubA.Close()
	hubB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubBPosts.Add(1)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown worker instance", "code": "unknown_instance"})
	}))
	defer hubB.Close()

	useCLITestHub(t, hubA.URL)
	store := openTestOutbox(t, collieDir())
	payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: "bound to hub A"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: hubA.URL,
		Scope: reportOutboxScope("test-token"), Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sender, err := newReportOutboxSender(store, hubA.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if hubAPosts.Load() != 1 {
		t.Fatalf("hub A posts=%d, want 1", hubAPosts.Load())
	}
	pending, err := store.get(instance, report)
	if err != nil || pending.State != reportOutboxPending {
		t.Fatalf("row after hub A 503: %+v, %v", pending, err)
	}

	// Pairing moves to another hub while the long-lived sender keeps running.
	if err := os.WriteFile(filepath.Join(collieDir(), "addr"), []byte(hubB.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(collieDir(), "token"), []byte("other-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if hubBPosts.Load() != 0 {
		t.Fatalf("hub B received %d posts carrying the old hub's report payload", hubBPosts.Load())
	}
	pending, err = store.get(instance, report)
	if err != nil || pending.State != reportOutboxPending || pending.Attempts != 1 {
		t.Fatalf("row after pairing switch: %+v, %v", pending, err)
	}
}

// A 200 response that cannot prove the matching committed receipt must not
// delete the queued report; trigger_id and entry_id are required strings.
func TestReportOutboxRejectsSuccessAckMissingReceiptFields(t *testing.T) {
	instance, report := uuid.NewString(), newReportID(t)
	var posts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch posts.Add(1) {
		case 1:
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "instance_id": instance, "report_id": report, "request_id": report,
			})
		default:
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "instance_id": instance, "report_id": report, "request_id": report,
				"trigger_id": 42, "entry_id": true,
			})
		}
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)
	store := openTestOutbox(t, collieDir())
	payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: "needs full receipt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: hub.URL,
		Scope: reportOutboxScope("test-token"), Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sender, err := newReportOutboxSender(store, hub.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 {
		t.Fatalf("posts=%d, want 1", posts.Load())
	}
	pending, err := store.get(instance, report)
	if err != nil || pending.State != reportOutboxPending {
		t.Fatalf("report without receipt strings was accepted: %+v, %v", pending, err)
	}

	// Non-string receipt fields do not satisfy the contract either.
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 2 {
		t.Fatalf("posts=%d, want 2", posts.Load())
	}
	if pending, err := store.get(instance, report); err != nil || pending.State != reportOutboxPending {
		t.Fatalf("report with typed receipt fields was accepted: %+v, %v", pending, err)
	}
}
