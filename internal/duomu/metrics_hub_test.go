package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestMetricsHubCollectOffline26hAndPersistedTokens(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	nodeDev, _, err := auths.redeem(code, "machine", "worker-a", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	codeOld, _ := auths.newCode("machine")
	oldDev, _, err := auths.redeem(codeOld, "machine", "legacy-box", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1_700_200_000, 0).Truncate(time.Minute)
	ptr := func(v float64) *float64 { return &v }
	sampleT := now.Add(-20 * time.Second).Unix()
	tokMinute := now.Add(-time.Minute).Unix()

	nodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, sysReport{
			System: sysInfo{OS: "Linux 5.15", Cores: 32},
			Disks:  []sysDisk{{Mount: "/", Used: 40 << 30, Total: 200 << 30}},
			Tokens: tokenReport{PerMinute: 12000, Today: 5_400_000, Minute: tokMinute, Recent: []int64{9000, 11000, 12000}},
			Samples: []sysSample{{
				T: sampleT, CPU: ptr(88.5), Load: ptr(48.0),
				MemUsed: 112 << 30, MemTotal: 124 << 30, RX: ptr(1024), TX: ptr(2048),
				TopMem: []sysProc{{PID: 500, Name: "agy", RSS: 52 << 30}, {PID: 501, Name: "chromium", RSS: 18 << 30}},
			}},
			Every: 10,
		})
	}))
	defer nodeSrv.Close()

	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"system":{"os":"Old Linux","cores":4},"samples":[{"t":` +
			strconv.FormatInt(now.Add(-10*time.Second).Unix(), 10) + `,"cpu":12.5,"mem_used":1073741824,"mem_total":8589934592}],"every":10}`))
	}))
	defer oldSrv.Close()

	h := newHerdr("", "hub-host", dir)
	h.remote[nodeDev.ID] = &Machine{ID: nodeDev.ID, Name: "worker-a", Online: true, client: rewriteClient(nodeSrv)}
	h.remote[oldDev.ID] = &Machine{ID: oldDev.ID, Name: "legacy-box", Online: true, client: rewriteClient(oldSrv)}

	localProbe := &fakeBlackboxProbe{memUsed: 4 << 30, memTotal: 32 << 30, cpu: 15, load: 2}
	localMon := &sysMonitor{probe: localProbe}
	localMon.sysinfo = localProbe.info()
	localMon.tick(now.Add(-10 * time.Second))

	srv := &Server{herdr: h, auths: auths, token: "master-tok", sysmon: localMon}
	mdb, err := openMetricsDB(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()

	mh := newMetricsHub(srv, mdb, nil)
	mh.now = func() time.Time { return now }
	srv.metrics = mh
	mh.collectOnce(ctx, now)

	// Re-hydrate a fresh metricsHub (simulating Hub restart) and advance 26 hours while worker-a is offline.
	delete(h.remote, nodeDev.ID)
	later26h := now.Add(26 * time.Hour)
	mh2 := newMetricsHub(srv, mdb, nil)
	mh2.now = func() time.Time { return later26h }
	mh2.hydrate(ctx)
	srv.metrics = mh2
	if err := mh2.maintainOnce(ctx, later26h); err != nil {
		t.Fatal(err)
	}

	// Unanchored 24h at +26h has 0 points in [now+2h, now+26h], but latest_blackbox is returned.
	recPlain := httptest.NewRecorder()
	srv.getMetricsHistory(recPlain, httptest.NewRequest(http.MethodGet, metricsHistoryPath+"?machine="+nodeDev.ID+"&range=24h", nil))
	var histPlain metricsHistoryResp
	_ = json.Unmarshal(recPlain.Body.Bytes(), &histPlain)
	if len(histPlain.Points) != 0 || histPlain.LatestBlackbox == nil || histPlain.LatestBlackbox.Procs[0].Name != "agy" {
		t.Fatalf("expected empty unanchored 24h + latest_blackbox, got pts=%d latest=%+v", len(histPlain.Points), histPlain.LatestBlackbox)
	}

	// Anchored pre-death 24h playback (?anchor=last) MUST return pre-death points & blackbox even 26h after disconnect!
	recAnchor := httptest.NewRecorder()
	srv.getMetricsHistory(recAnchor, httptest.NewRequest(http.MethodGet, metricsHistoryPath+"?machine="+nodeDev.ID+"&range=24h&anchor=last", nil))
	if recAnchor.Code != 200 {
		t.Fatalf("anchored history status=%d body=%s", recAnchor.Code, recAnchor.Body.String())
	}
	var histAnchor metricsHistoryResp
	_ = json.Unmarshal(recAnchor.Body.Bytes(), &histAnchor)
	if !histAnchor.Anchored || histAnchor.To != sampleT || len(histAnchor.Points) == 0 || len(histAnchor.Blackbox) != 1 {
		t.Fatalf("expected anchored 26h pre-death playback with curve+blackbox, got %+v", histAnchor)
	}
	if histAnchor.Points[0].CPUMax == nil || *histAnchor.Points[0].CPUMax < 88.4 || histAnchor.Points[0].MemMax < 112<<30 {
		t.Fatalf("expected true peaks in anchored 24h playback, got %+v", histAnchor.Points[0])
	}

	// Summary after restart & 26h offline MUST include pre-death spark, persisted offline tokens (per_minute=0), and blackbox count.
	recSum := httptest.NewRecorder()
	srv.getMetricsSummary(recSum, httptest.NewRequest(http.MethodGet, metricsSummaryPath, nil))
	var sum metricsSummaryResp
	_ = json.Unmarshal(recSum.Body.Bytes(), &sum)
	var found bool
	for _, m := range sum.Machines {
		if m.ID != nodeDev.ID {
			continue
		}
		found = true
		if m.Online || len(m.Spark) == 0 || m.BlackboxCount != 1 {
			t.Fatalf("offline summary missing spark or blackbox: %+v", m)
		}
		if m.Tokens == nil || m.Tokens.PerMinute != 0 || len(m.Tokens.Recent) != 3 || m.Tokens.Today != 5_400_000 {
			t.Fatalf("offline summary missing persisted pre-death tokens: %+v", m.Tokens)
		}
	}
	if !found {
		t.Fatalf("worker-a missing from summary")
	}
}

func TestMetricsGuardWatermarksMatchResourceGuard(t *testing.T) {
	// Default 8 GiB host: warnEnter=2 GiB, minBand=400 MiB -> critEnter=1648 MiB -> used 79.9%.
	wm8 := metricsWatermarksFor(8<<30, "")
	if wm8.BlackboxMemPct != 85.0 {
		t.Fatalf("blackbox_mem_pct = %v, want 85", wm8.BlackboxMemPct)
	}
	if math.Abs(wm8.GuardMemCritPct-79.9) > 0.05 || wm8.MemCritPct != wm8.GuardMemCritPct {
		t.Fatalf("8 GiB guard_mem_crit_pct = %v, want 79.9", wm8.GuardMemCritPct)
	}

	// Default 124 GiB host: critEnter = 8% -> used 92.0%.
	wm124 := metricsWatermarksFor(124<<30, "")
	if math.Abs(wm124.GuardMemCritPct-92.0) > 0.05 {
		t.Fatalf("124 GiB guard_mem_crit_pct = %v, want 92.0", wm124.GuardMemCritPct)
	}

	// Custom COLLIE_MEM_WARN_PCT="10" -> critPct = 6% on 124 GiB -> used 94.0%.
	wmCustom := metricsWatermarksFor(124<<30, "10")
	if math.Abs(wmCustom.GuardMemCritPct-94.0) > 0.05 {
		t.Fatalf("124 GiB warn=10%% guard_mem_crit_pct = %v, want 94.0", wmCustom.GuardMemCritPct)
	}
}

func TestMetricsDeleteCanceledCtxAndConcurrency(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	dev, _, err := auths.redeem(code, "machine", "node-race", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1_728_000_000, 0)
	ptr := func(v float64) *float64 { return &v }
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(inFlight) })
		<-release
		writeJSON(w, 200, sysReport{
			System:  sysInfo{OS: "Linux", Cores: 4},
			Samples: []sysSample{{T: now.Unix() - 60, CPU: ptr(40), MemUsed: 4 << 30, MemTotal: 16 << 30}},
			Every:   10,
		})
	}))
	defer slowSrv.Close()

	h := newHerdr("", "hub-host", dir)
	h.remote[dev.ID] = &Machine{ID: dev.ID, Name: "node-race", Online: true, client: rewriteClient(slowSrv)}
	srv := &Server{herdr: h, auths: auths, token: "master-tok"}
	mdb, err := openMetricsDB(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()
	mh := newMetricsHub(srv, mdb, nil)
	mh.now = func() time.Time { return now }
	srv.metrics = mh

	// Seed an initial sample so DeleteMachine has real DB rows to wipe.
	if err := mdb.WriteBatch(ctx, []metricsMachineBatch{{
		MachineID: dev.ID,
		System:    &sysInfo{OS: "Linux", Cores: 4},
		UpdatedAt: now.Unix(),
		Samples:   []sysSample{{T: now.Unix() - 120, CPU: ptr(10), MemUsed: 2 << 30, MemTotal: 16 << 30}},
	}}); err != nil {
		t.Fatal(err)
	}
	mh.hydrate(ctx)

	// Start a slow collectOnce, then delete the machine using an ALREADY-CANCELED context while collect is in flight!
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		mh.collectOnce(ctx, now)
	}()
	<-inFlight

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := mh.DeleteMachine(canceledCtx, dev.ID); err != nil {
		t.Fatalf("DeleteMachine with canceled ctx should still succeed, got %v", err)
	}
	close(release)
	wg.Wait()

	// Both DB and in-memory cache MUST remain empty (stale in-flight collect discarded by generation guard).
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != 0 {
		t.Fatalf("expected wiped DB after canceled-ctx DeleteMachine, got lastAt=%d err=%v", lastAt, err)
	}
	if _, ok := mh.Latest(dev.ID); ok {
		t.Fatalf("expected empty RAM cache after racing collectOnce + DeleteMachine")
	}

	// Parallel SetRetention calls must converge to the exact same value in memory and SQLite.
	retA := metricsRetention{RawSeconds: 1800, OneMinSeconds: 3 * 86400, TenMinSeconds: 14 * 86400}
	retB := metricsRetention{RawSeconds: 3600, OneMinSeconds: 7 * 86400, TenMinSeconds: 30 * 86400}
	var rwg sync.WaitGroup
	for i := 0; i < 8; i++ {
		rwg.Add(1)
		target := retA
		if i%2 == 1 {
			target = retB
		}
		go func(r metricsRetention) {
			defer rwg.Done()
			body, _ := json.Marshal(r)
			req := httptest.NewRequest(http.MethodPut, metricsRetentionPath, bytes.NewReader(body))
			rec := httptest.NewRecorder()
			srv.setMetricsRetention(rec, req)
			if rec.Code != 200 {
				t.Errorf("setMetricsRetention status=%d", rec.Code)
			}
		}(target)
	}
	rwg.Wait()
	dbRet, ok, err := mdb.LoadRetention(ctx)
	if err != nil || !ok || dbRet != mh.Retention() {
		t.Fatalf("memory retention %+v diverged from SQLite %+v (ok=%v err=%v)", mh.Retention(), dbRet, ok, err)
	}
}

func TestMetricsDeleteDeviceFaultInjectionAndIdempotentRetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	dev, _, err := auths.redeem(code, "machine", "box-retry", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	auths.save()

	h := newHerdr("", "hub-host", dir)
	srv := &Server{
		herdr: h,
		auths: auths,
		token: "master-tok",
	}
	mdb, err := openMetricsDB(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()
	mh := newMetricsHub(srv, mdb, nil)
	srv.metrics = mh

	sampleAt := int64(1_728_000_000)
	ptr := func(v float64) *float64 { return &v }
	if err := mdb.WriteBatch(ctx, []metricsMachineBatch{{
		MachineID: dev.ID,
		System:    &sysInfo{OS: "Linux", Cores: 4},
		UpdatedAt: sampleAt,
		Samples:   []sysSample{{T: sampleAt, CPU: ptr(22), MemUsed: 4 << 30, MemTotal: 16 << 30}},
	}}); err != nil {
		t.Fatal(err)
	}
	mh.hydrate(ctx)

	// Inject a transient SQLite failure on metrics deletion.
	if _, err := mdb.db.ExecContext(ctx, `
		CREATE TRIGGER fail_metrics_delete BEFORE DELETE ON machine_metrics
		BEGIN SELECT RAISE(ABORT, 'injected write failure'); END`); err != nil {
		t.Fatal(err)
	}

	callDelete := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/devices/"+dev.ID, nil)
		req.SetPathValue("id", dev.ID)
		rec := httptest.NewRecorder()
		srv.deleteDevice(rec, req)
		return rec
	}

	// 1) First attempt fails with 500; device must stay paired in BOTH live Auth and herd.db, and metrics intact.
	rec1 := callDelete()
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("first delete with injected fault: status=%d want 500 body=%s", rec1.Code, rec1.Body.String())
	}
	if !auths.hasMachine(dev.ID) {
		t.Fatalf("live Auth must still contain machine after failed metrics delete")
	}
	reloaded1 := newAuth(db, "master-tok")
	if !reloaded1.hasMachine(dev.ID) {
		t.Fatalf("persisted herd.db must still contain machine after failed metrics delete")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != sampleAt {
		t.Fatalf("metrics should remain intact after failed delete: lastAt=%d err=%v", lastAt, err)
	}

	// 2) Recover SQLite and retry the exact same DELETE request -> must return 200 and clean both DBs + live Auth.
	if _, err := mdb.db.ExecContext(ctx, `DROP TRIGGER fail_metrics_delete`); err != nil {
		t.Fatal(err)
	}
	rec2 := callDelete()
	if rec2.Code != http.StatusOK {
		t.Fatalf("retry delete after recovery: status=%d want 200 body=%s", rec2.Code, rec2.Body.String())
	}
	if auths.hasMachine(dev.ID) {
		t.Fatalf("live Auth must remove machine after retry succeeds")
	}
	reloaded2 := newAuth(db, "master-tok")
	if reloaded2.hasMachine(dev.ID) {
		t.Fatalf("persisted herd.db must remove machine after retry succeeds")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != 0 {
		t.Fatalf("metrics must be wiped after retry succeeds: lastAt=%d err=%v", lastAt, err)
	}
	if _, ok := mh.Latest(dev.ID); ok {
		t.Fatalf("in-memory metrics cache must be wiped after retry succeeds")
	}

	// 3) Third call returns 404 now that the machine is cleanly unpaired.
	if rec3 := callDelete(); rec3.Code != http.StatusNotFound {
		t.Fatalf("delete after already unpaired: status=%d want 404", rec3.Code)
	}
}

func TestMetricsDeleteDeviceHerdDBFaultPreservesPairingAndHistory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	dev, _, err := auths.redeem(code, "machine", "box-herd-fault", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	auths.save()

	now := time.Unix(1_728_000_000, 0)
	ptr := func(v float64) *float64 { return &v }

	inFlight := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(inFlight) })
		<-release
		writeJSON(w, 200, sysReport{
			System:  sysInfo{OS: "Linux", Cores: 4},
			Samples: []sysSample{{T: now.Unix() + 10, CPU: ptr(77), MemUsed: 6 << 30, MemTotal: 16 << 30}},
			Every:   10,
		})
	}))
	defer slowSrv.Close()

	h := newHerdr("", "hub-host", dir)
	h.remote[dev.ID] = &Machine{ID: dev.ID, Name: "box-herd-fault", Online: true, client: rewriteClient(slowSrv)}
	srv := &Server{
		herdr: h,
		auths: auths,
		token: "master-tok",
	}
	mdb, err := openMetricsDB(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()
	mh := newMetricsHub(srv, mdb, nil)
	mh.now = func() time.Time { return now }
	srv.metrics = mh

	sampleAt := now.Unix()
	if err := mdb.WriteBatch(ctx, []metricsMachineBatch{{
		MachineID: dev.ID,
		System:    &sysInfo{OS: "Linux", Cores: 4},
		UpdatedAt: sampleAt,
		Samples:   []sysSample{{T: sampleAt, CPU: ptr(33), MemUsed: 4 << 30, MemTotal: 16 << 30}},
	}}); err != nil {
		t.Fatal(err)
	}
	mh.hydrate(ctx)

	// Inject a SQLite write failure ONLY on herd.db's kv.devices row; metrics.db remains completely healthy.
	if _, err := db.ExecContext(ctx, `
		CREATE TRIGGER fail_herd_devices_update BEFORE UPDATE ON kv
		WHEN NEW.k = 'devices'
		BEGIN SELECT RAISE(ABORT, 'injected herd.db devices write failure'); END`); err != nil {
		t.Fatal(err)
	}

	callDelete := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/devices/"+dev.ID+"/delete", nil)
		req.SetPathValue("id", dev.ID)
		rec := httptest.NewRecorder()
		srv.deleteDevice(rec, req)
		return rec
	}

	// 1) First unpair MUST fail with 500 and keep live Auth, persisted herd.db, metrics.db, and RAM cache intact.
	rec1 := callDelete()
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("delete with herd.db fault: status=%d want 500 body=%s", rec1.Code, rec1.Body.String())
	}
	if !auths.hasMachine(dev.ID) {
		t.Fatalf("live Auth must retain machine when herd.db write fails")
	}
	reloaded1 := newAuth(db, "master-tok")
	if !reloaded1.hasMachine(dev.ID) {
		t.Fatalf("persisted herd.db must retain machine when herd.db write fails")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != sampleAt {
		t.Fatalf("metrics.db history must stay intact when herd.db write fails: lastAt=%d want %d err=%v", lastAt, sampleAt, err)
	}
	if _, ok := mh.Latest(dev.ID); !ok {
		t.Fatalf("metrics RAM cache must stay intact when herd.db write fails")
	}

	// 2) Clear herd.db fault, start a concurrent slow collectOnce, and retry the exact same unpair request.
	if _, err := db.ExecContext(ctx, `DROP TRIGGER fail_herd_devices_update`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		mh.collectOnce(ctx, now.Add(10*time.Second))
	}()
	<-inFlight

	rec2 := callDelete()
	close(release)
	wg.Wait()

	if rec2.Code != http.StatusOK {
		t.Fatalf("retry delete after herd.db recovery: status=%d want 200 body=%s", rec2.Code, rec2.Body.String())
	}
	if auths.hasMachine(dev.ID) {
		t.Fatalf("live Auth must remove machine after retry succeeds")
	}
	reloaded2 := newAuth(db, "master-tok")
	if reloaded2.hasMachine(dev.ID) {
		t.Fatalf("persisted herd.db must remove machine after retry succeeds")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != 0 {
		t.Fatalf("metrics.db must be wiped (and not refilled by late collect) after retry succeeds: lastAt=%d err=%v", lastAt, err)
	}
	if _, ok := mh.Latest(dev.ID); ok {
		t.Fatalf("metrics RAM cache must be empty after retry succeeds")
	}

	// 3) Third call returns 404.
	if rec3 := callDelete(); rec3.Code != http.StatusNotFound {
		t.Fatalf("delete after already unpaired: status=%d want 404", rec3.Code)
	}
}

func TestMetricsDeleteDeviceDeferredFKCommitFailureRetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	dev, _, err := auths.redeem(code, "machine", "box-fk-commit", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	auths.save()

	h := newHerdr("", "hub-host", dir)
	srv := &Server{herdr: h, auths: auths, token: "master-tok"}
	metricsPath := filepath.Join(dir, "metrics.db")
	mdb, err := openMetricsDB(metricsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()
	mh := newMetricsHub(srv, mdb, nil)
	srv.metrics = mh

	sampleAt := int64(1_728_000_000)
	ptr := func(v float64) *float64 { return &v }
	if err := mdb.WriteBatch(ctx, []metricsMachineBatch{{
		MachineID: dev.ID,
		System:    &sysInfo{OS: "Linux", Cores: 4},
		UpdatedAt: sampleAt,
		Samples:   []sysSample{{T: sampleAt, CPU: ptr(28), MemUsed: 4 << 30, MemTotal: 16 << 30}},
	}}); err != nil {
		t.Fatal(err)
	}
	mh.hydrate(ctx)

	// Force SQLite to fail strictly at COMMIT time (extended code 787) via a
	// DEFERRABLE INITIALLY DEFERRED foreign key referencing machine_systems.
	if _, err := mdb.db.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := mdb.db.ExecContext(ctx, `
		CREATE TABLE test_deferred_ref (
			id INTEGER PRIMARY KEY,
			machine_id TEXT NOT NULL REFERENCES machine_systems(machine_id) DEFERRABLE INITIALLY DEFERRED
		)`); err != nil {
		t.Fatal(err)
	}
	if _, err := mdb.db.ExecContext(ctx, `INSERT INTO test_deferred_ref (id, machine_id) VALUES (1, ?)`, dev.ID); err != nil {
		t.Fatal(err)
	}

	callDelete := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/devices/"+dev.ID+"/delete", nil)
		req.SetPathValue("id", dev.ID)
		rec := httptest.NewRecorder()
		srv.deleteDevice(rec, req)
		return rec
	}

	// 1) First unpair fails at COMMIT -> 500; connection MUST have rolled back
	// cleanly (no dangling tx), Auth restored, and history still visible on both
	// the same connection and an independent SQLite connection.
	rec1 := callDelete()
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("first delete with deferred FK commit fault: status=%d want 500 body=%s", rec1.Code, rec1.Body.String())
	}
	if !auths.hasMachine(dev.ID) {
		t.Fatalf("live Auth must restore machine after metrics COMMIT failure")
	}
	if !newAuth(db, "master-tok").hasMachine(dev.ID) {
		t.Fatalf("persisted herd.db must restore machine after metrics COMMIT failure")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != sampleAt {
		t.Fatalf("same metrics.db conn must still see original history after COMMIT rollback: lastAt=%d want %d err=%v", lastAt, sampleAt, err)
	}
	if _, ok := mh.Latest(dev.ID); !ok {
		t.Fatalf("RAM cache must remain intact after metrics COMMIT failure")
	}
	// Verify the pooled metrics.db connection is NOT stuck in an open transaction.
	probeTx, err := mdb.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("metrics.db connection stuck in dangling transaction after COMMIT failure: %v", err)
	}
	_ = probeTx.Rollback()

	// Independent SQLite connection also sees original metrics row intact.
	mdbCheck, err := openMetricsDB(metricsPath)
	if err != nil {
		t.Fatal(err)
	}
	if lastAt, err := mdbCheck.LastSampleAt(ctx, dev.ID); err != nil || lastAt != sampleAt {
		mdbCheck.Close()
		t.Fatalf("independent metrics.db conn lastAt=%d want %d err=%v", lastAt, sampleAt, err)
	}
	mdbCheck.Close()

	// 2) Clear the deferred FK blocker and retry the exact same unpair -> 200!
	if _, err := mdb.db.ExecContext(ctx, `DELETE FROM test_deferred_ref`); err != nil {
		t.Fatal(err)
	}
	rec2 := callDelete()
	if rec2.Code != http.StatusOK {
		t.Fatalf("retry delete after clearing deferred FK: status=%d want 200 body=%s", rec2.Code, rec2.Body.String())
	}
	if auths.hasMachine(dev.ID) || newAuth(db, "master-tok").hasMachine(dev.ID) {
		t.Fatalf("both live Auth and herd.db must remove machine after retry succeeds")
	}
	if lastAt, err := mdb.LastSampleAt(ctx, dev.ID); err != nil || lastAt != 0 {
		t.Fatalf("metrics.db must be wiped after retry succeeds: lastAt=%d err=%v", lastAt, err)
	}
	if _, ok := mh.Latest(dev.ID); ok {
		t.Fatalf("RAM cache must be cleared after retry succeeds")
	}

	// 3) Third call returns 404.
	if rec3 := callDelete(); rec3.Code != http.StatusNotFound {
		t.Fatalf("delete after already unpaired: status=%d want 404", rec3.Code)
	}
}

func TestMetricsHistoryAPIToParamNeverLeaksFutureRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	auths := newAuth(db, "master-tok")
	code, _ := auths.newCode("machine")
	dev, _, err := auths.redeem(code, "machine", "to-bound-box", "linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	auths.save()

	const (
		pre0  = int64(1_727_997_800)
		pre1  = int64(1_727_997_810)
		midTo = int64(1_728_000_150)
		rec0  = int64(1_728_000_210)
		rec1  = int64(1_728_000_220)
	)
	ptr := func(v float64) *float64 { return &v }
	mdb, err := openMetricsDB(filepath.Join(dir, "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mdb.Close()
	if err := mdb.WriteBatch(ctx, []metricsMachineBatch{{
		MachineID: dev.ID,
		System:    &sysInfo{OS: "Linux", Cores: 8},
		UpdatedAt: rec1,
		Samples: []sysSample{
			{T: pre0, CPU: ptr(10), MemUsed: 8 << 30, MemTotal: 64 << 30},
			{T: pre1, CPU: ptr(10), MemUsed: 8 << 30, MemTotal: 64 << 30},
			{T: rec0, CPU: ptr(90), MemUsed: 56 << 30, MemTotal: 64 << 30},
			{T: rec1, CPU: ptr(90), MemUsed: 56 << 30, MemTotal: 64 << 30},
		},
	}}); err != nil {
		t.Fatal(err)
	}
	later := time.Unix(rec1, 0).Add(10 * 24 * time.Hour)
	if err := mdb.Maintain(ctx, later, defaultMetricsRetention()); err != nil {
		t.Fatal(err)
	}

	srv := &Server{herdr: newHerdr("", "hub-host", dir), auths: auths, token: "master-tok"}
	mh := newMetricsHub(srv, mdb, nil)
	mh.now = func() time.Time { return later }
	mh.hydrate(ctx)
	srv.metrics = mh

	for _, rng := range []string{"7d", "30d"} {
		req := httptest.NewRequest(http.MethodGet, metricsHistoryPath+"?machine="+dev.ID+"&range="+rng+"&to="+strconv.FormatInt(midTo, 10), nil)
		rec := httptest.NewRecorder()
		srv.getMetricsHistory(rec, req)
		if rec.Code != 200 {
			t.Fatalf("range=%s status=%d body=%s", rng, rec.Code, rec.Body.String())
		}
		var resp metricsHistoryResp
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		for _, p := range resp.Points {
			if p.Gap {
				continue
			}
			if p.T > pre1 || (p.CPU != nil && *p.CPU > 20) {
				t.Fatalf("range=%s: API to=%d leaked future recovery point %+v", rng, midTo, p)
			}
		}
	}
}

func rewriteClient(ts *httptest.Server) *http.Client {
	u, _ := url.Parse(ts.URL)
	base := ts.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.URL.Scheme = u.Scheme
			clone.URL.Host = u.Host
			return base.RoundTrip(clone)
		}),
	}
}
