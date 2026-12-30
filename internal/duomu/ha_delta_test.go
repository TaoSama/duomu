package duomu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// deltaRig is a primary and a standby with a proxy between them that says how
// each snapshot came and can damage it.
type deltaRig struct {
	mu               sync.Mutex // held while a snapshot is sent
	primary, standby *testHAHub
	url              string
	came             []string // of the last pull: "whole", "changes", "nothing new"
	bytes            int
	cutAt            int                 // the connection breaks after this many bytes
	fails            bool                // the next pull is expected to fail
	ask              func(*http.Request) // changes what the standby asks
	n                int
}

type deltaRigWriter struct {
	http.ResponseWriter
	r *deltaRig
}

func (w deltaRigWriter) WriteHeader(code int) {
	kind := "whole"
	if code == http.StatusNotModified {
		kind = "nothing new"
	} else if w.Header().Get(haDeltaHeader) != "" {
		kind = "changes"
	}
	w.r.came = append(w.r.came, kind)
	w.ResponseWriter.WriteHeader(code)
	if kind == "changes" {
		w.ResponseWriter.(http.Flusher).Flush() // or the client asks again by itself
	}
}

func (w deltaRigWriter) Write(b []byte) (int, error) {
	w.r.bytes += len(b)
	if w.r.cutAt > 0 && w.r.bytes > w.r.cutAt {
		return 0, errors.New("connection reset")
	}
	return w.ResponseWriter.Write(b)
}

func newDeltaRig(t *testing.T) *deltaRig {
	t.Helper()
	r := &deltaRig{}
	r.primary = newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/ha/sync/snapshot" {
			r.primary.mux.ServeHTTP(w, req)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.ask != nil {
			r.ask(req)
		}
		r.primary.mux.ServeHTTP(deltaRigWriter{w, r}, req)
	}))
	t.Cleanup(proxy.Close)
	r.url = proxy.URL
	r.standby = newTestHAHub(t, "standby", "s-tok", HAOptions{Standby: true, PrimaryURL: r.url, PeerToken: "peer"})
	if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "standby", "url": r.standby.ts.URL, "enable": true}); code != http.StatusOK {
		t.Fatalf("add standby: %d %v", code, body)
	}
	return r
}

// pull writes something, lets the standby pull once and checks how it came.
func (r *deltaRig) pull(t *testing.T, want ...string) {
	t.Helper()
	r.n++
	val := strings.Repeat("v", r.n)
	if err := testKVSet(r.primary.ha.db, "delta", val); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.came, r.bytes = nil, 0
	r.mu.Unlock()
	r.standby.ha.standbyPullOnce(context.Background(), r.url)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Equal(r.came, want) {
		t.Fatalf("pull %d came as %q, want %q", r.n, r.came, want)
	}
	if r.cutAt > 0 {
		if r.bytes <= r.cutAt {
			t.Fatalf("only %d bytes, not cut at %d", r.bytes, r.cutAt)
		}
		return
	}
	if r.fails {
		return
	}
	r.checkSnapshot(t, val)
}

// checkSnapshot opens the snapshot a takeover would use.
func (r *deltaRig) checkSnapshot(t *testing.T, val string) {
	t.Helper()
	ha := r.standby.ha
	if _, ok := ha.verifyLocalStandbySnapshot(t.Context(), ha.standbySnapPath, ha.standbySnapSHA, true); !ok {
		t.Fatal("the snapshot of the standby is not intact")
	}
	copied := filepath.Join(t.TempDir(), "herd.db")
	must(t, copyFileNoSymlink(ha.standbySnapPath, copied, 0o600))
	db, err := openDB(copied)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := testKVGet(db, "delta"); got != val {
		t.Fatalf("the standby has %q, want %q", got, val)
	}
}

func (r *deltaRig) kept(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(r.primary.dir, haDeltaDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestHADeltaSendsOnlyTheChanges(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	whole := r.bytes
	for range 4 {
		r.pull(t, "changes")
		if r.bytes*5 > whole {
			t.Errorf("changes take %d bytes, whole %d", r.bytes, whole)
		}
		if kept := r.kept(t); len(kept) != 2 {
			t.Errorf("keeps %q, want two snapshots", kept)
		}
	}
}

func TestHADeltaFallsBackToTheWholeSnapshot(t *testing.T) {
	eachKept := func(t *testing.T, r *deltaRig, do func(string) error) {
		t.Helper()
		for _, f := range r.kept(t) {
			if err := do(f); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		disturb func(*testing.T, *deltaRig)
		pulls   [][]string
	}{
		"primary kept nothing": {func(t *testing.T, r *deltaRig) { eachKept(t, r, os.Remove) }, [][]string{{"whole"}}},
		"kept snapshot is damaged": {func(t *testing.T, r *deltaRig) {
			eachKept(t, r, func(f string) error {
				b, err := os.ReadFile(f)
				if err != nil {
					return err
				}
				for i := range b {
					b[i] ^= byte(i / 7)
				}
				return os.WriteFile(f, b, 0o600)
			})
		}, [][]string{{"changes", "whole"}}},
		"standby's snapshot is damaged": {func(t *testing.T, r *deltaRig) {
			if err := os.WriteFile(r.standby.ha.standbySnapPath, []byte("damaged"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, [][]string{{"whole"}}},
		"primary is too old or a proxy drops the header": {func(t *testing.T, r *deltaRig) {
			r.ask = func(req *http.Request) { req.Header.Del(haDeltaHeader); r.ask = nil }
		}, [][]string{{"whole"}, {"whole"}}}, // the first of these was not kept
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeltaRig(t)
			r.pull(t, "whole")
			r.pull(t, "changes")
			c.disturb(t, r)
			for _, came := range c.pulls {
				r.pull(t, came...)
			}
			r.pull(t, "changes")
		})
	}
}

func TestHADeltaOldStandbyGetsWholeSnapshots(t *testing.T) {
	r := newDeltaRig(t)
	r.ask = func(req *http.Request) { req.Header.Del(haDeltaHeader) }
	r.pull(t, "whole")
	r.pull(t, "whole")
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q for nobody", kept)
	}
}

func TestHADeltaBrokenConnection(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")
	last := strings.Repeat("v", r.n)
	for _, at := range []int{1, r.bytes / 2} {
		r.cutAt = at
		r.pull(t, "changes")
		r.checkSnapshot(t, last) // the one from before
	}
	r.cutAt = 0
	r.pull(t, "changes") // still from the same snapshot, not whole
	left, err := filepath.Glob(filepath.Join(r.standby.dir, haStandbySubdir, ".tmp-*"))
	if err != nil || len(left) != 0 {
		t.Errorf("left behind: %q %v", left, err)
	}
}

func TestHADeltaProgramFails(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	last := strings.Repeat("v", r.n)
	real := executablePath
	t.Cleanup(func() { executablePath = real })
	executablePath = func() (string, error) { return "/bin/false", nil }
	r.fails = true
	r.pull(t, "changes")
	r.checkSnapshot(t, last)
	r.fails = false
	r.pull(t, "whole") // does not try the same again
	executablePath = real
	r.pull(t, "changes")
}

func TestHADeltaKeepsNothingOnAFullDisk(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	real := haDeltaFreeGB
	t.Cleanup(func() { haDeltaFreeGB = real })
	haDeltaFreeGB = func(string) int64 { return haDeltaMinFreeGB - 1 }
	r.pull(t, "changes")
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q", kept)
	}
	r.pull(t, "whole")
	r.pull(t, "whole")
	haDeltaFreeGB = real
	r.pull(t, "whole")
	r.pull(t, "changes")
}

func TestHADeltaAfterRestart(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")

	// Killed while it made a snapshot, again and again.
	for _, name := range []string{"1", "2"} {
		dir := filepath.Join(r.primary.dir, haDeltaDir, haSnapTempPrefix+name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "herd.db"), []byte("part"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(h *testHAHub, opts HAOptions) {
		ha := newHAManager(h.srv, h.ha.db, h.dir, opts)
		ha.nowFn = h.ha.nowFn
		h.ha, h.srv.ha = ha, ha
	}
	restart(r.primary, HAOptions{PeerToken: "peer"})
	if kept := r.kept(t); len(kept) != 2 {
		t.Errorf("after the restart: %q, want the two snapshots", kept)
	}
	r.pull(t, "changes")
	restart(r.standby, HAOptions{Standby: true, PrimaryURL: r.url, PeerToken: "peer"})
	r.pull(t, "changes")
}

func TestHADeltaAfterSwitching(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")
	do := func(action string) {
		t.Helper()
		if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action}); code != http.StatusOK {
			t.Fatalf("%s: %d %v", action, code, body)
		}
	}
	do("drill")
	if got := testKVGet(r.standby.ha.db, "delta"); got != "vv" {
		t.Fatalf("after the drill: %q", got)
	}
	if err := testKVSet(r.standby.ha.db, "switched", "kept"); err != nil {
		t.Fatal(err)
	}
	do("failback")
	if got := testKVGet(r.primary.ha.db, "switched"); got != "kept" {
		t.Fatalf("after the failback: %q", got)
	}
	r.pull(t, "whole") // a new epoch
	r.pull(t, "changes")

	if err := r.primary.ha.DeleteWarmStandby(r.primary.ha.cfg.ActiveWarmID); err != nil {
		t.Fatal(err)
	}
	r.primary.ha.tidyDeltaBases()
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q without a standby", kept)
	}
}
