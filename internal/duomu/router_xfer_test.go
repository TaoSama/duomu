package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const largeNote = "memory/notes/large.bin"

// largeContent differs in every chunk and between seeds.
func largeContent(seed uint64, size int) []byte {
	b := make([]byte, size)
	r := rand.New(rand.NewPCG(seed, 1))
	for i := 0; i < len(b); i += 1 << 10 {
		copy(b[i:], fmt.Sprintf("%d %d %d\n", seed, i, r.Uint64()))
	}
	return b
}

type routerFault struct {
	roundTrip func(r *http.Request, next http.RoundTripper) (*http.Response, error)
	next      http.RoundTripper
}

func (f *routerFault) RoundTrip(r *http.Request) (*http.Response, error) {
	return f.roundTrip(r, f.next)
}

func faultRouterNode(sp *Super, fn func(r *http.Request, next http.RoundTripper) (*http.Response, error)) {
	client := sp.s.herdr.remote["mac"].client
	next := client.Transport
	if f, ok := next.(*routerFault); ok {
		next = f.next
	}
	client.Transport = &routerFault{fn, next}
}

func isRouterChunk(r *http.Request) bool {
	return r.Method == http.MethodPut || r.Method == http.MethodGet && r.URL.Query().Get("raw") == "1"
}

func routerNotices(sp *Super, part string) (out []string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, e := range sp.st.Entries {
		if !e.Removed && strings.Contains(e.Text, part) {
			out = append(out, e.Text)
		}
	}
	return out
}

func stagedRouterBytes(t *testing.T, dir string) (n int64) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(filepath.Dir(dir), ".xfer"), func(_ string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) || err == nil && d.IsDir() {
			return nil
		}
		if err != nil {
			return err
		}
		fi, err := d.Info()
		n += fi.Size()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The connection drops for good after two chunks. The next sync sends only
// the rest, the target keeps its old complete version until then, and notes
// do not wait for the large file.
func TestRouterXferResume(t *testing.T) {
	const chunks = 5
	for _, dir := range []string{"push", "pull"} {
		t.Run(dir, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, to := hub, node
			if dir == "pull" {
				from, to = node, hub
			}
			old, data := largeContent(1, 9<<20), largeContent(2, (chunks-1)*xferChunk+77)
			writeTestFile(t, from, largeNote, old)
			mustSyncRouter(t, sp)
			writeTestFile(t, from, largeNote, data)
			writeTestFile(t, from, peerNote, []byte("small"))
			sent, limit := 0, 2
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if !bytes.Equal(readTestFile(t, to, largeNote), old) {
					t.Error("target changed before the transfer was complete")
				}
				if isRouterChunk(r) {
					if sent == limit {
						return nil, errors.New("connection lost")
					}
					sent++
				}
				return next.RoundTrip(r)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := sp.syncRouter(ctx); err == nil {
				t.Fatal("sync survived the lost connection")
			}
			if sent != limit {
				t.Fatalf("%d chunks before the loss", sent)
			}
			if got := readTestFile(t, to, peerNote); string(got) != "small" {
				t.Fatalf("note waited for the large file: %q", got)
			}
			// The note is level already, so its next edit is not a conflict.
			writeTestFile(t, from, peerNote, []byte("edited"))
			limit = 100
			sp.rsync = routerSync{} // restart
			mustSyncRouter(t, sp)
			if got := readTestFile(t, to, peerNote); string(got) != "edited" {
				t.Fatalf("edit after an interrupted sync: %q", got)
			}
			if sent != chunks {
				t.Fatalf("%d chunks sent for %d", sent, chunks)
			}
			for _, d := range []string{hub, node} {
				if !bytes.Equal(readTestFile(t, d, largeNote), data) {
					t.Fatal("wrong content")
				}
				if n := stagedRouterBytes(t, d); n != 0 {
					t.Fatalf("%d staged bytes left", n)
				}
			}
			if got := routerNotices(sp, "目录同步"); len(got) != 0 {
				t.Fatalf("a resumed transfer was reported: %q", got)
			}
		})
	}
}

// Everything arrived but could not be published: it is not fetched again.
func TestRouterXferKeepsArrivedFile(t *testing.T) {
	sp, hub, node := remoteRig(t)
	data := largeContent(1, 9<<20)
	writeTestFile(t, node, "memory/blocked/large.bin", data)
	writeTestFile(t, hub, "memory/blocked", []byte("in the way"))
	sent := 0
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method == http.MethodGet && isRouterChunk(r) {
			sent++
		}
		return next.RoundTrip(r)
	})
	for range 2 {
		if err := sp.syncRouter(t.Context()); err == nil {
			t.Fatal("expected the blocked path to fail")
		}
	}
	must(t, os.Remove(filepath.Join(hub, "memory/blocked")))
	sp.rsync = routerSync{}
	if err := sp.syncRouter(t.Context()); err != nil {
		t.Logf("sync: %v", err)
	}
	if sent != 3 {
		t.Fatalf("%d chunks fetched for 3", sent)
	}
	if !bytes.Equal(readTestFile(t, hub, "memory/blocked/large.bin"), data) {
		t.Fatal("not published")
	}
	if n := stagedRouterBytes(t, hub); n != 0 {
		t.Fatalf("%d staged bytes left", n)
	}
}

// A large file that was moved is not removed from its old place before it
// has arrived at the new one.
func TestRouterXferMoveKeepsOldPlace(t *testing.T) {
	for _, dir := range []string{"push", "pull"} {
		t.Run(dir, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, to := hub, node
			if dir == "pull" {
				from, to = node, hub
			}
			const moved = "memory/notes/moved.bin"
			data := largeContent(1, 9<<20)
			writeTestFile(t, from, largeNote, data)
			mustSyncRouter(t, sp)
			must(t, os.Rename(filepath.Join(from, largeNote), filepath.Join(from, moved)))
			lost := true
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if lost && isRouterChunk(r) {
					return nil, errors.New("connection lost")
				}
				return next.RoundTrip(r)
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := sp.syncRouter(ctx); err == nil {
				t.Fatal("expected a lost connection")
			}
			if !bytes.Equal(readTestFile(t, to, largeNote), data) {
				t.Fatal("old place gone")
			}
			lost = false
			mustSyncRouter(t, sp)
			if !bytes.Equal(readTestFile(t, to, moved), data) {
				t.Fatal("not moved")
			}
			if _, err := os.Lstat(filepath.Join(to, largeNote)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("old place kept: %v", err)
			}
		})
	}
}

// An edit during the transfer stops it, and the next sync starts over from
// the new content. Nothing but complete versions is ever visible.
func TestRouterXferEditedMeanwhile(t *testing.T) {
	for _, dir := range []string{"push", "pull"} {
		t.Run(dir, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, to := hub, node
			if dir == "pull" {
				from, to = node, hub
			}
			old, data, edit := largeContent(1, 9<<20), largeContent(2, 21<<20), largeContent(3, 21<<20)
			writeTestFile(t, from, largeNote, old)
			mustSyncRouter(t, sp)
			writeTestFile(t, from, largeNote, data)
			n := 0
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if !bytes.Equal(readTestFile(t, to, largeNote), old) {
					t.Error("target changed before the transfer was complete")
				}
				if isRouterChunk(r) {
					if n++; n == 3 {
						writeTestFile(t, from, largeNote, edit)
					}
				}
				return next.RoundTrip(r)
			})
			if err := sp.syncRouter(t.Context()); err == nil {
				t.Fatal("sent a file that changed")
			}
			if n > 4 {
				t.Fatalf("kept sending the old version: %d chunks", n)
			}
			mustSyncRouter(t, sp)
			for _, d := range []string{hub, node} {
				if !bytes.Equal(readTestFile(t, d, largeNote), edit) {
					t.Fatalf("%s does not have the edit", d)
				}
			}
			if got := routerNotices(sp, "改得不一样"); len(got) != 0 {
				t.Fatalf("one-sided edit reported as a conflict: %q", got)
			}
		})
	}
}

// The node applied the large file but its answer was lost, then it was
// edited there while disconnected.
func TestRouterXferLostReceipt(t *testing.T) {
	sp, hub, node := remoteRig(t)
	writeTestFile(t, hub, largeNote, largeContent(1, 9<<20))
	mustSyncRouter(t, sp)
	data, edit := largeContent(2, 9<<20), largeContent(3, 9<<20)
	writeTestFile(t, hub, largeNote, data)
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		resp, err := next.RoundTrip(r)
		if err == nil && r.Method == http.MethodPost && r.URL.Path == "/api/router/files" {
			return nil, errors.Join(errors.New("answer lost"), resp.Body.Close())
		}
		return resp, err
	})
	if err := sp.syncRouter(t.Context()); err == nil {
		t.Fatal("expected the lost answer")
	}
	if !bytes.Equal(readTestFile(t, node, largeNote), data) {
		t.Fatal("not applied")
	}
	writeTestFile(t, node, largeNote, edit)
	past := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(filepath.Join(node, largeNote), past, past))
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) { return next.RoundTrip(r) })
	sp.rsync = routerSync{}
	mustSyncRouter(t, sp)
	mustSyncRouter(t, sp)
	for _, d := range []string{hub, node} {
		if !bytes.Equal(readTestFile(t, d, largeNote), edit) {
			t.Fatalf("offline edit lost on %s", d)
		}
	}
}

// Both computers edited it: both versions stay on both, and it is said once.
func TestRouterXferConflict(t *testing.T) {
	for _, size := range []int{5, 9 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			writeTestFile(t, hub, largeNote, largeContent(1, size))
			mustSyncRouter(t, sp)
			ours, theirs := append(largeContent(2, size), 'h'), append(largeContent(3, size), 'n')
			writeTestFile(t, hub, largeNote, ours)
			writeTestFile(t, node, largeNote, theirs)
			// The first attempt dies after the archive, before the resolution.
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					return nil, errors.New("connection lost")
				}
				return next.RoundTrip(r)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := sp.syncRouter(ctx); err == nil {
				t.Fatal("expected a lost connection")
			}
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) { return next.RoundTrip(r) })
			for range 3 {
				sp.rsync = routerSync{}
				mustSyncRouter(t, sp)
			}
			archive := routerConflictPath(largeNote, hashOf(routerFile{Data: theirs}, true))
			for _, d := range []string{hub, node} {
				if !bytes.Equal(readTestFile(t, d, largeNote), ours) || !bytes.Equal(readTestFile(t, d, archive), theirs) {
					t.Fatalf("a version is missing on %s", d)
				}
			}
			got := routerNotices(sp, "改得不一样")
			if len(got) != 1 || !strings.Contains(got[0], largeNote) || !strings.Contains(got[0], archive) || !strings.Contains(got[0], "mac") {
				t.Fatalf("conflict notices: %q", got)
			}
		})
	}
}

func TestRouterXferOversize(t *testing.T) {
	limit := routerXferMax
	routerXferMax = 5 << 20
	t.Cleanup(func() { routerXferMax = limit })
	sp, hub, node := remoteRig(t)
	data := largeContent(1, 6<<20)
	writeTestFile(t, node, largeNote, data)
	writeTestFile(t, node, peerNote, []byte("small"))
	for range 3 {
		mustSyncRouter(t, sp)
		sp.rsync = routerSync{}
	}
	if got := readTestFile(t, hub, peerNote); string(got) != "small" {
		t.Fatalf("other files did not sync: %q", got)
	}
	if !bytes.Equal(readTestFile(t, node, largeNote), data) {
		t.Fatal("skipped file changed")
	}
	if _, err := os.Lstat(filepath.Join(hub, largeNote)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("skipped file arrived: %v", err)
	}
	got := routerNotices(sp, "跳过")
	if len(got) != 1 || !strings.Contains(got[0], "mac 上的 router/"+largeNote) {
		t.Fatalf("notices: %q", got)
	}
	// A new edit of the same file is not news, another file is.
	writeTestFile(t, node, largeNote, largeContent(2, 7<<20))
	mustSyncRouter(t, sp)
	if got := routerNotices(sp, "跳过"); len(got) != 1 {
		t.Fatalf("repeated: %q", got)
	}
	writeTestFile(t, hub, "memory/notes/more.bin", data)
	mustSyncRouter(t, sp)
	if got := routerNotices(sp, "跳过"); len(got) != 2 || !strings.Contains(got[1], "主服 上的 router/memory/notes/more.bin") || strings.Contains(got[1], largeNote) {
		t.Fatalf("second notice: %q", got)
	}
	// The notice and the note that it was given are saved together.
	var raw string
	must(t, sp.db.QueryRow(`SELECT v FROM kv WHERE k='router_oversize:mac'`).Scan(&raw))
	var entries int
	must(t, sp.db.QueryRow(`SELECT count(*) FROM entries`).Scan(&entries))
	if !strings.Contains(raw, largeNote) || entries < 2 {
		t.Fatalf("not saved: %q, %d entries", raw, entries)
	}
}

// A full disk stops the large files after one try, names the computer once,
// and leaves the notes alone.
func TestRouterXferDiskFull(t *testing.T) {
	for _, side := range []string{"node", "hub", "node commit"} {
		t.Run(side, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, name := hub, "mac"
			if side == "hub" {
				from, name = node, hubLabel
				quota := xferStageQuota
				xferStageQuota = 1 << 20
				t.Cleanup(func() { xferStageQuota = quota })
			}
			full, tries := true, 0
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if isRouterChunk(r) || side == "node commit" && r.Method == http.MethodPost {
					tries++
					if full && side != "hub" {
						w := httptest.NewRecorder()
						writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": "no space left on server"})
						return w.Result(), nil
					}
				}
				return next.RoundTrip(r)
			})
			data := largeContent(1, 9<<20)
			if side == "node commit" {
				data = []byte("small")
			} else {
				writeTestFile(t, from, peerNote, []byte("note"))
			}
			writeTestFile(t, from, largeNote, data)
			background := context.WithValue(t.Context(), routerBackgroundSync{}, true)
			for i := range 4 {
				if err := sp.syncRouterWith(background, "mac"); err == nil {
					t.Fatal("synced to a full disk")
				} else if held := errors.Is(err, errRouterSyncHeld); held != (i > 0) {
					t.Fatalf("sync %d: %v", i, err)
				}
			}
			if tries != 1 {
				t.Fatalf("%d tries", tries)
			}
			if side != "node commit" {
				readTestFile(t, hub, peerNote)
				readTestFile(t, node, peerNote)
			}
			sp.rsync = routerSync{} // a restart tries again but does not repeat itself
			if err := sp.syncRouter(t.Context()); err == nil {
				t.Fatal("synced to a full disk")
			}
			if got := routerNotices(sp, "空间不足"); len(got) != 1 || !strings.HasPrefix(got[0], name+" ") {
				t.Fatalf("notices: %q", got)
			}
			full = false
			if side == "hub" {
				xferStageQuota = 1 << 30
			}
			mustSyncRouter(t, sp)
			for _, d := range []string{hub, node} {
				if !bytes.Equal(readTestFile(t, d, largeNote), data) {
					t.Fatal("not synced after the disk was cleaned")
				}
			}
			if got := routerNotices(sp, "空间不足"); len(got) != 0 {
				t.Fatalf("still said: %q", got)
			}
			mustSyncRouter(t, sp)
			if err := sp.rsync.heldPhase(background, 0); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Nodes and hubs without chunks keep exchanging what fits one request, and
// a file that does not fit holds only itself up.
func TestRouterXferOldNode(t *testing.T) {
	sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, routerXferPath) || r.URL.Query().Has("raw") {
				t.Errorf("new request to an old node: %s", r.URL)
			}
			if r.Method != http.MethodGet || r.URL.Query().Has("file") {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			var m map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
				t.Error(err)
			}
			delete(m, "chunked")
			writeJSON(w, rec.Code, m)
		})
	})
	up, down := largeContent(1, 9<<20), largeContent(2, 9<<20)
	writeTestFile(t, hub, "memory/up.bin", up)
	writeTestFile(t, node, "memory/down.bin", down)
	mustSyncRouter(t, sp)
	for _, d := range []string{hub, node} {
		if !bytes.Equal(readTestFile(t, d, "memory/up.bin"), up) || !bytes.Equal(readTestFile(t, d, "memory/down.bin"), down) {
			t.Fatalf("not exchanged on %s", d)
		}
	}
	// The largest file is the same as without chunks, and one that is larger
	// no longer keeps the rest of the folder from syncing.
	writeTestFile(t, hub, largeNote, largeContent(3, 74<<20))
	writeTestFile(t, hub, "memory/over.bin", largeContent(4, 80<<20))
	writeTestFile(t, hub, peerNote, []byte("small"))
	mustSyncRouter(t, sp)
	if got := readTestFile(t, node, peerNote); string(got) != "small" {
		t.Fatalf("note not sent: %q", got)
	}
	if len(readTestFile(t, node, largeNote)) != 74<<20 {
		t.Fatal("74 MiB did not arrive")
	}
	if _, err := os.Lstat(filepath.Join(node, "memory/over.bin")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("80 MiB arrived: %v", err)
	}
}

func TestRouterXferStagesAreChecked(t *testing.T) {
	sp, hub, node := remoteRig(t)
	data := largeContent(1, 9<<20)
	writeTestFile(t, hub, largeNote, data)
	damage := true
	faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if damage && r.Method == http.MethodPost && r.URL.Path == "/api/router/files" {
			damage = false
			parts, err := filepath.Glob(filepath.Join(filepath.Dir(node), ".xfer", "router", "*.part"))
			if err != nil || len(parts) != 1 {
				t.Errorf("staged parts: %v %v", parts, err)
				return next.RoundTrip(r)
			}
			f, err := os.OpenFile(parts[0], os.O_RDWR, 0)
			if err == nil {
				_, err = f.WriteAt([]byte("damaged"), 5<<20)
				err = errors.Join(err, f.Close())
			}
			if err != nil {
				t.Error(err)
			}
		}
		return next.RoundTrip(r)
	})
	if err := sp.syncRouter(t.Context()); err == nil {
		t.Fatal("damaged content accepted")
	}
	if _, err := os.Lstat(filepath.Join(node, largeNote)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("damaged content published: %v", err)
	}
	mustSyncRouter(t, sp)
	if !bytes.Equal(readTestFile(t, node, largeNote), data) {
		t.Fatal("not sent again")
	}
}

func TestRouterSyncUnreadableBaselineRemovesNothing(t *testing.T) {
	for _, raw := range []string{"null", "{", `{"memory/notes/peer.md":"bad"}`} {
		sp, hub, node := remoteRig(t)
		writeTestFile(t, hub, peerNote, []byte("hub"))
		writeTestFile(t, hub, largeNote, largeContent(1, 5<<20))
		mustSyncRouter(t, sp)
		if _, err := sp.db.Exec(`UPDATE kv SET v=? WHERE k='router_sync:mac'`, raw); err != nil {
			t.Fatal(err)
		}
		sp.rsync = routerSync{}
		must(t, os.Remove(filepath.Join(hub, peerNote)))
		must(t, os.Remove(filepath.Join(node, largeNote)))
		mustSyncRouter(t, sp)
		readTestFile(t, node, peerNote)
		readTestFile(t, hub, largeNote)
	}
}

func TestRouterScanSeesSameSizeRewrite(t *testing.T) {
	dir := t.TempDir()
	mod := time.Now().Add(-time.Hour)
	for i := range 3 {
		data := largeContent(uint64(i), 2<<20)
		writeTestFile(t, dir, largeNote, data)
		must(t, os.Chtimes(filepath.Join(dir, largeNote), mod, mod))
		for range 2 {
			files, err := readRouterFiles(dir)
			if err != nil || files[largeNote].SHA != hashOf(routerFile{Data: data}, true) {
				t.Fatalf("stale digest: %v", err)
			}
		}
	}
}

// Random edits, removals, lost requests, lost answers and restarts on both
// sides. Whatever a human wrote since the two sides last agreed on a file
// must still exist afterwards, at its path or under .conflicts/.
func TestRouterXferRandomFaults(t *testing.T) {
	for _, seed := range []uint64{7, 20261230} {
		rnd := rand.New(rand.NewPCG(seed, seed))
		var serving atomic.Int32
		sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serving.Add(1)
				defer serving.Add(-1)
				next.ServeHTTP(w, r)
			})
		})
		dirs := []string{hub, node}
		paths := []string{"memory/a.md", "memory/notes/b.md", "memory/tasks/c.md", "memory/large.bin"}
		fresh := [2]map[string]string{{}, {}}
		var faults atomic.Int32
		fault := func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
			switch rnd.IntN(8) {
			case 0:
				faults.Add(1)
				return nil, errors.New("request lost")
			case 1:
				faults.Add(1)
				resp, err := next.RoundTrip(r)
				if err == nil {
					err = errors.Join(errors.New("answer lost"), resp.Body.Close())
				}
				return nil, err
			}
			return next.RoundTrip(r)
		}
		clean := func(r *http.Request, next http.RoundTripper) (*http.Response, error) { return next.RoundTrip(r) }
		read := func(dir, p string) string {
			b, err := os.ReadFile(filepath.Join(dir, p))
			if errors.Is(err, fs.ErrNotExist) {
				return ""
			}
			must(t, err)
			return hashOf(routerFile{Data: b}, true)
		}
		check := func(round int) {
			t.Helper()
			for side, m := range fresh {
				for p, want := range m {
					found := false
					for _, d := range dirs {
						found = found || read(d, p) == want || read(d, routerConflictPath(p, want)) == want
					}
					if !found {
						t.Fatalf("seed %d round %d: edit of %s on side %d is gone", seed, round, p, side)
					}
				}
			}
			for _, p := range paths {
				if h := read(hub, p); h == read(node, p) {
					delete(fresh[0], p)
					delete(fresh[1], p)
				}
			}
		}
		for round := range 60 {
			for range rnd.IntN(3) {
				side, p := rnd.IntN(2), paths[rnd.IntN(len(paths))]
				full := filepath.Join(dirs[side], p)
				if rnd.IntN(5) == 0 {
					if err := os.Remove(full); err == nil {
						delete(fresh[side], p)
					}
					continue
				}
				size := 20 + rnd.IntN(50)
				if p == "memory/large.bin" {
					size = xferChunk + 1 + rnd.IntN(xferChunk)
				}
				data := largeContent(rnd.Uint64(), size)
				writeTestFile(t, dirs[side], p, data)
				when := time.Now().Add(time.Duration(rnd.IntN(7200)-3600) * time.Second)
				must(t, os.Chtimes(full, when, when))
				fresh[side][p] = hashOf(routerFile{Data: data}, true)
			}
			faultRouterNode(sp, fault)
			ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
			_ = sp.syncRouter(ctx) // faults are the point
			cancel()
			// The node finishes what a sync gave up on. Unless that is waited
			// for, an edit of the version it brings looks like the loss of it.
			waitFor(t, "the node to finish", func() bool { return serving.Load() == 0 })
			check(round)
			switch rnd.IntN(6) {
			case 0:
				sp.rsync = routerSync{}
			case 1:
				stopRouterDeletionWatch(node)
			}
			if rnd.IntN(4) == 0 {
				faultRouterNode(sp, clean)
				mustSyncRouter(t, sp)
				mustSyncRouter(t, sp)
				check(round)
				for _, p := range paths {
					if read(hub, p) != read(node, p) {
						t.Fatalf("seed %d round %d: %s did not converge", seed, round, p)
					}
				}
			}
		}
		if faults.Load() < 25 {
			t.Fatalf("only %d faults", faults.Load())
		}
	}
}

// The hub gives up while the node still commits. Once that has landed, a
// change on the node is made on top of it, so it wins without a conflict.
func TestRouterSyncLateCommitIsCommonGround(t *testing.T) {
	for _, change := range []string{"edit", "remove"} {
		t.Run(change, func(t *testing.T) {
			arrived, hold, landed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			var held atomic.Bool
			sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && held.CompareAndSwap(false, true) {
						defer close(landed)
						close(arrived)
						<-hold
					}
					next.ServeHTTP(w, r)
				})
			})
			defer release()
			writeTestFile(t, hub, peerNote, []byte("from the hub"))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			synced := make(chan error, 1)
			go func() { synced <- sp.syncRouter(ctx) }()
			td103WaitDone(t, arrived, "the commit to arrive")
			cancel()
			if err := requireErr(t, synced, "the sync to stop"); !errors.Is(err, context.Canceled) {
				t.Fatalf("sync: %v", err)
			}
			release()
			td103WaitDone(t, landed, "the commit to land")
			if got := string(readTestFile(t, node, peerNote)); got != "from the hub" {
				t.Fatalf("late commit: %q", got)
			}
			if change == "edit" {
				writeTestFile(t, node, peerNote, []byte("edited on top"))
			} else {
				must(t, os.Remove(filepath.Join(node, peerNote)))
			}
			mustSyncRouter(t, sp)
			for _, dir := range []string{hub, node} {
				got, err := os.ReadFile(filepath.Join(dir, peerNote))
				if change == "remove" && !errors.Is(err, fs.ErrNotExist) || change == "edit" && string(got) != "edited on top" {
					t.Fatalf("%s: %q %v", dir, got, err)
				}
			}
			if got := routerNotices(sp, "需要合并"); len(got) != 0 {
				t.Fatalf("conflict: %q", got)
			}
		})
	}
}

// The real limit: a file of exactly that size travels, one more byte stays
// where it is, and outgrowing the limit leaves the other computer's copy alone.
func TestRouterXferLimitBoundary(t *testing.T) {
	const limit = 78_639_104
	if routerXferMax != limit || xferUploadMax != 512<<20 {
		t.Fatalf("limits: folder %d, uploads %d", routerXferMax, xferUploadMax)
	}
	const atLimit, over, usual = "memory/notes/at.bin", "memory/notes/over.bin", "memory/notes/usual.bin"
	for _, side := range []string{"push", "pull"} {
		t.Run(side, func(t *testing.T) {
			sp, from, to := remoteRig(t)
			label := hubLabel
			if side == "pull" {
				from, to, label = to, from, "mac"
			}
			resize := func(p string, size int64) {
				t.Helper()
				writeTestFile(t, from, p, []byte("head"))
				must(t, os.Truncate(filepath.Join(from, p), size))
			}
			size := func(dir, p string) int64 {
				t.Helper()
				fi, err := os.Lstat(filepath.Join(dir, p))
				if errors.Is(err, fs.ErrNotExist) {
					return -1
				}
				must(t, err)
				return fi.Size()
			}
			resize(atLimit, limit)
			resize(over, limit+1)
			resize(usual, 74<<20)
			writeTestFile(t, from, peerNote, []byte("note"))
			mustSyncRouter(t, sp)
			if got := size(to, usual); got != 74<<20 || string(readTestFile(t, to, peerNote)) != "note" {
				t.Fatalf("the rest of the folder was held up: %d bytes", got)
			}
			if got := size(to, atLimit); got != limit {
				t.Fatalf("file at the limit arrived with %d bytes", got)
			}
			if a, b := size(from, over), size(to, over); a != limit+1 || b != -1 {
				t.Fatalf("file over the limit: %d bytes here, %d there", a, b)
			}
			got := routerNotices(sp, "跳过")
			if len(got) != 1 || !strings.Contains(got[0], "超过 75 MB") || !strings.Contains(got[0], label+" 上的 router/"+over+"（75 MB）") || strings.Contains(got[0], atLimit) {
				t.Fatalf("notices: %q", got)
			}
			resize(atLimit, limit+1)
			mustSyncRouter(t, sp)
			mustSyncRouter(t, sp)
			if a, b := size(from, atLimit), size(to, atLimit); a != limit+1 || b != limit {
				t.Fatalf("outgrown file: %d bytes here, %d there", a, b)
			}
			if got := routerNotices(sp, "跳过"); len(got) != 2 || !strings.Contains(got[1], label+" 上的 router/"+atLimit) || strings.Contains(got[1], over) {
				t.Fatalf("second notice: %q", got)
			}
			// What the other side does not have, or no longer has, does not
			// count against a file that is only too large to send.
			digest := hashOf(routerFile{Data: readTestFile(t, to, atLimit)}, true)
			must(t, os.Remove(filepath.Join(to, atLimit)))
			must(t, recordRouterDeletion(to, atLimit, digest))
			for range 2 {
				mustSyncRouter(t, sp)
				sp.rsync = routerSync{}
			}
			if _, err := sp.db.Exec(`DELETE FROM kv WHERE k='router_sync:mac'`); err != nil {
				t.Fatal(err)
			}
			mustSyncRouter(t, sp)
			for _, p := range []string{atLimit, over} {
				if got := size(from, p); got != limit+1 {
					t.Fatalf("%s was taken for deleted: %d bytes", p, got)
				}
			}
		})
	}
}

// A computer that cannot write is not retried within a sync, is not called
// full, and catches up once it can write again.
func TestRouterXferStorageError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	for _, side := range []string{"node", "hub"} {
		t.Run(side, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, to, scope := hub, node, routerXferScope
			if side == "hub" {
				from, to, scope = node, hub, routerPullScope
			}
			stage := routerStageDir(to, scope)
			must(t, os.MkdirAll(stage, 0o700))
			must(t, os.Chmod(stage, 0o500))
			t.Cleanup(func() { must(t, os.Chmod(stage, 0o700)) })
			var tries int
			var codes []int
			faultRouterNode(sp, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				resp, err := next.RoundTrip(r)
				if strings.HasPrefix(r.URL.Path, routerXferPath) && err == nil && resp.StatusCode >= 500 {
					codes = append(codes, resp.StatusCode)
				}
				if isRouterChunk(r) {
					tries++
				}
				return resp, err
			})
			old, data := []byte("old"), largeContent(1, 9<<20)
			writeTestFile(t, to, largeNote, old)
			writeTestFile(t, from, largeNote, old)
			mustSyncRouter(t, sp)
			writeTestFile(t, from, largeNote, data)
			if err := sp.syncRouter(t.Context()); err == nil {
				t.Fatal("synced to a folder that cannot be written")
			}
			if tries > 1 || side == "node" && !slices.Equal(codes, []int{http.StatusInternalServerError}) {
				t.Fatalf("%d chunk tries, statuses %v", tries, codes)
			}
			if !bytes.Equal(readTestFile(t, to, largeNote), old) || !bytes.Equal(readTestFile(t, from, largeNote), data) {
				t.Fatal("a copy changed")
			}
			if got := routerNotices(sp, "空间不足"); len(got) != 0 {
				t.Fatalf("notices: %q", got)
			}
			must(t, os.Chmod(stage, 0o700))
			mustSyncRouter(t, sp)
			if !bytes.Equal(readTestFile(t, to, largeNote), data) {
				t.Fatal("not synced afterwards")
			}
		})
	}
}

func TestRouterErrorStatus(t *testing.T) {
	const other = http.StatusConflict
	for err, want := range map[error]int{
		&fs.PathError{Op: "write", Path: "a", Err: syscall.ENOSPC}:          http.StatusInsufficientStorage,
		&fs.PathError{Op: "write", Path: "a", Err: syscall.EDQUOT}:          http.StatusInsufficientStorage,
		&fs.PathError{Op: "sync", Path: "a", Err: syscall.EIO}:              http.StatusInternalServerError,
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.EROFS}: http.StatusInternalServerError,
		&os.LinkError{Op: "link", Old: "a", New: "b", Err: syscall.EEXIST}:  other,
		&fs.PathError{Op: "open", Path: "a", Err: syscall.ENOENT}:           other,
		errRouterFileChanged: other,
	} {
		if got := routerErrorStatus(err, other); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

func TestXferCopyErrorKeepsDiskErrors(t *testing.T) {
	var network *xferNetworkError
	disk := errors.Join(&fs.PathError{Op: "write", Path: "a", Err: syscall.EIO})
	if err := xferCopyError(disk); errors.As(err, &network) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("disk error became %v", err)
	}
	if err := xferCopyError(io.ErrUnexpectedEOF); !errors.As(err, &network) {
		t.Fatalf("broken connection became %v", err)
	}
}
