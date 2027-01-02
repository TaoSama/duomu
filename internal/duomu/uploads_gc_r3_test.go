package duomu

import (
	"context"
	"database/sql"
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

// TestUploadsGCR3P0WhitelistReadableEncodedAndCleanedPaths reproduces R2 #1:
// readable /api/file URLs containing dot-segments (uploads/./...),
// percent-encoded 'uploads' (%75ploads/...), and valid JSON \u002f / \u0075
// escapes must all be recognized as referenced and never deleted.
func TestUploadsGCR3P0WhitelistReadableEncodedAndCleanedPaths(t *testing.T) {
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

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)

	fDot, relDot := writeTimedUpload(t, dir, "20261201", "r30001-dot.png", 100, old)
	fEnc, _ := writeTimedUpload(t, dir, "20261201", "r30002-enc.png", 100, old)
	_, relJSON := writeTimedUpload(t, dir, "20261201", "r30003-json.png", 100, old)
	_, relJSONU := writeTimedUpload(t, dir, "20261201", "r30004-jsonu.png", 100, old)

	// Verify the first two paths are actually readable via HEAD /api/file?uploads=1.
	srv := &Server{token: "r3-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	srv.setSuper(sp)
	srv.auths = newAuth(db, "r3-tok")
	handler := srv.Routes()

	dotRawPath := filepath.ToSlash(filepath.Join(dir, "uploads")) + "/./" + relDot
	encFullPath := strings.Replace(filepath.ToSlash(fEnc), "/uploads/", "/%75ploads/", 1)
	encURLParam := strings.Replace(url.QueryEscape(filepath.ToSlash(fEnc)), "uploads", "%75ploads", 1)

	for name, rawURL := range map[string]string{
		"dot_segment": "/api/file?uploads=1&path=" + url.QueryEscape(dotRawPath),
		"pct_uploads": "/api/file?uploads=1&path=" + encURLParam,
	} {
		req := httptest.NewRequest(http.MethodHead, rawURL, nil)
		req.Header.Set("Authorization", "Bearer r3-tok")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("readFile HEAD %s (%s) = %d, want 200", name, rawURL, rec.Code)
		}
	}

	mustExec := func(id string, n int, data string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,100,'chat:main',?)`, id, n, data); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	// 1. Readable URL with uploads/./20261201/...
	mustExec("e-dot", 1, fmt.Sprintf(`{"text":"link /api/file?uploads=1&path=%s"}`, url.QueryEscape(dotRawPath)))
	// 2. Readable URL with full percent-encoded path whose 'u' in uploads is %75
	mustExec("e-enc", 2, fmt.Sprintf(`{"text":"link /api/file?uploads=1&path=%s"}`, encURLParam))
	// 3. Valid JSON with \u002f slash escapes
	mustExec("e-json", 3, fmt.Sprintf(`{"text":"path %s\u002fuploads\u002f%s"}`,
		strings.ReplaceAll(filepath.ToSlash(dir), "/", `\u002f`),
		strings.ReplaceAll(relJSON, "/", `\u002f`)))
	// 4. Valid JSON with \u0075 (u) + \u002f (/) escapes
	mustExec("e-jsonu", 4, fmt.Sprintf(`{"text":"path \u002f\u0075ploads\u002f%s"}`,
		strings.ReplaceAll(relJSONU, "/", `\u002f`)))
	_ = encFullPath

	rep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
		DryRun:     false,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("RunUploadsGC: %v", err)
	}
	if rep.ScannedFiles != 4 || rep.ReferencedFiles != 4 || rep.OrphanDeletedFiles != 0 || rep.AfterFiles != 4 {
		t.Fatalf("unexpected report: scanned=%d ref=%d orphan_del=%d after=%d (want 4/4/0/4)",
			rep.ScannedFiles, rep.ReferencedFiles, rep.OrphanDeletedFiles, rep.AfterFiles)
	}
	assertFileExists(t, fDot, true)
	assertFileExists(t, fEnc, true)
}

// TestUploadsGCR3P0LocalApplyRefusesLiveHubWithDirtyRefs reproduces R2 #2:
// offline/local RunUploadsGC(DryRun=false) and CLI `--local --apply` must refuse
// to run while a live Hub (Super) owns dataDir, preventing deletion of unflushed
// in-memory references; once the Hub shuts down/flushes, offline apply succeeds.
func TestUploadsGCR3P0LocalApplyRefusesLiveHubWithDirtyRefs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)

	srv := &Server{home: dir, herdr: newHerdr("", "hub-test", dir)}
	sp, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("newSuper: %v", err)
	}
	defer func() {
		sp.releaseHubLiveLock()
		_ = sp.db.Close()
	}()
	srv.setSuper(sp)

	now := time.Now()
	old := now.Add(-48 * time.Hour)
	dirtyImg, _ := writeTimedUpload(t, dir, "20261201", "r31001-dirty.png", 128, old)
	orphanImg, _ := writeTimedUpload(t, dir, "20261201", "r31002-orphan.png", 128, old)

	// Add an unflushed in-memory dirty reference in the live Hub.
	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "unflushed dirty ref "+dirtyImg, "", "")
	sp.changed()
	sp.mu.Unlock()

	// Offline/local RunUploadsGC(DryRun=false) must refuse while live Hub is active.
	_, err = RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:    dir,
		DryRun:     false,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if !errors.Is(err, errUploadsGCHubActive) {
		t.Fatalf("offline RunUploadsGC while hub live: err=%v, want errUploadsGCHubActive", err)
	}
	assertFileExists(t, dirtyImg, true)
	assertFileExists(t, orphanImg, true)

	// CLI `--local --apply` must also refuse while live Hub is active.
	if cliErr := cliUploadsGC([]string{"--local", "--apply", "--grace", "24h", "--max-bytes", "0"}); !errors.Is(cliErr, errUploadsGCHubActive) {
		t.Fatalf("cli --local --apply while hub live: err=%v, want errUploadsGCHubActive", cliErr)
	}
	assertFileExists(t, dirtyImg, true)

	// Hub-side dry-run sees the in-memory dirty ref.
	dryRep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
		DryRun:     true,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("hub dry-run: %v", err)
	}
	if dryRep.ReferencedFiles != 1 || dryRep.OrphanDeletedFiles != 1 {
		t.Fatalf("hub dry-run ref=%d orphan=%d, want 1/1", dryRep.ReferencedFiles, dryRep.OrphanDeletedFiles)
	}

	// After Hub flushes and shuts down cleanly, offline apply is allowed and
	// deletes only the true orphan while preserving the flushed dirtyImg.
	sp.FlushForShutdown()
	offRep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:    dir,
		DryRun:     false,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("offline RunUploadsGC after shutdown: %v", err)
	}
	if offRep.ReferencedFiles != 1 || offRep.OrphanDeletedFiles != 1 {
		t.Fatalf("offline apply after shutdown ref=%d orphan=%d, want 1/1", offRep.ReferencedFiles, offRep.OrphanDeletedFiles)
	}
	assertFileExists(t, dirtyImg, true)
	assertFileExists(t, orphanImg, false)
}

// TestUploadsGCR3P0Phase2NewReferencedCandidateEvictsOldestByMtime reproduces
// R2 #3: a referenced file with preserved older mtime (36h) added before the
// Phase 2 capacity walk must not be treated as an orphan ahead of an older 48h
// referenced file; Phase 2 must re-verify unknown candidates and evict 48h first.
func TestUploadsGCR3P0Phase2NewReferencedCandidateEvictsOldestByMtime(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	img48h, _ := writeTimedUpload(t, dir, "20261201", "a48000-older.png", 100, now.Add(-48*time.Hour))
	if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-48h',1,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":%q}`, img48h)); err != nil {
		t.Fatalf("insert 48h ref: %v", err)
	}

	var img36h string
	rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:  dir,
		DryRun:   false,
		Grace:    24 * time.Hour,
		MaxBytes: 100,
		Now:      now,
		beforeCapacityWalk: func() {
			img36h, _ = writeTimedUpload(t, dir, "20261202", "b36000-newer.png", 100, now.Add(-36*time.Hour))
			if _, execErr := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-36h',2,200,'chat:main',?)`,
				fmt.Sprintf(`{"text":%q}`, img36h)); execErr != nil {
				t.Errorf("insert 36h ref: %v", execErr)
			}
		},
	})
	if err != nil {
		t.Fatalf("RunUploadsGC: %v", err)
	}
	if rep.CapacityEvictedFiles != 1 {
		t.Fatalf("CapacityEvictedFiles=%d, want 1", rep.CapacityEvictedFiles)
	}
	assertFileExists(t, img48h, false)
	assertFileExists(t, img36h, true)
}

// TestUploadsGCR3P1MissingOnDiskHerdDBFailsFastWithoutDeadlock reproduces R2 #6:
// when a live Hub's on-disk herd.db is renamed/missing, RunUploadsGC must abort
// immediately (fail-closed) without falling back to single-conn sp.db and
// self-deadlocking under sp.mu + BEGIN IMMEDIATE. Also verifies pure :memory:
// single-conn fallback never self-deadlocks.
func TestUploadsGCR3P1MissingOnDiskHerdDBFailsFastWithoutDeadlock(t *testing.T) {
	t.Run("renamed_herd_db_fails_closed_fast", func(t *testing.T) {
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

		now := time.Now()
		orphan, _ := writeTimedUpload(t, dir, "20261201", "r36001-orphan.png", 128, now.Add(-48*time.Hour))
		sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}

		// Move herd.db away while Hub still holds open sp.db handle.
		if err := os.Rename(dbPath, dbPath+".moved"); err != nil {
			t.Fatalf("rename herd.db: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, gcErr := sp.RunUploadsGC(ctx, UploadsGCOpts{
			DryRun:     false,
			Grace:      24 * time.Hour,
			DisableCap: true,
			Now:        now,
		})
		elapsed := time.Since(start)
		if gcErr == nil {
			t.Fatalf("expected fail-closed error when herd.db is missing on disk")
		}
		if errors.Is(gcErr, context.DeadlineExceeded) {
			t.Fatalf("RunUploadsGC deadlocked until context timeout (%v): %v", elapsed, gcErr)
		}
		if elapsed > 300*time.Millisecond {
			t.Fatalf("RunUploadsGC took too long (%v) on missing herd.db: %v", elapsed, gcErr)
		}
		assertFileExists(t, orphan, true)
	})

	t.Run("pure_in_memory_db_single_conn_no_deadlock", func(t *testing.T) {
		dir := t.TempDir()
		memDB, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatalf("open memory sqlite: %v", err)
		}
		defer memDB.Close()
		memDB.SetMaxOpenConns(1)
		if _, err := memDB.Exec(`CREATE TABLE entries(id TEXT PRIMARY KEY, data TEXT); CREATE TABLE triggers(id TEXT PRIMARY KEY, data TEXT);`); err != nil {
			t.Fatalf("create tables: %v", err)
		}

		now := time.Now()
		keep, _ := writeTimedUpload(t, dir, "20261201", "m10001-keep.png", 100, now.Add(-48*time.Hour))
		orphan, _ := writeTimedUpload(t, dir, "20261201", "m10002-orphan.png", 100, now.Add(-48*time.Hour))
		if _, err := memDB.Exec(`INSERT INTO entries(id,data) VALUES('e1',?)`, fmt.Sprintf(`{"text":%q}`, keep)); err != nil {
			t.Fatalf("insert entry: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		rep, err := RunUploadsGC(ctx, UploadsGCOpts{
			DataDir:    dir,
			DB:         memDB,
			DryRun:     false,
			Grace:      24 * time.Hour,
			DisableCap: true,
			Now:        now,
		})
		if err != nil {
			t.Fatalf("in-memory single-conn RunUploadsGC: %v", err)
		}
		if rep.ReferencedFiles != 1 || rep.OrphanDeletedFiles != 1 {
			t.Fatalf("in-memory rep ref=%d orphan=%d, want 1/1", rep.ReferencedFiles, rep.OrphanDeletedFiles)
		}
		assertFileExists(t, keep, true)
		assertFileExists(t, orphan, false)
	})
}

// TestUploadsGCR3P1NormalHeadPreservesMetadataAndUploadsProbeFastPath reproduces
// R2 #5: HEAD /api/file without uploads=1 must preserve X-File-Version and
// X-File-Kind headers, while HEAD /api/file?uploads=1&path=... remains a fast
// existence probe.
func TestUploadsGCR3P1NormalHeadPreservesMetadataAndUploadsProbeFastPath(t *testing.T) {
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

	notePath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notePath, []byte("hello world\n"), 0o600); err != nil {
		t.Fatalf("write notes.txt: %v", err)
	}
	upPath, _ := writeTimedUpload(t, dir, "20261229", "f22222-probe.png", 128, time.Now())

	srv := &Server{token: "r3-head", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}}
	srv.setSuper(sp)
	srv.auths = newAuth(db, "r3-head")
	handler := srv.Routes()

	do := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		req.Header.Set("Authorization", "Bearer r3-head")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	getRec := do(http.MethodGet, "/api/file?path=~/notes.txt")
	headRec := do(http.MethodHead, "/api/file?path=~/notes.txt")
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD notes.txt status=%d len=%d", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("X-File-Kind") != "text" {
		t.Fatalf("HEAD notes.txt X-File-Kind=%q, want text", headRec.Header().Get("X-File-Kind"))
	}
	if v := headRec.Header().Get("X-File-Version"); v == "" || v != getRec.Header().Get("X-File-Version") {
		t.Fatalf("HEAD notes.txt X-File-Version=%q, want %q", v, getRec.Header().Get("X-File-Version"))
	}

	probeRec := do(http.MethodHead, "/api/file?uploads=1&path="+url.QueryEscape(upPath))
	if probeRec.Code != http.StatusOK || probeRec.Body.Len() != 0 || probeRec.Header().Get("X-File-Size") != "128" {
		t.Fatalf("HEAD uploads=1 probe: status=%d len=%d size=%q", probeRec.Code, probeRec.Body.Len(), probeRec.Header().Get("X-File-Size"))
	}
}
