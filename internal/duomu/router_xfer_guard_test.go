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
