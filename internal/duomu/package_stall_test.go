package duomu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Time counts from the last byte: a slow answer may take as long as it needs,
// with or without ranges, and one that stands still is given up soon.
func TestPackageSlowIsNotStalled(t *testing.T) {
	old, pace := xferStallTime, xferPace
	xferStallTime, xferPace = 600*time.Millisecond, 1000
	t.Cleanup(func() { xferStallTime, xferPace = old, pace })
	data := bytes.Repeat([]byte("slow"), 5000)
	for _, ranges := range []bool{true, false} {
		var hang atomic.Bool
		var requests atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if ranges {
				w.Header().Set("Content-Range", "bytes 0-19999/20000")
				w.WriteHeader(http.StatusPartialContent)
			}
			for i := 0; i < len(data); i += 1000 {
				w.Write(data[i : i+1000])
				w.(http.Flusher).Flush()
				if hang.CompareAndSwap(true, false) {
					<-r.Context().Done()
					return
				}
				time.Sleep(70 * time.Millisecond)
			}
		}))
		pull := func() time.Duration {
			t.Helper()
			start := time.Now()
			_, err := pullPackage(t.Context(), t.TempDir(), xferPullSource{url: s.URL, sha: sha256Hex(data)}, 1<<20, func(io.Reader) error { return nil })
			must(t, err)
			return time.Since(start)
		}
		if took := pull(); requests.Load() != 1 || took < 2*xferStallTime {
			t.Errorf("ranges %v: %d requests in %s for a slow answer", ranges, requests.Load(), took)
		}
		requests.Store(0)
		hang.Store(true)
		if pull(); requests.Load() != 2 {
			t.Errorf("ranges %v: %d requests for one that stood still", ranges, requests.Load())
		}
		s.Close()
	}
}

// However steadily it arrives, one package has an end.
func TestPackageHasATotalLimit(t *testing.T) {
	old := packagePullWait
	packagePullWait = 300 * time.Millisecond
	t.Cleanup(func() { packagePullWait = old })
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			w.Write(make([]byte, 1000))
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer s.Close()
	_, err := pullPackage(t.Context(), t.TempDir(), xferPullSource{url: s.URL, sha: sha256Hex(nil)}, 1<<30, func(io.Reader) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ended with %v", err)
	}
}

// What is put in place is checked itself, not only the staged file before.
func TestPackageChangedWhileItIsUsed(t *testing.T) {
	data, sum := randomBytes(t, 1<<20)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer s.Close()
	home := t.TempDir()
	src := xferPullSource{url: s.URL, sha: sum}
	part, _ := xferPullKeys(packageStageDir(home), packagePullScope, s.URL)
	if _, err := pullPackage(t.Context(), home, src, 1<<20, func(io.Reader) error { return os.Truncate(part, 1000) }); !errors.Is(err, errPackageDigest) {
		t.Fatalf("a shortened file: %v", err)
	}
	var got bytes.Buffer
	_, err := pullPackage(t.Context(), home, src, 1<<20, func(r io.Reader) error { _, err := got.ReadFrom(r); return err })
	if err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("the next attempt: %d bytes, %v", got.Len(), err)
	}
}
