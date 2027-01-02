package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func writeTimedUpload(t *testing.T, dataDir, day, name string, size int, modTime time.Time) (absPath, relPath string) {
	t.Helper()
	dir := filepath.Join(dataDir, "uploads", day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	absPath = filepath.Join(dir, name)
	payload := bytes.Repeat([]byte("x"), size)
	if err := os.WriteFile(absPath, payload, 0o600); err != nil {
		t.Fatalf("write %s: %v", absPath, err)
	}
	if err := os.Chtimes(absPath, modTime, modTime); err != nil {
		t.Fatalf("chtimes %s: %v", absPath, err)
	}
	return absPath, day + "/" + name
}

func assertFileExists(t *testing.T, p string, want bool) {
	t.Helper()
	_, err := os.Lstat(p)
	exists := err == nil
	if exists != want {
		t.Fatalf("file %s exists=%v, want %v (err=%v)", p, exists, want, err)
	}
}

func TestUploadsGCParseByteSize(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"0", 0, true},
		{"1024", 1024, true},
		{"1024B", 1024, true},
		{"512KiB", 512 << 10, true},
		{"10MB", 10_000_000, true},
		{"2GiB", 2 << 30, true},
		{"2G", 2 << 30, true},
		{"1.5GiB", int64(1.5 * float64(1<<30)), true},
		{"-1", 0, false},
		{"", 0, false},
		{"abc", 0, false},
		{"999999999TiB", 0, false},
	}
	for _, tc := range cases {
		got, err := parseUploadsByteSize(tc.in)
		if tc.ok && err != nil {
			t.Fatalf("parseUploadsByteSize(%q) unexpected err: %v", tc.in, err)
		}
		if !tc.ok && err == nil {
			t.Fatalf("parseUploadsByteSize(%q) = %d, want error", tc.in, got)
		}
		if tc.ok && got != tc.want {
			t.Fatalf("parseUploadsByteSize(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestUploadsGCWhitelistProtectsAllTablesAndEncodings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	old48h := now.Add(-48 * time.Hour)
	recent2h := now.Add(-2 * time.Hour)
	future5m := now.Add(5 * time.Minute)

	// Referenced files across all primary tables and path encodings.
	refEntry, _ := writeTimedUpload(t, dir, "20261201", "a11111-entry.png", 100, old48h)
	refTrigger, _ := writeTimedUpload(t, dir, "20261201", "a22222-trig.jpg", 120, old48h)
	refWorker, _ := writeTimedUpload(t, dir, "20261201", "a33333-worker.pdf", 130, old48h)
	refOutbox, _ := writeTimedUpload(t, dir, "20261201", "a44444-outbox.png", 140, old48h)
	refDraft, _ := writeTimedUpload(t, dir, "20261201", "a55555-draft.png", 150, old48h)
	refBatch, _ := writeTimedUpload(t, dir, "20261201", "a66666-batch.jpg", 160, old48h)
	refBookmark, _ := writeTimedUpload(t, dir, "20261201", "a77777-截图.png", 170, old48h)
	refKV, _ := writeTimedUpload(t, dir, "20261201", "a88888-kv.png", 180, old48h)
	refSearchDoc, _ := writeTimedUpload(t, dir, "20261201", "a99999-mem.png", 190, old48h)
	refExtMsg, _ := writeTimedUpload(t, dir, "20261201", "aaaaaa-extmsg.png", 200, old48h)
	refFollowup, _ := writeTimedUpload(t, dir, "20261201", "bbbbbb-follow.png", 210, old48h)
	refWBAsk, _ := writeTimedUpload(t, dir, "20261201", "cccccc-wb.png", 220, old48h)

	// Unreferenced orphans (>24h) in a date dir that should become empty & pruned.
	orphan1, orphan1Rel := writeTimedUpload(t, dir, "20261126", "dead01-7712000000000000001.png", 500, old48h)
	orphan2, orphan2Rel := writeTimedUpload(t, dir, "20261126", "dead02-7712000000000000002.png", 700, old48h)

	// Grace-protected 0-ref files (<24h and future mtime).
	graceRecent, _ := writeTimedUpload(t, dir, "20261229", "f11111-recent.png", 300, recent2h)
	graceFuture, _ := writeTimedUpload(t, dir, "20261229", "f22222-future.png", 350, future5m)

	// Hidden rsync partial file & symlink pointing outside uploads/ (must never be touched).
	partialDir := filepath.Join(dir, "uploads", ".rsync-partial")
	if err := os.MkdirAll(partialDir, 0o700); err != nil {
		t.Fatalf("mkdir partial: %v", err)
	}
	partialFile := filepath.Join(partialDir, "in-progress.png")
	if err := os.WriteFile(partialFile, []byte("partial"), 0o600); err != nil {
		t.Fatalf("write partial: %v", err)
	}
	_ = os.Chtimes(partialFile, old48h, old48h)

	externalTarget := filepath.Join(dir, "outside-secret.txt")
	if err := os.WriteFile(externalTarget, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write external: %v", err)
	}
	symPath := filepath.Join(dir, "uploads", "20261201", "sym-link.png")
	if err := os.Symlink(externalTarget, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Populate DB references using various real-world formats.
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("exec %s: %v", q, err)
		}
	}
	mustExec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e1',1,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":"see %s.\nnext"}`, refEntry))
	mustExec(`INSERT INTO triggers(id,n,at,status,source,thread,data) VALUES('t1',2,100,'queued','ext:larkx','ext:c1',?)`,
		fmt.Sprintf(`{"lark_images":[%q]}`, refTrigger))
	mustExec(`INSERT INTO workers(name,created_at,data) VALUES('w1',100,?)`,
		`{"prompt":"Read(~/.collie/uploads/20261201/a33333-worker.pdf)"}`)
	mustExec(`INSERT INTO ext_outbox(ref,conv,at,state,data) VALUES('o1','c1',100,'pending',?)`,
		fmt.Sprintf(`{"files":[{"path":%q}]}`, refOutbox))
	mustExec(`INSERT INTO inbox_drafts(id,created_at,status,receipt,data) VALUES('d1',100,'pending','',?)`,
		fmt.Sprintf(`{"files":[%q]}`, refDraft))
	mustExec(`INSERT INTO ext_watch_batch_items(batch_id,rule_id,msg_key,event_json) VALUES('b1','r1','m1',?)`,
		fmt.Sprintf(`{"images":[%q]}`, refBatch))
	// URL-encoded UTF-8 Chinese filename inside markdown link.
	mustExec(`INSERT INTO bookmarks(id,title,content,created_at,updated_at) VALUES('bm1','t',?,100,100)`,
		`![shot](/api/file?path=%2Froot%2F.duomu%2Fuploads%2F20261201%2Fa77777-%E6%88%AA%E5%9B%BE.png&download=1)`)
	mustExec(`INSERT INTO kv(k,v) VALUES('saved_prompts',?)`,
		`["/old-host/.duomu/uploads/20261201/a88888-kv.png"]`)
	mustExec(`INSERT INTO search_docs(doc_id,kind,body,meta) VALUES('doc1','memory',?,?)`,
		`ref /root/.duomu/uploads/20261201/a99999-mem.png`, `{}`)
	mustExec(`INSERT INTO ext_msgs(conv,id,at,data) VALUES('c1','m1',100,?)`,
		`{"text":"\/root\/.duomu\/uploads\/20261201\/aaaaaa-extmsg.png"}`)
	mustExec(`INSERT INTO task_followups(path,data) VALUES('/tmp/f1',?)`,
		fmt.Sprintf(`{"note":%q}`, refFollowup))
	mustExec(`INSERT INTO wb_asks(id,owner,client_id,trigger_id,reply_ref,question,module_title,summary) VALUES('a1',X'01','c1','t9','r9',?,'m','')`,
		"check "+refWBAsk)

	// 1. Dry-run estimates accurately and touches zero files.
	dryRep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:     dir,
		DryRun:      true,
		Grace:       24 * time.Hour,
		MaxBytes:    2 << 30,
		Now:         now,
		Reason:      "test-dry",
		SampleLimit: 10,
	})
	if err != nil {
		t.Fatalf("dry-run RunUploadsGC: %v", err)
	}
	if !dryRep.DryRun {
		t.Fatalf("expected DryRun=true")
	}
	if dryRep.ScannedFiles != 16 {
		t.Fatalf("ScannedFiles = %d, want 16", dryRep.ScannedFiles)
	}
	if dryRep.ReferencedFiles != 12 {
		t.Fatalf("ReferencedFiles = %d, want 12", dryRep.ReferencedFiles)
	}
	if dryRep.GraceProtectedFiles != 2 {
		t.Fatalf("GraceProtectedFiles = %d, want 2", dryRep.GraceProtectedFiles)
	}
	if dryRep.OrphanDeletedFiles != 2 || dryRep.OrphanDeletedBytes != 1200 {
		t.Fatalf("dry-run orphan = %d/%dB, want 2/1200B", dryRep.OrphanDeletedFiles, dryRep.OrphanDeletedBytes)
	}
	if dryRep.CapacityEvictedFiles != 0 {
		t.Fatalf("dry-run CapacityEvictedFiles = %d, want 0", dryRep.CapacityEvictedFiles)
	}
	if len(dryRep.OrphanSamples) != 2 || dryRep.OrphanSamples[0] != orphan1Rel || dryRep.OrphanSamples[1] != orphan2Rel {
		t.Fatalf("OrphanSamples = %v, want [%s %s]", dryRep.OrphanSamples, orphan1Rel, orphan2Rel)
	}
	assertFileExists(t, orphan1, true)
	assertFileExists(t, orphan2, true)

	// 2. Apply deletes ONLY the 2 old 0-ref orphans and removes their empty date dir.
	rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:  dir,
		DryRun:   false,
		Grace:    24 * time.Hour,
		MaxBytes: 2 << 30,
		Now:      now,
		Reason:   "test-apply",
	})
	if err != nil {
		t.Fatalf("apply RunUploadsGC: %v", err)
	}
	if rep.OrphanDeletedFiles != 2 || rep.OrphanDeletedBytes != 1200 {
		t.Fatalf("apply orphan = %d/%dB, want 2/1200B", rep.OrphanDeletedFiles, rep.OrphanDeletedBytes)
	}
	if rep.RemovedEmptyDirs != 1 {
		t.Fatalf("RemovedEmptyDirs = %d, want 1 (20261126)", rep.RemovedEmptyDirs)
	}
	if rep.AfterFiles != 14 {
		t.Fatalf("AfterFiles = %d, want 14", rep.AfterFiles)
	}
	assertFileExists(t, orphan1, false)
	assertFileExists(t, orphan2, false)
	assertFileExists(t, filepath.Join(dir, "uploads", "20261126"), false)

	// Every referenced file, grace-protected file, hidden file, and symlink must survive.
	for _, keep := range []string{
		refEntry, refTrigger, refWorker, refOutbox, refDraft, refBatch,
		refBookmark, refKV, refSearchDoc, refExtMsg, refFollowup, refWBAsk,
		graceRecent, graceFuture, partialFile, symPath, externalTarget,
	} {
		assertFileExists(t, keep, true)
	}
}

func TestUploadsGCCapacityFallbackByMtimeAndGrace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)

	orphanOld, _ := writeTimedUpload(t, dir, "20261201", "000001-orphan.png", 500, now.Add(-100*time.Hour))
	refOldest, _ := writeTimedUpload(t, dir, "20261202", "000002-ref-oldest.png", 400, now.Add(-72*time.Hour))
	refMiddle, _ := writeTimedUpload(t, dir, "20261203", "000003-ref-mid.png", 400, now.Add(-48*time.Hour))
	refNewest, _ := writeTimedUpload(t, dir, "20261204", "000004-ref-new.png", 400, now.Add(-36*time.Hour))
	graceFresh, _ := writeTimedUpload(t, dir, "20261229", "000005-fresh.png", 300, now.Add(-1*time.Hour))

	for i, p := range []string{refOldest, refMiddle, refNewest} {
		if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,100,'chat:main',?)`,
			fmt.Sprintf("e%d", i), i+1, fmt.Sprintf(`{"text":%q}`, p)); err != nil {
			t.Fatalf("insert entry: %v", err)
		}
	}

	// DisableCap=true must skip Phase 2 even when remaining > MaxBytes.
	noCapDry, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:    dir,
		DryRun:     true,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("DisableCap dry-run: %v", err)
	}
	if noCapDry.OrphanDeletedFiles != 1 || noCapDry.CapacityEvictedFiles != 0 {
		t.Fatalf("DisableCap dry-run: orphan=%d cap=%d, want 1/0", noCapDry.OrphanDeletedFiles, noCapDry.CapacityEvictedFiles)
	}

	// Cap = 800B: total=2000B -> orphan(500B) removed -> remaining 1500B > 800B ->
	// evicts refOldest(400B -> 1100B) and refMiddle(400B -> 700B <= 800B),
	// keeping refNewest(400B) and graceFresh(300B).
	rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:  dir,
		DryRun:   false,
		Grace:    24 * time.Hour,
		MaxBytes: 800,
		Now:      now,
	})
	if err != nil {
		t.Fatalf("capacity apply: %v", err)
	}
	if rep.OrphanDeletedFiles != 1 || rep.OrphanDeletedBytes != 500 {
		t.Fatalf("orphan = %d/%dB, want 1/500B", rep.OrphanDeletedFiles, rep.OrphanDeletedBytes)
	}
	if rep.CapacityEvictedFiles != 2 || rep.CapacityEvictedBytes != 800 {
		t.Fatalf("capacity = %d/%dB, want 2/800B", rep.CapacityEvictedFiles, rep.CapacityEvictedBytes)
	}
	if rep.AfterFiles != 2 || rep.AfterBytes != 700 || rep.OverCapDueToGrace {
		t.Fatalf("after = %d/%dB overCap=%v, want 2/700B false", rep.AfterFiles, rep.AfterBytes, rep.OverCapDueToGrace)
	}
	assertFileExists(t, orphanOld, false)
	assertFileExists(t, refOldest, false)
	assertFileExists(t, refMiddle, false)
	assertFileExists(t, refNewest, true)
	assertFileExists(t, graceFresh, true)

	// Now shrink cap below graceFresh(300B) to 100B: refNewest(400B) is evicted,
	// but graceFresh(300B) MUST stay protected and OverCapDueToGrace=true.
	rep2, err := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:  dir,
		DryRun:   false,
		Grace:    24 * time.Hour,
		MaxBytes: 100,
		Now:      now,
	})
	if err != nil {
		t.Fatalf("grace cap apply: %v", err)
	}
	if rep2.CapacityEvictedFiles != 1 || rep2.AfterFiles != 1 || rep2.AfterBytes != 300 || !rep2.OverCapDueToGrace {
		t.Fatalf("grace cap report = %+v, want capEvict=1 after=1/300B overCap=true", rep2)
	}
	assertFileExists(t, refNewest, false)
	assertFileExists(t, graceFresh, true)
}

func TestUploadsGCFailClosedOnMissingOrCorruptDB(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)

	// 1. Missing herd.db must fail closed with 0 deletions.
	dirMissing := t.TempDir()
	f1, _ := writeTimedUpload(t, dirMissing, "20261201", "a11111-orphan.png", 256, old)
	if _, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: dirMissing, Now: now}); err == nil {
		t.Fatalf("expected error when herd.db is missing")
	}
	assertFileExists(t, f1, true)

	// 2. Empty SQLite DB without core tables must fail closed with 0 deletions.
	dirEmptyDB := t.TempDir()
	f2, _ := writeTimedUpload(t, dirEmptyDB, "20261201", "a22222-orphan.png", 256, old)
	rawDB, err := sql.Open("sqlite", filepath.Join(dirEmptyDB, "herd.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := rawDB.Exec(`CREATE TABLE dummy(id TEXT)`); err != nil {
		t.Fatalf("create dummy: %v", err)
	}
	rawDB.Close()
	if _, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: dirEmptyDB, Now: now}); err == nil {
		t.Fatalf("expected error when core tables are missing")
	}
	assertFileExists(t, f2, true)

	// 3. Corrupt herd.db file must fail closed with 0 deletions.
	dirCorrupt := t.TempDir()
	f3, _ := writeTimedUpload(t, dirCorrupt, "20261201", "a33333-orphan.png", 256, old)
	if err := os.WriteFile(filepath.Join(dirCorrupt, "herd.db"), []byte("not a sqlite file"), 0o600); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}
	if _, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: dirCorrupt, Now: now}); err == nil {
		t.Fatalf("expected error when herd.db is corrupt")
	}
	assertFileExists(t, f3, true)
}

func TestUploadsGCConcurrentWritesAndReentrancy(t *testing.T) {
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
	sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}

	old := now.Add(-48 * time.Hour)
	var orphans []string
	for i := range 30 {
		p, _ := writeTimedUpload(t, dir, "20261201", fmt.Sprintf("aa%04d-old.png", i), 128, old)
		orphans = append(orphans, p)
	}
	keptRef, _ := writeTimedUpload(t, dir, "20261201", "bb0001-kept.png", 256, old)
	if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-ref',1,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":%q}`, keptRef)); err != nil {
		t.Fatalf("insert ref: %v", err)
	}

	// Re-entrancy guard blocks overlapping GC.
	sp.uploadsGCRunning.Store(true)
	if _, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{DryRun: true}); !errors.Is(err, errUploadsGCRunning) {
		t.Fatalf("concurrent RunUploadsGC err = %v, want errUploadsGCRunning", err)
	}
	sp.uploadsGCRunning.Store(false)

	// Run concurrent DB writes and fresh uploads alongside RunUploadsGC.
	var wg sync.WaitGroup
	var writeErr atomic.Value
	stop := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,100,'chat:main',?)`,
				fmt.Sprintf("conc-%d", i), i+10, `{"text":"concurrent write"}`); err != nil {
				writeErr.Store(err)
				return
			}
		}
	}()
	var freshPathsMu sync.Mutex
	var freshPaths []string
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			f, err := newUpload(fmt.Sprintf("fresh-%d.png", i))
			if err != nil {
				writeErr.Store(err)
				return
			}
			_, _ = f.Write([]byte("fresh"))
			f.Close()
			freshPathsMu.Lock()
			freshPaths = append(freshPaths, f.Name())
			freshPathsMu.Unlock()
		}
	}()

	rep, err := sp.RunUploadsGC(context.Background(), UploadsGCOpts{
		DryRun:   false,
		Grace:    24 * time.Hour,
		MaxBytes: 2 << 30,
		Now:      now,
		Reason:   "test-conc",
	})
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("RunUploadsGC: %v", err)
	}
	if v := writeErr.Load(); v != nil {
		t.Fatalf("concurrent writer error: %v", v)
	}
	if rep.OrphanDeletedFiles != len(orphans) {
		t.Fatalf("OrphanDeletedFiles = %d, want %d", rep.OrphanDeletedFiles, len(orphans))
	}
	assertFileExists(t, keptRef, true)
	for _, p := range orphans {
		assertFileExists(t, p, false)
	}
	freshPathsMu.Lock()
	for _, p := range freshPaths {
		assertFileExists(t, p, true)
	}
	freshPathsMu.Unlock()
}

func TestUploadsGCHTTPAPIAuthAndSafety(t *testing.T) {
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
	orphan, _ := writeTimedUpload(t, dir, "20261201", "cc0001-orphan.png", 512, old)

	srv := &Server{token: "master-tok", home: dir}
	sp := &Super{s: srv, db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: now}
	srv.setSuper(sp)
	srv.auths = newAuth(db, "master-tok")

	// Machine token must be rejected (403) on /api/super/uploads/gc.
	code, _ := srv.auths.newCode("machine")
	_, machineTok, err := srv.auths.redeem(code, "machine", "node-1", "linux")
	if err != nil {
		t.Fatalf("redeem: %v", err)
	}
	handler := srv.Routes()

	doReq := func(tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/super/uploads/gc", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := doReq(machineTok, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("machine token status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// Conflicting apply=true + dry_run=true -> 400.
	if rec := doReq("master-tok", `{"apply":true,"dry_run":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("conflict status = %d, want 400", rec.Code)
	}
	// Invalid grace -> 400.
	if rec := doReq("master-tok", `{"grace":"notaduration"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad grace status = %d, want 400", rec.Code)
	}
	// Negative max_bytes -> 400.
	if rec := doReq("master-tok", `{"max_bytes":-1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("neg max_bytes status = %d, want 400", rec.Code)
	}

	// Default request {} runs dry-run and keeps orphan on disk.
	rec := doReq("master-tok", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("default dry-run status = %d: %s", rec.Code, rec.Body.String())
	}
	var dryRep UploadsGCReport
	if err := json.Unmarshal(rec.Body.Bytes(), &dryRep); err != nil {
		t.Fatalf("decode dry-run: %v", err)
	}
	if !dryRep.DryRun || dryRep.OrphanDeletedFiles != 1 {
		t.Fatalf("dryRep = %+v, want DryRun=true OrphanDeletedFiles=1", dryRep)
	}
	assertFileExists(t, orphan, true)

	// Explicit apply=true deletes the orphan.
	rec2 := doReq("master-tok", `{"apply":true}`)
	if rec2.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec2.Code, rec2.Body.String())
	}
	var applyRep UploadsGCReport
	if err := json.Unmarshal(rec2.Body.Bytes(), &applyRep); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if applyRep.DryRun || applyRep.OrphanDeletedFiles != 1 {
		t.Fatalf("applyRep = %+v, want DryRun=false OrphanDeletedFiles=1", applyRep)
	}
	assertFileExists(t, orphan, false)

	// Running guard surfaces 409 Conflict.
	sp.uploadsGCRunning.Store(true)
	if rec3 := doReq("master-tok", `{}`); rec3.Code != http.StatusConflict {
		t.Fatalf("busy status = %d, want 409", rec3.Code)
	}
	sp.uploadsGCRunning.Store(false)
}

func TestUploadsGCScheduledCadenceAndKVPersist(t *testing.T) {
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

	daytime := time.Date(2026, 12, 29, 14, 0, 0, 0, time.Local)
	lowPeak := time.Date(2026, 12, 30, 3, 15, 0, 0, time.Local)
	sp := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: daytime}

	// Never run yet + outside low-peak + <24h since startup -> defers.
	if sp.maybeRunScheduledUploadsGC(context.Background(), daytime.Add(1*time.Hour)) {
		t.Fatalf("expected initial scheduled GC to wait for low-peak or 24h")
	}

	// Disabled env blocks both scheduled and nightly GC.
	t.Setenv("DUOMU_UPLOADS_GC_DISABLED", "1")
	if sp.maybeRunScheduledUploadsGC(context.Background(), lowPeak) {
		t.Fatalf("expected disabled env to block scheduled GC")
	}
	if sp.maybeRunNightlyUploadsGC(context.Background(), lowPeak) {
		t.Fatalf("expected disabled env to block nightly GC")
	}
	t.Setenv("DUOMU_UPLOADS_GC_DISABLED", "")

	// Low-peak starts GC and persists last_uploads_gc in kv.
	orphan, _ := writeTimedUpload(t, dir, "20261201", "dd0001-old.png", 100, lowPeak.Add(-48*time.Hour))
	if !sp.maybeRunScheduledUploadsGC(context.Background(), lowPeak) {
		t.Fatalf("expected low-peak scheduled GC to start")
	}
	if !sp.waitUploadsGCWithTimeout(5 * time.Second) {
		t.Fatalf("scheduled uploads GC did not finish")
	}
	assertFileExists(t, orphan, false)

	persisted := loadLastUploadsGCFromDB(db)
	if persisted.IsZero() {
		t.Fatalf("expected last_uploads_gc persisted in kv")
	}
	// Reloaded Super respects persisted timestamp and skips within 20h.
	sp2 := &Super{db: db, dir: dir, st: st, subs: map[chan struct{}]bool{}, searchHashes: map[string]string{}, startedAt: lowPeak}
	sp2.loadLastUploadsGC()
	if sp2.maybeRunScheduledUploadsGC(context.Background(), lowPeak.Add(10*time.Hour)) {
		t.Fatalf("expected GC throttled within 20h across restart")
	}
	// After 24h, runs even outside low-peak window.
	if !sp2.maybeRunScheduledUploadsGC(context.Background(), lowPeak.Add(25*time.Hour)) {
		t.Fatalf("expected GC to run after 24h even outside low-peak")
	}
	if !sp2.waitUploadsGCWithTimeout(5 * time.Second) {
		t.Fatalf("second scheduled uploads GC did not finish")
	}
}

func TestUploadsGCCLILocalDryRunAndApply(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DUOMU_HOME", dir)
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer db.Close()

	old := time.Now().Add(-72 * time.Hour)
	orphan, _ := writeTimedUpload(t, dir, "20261201", "fe0001-cli-orphan.png", 512, old)
	kept, _ := writeTimedUpload(t, dir, "20261201", "fe0002-cli-ref.png", 512, old)
	if _, err := db.Exec(`INSERT INTO entries(id,n,at,thread,data) VALUES('e-cli',1,100,'chat:main',?)`,
		fmt.Sprintf(`{"text":%q}`, kept)); err != nil {
		t.Fatalf("insert ref: %v", err)
	}

	// Conflicting flags rejected.
	if err := cliUploadsGC([]string{"--local", "--apply", "--dry-run"}); err == nil {
		t.Fatalf("expected error when both --apply and --dry-run are passed")
	}

	// Default (dry-run) must keep orphan on disk.
	if err := cliUploadsGC([]string{"--local", "--json"}); err != nil {
		t.Fatalf("cliUploadsGC dry-run: %v", err)
	}
	assertFileExists(t, orphan, true)
	assertFileExists(t, kept, true)

	// Explicit --apply removes orphan and preserves referenced file.
	if err := cliUploadsGC([]string{"--local", "--apply"}); err != nil {
		t.Fatalf("cliUploadsGC apply: %v", err)
	}
	assertFileExists(t, orphan, false)
	assertFileExists(t, kept, true)
}

func TestSemanticFallbackSkipCleansHubUploadsAndKeepsOnWake(t *testing.T) {
	// Helper that creates a Super + fake larkx extension whose inbox.media
	// returns inline base64 PNG (forcing Hub upload fallback in
	// resolveIngressEventMediaForSemantic).
	setup := func(t *testing.T) (*Super, string, string) {
		t.Helper()
		sp, host, dir := newExtTestHub(t)
		t.Setenv("DUOMU_HOME", dir)

		pngBytes := writeNoisyPNG(t, filepath.Join(dir, "fixture.png"), 32, 32)
		pngB64 := base64.StdEncoding.EncodeToString(pngBytes)

		conv := InboxConv{ID: convID(larkxID, "oc_test"), Ext: larkxID, Chat: "oc_test", Kind: chatGroup, Name: "test-group", On: true}
		host.store.mu.Lock()
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if err := putInboxConv(tx, &conv); err != nil {
			t.Fatalf("putInboxConv: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit conv: %v", err)
		}
		host.store.convs[conv.ID] = &conv
		host.store.mu.Unlock()

		attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return extproto.Blob{Data: pngB64, Mime: "image/png", Name: "shot.png"}, nil
		})
		return sp, dir, conv.ID
	}

	makeEvent := func(cid, msgID string) IngressEvent {
		return IngressEvent{
			Channel: larkxID,
			ConvID:  cid,
			Chat:    "oc_test",
			Thread:  extThreadPrefix + cid,
			MsgID:   msgID,
			MsgKey:  cid + ":" + msgID,
			Text:    "check screenshot",
			At:      time.Now(),
			LarkReq: &larkRequest{Actor: larkOwner},
			MediaRefs: []extproto.MediaRef{{
				Kind:      "image",
				ChatID:    "oc_test",
				MessageID: msgID,
				Key:       "img_v3_test_" + msgID,
			}},
		}
	}

	t.Run("all_skip_removes_fallback_hub_upload", func(t *testing.T) {
		sp, dir, cid := setup(t)
		r1 := &ExtWatchRule{ID: "w-skip-1", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "判断是否需要处理"}}
		r2 := &ExtWatchRule{ID: "w-skip-2", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "第二个规则"}}
		sp.mu.Lock()
		sp.watches = []*ExtWatchRule{r1, r2}
		sp.mu.Unlock()

		var seenPathsMu sync.Mutex
		var seenPaths []string
		hook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			seenPathsMu.Lock()
			seenPaths = append(seenPaths, ev.Images...)
			seenPathsMu.Unlock()
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "不相关"}, nil
		}

		ev := makeEvent(cid, "om_skip_1")
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{
			{hook: hook, rule: *r1, event: ev},
			{hook: hook, rule: *r2, event: ev},
		})
		sp.semanticWg.Wait()

		seenPathsMu.Lock()
		defer seenPathsMu.Unlock()
		if len(seenPaths) == 0 {
			t.Fatalf("expected fallback to save image into hub uploads/")
		}
		for _, p := range seenPaths {
			if !strings.HasPrefix(p, filepath.Join(dir, "uploads")) {
				t.Fatalf("unexpected upload path %q", p)
			}
			assertFileExists(t, p, false)
		}
	})

	t.Run("notify_only_removes_fallback_hub_upload", func(t *testing.T) {
		sp, _, cid := setup(t)
		r1 := &ExtWatchRule{ID: "w-notify-1", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "仅通知"}}
		sp.mu.Lock()
		sp.watches = []*ExtWatchRule{r1}
		sp.mu.Unlock()

		var savedPath string
		hook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			if len(ev.Images) > 0 {
				savedPath = ev.Images[0]
			}
			return IngressSemanticResult{Verdict: watchActionNotify, Summary: "提醒一下"}, nil
		}
		ev := makeEvent(cid, "om_notify_1")
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{
			{hook: hook, rule: *r1, event: ev},
		})
		sp.semanticWg.Wait()

		if savedPath == "" {
			t.Fatalf("expected fallback image saved before notify")
		}
		assertFileExists(t, savedPath, false)
	})

	t.Run("mixed_skip_and_wake_keeps_hub_upload", func(t *testing.T) {
		sp, _, cid := setup(t)
		rSkip := &ExtWatchRule{ID: "w-mix-skip", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "规则1"}}
		rWake := &ExtWatchRule{ID: "w-mix-wake", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "规则2"}}
		sp.mu.Lock()
		sp.watches = []*ExtWatchRule{rSkip, rWake}
		sp.mu.Unlock()

		var savedMu sync.Mutex
		var savedPath string
		skipHook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			savedMu.Lock()
			if len(ev.Images) > 0 {
				savedPath = ev.Images[0]
			}
			savedMu.Unlock()
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "跳过"}, nil
		}
		wakeHook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			time.Sleep(25 * time.Millisecond) // finish after skipHook to verify no premature delete
			if len(ev.Images) == 0 {
				return IngressSemanticResult{}, errors.New("missing image")
			}
			if _, err := os.Stat(ev.Images[0]); err != nil {
				return IngressSemanticResult{}, fmt.Errorf("image prematurely deleted: %w", err)
			}
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "需要处理"}, nil
		}

		ev := makeEvent(cid, "om_mix_1")
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{
			{hook: skipHook, rule: *rSkip, event: ev},
			{hook: wakeHook, rule: *rWake, event: ev},
		})
		sp.semanticWg.Wait()

		savedMu.Lock()
		p := savedPath
		savedMu.Unlock()
		if p == "" {
			t.Fatalf("expected fallback image saved")
		}
		// Must stay on disk because rWake persisted it in a Trigger.
		assertFileExists(t, p, true)
	})

	t.Run("quiet_batch_enqueue_keeps_hub_upload", func(t *testing.T) {
		sp, _, cid := setup(t)
		rBatch := &ExtWatchRule{
			ID:      "w-batch-keep",
			Kind:    watchKindRule,
			Filter:  WatchFilter{Channel: larkxID},
			Enabled: true,
			Action:  watchActionSemantic,
			Semantic: map[string]any{
				"exec_mode":  watchExecModeLLM,
				"llm_prompt": "批量回复",
				"reply_mode": watchReplyModeApproval,
			},
			WakePolicy: &WatchWakePolicy{
				Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "30s", MaxWait: "2m"},
			},
		}
		sp.mu.Lock()
		sp.watches = []*ExtWatchRule{rBatch}
		sp.mu.Unlock()

		var savedPath string
		hook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			if len(ev.Images) > 0 {
				savedPath = ev.Images[0]
			}
			return IngressSemanticResult{Verdict: watchActionWake, Summary: "入批"}, nil
		}
		ev := makeEvent(cid, "om_batch_1")
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{
			{hook: hook, rule: *rBatch, event: ev},
		})
		sp.semanticWg.Wait()

		if savedPath == "" {
			t.Fatalf("expected fallback image saved before batch enqueue")
		}
		var batchCount int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_batch_items WHERE rule_id = ?`, rBatch.ID).Scan(&batchCount); err != nil {
			t.Fatalf("query ext_watch_batch_items: %v", err)
		}
		if batchCount != 1 {
			t.Fatalf("ext_watch_batch_items count = %d, want 1", batchCount)
		}
		assertFileExists(t, savedPath, true)
	})

	t.Run("pre_materialized_ephemeral_removed_on_skip_and_node_cache_untouched", func(t *testing.T) {
		sp, dir, cid := setup(t)
		rSkip := &ExtWatchRule{ID: "w-eph-skip", Enabled: true, Action: watchActionSemantic, Semantic: map[string]any{"prompt": "规则"}}
		sp.mu.Lock()
		sp.watches = []*ExtWatchRule{rSkip}
		sp.mu.Unlock()

		ephPath, _ := writeTimedUpload(t, dir, "20261229", "ee0001-inline.png", 64, time.Now())
		nodeCachePath := filepath.Join(dir, "node-cache-img.png")
		if err := os.WriteFile(nodeCachePath, []byte("node"), 0o600); err != nil {
			t.Fatalf("write node cache: %v", err)
		}

		ev := IngressEvent{
			Channel:    larkxID,
			ConvID:     cid,
			Chat:       "oc_test",
			Thread:     extThreadPrefix + cid,
			MsgID:      "om_eph_1",
			MsgKey:     cid + ":om_eph_1",
			Images:     []string{ephPath},
			nodeImages: []string{nodeCachePath},
			At:         time.Now(),
		}
		hook := func(ctx context.Context, rule ExtWatchRule, ev IngressEvent) (IngressSemanticResult, error) {
			return IngressSemanticResult{Verdict: watchActionIgnore, Summary: "跳过"}, nil
		}
		sp.dispatchIngressPostUnlock(false, false, []watchSemanticDispatch{
			{hook: hook, rule: *rSkip, event: ev, ephemeralUploads: []string{ephPath}},
		})
		sp.semanticWg.Wait()

		assertFileExists(t, ephPath, false)
		assertFileExists(t, nodeCachePath, true)
	})
}
