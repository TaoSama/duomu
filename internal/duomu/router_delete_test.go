package duomu

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fsnotify/fsnotify"
)

func TestRouterDeletionMissingTreeIsNotUserRemoval(t *testing.T) {
	for _, which := range []string{"hub", "node"} {
		t.Run(which, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			defer stopRouterDeletionWatch(hub)
			defer stopRouterDeletionWatch(node)
			const name = "memory/notes/keep.md"
			if err := os.MkdirAll(filepath.Join(hub, "memory/notes"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hub, name), []byte("keep me"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := sp.syncRouter(t.Context()); err != nil {
				t.Fatal(err)
			}
			lost, other := hub, node
			if which == "node" {
				lost, other = other, lost
			}
			if err := os.RemoveAll(filepath.Join(lost, "memory")); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(lost, "memory/notes"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := sp.syncRouter(t.Context()); err != nil {
				t.Logf("missing tree blocked: %v", err)
			}
			if got, err := os.ReadFile(filepath.Join(other, name)); err != nil || string(got) != "keep me" {
				t.Fatalf("unobserved tree loss propagated to %s: %q, %v", other, got, err)
			}
		})
	}
}

const deletionNote = "memory/notes/item.md"

func deletionFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "router")
	writeTestFile(t, dir, deletionNote, []byte("original"))
	t.Cleanup(func() { stopRouterDeletionWatch(dir) })
	startRouterDeletionWatch(dir)
	return dir
}

func readActualRemovals(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := readRouterFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := routerDeletionSnapshot(dir, files)
	if err != nil {
		t.Fatal(err)
	}
	return deleted
}

func TestRouterDeletionObservedFileAndRename(t *testing.T) {
	for _, op := range []string{"remove", "rename"} {
		t.Run(op, func(t *testing.T) {
			dir := deletionFixture(t)
			src := filepath.Join(dir, deletionNote)
			if op == "remove" {
				if err := os.Remove(src); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Rename(src, filepath.Join(dir, "memory", "moved.md")); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				got := readActualRemovals(t, dir)
				if len(got) != 1 || got[deletionNote] != uploadDigest([]byte("original")) {
					t.Fatalf("lost or wrong removal: %v", got)
				}
				stopRouterDeletionWatch(dir)
			}
			writeTestFile(t, dir, deletionNote, []byte("replacement"))
			if got := readActualRemovals(t, dir); len(got) != 0 {
				t.Fatalf("resurrected tombstone: %v", got)
			}
			if err := os.Remove(src); err != nil {
				t.Fatal(err)
			}
			if got := readActualRemovals(t, dir)[deletionNote]; got != uploadDigest([]byte("replacement")) {
				t.Fatalf("wrong replacement hash %q", got)
			}
		})
	}
}

func TestRouterDeletionNoWitness(t *testing.T) {
	dir := deletionFixture(t)
	if got, err := routerDeletionSnapshot(dir, nil); err != nil || len(got) != 0 {
		t.Fatalf("partial scan authorized deletion: %v %v", got, err)
	}
	startRouterDeletionWatch(dir)
	stopRouterDeletionWatch(dir)
	if err := os.Remove(filepath.Join(dir, deletionNote)); err != nil {
		t.Fatal(err)
	}
	if got := readActualRemovals(t, dir); len(got) != 0 {
		t.Fatalf("no event was recorded: %v", got)
	}
}

func TestRouterDeletionTreeGeneration(t *testing.T) {
	for _, sub := range []string{"", "memory", "memory/notes"} {
		t.Run(sub, func(t *testing.T) {
			dir := deletionFixture(t)
			if err := os.RemoveAll(filepath.Join(dir, sub)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dir, "memory/notes"), 0700); err != nil {
				t.Fatal(err)
			}
			if got := readActualRemovals(t, dir); len(got) != 0 {
				t.Fatalf("lost tree turned into tombstones: %v", got)
			}
			stopRouterDeletionWatch(dir)
			if got := readActualRemovals(t, dir); len(got) != 0 {
				t.Fatalf("lost tree replayed after restart: %v", got)
			}
		})
	}
}

func TestRouterDeletionExplicitHandover(t *testing.T) {
	dir := deletionFixture(t)
	files, err := readRouterFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	const old = "memory/notes/moved.md"
	hash := uploadDigest([]byte("deleted at origin"))
	if err := resetRouterDeletionSnapshot(dir, files, map[string]string{old: hash}); err != nil {
		t.Fatal(err)
	}
	stopRouterDeletionWatch(dir)
	if got := readActualRemovals(t, dir); len(got) != 1 || got[old] != hash {
		t.Fatalf("missing handover record: %v", got)
	}
	stopRouterDeletionWatch(dir)
	if err := os.WriteFile(routerDeletionFile(dir), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := routerDeletionSnapshot(dir, files); err == nil {
		t.Fatal("corrupt journal accepted")
	}
}

func TestRouterDeletionAliasAndGracefulRestart(t *testing.T) {
	dir := deletionFixture(t)
	alias := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(filepath.Dir(dir), alias); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(alias, "router")
	startRouterDeletionWatch(viaAlias)
	if err := os.Remove(filepath.Join(dir, deletionNote)); err != nil {
		t.Fatal(err)
	}
	stopRouterDeletionWatch(viaAlias)
	routerDeletionWatches.Lock()
	active := routerDeletionWatches.watches[routerWatchKey(dir)] != nil
	routerDeletionWatches.Unlock()
	if active {
		t.Fatal("home alias left a duplicate observer")
	}
	if got := readActualRemovals(t, dir)[deletionNote]; got != uploadDigest([]byte("original")) {
		t.Fatalf("shutdown lost the last witnessed deletion, got %q", got)
	}
}

func TestRouterDeletionCheckedUnlink(t *testing.T) {
	dir := deletionFixture(t)
	stopRouterDeletionWatch(dir)
	hash := uploadDigest([]byte("original"))
	if err := recordRouterDeletion(dir, deletionNote, hash); err == nil {
		t.Fatal("tombstone recorded while file was live")
	}
	if err := os.Remove(filepath.Join(dir, deletionNote)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := recordRouterDeletion(dir, deletionNote, hash); err != nil {
			t.Fatal(err)
		}
		stopRouterDeletionWatch(dir)
		if got := readActualRemovals(t, dir); len(got) != 1 || got[deletionNote] != hash {
			t.Fatalf("missing or duplicated record: %v", got)
		}
	}
	for _, p := range []string{"../unrelated", "", "/outside"} {
		if err := recordRouterDeletion(dir, p, hash); err == nil {
			t.Errorf("accepted unsafe deletion %q", p)
		}
	}
	if err := recordRouterDeletion(dir, deletionNote, "bad"); err == nil {
		t.Error("invalid digest accepted")
	}
}

func TestRouterDeletionBulkTreeLoss(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "router")
	t.Cleanup(func() { stopRouterDeletionWatch(dir) })
	for i := range 2000 {
		writeTestFile(t, dir, fmt.Sprintf("memory/notes/%04d.md", i), []byte("never propagate a lost tree"))
	}
	startRouterDeletionWatch(dir)
	if err := os.RemoveAll(filepath.Join(dir, "memory")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "memory/notes"), 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := readActualRemovals(t, dir); len(got) != 0 {
			t.Fatalf("tree loss published %d removals", len(got))
		}
		stopRouterDeletionWatch(dir)
	}
}

func TestRouterDeletionPersistsWhileDisconnected(t *testing.T) {
	dir := deletionFixture(t)
	if err := os.Remove(filepath.Join(dir, deletionNote)); err != nil {
		t.Fatal(err)
	}
	// No sync, journal API or graceful close before verifying the disk image.
	waitFor(t, "disconnected router deletion", func() bool {
		data, err := os.ReadFile(routerDeletionFile(dir))
		if os.IsNotExist(err) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		var journal routerRemovalJournal
		if err := json.Unmarshal(data, &journal); err != nil {
			t.Fatal(err)
		}
		return journal.Deleted[deletionNote].Previous == uploadDigest([]byte("original"))
	})
}

func TestRouterDeletionSubtreeHistory(t *testing.T) {
	for _, action := range []string{"remove", "rename", "purge", "purge-unwatched"} {
		t.Run(action, func(t *testing.T) {
			h := newTestHAHub(t, "primary", "test", HAOptions{})
			dir := filepath.Join(h.dir, "router")
			sub := "memory/notes/project"
			if strings.HasPrefix(action, "purge") {
				sub = "wb/user-a"
			}
			const content = "saved"
			for _, rel := range []string{"/2026-12-20.md", "/nested/other.md"} {
				writeHARouterSample(t, h.dir, sub+rel, []byte(content))
			}
			const note = "memory/notes/wb-user-a.md"
			isPurge := strings.HasPrefix(action, "purge")
			if isPurge {
				writeHARouterSample(t, h.dir, note, []byte(content))
			}
			first, _, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer first.cleanup()
			snap, err := readHARouterSnapshot(t.Context(), first.path, first.epoch, first.seq)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkpointHARouterTree(h.dir, snap.data); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(dir, sub)
			switch action {
			case "remove":
				err = os.RemoveAll(old)
			case "rename":
				err = os.Rename(old, old+"-v2")
			default:
				if action == "purge-unwatched" {
					stopRouterDeletionWatch(dir)
				}
				err = (&workbench{router: dir}).purge("user-a")
			}
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				next, _, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
				if err != nil {
					t.Fatal(err)
				}
				next.cleanup()
				got := readActualRemovals(t, dir)
				if isPurge {
					if got[note] != uploadDigest([]byte(content)) {
						t.Fatalf("missing purge note: %v", got)
					}
					delete(got, note)
				}
				if len(got) != 2 || got[sub+"/2026-12-20.md"] != uploadDigest([]byte(content)) || got[sub+"/nested/other.md"] != uploadDigest([]byte(content)) {
					t.Fatalf("directory removals: %v", got)
				}
				if action == "rename" {
					checkHandoverFile(t, dir, sub+"-v2/nested/other.md", []byte(content))
				}
				stopRouterDeletionWatch(dir)
			}
		})
	}
}

func TestRouterDeletionTransientErrors(t *testing.T) {
	for _, failure := range []string{"save", "save-stop", "overflow"} {
		t.Run(failure, func(t *testing.T) {
			dir := deletionFixture(t)
			routerDeletionWatches.Lock()
			w := routerDeletionWatches.watches[routerWatchKey(dir)]
			routerDeletionWatches.Unlock()
			if w == nil {
				t.Fatal("no observer for fault injection")
			}
			if failure == "overflow" {
				w.watch.Errors <- fsnotify.ErrEventOverflow
			} else {
				if err := os.Mkdir(routerDeletionFile(dir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(dir, deletionNote)); err != nil {
					t.Fatal(err)
				}
			}
			waitFor(t, "deletion watcher fault", func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return w.err != nil
			})
			if failure != "overflow" {
				if err := os.Remove(routerDeletionFile(dir)); err != nil {
					t.Fatal(err)
				}
				if failure == "save-stop" {
					stopRouterDeletionWatch(dir)
				}
			}
			for range 2 {
				got := readActualRemovals(t, dir)
				if failure != "overflow" && got[deletionNote] != uploadDigest([]byte("original")) {
					t.Fatalf("lost removal after save failure: %v", got)
				}
				if failure == "overflow" && len(got) > 0 {
					t.Fatalf("overflow authorized deletion: %v", got)
				}
				stopRouterDeletionWatch(dir)
			}
		})
	}
}

func TestRouterDeletionNeverRetiresMissingMemoryRoot(t *testing.T) {
	for _, action := range []string{"move", "remove"} {
		t.Run(action, func(t *testing.T) {
			dir := deletionFixture(t)
			memory := filepath.Join(dir, "memory")
			if action == "remove" {
				if err := os.RemoveAll(memory); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(memory, filepath.Join(filepath.Dir(dir), "moved")); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := readActualRemovals(t, dir); len(got) != 0 {
					t.Fatalf("lost memory became authorized deletions: %v", got)
				}
				stopRouterDeletionWatch(dir)
			}
		})
	}
}

func TestRouterDeletionPromotedRestartAfterPurge(t *testing.T) {
	r := newHARouterRig(t)
	a := r.primary.srv.currentSuper()
	const name = "wb/user-a/2026-12-20.md"
	writeTestFile(t, a.routerDir(), name, []byte("workbench"))
	mustSyncRouter(t, a)
	r.pair(t)
	b := r.switchTo(t, r.standby, true)
	h := r.standby
	checkHandoverFile(t, b.routerDir(), name, []byte("workbench"))
	if err := (&workbench{router: b.routerDir()}).purge("user-a"); err != nil {
		t.Fatal(err)
	}
	stopRouterDeletionWatch(b.routerDir())
	m := newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
	if st := m.routerStatus; m.Role() != "primary" || st.ReadOnly || !st.Verified {
		t.Fatalf("promoted restart after purge: role=%s status=%+v", m.Role(), st)
	}
	if got := readActualRemovals(t, b.routerDir())[name]; got != uploadDigest([]byte("workbench")) {
		t.Fatalf("purge evidence lost across restart: %q", got)
	}
}

func TestRouterDeletionReleasesRemovedRoot(t *testing.T) {
	dir := deletionFixture(t)
	key := routerWatchKey(dir)
	routerDeletionWatches.Lock()
	armed := routerDeletionWatches.watches[key] != nil
	routerDeletionWatches.Unlock()
	if !armed {
		t.Fatal("missing root observer")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "release removed Router root", func() bool {
		routerDeletionWatches.Lock()
		defer routerDeletionWatches.Unlock()
		return routerDeletionWatches.watches[key] == nil
	})
}
