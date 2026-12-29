package duomu

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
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
