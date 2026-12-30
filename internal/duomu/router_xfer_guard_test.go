package duomu

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

// failingDisk stands for a body that cannot be written on: the copy ends with
// the error a full disk gives.
type failingDisk struct {
	io.ReadCloser
	full *atomic.Bool
}

func (b failingDisk) Read(p []byte) (int, error) {
	if b.full.Load() {
		return 0, &fs.PathError{Op: "write", Path: "part", Err: syscall.ENOSPC}
	}
	return b.ReadCloser.Read(p)
}

// A disk that fills up in the middle of a chunk stops the transfer at once
// and is reported, whichever side writes and also without ranges.
func TestRouterXferDiskFillsUpWhileWriting(t *testing.T) {
	for _, side := range []string{"node", "hub"} {
		t.Run(side, func(t *testing.T) {
			var full atomic.Bool
			var tries atomic.Int32
			full.Store(true)
			sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if isRouterChunk(r) {
						tries.Add(1)
					}
					if r.Method == http.MethodPut {
						r.Body = failingDisk{r.Body, &full}
					}
					next.ServeHTTP(w, r)
				})
			})
			from, to, name := hub, node, "mac"
			if side == "hub" {
				from, to, name = node, hub, hubLabel
				faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
					if !isRouterChunk(r) {
						return next.RoundTrip(r)
					}
					r = r.Clone(r.Context())
					r.Header.Del("Range") // answered with the whole file
					resp, err := next.RoundTrip(r)
					if err == nil {
						resp.Body = failingDisk{resp.Body, &full}
					}
					return resp, err
				})
			}
			data := largeContent(1, 9<<20)
			writeTestFile(t, from, largeNote, data)
			writeTestFile(t, from, peerNote, []byte("note"))
			background := context.WithValue(t.Context(), routerBackgroundSync{}, true)
			for range 3 {
				if err := sp.syncRouterWith(background, "mac"); err == nil {
					t.Fatal("synced to a full disk")
				}
			}
			if got := tries.Load(); got != 1 {
				t.Errorf("%d tries, want 1", got)
			}
			if got := routerNotices(sp, "空间不足"); len(got) != 1 || !strings.HasPrefix(got[0], name+" ") {
				t.Errorf("notices: %q", got)
			}
			readTestFile(t, to, peerNote)
			full.Store(false)
			mustSyncRouter(t, sp)
			if !bytes.Equal(readTestFile(t, to, largeNote), data) {
				t.Fatal("not synced after the disk was cleaned")
			}
		})
	}
}

// The staging directories share one quota: old content of any of them makes
// room, content in use never does.
func TestXferStageQuotaCountsEveryDirectory(t *testing.T) {
	quota := xferStageQuota
	xferStageQuota = 10<<20 + 4<<10 // and the session records
	t.Cleanup(func() { xferStageQuota = quota })
	root := filepath.Join(t.TempDir(), ".xfer")
	var m xferUploadManager
	put := func(dir, id string, age time.Duration) string {
		t.Helper()
		p := filepath.Join(root, dir, id+".part")
		must(t, os.MkdirAll(filepath.Dir(p), 0o700))
		must(t, os.WriteFile(p, make([]byte, 3<<20), 0o600))
		at := time.Now().Add(-age)
		must(t, os.Chtimes(p, at, at))
		return p
	}
	session := func(dir, key string, age time.Duration) string {
		t.Helper()
		stage := filepath.Join(root, dir)
		must(t, os.MkdirAll(stage, 0o700))
		at := time.Now().Add(-age)
		meta := xferSessionMeta{ID: xferSessionID(dir, "o", key, key, 3<<20, ""), Scope: dir, Owner: "o", Key: key, Name: key, Size: 3 << 20, UpdatedAt: at}
		must(t, writeXferMeta(stage, meta))
		part, err := xferSessionPart(stage, meta, 3<<20)
		must(t, err)
		must(t, os.WriteFile(part.path, make([]byte, 3<<20), 0o600))
		return part.path
	}
	there := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	busyID, oldID := hex.EncodeToString(make([]byte, 32)), strings.Repeat("1", 64)
	busy := put("copy", busyID, 5*time.Hour) // the oldest, but being pulled
	unlock, err := m.acquire(t.Context(), filepath.Join(root, "copy")+"\x00"+busyID)
	must(t, err)
	defer unlock()
	old := put(routerPullScope, oldID, 4*time.Hour)
	between := session("uploads", "between", time.Second) // no request right now
	stage := filepath.Join(root, routerXferScope)
	release, err := m.reserveSpace(stage, filepath.Join(stage, "new.part"), 4<<20)
	if err != nil {
		t.Fatalf("9 MiB staged in three directories, 3 of them idle: %v", err)
	}
	release()
	if there(old) || !there(busy) || !there(between) {
		t.Fatalf("idle kept %v, pulled kept %v, uploaded kept %v", there(old), there(busy), there(between))
	}
	idle := session("uploads", "idle", time.Hour)
	if _, err = m.reserveSpace(stage, filepath.Join(stage, "new.part"), 8<<20); !errors.Is(err, errXferQuotaExceeded) {
		t.Fatalf("over the quota with content in use: %v", err)
	}
	if there(idle) || !there(busy) || !there(between) {
		t.Fatalf("idle kept %v, pulled kept %v, uploaded kept %v", there(idle), there(busy), there(between))
	}
}

// The sync endpoints of a node answer its hub only. The hub does not pass
// them on for other clients, whatever computer the address names.
func TestRouterXferIsNotForwarded(t *testing.T) {
	bindXferTestHome(t, t.TempDir())
	node := (&Server{node: true, home: t.TempDir()}).NodeRoutes()
	var reached []string
	herdr, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.Method+" "+r.URL.Path)
		node.ServeHTTP(w, r)
	}), false)
	hub := &Server{herdr: herdr, token: "tok", home: t.TempDir(), dataDir: t.TempDir(), web: fstest.MapFS{}}
	routes := hub.Routes()
	id := strings.Repeat("a", 32) + "@" + machine.ID
	for _, c := range []struct{ method, path string }{
		{"POST", "sessions?machine=" + machine.ID},
		{"GET", "sessions/" + id},
		{"PUT", "sessions/" + id + "?offset=0"},
		{"DELETE", "sessions/" + id},
		{"POST", "sessions/" + id + "/commit"},
	} {
		r := httptest.NewRequest(c.method, routerXferPath+c.path, strings.NewReader("{}"))
		r.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	for _, r := range reached {
		if strings.Contains(r, routerXferPath) {
			t.Errorf("reached the node: %s", r)
		}
	}
	w := httptest.NewRecorder()
	node.ServeHTTP(w, httptest.NewRequest("POST", routerXferPath+"sessions/"+strings.Repeat("a", 32)+"/commit", strings.NewReader("{}")))
	if w.Code == http.StatusMethodNotAllowed || !strings.Contains(w.Body.String(), "upload session not found") {
		t.Fatalf("the hub's own request: %d %s", w.Code, w.Body)
	}
}

// Killed while publishing, a node leaves nothing beside the file: what is
// staged stays in the staging area, where it expires.
func TestPlaceRouterFileLeavesNothingBeside(t *testing.T) {
	home := t.TempDir()
	stage := filepath.Join(home, ".xfer", routerXferScope)
	staged, full := filepath.Join(stage, strings.Repeat("a", 64)+".part"), filepath.Join(home, "router", largeNote)
	must(t, os.MkdirAll(stage, 0o700))
	must(t, os.MkdirAll(filepath.Dir(full), 0o700))
	must(t, os.WriteFile(staged, []byte("new"), 0o600))
	stop := errors.New("killed here")
	err := placeRouterFile(full, routerFile{staged: staged}, func(tmp, _ string) error {
		beside, err := os.ReadDir(filepath.Dir(full))
		must(t, err)
		if len(beside) != 0 {
			t.Errorf("beside the file: %v", beside)
		}
		if tmp == staged {
			t.Error("still under the name that a transfer resumes and writes to")
		}
		// Left behind long enough, it goes away.
		old := time.Now().Add(-2 * xferTTL)
		must(t, os.Chtimes(tmp, old, old))
		(&xferUploadManager{}).maybeClean(stage, true)
		if _, err := os.Lstat(tmp); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("not cleaned up: %v", err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

// One failed sync is only logged. A computer that keeps failing to read or
// write is named once, over restarts too, until a sync goes through again.
func TestRouterStorageErrorIsTold(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	for _, side := range []string{"node", "hub", "node folder"} {
		t.Run(side, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, name, locked := hub, "mac", routerStageDir(node, routerXferScope)
			switch side {
			case "hub":
				from, name, locked = node, hubLabel, routerStageDir(hub, routerPullScope)
			case "node folder":
				locked = filepath.Join(node, "memory", "locked")
			}
			must(t, os.MkdirAll(locked, 0o700))
			mode := func(m os.FileMode) { t.Helper(); must(t, os.Chmod(locked, m)) }
			t.Cleanup(func() { mode(0o700) })
			said := func(want int) {
				t.Helper()
				got := routerNotices(sp, "读写文件出错")
				if len(got) != want || want > 0 && !strings.HasPrefix(got[0], name+" ") {
					t.Fatalf("notices: %q, want %d", got, want)
				}
			}
			fail := func(n int) {
				t.Helper()
				for range n {
					if err := sp.syncRouter(t.Context()); err == nil {
						t.Fatal("synced without access")
					}
				}
			}
			writeTestFile(t, from, largeNote, largeContent(1, 9<<20))
			mode(0)
			fail(2)
			said(0)
			fail(1)
			said(1)
			fail(2)
			sp.rsync = routerSync{} // restarted
			fail(4)
			said(1)
			sp.rsync = routerSync{}
			mode(0o700)
			mustSyncRouter(t, sp)
			said(0)
			writeTestFile(t, from, largeNote, largeContent(2, 9<<20))
			mode(0)
			fail(2)
			said(0)
			fail(1)
			said(1)
			var saved int
			must(t, sp.db.QueryRow(`SELECT count(*) FROM entries WHERE data LIKE '%读写文件出错%' AND data LIKE '%"removed":true%'`).Scan(&saved))
			if saved != 1 {
				t.Fatalf("%d notices saved as taken back, want 1", saved)
			}
		})
	}
}

// The hub's own disk may refuse to save the notice: it is saved later, so
// that a restart neither repeats it nor leaves it behind.
func TestRouterStorageNoticeSurvivesAFailedSave(t *testing.T) {
	sp, hub, _ := remoteRig(t)
	writeTestFile(t, hub, largeNote, largeContent(1, 9<<20))
	full := true
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if full && r.Method == http.MethodPut {
			w := httptest.NewRecorder()
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": "no space left on server"})
			return w.Result(), nil
		}
		return next.RoundTrip(r)
	})
	sync := func() {
		t.Helper()
		if err := sp.syncRouter(t.Context()); err == nil {
			t.Fatal("synced to a full disk")
		}
		if got := routerNotices(sp, "空间不足"); len(got) != 1 {
			t.Fatalf("notices: %q", got)
		}
	}
	_, err := sp.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON kv WHEN NEW.k='router_storage' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	must(t, err)
	sync()
	sync()
	_, err = sp.db.Exec(`DROP TRIGGER refuse`)
	must(t, err)
	sync()
	sp.rsync = routerSync{}
	sync()
	sp.rsync = routerSync{}
	full = false
	mustSyncRouter(t, sp)
	if got := routerNotices(sp, "空间不足"); len(got) != 0 {
		t.Fatalf("still said: %q", got)
	}
}

// Moving Duomu away ends the syncs with a computer, and its notice.
func TestRouterStorageNoticeEndsWithTheMove(t *testing.T) {
	sp, _, _ := remoteRig(t)
	must(t, sp.setRouterStorage("mac", "io mac", "mac 读写文件出错"))
	must(t, sp.setRouterStorage("other", "io other", "other 读写文件出错"))
	if got := routerNotices(sp, "读写文件出错"); len(got) != 1 || got[0] != "mac 读写文件出错" {
		t.Fatalf("notices: %q", got)
	}
	sp.rsync = routerSync{}
	sp.mu.Lock()
	sp.setRouterOn("", "")
	sp.mu.Unlock()
	if got := routerNotices(sp, "读写文件出错"); len(got) != 0 {
		t.Fatalf("still said: %q", got)
	}
}

// The same for the ways Duomu really moves: a switch, a cold switch, and back
// to the hub, where no sync comes along later to take the notice back.
func TestRouterStorageNoticeEndsWithARealMove(t *testing.T) {
	isolateHistory(t)
	for _, tc := range []struct {
		name, to string
		cold     bool
	}{{"switch", "new", false}, {"switch home", "", false}, {"cold switch", "new", true}, {"cold switch home", "", true}} {
		t.Run(tc.name, func(t *testing.T) {
			hub, old, dst := newFakeHerdr(t), newFakeHerdr(t), newFakeHerdr(t)
			sp := newRouterTestSuper(t, hub)
			attachFakeRemoteMachine(t, sp, "old", t.TempDir(), "", old, t.TempDir())
			attachFakeRemoteMachine(t, sp, "new", t.TempDir(), "", dst, t.TempDir())
			sp.st.Settings.RouterMachine = "old"
			sp.setRouterOn("old", "")
			must(t, sp.syncRouter(t.Context()))
			told := func(want int) {
				t.Helper()
				if got := routerNotices(sp, "读写文件出错"); len(got) != want {
					t.Fatalf("notices: %q, want %d", got, want)
				}
			}
			// The old computer cannot read its disk any more. The first sync with
			// the new one shows what the move itself left behind.
			var atFirst []string
			var first sync.Once
			remote := sp.s.herdr.remote
			next := remote["new"].client.Transport
			remote["old"].client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				w := httptest.NewRecorder()
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "input/output error"})
				return w.Result(), nil
			})}
			remote["new"].client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/router/files" {
					first.Do(func() { atFirst = routerNotices(sp, "读写文件出错") })
				}
				return next.RoundTrip(r)
			})}
			for range routerIOFailures {
				if err := sp.syncRouter(t.Context()); err == nil {
					t.Fatal("synced with a broken disk")
				}
			}
			told(1)
			if tc.cold {
				settings := sp.st.Settings
				settings.RouterMachine = tc.to
				must(t, sp.planRouterPrimaryRecoveryLocked(settings, "", ""))
				// The sync with the destination takes the notice back as well:
				// one that came after it still has to go.
				for _, f := range []*fakeHerdr{hub, dst} {
					f.onStart = func() { must(t, sp.setRouterStorage("old", "io old", "old 读写文件出错")) }
				}
				must(t, coldRouterPass(t, sp))
			} else {
				// Online, it would have to hand over its files first.
				sp.s.herdr.detach("old", remote["old"])
				if w := requestTestRouterSwitch(sp, tc.to); w.Code != http.StatusAccepted {
					t.Fatalf("switch: %d %s", w.Code, w.Body)
				}
				sp.tick(t.Context())
				waitRouterLaunch(t, sp)
				if len(atFirst) != 0 {
					t.Fatalf("still said after the move: %q", atFirst)
				}
			}
			if got := sp.routerOn(); got != tc.to || hub.count("agent.start")+dst.count("agent.start") != 1 {
				t.Fatalf("Duomu did not move: on %q", got)
			}
			told(0)
		})
	}
}

// Killed between saving the move and taking the notice back.
func TestRouterStorageNoticeEndsAfterARestart(t *testing.T) {
	sp, _, _ := remoteRig(t)
	must(t, sp.setRouterStorage("mac", "io mac", "mac 读写文件出错"))
	_, err := sp.db.Exec(`UPDATE kv SET v='{"machine":""}' WHERE k='router_on'`)
	must(t, err)
	st, err := loadState(sp.db)
	must(t, err)
	again := &Super{s: sp.s, db: sp.db, dir: sp.dir, st: st}
	if got := routerNotices(again, "读写文件出错"); len(got) != 1 {
		t.Fatalf("saved notices: %q", got)
	}
	if got := again.routerOn(); got != "" {
		t.Fatalf("on %q", got)
	}
	if got := routerNotices(again, "读写文件出错"); len(got) != 0 {
		t.Fatalf("still said: %q", got)
	}
}

// A lost connection is not a fault of a disk.
func TestRouterLostConnectionIsNotAStorageError(t *testing.T) {
	sp, hub, _ := remoteRig(t)
	writeTestFile(t, hub, peerNote, []byte("note"))
	faultRouterNode(sp, func(*http.Request, http.RoundTripper) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	for range 5 {
		if err := sp.syncRouter(t.Context()); err == nil {
			t.Fatal("synced without a connection")
		}
	}
	if got := routerNotices(sp, "出错"); len(got) != 0 {
		t.Fatalf("notices: %q", got)
	}
}

// Pulling treats errors as pushing does: a node that cannot read answers 500
// and is asked once, a file that is not the wanted one answers 409.
func TestRouterPullReadErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	sp, _, node := remoteRig(t)
	data := largeContent(1, 9<<20)
	writeTestFile(t, node, largeNote, data)
	digest := hashOf(routerFile{Data: data}, true)
	client := sp.s.herdr.remote["mac"].client
	ask := func(raw, p, sha string) int {
		t.Helper()
		resp, err := client.Get("http://node" + routerPeerURL + raw + "&file=" + p + "&sha=" + sha)
		must(t, err)
		must(t, resp.Body.Close())
		return resp.StatusCode
	}
	for _, raw := range []string{"", "&raw=1"} {
		if got := ask(raw, largeNote, strings.Repeat("0", 64)); got != http.StatusConflict {
			t.Errorf("%s other content: %d, want 409", raw, got)
		}
		if got := ask(raw, "memory/none.bin", digest); got != http.StatusConflict {
			t.Errorf("%s missing: %d, want 409", raw, got)
		}
		must(t, os.Chmod(filepath.Join(node, largeNote), 0))
		if got := ask(raw, largeNote, digest); got != http.StatusInternalServerError {
			t.Errorf("%s unreadable: %d, want 500", raw, got)
		}
		must(t, os.Chmod(filepath.Join(node, largeNote), 0o600))
	}
	tries := 0
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if isRouterChunk(r) {
			tries++
			w := httptest.NewRecorder()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "input/output error"})
			return w.Result(), nil
		}
		return next.RoundTrip(r)
	})
	if err := sp.syncRouter(t.Context()); err == nil || tries != 1 {
		t.Fatalf("pull: %d tries, want 1, %v", tries, err)
	}
	heads := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		heads++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()
	if _, err := fetchRemoteFileSHA(t.Context(), ts.Client(), ts.URL); err == nil || heads != 1 {
		t.Fatalf("checksum: %d tries, want 1, %v", heads, err)
	}
}
