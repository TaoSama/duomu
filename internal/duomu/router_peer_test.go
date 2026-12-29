package duomu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

const peerNote = "memory/notes/peer.md"

func TestRouterPeerFirstContactLargeFiles(t *testing.T) {
	sp, hub, node := remoteRig(t)
	data := bytes.Repeat([]byte{'x'}, (1<<20)+3)
	name := func(i int) string { return fmt.Sprintf("memory/notes/%03d.md", i) }
	for i := range 101 {
		data[0] = byte(i)
		writeTestFile(t, node, name(i), data)
	}
	mustSyncRouter(t, sp)
	for i := range 101 {
		data[0] = byte(i)
		for _, dir := range []string{hub, node} {
			if !bytes.Equal(readTestFile(t, dir, name(i)), data) {
				t.Fatalf("missing original %s in %s", name(i), dir)
			}
		}
	}
	// The reverse direction must handle an aggregate larger than a single POST.
	for i := range 101 {
		data[0] = byte(i)
		data[1] = 'y'
		writeTestFile(t, hub, name(i), data)
	}
	mustSyncRouter(t, sp)
	for i := range 101 {
		data[0] = byte(i)
		if !bytes.Equal(readTestFile(t, node, name(i)), data) {
			t.Fatalf("not restored %s", name(i))
		}
	}
}

func TestRouterPeerLostAckOfflineEdit(t *testing.T) {
	for _, delta := range []time.Duration{-time.Minute, 0, time.Minute} {
		t.Run(delta.String(), func(t *testing.T) {
			var lose atomic.Bool
			sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && lose.Swap(false) {
						applied := httptest.NewRecorder()
						next.ServeHTTP(applied, r)
						if applied.Code != http.StatusOK {
							t.Errorf("node apply: %s", applied.Body.String())
						}
						http.Error(w, "lost ack", http.StatusBadGateway)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			writeTestFile(t, hub, peerNote, []byte("old"))
			mustSyncRouter(t, sp)
			writeTestFile(t, hub, peerNote, []byte("new"))
			lose.Store(true)
			if err := sp.syncRouter(t.Context()); err == nil {
				t.Fatal("expected lost ack")
			}
			if got := string(readTestFile(t, node, peerNote)); got != "new" {
				t.Fatalf("not applied: %q", got)
			}
			info, err := os.Stat(filepath.Join(hub, peerNote))
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, node, peerNote, []byte("USR"))
			mtime := info.ModTime().Add(delta)
			if err := os.Chtimes(filepath.Join(node, peerNote), mtime, mtime); err != nil {
				t.Fatal(err)
			}
			sp.rsync = routerSync{}
			mustSyncRouter(t, sp)
			mustSyncRouter(t, sp)
			for _, dir := range []string{hub, node} {
				if got := string(readTestFile(t, dir, peerNote)); got != "USR" {
					t.Fatalf("offline edit overwritten on %s with %q", dir, got)
				}
			}
		})
	}
}

func TestRouterPeerGeneratedManual(t *testing.T) {
	for _, scenario := range []string{"first contact", "newer node receipt", "awaiting generation"} {
		t.Run(scenario, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			const manual = "ROUTER.md"
			const note = "memory/notes/ROUTER.md"
			if scenario == "newer node receipt" {
				writeTestFile(t, hub, manual, []byte("initial"))
				mustSyncRouter(t, sp)
				// The node has acknowledged a different Hub since this snapshot.
				if err := storeRouterReceipt(node, routerReceipt{ID: randomToken()}); err != nil {
					t.Fatal(err)
				}
			}
			writeTestFile(t, node, manual, []byte("old node manual"))
			writeTestFile(t, hub, note, []byte("hub note"))
			writeTestFile(t, node, note, []byte("node note"))
			if scenario == "awaiting generation" {
				mustSyncRouter(t, sp)
				if _, err := os.Stat(filepath.Join(hub, manual)); !os.IsNotExist(err) {
					t.Errorf("imported node manual before discovery finished: %v", err)
				}
				if got := string(readTestFile(t, node, manual)); got != "old node manual" {
					t.Errorf("lost node manual before generation: %q", got)
				}
			}
			writeTestFile(t, hub, manual, []byte("current hub manual"))
			mustSyncRouter(t, sp)
			mustSyncRouter(t, sp)
			for _, dir := range []string{hub, node} {
				if got := string(readTestFile(t, dir, manual)); got != "current hub manual" {
					t.Errorf("wrong manual in %s: %q", dir, got)
				}
				if matches, err := filepath.Glob(filepath.Join(dir, ".conflicts", "*", manual)); err != nil || len(matches) != 0 {
					t.Errorf("generated manual left conflicts in %s: %v, %v", dir, matches, err)
				}
				if got := string(readTestFile(t, dir, note)); got != "hub note" {
					t.Errorf("unexpected note in %s: %q", dir, got)
				}
				archive := routerConflictPath(note, uploadDigest([]byte("node note")))
				if got := string(readTestFile(t, dir, archive)); got != "node note" {
					t.Errorf("lost user note under matching basename in %s: %q", dir, got)
				}
			}
		})
	}
}

func TestRouterPeerManualEditWithSharedReceipt(t *testing.T) {
	sp, hub, node := remoteRig(t)
	const manual = "ROUTER.md"
	writeTestFile(t, hub, manual, []byte("initial"))
	mustSyncRouter(t, sp)
	writeTestFile(t, node, manual, []byte("node edit"))
	writeTestFile(t, hub, manual, []byte("new manual"))
	mustSyncRouter(t, sp)
	for _, dir := range []string{hub, node} {
		if got := string(readTestFile(t, dir, manual)); got != "node edit" {
			t.Errorf("lost live node edit in %s: %q", dir, got)
		}
		archive := routerConflictPath(manual, uploadDigest([]byte("new manual")))
		if got := string(readTestFile(t, dir, archive)); got != "new manual" {
			t.Errorf("lost generated version in %s: %q", dir, got)
		}
	}
}

func TestRouterPeerConflictKeepsBoth(t *testing.T) {
	sp, hub, node := remoteRig(t)
	writeTestFile(t, hub, peerNote, []byte("base"))
	mustSyncRouter(t, sp)
	writeTestFile(t, node, peerNote, []byte("node change"))
	writeTestFile(t, hub, peerNote, []byte("hub change"))
	mustSyncRouter(t, sp)
	mustSyncRouter(t, sp)
	for _, dir := range []string{hub, node} {
		got := map[string]bool{string(readTestFile(t, dir, peerNote)): true}
		matches, err := filepath.Glob(filepath.Join(dir, ".conflicts", "*", peerNote))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range matches {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			got[string(b)] = true
		}
		if !got["node change"] || !got["hub change"] || len(matches) != 1 {
			t.Fatalf("conflict on %s lost a version: %v", dir, got)
		}
	}
}

func TestRouterPeerRejectLegacyDestruction(t *testing.T) {
	t.Setenv("DUOMU_HOME", t.TempDir())
	node := nodeRouterDir()
	writeTestFile(t, node, peerNote, []byte("existing"))
	w := httptest.NewRecorder()
	(&Server{node: true}).getRouterFiles(w, httptest.NewRequest("GET", "/api/router/files", nil))
	if w.Code != http.StatusUpgradeRequired {
		t.Fatalf("legacy discovery succeeded: %d", w.Code)
	}
	for _, c := range []routerChanges{{Del: []string{peerNote}}, {Put: map[string]routerFile{peerNote: {Data: []byte("legacy")}}}} {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		(&Server{node: true}).putRouterFiles(w, httptest.NewRequest("POST", "/api/router/files", bytes.NewReader(b)))
		if w.Code == 200 || string(readTestFile(t, node, peerNote)) != "existing" {
			t.Fatalf("legacy request applied: %d", w.Code)
		}
	}
}

func TestRouterPeerReceiptReplayAndCAS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "router")
	t.Cleanup(func() { stopRouterDeletionWatch(dir) })
	makeRequest := func(parent, previous, value string) routerCommit {
		return routerCommit{ID: randomToken(), Parent: parent, Expect: map[string]string{peerNote: previous}, Commit: routerChanges{Put: map[string]routerFile{peerNote: {Data: []byte(value)}}}}
	}
	initial := makeRequest("", "", "first")
	if ack, err := applyRouterCommit(dir, initial); err != nil || ack.ID != initial.ID {
		t.Fatalf("initial receipt: %v %v", ack, err)
	}
	stopRouterDeletionWatch(dir)
	writeTestFile(t, dir, peerNote, []byte("offline"))
	if ack, err := applyRouterCommit(dir, initial); err != nil || ack.ID != initial.ID {
		t.Fatalf("redelivery: %v %v", ack, err)
	}
	stale := makeRequest(initial.ID, uploadDigest([]byte("first")), "obsolete")
	if _, err := applyRouterCommit(dir, stale); err == nil {
		t.Fatal("stale preimage accepted")
	}
	if got := string(readTestFile(t, dir, peerNote)); got != "offline" {
		t.Fatalf("lost offline edit: %q", got)
	}
	latest := makeRequest(initial.ID, uploadDigest([]byte("offline")), "acknowledged")
	if _, err := applyRouterCommit(dir, latest); err != nil {
		t.Fatal(err)
	}
	if _, err := applyRouterCommit(dir, initial); err == nil {
		t.Fatal("old parent accepted")
	}
	if got := string(readTestFile(t, dir, peerNote)); got != "acknowledged" {
		t.Fatalf("replayed stale content: %q", got)
	}
}

func TestRouterPeerDeleteVersusEdit(t *testing.T) {
	for _, deleteAt := range []string{"node", "hub"} {
		t.Run(deleteAt, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			writeTestFile(t, hub, peerNote, []byte("shared"))
			mustSyncRouter(t, sp)
			remove, edit := node, hub
			if deleteAt == "hub" {
				remove, edit = hub, node
			}
			if err := os.Remove(filepath.Join(remove, peerNote)); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, edit, peerNote, []byte("edited"))
			mustSyncRouter(t, sp)
			mustSyncRouter(t, sp)
			marker, record := routerDeleteConflict(peerNote, uploadDigest([]byte("shared")))
			for _, dir := range []string{hub, node} {
				if got := string(readTestFile(t, dir, peerNote)); got != "edited" {
					t.Fatalf("lost concurrent edit: %q", got)
				}
				if !bytes.Equal(readTestFile(t, dir, marker), record.Data) {
					t.Fatal("missing delete conflict")
				}
			}
		})
	}
}

func TestRouterPeerDeletionRequiresReceiptAndWitness(t *testing.T) {
	f := routerFile{Data: []byte("shared")}
	prior := map[string]string{peerNote: hashOf(f, true)}
	removed := map[string]string{peerNote: uploadDigest([]byte("edited before removal"))}
	node := map[string]routerFile{peerNote: f}
	for _, tc := range []struct {
		name            string
		base, tombstone map[string]string
		wantDelete      bool
	}{
		{"first contact", nil, removed, false},
		{"missing evidence", prior, nil, false},
		{"edited then removed", prior, removed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push, pull, _, _, _ := planRouterSyncDetailed(nil, node, tc.base, tc.tombstone, nil, false)
			if (len(push.Del) == 1) != tc.wantDelete || (len(pull.Put) == 1) == tc.wantDelete {
				t.Fatalf("push=%v pull=%v", push, pull)
			}
		})
	}
}

func TestRouterPeerLargeConcurrentVersions(t *testing.T) {
	sp, hub, node := remoteRig(t)
	left, right := bytes.Repeat([]byte("H"), maxRouterFile+133), bytes.Repeat([]byte("N"), maxRouterFile+77)
	writeTestFile(t, hub, peerNote, left)
	writeTestFile(t, node, peerNote, right)
	mustSyncRouter(t, sp)
	archive := routerConflictPath(peerNote, uploadDigest(right))
	for range 2 {
		for _, dir := range []string{hub, node} {
			if !bytes.Equal(readTestFile(t, dir, peerNote), left) || !bytes.Equal(readTestFile(t, dir, archive), right) {
				t.Fatalf("large conflict truncated in %s", dir)
			}
		}
		mustSyncRouter(t, sp)
	}
}

func TestRouterPeerDisconnectedBeforeDelete(t *testing.T) {
	var disconnect atomic.Bool
	sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && disconnect.Swap(false) {
				http.Error(w, "dropped request", http.StatusBadGateway)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	writeTestFile(t, hub, peerNote, []byte("shared"))
	mustSyncRouter(t, sp)
	if err := os.Remove(filepath.Join(hub, peerNote)); err != nil {
		t.Fatal(err)
	}
	disconnect.Store(true)
	if err := sp.syncRouter(t.Context()); err == nil {
		t.Fatal("expected disconnect")
	}
	if got := string(readTestFile(t, node, peerNote)); got != "shared" {
		t.Fatal("request unexpectedly applied")
	}
	sp.rsync = routerSync{}
	mustSyncRouter(t, sp)
	mustSyncRouter(t, sp)
	for _, dir := range []string{hub, node} {
		if _, err := os.Stat(filepath.Join(dir, peerNote)); !os.IsNotExist(err) {
			t.Fatalf("delete lost across reconnect: %s %v", dir, err)
		}
	}
}

func TestRouterPeerRejectUnwitnessedDeletion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "router")
	writeTestFile(t, dir, peerNote, []byte("shared"))
	expect := map[string]string{peerNote: uploadDigest([]byte("shared"))}
	for _, op := range []routerChanges{{Del: []string{peerNote}}, {DelIfHash: expect}} {
		req := routerCommit{ID: randomToken(), Expect: expect, Commit: op}
		if _, err := applyRouterCommit(dir, req); err == nil {
			t.Fatal("accepted delete without a witness")
		}
		if got := string(readTestFile(t, dir, peerNote)); got != "shared" {
			t.Fatal("unwitnessed deletion affected data")
		}
	}
}

func TestRouterPeerOldSnapshotSeesNewerReceiptAndOfflineRevert(t *testing.T) {
	sp, hub, node := remoteRig(t)
	const deleted = "memory/notes/deleted.md"
	for _, p := range []string{peerNote, deleted} {
		writeTestFile(t, hub, p, []byte("old"))
	}
	mustSyncRouter(t, sp)
	// Simulate a newer primary having already published an update. This hub
	// still has the old DB and a newer local copy in its snapshot.
	peer, err := routerPeerSnapshot(node)
	if err != nil {
		t.Fatal(err)
	}
	update := routerCommit{ID: randomToken(), Parent: peer.Receipt, Expect: map[string]string{peerNote: uploadDigest([]byte("old"))}, Commit: routerChanges{Put: map[string]routerFile{peerNote: {Data: []byte("new")}}}}
	if _, err := applyRouterCommit(node, update); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, hub, peerNote, []byte("new"))
	writeTestFile(t, node, peerNote, []byte("old"))
	if err := os.Remove(filepath.Join(node, deleted)); err != nil {
		t.Fatal(err)
	}
	sp.rsync = routerSync{}
	mustSyncRouter(t, sp)
	mustSyncRouter(t, sp)
	for _, dir := range []string{hub, node} {
		if got := string(readTestFile(t, dir, peerNote)); got != "old" {
			t.Fatalf("overwrote the offline revert with %q", got)
		}
		if got := string(readTestFile(t, dir, routerConflictPath(peerNote, uploadDigest([]byte("new"))))); got != "new" {
			t.Fatalf("lost the other version: %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, deleted)); !os.IsNotExist(err) {
			t.Fatalf("lost witnessed node deletion in %q: %v", dir, err)
		}
	}
}

func TestRouterPeerFencedDuringExchange(t *testing.T) {
	for _, phase := range []string{"discovery", "post", "fetch"} {
		t.Run(phase, func(t *testing.T) {
			fence := make(chan *haManager, 1)
			var posts atomic.Int32
			r := newHARouterRigWith(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method == http.MethodPost {
						posts.Add(1)
					}
					// Buffer the response so the hub cannot read it until after fencing.
					response := httptest.NewRecorder()
					next.ServeHTTP(response, req)
					stage := "discovery"
					if req.Method == http.MethodPost {
						stage = "post"
					} else if req.URL.Query().Get("file") != "" {
						stage = "fetch"
					}
					if phase == stage {
						select {
						case m := <-fence:
							m.mu.Lock()
							m.routerStatus.ReadOnly = true
							m.mu.Unlock()
						default:
						}
					}
					w.WriteHeader(response.Code)
					if _, err := w.Write(response.Body.Bytes()); err != nil {
						t.Error(err)
					}
				})
			})
			sp := r.primary.srv.currentSuper()
			mustSyncRouter(t, sp)
			writeTestFile(t, r.node, peerNote, bytes.Repeat([]byte("n"), maxRouterFile+7))
			if phase != "fetch" {
				writeTestFile(t, sp.routerDir(), "memory/notes/new.md", []byte("hub"))
			}
			before := posts.Load()
			fence <- r.primary.ha
			if err := sp.syncRouter(t.Context()); err == nil || len(fence) != 0 {
				t.Fatalf("sync ignored fence: %v", err)
			}
			if phase == "discovery" && posts.Load() != before {
				t.Fatal("retired primary published after GET")
			}
			if _, err := os.Stat(filepath.Join(sp.routerDir(), peerNote)); !os.IsNotExist(err) {
				t.Fatalf("fenced hub wrote pulled data: %v", err)
			}
		})
	}
}

func TestRouterPeerRejectLegacyDiscovery(t *testing.T) {
	var posts atomic.Int32
	sp, hub, node := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				posts.Add(1)
				next.ServeHTTP(w, r)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"dir": nodeRouterDir(), "files": map[string]routerFile{}})
		})
	})
	writeTestFile(t, hub, peerNote, []byte("hub"))
	writeTestFile(t, node, peerNote, []byte("node"))
	if err := sp.syncRouter(t.Context()); err != errRouterPeerUpgrade || posts.Load() != 0 {
		t.Fatalf("legacy sync: %v, posts=%d", err, posts.Load())
	}
	if string(readTestFile(t, hub, peerNote)) != "hub" || string(readTestFile(t, node, peerNote)) != "node" {
		t.Fatal("legacy discovery changed a file")
	}
}
