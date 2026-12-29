package duomu

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestHARouterOnlyChangeInvalidatesSnapshot(t *testing.T) {
	h := newTestHAHub(t, "primary", "lab", HAOptions{PeerToken: "peer"})
	path := filepath.Join(h.dir, "router", "memory", "note.md")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	first, _, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer first.cleanup()
	if err := os.WriteFile(path, []byte("edited"), 0600); err != nil {
		t.Fatal(err)
	}
	second, cached, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), first.sha256, first.epoch)
	if err != nil {
		t.Fatal(err)
	}
	if second.cleanup != nil {
		defer second.cleanup()
	}
	if cached || second.sha256 == first.sha256 || second.seq <= first.seq {
		t.Fatal("router-only change reused stale HA snapshot")
	}
}

func TestHARouterPromotedRestartRequiresInstalledGeneration(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	const path = "memory/notes/inbox.md"
	writeTestFile(t, a.routerDir(), path, []byte("keep"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	h := r.standby
	restart := func() HARouterStatus {
		m := newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
		if m.Role() != "primary" {
			t.Fatalf("lost promoted role: %s", m.Role())
		}
		return m.routerStatus
	}
	if st := restart(); st.ReadOnly || !st.Verified {
		t.Fatalf("healthy directory did not survive restart: %+v", st)
	}
	stopRouterDeletionWatch(b.routerDir())
	if err := os.Remove(filepath.Join(b.routerDir(), path)); err != nil {
		t.Fatal(err)
	}
	if st := restart(); !st.ReadOnly || st.Verified || st.Error == "" {
		t.Fatalf("unwitnessed disappearance enabled publication: %+v", st)
	}
	writeTestFile(t, b.routerDir(), path, []byte("keep"))
	if _, err := h.ha.db.Exec("DELETE FROM kv WHERE k=?", haRouterOriginKey); err != nil {
		t.Fatal(err)
	}
	if st := restart(); !st.ReadOnly || st.Error == "" {
		t.Fatalf("pre-upgrade promotion enabled publication: %+v", st)
	}
}

func TestHARouterRejectsReplicaDamagedDuring304(t *testing.T) {
	const peer = "synthetic"
	a := newTestHAHub(t, "primary", "a", HAOptions{PeerToken: peer})
	b := newTestHAHub(t, "warm", "b", HAOptions{Standby: true, PeerToken: peer, PrimaryURL: a.ts.URL})
	const path = "memory/notes/keep.md"
	writeHARouterSample(t, a.dir, path, []byte("keep"))
	if !b.ha.standbyPullOnce(t.Context(), a.ts.URL) {
		t.Fatal("first pull")
	}
	st := b.ha.Status().Router
	cache := filepath.Join(b.dir, haStandbySubdir, "router", st.Digest, path)
	damaged := make(chan error, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			damaged <- os.Remove(cache)
		}
		a.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	b.ha.standbyPullOnce(t.Context(), proxy.URL)
	select {
	case err := <-damaged:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("missing conditional request")
	}
	if got := b.ha.Status().Router; got.Verified || !got.ReadOnly || got.Error == "" {
		t.Fatalf("advertised damaged replica: %+v", got)
	}
	if !b.ha.standbyPullOnce(t.Context(), a.ts.URL) || !b.ha.Status().Router.Verified {
		t.Fatal("did not repair replica")
	}
	checkHandoverFile(t, filepath.Dir(cache), filepath.Base(cache), []byte("keep"))
}

func TestHARouterReplicaRepairsSameSizeReplacement(t *testing.T) {
	const peer = "test"
	a := newTestHAHub(t, "primary", "a", HAOptions{PeerToken: peer})
	b := newTestHAHub(t, "warm", "b", HAOptions{Standby: true, PeerToken: peer, PrimaryURL: a.ts.URL})
	const name = "memory/notes/entry.md"
	writeHARouterSample(t, a.dir, name, []byte("keep"))
	pull := func() HARouterStatus {
		t.Helper()
		if !b.ha.standbyPullOnce(t.Context(), a.ts.URL) || !b.ha.Status().Router.Verified {
			t.Fatal(b.ha.Status().Router)
		}
		return b.ha.Status().Router
	}
	first := pull()
	if pull().Seq != first.Seq {
		t.Fatal("unchanged generation was rebuilt")
	}
	dir := filepath.Join(b.dir, haStandbySubdir, "router", first.Digest)
	file := filepath.Join(dir, name)
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(b.dir, "replacement")
	if err := os.WriteFile(replacement, []byte("lost"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, file); err != nil {
		t.Fatal(err)
	}
	if repaired := pull(); repaired.Seq <= first.Seq || repaired.Digest != first.Digest {
		t.Fatalf("replacement did not force a fresh pull: %+v", repaired)
	}
	checkHandoverFile(t, dir, name, []byte("keep"))
}
