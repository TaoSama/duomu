package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Time counts from the last byte: a slow answer may take as long as it needs,
// with or without ranges, and one that stands still is given up soon. The
// limits are the real ones, on a clock that only waiting moves.
func TestPackageSlowIsNotStalled(t *testing.T) {
	for _, ranges := range []bool{true, false} {
		t.Run(fmt.Sprintf("ranges=%v", ranges), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testPackageSlowIsNotStalled(t, ranges) })
		})
	}
}

func testPackageSlowIsNotStalled(t *testing.T, ranges bool) {
	pause := xferStallTime - time.Second
	data := bytes.Repeat([]byte("slow"), 5*int(xferPace)/4)
	var hang atomic.Bool
	var requests atomic.Int32
	servePackagesInMemory(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		standStill := hang.Swap(false)
		if ranges {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
			w.WriteHeader(http.StatusPartialContent)
		}
		for i := 0; i < len(data); i += int(xferPace) {
			if i > 0 && sleepCtx(r.Context(), pause) != nil {
				return
			}
			w.Write(data[i : i+int(xferPace)])
			w.(http.Flusher).Flush()
			if standStill {
				<-r.Context().Done()
				return
			}
		}
	})
	pull := func() time.Duration {
		t.Helper()
		start := time.Now()
		_, err := pullPackage(t.Context(), t.TempDir(), xferPullSource{url: "http://package.test/", sha: sha256Hex(data)}, 1<<20, func(io.Reader) error { return nil })
		must(t, err)
		return time.Since(start)
	}
	slow := pull()
	if requests.Load() != 1 || slow < 2*xferStallTime {
		t.Errorf("%d requests in %s for a slow answer", requests.Load(), slow)
	}
	requests.Store(0)
	hang.Store(true)
	if took := pull(); requests.Load() != 2 || took < slow+xferStallTime || took > slow+xferStallTime+time.Second {
		t.Errorf("%d requests in %s for one that stood still", requests.Load(), took)
	}
}

// servePackagesInMemory answers what http.DefaultClient asks for with h, over
// pipes, which a synctest clock can wait for; real sockets it cannot.
func servePackagesInMemory(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	conns := make(chan net.Conn)
	l := pipeListener{conns, make(chan struct{}), new(sync.Once)}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		select {
		case conns <- server:
			return client, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	old := http.DefaultClient.Transport
	http.DefaultClient.Transport = transport
	s := &http.Server{Handler: h}
	go s.Serve(l)
	t.Cleanup(func() {
		http.DefaultClient.Transport = old
		transport.CloseIdleConnections()
		s.Close()
	})
}

type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   *sync.Once
}

func (l pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "package.test", Net: "pipe"} }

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
