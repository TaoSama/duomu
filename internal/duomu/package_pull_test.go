package duomu

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const packageTestSize = 9<<20 + 1234

// packageHost serves one file and can break off, change it, or ignore ranges.
type packageHost struct {
	data     atomic.Pointer[[]byte]
	cut      atomic.Int64 // bytes until the answer breaks off, for the next cuts answers; 0: never
	cuts     atomic.Int32
	noRange  atomic.Bool
	sent     atomic.Int64
	requests atomic.Int32
	serving  sync.WaitGroup
	auth     string // wanted by /file, refused by /blob
}

func (h *packageHost) set(data []byte) { h.data.Store(&data) }

// reset counts anew, once an answer nobody reads any more has ended.
func (h *packageHost) reset() {
	h.serving.Wait()
	h.sent.Store(0)
	h.requests.Store(0)
}

func (h *packageHost) breakOff(after int64, times int32) { h.cut.Store(after); h.cuts.Store(times) }

type cutWriter struct {
	http.ResponseWriter
	h    *packageHost
	left int64
}

func (w *cutWriter) Write(b []byte) (int, error) {
	if int64(len(b)) >= w.left {
		n, _ := w.ResponseWriter.Write(b[:w.left])
		w.h.sent.Add(int64(n))
		w.ResponseWriter.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	n, err := w.ResponseWriter.Write(b)
	w.left -= int64(n)
	w.h.sent.Add(int64(n))
	return n, err
}

func (h *packageHost) serve(w http.ResponseWriter, r *http.Request) {
	h.requests.Add(1)
	h.serving.Add(1)
	defer h.serving.Done()
	data := *h.data.Load()
	left := int64(1 << 40)
	if h.cuts.Add(-1) >= 0 {
		left = h.cut.Load()
	}
	if h.noRange.Load() {
		r.Header.Del("Range")
	}
	w.Header().Set("ETag", `"`+sha256Hex(data)[:16]+`"`)
	http.ServeContent(&cutWriter{w, h, left}, r, "", time.Time{}, bytes.NewReader(data))
}

// packageTarget is one of the ways in which a package gets to a computer.
type packageTarget struct {
	name    string
	host    *packageHost
	home    string
	fetch   func(context.Context) error
	publish func(data []byte) // a new file under the same name, listed with its digest
	digest  func(string)      // what the listing says
	arrived func() []byte     // nil: nothing installed
}

func packagePayload(t *testing.T) []byte {
	noise, _ := randomBytes(t, packageTestSize)
	return append([]byte("#!/bin/sh\necho duomu v2026.1216.99\nexit 0\n"), noise...)
}

func packageTargets(t *testing.T) []*packageTarget {
	t.Helper()
	server := func(h *packageHost, extra http.HandlerFunc) string {
		mux := http.NewServeMux()
		if extra != nil {
			mux.HandleFunc("/", extra)
		}
		mux.HandleFunc("/file", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != h.auth {
				http.Error(w, "who?", http.StatusUnauthorized)
				return
			}
			h.serve(w, r)
		})
		s := httptest.NewServer(mux)
		s.Config.ErrorLog = nil
		t.Cleanup(s.Close)
		return s.URL
	}

	release := &packageTarget{name: "release", host: &packageHost{}, home: t.TempDir()}
	bindXferTestHome(t, release.home)
	asset := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	var sums atomic.Value
	releaseURL := server(release.host, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
			fmt.Fprintf(w, "%s  %s\n", sums.Load(), asset)
			return
		}
		release.host.serve(w, r)
	})
	oldURL := releaseRepoURL
	releaseRepoURL = releaseURL
	t.Cleanup(func() { releaseRepoURL = oldURL })
	exe := filepath.Join(t.TempDir(), "duomu")
	release.digest = func(sum string) { sums.Store(sum) }
	release.fetch = func(ctx context.Context) error { return downloadRelease(ctx, "v2026.1216.99", exe) }
	release.arrived = func() []byte {
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".duomu.*")); len(left) != 0 {
			t.Errorf("left beside the program: %v", left)
		}
		b, _ := os.ReadFile(exe)
		return b
	}

	// A private release: the asset's address redirects to storage elsewhere,
	// which must not see the token.
	market := &packageTarget{name: "market", host: &packageHost{auth: ""}, home: t.TempDir()}
	storage := strings.Replace(server(market.host, nil), "127.0.0.1", "localhost", 1)
	entry := &MarketEntry{ID: "tool", Version: "1.0.0", Package: &MarketPackage{URL: "release:v1/tool.tar.gz"}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "who?", http.StatusUnauthorized)
			return
		}
		if strings.Contains(r.URL.Path, "/releases/tags/") {
			fmt.Fprintf(w, `{"assets":[{"id":7,"name":"tool.tar.gz","size":%d}]}`, entry.Package.Size)
			return
		}
		if r.Header.Get("Accept") != "application/octet-stream" {
			t.Errorf("asset asked for as %q", r.Header.Get("Accept"))
		}
		http.Redirect(w, r, storage+"/file", http.StatusFound)
	}))
	t.Cleanup(api.Close)
	oldAPI := marketAPI
	marketAPI = api.URL
	t.Cleanup(func() { marketAPI = oldAPI })
	must(t, os.MkdirAll(marketDir(market.home), 0o700))
	must(t, os.WriteFile(filepath.Join(marketDir(market.home), "secrets.json"), []byte(`{"example/tools":"secret"}`), 0o600))
	market.digest = func(sum string) { entry.Package.SHA256 = sum }
	var installed string
	market.fetch = func(ctx context.Context) error {
		dst := t.TempDir()
		err := (&extHost{home: market.home}).fetchEntry(ctx, ExtMarket{Repo: "example/tools"}, entry, dst)
		if installed = ""; err == nil {
			installed = dst
		}
		return err
	}
	market.arrived = func() []byte {
		b, _ := os.ReadFile(filepath.Join(installed, "bin/run"))
		return b
	}

	// What a node installs is served by its hub, file by file.
	node := &packageTarget{name: "node", host: &packageHost{auth: "Bearer node-token"}, home: t.TempDir()}
	m := &ExtManifest{ID: "tool", Version: "1.0.0", Market: &ExtMarketRef{Files: map[string]string{}}}
	m.Runtime.Command = []byte(`"bin/run"`)
	var nodeURL string
	nodeURL = server(node.host, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != node.host.auth || !strings.HasPrefix(r.URL.Path, "/api/super/ext-pkg/tool/1.0.0/") {
			http.NotFound(w, r)
			return
		}
		node.host.serve(w, r)
	})
	node.digest = func(sum string) { m.Market.Files["bin/run"] = sum }
	node.fetch = func(ctx context.Context) error {
		bindXferTestHome(t, node.home)
		must(t, os.WriteFile(filepath.Join(node.home, "node.json"), []byte(fmt.Sprintf(`{"hub":%q,"token":"node-token"}`, nodeURL)), 0o600))
		return ensureInstalled(ctx, node.home, m)
	}
	node.arrived = func() []byte {
		if left, _ := filepath.Glob(filepath.Join(extDir(node.home, "tool"), "pkg", ".*")); len(left) != 0 {
			t.Errorf("left beside the package: %v", left)
		}
		b, _ := os.ReadFile(filepath.Join(extPackageDir(node.home, m), "bin/run"))
		return b
	}

	targets := []*packageTarget{release, market, node}
	for _, p := range targets {
		p.publish = func(data []byte) {
			if p == market {
				data = makeTgz(t, tarEntry{name: "bin/run", body: string(data), mode: 0o755})
				entry.Package.Size = int64(len(data))
			}
			p.host.set(data)
			p.digest(sha256Hex(data))
		}
	}
	return targets
}

func (p *packageTarget) size() int64 { return int64(len(*p.host.data.Load())) }

func (p *packageTarget) staged() (files []string) {
	left, _ := os.ReadDir(filepath.Join(p.home, ".xfer", "packages"))
	for _, e := range left {
		files = append(files, e.Name())
	}
	return files
}

func eachPackage(t *testing.T, run func(t *testing.T, p *packageTarget, data []byte)) {
	for i := range 3 {
		names := []string{"release", "market", "node"}
		t.Run(names[i], func(t *testing.T) {
			p := packageTargets(t)[i]
			data := packagePayload(t)
			p.publish(data)
			run(t, p, data)
		})
	}
}

func (p *packageTarget) check(t *testing.T, want []byte) {
	t.Helper()
	if got := p.arrived(); !bytes.Equal(got, want) {
		t.Fatalf("installed %d bytes, want %d (equal: %v)", len(got), len(want), bytes.Equal(got, want))
	}
	if want != nil && len(p.staged()) != 0 {
		t.Errorf("staged files left: %v", p.staged())
	}
}

// An unbroken download is one request, as it always was.
func TestPackageUnbrokenIsOneRequest(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		must(t, p.fetch(t.Context()))
		p.check(t, data)
		if n := p.host.requests.Load(); n != 1 || p.host.sent.Load() != p.size() {
			t.Fatalf("%d requests, %d bytes of %d", n, p.host.sent.Load(), p.size())
		}
	})
}

// A connection that breaks goes on from the last whole chunk, more often than
// one request is retried.
func TestPackageGoesOnAfterABreak(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		p.host.breakOff(5<<20, 1)
		must(t, p.fetch(t.Context()))
		p.check(t, data)
		if extra := p.host.sent.Load() - p.size(); extra < 0 || extra > 4<<20 {
			t.Fatalf("sent %d bytes again", extra)
		}
	})
}

// stopAfter calls stop once that many bytes of a body have been read.
type stopAfter struct {
	io.ReadCloser
	left int64
	stop func()
}

func (s *stopAfter) Read(b []byte) (int, error) {
	n, err := s.ReadCloser.Read(b)
	if s.left -= int64(n); s.left <= 0 {
		s.stop()
	}
	return n, err
}

// giveUpHalfway stops an attempt after 6 MiB: the program restarts, or whoever
// asked does not wait any longer.
func (p *packageTarget) giveUpHalfway(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	next := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(r)
		if err == nil {
			resp.Body = &stopAfter{resp.Body, 6 << 20, cancel}
		}
		return resp, err
	})
	defer func() { http.DefaultTransport = next }()
	if err := p.fetch(ctx); err == nil {
		t.Fatal("finished without the rest")
	}
	p.check(t, nil)
	p.host.reset()
}

func TestPackageGoesOnInALaterAttempt(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		p.giveUpHalfway(t)
		must(t, p.fetch(t.Context()))
		p.check(t, data)
		if got := p.host.sent.Load(); got > p.size()-4<<20 {
			t.Fatalf("the second attempt took %d of %d bytes", got, p.size())
		}
	})
}

// The file behind the address was replaced meanwhile.
func TestPackageStartsOverWhenTheFileChanged(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		p.giveUpHalfway(t)
		next := packagePayload(t)
		p.publish(next)
		must(t, p.fetch(t.Context()))
		p.check(t, next)
	})
}

func TestPackageWrongDigestIsNeverInstalled(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		p.digest(strings.Repeat("0", 64))
		if err := p.fetch(t.Context()); err == nil {
			t.Fatal("installed")
		}
		p.check(t, nil)
		if left := p.staged(); len(left) != 0 {
			t.Fatalf("kept the wrong file: %v", left)
		}
		p.publish(data)
		must(t, p.fetch(t.Context()))
		p.check(t, data)
	})
}

// A server or proxy without ranges: the whole file, as before.
func TestPackageFromAServerWithoutRanges(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		p.host.noRange.Store(true)
		must(t, p.fetch(t.Context()))
		p.check(t, data)
		if n := p.host.requests.Load(); n != 1 {
			t.Fatalf("%d requests", n)
		}
	})
}

// A full disk is said at once, without trying again, and keeps what fits.
func TestPackageDiskFull(t *testing.T) {
	eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
		var full atomic.Bool
		next := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := next.RoundTrip(r)
			if err == nil && full.Load() && resp.ContentLength > 4<<20 {
				var hit atomic.Bool
				resp.Body = &stopAfter{failingDisk{resp.Body, &hit}, 6 << 20, func() { hit.Store(true) }}
			}
			return resp, err
		})
		t.Cleanup(func() { http.DefaultTransport = next })
		full.Store(true)
		err := p.fetch(t.Context())
		if err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Fatalf("full disk: %v", err)
		}
		if n := p.host.requests.Load(); n != 1 {
			t.Errorf("%d requests to a full disk", n)
		}
		p.check(t, nil)
		full.Store(false)
		p.host.reset()
		must(t, p.fetch(t.Context()))
		p.check(t, data)
		if got := p.host.sent.Load(); got > p.size()-4<<20 {
			t.Errorf("took %d of %d bytes again", got, p.size())
		}
	})
}

// A package of many files does not fetch those again that had arrived.
func TestNodePackageKeepsFinishedFiles(t *testing.T) {
	home := t.TempDir()
	files := map[string][]byte{}
	asked := map[string]int{}
	fail := true
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		asked[p]++
		if fail && len(asked) == 4 {
			http.Error(w, "gone", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(files[p]))
	}))
	defer s.Close()
	m := &ExtManifest{ID: "many", Version: "1.0.0"}
	m.Runtime.Command = []byte(`"f0"`)
	m.Source = &struct {
		Base  string            `json:"base"`
		Files map[string]string `json:"files"`
	}{Base: s.URL + "/", Files: map[string]string{}}
	for i := range 6 {
		name := fmt.Sprintf("f%d", i)
		files[name] = []byte(strings.Repeat(name, 100))
		m.Source.Files[name] = sha256Hex(files[name])
	}
	if err := ensureInstalled(t.Context(), home, m); err == nil {
		t.Fatal("installed without a file")
	}
	fail = false
	must(t, ensureInstalled(t.Context(), home, m))
	total := 0
	for _, n := range asked {
		total += n
	}
	if total != 7 {
		t.Fatalf("%d requests for 6 files and one failure: %v", total, asked)
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(extPackageDir(home, m), name)); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
