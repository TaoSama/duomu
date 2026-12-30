package duomu

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type pausedUploadScan struct {
	*sql.Conn
	once            sync.Once
	started, resume chan struct{}
}

func (s *pausedUploadScan) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	rows, err := s.Conn.QueryContext(ctx, q, args...)
	s.once.Do(func() { close(s.started); <-s.resume })
	return rows, err
}

func TestHAUploadCleanupAcrossSnapshotReplacement(t *testing.T) {
	ctx := t.Context()
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: p.peerToken})
	live, rel := writeTimedUpload(t, s.dir, "20261201", "abc123-live.png", 3, time.Now())
	orphan, dead := writeTimedUpload(t, s.dir, "20261201", "abc124-dead.png", 4, time.Now())
	if err := testKVSet(p.ha.db, "saved_prompts", live); err != nil {
		t.Fatal(err)
	}
	s.ha.standbyTickOnce(ctx, p.ts.URL)
	seq := s.ha.standbySyncSeq
	dsn, err := sqliteFileDSN(s.ha.standbySnapPath, "mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	scan := &pausedUploadScan{Conn: conn, started: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	remote := uploadInventory{}
	go func() {
		done <- s.ha.pruneUploadCandidates(ctx, scan, filepath.Join(s.dir, "uploads"), func() bool { return s.ha.role == "standby" }, []uploadFileEntry{{relPath: rel}, {relPath: dead}}, remote, uploadInventory{rel: "live", dead: "dead"})
	}()
	<-scan.started
	// Write a DB change and replace the snapshot while the whitelist query still holds the old inode.
	if err := testKVSet(p.ha.db, "replace_tick", "2"); err != nil {
		t.Fatal(err)
	}
	s.ha.standbyTickOnce(ctx, p.ts.URL)
	close(scan.resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.ha.standbySyncSeq <= seq || remote[rel] != "live" {
		t.Fatalf("tick or reference lost: %d %+v", s.ha.standbySyncSeq, remote)
	}
	assertFileExists(t, live, true)
	assertFileExists(t, orphan, false)
}

func TestHAUploadFinalPushWhileStandbyPolls(t *testing.T) {
	ctx := t.Context()
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	started, resume := make(chan struct{}), make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == haUploadsPath && r.URL.Query().Has("final") && !r.URL.Query().Has("file") {
			close(started)
			<-resume
		}
		p.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: proxy.URL, PeerToken: p.peerToken})
	if _, err := p.ha.AddWarmStandby(ctx, "standby", s.ts.URL, p.peerToken, true, false); err != nil {
		t.Fatal(err)
	}
	a, rel := writeTimedUpload(t, p.dir, "20261201", "abc125-old.png", 3, time.Now())
	if err := s.ha.pullUploads(ctx, p.ts.URL, p.peerToken, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := p.ha.TriggerFailover(ctx, "drill"); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("final push missing: %v", err)
	case <-time.After(20 * time.Second):
		close(resume)
		t.Fatal("final push stalled")
	}
	seq := func() uint64 { s.ha.mu.RLock(); defer s.ha.mu.RUnlock(); return s.ha.standbySyncSeq }
	before := seq()
	s.ha.standbyTickOnce(ctx, proxy.URL)
	after := seq()
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if before != after || s.ha.Role() != "primary" {
		t.Fatalf("poll replaced final snapshot: %d -> %d", before, after)
	}
	assertFileExists(t, filepath.Join(s.dir, "uploads", rel), false)
}

func TestHAUploadDigestCache(t *testing.T) {
	dir := t.TempDir()
	stamp := time.Now().Add(-time.Hour)
	name, rel := writeTimedUpload(t, dir, "20261201", "abc123-live.png", 3, stamp)
	var cache haUploadCache
	var reads atomic.Int32
	hash := func(root, rel string) (string, error) { reads.Add(1); return hashHAUpload(root, rel) }
	index := func(now time.Time, want string, n int32) {
		t.Helper()
		_, inv, err := cache.index(t.Context(), dir, now, hash)
		if err != nil || inv[rel] != want || reads.Load() != n {
			t.Fatalf("inv=%v reads=%d want %d err=%v", inv, reads.Load(), n, err)
		}
	}
	// A recent ctime is unsafe even with an old, manually preserved mtime.
	index(stamp, uploadDigest([]byte("xxx")), 1)
	index(stamp, uploadDigest([]byte("xxx")), 2)
	later := time.Now().Add(time.Minute)
	index(later, uploadDigest([]byte("xxx")), 3)
	index(later, uploadDigest([]byte("xxx")), 3)
	if err := os.WriteFile(name, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(name, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	index(time.Now(), uploadDigest([]byte("new")), 4)
	index(later, uploadDigest([]byte("new")), 5)
	index(later, uploadDigest([]byte("new")), 5)
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	index(later, "", 5)
	if len(cache.files) != 0 {
		t.Fatal("deleted path retained")
	}
	writeTimedUpload(t, dir, "20261201", "abc123-live.png", 3, stamp)
	_, inv, err := cache.index(t.Context(), dir, later, func(root, rel string) (string, error) {
		if err := os.Remove(name); err != nil {
			return "", err
		}
		return hashHAUpload(root, rel)
	})
	if err != nil || len(inv) != 0 || len(cache.files) != 0 {
		t.Fatalf("disappeared during walk: %v %v", inv, err)
	}
}

func TestHAUploadFailbackGCBeforeFirstPoll(t *testing.T) {
	ctx := t.Context()
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: p.peerToken})
	if _, err := p.ha.AddWarmStandby(ctx, "standby", s.ts.URL, p.peerToken, true, false); err != nil {
		t.Fatal(err)
	}
	switchRole := func(action string) {
		t.Helper()
		if _, err := p.ha.TriggerFailover(ctx, action); err != nil {
			t.Fatal(err)
		}
	}
	switchRole("drill")
	_, dead := writeTimedUpload(t, s.dir, "20261201", "abc125-dead.png", 3, time.Now())
	live, rel := writeTimedUpload(t, s.dir, "20261201", "abc126-live.png", 4, time.Now())
	if err := testKVSet(s.ha.db, "saved_prompts", live); err != nil {
		t.Fatal(err)
	}
	switchRole("failback")
	checkHAUpload(t, p.dir, dead, "xxx")
	if _, err := RunUploadsGC(ctx, UploadsGCOpts{DataDir: p.dir, DisableCap: true, Now: time.Now().Add(48 * time.Hour), Grace: 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, filepath.Join(p.dir, "uploads", dead), false)
	// The attachment loop may beat the first DB tick after demotion.
	if err := s.ha.pullUploads(ctx, p.ts.URL, p.peerToken, ""); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, filepath.Join(s.dir, "uploads", dead), true)
	s.ha.standbyTickOnce(ctx, p.ts.URL)
	if err := s.ha.pullUploads(ctx, p.ts.URL, p.peerToken, ""); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, filepath.Join(s.dir, "uploads", dead), false)
	checkHAUpload(t, s.dir, rel, "xxxx")
	p.ha.pollActiveStandbyOnce(ctx)
	switchRole("drill")
	switchRole("failback")
	assertFileExists(t, filepath.Join(p.dir, "uploads", dead), false)
	checkHAUpload(t, p.dir, rel, "xxxx")
}

func TestHAColdUploadFallbackAndErrors(t *testing.T) {
	dir := t.TempDir()
	src, rel := writeTimedUpload(t, dir, "20261201", "abc125-a.png", 3, time.Now())
	dst := filepath.Join(dir, "copy")
	if err := linkColdUpload(src, dst, func(string, string) error { return syscall.EXDEV }); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "xxx" {
		t.Fatalf("fallback %q %v", b, err)
	}
	if err := linkColdUpload(src, dst, func(string, string) error { return syscall.EIO }); !errors.Is(err, syscall.EIO) {
		t.Fatalf("lost IO error: %v", err)
	}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if req.Method == http.MethodGet {
			writeJSON(w, 200, uploadInventory{})
		} else {
			http.Error(w, "insufficient space", 507)
		}
		return w.Result(), nil
	})}
	root, err := ensureNoSymlinkSubdir(dir, "uploads")
	if err != nil {
		t.Fatal(err)
	}
	if err := pushColdUploads(t.Context(), client, root, uploadInventory{rel: uploadDigest([]byte("xxx"))}); err == nil || !strings.Contains(err.Error(), "insufficient space") {
		t.Fatalf("node error: %v", err)
	}
}
