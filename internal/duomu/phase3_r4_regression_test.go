package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/google/uuid"
)

func assertR4OutboxDrained(t *testing.T, dir, instance, report string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "report-outbox.db")); err != nil {
		t.Fatalf("persistent outbox: %v", err)
	}
	if _, err := openTestOutbox(t, dir).get(instance, report); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("acknowledged row still stored: %v", err)
	}
}

func TestR4OutboxScanKeepsConcurrentWriter(t *testing.T) {
	dir := t.TempDir()
	instance := uuid.NewString()
	writerDir := filepath.Join(dir, "worker-homes", instance)
	writer := openTestOutbox(t, writerDir)
	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.store.close(); err != nil {
			t.Error(err)
		}
	})
	service.target = func() (string, string, error) { return testOutboxHub, "", nil }

	// Keep the CLI connection open during the empty scan, then commit through
	// it. Reopening by path must find the exact same report.
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		service.scanIsolatedWorkerOutboxes(t.Context(), testOutboxHub, "", true)
	}()
	<-scanned
	item := enqueueTestReport(t, writer, instance, newReportID(t), "queued after scan", time.Now())
	got, err := openTestOutbox(t, writerDir).get(item.InstanceID, item.ReportID)
	if err != nil || got.ReportID != item.ReportID {
		t.Fatalf("report committed by open writer is missing: %#v, %v", got, err)
	}
}

func TestR4OutboxCLISharedQueueOnlyClaimsOwnInstance(t *testing.T) {
	ids := []string{uuid.NewString(), uuid.NewString()}
	tokens := []string{workerCallerTokenPrefix + ids[0] + ".fixture-a", workerCallerTokenPrefix + ids[1] + ".fixture-b"}
	t.Setenv("DUOMU_HOME", t.TempDir())
	t.Setenv(callerTokenEnv, tokens[0])
	requests := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			InstanceID string `json:"instance_id"`
			ReportID   string `json:"report_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- req.InstanceID
		if req.InstanceID != ids[0] || r.Header.Get("Authorization") != "Bearer "+tokens[0] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, reportAck{"ok": true, "instance_id": req.InstanceID, "report_id": req.ReportID,
			"entry_id": "entry", "trigger_id": "trigger"})
	}))
	t.Cleanup(server.Close)
	t.Setenv(hubURLEnv, server.URL)

	stores := []*reportOutboxStore{openTestOutbox(t, collieDir()), openTestOutbox(t, collieDir())}
	reports := []string{newReportID(t), newReportID(t)}
	var writers sync.WaitGroup
	for i, store := range stores {
		writers.Go(func() {
			payload, err := encodeReportPayload(reportRequest{InstanceID: ids[i], RequestID: reports[i], Text: "queued"})
			if err != nil {
				t.Error(err)
				return
			}
			_, _, err = store.enqueue(reportOutboxItem{InstanceID: ids[i], ReportID: reports[i], Hub: server.URL,
				Scope: reportOutboxBoundScope, Payload: payload, CreatedAt: time.Now()})
			if err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	if err := cliReportV2(reportRequest{InstanceID: ids[0], RequestID: newReportID(t), Text: "current"}); err != nil {
		t.Fatal(err)
	}
	if item, err := stores[1].get(ids[1], reports[1]); err != nil || item.State != reportOutboxPending || item.Attempts != 0 {
		t.Fatalf("other worker's report was touched: %#v, %v", item, err)
	}
	if _, err := stores[0].get(ids[0], reports[0]); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("own queued report was not acknowledged: %v", err)
	}
	close(requests)
	for instance := range requests {
		if instance != ids[0] {
			t.Errorf("sender used the wrong instance: %s", instance)
		}
	}
}

func TestR4ReadMessageRequiresRequestGenerationForFallbackAndRecall(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	const cid, msgID = "larkx:chat_example", "cached-message"
	putTestConv(host.store, InboxConv{ID: cid, Ext: larkxID, Chat: "chat_example", On: true})
	host.store.addMsg(InboxMsg{ID: msgID, Conv: cid, Text: "cached text", At: now.Add(-time.Minute)})
	q := ContextQuery{ConvID: cid, MessageID: msgID, AllowLive: true, Now: now}
	resolve := func() (ContextWindow, error) { return host.contextResolver().ResolveMessage(t.Context(), q) }
	assertUnavailable := func(win ContextWindow, err error) {
		t.Helper()
		if err != nil || win.Source != contextSourceUnavailable || len(win.Items) != 0 {
			t.Fatalf("expected unavailable without local text: %#v, %v", win, err)
		}
	}
	assertUnavailable(resolve())

	started, release := make(chan struct{}), make(chan struct{})
	attachFakeLarkInboxRun(t, host, func(extproto.InboxLarkActionRequest) (extproto.InboxLarkActionResult, error) {
		close(started)
		<-release
		return extproto.InboxLarkActionResult{}, extproto.Errorf(extproto.ErrMessageNotFound, "legacy response")
	})
	run := host.run(larkxID)
	run.mu.Lock()
	run.proc = extProcState{State: extStarting, PID: 1234}
	run.mu.Unlock()
	assertUnavailable(resolve())
	run.mu.Lock()
	run.proc.State = extRunning
	run.mu.Unlock()
	type result struct {
		window ContextWindow
		err    error
	}
	resolved := make(chan result, 1)
	go func() {
		window, err := resolve()
		resolved <- result{window, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("legacy runtime never received request")
	}
	run.mu.Lock()
	run.proc = extProcState{State: extRunning, PID: 1235, Generation: "current", Capabilities: []string{capLarkReadMessageStatus}}
	run.mu.Unlock()
	close(release)
	got := <-resolved
	assertUnavailable(got.window, got.err)
	recalled, err := host.store.recalledMsgIDsContext(t.Context(), cid, now)
	if err != nil || recalled[msgID] {
		t.Fatalf("legacy response persisted a recall: %#v, %v", recalled, err)
	}
}
