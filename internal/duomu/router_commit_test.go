package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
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
	routerCommitWant(t, routerTxnDir(dir), "")
}

func TestRouterCommitPreflight(t *testing.T) {
	for _, tc := range []string{"traversal", "symlink", "leaf", "duplicate", "snapshot", "condition", "missing stage", "swapped stage", "cancel", "gemini", "index"} {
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
			routerCommitWant(t, routerTxnDir(dir), "")
		})
	}
}

func TestRouterCommitRecovery(t *testing.T) {
	for _, scenario := range []string{"interrupted", "newer", "race", "tamper"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir() + "/router"
			txn := routerTxnDir(dir)
			routerCommitOK(t, os.Mkdir(txn, 0700))
			before := map[string]routerFile{"a": routerCommitFile(t, dir+"/a", "old"), "b": routerCommitFile(t, dir+"/b", "drop")}
			staged := map[string]string{"a": dir + ".stage", "c": dir + ".create", "d": dir + ".future"}
			changes := routerChanges{Del: []string{"b"}, Put: map[string]routerFile{}}
			for p, file := range staged {
				changes.Put[p] = routerCommitFile(t, file, "new")
			}
			ops, err := planRouterEdits(t.Context(), dir, txn, changes, before, staged)
			routerCommitOK(t, err)
			body, err := json.Marshal(ops)
			routerCommitOK(t, err)
			routerCommitOK(t, replaceArchiveFile(txn+"/"+routerUndo, body, 0600))
			work, err := os.Open(txn)
			routerCommitOK(t, err)
			if scenario == "tamper" {
				routerCommitFile(t, dir+".tampered", "bad")
				routerCommitOK(t, os.Rename(dir+".tampered", txn+"/0"))
				if err := ops[0].publish(dir, work, "0"); err == nil {
					t.Fatal("published a substituted file")
				}
			} else if scenario == "race" {
				routerCommitFile(t, dir+".edited", "edit")
				routerCommitOK(t, os.Rename(dir+".edited", dir+"/a"))
				if err := ops[0].publish(dir, work, "0"); err == nil {
					t.Fatal("lost concurrent edit")
				}
			} else {
				for i, op := range ops[:3] {
					routerCommitOK(t, op.publish(dir, work, strconv.Itoa(i)))
				}
			}
			routerCommitOK(t, work.Close())
			if scenario == "newer" {
				routerCommitFile(t, dir+"/a", "edit")
				routerCommitFile(t, dir+"/b", "edit")
				routerCommitFile(t, dir+"/c", "edit")
			}
			routerCommitOK(t, recoverRouterBatch(dir))
			routerCommitOK(t, recoverRouterBatch(dir))
			wants := map[string]string{"a": "old", "b": "drop", "c": "", "d": ""}
			if scenario == "newer" {
				wants["a"], wants["b"], wants["c"] = "edit", "edit", "edit"
			}
			if scenario == "race" {
				wants["a"] = "edit"
			}
			for p, want := range wants {
				routerCommitWant(t, dir+"/"+p, want)
			}
			routerCommitWant(t, txn, "")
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

// Cancel precisely after the first name becomes visible, independent of IO timing.
type routerCommitCancel struct {
	context.Context
	first  string
	cancel context.CancelFunc
}

func (c routerCommitCancel) Err() error {
	if _, err := os.Lstat(c.first); err == nil {
		c.cancel()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return c.Context.Err()
}

func TestRouterCommitCancelAfterPublish(t *testing.T) {
	dir := t.TempDir() + "/router"
	before := map[string]routerFile{"b": routerCommitFile(t, dir+"/b", "old")}
	stage := dir + ".part"
	c := routerChanges{Put: map[string]routerFile{"a": routerCommitFile(t, stage, "new")}, Del: []string{"b"}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := commitRouterBatch(routerCommitCancel{ctx, dir + "/a", cancel}, dir, c, before, map[string]string{"a": stage})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-commit cancellation: %v", err)
	}
	routerCommitWant(t, dir+"/a", "")
	routerCommitWant(t, dir+"/b", "old")
	routerCommitWant(t, routerTxnDir(dir), "")
}

func TestRouterCommitRecoveryExcludesActiveWriter(t *testing.T) {
	dir := t.TempDir() + "/router"
	lock, err := lockRouterBatch(dir)
	routerCommitOK(t, err)
	txn := routerTxnDir(dir)
	routerCommitFile(t, txn+"/0", "in flight")
	if err := recoverRouterBatch(dir); err == nil {
		t.Fatal("recovery did not respect live writer's lock")
	}
	routerCommitWant(t, txn+"/0", "in flight")
	routerCommitOK(t, lock.Close())
	routerCommitOK(t, recoverRouterBatch(dir))
	routerCommitWant(t, txn, "")
}
