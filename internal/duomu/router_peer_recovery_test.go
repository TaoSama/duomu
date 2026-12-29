package duomu

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestRouterPeerInterruptedDeleteBatch(t *testing.T) {
	for _, secondRestart := range []bool{false, true} {
		name := "after-partial-publication"
		if secondRestart {
			name = "after-reconciliation"
		}
		t.Run(name, func(t *testing.T) { testRouterPeerInterruptedDeleteBatch(t, secondRestart) })
	}
}

func testRouterPeerInterruptedDeleteBatch(t *testing.T, secondRestart bool) {
	const remove = "memory/notes/delete.md"
	const recreated = "memory/notes/recreated.md"
	var interrupt atomic.Bool
	sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && interrupt.Swap(false) {
				var req routerCommit
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				// All paths validate against the snapshot. A file occupying the next
				// target's parent interrupts publication after the normal note was put,
				// before any delete can run. This leaves the real prepare record on disk.
				for _, p := range []string{"zz-stop", "zz-stop/blocked"} {
					req.Commit.Put[p] = routerFile{Data: []byte("fault")}
					req.Expect[p] = ""
				}
				body, err := json.Marshal(req)
				if err != nil {
					t.Error(err)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	for _, p := range []string{peerNote, remove, recreated} {
		writeTestFile(t, hub, p, []byte("before"))
	}
	mustSyncRouter(t, sp)
	writeTestFile(t, hub, peerNote, []byte("after"))
	for _, p := range []string{remove, recreated} {
		if err := os.Remove(filepath.Join(hub, p)); err != nil {
			t.Fatal(err)
		}
	}
	interrupt.Store(true)
	if err := sp.syncRouter(t.Context()); err == nil {
		t.Fatal("expected interrupted batch")
	}
	if got := string(readTestFile(t, node, peerNote)); got != "after" {
		t.Fatalf("batch did not partially commit: %q", got)
	}
	if err := os.Remove(filepath.Join(node, "zz-stop")); err != nil {
		t.Fatal(err)
	}
	stopRouterDeletionWatch(node)
	stopRouterDeletionWatch(hub)
	sp.rsync = routerSync{}
	if secondRestart {
		peer, err := routerPeerSnapshot(node)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := sp.recoverRouterPush("mac", sp.loadSyncBase("mac"), peer); err != nil {
			t.Fatal(err)
		}
		sp.rsync = routerSync{}
		stopRouterDeletionWatch(node)
	}
	// Same bytes, different file. Replaying the original removal would lose it.
	writeTestFile(t, node, "replacement", []byte("before"))
	if err := os.Rename(filepath.Join(node, "replacement"), filepath.Join(node, recreated)); err != nil {
		t.Fatal(err)
	}
	mustSyncRouter(t, sp)
	mustSyncRouter(t, sp)
	marker, _ := routerDeleteConflict(recreated, uploadDigest([]byte("before")))
	for _, dir := range []string{hub, node} {
		if _, err := os.Stat(filepath.Join(dir, remove)); !os.IsNotExist(err) {
			t.Errorf("unapplied deletion resurrected in %s: %v", dir, err)
		}
		if got := string(readTestFile(t, dir, recreated)); got != "before" {
			t.Errorf("recreation lost: %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, marker)); err != nil {
			t.Errorf("no marker for ambiguous deletion: %v", err)
		}
	}
}
