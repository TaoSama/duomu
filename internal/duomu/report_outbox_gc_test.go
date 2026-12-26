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

func newOutboxStatusServer(t *testing.T, statusCode *atomic.Int32, received *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := int(statusCode.Load())
		if code != http.StatusOK {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":"rejected"}`))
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
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var received atomic.Int64
	srv := newOutboxStatusServer(t, &statusCode, &received)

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

	// Advance past settle window; one read-only probe caches the empty signature,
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

func TestIsolatedOutboxNodeWithoutLivenessNeverReclaimsUnknownInstance(t *testing.T) {
	dir := t.TempDir()
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var received atomic.Int64
	srv := newOutboxStatusServer(t, &statusCode, &received)

	instance := uuid.NewString()
	workerDir := filepath.Join(dir, "worker-homes", instance)
	dbPath := filepath.Join(workerDir, "report-outbox.db")
	st, err := openReportOutboxStore(workerDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.close(); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Truncate(time.Second).Add(-72 * time.Hour)
	if err := os.Chtimes(dbPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	emptyNoDBID := uuid.NewString()
	emptyNoDBDir := filepath.Join(dir, "worker-homes", emptyNoDBID)
	if err := os.MkdirAll(emptyNoDBDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(emptyNoDBDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Simulate node.go:138: workerStatus is nil (unknown liveness).
	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := time.Now()
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "node-token", nil }
	var opens atomic.Int64
	service.onIsolatedOpen = func(id string) {
		if id == instance {
			opens.Add(1)
		}
	}

	// First scan probes once and caches empty signature; subsequent scans must not reopen or delete.
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "node-token", false)
	if opens.Load() != 1 {
		t.Fatalf("initial probe opens=%d, want 1", opens.Load())
	}
	for range 5 {
		now = now.Add(24 * time.Hour)
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "node-token", false)
	}
	if opens.Load() != 1 {
		t.Fatalf("node periodic scans reopened empty unknown DB %d extra times", opens.Load()-1)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("node deleted isolated worker DB without liveness proof: %v", err)
	}
	if _, err := os.Stat(emptyNoDBDir); err != nil {
		t.Fatalf("node deleted isolated worker dir without liveness proof: %v", err)
	}
}

func TestIsolatedOutboxReadOnlyProbeAndTablelessDBRetirement(t *testing.T) {
	dir := t.TempDir()
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var received atomic.Int64
	srv := newOutboxStatusServer(t, &statusCode, &received)

	// 1. Probing a missing DB path with mode=ro MUST NOT create the file.
	missingPath := filepath.Join(dir, "worker-homes", uuid.NewString(), "report-outbox.db")
	if err := os.MkdirAll(filepath.Dir(missingPath), 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := probeReportOutboxDB(missingPath, true)
	if err != nil || state != reportOutboxProbeMissing {
		t.Fatalf("probeReportOutboxDB(missing, immutable=true) = (%v, %v), want (Missing, nil)", state, err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("read-only immutable probe created missing DB file! stat err=%v", statErr)
	}
	state, err = probeReportOutboxDB(missingPath, false)
	if err != nil || state != reportOutboxProbeMissing {
		t.Fatalf("probeReportOutboxDB(missing, immutable=false) = (%v, %v), want (Missing, nil)", state, err)
	}
	if _, statErr := os.Stat(missingPath); !os.IsNotExist(statErr) {
		t.Fatalf("read-only probe created missing DB file! stat err=%v", statErr)
	}

	// 2. Tableless 0-byte DB (interrupted CLI init):
	//    - active/unknown instance caches it after settle and stops rescanning;
	//    - ended instance past grace retires it under the GC lock.
	activeID := uuid.NewString()
	activeDir := filepath.Join(dir, "worker-homes", activeID)
	activeDB := filepath.Join(activeDir, "report-outbox.db")
	if err := os.MkdirAll(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	baseNow := time.Now().Truncate(time.Second)
	oldTime := baseNow.Add(-time.Hour)
	if err := os.Chtimes(activeDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	endedID := uuid.NewString()
	endedDir := filepath.Join(dir, "worker-homes", endedID)
	endedDB := filepath.Join(endedDir, "report-outbox.db")
	if err := os.MkdirAll(endedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(endedDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(endedDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := baseNow.Add(reportOutboxEndedCleanupGrace + time.Minute)
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		switch id {
		case activeID:
			return isolatedWorkerActive, time.Time{}
		case endedID:
			return isolatedWorkerEnded, baseNow
		default:
			return isolatedWorkerUnknown, time.Time{}
		}
	}
	var activeOpens atomic.Int64
	service.onIsolatedOpen = func(id string) {
		if id == activeID {
			activeOpens.Add(1)
		}
	}

	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if activeOpens.Load() != 1 {
		t.Fatalf("tableless active DB initial opens=%d, want 1", activeOpens.Load())
	}
	if _, err := os.Stat(endedDir); !os.IsNotExist(err) {
		t.Fatalf("ended tableless DB dir should have been retired, stat err=%v", err)
	}
	for range 5 {
		now = now.Add(reportOutboxScanInterval)
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	}
	if activeOpens.Load() != 1 {
		t.Fatalf("tableless active DB was rescanned %d extra times", activeOpens.Load()-1)
	}
	if _, err := os.Stat(activeDB); err != nil {
		t.Fatalf("active tableless DB was mistakenly deleted: %v", err)
	}
}

func TestIsolatedOutboxReclaimsEndedEmptyWorkerAfterGrace(t *testing.T) {
	dir := t.TempDir()
	var statusCode atomic.Int32
	statusCode.Store(http.StatusOK)
	var received atomic.Int64
	srv := newOutboxStatusServer(t, &statusCode, &received)

	endedID := uuid.NewString()
	endedDir := filepath.Join(dir, "worker-homes", endedID)
	endedDB := filepath.Join(endedDir, "report-outbox.db")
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
	if _, err := os.Stat(filepath.Join(extraFileDir, "report-outbox.db")); !os.IsNotExist(err) {
		t.Fatalf("empty outbox DB in extraFileDir should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(extraPath); err != nil {
		t.Fatalf("unrelated file in worker home was mistakenly deleted: %v", err)
	}
}

func TestIsolatedOutboxNeverDeletesPendingOrFailedRows(t *testing.T) {
	dir := t.TempDir()
	var statusCode atomic.Int32
	statusCode.Store(http.StatusServiceUnavailable)
	var received atomic.Int64
	srv := newOutboxStatusServer(t, &statusCode, &received)

	baseNow := time.Now().Truncate(time.Second)

	pendingID := uuid.NewString()
	pendingDir := filepath.Join(dir, "worker-homes", pendingID)
	pendingDB := filepath.Join(pendingDir, "report-outbox.db")
	pendingReportID := enqueueBoundIsolatedReport(t, pendingDir, srv.URL, pendingID, "still pending", baseNow)

	failedID := uuid.NewString()
	failedDir := filepath.Join(dir, "worker-homes", failedID)
	failedDB := filepath.Join(failedDir, "report-outbox.db")
	failedReportID := enqueueBoundIsolatedReport(t, failedDir, srv.URL, failedID, "permanent failure", baseNow)

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	now := baseNow.Add(2 * time.Hour)
	service.now = func() time.Time { return now }
	service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		if id == pendingID || id == failedID {
			return isolatedWorkerEnded, baseNow
		}
		return isolatedWorkerUnknown, time.Time{}
	}

	// 1. Scan while hub returns 503 -> pendingID stays Pending.
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if st, err := openReportOutboxStore(pendingDir); err != nil {
		t.Fatal(err)
	} else {
		item, getErr := st.get(pendingID, pendingReportID)
		_ = st.close()
		if getErr != nil || item.State != reportOutboxPending {
			t.Fatalf("pending report state=%q err=%v, want pending", item.State, getErr)
		}
	}

	// 2. Switch hub to non-retryable 400 and scan failedID -> transitions to reportOutboxFailed!
	statusCode.Store(http.StatusBadRequest)
	// Force-scan failedID via a dedicated drain so pendingID stays pending if we want, or check failedID directly.
	wStore, ready, err := openExistingReportOutboxStoreRW(failedDB)
	if err != nil || !ready {
		t.Fatalf("open failedDB: ready=%v err=%v", ready, err)
	}
	wSender, err := newReportOutboxSender(wStore, srv.URL, "hub-token")
	if err != nil {
		t.Fatal(err)
	}
	wSender.scope = reportOutboxBoundScope
	wSender.targetCurrent = service.target
	_, _ = wSender.drainSingleInstance(t.Context(), failedID, true)
	failedItem, getErr := wStore.get(failedID, failedReportID)
	_ = wStore.close()
	if getErr != nil || failedItem.State != reportOutboxFailed {
		t.Fatalf("failed report state=%q err=%v, want %q", failedItem.State, getErr, reportOutboxFailed)
	}

	// Make both DB mtimes very old and scan repeatedly with hub online:
	// - failedID has a permanent Failed row -> MUST NEVER be deleted!
	// - pendingID drains once hub returns 200 -> stays during grace, then reclaimed after grace.
	oldTime := baseNow.Add(-2 * time.Hour)
	if err := os.Chtimes(failedDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	statusCode.Store(http.StatusServiceUnavailable)
	if err := os.Chtimes(pendingDB, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(pendingDB); err != nil {
		t.Fatalf("ended worker outbox with pending row was deleted: %v", err)
	}
	if _, err := os.Stat(failedDB); err != nil {
		t.Fatalf("ended worker outbox with Failed row was deleted: %v", err)
	}

	// Hub comes back online: pendingID drains; failedID still stays intact forever!
	statusCode.Store(http.StatusOK)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
	if received.Load() != 1 {
		t.Fatalf("pending report from ended worker was not delivered: received=%d", received.Load())
	}
	if _, err := os.Stat(pendingDB); err != nil {
		t.Fatalf("drained outbox deleted immediately without grace: %v", err)
	}
	if _, err := os.Stat(failedDB); err != nil {
		t.Fatalf("failed outbox was deleted when hub returned 200: %v", err)
	}

	// Advance far past ended grace: pendingID is reclaimed, failedID is STILL preserved.
	now = time.Now().Add(24 * time.Hour)
	service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
	if _, err := os.Stat(pendingDir); !os.IsNotExist(err) {
		t.Fatalf("drained ended worker home should be reclaimed after grace, stat err=%v", err)
	}
	if _, err := os.Stat(failedDB); err != nil {
		t.Fatalf("ended worker outbox with Failed row was deleted after grace: %v", err)
	}
}

func TestIsolatedOutboxConcurrentGCAndCLIWritePreservesReports(t *testing.T) {
	t.Run("write-between-probe-and-reclaim-aborts-gc", func(t *testing.T) {
		dir := t.TempDir()
		var statusCode atomic.Int32
		statusCode.Store(http.StatusOK)
		var received atomic.Int64
		srv := newOutboxStatusServer(t, &statusCode, &received)

		endedID := uuid.NewString()
		endedDir := filepath.Join(dir, "worker-homes", endedID)
		endedDB := filepath.Join(endedDir, "report-outbox.db")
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

		service, err := newReportOutboxServiceIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.store.close() })
		service.now = func() time.Time { return baseNow.Add(time.Hour) }
		service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
		service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
			if id == endedID {
				return isolatedWorkerEnded, baseNow
			}
			return isolatedWorkerUnknown, time.Time{}
		}

		// Simulate CLI committing a new report AFTER GC's unlocked empty probe
		// and right BEFORE reclaimIsolatedWorkerOutbox acquires LOCK_EX.
		var injected atomic.Bool
		service.beforeIsolatedReclaim = func(id string) {
			if id == endedID && injected.CompareAndSwap(false, true) {
				enqueueBoundIsolatedReport(t, endedDir, srv.URL, endedID, "saved right before GC lock", baseNow)
				// Even backdate mtime to prove GC relies on in-lock re-probe, not just mtime!
				_ = os.Chtimes(endedDB, oldTime, oldTime)
			}
		}

		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
		if !injected.Load() {
			t.Fatal("GC deletion branch was never reached")
		}
		if _, err := os.Stat(endedDB); err != nil {
			t.Fatalf("GC deleted DB containing freshly saved report: %v", err)
		}
		// Subsequent scan delivers the preserved report.
		service.beforeIsolatedReclaim = nil
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
		if received.Load() != 1 {
			t.Fatalf("report saved before GC lock was lost: received=%d, want 1", received.Load())
		}
	})

	t.Run("open-writer-shared-lock-blocks-gc-reclaim", func(t *testing.T) {
		dir := t.TempDir()
		var statusCode atomic.Int32
		statusCode.Store(http.StatusOK)
		var received atomic.Int64
		srv := newOutboxStatusServer(t, &statusCode, &received)

		endedID := uuid.NewString()
		endedDir := filepath.Join(dir, "worker-homes", endedID)
		endedDB := filepath.Join(endedDir, "report-outbox.db")
		baseNow := time.Now().Truncate(time.Second)
		oldTime := baseNow.Add(-2 * time.Hour)

		// Open store and hold it open (holding LOCK_SH on worker-homes/.report-outbox-gc.lock).
		writer, err := openReportOutboxStore(endedDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(endedDB, oldTime, oldTime); err != nil {
			_ = writer.close()
			t.Fatal(err)
		}

		service, err := newReportOutboxServiceIn(dir)
		if err != nil {
			_ = writer.close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.store.close() })
		service.now = func() time.Time { return baseNow.Add(time.Hour) }
		service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
		service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
			if id == endedID {
				return isolatedWorkerEnded, baseNow
			}
			return isolatedWorkerUnknown, time.Time{}
		}

		// GC attempts to reclaim the ended + grace-elapsed empty DB while writer holds LOCK_SH.
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
		if _, err := os.Stat(endedDB); err != nil {
			_ = writer.close()
			t.Fatalf("GC removed DB while writer held shared lock: %v", err)
		}

		// Writer now commits a report and closes.
		reportID := newReportID(t)
		payload, err := encodeReportPayload(reportRequest{InstanceID: endedID, RequestID: reportID, Text: "committed under lock"})
		if err != nil {
			_ = writer.close()
			t.Fatal(err)
		}
		if _, _, err := writer.enqueue(reportOutboxItem{
			ReportID: reportID, InstanceID: endedID, Hub: srv.URL, Scope: reportOutboxBoundScope, Payload: payload, CreatedAt: baseNow,
		}); err != nil {
			_ = writer.close()
			t.Fatal(err)
		}
		if err := writer.close(); err != nil {
			t.Fatal(err)
		}

		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
		if received.Load() != 1 {
			t.Fatalf("report committed under shared lock was lost: received=%d, want 1", received.Load())
		}
	})

	t.Run("parallel-stress-ended-instance-deletion-branch-reachable", func(t *testing.T) {
		dir := t.TempDir()
		var statusCode atomic.Int32
		statusCode.Store(http.StatusOK)
		var received atomic.Int64
		srv := newOutboxStatusServer(t, &statusCode, &received)

		endedID := uuid.NewString()
		endedDir := filepath.Join(dir, "worker-homes", endedID)
		baseNow := time.Now().Truncate(time.Second)

		service, err := newReportOutboxServiceIn(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.store.close() })
		// Advance service clock far past EndedAt + grace so GC actively enters
		// reclaimIsolatedWorkerOutbox on every empty scan!
		service.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
		service.target = func() (string, string, error) { return srv.URL, "hub-token", nil }
		service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
			if id == endedID {
				return isolatedWorkerEnded, baseNow.Add(-time.Hour)
			}
			return isolatedWorkerUnknown, time.Time{}
		}
		var reclaimAttempts atomic.Int64
		service.beforeIsolatedReclaim = func(id string) {
			if id == endedID {
				reclaimAttempts.Add(1)
			}
		}

		const totalReports = 12
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range totalReports {
				enqueueBoundIsolatedReport(t, endedDir, srv.URL, endedID, "concurrent report", time.Now())
			}
		}()
		go func() {
			defer wg.Done()
			for range 20 {
				service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
			}
		}()
		wg.Wait()
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", true)
		// Run one more scan after drain to verify deletion branch is reachable too.
		service.scanIsolatedWorkerOutboxes(t.Context(), srv.URL, "hub-token", false)
		if received.Load() != totalReports {
			t.Fatalf("concurrent GC + write lost reports: received=%d, want %d", received.Load(), totalReports)
		}
		if reclaimAttempts.Load() == 0 {
			t.Fatal("reclaim deletion branch was never exercised during stress test")
		}
	})
}

func TestIsolatedOutboxAnchoredGCRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	victimDir := t.TempDir()
	victimDB := filepath.Join(victimDir, "report-outbox.db")
	if err := os.WriteFile(victimDB, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Truncate(time.Second).Add(-2 * time.Hour)
	_ = os.Chtimes(victimDB, oldTime, oldTime)
	_ = os.Chtimes(victimDir, oldTime, oldTime)

	homesDir := filepath.Join(dir, "worker-homes")
	if err := os.MkdirAll(homesDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Case 1: worker-homes/<instanceID> is a symlink pointing outside worker-homes.
	symlinkDirID := uuid.NewString()
	if err := os.Symlink(victimDir, filepath.Join(homesDir, symlinkDirID)); err != nil {
		t.Fatal(err)
	}

	// Case 2: worker-homes/<instanceID>/report-outbox.db is a symlink pointing outside worker-homes.
	symlinkFileID := uuid.NewString()
	symlinkFileWorkerDir := filepath.Join(homesDir, symlinkFileID)
	if err := os.MkdirAll(symlinkFileWorkerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimDB, filepath.Join(symlinkFileWorkerDir, "report-outbox.db")); err != nil {
		t.Fatal(err)
	}

	service, err := newReportOutboxServiceIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.store.close() })
	baseNow := time.Now().Truncate(time.Second)
	service.now = func() time.Time { return baseNow.Add(2 * time.Hour) }
	service.target = func() (string, string, error) { return testOutboxHub, "hub-token", nil }
	service.workerStatus = func(id string) (isolatedWorkerLiveness, time.Time) {
		if id == symlinkDirID || id == symlinkFileID {
			return isolatedWorkerEnded, baseNow
		}
		return isolatedWorkerUnknown, time.Time{}
	}

	service.scanIsolatedWorkerOutboxes(t.Context(), testOutboxHub, "hub-token", false)

	// Victim DB and victim dir MUST remain completely untouched.
	data, err := os.ReadFile(victimDB)
	if err != nil || string(data) != "do not delete" {
		t.Fatalf("symlink GC touched victim DB: data=%q err=%v", string(data), err)
	}
	if _, err := os.Stat(victimDir); err != nil {
		t.Fatalf("symlink GC touched victim dir: %v", err)
	}
}
