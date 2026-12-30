package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A digest that is no digest must not turn the check off.
func TestPackageWithoutAProperDigestIsRefused(t *testing.T) {
	for _, sum := range []string{"", "NOT_A_VALID_SHA256", strings.Repeat("z", 64)} {
		eachPackage(t, func(t *testing.T, p *packageTarget, data []byte) {
			p.digest(sum)
			if err := p.fetch(t.Context()); err == nil {
				t.Errorf("installed with the digest %q", sum)
			}
			p.check(t, nil)
			if n := p.host.requests.Load(); n != 0 {
				t.Errorf("%d downloads for the digest %q", n, sum)
			}
		})
	}
}

// Upper-case digests are digests, and a staged release is found again by them.
func TestReleaseDigestInUpperCase(t *testing.T) {
	p := packageTargets(t)[0]
	data := packagePayload(t)
	p.publish(data)
	p.digest(strings.ToUpper(sha256Hex(data)))
	path, sum, err := fetchRelease(t.Context(), "v2026.1216.99", t.TempDir(), "duomu.*")
	must(t, err)
	if got := fileSHA256(path); got != sum {
		t.Fatalf("file %s, said to be %s", got, sum)
	}
}

const packageChildEnv = "DUOMU_TEST_PACKAGE_CHILD"

// Two programs on one computer share the data folder and fetch the same file.
func TestPackageTwoProcesses(t *testing.T) {
	if spec := os.Getenv(packageChildEnv); spec != "" {
		f := strings.Split(spec, "|")
		if _, err := fetchURL(t.Context(), f[0], xferPullSource{url: f[1], sha: f[2]}, f[3]); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, sum := randomBytes(t, 48<<20)
	for _, ranges := range []bool{false, true} { // whether the second one gets ranges
		for delay := time.Duration(0); delay < 100*time.Millisecond; delay += 20 * time.Millisecond {
			// The second one is answered around the time the first installs.
			var requests atomic.Int32
			first := make(chan struct{})
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"one"`)
				if requests.Add(1) == 1 {
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
					close(first)
					return
				}
				<-first
				time.Sleep(delay)
				if !ranges {
					r.Header.Del("Range")
				}
				http.ServeContent(slowWriter{w}, r, "", time.Time{}, bytes.NewReader(data))
			}))
			home := t.TempDir()
			run := func(dst string) error {
				cmd := exec.Command(os.Args[0], "-test.run=^TestPackageTwoProcesses$")
				cmd.Env = append(os.Environ(), packageChildEnv+"="+strings.Join([]string{home, s.URL, sum, dst}, "|"))
				if out, err := cmd.CombinedOutput(); err != nil {
					return fmt.Errorf("%v: %.300s", err, out)
				}
				if got := fileSHA256(dst); got != sum {
					return fmt.Errorf("installed a wrong file, %d bytes", fileSizeOrZero(dst))
				}
				return nil
			}
			other := make(chan error, 1)
			go func() { other <- run(filepath.Join(home, "a")) }()
			if err := errors.Join(run(filepath.Join(home, "b")), <-other); err != nil {
				t.Errorf("ranges %v, %s apart: %v", ranges, delay, err)
			}
			s.Close()
		}
	}
}

type slowWriter struct{ http.ResponseWriter }

func (w slowWriter) Write(b []byte) (int, error) {
	time.Sleep(200 * time.Microsecond)
	return w.ResponseWriter.Write(b)
}

// Neither set of transfers clears away what the other one is using, however
// long nothing was written and however full the disk is.
func TestPackageAndOtherTransfersKeepTheirFiles(t *testing.T) {
	home := t.TempDir()
	old := time.Now().Add(-xferBetweenChunks - time.Minute)
	data, sum := randomBytes(t, 5<<20)
	hold, arrived := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[:len(data)-1])
		w.(http.Flusher).Flush()
		close(arrived)
		<-hold
		w.Write(data[len(data)-1:])
	}))
	defer s.Close()
	done := make(chan error, 1)
	go func() {
		_, err := fetchURL(t.Context(), home, xferPullSource{url: s.URL, sha: sum}, filepath.Join(home, "out"))
		done <- err
	}()
	<-arrived
	var part string
	waitFor(t, "a first chunk", func() bool {
		err := filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(p, ".part") && fileSizeOrZero(p) >= 4<<20 {
				part = p
			}
			return nil
		})
		return err == nil && part != ""
	})
	time.Sleep(50 * time.Millisecond) // the last bytes are written
	must(t, os.Chtimes(part, old, old))

	quota := xferStageQuota
	xferStageQuota = 1
	defer func() { xferStageQuota = quota }()
	var server Server
	root := filepath.Join(home, ".xfer")
	server.xferUploads.maybeClean(root, true)
	if _, err := os.Stat(part); err != nil {
		t.Errorf("the package being downloaded: %v", err)
	}

	copied := filepath.Join(root, "copy", strings.Repeat("a", 64)+".part")
	must(t, os.MkdirAll(filepath.Dir(copied), 0o700))
	must(t, os.WriteFile(copied, data, 0o600))
	must(t, os.Chtimes(copied, old, old))
	release, err := server.xferUploads.acquire(t.Context(), filepath.Dir(copied)+"\x00"+strings.Repeat("a", 64))
	must(t, err)
	defer release()
	packagePulls.maybeClean(filepath.Dir(part), true)
	if _, err := os.Stat(copied); err != nil {
		t.Errorf("the file being copied: %v", err)
	}
	close(hold)
	<-done
}

// A connection that only drips is given up like one that stands still, and
// what is said about it is that time ran out.
func TestPackageDripIsGivenUp(t *testing.T) {
	old := xferStallTime
	xferStallTime = 200 * time.Millisecond
	t.Cleanup(func() { xferStallTime = old })
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Range", "bytes 0-19999/20000")
		w.WriteHeader(http.StatusPartialContent)
		for r.Context().Err() == nil {
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, err := fetchURL(ctx, t.TempDir(), xferPullSource{url: s.URL, sha: strings.Repeat("a", 64)}, filepath.Join(t.TempDir(), "out"))
	if ctx.Err() != nil || requests.Load() != 5 {
		t.Fatalf("still going after %d requests: %v", requests.Load(), err)
	}
	if err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("given up with: %v", err)
	}
}
