package duomu

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func dumpKV(t *testing.T, db *sql.DB) (out []string) {
	t.Helper()
	rows, err := db.Query("SELECT k, v FROM kv WHERE k LIKE 'live%' ORDER BY k")
	must(t, err)
	defer rows.Close()
	for rows.Next() {
		var k, v string
		must(t, rows.Scan(&k, &v))
		out = append(out, k+"="+v)
	}
	must(t, rows.Err())
	return out
}

// sendsLastData tells that a switch gets data by this after the writes stopped,
// with a copy made before or without.
func sendsLastData(req *http.Request) bool {
	switch req.URL.Path {
	case "/api/ha/sync/push", "/api/ha/sync/snapshot", haLiveFinishPath:
		return true
	case haLivePath:
		return req.URL.Query().Has("final")
	}
	return false
}

// noCopyBefore makes both hubs of a version that sends all after the stop.
func noCopyBefore(w http.ResponseWriter, req *http.Request) bool {
	if !strings.HasPrefix(req.URL.Path, haLivePath) {
		return false
	}
	http.NotFound(w, req)
	return true
}

func liveDirs(t *testing.T, r *keysRig) {
	t.Helper()
	for _, h := range []*testHAHub{r.primary, r.standby} {
		if left, err := os.ReadDir(filepath.Join(h.dir, haStandbySubdir, haLiveDir)); err == nil && len(left) > 0 {
			t.Fatalf("%s: %v is left", h.dir, left)
		}
	}
}

// Writes go on during the copy, and each one that was answered is there after the
// switch, both ways.
func TestHALiveSwitchKeepsEveryWrite(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	var log = captureHALog(t)
	hub, other := r.primary, r.standby
	for round, action := range []string{"drill", "failback", "drill", "failback"} {
		var (
			wg   sync.WaitGroup
			stop atomic.Bool
			done = make([][]string, 3)
		)
		for w := range done {
			wg.Go(func() {
				for n := 0; !stop.Load(); n++ {
					k, v := fmt.Sprintf("live-%d-%d-%05d", round, w, n), strings.Repeat(fmt.Sprint(n%10), 1+n%3000)
					if code, _ := hub.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": k, "val": v}); code == http.StatusOK {
						done[w] = append(done[w], k+"="+v)
					}
					// Keep writing throughout the copy without exhausting the WAL
					// limit on a slow test host.
					time.Sleep(5 * time.Millisecond)
				}
			})
		}
		time.Sleep(50 * time.Millisecond)
		code, body := r.tryFailover(t, action)
		stop.Store(true)
		wg.Wait()
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", action, code, body)
		}
		if hub.ha.AcceptsBusinessWrites() || !other.ha.AcceptsBusinessWrites() {
			t.Fatal(action, "not switched")
		}
		got := dumpKV(t, other.ha.db)
		for _, d := range done {
			if len(d) == 0 {
				t.Fatal("the test needs writes during the switch")
			}
			for _, want := range d {
				if _, ok := slices.BinarySearch(got, want); !ok {
					t.Fatalf("%s lost %.40s", action, want)
				}
			}
		}
		if before := dumpKV(t, hub.ha.db); !slices.Equal(before, got) {
			t.Fatalf("%s: %d entries before, %d after", action, len(before), len(got))
		}
		must(t, verifySQLiteQuickCheck(t.Context(), filepath.Join(other.dir, "herd.db")))
		if names := stepNames(r.primary.ha.Status().SwitchTimings[action].Steps); slices.Contains(names, "build") {
			t.Fatalf("%s sent all of it after the stop: %v\n%s", action, names, log)
		}
		liveDirs(t, r)
		hub, other = other, hub
	}
}

// Whatever goes wrong with the log, the hub that wrote goes on, and nothing of
// the other one is left half done.
func TestHALiveSwitchGoesBackIfTheLogIsNotGood(t *testing.T) {
	for _, action := range []string{"drill", "failback"} {
		for name, spoil := range map[string]func(http.ResponseWriter, *http.Request) bool{
			"refused": func(w http.ResponseWriter, _ *http.Request) bool {
				http.Error(w, "no", http.StatusBadGateway)
				return true
			},
			"cut off": func(w http.ResponseWriter, _ *http.Request) bool { panic(http.ErrAbortHandler) },
		} {
			t.Run(action+", "+name, func(t *testing.T) {
				r := newKeysRig(t)
				r.sync(t)
				hub, other := r.primary, r.standby
				if action == "failback" {
					r.failover(t, "drill")
					hub, other = other, hub
				}
				must(t, testKVSet(hub.ha.db, "live", "before"))
				var good atomic.Bool
				r.answer = func(w http.ResponseWriter, req *http.Request) bool {
					return !good.Load() && req.URL.Path == haLivePath && sendsLastData(req) && spoil(w, req)
				}
				if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action}); code == http.StatusOK {
					t.Fatal(body)
				}
				if !hub.ha.AcceptsBusinessWrites() || other.ha.AcceptsBusinessWrites() {
					t.Fatal("the hub that wrote does not go on")
				}
				must(t, testKVSet(hub.ha.db, "live", "after"))
				liveDirs(t, r)
				good.Store(true)
				if action == "drill" {
					r.sync(t)
				}
				r.failover(t, action)
				if got := testKVGet(other.ha.db, "live"); got != "after" {
					t.Fatalf("got %q", got)
				}
			})
		}
	}
}

// Only the first request to an older peer can select the full transfer.
func TestHALiveSwitchWithoutACopy(t *testing.T) {
	for _, path := range []string{haLivePreparePath, haLivePath} {
		r := newKeysRig(t)
		r.sync(t)
		var missing atomic.Bool
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path != path || (path == haLivePath && (req.URL.Query().Has("id") || r.primary.ha.AcceptsBusinessWrites())) {
				return false
			}
			missing.Store(true)
			http.NotFound(w, req)
			return true
		}
		must(t, testKVSet(r.primary.ha.db, "live", "old way"))
		r.failover(t, "drill")
		if got := testKVGet(r.standby.ha.db, "live"); got != "old way" {
			t.Fatalf("got %q", got)
		}
		r.failover(t, "failback")
		if !missing.Load() || !r.primary.ha.AcceptsBusinessWrites() {
			t.Fatalf("did not switch back with %s missing", path)
		}
	}
}

func TestHALiveCopyChecks(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	src, dst := r.primary.ha, r.standby.ha
	peer := dst.opts.PrimaryURL
	prepare := func() *haLiveCopy {
		t.Helper()
		must(t, dst.prepareLive(context.Background(), peer, dst.PeerToken()))
		c := *dst.liveCopy
		return &c
	}
	c := prepare()
	must(t, testKVSet(src.db, "live", "more"))
	if _, _, _, err := c.getLog(t.Context(), dst.transferClient(), map[string][]string{"final": {"1"}}); err == nil || !strings.Contains(err.Error(), "still takes writes") {
		t.Fatal("the last log came while writes go on:", err)
	}
	if _, _, _, err := c.getLog(t.Context(), dst.transferClient(), map[string][]string{"sum": {"other"}}); err == nil {
		t.Fatal("a damaged copy is taken")
	}
	_, frames, _, err := c.getLog(t.Context(), dst.transferClient(), map[string][]string{})
	must(t, err)
	if frames == 0 {
		t.Fatal("no changes")
	}
	if err := c.applyLog(t.Context(), frames+1); err == nil {
		t.Fatal("a log that lacks changes is taken")
	}
	c = prepare()
	must(t, testKVSet(src.db, "live", "yet more"))
	_, frames, _, err = c.getLog(t.Context(), dst.transferClient(), map[string][]string{})
	must(t, err)
	c.log[len(c.log)-100] ^= 1
	if err := c.applyLog(t.Context(), frames); err == nil {
		t.Fatal("a damaged log is taken")
	}
	first := src.live.id
	c = prepare()
	if src.live.id == first {
		t.Fatal("the copy before goes on")
	}
	src.closeLive("")
	if _, _, _, err := c.getLog(t.Context(), dst.transferClient(), map[string][]string{}); err == nil {
		t.Fatal("a copy that ended is taken")
	}
	dst.dropLiveCopy()
	liveDirs(t, r)
}

// SQLite would wait for the copy, and keep all writes waiting, so the log is not
// started over while there is one.
func TestHALiveCopyKeepsNobodyWaiting(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	src := r.primary.ha
	sup := &Super{s: r.primary.srv, db: src.db}
	must(t, r.standby.ha.prepareLive(t.Context(), r.standby.ha.opts.PrimaryURL, "peer"))
	must(t, testKVSet(src.db, "live", "more"))
	started := time.Now()
	res, err := sup.mergeWAL("TRUNCATE")
	must(t, err)
	if took := time.Since(started); took > time.Second || res.Log == 0 {
		t.Fatalf("%v after %s", res, took)
	}
	if mode, _, _ := sup.maybeCheckpointWALWith(time.Now(), 1, 1); mode != "PASSIVE" {
		t.Fatal(mode)
	}
	src.closeLive("")
	res, err = sup.mergeWAL("TRUNCATE")
	must(t, err)
	if res.Log != 0 {
		t.Fatalf("the log goes on without a copy: %v", res)
	}
}

// Files that came while the standby was writing are fetched before the stop.
func TestHALiveSwitchGetsUploadsBefore(t *testing.T) {
	r := newKeysRig(t)
	r.sync(t)
	r.failover(t, "drill")
	url, rel := writeTimedUpload(t, r.standby.dir, "20261231", "abc125-term.png", 9, time.Now())
	must(t, testKVSet(r.standby.ha.db, "saved_prompts", url))
	var early, late atomic.Int32
	r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
		if q := req.URL.Query(); req.URL.Path == haUploadsPath && q.Has("file") {
			if q.Has("final") {
				late.Add(1)
			} else {
				early.Add(1)
			}
		}
		return false
	}
	r.failover(t, "failback")
	if early.Load() != 1 || late.Load() != 0 {
		t.Fatalf("%d files before the stop, %d after", early.Load(), late.Load())
	}
	assertFileExists(t, filepath.Join(r.primary.dir, "uploads", rel), true)
}

func TestHALivePrepareFailureKeepsWriter(t *testing.T) {
	for _, action := range []string{"drill", "failback"} {
		for _, stage := range []string{"database", "log", "uploads"} {
			t.Run(action+"/"+stage, func(t *testing.T) {
				r := newKeysRig(t)
				r.sync(t)
				writer, passive := r.primary, r.standby
				if action == "failback" {
					r.failover(t, "drill")
					writer, passive = passive, writer
				}
				epoch := r.primary.ha.Status().Lease.Epoch
				var injected, final atomic.Bool
				r.answer = func(w http.ResponseWriter, req *http.Request) bool {
					if sendsLastData(req) {
						final.Store(true)
					}
					if !(stage == "database" && req.URL.Path == haLivePath && !req.URL.Query().Has("id") ||
						stage == "log" && req.URL.Path == haLivePath && req.URL.Query().Has("id") ||
						stage == "uploads" && req.URL.Path == haUploadsPath) {
						return false
					}
					injected.Store(true)
					st := r.primary.ha.Status()
					if st.Failover.State != "preparing" || st.Failover.Action != action || !writer.ha.AcceptsBusinessWrites() || passive.ha.AcceptsBusinessWrites() {
						t.Errorf("preparing: %+v", st.Failover)
					}
					if stage == "log" {
						http.NotFound(w, req)
					} else {
						http.Error(w, "failed", http.StatusBadGateway)
					}
					return true
				}
				stream := stage == "log"
				code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action, "keep_alive": stream})
				if !injected.Load() || final.Load() || !strings.Contains(fmt.Sprint(body["error"]), "try again") ||
					(stream && (code != 200 || body["ok"] != false || body["prepare_error"] == nil)) || (!stream && (code != 409 || body["code"] != "prepare_failed")) {
					t.Fatalf("%d %v, injected=%v final=%v", code, body, injected.Load(), final.Load())
				}
				st := r.primary.ha.Status()
				if st.Failover.State == "preparing" || st.Lease.Epoch != epoch || !takesWrites(t, writer) || takesWrites(t, passive) {
					t.Fatal(st.Failover)
				}
				r.answer = nil
				r.failover(t, action)
			})
		}
	}
}
