package collie

import (
	"context"
	"database/sql"
	"errors"
	"net"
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

// A pairing change between claim and send must not turn the leased row into a
// failure: it returns to the pending freeze state without burning an attempt.
func TestReportOutboxPairingChangeAfterClaimFreezesLease(t *testing.T) {
	instance, reportOne, reportTwo := uuid.NewString(), newReportID(t), newReportID(t)
	var posts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		// Only the first row carries a matching ack; anything else proves it
		// escaped the freeze and reached the wire under the old pairing.
		writeJSON(w, http.StatusOK, reportAck{"ok": true, "instance_id": instance, "report_id": reportOne,
			"request_id": reportOne, "trigger_id": "t-1", "entry_id": "e-1"})
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)
	store := openTestOutbox(t, collieDir())
	for _, report := range []string{reportOne, reportTwo} {
		payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: report})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: hub.URL,
			Scope: reportOutboxScope("test-token"), Payload: payload, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	sender, err := newReportOutboxSender(store, hub.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	// Flip the live pairing only while the second row is held in its lease, so
	// the pre-send guard (not the pre-claim one) has to freeze it.
	sender.targetCurrent = func() (string, string, error) {
		var state string
		if err := store.db.QueryRow(`SELECT state FROM report_outbox WHERE report_id=?`, reportTwo).Scan(&state); err != nil {
			return hub.URL, "test-token", nil
		}
		if state == reportOutboxSending {
			return hub.URL, "other-token", nil
		}
		return hub.URL, "test-token", nil
	}

	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.get(instance, reportOne); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("first row should be acknowledged: %v", err)
	}
	frozen, err := store.get(instance, reportTwo)
	if err != nil || frozen.State != reportOutboxPending || frozen.Attempts != 0 {
		t.Fatalf("second row must freeze as pending with no failure: %+v, %v", frozen, err)
	}
	if posts.Load() != 1 {
		t.Fatalf("frozen row was sent under the old token: posts=%d", posts.Load())
	}
}

// The long-lived service picks up a pairing changed underneath it: rows for
// the new pairing get sent, rows for the old pairing stay parked.
func TestReportOutboxServiceRefreshesPairingOnScan(t *testing.T) {
	instance, reportA, reportB := uuid.NewString(), newReportID(t), newReportID(t)
	var hubAPosts, hubBPosts atomic.Int32
	hubA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubAPosts.Add(1)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "hub A unavailable"})
	}))
	defer hubA.Close()
	hubB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hubBPosts.Add(1)
		writeJSON(w, http.StatusOK, reportAck{"ok": true, "instance_id": instance, "report_id": reportB,
			"request_id": reportB, "trigger_id": "t-b", "entry_id": "e-b"})
	}))
	defer hubB.Close()

	useCLITestHub(t, hubA.URL)
	service, err := newReportOutboxService()
	if err != nil {
		t.Fatal(err)
	}
	pairing := [2]string{hubA.URL, "test-token"}
	service.target = func() (string, string, error) { return pairing[0], pairing[1], nil }
	store := openTestOutbox(t, collieDir())
	enqueue := func(report, hub, token string) {
		t.Helper()
		payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: report})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: hub,
			Scope: reportOutboxScope(token), Payload: payload, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(reportA, hubA.URL, "test-token")
	service.scan(t.Context(), true)
	if hubAPosts.Load() != 1 {
		t.Fatalf("hub A posts=%d, want 1", hubAPosts.Load())
	}

	pairing = [2]string{hubB.URL, "other-token"}
	enqueue(reportB, hubB.URL, "other-token")
	service.scan(t.Context(), true)

	if hubBPosts.Load() != 1 {
		t.Fatalf("new pairing row got %d send attempts, want 1", hubBPosts.Load())
	}
	if _, err := store.get(instance, reportB); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("new pairing row not acknowledged: %v", err)
	}
	if old, err := store.get(instance, reportA); err != nil || old.State != reportOutboxPending {
		t.Fatalf("old pairing row must stay parked: %+v, %v", old, err)
	}
	if hubAPosts.Load() != 1 {
		t.Fatalf("old hub received %d posts, want only the pre-switch attempt", hubAPosts.Load())
	}
}

// A pairing change while a request is in flight must not turn the leased row
// into a failure (401 classified as permanent) or trigger a second physical
// POST (the transport-error retry). A valid ACK earned before the switch still
// completes the row.
func TestReportOutboxFreezesLeaseWhenPairingChangesDuringRequest(t *testing.T) {
	instance, report := uuid.NewString(), newReportID(t)

	t.Run("http error after switch freezes without an attempt", func(t *testing.T) {
		var posts atomic.Int32
		var switched atomic.Bool
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			switched.Store(true)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown worker instance", "code": "unknown_instance"})
		}))
		defer hub.Close()
		useCLITestHub(t, hub.URL)
		store := openTestOutbox(t, collieDir())
		enqueueOutboxTargetRow(t, store, instance, report, hub.URL)
		sender, err := newReportOutboxSender(store, hub.URL, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		sender.targetCurrent = func() (string, string, error) {
			if switched.Load() {
				return hub.URL, "other-token", nil
			}
			return hub.URL, "test-token", nil
		}

		if _, err := sender.drain(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if posts.Load() != 1 {
			t.Fatalf("posts=%d, want exactly one request", posts.Load())
		}
		row, err := store.get(instance, report)
		if err != nil || row.State != reportOutboxPending || row.Attempts != 0 {
			t.Fatalf("row must freeze as pending without burning an attempt: %+v, %v", row, err)
		}
	})

	t.Run("dropped connection after switch skips the physical retry", func(t *testing.T) {
		var posts atomic.Int32
		var switched atomic.Bool
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			switched.Store(true)
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("test server does not support hijacking")
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			conn.Close()
		}))
		defer hub.Close()
		useCLITestHub(t, hub.URL)
		store := openTestOutbox(t, collieDir())
		enqueueOutboxTargetRow(t, store, instance, report, hub.URL)
		sender, err := newReportOutboxSender(store, hub.URL, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		sender.targetCurrent = func() (string, string, error) {
			if switched.Load() {
				return hub.URL, "other-token", nil
			}
			return hub.URL, "test-token", nil
		}

		if _, err := sender.drain(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if posts.Load() != 1 {
			t.Fatalf("dropped request was retried under the stale pairing: posts=%d", posts.Load())
		}
		row, err := store.get(instance, report)
		if err != nil || row.State != reportOutboxPending || row.Attempts != 0 {
			t.Fatalf("row must freeze as pending without burning an attempt: %+v, %v", row, err)
		}
	})

	t.Run("valid acknowledgement before the switch still completes", func(t *testing.T) {
		var posts atomic.Int32
		var switched atomic.Bool
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			posts.Add(1)
			switched.Store(true)
			writeJSON(w, http.StatusOK, reportAck{"ok": true, "instance_id": instance, "report_id": report,
				"request_id": report, "trigger_id": "t-1", "entry_id": "e-1"})
		}))
		defer hub.Close()
		useCLITestHub(t, hub.URL)
		store := openTestOutbox(t, collieDir())
		enqueueOutboxTargetRow(t, store, instance, report, hub.URL)
		sender, err := newReportOutboxSender(store, hub.URL, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		sender.targetCurrent = func() (string, string, error) {
			if switched.Load() {
				return hub.URL, "other-token", nil
			}
			return hub.URL, "test-token", nil
		}

		if _, err := sender.drain(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		if posts.Load() != 1 {
			t.Fatalf("posts=%d, want exactly one request", posts.Load())
		}
		if _, err := store.get(instance, report); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("acknowledged row should be removed: %v", err)
		}
	})
}

func enqueueOutboxTargetRow(t *testing.T, store *reportOutboxStore, instance, report, hub string) {
	t.Helper()
	payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: report})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: hub,
		Scope: reportOutboxScope("test-token"), Payload: payload, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// The pairing guard must cover cliConnect's internal pre-connection redial:
// a first dial that fails before connecting cannot be retried 200ms later
// under a pairing that changed in the meantime. The second physical dial is
// blocked, so no request body reaches the old hub and the row stays pending.
func TestReportOutboxDialGuardBlocksRedialAfterPairingSwitch(t *testing.T) {
	instance, report := uuid.NewString(), newReportID(t)
	var dials, posts atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		writeJSON(w, http.StatusOK, reportAck{"ok": true, "instance_id": instance, "report_id": report,
			"request_id": report, "trigger_id": "t-1", "entry_id": "e-1"})
	}))
	defer hub.Close()
	useCLITestHub(t, hub.URL)
	store := openTestOutbox(t, collieDir())
	enqueueOutboxTargetRow(t, store, instance, report, hub.URL)

	baseTransport := http.DefaultTransport.(*http.Transport)
	transport := baseTransport.Clone()
	originDial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			// Pairing changes while the first dial is in flight, before any
			// connection (or request body) reaches the hub.
			if err := os.WriteFile(filepath.Join(collieDir(), "token"), []byte("other-token"), 0o600); err != nil {
				t.Error(err)
			}
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("connect: connection refused")}
		}
		return originDial(ctx, network, addr)
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = baseTransport })

	sender, err := newReportOutboxSender(store, hub.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 0 {
		t.Fatalf("stale-pairing redial posted the payload: posts=%d", posts.Load())
	}
	if dials.Load() != 1 {
		t.Fatalf("guard allowed a second underlying dial after the switch: dials=%d", dials.Load())
	}
	row, err := store.get(instance, report)
	if err != nil || row.State != reportOutboxPending || row.Attempts != 0 {
		t.Fatalf("row must stay pending without burning an attempt: %+v, %v", row, err)
	}
}
