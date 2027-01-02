package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUploadsGCR2P0HTTPDeleteSwitchBoolCombinations(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}

	now := time.Now()
	old := now.Add(-48 * time.Hour)
	orphan, _ := writeTimedUpload(t, dir, "20261201", "a10001-orphan.png", 256, old)

	srv := &Server{token: "r2-http-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	srv.setSuper(sp)
	srv.auths = newAuth(db, "r2-http-tok")
	handler := srv.Routes()

	doReq := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/super/uploads/gc", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer r2-http-tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Every combination without apply=true must stay strictly read-only dry-run.
	for _, body := range []string{
		``,
		`{}`,
		`{"apply":false}`,
		`{"dry_run":true}`,
		`{"apply":false,"dry_run":true}`,
		`{"apply":false,"dry_run":false}`,
		`{"dry_run":false}`,
	} {
		rec := doReq(body)
		if rec.Code != http.StatusOK {
			t.Fatalf("body=%q status=%d, want 200 (%s)", body, rec.Code, rec.Body.String())
		}
		var rep UploadsGCReport
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("body=%q decode: %v", body, err)
		}
		if !rep.DryRun {
			t.Fatalf("body=%q returned dry_run=false, must stay dry-run without apply=true", body)
		}
		assertFileExists(t, orphan, true)
	}

	// Conflicting apply=true + dry_run=true must return 400 and delete nothing.
	if rec := doReq(`{"apply":true,"dry_run":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("conflict status=%d, want 400", rec.Code)
	}
	assertFileExists(t, orphan, true)

	// Explicit apply=true (with dry_run=false) deletes the orphan.
	rec := doReq(`{"apply":true,"dry_run":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply+dry_run=false status=%d: %s", rec.Code, rec.Body.String())
	}
	var rep UploadsGCReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if rep.DryRun || rep.OrphanDeletedFiles != 1 {
		t.Fatalf("apply+dry_run=false rep=%+v, want dry_run=false orphan_deleted=1", rep)
	}
	assertFileExists(t, orphan, false)
}

func TestUploadsGCR2P0WhitelistChinesePunctuationAndBookmarkTitle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)

	fComma, _ := writeTimedUpload(t, dir, "20261201", "b11111-comma.png", 100, old)
	fPeriod, _ := writeTimedUpload(t, dir, "20261201", "b22222-period.png", 100, old)
	fParen, _ := writeTimedUpload(t, dir, "20261201", "b33333-paren.png", 100, old)
	fGlued, _ := writeTimedUpload(t, dir, "20261201", "b44444-glued.png", 100, old)
	fBmTitle, _ := writeTimedUpload(t, dir, "20261201", "b55555-bmtitle.png", 100, old)
	fSearchTitle, _ := writeTimedUpload(t, dir, "20261201", "b66666-srchtitle.png", 100, old)
	fHitPreview, _ := writeTimedUpload(t, dir, "20261201", "b77777-hitprev.png", 100, old)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("exec %s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-c1',1,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":"请看 %s，请核对"}`, fComma))
	mustExec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-c2',2,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":"附件是 %s。"}`, fPeriod))
	mustExec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-c3',3,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":"（%s）"}`, fParen))
	mustExec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-c4',4,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":"图：%s请核对"}`, fGlued))
	mustExec(`INSERT INTO bookmarks(id,title,content,created_at,updated_at) VALUES('bm-t',?,'plain body',100,100)`,
		fBmTitle)
	mustExec(`INSERT INTO search_docs(doc_id,kind,title,body,meta) VALUES('sd-t','memory',?,'body','{}')`,
		fSearchTitle)
	mustExec(`INSERT INTO ext_watch_hits(rule_id,msg_key,at,action,msg_preview) VALUES('r1','m1',100,'hit',?)`,
		fHitPreview)

	rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:    dir,
		DryRun:     true,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("RunUploadsGC: %v", err)
	}
	if rep.ReferencedFiles != 7 || rep.OrphanDeletedFiles != 0 {
		t.Fatalf("ref=%d orphan=%d, want ref=7 orphan=0", rep.ReferencedFiles, rep.OrphanDeletedFiles)
	}
}

func TestUploadsGCR2P0FlushFailureAbortsWithoutDeleting(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}

	now := time.Now()
	old := now.Add(-48 * time.Hour)
	target, _ := writeTimedUpload(t, dir, "20261201", "c11111-dirty.png", 256, old)

	sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "dirty ref "+target, "", "")
	sp.changed()
	sp.mu.Unlock()

	// Simulate an entries write failure during flush.
	if _, err := db.Exec(`CREATE TRIGGER fail_entries_write BEFORE INSERT ON entries BEGIN SELECT RAISE(ABORT, 'simulated flush error'); END`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	_, gcErr := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
		DryRun:     false,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if gcErr == nil {
		t.Fatalf("expected RunUploadsGC to fail when flush fails")
	}
	assertFileExists(t, target, true)
	if !loadLastUploadsGCFromDB(db).IsZero() {
		t.Fatalf("last_uploads_gc must not be recorded after failed flush")
	}

	// Scheduled async GC must also abort on flush failure without deleting or
	// recording last_uploads_gc.
	lowPeak := time.Date(2026, 12, 30, 3, 15, 0, 0, time.Local)
	if !sp.maybeRunScheduledUploadsGC(context.Background(), lowPeak) {
		t.Fatalf("expected scheduled GC goroutine to start")
	}
	if !sp.waitUploadsGCWithTimeout(5 * time.Second) {
		t.Fatalf("scheduled GC did not finish")
	}
	assertFileExists(t, target, true)
	if !loadLastUploadsGCFromDB(db).IsZero() {
		t.Fatalf("last_uploads_gc must not be recorded after scheduled flush failure")
	}
}

func TestUploadsGCR2P0LateCommittedReferenceSurvivesDuringGC(t *testing.T) {
	t.Run("db_commit_after_first_batch", func(t *testing.T) {
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("openDB: %v", err)
		}
		defer db.Close()
		st, err := loadState(db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}

		now := time.Now()
		sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}

		// 300 older orphans (72h old) + 1 target 48h old image (lands in final batch).
		for i := range 300 {
			writeTimedUpload(t, dir, "20261201", fmt.Sprintf("a%05d-orphan.png", i), 64, now.Add(-72*time.Hour))
		}
		target, _ := writeTimedUpload(t, dir, "20261202", "ffffff-target.png", 128, now.Add(-48*time.Hour))

		committed := false
		rep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
			DryRun:     false,
			Grace:      24 * time.Hour,
			DisableCap: true,
			Now:        now,
			beforeDeleteBatch: func(batchIdx int) {
				if batchIdx == 1 && !committed {
					committed = true
					if _, execErr := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('late-e1',999,100,'chat:main',?)`,
						fmt.Sprintf(`{"text":"reused %s"}`, target)); execErr != nil {
						t.Errorf("late insert entry: %v", execErr)
					}
				}
			},
		})
		if err != nil {
			t.Fatalf("RunUploadsGC: %v", err)
		}
		if !committed {
			t.Fatalf("expected beforeDeleteBatch hook to fire")
		}
		if rep.OrphanDeletedFiles != 300 {
			t.Fatalf("OrphanDeletedFiles = %d, want 300 (target must survive)", rep.OrphanDeletedFiles)
		}
		assertFileExists(t, target, true)
	})

	t.Run("in_memory_dirty_ref_after_first_batch", func(t *testing.T) {
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("openDB: %v", err)
		}
		defer db.Close()
		st, err := loadState(db)
		if err != nil {
			t.Fatalf("loadState: %v", err)
		}

		now := time.Now()
		sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}

		for i := range 40 {
			writeTimedUpload(t, dir, "20261201", fmt.Sprintf("b%05d-orphan.png", i), 64, now.Add(-72*time.Hour))
		}
		target, _ := writeTimedUpload(t, dir, "20261202", "eeeee1-memtarget.png", 128, now.Add(-48*time.Hour))

		added := false
		rep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
			DryRun:     false,
			Grace:      24 * time.Hour,
			DisableCap: true,
			Now:        now,
			beforeDeleteBatch: func(batchIdx int) {
				if batchIdx == 1 && !added {
					added = true
					sp.mu.Lock()
					sp.addEntryLocked("user", mainThread, "in-mem ref "+target, "", "")
					sp.changed()
					sp.mu.Unlock()
				}
			},
		})
		if err != nil {
			t.Fatalf("RunUploadsGC: %v", err)
		}
		if !added {
			t.Fatalf("expected beforeDeleteBatch hook to fire")
		}
		if rep.OrphanDeletedFiles != 40 {
			t.Fatalf("OrphanDeletedFiles = %d, want 40", rep.OrphanDeletedFiles)
		}
		assertFileExists(t, target, true)
	})
}

func TestUploadsGCR2P0ConcurrentOrphanRemovalNoCapOverEvictionAndCrossProcessLock(t *testing.T) {
	t.Run("concurrent_orphan_removal_no_over_evict", func(t *testing.T) {
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("openDB: %v", err)
		}
		defer db.Close()

		now := time.Now()
		old := now.Add(-48 * time.Hour)
		orphan, _ := writeTimedUpload(t, dir, "20261201", "a10001-orphan.png", 100, old)
		refFile, _ := writeTimedUpload(t, dir, "20261201", "b10002-ref.png", 100, old)
		if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-cap',1,100,'chat:main',?)`,
			fmt.Sprintf(`{"text":%q}`, refFile)); err != nil {
			t.Fatalf("insert ref: %v", err)
		}

		removedExternally := false
		rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
			DataDir:  dir,
			DryRun:   false,
			Grace:    24 * time.Hour,
			MaxBytes: 100,
			Now:      now,
			beforeDeleteBatch: func(batchIdx int) {
				if batchIdx == 0 && !removedExternally {
					removedExternally = true
					if rmErr := os.Remove(orphan); rmErr != nil {
						t.Errorf("concurrent remove orphan: %v", rmErr)
					}
				}
			},
		})
		if err != nil {
			t.Fatalf("RunUploadsGC: %v", err)
		}
		if !removedExternally {
			t.Fatalf("expected concurrent removal hook to run")
		}
		if rep.CapacityEvictedFiles != 0 {
			t.Fatalf("CapacityEvictedFiles = %d, want 0 (actual disk size already <= 100B)", rep.CapacityEvictedFiles)
		}
		if rep.AfterFiles != 1 || rep.AfterBytes != 100 {
			t.Fatalf("after = %d/%dB, want 1/100B", rep.AfterFiles, rep.AfterBytes)
		}
		assertFileExists(t, refFile, true)
	})

	t.Run("cross_process_flock_blocks_local_cli", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("DUOMU_HOME", dir)
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatalf("openDB: %v", err)
		}
		defer db.Close()

		old := time.Now().Add(-48 * time.Hour)
		orphan, _ := writeTimedUpload(t, dir, "20261201", "c10001-lock.png", 100, old)

		unlock, err := acquireUploadsGCFileLock(dir)
		if err != nil {
			t.Fatalf("acquireUploadsGCFileLock: %v", err)
		}
		defer unlock()

		// Non-dry-run RunUploadsGC and --local --apply must fail with errUploadsGCRunning.
		if _, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: dir, DryRun: false}); !errors.Is(err, errUploadsGCRunning) {
			t.Fatalf("apply under lock err = %v, want errUploadsGCRunning", err)
		}
		if err := cliUploadsGC([]string{"--local", "--apply"}); !errors.Is(err, errUploadsGCRunning) {
			t.Fatalf("cli --local --apply under lock err = %v, want errUploadsGCRunning", err)
		}
		assertFileExists(t, orphan, true)

		// Dry-run remains unaffected (zero lock-file mutation).
		if rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: dir, DryRun: true}); err != nil || rep.OrphanDeletedFiles != 1 {
			t.Fatalf("dry-run under lock = %+v, %v", rep, err)
		}
	})
}

func TestUploadsGCR2P1DryRunZeroDBWritesAndIncludesDirtyMemory(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}

	now := time.Now()
	old := now.Add(-48 * time.Hour)
	target, _ := writeTimedUpload(t, dir, "20261201", "d11111-dirty-dry.png", 256, old)

	sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "unflushed ref "+target, "", "")
	sp.changed()
	sp.mu.Unlock()

	rep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
		DryRun:     true,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("dry-run RunUploadsGC: %v", err)
	}
	if rep.ReferencedFiles != 1 || rep.OrphanDeletedFiles != 0 {
		t.Fatalf("dry-run rep: ref=%d orphan=%d, want 1/0", rep.ReferencedFiles, rep.OrphanDeletedFiles)
	}
	var persisted int
	if err := db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&persisted); err != nil {
		t.Fatalf("count entries: %v", err)
	}
	if persisted != 0 {
		t.Fatalf("dry-run persisted %d dirty entries to herd.db, want 0 (zero DB writes)", persisted)
	}
	sp.mu.Lock()
	stillDirty := sp.dirty
	sp.mu.Unlock()
	if !stillDirty {
		t.Fatalf("dry-run cleared sp.dirty, want true")
	}
	assertFileExists(t, target, true)
}

func TestUploadsGCR2P1HeadFileUploadExistsEndpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()
	st, err := loadState(db)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}

	now := time.Now()
	up, _ := writeTimedUpload(t, dir, "20261229", "f11111-check.png", 128, now)

	srv := &Server{token: "head-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	srv.setSuper(sp)
	srv.auths = newAuth(db, "head-tok")
	handler := srv.Routes()

	headReq := func(p string) *httptest.ResponseRecorder {
		u := "/api/file?uploads=1&path=" + url.QueryEscape(p)
		req := httptest.NewRequest(http.MethodHead, u, nil)
		req.Header.Set("Authorization", "Bearer head-tok")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := headReq(up)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD existing upload status=%d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD response must have empty body, got %d bytes", rec.Body.Len())
	}

	if err := os.Remove(up); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rec2 := headReq(up)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("HEAD deleted upload status=%d, want 404", rec2.Code)
	}
}
