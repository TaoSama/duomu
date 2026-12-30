package duomu

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The scenarios in this file must hold for any directory sync protocol: they
// only edit the two folders and run whole syncs.

func routerLossFiles() map[string][]byte {
	files := map[string][]byte{
		"memory/tasks/index.md":  []byte("handwritten tasks\n"),
		"memory/notes/empty.md":  {},
		"memory/notes/中文.md":     []byte("正文"),
		"memory/notes/1m.md":     bytes.Repeat([]byte("m"), 1<<20+3),
		"memory/notes/chunks.md": bytes.Repeat([]byte("0123456789abcde\n"), (9<<20)/16+1),
	}
	for i := range 120 {
		files[fmt.Sprintf("memory/notes/%03d.md", i)] = fmt.Appendf(nil, "note %d", i)
	}
	return files
}

func checkRouterFiles(t *testing.T, dir string, want map[string][]byte) {
	t.Helper()
	lost := 0
	for p, data := range want {
		got, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil || !bytes.Equal(got, data) {
			lost++
			if lost <= 3 {
				t.Errorf("%s: %s not kept (%d of %d bytes): %v", dir, p, len(got), len(data), err)
			}
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d files lost or changed", lost, len(want))
	}
}

// Without a common baseline nothing that only one side has may be removed.
func TestRouterLossFirstContact(t *testing.T) {
	for _, owner := range []string{"node", "hub"} {
		t.Run(owner, func(t *testing.T) {
			sp, hub, node := remoteRig(t)
			from, other := node, hub
			if owner == "hub" {
				from, other = hub, node
			}
			files := routerLossFiles()
			for p, data := range files {
				writeTestFile(t, from, p, data)
			}
			writeTestFile(t, other, "memory/notes/other.md", []byte("other side"))
			files["memory/notes/other.md"] = []byte("other side")
			for range 2 {
				mustSyncRouter(t, sp)
				sp.rsync = routerSync{} // the hub restarts
			}
			checkRouterFiles(t, node, files)
			checkRouterFiles(t, hub, files)
		})
	}
}

// A folder that is gone for a while (unmounted, being restored) says nothing
// about what the other side should keep.
func TestRouterLossFolderTemporarilyMissing(t *testing.T) {
	for _, side := range []string{"node", "hub"} {
		for _, part := range []string{"", "memory"} {
			t.Run(side+"/"+part, func(t *testing.T) {
				sp, hub, node := remoteRig(t)
				files := routerLossFiles()
				for p, data := range files {
					writeTestFile(t, hub, p, data)
				}
				mustSyncRouter(t, sp)
				gone, keeps := node, hub
				if side == "hub" {
					gone, keeps = hub, node
				}
				gone = filepath.Join(gone, part)
				away := filepath.Join(t.TempDir(), "away")
				if err := os.Rename(gone, away); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(gone, 0o700); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					// Refusing to sync is fine, removing files is not.
					if err := sp.syncRouter(t.Context()); err != nil {
						t.Logf("sync: %v", err)
					}
				}
				checkRouterFiles(t, keeps, files)
				checkRouterFiles(t, away, trimRouterFiles(files, part))
			})
		}
	}
}

func trimRouterFiles(files map[string][]byte, part string) map[string][]byte {
	out := map[string][]byte{}
	for p, data := range files {
		if part != "" {
			rel, err := filepath.Rel(part, p)
			if err != nil {
				continue
			}
			p = rel
		}
		out[p] = data
	}
	return out
}
