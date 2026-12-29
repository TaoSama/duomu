package duomu

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRouterV2RestartAndMerge(t *testing.T) {
	var puts, gets atomic.Int32
	var interrupted atomic.Bool
	node := &Server{node: true}
	sp, hub, remote := remoteRigWith(t, func(legacy http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, routerV2Path) {
				t.Errorf("legacy route: %s", r.URL.Path)
				legacy.ServeHTTP(w, r)
				return
			}
			if r.URL.Path == routerV2Path+"chunk" {
				if r.Method == "PUT" {
					puts.Add(1)
				} else {
					gets.Add(1)
				}
			}
			if r.URL.Path == routerV2Path+"commit" && !interrupted.Swap(true) {
				http.Error(w, "interrupted", http.StatusConflict)
				return
			}
			node.routerTransferRequest(w, r)
		})
	})
	t.Setenv("DUOMU_HOME", filepath.Dir(remote))
	sp.s.herdr.remote["mac"].routerV2 = true
	big := strings.Repeat("a", xferChunk+1)
	routerCommitFile(t, hub+"/large", big)
	routerCommitFile(t, hub+"/edit", "hub")
	routerCommitFile(t, remote+"/edit", "older")
	routerCommitFile(t, hub+"/empty", "")
	if err := sp.syncRouter(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("commit failure: %v", err)
	}
	routerCommitWant(t, remote+"/large", "")
	routerCommitWant(t, remote+"/edit", "older")
	if puts.Load() != 3 {
		t.Fatalf("sent %d chunks", puts.Load())
	}
	// Drop all volatile state. A first-sync retry must respect newer edits.
	sp.rsync.base = nil
	node.routerTransfer = routerTransfer{}
	routerCommitFile(t, remote+"/edit", "newer")
	now := time.Now().Add(time.Minute)
	routerCommitOK(t, os.Chtimes(remote+"/edit", now, now))
	routerCommitOK(t, sp.syncRouter(t.Context()))
	routerCommitWant(t, hub+"/edit", "newer")
	routerCommitWant(t, remote+"/large", big)
	if fi, err := os.Stat(remote + "/empty"); err != nil || fi.Size() != 0 {
		t.Fatalf("empty file: %v", err)
	}
	routerCommitOK(t, sp.syncRouter(t.Context()))
	// One first-contact conflict copy and one download of the newer edit.
	if puts.Load() != 3 || gets.Load() != 2 {
		t.Fatalf("unexpected retransmission: PUT %d GET %d", puts.Load(), gets.Load())
	}
	routerCommitOK(t, os.Remove(remote+"/large"))
	routerCommitOK(t, sp.syncRouter(t.Context()))
	routerCommitWant(t, hub+"/large", "")
}

func TestRouterV2RejectForeignChunk(t *testing.T) {
	t.Setenv("DUOMU_HOME", t.TempDir())
	node := &Server{node: true}
	request := func(method, path, id, body string) int {
		r := httptest.NewRequest(method, routerV2Path+path, strings.NewReader(body))
		r.Header.Set(routerSessionHeader, id)
		w := httptest.NewRecorder()
		node.routerTransferRequest(w, r)
		return w.Code
	}
	if request("GET", "manifest", "", "") != 200 {
		t.Fatal("manifest")
	}
	id := node.routerTransfer.snapshot.ID
	for _, p := range []string{"../secret", "/abs", "a/../b", "."} {
		if _, _, err := prepareRouterParts(t.Context(), t.TempDir(), "push", routerChanges{Put: map[string]routerFile{p: {SHA: hashOf(routerFile{}, true)}}}); err == nil {
			t.Fatalf("accepted path %q", p)
		}
	}
	if request("GET", "manifest", "", "") != 200 || request("POST", "prepare", id, "{}") != 409 {
		t.Fatal("accepted stale session")
	}
	id = node.routerTransfer.snapshot.ID
	if request("PUT", chunkRoute("unknown", 0), id, "a") != 409 || request("GET", chunkRoute("../secret", 0), id, "") != 409 {
		t.Fatal("accepted unknown path")
	}
	if request("POST", "prepare", id, "{}") != 200 || request("POST", "commit", id, "") != 200 || request("POST", "commit", id, "") != 409 {
		t.Fatal("commit replay")
	}
}

func TestRouterV2Manifest(t *testing.T) {
	dir := t.TempDir() + "/router"
	var cache routerManifestCache
	routerCommitFile(t, dir+"/"+routerTaskIndexPath, taskIndexHeader+"task")
	rule := ".agents/rules/router-part2.md"
	routerCommitFile(t, dir+"/"+rule, geminiRuleHeader+"rule")
	files, err := cache.scan(t.Context(), dir)
	routerCommitOK(t, err)
	if !files[routerTaskIndexPath].Generated || !files[rule].Managed {
		t.Fatal("missing managed flags")
	}
	for _, f := range files {
		if f.Data != nil || !xferHashValid(f.SHA) {
			t.Fatal("invalid manifest")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cache.scan(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}
