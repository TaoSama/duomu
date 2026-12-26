package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newOutboxAckServer(t *testing.T, accept *atomic.Bool, received *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !accept.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var req struct {
			InstanceID string `json:"instance_id"`
			ReportID   string `json:"report_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received.Add(1)
		writeJSON(w, http.StatusOK, reportAck{
			"ok":          true,
			"instance_id": req.InstanceID,
			"report_id":   req.ReportID,
			"entry_id":    "e1",
			"trigger_id":  "t1",
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func enqueueBoundIsolatedReport(t *testing.T, workerDir, hubURL, instanceID, text string, at time.Time) string {
	t.Helper()
	store, err := openReportOutboxStore(workerDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.close(); err != nil {
			t.Error(err)
		}
	}()
	reportID := newReportID(t)
	payload, err := encodeReportPayload(reportRequest{InstanceID: instanceID, RequestID: reportID, Text: text})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.enqueue(reportOutboxItem{
		ReportID:   reportID,
		InstanceID: instanceID,
		Hub:        hubURL,
		Scope:      reportOutboxBoundScope,
		Payload:    payload,
		CreatedAt:  at,
	}); err != nil {
		t.Fatal(err)
	}
	return reportID
}

func TestIsolatedOutboxEmptySkipsReopenAndPreservesActiveWorker(t *testing.T) {
	dir := t.TempDir()
	var accept atomic.Bool
	accept.Store(true)
	var received atomic.Int64
	srv := newOutboxAckServer(t, &accept, &received)

	instance := uuid.NewString()
	workerDir := filepath.Join(dir, "worker-homes", instance)
	dbPath := filepath.Join(workerDir, "report-outbox.db")
	enqueueBoundIsolatedReport(t, workerDir, srv.URL, instance, "first report", time.Now())

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := time.Now()
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		if id == instance {
			return isolatedWorkerActive, time.Time{}
		}
		return isolatedWorkerUnknown, time.Time{}
	}
	var opens atomic.Int64
	service.onIsolatedOpen = func(id string) {
		if id == instance {
			opens.Add(1)
		}
	}

	// First scan drains the queued report.
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if received.Load() != 1 || opens.Load() != 1 {
		t.Fatalf("after drain: received=%d opens=%d, want 1/1", received.Load(), opens.Load())
	}

	// Advance past settle window; one read-only scan caches the empty signature,
	// then subsequent periodic scans must NOT reopen SQLite at all.
	now = time.Now().Add(reportOutboxEmptyCacheSettle + time.Second)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	cachedOpens := opens.Load()
	for range 5 {
		now = now.Add(reportOutboxScanInterval)
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	}
	if opens.Load() != cachedOpens {
		t.Fatalf("empty active outbox was reopened %d extra times during periodic scans", opens.Load()-cachedOpens)
	}

	// Even far in the future, an active worker's outbox is never deleted.
	now = now.Add(48 * time.Hour)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("active worker outbox was removed: %v", err)
	}

	// When the active worker later enqueues a new report, the stat change invalidates the cache and drains it.
	enqueueBoundIsolatedReport(t, workerDir, srv.URL, instance, "second report", time.Now())
	futureMod := time.Now().Add(time.Minute)
	if err := os.Chtimes(dbPath, futureMod, futureMod); err != nil {
		t.Fatal(err)
	}
	now = futureMod.Add(5 * time.Second)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if received.Load() != 2 {
		t.Fatalf("second report was not drained after cache invalidation: received=%d", received.Load())
	}
}

func TestIsolatedOutboxReclaimsEndedEmptyWorkerAfterGrace(t *testing.T) {
	dir := t.TempDir()
	var accept atomic.Bool
	accept.Store(true)
	var received atomic.Int64
	srv := newOutboxAckServer(t, &accept, &received)

	endedID := uuid.NewString()
	endedDir := filepath.Join(dir, "worker-homes", endedID)
	endedDB := filepath.Join(endedDir, "report-outbox.db")
	// Create an empty initialized outbox whose file mtime is already old.
	st, err := openReportOutboxStore(endedDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.close(); err != nil {
		t.Fatal(err)
	}
	baseNow := time.Now().Truncate(time.Second)
	oldTime := baseNow.Add(-2 * time.Hour)
	if err := os.Chtimes(endedDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Also create an empty worker-homes dir with no DB, and a dir with an extra non-outbox file.
	noDBID := uuid.NewString()
	noDBDir := filepath.Join(dir, "worker-homes", noDBID)
	if err := os.MkdirAll(noDBDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(noDBDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	extraFileID := uuid.NewString()
	extraFileDir := filepath.Join(dir, "worker-homes", extraFileID)
	extraStore, err := openReportOutboxStore(extraFileDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := extraStore.close(); err != nil {
		t.Fatal(err)
	}
	extraPath := filepath.Join(extraFileDir, "keep.txt")
	if err := os.WriteFile(extraPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(extraFileDir, "report-outbox.db"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := baseNow.Add(5 * time.Minute)
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		switch id {
		case endedID, noDBID, extraFileID:
			return isolatedWorkerEnded, baseNow
		default:
			return isolatedWorkerUnknown, time.Time{}
		}
	}

	// Before EndedAt + reportOutboxEndedCleanupGrace (even though db mtime is 2h old), nothing is deleted.
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(endedDB); err != nil {
		t.Fatalf("ended worker outbox deleted before EndedAt grace elapsed: %v", err)
	}
	if _, err := os.Stat(noDBDir); err != nil {
		t.Fatalf("empty ended worker dir deleted before EndedAt grace elapsed: %v", err)
	}

	// Once EndedAt + reportOutboxEndedCleanupGrace has elapsed, empty outbox DBs and empty dirs are reclaimed.
	now = baseNow.Add(reportOutboxEndedCleanupGrace + time.Second)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(endedDir); !os.IsNotExist(err) {
		t.Fatalf("ended empty worker home should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(noDBDir); !os.IsNotExist(err) {
		t.Fatalf("empty ended worker home without DB should be removed, stat err=%v", err)
	}
	// Extra non-outbox file must be preserved even though the empty outbox DB was removed.
	if _, err := os.Stat(filepath.Join(extraFileDir, "report-outbox.db")); !os.IsNotExist(err) {
		t.Fatalf("empty outbox DB in extraFileDir should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(extraPath); err != nil {
		t.Fatalf("unrelated file in worker home was mistakenly deleted: %v", err)
	}
}

func TestIsolatedOutboxNeverDeletesPendingOrFailedOrOrphanBeforeGrace(t *testing.T) {
	dir := t.TempDir()
	var accept atomic.Bool
	accept.Store(false) // Hub offline
	var received atomic.Int64
	srv := newOutboxAckServer(t, &accept, &received)

	pendingID := uuid.NewString()
	pendingDir := filepath.Join(dir, "worker-homes", pendingID)
	pendingDB := filepath.Join(pendingDir, "report-outbox.db")
	baseNow := time.Now().Truncate(time.Second)
	enqueueBoundIsolatedReport(t, pendingDir, srv.URL, pendingID, "still pending", baseNow)

	// Orphan (unknown to hub / Node-side) empty DB.
	orphanID := uuid.NewString()
	orphanDir := filepath.Join(dir, "worker-homes", orphanID)
	orphanDB := filepath.Join(orphanDir, "report-outbox.db")
	orphanStore, err := openReportOutboxStore(orphanDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := orphanStore.close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(orphanDB, baseNow, baseNow); err != nil {
		t.Fatal(err)
	}

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := baseNow.Add(2 * time.Hour)
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		if id == pendingID {
			return isolatedWorkerEnded, baseNow
		}
		return isolatedWorkerUnknown, time.Time{}
	}

	// Ended worker with undelivered pending report must never be deleted.
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(pendingDB); err != nil {
		t.Fatalf("ended worker outbox with pending report was deleted: %v", err)
	}
	// Orphan (unknown) empty outbox must stay intact before 24h grace.
	if _, err := os.Stat(orphanDB); err != nil {
		t.Fatalf("orphan outbox was deleted before 24h grace: %v", err)
	}

	// Once hub comes back online and drains the pending report, the file stays during grace,
	// and is only reclaimed after grace elapses.
	accept.Store(true)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
	if received.Load() != 1 {
		t.Fatalf("pending report from ended worker was not delivered: received=%d", received.Load())
	}
	if _, err := os.Stat(pendingDB); err != nil {
		t.Fatalf("drained outbox deleted immediately without grace: %v", err)
	}

	// Advance past 24h grace (well past both ended and orphan graces).
	now = time.Now().Add(reportOutboxOrphanCleanupGrace + time.Minute)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(pendingDir); !os.IsNotExist(err) {
		t.Fatalf("drained ended worker home should be reclaimed after grace, stat err=%v", err)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("stale empty orphan worker home should be reclaimed after 24h grace, stat err=%v", err)
	}
}

func TestIsolatedOutboxConcurrentScanAndWriteRace(t *testing.T) {
	dir := t.TempDir()
	var accept atomic.Bool
	accept.Store(true)
	var received atomic.Int64
	srv := newOutboxAckServer(t, &accept, &received)

	activeID := uuid.NewString()
	activeDir := filepath.Join(dir, "worker-homes", activeID)
	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		if id == activeID {
			return isolatedWorkerActive, time.Time{}
		}
		return isolatedWorkerEnded, time.Now().Add(-time.Hour)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 8 {
			enqueueBoundIsolatedReport(t, activeDir, srv.URL, activeID, "concurrent report", time.Now())
		}
	}()
	go func() {
		defer wg.Done()
		for range 8 {
			service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
		}
	}()
	wg.Wait()
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
	if received.Load() != 8 {
		t.Fatalf("concurrent scan + write lost reports: received=%d, want 8", received.Load())
	}
}
