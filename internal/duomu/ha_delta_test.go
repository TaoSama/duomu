package duomu

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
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
	stuck := filepath.Join(t.TempDir(), "stuck")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\nexec sleep 20\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, program := range map[string]string{"fails": "/bin/false", "is stuck": stuck} {
		t.Run(name, func(t *testing.T) {
			r := newDeltaRig(t)
			r.pull(t, "whole")
			exe, limit := executablePath, haDeltaTimeout
			t.Cleanup(func() { executablePath, haDeltaTimeout = exe, limit })
			executablePath = func() (string, error) { return program, nil }
			haDeltaTimeout = 200 * time.Millisecond
			start := time.Now()
			r.pull(t, "whole") // at once, not with the next sync
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("waited %v", took)
			}
			if kept := r.kept(t); len(kept) != 0 {
				t.Errorf("keeps %q, would try again with the next sync", kept)
			}
			executablePath, haDeltaTimeout = exe, limit
			r.pull(t, "whole")
			r.pull(t, "changes")
		})
	}
}

// As when the disk has no inodes left.
func TestHADeltaNoFileForTheChanges(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")
	free := haDeltaFreeGB
	t.Cleanup(func() { haDeltaFreeGB = free })
	haDeltaFreeGB = func(dir string) int64 { // the snapshot is there, the file is next
		made, err := filepath.Glob(filepath.Join(dir, haSnapTempPrefix+"*"))
		if err != nil {
			t.Error(err)
		}
		for _, d := range made {
			if err := os.Mkdir(filepath.Join(d, "changes"), 0o700); err != nil {
				t.Error(err)
			}
		}
		return free(dir)
	}
	r.pull(t, "whole")
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q, would try again with the next sync", kept)
	}
	haDeltaFreeGB = free
	r.pull(t, "whole")
	r.pull(t, "changes")
}

// The standby or a proxy may give up before the time for the changes is over.
func TestHADeltaStandbyGivesUpWaiting(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	exe := executablePath
	t.Cleanup(func() { executablePath = exe })
	giveUp := func() {}
	executablePath = func() (string, error) { giveUp(); return exe() }
	r.ask = func(req *http.Request) {
		ctx, cancel := context.WithCancel(req.Context())
		giveUp = cancel
		*req = *req.WithContext(ctx)
	}
	r.pull(t, "whole")
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q, would try again with the next sync", kept)
	}
}

func TestHADeltaKeepsNothingOnAFullDisk(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")
	real := haDeltaFreeGB
	t.Cleanup(func() { haDeltaFreeGB = real })
	full := func(string) int64 { return haDeltaMinFreeGB - 1 }
	keepsNothing := func(when string) {
		t.Helper()
		if kept := r.kept(t); len(kept) != 0 {
			t.Errorf("%s: keeps %q", when, kept)
		}
	}
	again := func() { // and the disk is fine
		t.Helper()
		haDeltaFreeGB = real
		r.pull(t, "whole")
		r.pull(t, "changes")
		if kept := r.kept(t); len(kept) != 2 {
			t.Fatalf("keeps %q, want two snapshots", kept)
		}
		haDeltaFreeGB = full
	}

	haDeltaFreeGB = full
	r.primary.ha.tidyDeltaBases()
	keepsNothing("between two syncs")

	again()
	if _, same, err := r.primary.ha.buildVersionedDBSnapshotFile(t.Context(), r.standby.ha.standbySnapSHA, 0); err != nil || !same {
		t.Fatalf("not modified: %v %v", same, err)
	}
	keepsNothing("nothing new to send")

	again()
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // stands for a disk without room for another snapshot
	if _, _, err := r.primary.ha.buildVersionedDBSnapshotFile(ctx, "", 0); err == nil {
		t.Fatal("made a snapshot")
	}
	keepsNothing("before a new snapshot")

	again()
	r.pull(t, "whole")
	keepsNothing("after a new snapshot")
	r.pull(t, "whole")
}

// The most there may be on the disk: a sync has one kept snapshot and the new
// one, a cold backup two kept ones and its own.
func TestHADeltaDiskNeeded(t *testing.T) {
	r := newDeltaRig(t)
	r.pull(t, "whole")
	r.pull(t, "changes")
	ha := r.primary.ha
	have := r.standby.ha.standbySnapSHA
	must(t, testKVSet(ha.db, "delta", "new"))
	snap, _, err := ha.buildVersionedDBSnapshotFile(t.Context(), `"`+have+`"`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if kept := r.kept(t); len(kept) != 2 || !slices.Contains(kept, filepath.Join(r.primary.dir, haDeltaDir, have)) {
		t.Errorf("there are %q, want the one of the standby and the new one", kept)
	}
	snap.cleanup()

	ha.snapshotGenMu.Lock() // a sync makes its snapshot
	builds := ha.snapshotBuilds.Load()
	done := make(chan error, 1)
	go func() { _, _, err := ha.buildColdBackupBundle(t.Context()); done <- err }()
	select {
	case err := <-done:
		ha.snapshotGenMu.Unlock()
		t.Fatalf("the cold backup did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
		if ha.snapshotBuilds.Load() != builds {
			t.Error("the cold backup made its snapshot at the same time")
		}
	}
	ha.snapshotGenMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if kept := r.kept(t); len(kept) != 1 {
		t.Errorf("the cold backup leaves %q, want only the kept one", kept)
	}
}

// diskInUse is the size of the files in dir, with those that are deleted but
// still open.
func diskInUse(t *testing.T, dir string) (total int64) {
	t.Helper()
	seen := map[uint64]bool{}
	add := func(path string) {
		if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() { // or it is gone by now
			if st := fi.Sys().(*syscall.Stat_t); !seen[st.Ino] {
				seen[st.Ino] = true
				total += fi.Size()
			}
		}
	}
	for _, pattern := range []string{"*", "*/*"} {
		files, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			t.Error(err)
		}
		for _, f := range files {
			add(f)
		}
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Error(err)
	}
	for _, fd := range fds {
		link := filepath.Join("/proc/self/fd", fd.Name())
		if to, err := os.Readlink(link); err == nil && strings.HasPrefix(to, dir) {
			add(link)
		}
	}
	return total
}

// Two kept snapshots, the one of a cold backup and the changes. Not a 4th.
func TestHADeltaDiskPeak(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc")
	}
	for name, c := range map[string]struct {
		allNew    bool // no part of the database is the same
		diskFills bool // while the snapshot is made
		want      string
	}{
		"as usual":                      {want: "changes"},
		"all is new":                    {allNew: true, want: "whole"},
		"the disk fills up":             {diskFills: true, want: "whole"},
		"all is new, the disk fills up": {allNew: true, diskFills: true, want: "whole"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeltaRig(t)
			ha := r.primary.ha
			fill := func() {
				noise := make([]byte, 8<<20)
				if _, err := rand.Read(noise); err != nil {
					t.Fatal(err)
				}
				must(t, testKVSet(ha.db, "noise", string(noise)))
			}
			fill()
			r.pull(t, "whole")
			r.pull(t, "changes")
			fi, err := os.Stat(r.standby.ha.standbySnapPath)
			must(t, err)

			if c.allNew {
				fill()
			}
			free := haDeltaFreeGB
			t.Cleanup(func() { haDeltaFreeGB = free })
			dir := filepath.Join(r.primary.dir, haDeltaDir)
			if c.diskFills {
				haDeltaFreeGB = func(path string) int64 {
					if path == r.primary.dir {
						return haDeltaMinFreeGB
					}
					return haDeltaMinFreeGB - 1
				}
			}
			stop, peak, cold := make(chan struct{}), make(chan int64), make(chan error)
			go func() {
				var top int64
				for {
					top = max(top, diskInUse(t, dir))
					select {
					case <-stop:
						peak <- top
						return
					case <-time.After(time.Millisecond):
					}
				}
			}()
			go func() {
				for {
					if _, err := ha.buildConsistentDBSnapshot(context.Background()); err != nil {
						cold <- err
						return
					}
					select {
					case <-stop:
						cold <- nil
						return
					default:
					}
				}
			}()
			r.pull(t, c.want)
			close(stop)
			if err := <-cold; err != nil {
				t.Error(err)
			}
			copies := float64(<-peak) / float64(fi.Size())
			t.Logf("%.2f times the snapshot", copies)
			if copies > 3+1.0/haDeltaMaxPart+0.1 {
				t.Errorf("the disk needs %.2f times the snapshot", copies)
			}
		})
	}
}

func TestHADeltaLeavesOtherFilesAlone(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	fill := func(t *testing.T, dir string) (files []string) {
		t.Helper()
		for _, name := range []string{sha, haSnapTempPrefix + "12/herd.db", "notes.txt", haSnapTempPrefix + "mine/a", haSnapTempPrefix + "34", "sub/" + sha} {
			f := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		return files
	}
	check := func(t *testing.T, files []string, gone int) {
		t.Helper()
		for i, f := range files {
			if _, err := os.Stat(f); (err != nil) != (i < gone) {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
	clean := func(m *haManager) {
		m.cleanDeltaDir()
		m.tidyDeltaBases()
	}
	t.Run("the folder is a link", func(t *testing.T) {
		elsewhere, data := t.TempDir(), t.TempDir()
		files := fill(t, elsewhere)
		if err := os.Symlink(elsewhere, filepath.Join(data, haDeltaDir)); err != nil {
			t.Fatal(err)
		}
		m := &haManager{dataDir: data, role: "primary"}
		clean(m)
		check(t, files, 0)
		if _, err := m.keepDeltaBase(versionedSnapshotFile{}, sha); err == nil {
			t.Error("uses the link")
		}
		check(t, files, 0)
	})
	t.Run("in the folder", func(t *testing.T) {
		elsewhere, data := t.TempDir(), t.TempDir()
		dir := filepath.Join(data, haDeltaDir)
		files := fill(t, dir)
		outside := fill(t, elsewhere)
		links := []string{filepath.Join(dir, strings.Repeat("cd", 32)), filepath.Join(dir, haSnapTempPrefix+"56")}
		for i, to := range []string{outside[0], elsewhere} {
			if err := os.Symlink(to, links[i]); err != nil {
				t.Fatal(err)
			}
		}
		clean(&haManager{dataDir: data, role: "primary"})
		check(t, files, 2) // the snapshot and the unfinished one
		check(t, append(outside, links...), 0)
	})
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

	if err := r.primary.ha.DeleteWarmStandby(r.primary.ha.cfg.ActiveWarmID, false); err != nil {
		t.Fatal(err)
	}
	r.primary.ha.tidyDeltaBases()
	if kept := r.kept(t); len(kept) != 0 {
		t.Errorf("keeps %q without a standby", kept)
	}
}
