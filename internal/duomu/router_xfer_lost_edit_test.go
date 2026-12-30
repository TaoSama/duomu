package duomu

import (
	"os"
	"path/filepath"
	"testing"
)

// A file saved after the last check of its content, just before a sync
// replaces it, must survive, and the next sync treats it as a conflict.
func TestRouterSyncKeepsEditSavedDuringPublication(t *testing.T) {
	const mine, theirs = "saved just now", "from the other computer"
	saves := map[string]func(t *testing.T, full string){
		"in place": func(t *testing.T, full string) { must(t, os.WriteFile(full, []byte(mine), 0o600)) },
		"by rename": func(t *testing.T, full string) {
			tmp := filepath.Join(t.TempDir(), "saved")
			must(t, os.WriteFile(tmp, []byte(mine), 0o600))
			must(t, os.Rename(tmp, full))
		},
	}
	for how, save := range saves {
		for _, side := range []string{"push", "pull"} {
			t.Run(how+"/"+side, func(t *testing.T) {
				sp, from, to := remoteRig(t)
				if side == "pull" {
					from, to = to, from
				}
				writeTestFile(t, from, peerNote, []byte("base"))
				mustSyncRouter(t, sp)
				writeTestFile(t, from, peerNote, []byte(theirs))
				saved := false
				original := routerBeforeReplace
				t.Cleanup(func() { routerBeforeReplace = original })
				routerBeforeReplace = func(full string) {
					if !saved && filepath.Base(full) == filepath.Base(peerNote) {
						saved = true
						save(t, full)
					}
				}
				if err := sp.syncRouter(t.Context()); err == nil {
					t.Error("published over a file that had changed")
				}
				if got := string(readTestFile(t, to, peerNote)); !saved || got != mine {
					t.Fatalf("the save is gone: %q", got)
				}
				mustSyncRouter(t, sp)
				for _, dir := range []string{from, to} {
					for _, content := range []string{mine, theirs} {
						if string(readTestFile(t, dir, peerNote)) == content {
							continue
						}
						copied := routerConflictPath(peerNote, hashOf(routerFile{Data: []byte(content)}, true))
						if got := string(readTestFile(t, dir, copied)); got != content {
							t.Fatalf("%q is not on %s", content, dir)
						}
					}
				}
			})
		}
	}
}
