package duomu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkHAUpload(t *testing.T, dir, rel, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "uploads", rel))
	if err != nil || string(b) != want {
		t.Fatalf("%q got %q, %v, want %q", rel, b, err, want)
	}
}

func TestHAWarmUploadsIncrementalRetryAndSwitch(t *testing.T) {
	ctx := t.Context()
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: p.peerToken})
	if _, err := p.ha.AddWarmStandby(ctx, "standby", s.ts.URL, p.peerToken, true, false); err != nil {
		t.Fatal(err)
	}
	a, rel := writeTimedUpload(t, p.dir, "20261201", "abc123-a.png", 3, time.Now())
	var gets atomic.Int32
	var interrupt atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("file") {
			gets.Add(1)
			if interrupt.Load() && strings.HasSuffix(r.URL.Query().Get("file"), "b.png") {
				http.Error(w, "interrupted", http.StatusServiceUnavailable)
				return
			}
		}
		p.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	pull := func(want int32) {
		t.Helper()
		gets.Store(0)
		if err := s.ha.pullUploads(ctx, proxy.URL, p.peerToken, ""); err != nil {
			t.Fatal(err)
		}
		if gets.Load() != want || s.ha.Status().Uploads.Transferred != int(want) {
			t.Fatalf("GET count %d, status %+v", gets.Load(), s.ha.Status().Uploads)
		}
	}
	pull(1)
	pull(0)
	if err := os.WriteFile(a, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	_, second := writeTimedUpload(t, p.dir, "20261201", "abc124-b.png", 4, time.Now())
	interrupt.Store(true)
	if err := s.ha.pullUploads(ctx, proxy.URL, p.peerToken, ""); err == nil || s.ha.Status().Uploads.Error == "" {
		t.Fatal("missing transfer failure")
	}
	checkHAUpload(t, s.dir, rel, "new")
	assertFileExists(t, filepath.Join(s.dir, "uploads", second), false)
	p.ha.pollActiveStandbyOnce(ctx)
	st := p.ha.Status().WarmStandbys[0]
	if !st.Synced || !st.Reachable || st.Uploads.Error == "" {
		t.Fatalf("failure not isolated: %+v", st)
	}
	interrupt.Store(false)
	pull(1)
	pull(0)
	_, last := writeTimedUpload(t, p.dir, "20261201", "abc125-c.png", 5, time.Now())
	if _, err := p.ha.TriggerFailover(ctx, "drill"); err != nil {
		t.Fatal(err)
	}
	checkHAUpload(t, s.dir, last, "xxxxx")
	_, reverse := writeTimedUpload(t, s.dir, "20261201", "abc126-d.png", 6, time.Now())
	if _, err := p.ha.TriggerFailover(ctx, "failback"); err != nil {
		t.Fatal(err)
	}
	checkHAUpload(t, p.dir, reverse, "xxxxxx")
}

func TestHAUploadsPaths(t *testing.T) {
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	root, err := ensureNoSymlinkSubdir(p.dir, "uploads")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.dir, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../herd.db", "/herd.db", "a/../../token", "a/../b", "a\\b", ".tmp", "escape/ha_token"} {
		req := httptest.NewRequest(http.MethodGet, haUploadsPath+"?file="+url.QueryEscape(rel), nil)
		req.Header.Set(haPeerTokenHeader, p.peerToken)
		w := httptest.NewRecorder()
		p.mux.ServeHTTP(w, req)
		if w.Code == 200 {
			t.Fatalf("accepted %q", rel)
		}
		if !strings.HasPrefix(rel, "escape/") {
			if _, err := validateColdRelPath("uploads/" + rel); err == nil {
				t.Fatalf("cold accepted %q", rel)
			}
		}
	}
	w := httptest.NewRecorder()
	p.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, haUploadsPath, nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestHAUploadsGCAndColdRestore(t *testing.T) {
	ctx := t.Context()
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: p.peerToken})
	old := time.Now().Add(-48 * time.Hour)
	live, rel := writeTimedUpload(t, p.dir, "20261201", "abc123-live.png", 3, old)
	_, orphan := writeTimedUpload(t, p.dir, "20261201", "abc124-old.png", 4, old)
	if err := testKVSet(p.ha.db, "saved_prompts", live); err != nil {
		t.Fatal(err)
	}
	s.ha.standbyTickOnce(ctx, p.ts.URL)
	pull := func() {
		t.Helper()
		if err := s.ha.pullUploads(ctx, p.ts.URL, p.peerToken, ""); err != nil {
			t.Fatal(err)
		}
	}
	pull()
	node := &Server{home: t.TempDir()}
	client, puts := coldUploadsClient(t, node)
	p.addWorkingMachine("cold", "cold", "linux", true, client)
	p.ha.mu.Lock()
	p.ha.cfg.ColdMachineID = "cold"
	p.ha.mu.Unlock()
	backup := filepath.Join(node.home, haColdBackupDirName)
	commit := func(want int32) string {
		t.Helper()
		puts.Store(0)
		st, err := p.ha.TriggerColdSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if puts.Load() != want {
			t.Fatalf("PUT count %d want %d", puts.Load(), want)
		}
		return filepath.Dir(st.Cold.History["cold"].Path)
	}
	first := commit(2)
	second := commit(0)
	stat := func(dir string) os.FileInfo {
		t.Helper()
		fi, err := os.Stat(filepath.Join(dir, "uploads", rel))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	if !os.SameFile(stat(first), stat(second)) {
		t.Fatal("unchanged attachment copied")
	}
	if _, err := RunUploadsGC(ctx, UploadsGCOpts{DataDir: p.dir, DisableCap: true, Grace: 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	pull()
	pull()
	assertFileExists(t, filepath.Join(s.dir, "uploads", orphan), false)
	checkHAUpload(t, s.dir, rel, "xxx")
	_, extra := writeTimedUpload(t, p.dir, "20261202", "abc125-new.png", 5, time.Now())
	commit(1)
	restored := t.TempDir()
	if _, err := RestoreColdBackupDir(backup, restored); err != nil {
		t.Fatal(err)
	}
	checkHAUpload(t, restored, rel, "xxx")
	checkHAUpload(t, restored, extra, "xxxxx")
	assertFileExists(t, filepath.Join(restored, "uploads", orphan), false)
	db, err := openDB(filepath.Join(restored, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if testKVGet(db, "saved_prompts") != live {
		t.Fatal("restored DB reference missing")
	}
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	pull()
	checkHAUpload(t, s.dir, rel, "xxx")
	for _, dir := range []string{s.dir, restored} {
		server := &Server{dataDir: dir, home: dir}
		req := httptest.NewRequest(http.MethodGet, "/api/file?download=1&path="+url.QueryEscape(live), nil)
		w := httptest.NewRecorder()
		server.routeFile(w, req)
		if w.Code != 200 || w.Body.String() != "xxx" {
			t.Fatalf("historical attachment %d %s", w.Code, w.Body.String())
		}
	}
}

func TestHAUploadRoleChangeDuringDownload(t *testing.T) {
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true, PrimaryURL: p.ts.URL, PeerToken: p.peerToken})
	_, rel := writeTimedUpload(t, p.dir, "20261201", "abc123-a.png", 3, time.Now())
	s.ha.standbyTickOnce(t.Context(), p.ts.URL)
	started := make(chan struct{})
	resume := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("file") {
			close(started)
			<-resume
		}
		p.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	done := make(chan error, 1)
	go func() { done <- s.ha.pullUploads(context.Background(), proxy.URL, p.peerToken, "") }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("download stalled")
	}
	_, err := s.ha.PromoteLocal(2, "drill", "standby", s.ts.URL)
	close(resume)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("late commit: %v", err)
	}
	assertFileExists(t, filepath.Join(s.dir, "uploads", rel), false)
}

func TestHAUploadsRejectCorruptionAndSymlinkDestination(t *testing.T) {
	s := newTestHAHub(t, "standby", randomToken(), HAOptions{Standby: true})
	const rel = "20261201/abc123-a.png"
	original, _ := writeTimedUpload(t, s.dir, "20261201", "abc123-a.png", 3, time.Now())
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("file") {
			writeJSON(w, 200, uploadInventory{rel: uploadDigest([]byte("good"))})
			return
		}
		if _, err := w.Write([]byte("bad")); err != nil {
			t.Error(err)
		}
	}))
	defer fake.Close()
	if err := s.ha.pullUploads(t.Context(), fake.URL, s.peerToken, ""); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("corrupt transfer: %v", err)
	}
	checkHAUpload(t, s.dir, rel, "xxx")
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(original)); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Dir(original)); err != nil {
		t.Fatal(err)
	}
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	writeTimedUpload(t, p.dir, "20261201", "abc123-a.png", 4, time.Now())
	if err := s.ha.pullUploads(t.Context(), p.ts.URL, p.peerToken, ""); err == nil {
		t.Fatal("accepted destination symlink")
	}
	assertFileExists(t, filepath.Join(outside, filepath.Base(rel)), false)
}

func TestHAColdUploadsMissingBlobPreservesGeneration(t *testing.T) {
	p := newTestHAHub(t, "primary", randomToken(), HAOptions{})
	node := &Server{home: t.TempDir()}
	client, _ := coldUploadsClient(t, node)
	_, rel := writeTimedUpload(t, p.dir, "20261201", "abc123-a.png", 3, time.Now())
	bundle, _, err := p.ha.buildColdBundle(t.Context(), client)
	if err != nil {
		t.Fatal(err)
	}
	commit := func() error {
		_, _, err := node.commitColdBackupOnNode(t.Context(), node.home, haColdBundleFormat, "", "primary", bundle)
		return err
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	cache, err := coldCacheDir(node.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cache, uploadDigest([]byte("xxx")))); err != nil {
		t.Fatal(err)
	}
	if err := commit(); err == nil {
		t.Fatal("published an incomplete generation")
	}
	restored := t.TempDir()
	if _, err := RestoreColdBackupDir(filepath.Join(node.home, haColdBackupDirName), restored); err != nil {
		t.Fatal(err)
	}
	checkHAUpload(t, restored, rel, "xxx")
}

func coldUploadsClient(t *testing.T, node *Server) (*http.Client, *atomic.Int32) {
	t.Helper()
	srv := httptest.NewServer(node.NodeRoutes())
	t.Cleanup(srv.Close)
	puts := new(atomic.Int32)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			puts.Add(1)
		}
		r := req.Clone(req.Context())
		u, err := url.Parse(srv.URL + req.URL.RequestURI())
		if err != nil {
			return nil, err
		}
		r.URL = u
		return http.DefaultTransport.RoundTrip(r)
	})}
	return client, puts
}
