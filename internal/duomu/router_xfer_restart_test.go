package duomu

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func routerRestartRig(t *testing.T) (*Super, string, string) {
	node := &Server{node: true}
	sp, hub, remote := remoteRigWith(t, func(v1 http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, routerV2Path) {
				node.routerTransferRequest(w, r)
				return
			}
			v1.ServeHTTP(w, r)
		})
	})
	t.Setenv("DUOMU_HOME", filepath.Dir(remote))
	sp.s.herdr.remote["mac"].routerV2 = true
	return sp, hub, remote
}

func afterRouterCommit(t *testing.T, sp *Super, fn func() error) {
	client := sp.s.herdr.remote["mac"].client
	old := client.Transport
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := old.RoundTrip(r)
		if err == nil && r.URL.Path == routerV2Path+"commit" && resp.StatusCode == 200 {
			if e := fn(); e != nil {
				return nil, errors.Join(e, resp.Body.Close())
			}
		}
		return resp, err
	})
	t.Cleanup(func() { client.Transport = old })
}

func TestRouterV2PushSurvivesFailedPull(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(map[bool]string{false: "concurrent-edit", true: "blocked-parent"}[blocked], func(t *testing.T) {
			sp, h, n := routerRestartRig(t)
			for _, p := range []string{"/edit", "/remove", "/sub/pull"} {
				routerCommitFile(t, h+p, "old")
			}
			routerCommitOK(t, sp.syncRouter(t.Context()))
			future := time.Now().Add(24 * time.Hour)
			for _, p := range []string{"/edit", "/remove"} {
				routerCommitFile(t, h+p, "pushed")
				routerCommitOK(t, os.Chtimes(h+p, future, future))
			}
			meta := routerCommitFile(t, n+"/sub/pull", "downloaded")
			called := false
			afterRouterCommit(t, sp, func() error {
				if called {
					return nil
				}
				called = true
				if blocked {
					return errors.Join(os.Rename(h+"/sub", h+"-away"), os.Symlink(h+"-away", h+"/sub"))
				}
				return os.WriteFile(h+"/sub/pull", []byte("hub edit"), 0600)
			})
			err := sp.syncRouter(t.Context())
			if !called || (err != nil) != blocked {
				t.Fatalf("blocked=%v called=%v err=%v", blocked, called, err)
			}
			base, e := sp.loadSyncBase("mac")
			routerCommitOK(t, e)
			if base["edit"] != hashOf(routerFile{Data: []byte("pushed")}, true) || base["sub/pull"] == meta.SHA {
				t.Fatalf("wrong checkpoint %v", base)
			}
			files, e := filepath.Glob(filepath.Join(filepath.Dir(h), ".xfer/router/*/*.part"))
			routerCommitOK(t, e)
			if len(files) != 1 {
				t.Fatalf("lost partial %v", files)
			}
			routerCommitWant(t, files[0], "downloaded")
			if blocked {
				routerCommitOK(t, os.Remove(h+"/sub"))
				routerCommitOK(t, os.Rename(h+"-away", h+"/sub"))
			}
			routerCommitFile(t, n+"/edit", "new node edit")
			routerCommitOK(t, os.Remove(n+"/remove"))
			sp.rsync.base = nil
			routerCommitOK(t, sp.syncRouter(t.Context()))
			for _, d := range []string{h, n} {
				routerCommitWant(t, d+"/edit", "new node edit")
				routerCommitWant(t, d+"/remove", "")
			}
		})
	}
}

func TestRouterV2LostAckAndDowngrade(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "lost-ack", true: "legacy-takeover"}[legacy], func(t *testing.T) {
			sp, h, n := routerRestartRig(t)
			routerCommitFile(t, h+"/old", "original")
			routerCommitOK(t, sp.syncRouter(t.Context()))
			routerCommitFile(t, h+"/new", "created")
			routerCommitFile(t, h+"/old", "published")
			lost := false
			afterRouterCommit(t, sp, func() error {
				if lost {
					return nil
				}
				lost = true
				return errors.New("lost commit receipt")
			})
			if err := sp.syncRouter(t.Context()); err == nil || !lost {
				t.Fatalf("commit: %v", err)
			}
			sp.rsync.base = nil
			if legacy {
				sp.s.herdr.remote["mac"].routerV2 = false
				routerCommitOK(t, sp.syncRouter(t.Context()))
				// A legacy writer owns the live tree and its own checkpoint.
				routerCommitFile(t, n+"/added", "legacy creation")
				routerCommitFile(t, n+"/old", "legacy edit")
				routerCommitOK(t, os.Remove(n+"/new"))
				routerCommitOK(t, sp.syncRouter(t.Context()))
				sp.s.herdr.remote["mac"].routerV2 = true
				// Leftovers from an older implementation must never be replayed.
				for _, d := range []string{h, n} {
					routerCommitFile(t, d+".sync-transaction/undo.json", "stale")
				}
			} else {
				routerCommitFile(t, n+"/old", "legacy edit")
				past := time.Unix(1, 0)
				routerCommitOK(t, os.Chtimes(n+"/old", past, past))
				routerCommitOK(t, os.Remove(n+"/new"))
			}
			sp.rsync.base = nil
			routerCommitOK(t, sp.syncRouter(t.Context()))
			for _, d := range []string{h, n} {
				if legacy {
					routerCommitWant(t, d+"/added", "legacy creation")
				}
				routerCommitWant(t, d+"/old", "legacy edit")
				routerCommitWant(t, d+"/new", "")
			}
		})
	}
}

func TestRouterV2ReceiptWindow(t *testing.T) {
	for _, published := range []bool{false, true} {
		stage := t.TempDir()
		dir := t.TempDir()
		name := strings.Repeat("b", 64) + ".part"
		routerCommitFile(t, stage+"/"+name, "new")
		c := routerCursor{routerXferProgress: routerXferProgress{ID: "id"}, Next: "a", Part: name}
		routerCommitOK(t, c.save(stage))
		if published {
			routerCommitOK(t, os.Rename(stage+"/"+name, dir+"/a"))
			routerCommitOK(t, os.Remove(dir+"/a"))
		}
		for range 2 {
			progress, err := readRouterProgress(stage)
			routerCommitOK(t, err)
			if (progress.Through == "a") != published {
				t.Fatalf("wrong cursor %+v", progress)
			}
			routerCommitOK(t, cleanXferParts(stage, time.Now().Add(2*xferTTL)))
		}
	}
}

func TestRouterV2ConflictKeepsBoth(t *testing.T) {
	for _, hubWins := range []bool{false, true} {
		sp, h, n := routerRestartRig(t)
		routerCommitFile(t, h+"/note", "base")
		routerCommitOK(t, sp.syncRouter(t.Context()))
		routerCommitFile(t, h+"/note", "hub")
		routerCommitFile(t, n+"/note", "node")
		winner, loser, d := "node", "hub", n
		if hubWins {
			winner, loser, d = "hub", "node", h
		}
		future := time.Now().Add(365 * 24 * time.Hour)
		routerCommitOK(t, os.Chtimes(d+"/note", future, future))
		routerCommitOK(t, sp.syncRouter(t.Context()))
		routerCommitWant(t, h+"/note", winner)
		routerCommitWant(t, n+"/note", winner)
		sha := hashOf(routerFile{Data: []byte(loser)}, true)
		routerCommitWant(t, filepath.Join(filepath.Dir(h), "router-conflicts", sha+".conflict"), loser)
	}
}

func TestRouterV2ConflictRetention(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "router-conflicts")
	now := time.Now()
	routerCommitFile(t, root+"/user", "keep")
	for i := range routerConflictKeep + 2 {
		name := root + "/" + hashOf(routerFile{Data: []byte{byte(i)}}, true) + ".conflict"
		routerCommitFile(t, name, "content")
		then := now.Add(-time.Duration(i) * time.Second)
		routerCommitOK(t, os.Chtimes(name, then, then))
	}
	for _, tc := range []struct {
		at   time.Time
		want int
	}{{now, routerConflictKeep + 1}, {now.Add(routerConflictTTL + time.Hour), 1}} {
		routerCommitOK(t, pruneRouterConflicts(home+"/router", tc.at))
		files, err := os.ReadDir(root)
		routerCommitOK(t, err)
		if len(files) != tc.want {
			t.Fatalf("retained %d files", len(files))
		}
		routerCommitWant(t, root+"/user", "keep")
	}
}
