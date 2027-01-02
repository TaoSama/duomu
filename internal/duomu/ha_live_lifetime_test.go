package duomu

import (
	"bytes"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestHALiveOverlappingPrepare(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	dst := r.standby.ha
	defer dst.dropLiveCopy()
	defer r.primary.ha.closeLive("")
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == haLivePath && req.URL.Query().Has("sum") && once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return false
	}
	prepare := func() error { return dst.prepareLive(t.Context(), dst.opts.PrimaryURL, dst.PeerToken()) }
	done := make(chan error, 1)
	go func() { done <- prepare() }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first attempt ended before log: %v", err)
	}
	second := prepare()
	close(release)
	first := <-done
	if !errors.Is(second, errHASwitchBusy) || first != nil {
		t.Fatalf("first=%v overlapping=%v", first, second)
	}
	if _, err := os.Stat(dst.liveCopy.path); err != nil {
		t.Fatal(err)
	}
}

type liveStreamProbe struct {
	*httptest.ResponseRecorder
	src   *haManager
	armed bool
}

func (w *liveStreamProbe) Write(p []byte) (int, error) {
	w.src.liveMu.Lock()
	w.armed = w.armed || w.src.live == nil || w.src.live.stop != nil
	w.src.liveMu.Unlock()
	return w.ResponseRecorder.Write(p)
}

func TestHALiveIdleTimer(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	src := r.primary.ha
	defer src.closeLive("")
	w := &liveStreamProbe{ResponseRecorder: httptest.NewRecorder(), src: src}
	must(t, src.sendLiveDatabase(w, httptest.NewRequest("GET", haLivePath, nil)))
	if w.armed {
		t.Error("idle timer armed during database stream")
	}
	previous := src.live.stop
	if previous == nil {
		t.Fatal("no cleanup after stream")
	}
	id := src.live.id
	r.primary.srv.haPeerLive(httptest.NewRecorder(), httptest.NewRequest("GET", haLivePath+"?id="+id, nil))
	if src.live.stop == nil || src.live.stop == previous || previous.Stop() {
		t.Fatal("log request did not retire the old timeout")
	}
}

func TestHALiveRestartedLog(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		log := []byte("new salt and frames")
		offset, err := strconv.Atoi(r.URL.Query().Get("from"))
		if err != nil || offset > len(log) {
			t.Errorf("bad offset %d: %v", offset, err)
			return
		}
		w.Header().Set(haLiveSizeHeader, strconv.Itoa(len(log)-offset))
		w.Header().Set(haLiveFramesHeader, "1")
		w.Header().Set("X-Duomu-HA-SHA256", uploadDigest(log))
		if err := gzipTo(w, bytes.NewReader(log[offset:])); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	c := haLiveCopy{peer: srv.URL, id: "restart", log: []byte("old salt")}
	_, err := c.catchUp(t.Context(), srv.Client(), "sum")
	if err != nil || calls.Load() != 2 || string(c.log) != "new salt and frames" {
		t.Fatalf("calls=%d log=%q err=%v", calls.Load(), c.log, err)
	}
}

func TestHALiveSourceReleased(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	if r.primary.srv.copyingForSwitch.Load() {
		t.Error("promoted peer still pins primary WAL")
	}
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != haUploadsPath {
			return false
		}
		http.Error(w, "interrupted uploads", 502)
		return true
	}
	if code, body := r.tryFailover(t, "failback"); code != 409 {
		t.Fatalf("%d %v", code, body)
	}
	if r.standby.srv.copyingForSwitch.Load() || r.standby.ha.sendingLive() {
		t.Error("failed failback still pins standby WAL")
	}
}

func TestHALiveOldExpiryCannotDiscardRetry(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	dst := r.standby.ha
	defer dst.dropLiveCopy()
	prepare := func() *haLiveCopy {
		t.Helper()
		must(t, dst.prepareLive(t.Context(), dst.opts.PrimaryURL, dst.PeerToken()))
		return dst.liveCopy
	}
	old := prepare()
	next := prepare()
	if old.path == next.path || old.stop.Stop() {
		t.Fatal("prepared copies share a path or old timer still running")
	}
	if _, err := os.Stat(old.path); !os.IsNotExist(err) {
		t.Fatalf("old copy remains: %v", err)
	}
	dst.discardLiveCopy(dst.takeLiveCopy(old))
	must(t, dst.liveLease(t.Context(), old, true))
	if dst.liveCopy != next || !r.primary.ha.sendingLive() {
		t.Fatal("stale cleanup ended retry")
	}
	if _, err := os.Stat(next.path); err != nil {
		t.Fatal(err)
	}
}

func TestHALiveInterruptedPrimaryCleanup(t *testing.T) {
	dir := t.TempDir()
	m := &haManager{dataDir: dir}
	copyDir, err := m.liveCopyDir()
	must(t, err)
	other := filepath.Join(dir, haStandbySubdir, ".tmp-pull-22")
	must(t, os.WriteFile(other, []byte("other"), 0o600))
	removeSwitchLeftovers(dir, false)
	if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
		t.Fatalf("stale copy remains: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal(err)
	}
}

// During a long upload there may be no WAL request for multiple idle windows.
// Once the receiver goes away, the same source must expire without a close RPC.
func TestHALiveUploadRenewsThenExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, err := sql.Open("sqlite", ":memory:")
		must(t, err)
		source := &haLiveSource{id: "copy", db: db}
		src := &haManager{live: source}
		defer src.closeLive("")
		srv := &Server{ha: src}
		src.liveMu.Lock()
		src.armLiveLocked(source)
		src.liveMu.Unlock()
		dst := &haManager{httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			srv.haPeerLiveLease(w, req)
			return w.Result(), nil
		})}}
		stop := dst.renewWhilePreparing(t.Context(), &haLiveCopy{id: source.id, peer: "http://peer.invalid"})
		time.Sleep(2 * haLiveKeep)
		stop()
		if !src.sendingLive() {
			t.Fatal("source expired during uploads")
		}
		time.Sleep(haLiveKeep + time.Second)
		synctest.Wait()
		if src.sendingLive() {
			t.Fatal("abandoned source still holds read transaction")
		}
	})
}
