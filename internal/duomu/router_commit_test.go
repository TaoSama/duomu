package duomu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func routerCommitOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func routerCommitFile(t *testing.T, path, body string) routerFile {
	t.Helper()
	routerCommitOK(t, os.MkdirAll(filepath.Dir(path), 0700))
	routerCommitOK(t, os.WriteFile(path, []byte(body), 0600))
	fi, err := os.Stat(path)
	routerCommitOK(t, err)
	sha, err := xferDigest(t.Context(), strings.NewReader(body))
	routerCommitOK(t, err)
	return routerFile{SHA: sha, Size: fi.Size(), Mod: fi.ModTime()}
}

func routerCommitWant(t *testing.T, path, want string) {
	t.Helper()
	if want == "" {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should not exist, got %v", path, err)
		}
		return
	}
	b, err := os.ReadFile(path)
	routerCommitOK(t, err)
	if string(b) != want {
		t.Fatalf("%s = %q, want %q", path, b, want)
	}
}

func TestRouterCommitBatch(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "router")
	before := map[string]routerFile{"a": routerCommitFile(t, dir+"/a", "old"), "b": routerCommitFile(t, dir+"/b", "drop")}
	staged := map[string]string{"a": root + "/stage1", "sub/c": root + "/stage2"}
	var changes routerChanges
	changes.replaceIfHash("a", routerCommitFile(t, staged["a"], "new"), before["a"].SHA)
	changes.delIfHash("b", before["b"].SHA)
	changes.Put = map[string]routerFile{"sub/c": routerCommitFile(t, staged["sub/c"], "created")}
	orig, err := os.Stat(dir)
	routerCommitOK(t, err)
	routerCommitOK(t, commitRouterBatch(t.Context(), dir, changes, before, staged))
	after, err := os.Stat(dir)
	routerCommitOK(t, err)
	if !os.SameFile(orig, after) {
		t.Fatal("router working directory replaced")
	}
	routerCommitWant(t, dir+"/a", "new")
	routerCommitWant(t, dir+"/b", "")
	routerCommitWant(t, dir+"/sub/c", "created")
}

func TestRouterCommitPreflight(t *testing.T) {
	for _, tc := range []string{"traversal", "symlink", "leaf", "duplicate", "prefix", "snapshot", "condition", "missing stage", "swapped stage", "cancel", "gemini", "index"} {
		t.Run(tc, func(t *testing.T) {
			root := t.TempDir()
			dir := root + "/router"
			before := map[string]routerFile{"a": routerCommitFile(t, dir+"/a", "old")}
			staged := map[string]string{"a": root + "/stage"}
			changes := routerChanges{Put: map[string]routerFile{"a": routerCommitFile(t, staged["a"], "new")}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			routerCommitFile(t, root+"/outside", "safe")
			switch tc {
			case "traversal":
				changes.Del = []string{"../outside"}
			case "symlink":
				routerCommitOK(t, os.Symlink(root, dir+"/sub"))
				changes.Del = []string{"sub/outside"}
			case "leaf":
				routerCommitOK(t, os.Symlink(root+"/outside", dir+"/b"))
				changes.Del = []string{"b"}
			case "duplicate":
				changes.Del = []string{"a"}
			case "prefix":
				staged["b"], staged["b/z"] = root+"/stage-b", root+"/stage-z"
				for _, p := range []string{"b", "b/z"} {
					changes.Put[p] = routerCommitFile(t, staged[p], p)
				}
			case "snapshot":
				before["b"] = routerCommitFile(t, dir+"/b", "then")
				routerCommitFile(t, dir+"/b", "edit")
				routerCommitOK(t, os.Chtimes(dir+"/b", before["b"].Mod, before["b"].Mod))
				changes.Del = []string{"b"}
			case "condition":
				before["b"] = routerCommitFile(t, dir+"/b", "user")
				changes.delIfHash("b", before["a"].SHA)
			case "missing stage":
				changes.Put["b"] = before["a"]
			case "swapped stage":
				routerCommitFile(t, staged["a"], "bad")
			case "cancel":
				cancel()
			case "gemini":
				p := ".agents/rules/router-part2.md"
				before[p] = routerCommitFile(t, dir+"/"+p, "user")
				changes.Del = []string{p}
			case "index":
				before[routerTaskIndexPath] = routerCommitFile(t, dir+"/"+routerTaskIndexPath, "user")
				staged[routerTaskIndexPath] = root + "/index"
				changes.Put[routerTaskIndexPath] = routerCommitFile(t, root+"/index", taskIndexHeader)
			}
			if err := commitRouterBatch(ctx, dir, changes, before, staged); err == nil {
				t.Fatal("unsafe commit succeeded")
			}
			routerCommitWant(t, dir+"/a", "old")
			routerCommitWant(t, root+"/outside", "safe")
			if tc != "swapped stage" {
				routerCommitWant(t, staged["a"], "new")
			}
		})
	}
}

func TestRouterCommitConcurrent(t *testing.T) {
	dir := t.TempDir() + "/router"
	ctx := t.Context()
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, body := range []string{"first", "second"} {
		file := dir + "." + body
		meta := routerCommitFile(t, file, body)
		wg.Go(func() {
			<-start
			errs <- commitRouterBatch(ctx, dir, routerChanges{Put: map[string]routerFile{"a": meta}}, nil, map[string]string{"a": file})
		})
	}
	close(start)
	wg.Wait()
	if (<-errs == nil) == (<-errs == nil) {
		t.Fatal("expected exactly one commit to succeed")
	}
	got, err := os.ReadFile(dir + "/a")
	routerCommitOK(t, err)
	if string(got) != "first" && string(got) != "second" {
		t.Fatalf("unexpected result: %q", got)
	}
}

// Stop at the per-file checkpoint. A later scan must preserve both a published
// deletion whose parent is gone and a subsequent edit by an older peer.
func TestRouterCommitInterruptedAfterDelete(t *testing.T) {
	dir := t.TempDir() + "/router"
	const deleted = "a/old"
	before := map[string]routerFile{deleted: routerCommitFile(t, dir+"/"+deleted, "old")}
	stage := dir + ".part"
	c := routerChanges{Del: []string{deleted}, Put: map[string]routerFile{"b": routerCommitFile(t, stage, "next")}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b, err := prepareRouterBatch(ctx, dir, c, before, map[string]string{"b": stage})
	routerCommitOK(t, err)
	locked := false
	count := 0
	err = b.publish(ctx, func() { locked = true }, func() { locked = false }, func(p string) error {
		if locked || p != deleted {
			t.Fatalf("checkpoint %s, locked %v", p, locked)
		}
		count++
		routerCommitOK(t, os.Remove(dir+"/a"))
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || count != 1 {
		t.Fatalf("cancel after %d publications: %v", count, err)
	}
	routerCommitWant(t, stage, "next")
	routerCommitWant(t, dir+"/b", "")
	routerCommitFile(t, dir+"/b", "later")
	var cache routerManifestCache
	_, err = cache.scan(t.Context(), dir)
	routerCommitOK(t, err)
	routerCommitWant(t, dir+"/a", "")
	routerCommitWant(t, dir+"/b", "later")
}

func TestRouterCommitRecheckAtPublish(t *testing.T) {
	for _, scenario := range []string{"target", "stage", "directory", "delete-directory", "missing-parent", "replaced-parent", "parent-file", "in-place"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir() + "/router"
			p := "sub/a"
			leaf := dir + "/" + p
			staged := dir + ".part"
			before := map[string]routerFile{p: routerCommitFile(t, leaf, "old")}
			c := routerChanges{Put: map[string]routerFile{p: routerCommitFile(t, staged, "new")}}
			if scenario == "delete-directory" {
				c = routerChanges{Del: []string{p}}
			}
			b, err := prepareRouterBatch(t.Context(), dir, c, before, map[string]string{p: staged})
			routerCommitOK(t, err)
			locked := false
			err = b.publish(t.Context(), func() {
				locked = true
				switch scenario {
				case "target", "stage":
					target := leaf
					if scenario == "stage" {
						target = staged
					}
					routerCommitFile(t, dir+".replacement", "alt")
					routerCommitOK(t, os.Rename(dir+".replacement", target))
				case "in-place":
					routerCommitFile(t, leaf, "edited")
				case "directory", "delete-directory":
					routerCommitOK(t, os.Remove(leaf))
					routerCommitFile(t, leaf+"/child", "safe")
				case "missing-parent", "replaced-parent", "parent-file":
					routerCommitOK(t, os.Rename(dir+"/sub", dir+"/moved"))
					if scenario == "replaced-parent" {
						routerCommitFile(t, leaf, "other")
					}
					if scenario == "parent-file" {
						routerCommitFile(t, dir+"/sub", "other")
					}
				}
			}, func() { locked = false }, func(string) error { t.Fatal("recorded a failed publication"); return nil })
			if err == nil || locked {
				t.Fatalf("err=%v, locked=%v", err, locked)
			}
			if scenario != "stage" {
				routerCommitWant(t, staged, "new")
			}
			switch scenario {
			case "target":
				routerCommitWant(t, leaf, "alt")
			case "stage":
				routerCommitWant(t, leaf, "old")
			case "in-place":
				routerCommitWant(t, leaf, "edited")
			case "directory", "delete-directory":
				routerCommitWant(t, leaf+"/child", "safe")
			default:
				routerCommitWant(t, dir+"/moved/a", "old")
				if scenario == "replaced-parent" {
					routerCommitWant(t, leaf, "other")
				}
				if scenario == "parent-file" {
					routerCommitWant(t, dir+"/sub", "other")
				}
			}
			var cache routerManifestCache
			_, err = cache.scan(t.Context(), dir)
			routerCommitOK(t, err)
		})
	}
}

func TestRouterCommitEmptyAndCheckpointFailure(t *testing.T) {
	dir := t.TempDir() + "/router"
	staged := map[string]string{"a": dir + ".zero", "b": dir + ".next"}
	sum, err := xferDigest(t.Context(), strings.NewReader(""))
	routerCommitOK(t, err)
	c := routerChanges{Put: map[string]routerFile{"a": {SHA: sum}, "b": routerCommitFile(t, staged["b"], "next")}}
	b, err := prepareRouterBatch(t.Context(), dir, c, nil, staged)
	routerCommitOK(t, err)
	routerCommitWant(t, dir, "")
	fail := errors.New("checkpoint unavailable")
	locked := false
	locks := 0
	err = b.publish(t.Context(), func() { locks++; locked = true }, func() { locked = false }, func(p string) error {
		if p != "a" || locked {
			t.Fatalf("checkpoint %s, locked %v", p, locked)
		}
		return fail
	})
	if !errors.Is(err, fail) || locks != 1 || locked {
		t.Fatalf("checkpoint failure %v, locks=%d, locked=%v", err, locks, locked)
	}
	fi, err := os.Stat(dir + "/a")
	routerCommitOK(t, err)
	if fi.Size() != 0 {
		t.Fatal("nonempty file")
	}
	routerCommitWant(t, staged["b"], "next")
	routerCommitWant(t, dir+"/b", "")
}
