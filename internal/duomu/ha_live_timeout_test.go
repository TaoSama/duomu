package duomu

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// The receiver never reads. Shorten the handler's deadline for the test.
type stalledLiveWriter struct {
	*httptest.ResponseRecorder
	conn                     net.Conn
	armed, cleared, timedOut bool
}

func (w *stalledLiveWriter) SetWriteDeadline(d time.Time) error {
	if d.IsZero() {
		w.cleared = true
	} else if wait := time.Until(d); wait > 0 && wait <= haLiveKeep {
		w.armed = true
		d = time.Now().Add(20 * time.Millisecond)
	}
	return w.conn.SetWriteDeadline(d)
}

func (w *stalledLiveWriter) Write(p []byte) (int, error) {
	n, err := w.conn.Write(p)
	if e, ok := err.(net.Error); ok && e.Timeout() {
		w.timedOut = true
	}
	return n, err
}

func TestHALiveStalledWrite(t *testing.T) {
	for _, stream := range []string{"database", "log"} {
		t.Run(stream, func(t *testing.T) {
			r := newKeysRig(t)
			r.sync(t)
			src := r.primary.ha
			defer src.closeLive("")
			serve := func(w http.ResponseWriter, path string) {
				r.primary.srv.haPeerLive(w, httptest.NewRequest("GET", path, nil))
			}
			path := haLivePath
			if stream == "log" {
				first := httptest.NewRecorder()
				serve(first, path)
				path += "?id=" + first.Header().Get(haLiveIDHeader)
			}
			send, recv := net.Pipe()
			defer send.Close()
			defer recv.Close()
			// Bound the test even if the handler sets no deadline.
			must(t, send.SetWriteDeadline(time.Now().Add(time.Second)))
			w := &stalledLiveWriter{ResponseRecorder: httptest.NewRecorder(), conn: send}
			serve(w, path)
			if !w.armed || !w.timedOut || !w.cleared || src.sendingLive() || r.primary.srv.copyingForSwitch.Load() {
				t.Fatalf("armed=%v timeout=%v cleared=%v pinned=%v", w.armed, w.timedOut, w.cleared, src.sendingLive())
			}
			retry := httptest.NewRecorder()
			serve(retry, haLivePath)
			if retry.Code != 200 || !src.sendingLive() {
				t.Fatalf("retry failed: %d", retry.Code)
			}
		})
	}
}

func TestHALiveReleaseTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "herd.db")
	must(t, os.WriteFile(path, nil, 0600))
	synctest.Test(t, func(t *testing.T) {
		var called bool
		m := &haManager{httpClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			called = req.URL.Query().Get("close") == "1"
			<-req.Context().Done()
			return nil, req.Context().Err()
		})}}
		start := time.Now()
		must(t, m.disposeCopy(&haLiveCopy{path: path, id: "copy", peer: "http://peer.invalid"}))
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("copy still present: %v", err)
		}
		if elapsed := time.Since(start); !called || elapsed > time.Second {
			t.Fatalf("release called=%v blocked for %v", called, elapsed)
		}
	})
}

type slowLiveWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *slowLiveWriter) SetWriteDeadline(d time.Time) error {
	w.deadline = d
	return nil
}

func (w *slowLiveWriter) Write(p []byte) (int, error) {
	time.Sleep(haLiveKeep * 2 / 3)
	if !time.Now().Before(w.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	return w.ResponseRecorder.Write(p)
}

func TestHALiveSlowWriteMakesProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &slowLiveWriter{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		must(t, gzipTo(w, http.NoBody))
		if time.Since(start) <= haLiveKeep || !w.deadline.IsZero() {
			t.Fatal("expected multiple writes and deadline reset")
		}
	})
}
