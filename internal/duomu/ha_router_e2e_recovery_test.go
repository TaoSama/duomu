package duomu

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestHARouterHandoverLostAck(t *testing.T) {
	var drop, applied atomic.Bool
	r := newHARouterRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == "POST" && req.URL.Path == "/api/router/files" && drop.Swap(false) {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, req)
				applied.Store(rec.Code == http.StatusOK)
				http.Error(w, "lost response", http.StatusBadGateway)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	a := r.primary.srv.currentSuper()
	const path = "memory/notes/ack.md"
	writeTestFile(t, a.routerDir(), path, []byte("old"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	mustSyncRouter(t, b)
	writeTestFile(t, b.routerDir(), path, []byte("new"))
	drop.Store(true)
	if err := b.syncRouter(t.Context()); err == nil || !applied.Load() {
		t.Fatalf("did not lose a committed response: %v", err)
	}
	checkHandoverFile(t, r.node, path, []byte("new"))
	// No successful round on B between the edit and the reverse snapshot.
	// Recovery on A must consult the receipt, even for an older node clock.
	disconnectHandoverNode(r.standby)
	writeTestFile(t, r.node, path, []byte("usr"))
	before := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(r.node, path), before, before); err != nil {
		t.Fatal(err)
	}
	a = r.switchTo(t, r.primary, true)
	checkHandoverFile(t, a.routerDir(), path, []byte("new"))
	mustSyncRouter(t, a)
	mustSyncRouter(t, a)
	for _, dir := range []string{a.routerDir(), r.node} {
		checkHandoverFile(t, dir, path, []byte("usr"))
	}
}

func TestHARouterStandbyRestart(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	const path = "memory/notes/before.md"
	writeTestFile(t, a.routerDir(), path, []byte("first"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.standby
	// Include policy changes made during pairing before testing a directory-only edit.
	pull := func() {
		t.Helper()
		if !b.ha.standbyPullOnce(t.Context(), r.primary.ts.URL) {
			t.Fatal("standby pull failed")
		}
	}
	pull()
	first := b.ha.Status().Router
	if !first.Supported || !first.Verified || first.Digest == "" || first.Files < 1 {
		t.Fatalf("standby generation missing: %+v", first)
	}
	b.nowVal = b.nowVal.Add(time.Minute)
	if st := b.ha.Status().Router; st.LagSec < 60 {
		t.Fatalf("stale generation looked current: %+v", st)
	}
	writeTestFile(t, a.routerDir(), path, []byte("later"))
	pull()
	second := b.ha.Status().Router
	if !second.Verified || second.Seq <= first.Seq || second.Digest == first.Digest || second.LagSec != 0 {
		t.Fatalf("directory edit not replicated: first=%+v second=%+v", first, second)
	}
	root := filepath.Join(b.dir, haStandbySubdir, "router", second.Digest)
	checkHandoverFile(t, root, path, []byte("later"))
	restart := func() *haManager {
		m := newHAManager(b.srv, b.ha.db, b.dir, b.ha.opts)
		m.nowFn = b.ha.nowFn
		return m
	}
	restored := restart()
	if st := restored.Status().Router; !st.Verified || st.Digest != second.Digest || st.Seq != second.Seq || st.Epoch != second.Epoch {
		t.Fatalf("restart forgot verified generation: %+v", st)
	}
	if _, err := restored.PromoteLocalWithExpect(second.Epoch+1, "drill", "standby", b.ts.URL, restored.standbySnapSHA, second.Seq+1); !errors.Is(err, errHASnapMismatch) {
		t.Fatalf("expected stale generation rejection, got %v", err)
	}
	if err := os.Remove(filepath.Join(root, path)); err != nil {
		t.Fatal(err)
	}
	damaged := restart()
	if st := damaged.Status().Router; st.Verified || !st.ReadOnly || st.Error == "" {
		t.Fatalf("missing file passed restart validation: %+v", st)
	}
	// A verified SQLite snapshot alone cannot authorize publishing the directory.
	if _, err := damaged.PromoteLocalWithExpect(second.Epoch+1, "drill", "standby", b.ts.URL, damaged.standbySnapSHA, second.Seq); err == nil && !damaged.Status().Router.ReadOnly {
		t.Fatal("damaged generation enabled writes")
	}
	checkHandoverFile(t, r.node, path, []byte("first"))
	if !damaged.standbyPullOnce(t.Context(), r.primary.ts.URL) {
		t.Fatal("could not repair damaged generation")
	}
	if st := damaged.Status().Router; !st.Verified || st.Digest != second.Digest {
		t.Fatalf("repair failed with an unchanged source: %+v", st)
	}
	checkHandoverFile(t, root, path, []byte("later"))
}

// A local node edit after GET invalidates the conditional delete, even when
// the standby correctly observed the user's original removal.
func TestHARouterHandoverDeleteRace(t *testing.T) {
	const path = "memory/notes/race.md"
	var armed atomic.Bool
	r := newHARouterRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == "POST" && req.URL.Path == "/api/router/files" && armed.Swap(false) {
				if err := os.WriteFile(filepath.Join(nodeRouterDir(), path), []byte("concurrent"), 0600); err != nil {
					t.Error(err)
					http.Error(w, "write failed", http.StatusInternalServerError)
					return
				}
			}
			next.ServeHTTP(w, req)
		})
	})
	a := r.primary.srv.currentSuper()
	writeTestFile(t, a.routerDir(), path, []byte("base"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	mustSyncRouter(t, b)
	if err := os.Remove(filepath.Join(b.routerDir(), path)); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if err := b.syncRouter(t.Context()); err == nil || armed.Load() {
		t.Fatalf("expected stale removal to be rejected: %v", err)
	}
	checkHandoverFile(t, r.node, path, []byte("concurrent"))
	mustSyncRouter(t, b)
	a = r.switchTo(t, r.primary, true)
	mustSyncRouter(t, a)
	for _, dir := range []string{a.routerDir(), r.node} {
		checkHandoverFile(t, dir, path, []byte("concurrent"))
	}
}

func TestHARouterHandoverRetiredPublisher(t *testing.T) {
	var calls atomic.Int32
	r := newHARouterRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/api/router/files" {
				calls.Add(1)
			}
			next.ServeHTTP(w, req)
		})
	})
	old := r.primary.srv.currentSuper()
	mustSyncRouter(t, old)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	mustSyncRouter(t, b)
	current := r.switchTo(t, r.primary, true)
	mustSyncRouter(t, current)
	before := calls.Load()
	for _, sp := range []*Super{old, b} {
		if err := sp.syncRouterWith(t.Context(), handoverNode); err == nil {
			t.Fatal("fenced publisher could sync")
		}
	}
	if calls.Load() != before {
		t.Fatal("fenced publisher reached the node")
	}
}
