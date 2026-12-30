package duomu

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Time counts from the last byte: a slow answer may take as long as it needs,
// with or without ranges, and one that stands still is given up soon.
func TestPackageSlowIsNotStalled(t *testing.T) {
	old := xferStallTime
	xferStallTime = 300 * time.Millisecond
	t.Cleanup(func() { xferStallTime = old })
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
				time.Sleep(50 * time.Millisecond)
			}
		}))
		pull := func() time.Duration {
			t.Helper()
			start := time.Now()
			part, _, release, err := pullPackage(t.Context(), t.TempDir(), xferPullSource{url: s.URL, sha: sha256Hex(data)}, 1<<20)
			must(t, err)
			release()
			if !bytes.Equal(readTestFile(t, "/", part), data) {
				t.Fatal("other content")
			}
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
