package collie

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

const testOutboxHub = "http://hub.test"

func openTestOutbox(t *testing.T, dir string) *reportOutboxStore {
	t.Helper()
	store, err := openReportOutboxStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func enqueueTestReport(t *testing.T, store *reportOutboxStore, instance, report, text string, at time.Time) reportOutboxItem {
	t.Helper()
	payload, err := encodeReportPayload(reportRequest{InstanceID: instance, RequestID: report, Worker: "worker-1", Text: text})
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := store.enqueue(reportOutboxItem{ReportID: report, InstanceID: instance, Hub: testOutboxHub,
		Scope: "scope", Payload: payload, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func testReportAck(t *testing.T, item reportOutboxItem, replayed bool) []byte {
	t.Helper()
	data, err := json.Marshal(reportAck{"ok": true, "instance_id": item.InstanceID, "report_id": item.ReportID,
		"request_id": item.ReportID, "trigger_id": "t-" + item.ReportID, "entry_id": "e-" + item.ReportID, "replayed": replayed})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func testOutboxSender(store *reportOutboxStore, owner string, now *time.Time) *reportOutboxSender {
	return &reportOutboxSender{store: store, base: testOutboxHub, scope: "scope", owner: owner,
		now: func() time.Time { return *now }, jitter: func() float64 { return 0 },
		targetCurrent: func() (string, string, error) { return testOutboxHub, "", nil },
		send:          func([]byte) ([]byte, error) { return nil, errors.New("unexpected send") }}
}

func TestReportOutboxLostReplyReplaysCommittedReceipt(t *testing.T) {
	store := openTestOutbox(t, t.TempDir())
	now := time.Now()
	item := enqueueTestReport(t, store, "instance-a", "report-a", "progress", now)
	sender := testOutboxSender(store, "owner-a", &now)
	var payloads [][]byte
	sender.send = func(payload []byte) ([]byte, error) {
		payloads = append(payloads, append([]byte(nil), payload...))
		if len(payloads) == 1 {
			return nil, &cliTransportError{io.ErrUnexpectedEOF}
		}
		return testReportAck(t, item, true), nil
	}
	accepted, err := sender.drain(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if accepted[item.key()]["replayed"] != true || len(payloads) != 2 || string(payloads[0]) != string(payloads[1]) {
		t.Fatalf("accepted=%v attempts=%d payloads=%q", accepted, len(payloads), payloads)
	}
	if _, err := store.get(item.InstanceID, item.ReportID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("acknowledged outbox row remains: %v", err)
	}
}

func TestReportOutboxOfflineRestartResendsOriginalPayload(t *testing.T) {
	dir := t.TempDir()
	store := openTestOutbox(t, dir)
	now := time.Now()
	item := enqueueTestReport(t, store, "instance-a", "report-a", "offline progress", now)
	sender := testOutboxSender(store, "owner-a", &now)
	var firstPayload []byte
	sender.send = func(payload []byte) ([]byte, error) {
		firstPayload = append([]byte(nil), payload...)
		return nil, &cliTransportError{io.ErrUnexpectedEOF}
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	pending, err := store.get(item.InstanceID, item.ReportID)
	if err != nil || pending.State != reportOutboxPending || pending.Attempts != 1 || !pending.NextAttemptAt.After(now) {
		t.Fatalf("pending report: %+v, %v", pending, err)
	}

	restarted := openTestOutbox(t, dir)
	now = pending.NextAttemptAt
	resender := testOutboxSender(restarted, "owner-b", &now)
	resender.send = func(payload []byte) ([]byte, error) {
		if string(payload) != string(firstPayload) {
			t.Errorf("payload changed across restart: %q != %q", payload, firstPayload)
		}
		return testReportAck(t, item, false), nil
	}
	accepted, err := resender.drain(context.Background(), false)
	if err != nil || accepted[item.key()]["ok"] != true {
		t.Fatalf("restart drain: %v, %v", accepted, err)
	}
	if _, err := restarted.get(item.InstanceID, item.ReportID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("resend did not clean local row: %v", err)
	}
}

func TestReportOutboxCrashLeaseRecovery(t *testing.T) {
	dir := t.TempDir()
	store := openTestOutbox(t, dir)
	now := time.Now()
	item := enqueueTestReport(t, store, "instance-a", "report-a", "before crash", now)
	if claimed, err := store.claim("scope", testOutboxHub, item.InstanceID, "crashed-owner", now, true); err != nil || claimed.Seq != item.Seq {
		t.Fatalf("claim before crash: %+v, %v", claimed, err)
	}

	restarted := openTestOutbox(t, dir)
	sender := testOutboxSender(restarted, "new-owner", &now)
	sends := 0
	sender.send = func([]byte) ([]byte, error) {
		sends++
		return testReportAck(t, item, true), nil
	}
	if accepted, err := sender.drain(t.Context(), true); err != nil || len(accepted) != 0 {
		t.Fatalf("live lease was stolen: %v, %v", accepted, err)
	}
	now = now.Add(reportOutboxLease + time.Second)
	if accepted, err := sender.drain(t.Context(), false); err != nil || accepted[item.key()]["ok"] != true || sends != 1 {
		t.Fatalf("expired lease recovery: %v, %v, sends=%d", accepted, err, sends)
	}
}

func TestReportOutboxFIFOAndPermanentHeadRelease(t *testing.T) {
	store := openTestOutbox(t, t.TempDir())
	now := time.Now()
	one := enqueueTestReport(t, store, "instance-a", "report-1", "one", now)
	two := enqueueTestReport(t, store, "instance-a", "report-2", "two", now)
	three := enqueueTestReport(t, store, "instance-b", "report-3", "three", now)
	sender := testOutboxSender(store, "owner", &now)
	var order []string
	var orderMu sync.Mutex
	permanent := false
	sender.send = func(payload []byte) ([]byte, error) {
		var body map[string]string
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Error(err)
			return nil, err
		}
		orderMu.Lock()
		order = append(order, body["text"])
		orderMu.Unlock()
		switch body["text"] {
		case "one":
			if permanent {
				return nil, &cliHTTPError{Status: http.StatusConflict, Code: "stale_instance", Message: "stale instance"}
			}
			return nil, &cliHTTPError{Status: http.StatusServiceUnavailable, Message: "offline"}
		case "two":
			return testReportAck(t, two, false), nil
		case "three":
			return testReportAck(t, three, false), nil
		default:
			return nil, errors.New("unexpected report")
		}
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || !((order[0] == "one" && order[1] == "three") || (order[0] == "three" && order[1] == "one")) {
		t.Fatalf("FIFO blocked or wrong independent-instance sends: %v", order)
	}
	if pending, err := store.get(one.InstanceID, one.ReportID); err != nil || pending.State != reportOutboxPending {
		t.Fatalf("first report: %+v, %v", pending, err)
	}
	if _, err := store.get(two.InstanceID, two.ReportID); err != nil {
		t.Fatalf("second report should remain queued: %v", err)
	}

	permanent = true
	now = now.Add(2 * time.Second)
	if _, err := sender.drain(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if len(order) != 4 || order[2] != "one" || order[3] != "two" {
		t.Fatalf("permanent head did not release queue: %v", order)
	}
	if failed, err := store.get(one.InstanceID, one.ReportID); err != nil || failed.State != reportOutboxFailed {
		t.Fatalf("permanent report: %+v, %v", failed, err)
	}
	if _, err := store.get(two.InstanceID, two.ReportID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("newer report not acknowledged: %v", err)
	}
}

func TestReportOutboxConcurrentClaimHasOneOwner(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	first := openTestOutbox(t, dir)
	item := enqueueTestReport(t, first, "instance-a", "report-a", "concurrent", now)
	second := openTestOutbox(t, dir)
	start := make(chan struct{})
	results := make(chan reportOutboxItem, 2)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, claim := range []func() (reportOutboxItem, error){
		func() (reportOutboxItem, error) {
			return first.claim("scope", testOutboxHub, item.InstanceID, "owner-a", now, true)
		},
		func() (reportOutboxItem, error) {
			return second.claim("scope", testOutboxHub, item.InstanceID, "owner-b", now, true)
		},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			claimed, err := claim()
			results <- claimed
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	owners := 0
	for claimed := range results {
		if claimed.Seq != 0 {
			owners++
		}
	}
	if owners != 1 {
		t.Fatalf("claimed by %d owners", owners)
	}
}

func TestReportOutboxDifferentInstancesSendInParallel(t *testing.T) {
	store := openTestOutbox(t, t.TempDir())
	now := time.Now()
	one := enqueueTestReport(t, store, "instance-a", "report-a", "one", now)
	two := enqueueTestReport(t, store, "instance-b", "report-b", "two", now)
	items := map[string]reportOutboxItem{one.ReportID: one, two.ReportID: two}
	sender := testOutboxSender(store, "owner", &now)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	sender.send = func(payload []byte) ([]byte, error) {
		var body map[string]string
		if err := json.Unmarshal(payload, &body); err != nil {
			return nil, err
		}
		started <- struct{}{}
		<-release
		return testReportAck(t, items[body["report_id"]], false), nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := sender.drain(t.Context(), true)
		done <- err
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			if err := <-done; err != nil {
				t.Error(err)
			}
			t.Fatal("one instance blocked the other instance's send")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReportOutboxSameReportIDAcrossInstances(t *testing.T) {
	store := openTestOutbox(t, t.TempDir())
	now := time.Now()
	one := enqueueTestReport(t, store, "instance-a", "shared-report", "one", now)
	two := enqueueTestReport(t, store, "instance-b", "shared-report", "two", now)
	items := map[string]reportOutboxItem{one.InstanceID: one, two.InstanceID: two}
	sender := testOutboxSender(store, "owner", &now)
	sender.send = func(payload []byte) ([]byte, error) {
		var body map[string]string
		if err := json.Unmarshal(payload, &body); err != nil {
			return nil, err
		}
		return testReportAck(t, items[body["instance_id"]], false), nil
	}
	accepted, err := sender.drain(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ack := range accepted {
		instance, _ := ack["instance_id"].(string)
		seen[instance] = true
	}
	if len(accepted) != 2 || !seen[one.InstanceID] || !seen[two.InstanceID] {
		t.Fatalf("same-ID acknowledgements were conflated: %+v", accepted)
	}
}

func TestReportOutboxRejectsMismatchedAckAndExpires(t *testing.T) {
	store := openTestOutbox(t, t.TempDir())
	now := time.Now()
	item := enqueueTestReport(t, store, "instance-a", "report-a", "progress", now)
	sender := testOutboxSender(store, "owner", &now)
	sender.send = func([]byte) ([]byte, error) {
		wrong := item
		wrong.ReportID = "another-report"
		return testReportAck(t, wrong, false), nil
	}
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	pending, err := store.get(item.InstanceID, item.ReportID)
	if err != nil || pending.State != reportOutboxPending {
		t.Fatalf("mismatched ack removed report: %+v, %v", pending, err)
	}

	old := enqueueTestReport(t, store, "instance-old", "report-old", "expired", now.Add(-reportRetryWindow-time.Hour))
	sender.send = func([]byte) ([]byte, error) { return testReportAck(t, old, false), nil }
	now = now.Add(2 * time.Second)
	if _, err := sender.drain(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if expired, err := store.get(old.InstanceID, old.ReportID); err != nil || expired.State != reportOutboxFailed {
		t.Fatalf("expired report: %+v, %v", expired, err)
	}
}

func TestReportRetryClassification(t *testing.T) {
	for _, test := range []struct {
		err  error
		want bool
	}{
		{&cliTransportError{io.ErrUnexpectedEOF}, true},
		{&cliHTTPError{Status: http.StatusNotFound}, true},
		{&cliHTTPError{Status: http.StatusNotFound, Code: "unknown_instance"}, false},
		{&cliHTTPError{Status: http.StatusUnauthorized}, false},
		{&cliHTTPError{Status: http.StatusConflict, Code: "stale_instance"}, false},
		{&cliHTTPError{Status: http.StatusTooManyRequests}, true},
		{&cliHTTPError{Status: http.StatusBadGateway}, true},
	} {
		if got := reportRetryable(test.err); got != test.want {
			t.Errorf("reportRetryable(%v)=%v, want %v", test.err, got, test.want)
		}
	}
}
