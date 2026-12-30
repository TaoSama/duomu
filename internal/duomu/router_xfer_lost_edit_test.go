package duomu

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// Files saved after the last check of the content, just before and just after
// a sync swaps its version in, all survive on both computers.
func TestRouterSyncKeepsEditSavedDuringPublication(t *testing.T) {
	const before, after, theirs = "saved before the swap", "saved after the swap", "from the other computer"
	saves := map[string]func(t *testing.T, full, content string){
		"in place": func(t *testing.T, full, content string) { must(t, os.WriteFile(full, []byte(content), 0o600)) },
		"by rename": func(t *testing.T, full, content string) {
			tmp := filepath.Join(t.TempDir(), "saved")
			must(t, os.WriteFile(tmp, []byte(content), 0o600))
			must(t, os.Rename(tmp, full))
		},
	}
	for how, save := range saves {
		for _, side := range []string{"push", "pull"} {
			for name, contents := range map[string][]string{"once": {before}, "twice": {before, after}} {
				t.Run(how+"/"+side+"/"+name, func(t *testing.T) {
					sp, from, to := remoteRig(t)
					if side == "pull" {
						from, to = to, from
					}
					writeTestFile(t, from, peerNote, []byte("base"))
					mustSyncRouter(t, sp)
					writeTestFile(t, from, peerNote, []byte(theirs))
					left := contents
					atRouterReplace(t, func(full string) {
						if len(left) > 0 {
							save(t, full, left[0])
							left = left[1:]
						}
					})
					if !canSwapFiles(t, to) { // the save is noticed, and the commit refused
						if err := sp.syncRouter(t.Context()); err == nil || string(readTestFile(t, to, peerNote)) != before {
							t.Fatalf("published over a save: %v", err)
						}
						return
					}
					mustSyncRouter(t, sp)
					if len(left) != 0 {
						t.Fatal("nothing was replaced")
					}
					mustSyncRouter(t, sp)
					want := append([]string{theirs}, contents...)
					if name == "twice" {
						want = contents // the last save was made on top of theirs
					}
					for _, dir := range []string{from, to} {
						if got := string(readTestFile(t, dir, peerNote)); got != after && got != theirs {
							t.Fatalf("%q on %s", got, dir)
						}
						for _, content := range want {
							if string(readTestFile(t, dir, peerNote)) == content {
								continue
							}
							copied := routerConflictPath(peerNote, uploadDigest([]byte(content)))
							if got := string(readTestFile(t, dir, copied)); got != content {
								t.Fatalf("%q is not on %s", content, dir)
							}
						}
						if left := interruptedRouterFiles(t, dir); len(left) != 0 {
							t.Fatalf("left over: %q", left)
						}
					}
				})
			}
		}
	}
}

// A crash right after the swap leaves the displaced save under .conflicts/,
// out of reach of the staging cleanup, and the next sync brings it over.
func TestRouterReplaceSurvivesCrash(t *testing.T) {
	sp, hub, node := remoteRig(t)
	writeTestFile(t, hub, peerNote, []byte("base"))
	mustSyncRouter(t, sp)
	if !canSwapFiles(t, node) {
		t.Skip("this filesystem cannot swap files")
	}
	stage := routerStageDir(node, routerXferScope)
	writeTestFile(t, stage, "new.part", []byte("new"))
	steps := 0
	atRouterReplace(t, func(full string) {
		if steps++; steps == 2 {
			panic("crash")
		}
		must(t, os.WriteFile(full, []byte("just saved"), 0o600))
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("did not get to the crash")
			}
		}()
		f := routerFile{SHA: uploadDigest([]byte("new")), Size: 3, staged: filepath.Join(stage, "new.part")}
		t.Error(publishRouterFile(node, peerNote, f, map[string]string{peerNote: uploadDigest([]byte("base"))}))
	}()
	routerReplaceStep = func(string) {}
	stopRouterDeletionWatch(node)
	sp.rsync = routerSync{}
	(&xferUploadManager{}).cleanRoot(filepath.Dir(stage), time.Now().AddDate(1, 0, 0), 0)
	mustSyncRouter(t, sp)
	for _, dir := range []string{hub, node} {
		if got := interruptedRouterFiles(t, dir); !slices.Equal(got, []string{"just saved"}) {
			t.Fatalf("copies on %s: %q", dir, got)
		}
	}
}

// The notes folder may be a volume of its own, out of reach of a rename or a
// swap with .conflicts/. Both a file staged beside the target and one staged
// beside the folder still replace the version expected, and nothing else.
func TestRouterReplaceAcrossVolumes(t *testing.T) {
	volume, err := os.MkdirTemp("/dev/shm", "duomu-router-*")
	if err != nil {
		t.Skipf("/dev/shm unavailable: %v", err)
	}
	t.Cleanup(func() { must(t, os.RemoveAll(volume)) })
	home := t.TempDir()
	probe := filepath.Join(home, "probe")
	must(t, os.WriteFile(probe, nil, 0o600))
	if err := os.Rename(probe, filepath.Join(volume, "probe")); !errors.Is(err, syscall.EXDEV) {
		t.Skip("temp dir and /dev/shm share a filesystem")
	}
	dir, full := filepath.Join(home, "router"), filepath.Join(volume, "peer.md")
	for _, staged := range []bool{false, true} {
		for _, saved := range []string{"", "just saved"} {
			t.Run(fmt.Sprintf("staged=%t/saved=%t", staged, saved != ""), func(t *testing.T) {
				must(t, os.WriteFile(full, []byte("base"), 0o600))
				f := routerFile{Data: []byte("new")}
				if staged {
					writeTestFile(t, home, ".xfer/router/new.part", f.Data)
					f = routerFile{SHA: uploadDigest([]byte("new")), Size: 3, staged: filepath.Join(home, ".xfer/router/new.part")}
				}
				atRouterReplace(t, func(full string) {
					if saved != "" {
						must(t, os.WriteFile(full, []byte(saved), 0o600))
					}
				})
				err := placeRouterFile(full, f, func(tmp, dest string) error {
					return replaceRouterFile(dir, peerNote, uploadDigest([]byte("base")), tmp, dest)
				})
				want := cmp.Or(saved, "new")
				if got, readErr := os.ReadFile(full); readErr != nil || string(got) != want || (err == nil) != (saved == "") {
					t.Fatalf("%q, want %q: %v", got, want, errors.Join(err, readErr))
				}
				if saved != "" && staged {
					readTestFile(t, home, ".xfer/router/new.part") // for the next try
				}
				if left := interruptedRouterFiles(t, dir); len(left) != 0 {
					t.Fatalf("left over: %q", left)
				}
			})
		}
	}
}

// Without a conflict copy the displaced save stays where it is.
func TestRouterReplaceKeepsWhatItCannotArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "router")
	writeTestFile(t, dir, peerNote, []byte("base"))
	if !canSwapFiles(t, dir) {
		t.Skip("this filesystem cannot swap files")
	}
	writeTestFile(t, dir, ".conflicts/"+uploadDigest([]byte("just saved")), []byte("in the way"))
	first := true
	atRouterReplace(t, func(full string) {
		if first {
			first = false
			must(t, os.WriteFile(full, []byte("just saved"), 0o600))
		}
	})
	if err := publishRouterFile(dir, peerNote, routerFile{Data: []byte("new")}, map[string]string{peerNote: uploadDigest([]byte("base"))}); err == nil {
		t.Error("no error")
	}
	if got := interruptedRouterFiles(t, dir); !slices.Equal(got, []string{"just saved"}) {
		t.Fatalf("kept: %q", got)
	}
}

func canSwapFiles(t *testing.T, dir string) bool {
	t.Helper()
	a, b := filepath.Join(filepath.Dir(dir), "swap-a"), filepath.Join(filepath.Dir(dir), "swap-b")
	must(t, os.WriteFile(a, nil, 0o600))
	must(t, os.WriteFile(b, nil, 0o600))
	err := exchangeFiles(a, b)
	must(t, errors.Join(os.Remove(a), os.Remove(b)))
	return err == nil
}

func atRouterReplace(t *testing.T, fn func(full string)) {
	original := routerReplaceStep
	t.Cleanup(func() { routerReplaceStep = original })
	routerReplaceStep = fn
}

func interruptedRouterFiles(t *testing.T, dir string) (contents []string) {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, ".conflicts", "interrupted", "*", peerNote))
	must(t, err)
	for _, name := range found {
		b, err := os.ReadFile(name)
		must(t, err)
		contents = append(contents, string(b))
	}
	return contents
}
