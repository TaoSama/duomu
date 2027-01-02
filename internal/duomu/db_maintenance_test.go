package duomu

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDBMaintenancePureHelpers(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	cutoff30 := now.Add(-30 * 24 * time.Hour)

	if got := dbFragPct(1000, 269); got != 26.9 {
		t.Fatalf("dbFragPct = %v, want 26.9", got)
	}
	if got := dbFragPct(0, 10); got != 0 {
		t.Fatalf("dbFragPct(0, 10) = %v, want 0", got)
	}

	// decideDBVacuumAction takes (autoVacuum, pageSize, pageCount, freelist, allowFull).
	const pageSize int64 = 4096
	if act := decideDBVacuumAction(0, pageSize, 500, 10, true); act != "vacuum" {
		t.Fatalf("legacy auto_vacuum with full allowed -> %q, want vacuum", act)
	}
	if act := decideDBVacuumAction(0, pageSize, 500, 10, false); act != "none" {
		t.Fatalf("legacy auto_vacuum without full allowed -> %q, want none", act)
	}
	if act := decideDBVacuumAction(2, pageSize, 1000, 150, true); act != "incremental" {
		t.Fatalf("incremental mode frag=15%% -> %q, want incremental", act)
	}
	if act := decideDBVacuumAction(2, pageSize, 1000, 250, true); act != "vacuum" {
		t.Fatalf("incremental mode frag=25%% full allowed -> %q, want vacuum", act)
	}
	if act := decideDBVacuumAction(2, pageSize, 1000, 250, false); act != "incremental" {
		t.Fatalf("incremental mode frag=25%% full denied -> %q, want incremental", act)
	}
	if act := decideDBVacuumAction(2, pageSize, 1000, 0, true); act != "none" {
		t.Fatalf("incremental mode no freelist -> %q, want none", act)
	}
	// Small incremental databases keep using incremental_vacuum even past the
	// fragmentation threshold, avoiding a needless full rewrite.
	if act := decideDBVacuumAction(2, pageSize, 100, 25, true); act != "incremental" {
		t.Fatalf("small incremental DB -> %q, want incremental", act)
	}

	oldTime := now.Add(-45 * 24 * time.Hour)
	recentTime := now.Add(-5 * 24 * time.Hour)
	if isStaleDisabledTimer(&Timer{ID: "t1", Spec: "at 2026-10-20 09:00", Enabled: true, LastRun: &oldTime}, cutoff30) {
		t.Fatalf("enabled timer must never be considered stale")
	}
	if isStaleDisabledTimer(&Timer{ID: "t2", Spec: "at 2026-12-07 09:00", Enabled: false, LastRun: &recentTime}, cutoff30) {
		t.Fatalf("recently disabled timer must be kept")
	}
	if isStaleDisabledTimer(&Timer{ID: "t3", Spec: "at 2026-10-20 09:00", Enabled: false}, cutoff30) {
		t.Fatalf("disabled timer without fire evidence must fail safe and be kept")
	}
	if isStaleDisabledTimer(&Timer{ID: "t3b", Spec: "at 2026-10-20 09:00", Enabled: false, NextRun: oldTime}, cutoff30) {
		t.Fatalf("unfired disabled one-shot timer must be kept")
	}
	for _, spec := range []string{"daily 09:00", "weekdays 09:00", "weekly mon,thu 09:00", "every 2h", "0 9 * * 1-5", ""} {
		if isStaleDisabledTimer(&Timer{ID: "t-rec", Spec: spec, Enabled: false, LastRun: &oldTime, NextRun: oldTime}, cutoff30) {
			t.Fatalf("paused recurring/non-oneshot timer (%q) must never be pruned", spec)
		}
	}
	if !isStaleDisabledTimer(&Timer{ID: "t4", Spec: "at 2026-10-20 09:00", Enabled: false, LastRun: &oldTime, NextRun: oldTime}, cutoff30) {
		t.Fatalf("completed disabled 'at' one-shot timer idle >30d should be pruned")
	}
	if !isStaleDisabledTimer(&Timer{ID: "t5", Spec: "in 30m", Enabled: false, LastRun: &oldTime}, cutoff30) {
		t.Fatalf("completed disabled 'in' one-shot timer idle >30d should be pruned")
	}
}

func TestDBMaintenanceAsyncReentrancyRecurringTimersAndKVPersist(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	srv := &Server{token: "maint-async-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}}
	srv.setSuper(sp)

	lowPeak := time.Date(2026, 12, 10, 3, 15, 0, 0, time.Local)
	old45d := lowPeak.Add(-45 * 24 * time.Hour)

	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers,
		&Timer{ID: "tm-paused-daily", Spec: "daily 09:00", Thread: mainThread, Text: "Paused daily", NextRun: old45d, LastRun: &old45d, Enabled: false},
		&Timer{ID: "tm-paused-weekly", Spec: "weekly mon 09:00", Thread: mainThread, Text: "Paused weekly", NextRun: old45d, LastRun: &old45d, Enabled: false},
		&Timer{ID: "tm-paused-every", Spec: "every 4h", Thread: mainThread, Text: "Paused every", NextRun: old45d, LastRun: &old45d, Enabled: false},
		&Timer{ID: "tm-done-oneshot", Spec: "in 15m", Thread: mainThread, Text: "Done once", NextRun: old45d, LastRun: &old45d, Enabled: false},
	)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	// The atomic guard blocks overlapping maintenance.
	sp.dbMaintRunning.Store(true)
	if started := sp.maybeRunScheduledDBMaintenance(lowPeak); started {
		t.Fatalf("scheduled maintenance must not start while dbMaintRunning=true")
	}
	if started := sp.maybeRunNightlyDBMaintenance(lowPeak); started {
		t.Fatalf("nightly maintenance must not start while dbMaintRunning=true")
	}
	sp.dbMaintRunning.Store(false)

	if started := sp.maybeRunScheduledDBMaintenance(lowPeak); !started {
		t.Fatalf("expected scheduled maintenance to start at low-peak %v", lowPeak)
	}
	sp.waitDBMaintenance()

	sp.mu.Lock()
	var keptIDs []string
	for _, tm := range sp.st.Timers {
		keptIDs = append(keptIDs, tm.ID)
	}
	sp.mu.Unlock()
	if len(keptIDs) != 3 {
		t.Fatalf("expected 3 paused recurring timers preserved, got %v", keptIDs)
	}
	for _, want := range []string{"tm-paused-daily", "tm-paused-weekly", "tm-paused-every"} {
		found := false
		for _, id := range keptIDs {
			if id == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("paused recurring timer %q was wrongly pruned; kept=%v", want, keptIDs)
		}
	}

	if persisted := loadLastDBMaintFromDB(db); persisted.IsZero() {
		t.Fatalf("expected %s to be persisted in kv", dbMaintLastRunKVKey)
	}

	// A restart inside the same low-peak window respects the persisted marker.
	st2, err := loadState(db)
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	spRestarted := &Super{s: srv, db: db, dir: dir, st: st2, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}}
	spRestarted.loadLastDBMaint()
	if started := spRestarted.maybeRunScheduledDBMaintenance(lowPeak.Add(30 * time.Minute)); started {
		spRestarted.waitDBMaintenance()
		t.Fatalf("restarted hub within low-peak window must skip duplicate maintenance")
	}
	if started := spRestarted.maybeRunNightlyDBMaintenance(lowPeak.Add(time.Hour)); started {
		spRestarted.waitDBMaintenance()
		t.Fatalf("restarted hub must respect persisted marker for nightly maintenance too")
	}
}

func TestDBMaintenancePruneVacuumWALAndHealth(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "herd.db")

	// Simulate a legacy database created without auto_vacuum.
	raw, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA auto_vacuum=NONE; CREATE TABLE legacy_seed(id INTEGER PRIMARY KEY); DROP TABLE legacy_seed;`); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	raw.Close()

	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	initHealth, err := readDBHealth(db, dbPath)
	if err != nil {
		t.Fatalf("readDBHealth init: %v", err)
	}
	if initHealth.JournalSizeLimit != dbJournalSizeLimitBytes {
		t.Fatalf("journal_size_limit = %d, want %d", initHealth.JournalSizeLimit, dbJournalSizeLimitBytes)
	}
	if initHealth.AutoVacuum != 0 {
		t.Fatalf("legacy seed DB expected auto_vacuum=0 before maintenance, got %d", initHealth.AutoVacuum)
	}

	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	srv := &Server{token: "maint-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}}
	srv.setSuper(sp)

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	old20d := now.Add(-20 * 24 * time.Hour)
	recent3d := now.Add(-3 * 24 * time.Hour)
	old45d := now.Add(-45 * 24 * time.Hour)

	sp.mu.Lock()
	for i := 1; i <= 50; i++ {
		e := &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Topic:  "DB Governance",
			Text:   fmt.Sprintf("Conserved entry #%02d with unique needle conservationtoken%02d", i, i),
			At:     old45d.Add(time.Duration(i) * time.Minute),
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	for i := 1; i <= 6; i++ {
		tid := fmt.Sprintf("thread:keep-%02d", i)
		sp.st.Threads[tid] = &Thread{ID: tid, Title: fmt.Sprintf("Keep Thread %d", i), LastAt: old45d}
	}
	for i := 1; i <= 4; i++ {
		wn := fmt.Sprintf("wk-keep-%02d", i)
		sp.st.Workers[wn] = &Worker{
			Name: wn, Kind: "claude", Task: fmt.Sprintf("Keep worker %d workerneedle%02d", i, i),
			Status: "done", Ended: true, CreatedAt: old45d, EndedAt: old45d, Thread: mainThread,
		}
	}
	for i := 1; i <= 10; i++ {
		lr := old45d.Add(time.Duration(i) * time.Minute)
		sp.st.Timers = append(sp.st.Timers, &Timer{
			ID: fmt.Sprintf("tm-stale-%02d", i), Spec: "at 2026-10-20 09:00", Thread: mainThread,
			Text: "old finished timer", NextRun: lr, LastRun: &lr, Enabled: false,
		})
	}
	for i := 1; i <= 3; i++ {
		lr := old45d
		sp.st.Timers = append(sp.st.Timers, &Timer{
			ID: fmt.Sprintf("tm-enabled-%02d", i), Spec: "daily 09:00", Thread: mainThread,
			Text: "active routine", NextRun: now.Add(time.Hour), LastRun: &lr, Enabled: true,
		})
	}
	for i := 1; i <= 3; i++ {
		lr := recent3d
		sp.st.Timers = append(sp.st.Timers, &Timer{
			ID: fmt.Sprintf("tm-recent-off-%02d", i), Spec: "at 2026-12-07 09:00", Thread: mainThread,
			Text: "recently stopped", NextRun: lr, LastRun: &lr, Enabled: false,
		})
	}
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	if _, err := db.Exec(`INSERT OR REPLACE INTO kv(k,v) VALUES('custom_guard_key','must-stay')`); err != nil {
		t.Fatal(err)
	}

	// 2,200 bulky expired terminal triggers, 15 recent terminal, 5 old queued.
	bulkyPayload := strings.Repeat("historical-trigger-payload-block-", 60)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	trigStmt, err := tx.Prepare(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2200; i++ {
		status := "delivered"
		if i%4 == 0 {
			status = "ignored"
		}
		at := old20d.Add(-time.Duration(i) * time.Minute)
		id := fmt.Sprintf("t-old-%04d", i)
		rawJSON := fmt.Sprintf(`{"id":%q,"source":"worker","thread":"chat:main","text":%q,"at":%q,"action":"respond","status":%q}`,
			id, bulkyPayload, at.Format(time.RFC3339), status)
		if _, err := trigStmt.Exec(id, i, at.Unix(), status, "worker", mainThread, rawJSON); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("t-recent-%02d", i)
		rawJSON := fmt.Sprintf(`{"id":%q,"source":"chat","thread":"chat:main","text":"recent","at":%q,"action":"respond","status":"delivered"}`,
			id, recent3d.Format(time.RFC3339))
		if _, err := trigStmt.Exec(id, 3000+i, recent3d.Unix(), "delivered", "chat", mainThread, rawJSON); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("t-queued-old-%02d", i)
		rawJSON := fmt.Sprintf(`{"id":%q,"source":"chat","thread":"chat:main","text":"still queued","at":%q,"action":"respond","status":"queued"}`,
			id, old20d.Format(time.RFC3339))
		if _, err := trigStmt.Exec(id, 4000+i, old20d.Unix(), "queued", "chat", mainThread, rawJSON); err != nil {
			t.Fatal(err)
		}
	}
	trigStmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Create dead pages and a WAL backlog.
	if _, err := db.Exec(`CREATE TABLE tmp_bloat(id INTEGER PRIMARY KEY, pad TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx2, _ := db.Begin()
	for i := 0; i < 400; i++ {
		_, _ = tx2.Exec(`INSERT INTO tmp_bloat(pad) VALUES(?)`, strings.Repeat("X", 3000))
	}
	_ = tx2.Commit()
	_, _ = db.Exec(`DROP TABLE tmp_bloat`)
	_, _ = walCheckpoint(db, "PASSIVE")
	for i := 0; i < 40; i++ {
		if err := upsertSearchDoc(db, searchDoc{
			DocID: fmt.Sprintf("entry:churn-%02d", i), Kind: searchKindEntry,
			Body: fmt.Sprintf("fts churn row %d %s", i, strings.Repeat("segment ", 20)), Hash: fmt.Sprintf("ch%d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 40; i++ {
		if _, err := deleteSearchDoc(db, fmt.Sprintf("entry:churn-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}

	before, err := sp.DBHealth()
	if err != nil {
		t.Fatalf("DBHealth before: %v", err)
	}
	if before.RowCounts["entries"] != 50 || before.RowCounts["triggers"] != 2220 || before.WALBytes == 0 {
		t.Fatalf("unexpected before health: %+v", before)
	}

	rep, err := sp.runDBMaintenance(now, defaultDBMaintenanceOpts())
	if err != nil {
		t.Fatalf("runDBMaintenance: %v", err)
	}

	if rep.DeletedTriggers != 2200 {
		t.Fatalf("DeletedTriggers = %d, want 2200", rep.DeletedTriggers)
	}
	if rep.DeletedTimers != 10 {
		t.Fatalf("DeletedTimers = %d, want 10", rep.DeletedTimers)
	}
	if !rep.FTSOptimized || !rep.WALCheckpointed || rep.VacuumAction != "vacuum" {
		t.Fatalf("unexpected maintenance flags: fts=%v wal=%v vacuum=%q", rep.FTSOptimized, rep.WALCheckpointed, rep.VacuumAction)
	}

	if rep.After.RowCounts["entries"] != 50 {
		t.Fatalf("entries not conserved: got %d want 50", rep.After.RowCounts["entries"])
	}
	if rep.After.RowCounts["threads"] != 6 {
		t.Fatalf("threads not conserved: got %d want 6", rep.After.RowCounts["threads"])
	}
	if rep.After.RowCounts["workers"] != 4 {
		t.Fatalf("workers not conserved: got %d want 4", rep.After.RowCounts["workers"])
	}
	var guardKV string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k='custom_guard_key'`).Scan(&guardKV); err != nil || guardKV != "must-stay" {
		t.Fatalf("kv not conserved: %q err=%v", guardKV, err)
	}
	if rep.After.RowCounts["triggers"] != 20 {
		t.Fatalf("remaining triggers = %d, want 20 (15 recent + 5 queued)", rep.After.RowCounts["triggers"])
	}
	if rep.After.RowCounts["timers"] != 6 {
		t.Fatalf("remaining timers = %d, want 6 (3 enabled + 3 recent disabled)", rep.After.RowCounts["timers"])
	}

	// A later flush must not resurrect pruned rows.
	sp.mu.Lock()
	sp.changed()
	sp.mu.Unlock()
	sp.flush()
	afterFlush, _ := sp.DBHealth()
	if afterFlush.RowCounts["timers"] != 6 {
		t.Fatalf("flush resurrected pruned timers: got %d want 6", afterFlush.RowCounts["timers"])
	}
	if afterFlush.RowCounts["triggers"] != 20 {
		t.Fatalf("flush resurrected pruned triggers: got %d want 20", afterFlush.RowCounts["triggers"])
	}

	if rep.After.AutoVacuum != 2 {
		t.Fatalf("auto_vacuum after maintenance = %d, want 2 (INCREMENTAL)", rep.After.AutoVacuum)
	}
	if rep.After.FragPct != 0 || rep.After.FreelistCount != 0 {
		t.Fatalf("expected zero fragmentation after VACUUM, got frag=%.2f%% free=%d", rep.After.FragPct, rep.After.FreelistCount)
	}
	if rep.After.DBBytes*2 >= rep.Before.DBBytes {
		t.Fatalf("expected >50%% DB shrinkage: before=%dB after=%dB", rep.Before.DBBytes, rep.After.DBBytes)
	}
	if rep.After.WALBytes != 0 {
		t.Fatalf("expected WAL truncated to 0 bytes, got %dB", rep.After.WALBytes)
	}

	if _, err := db.Exec(`INSERT INTO search_fts(search_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("search_fts integrity-check failed after maintenance: %v", err)
	}
	if res := spSearch(t, sp, "conservationtoken25"); res.Total != 1 {
		t.Fatalf("post-maintenance entry search regressed: %+v", res)
	}
	if res := spSearch(t, sp, "workerneedle03"); res.Total != 1 {
		t.Fatalf("post-maintenance worker search regressed: %+v", res)
	}

	t.Logf("maintenance BEFORE: %s", formatDBHealthSummary(rep.Before))
	t.Logf("maintenance AFTER:  %s (deleted triggers=%d timers=%d vacuum=%s dur=%s)",
		formatDBHealthSummary(rep.After), rep.DeletedTriggers, rep.DeletedTimers, rep.VacuumAction, rep.Duration)

	// Second run on an INCREMENTAL database with modest dead pages uses incremental_vacuum.
	if _, err := db.Exec(`CREATE TABLE inc_tmp(id INTEGER PRIMARY KEY, pad TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx3, _ := db.Begin()
	for i := 0; i < 30; i++ {
		_, _ = tx3.Exec(`INSERT INTO inc_tmp(pad) VALUES(?)`, strings.Repeat("Z", 1000))
	}
	_ = tx3.Commit()
	if _, err := db.Exec(`DELETE FROM inc_tmp WHERE id <= 6`); err != nil {
		t.Fatal(err)
	}
	rep2, err := sp.runDBMaintenance(now.Add(24*time.Hour), dbMaintenanceOpts{AllowFullVacuum: false})
	if err != nil {
		t.Fatalf("second maintenance (incremental): %v", err)
	}
	if rep2.Before.FreelistCount > 0 && rep2.VacuumAction != "incremental" {
		t.Fatalf("expected incremental vacuum with freelist=%d, got %q", rep2.Before.FreelistCount, rep2.VacuumAction)
	}
	if rep2.Before.FreelistCount > 0 && rep2.After.FreelistCount >= rep2.Before.FreelistCount {
		t.Fatalf("incremental vacuum did not reduce freelist: before=%d after=%d", rep2.Before.FreelistCount, rep2.After.FreelistCount)
	}
}

func spSearch(t *testing.T, sp *Super, query string) SearchResult {
	t.Helper()
	res, err := sp.SearchScoped(mainThread, query, 10, searchScopeAll, "")
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	return res
}
