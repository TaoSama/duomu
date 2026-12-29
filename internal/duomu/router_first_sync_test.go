package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Interrupt both sides of each file transfer and the batch acknowledgement.
// Drop volatile sync state before recovering from the SQLite checkpoint.
func TestRouterV2FirstContact(t *testing.T) {
	for _, index := range []string{routerTaskIndexPath, "memory/tasks/INDEX.md"} {
		for _, target := range []string{"GET " + index, "GET removed", "GET edit", "PUT edit", "PUT added", "POST commit", "publish added", "publish edit", "publish removed"} {
			for _, after := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/after=%t", filepath.Base(index), target, after), func(t *testing.T) {
					testFirstContact(t, index, target, after)
				})
			}
		}
	}
}

func testFirstContact(t *testing.T, index, target string, after bool) {
	sp, h, n := remoteRig(t)
	t.Setenv("DUOMU_HOME", filepath.Dir(n))
	machine := sp.s.herdr.remote["mac"]
	machine.routerV2 = true
	node := &Server{node: true}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		w := httptest.NewRecorder()
		node.routerTransferRequest(w, r)
		return w.Result(), nil
	})
	client := machine.client
	client.Transport = transport
	if after {
		// Simulate losing the previous checkpoint, including its in-memory copy.
		routerCommitOK(t, sp.syncRouter(t.Context()))
		_, err := sp.db.Exec("DELETE FROM kv WHERE k=?", "router_sync:mac")
		routerCommitOK(t, err)
		sp.rsync = routerSync{}
	}
	routerCommitFile(t, h+"/"+routerTaskIndexPath, taskIndexHeader)
	routerCommitFile(t, n+"/"+index, "legacy tasks")
	routerCommitFile(t, h+"/added", "new")
	routerCommitFile(t, h+"/edit", "hub")
	removed := routerCommitFile(t, n+"/removed", "unique node file")
	edit := routerCommitFile(t, n+"/edit", "node edit")

	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		action := strings.TrimPrefix(r.URL.Path, routerV2Path)
		if action == "chunk" {
			action = r.URL.Query().Get("path")
		}
		if action == "commit" && strings.HasPrefix(target, "publish ") {
			return interruptFirstPublish(t, n, &node.routerTransfer, strings.TrimPrefix(target, "publish "), after)
		}
		if r.Method+" "+action != target {
			return transport.RoundTrip(r)
		}
		if after {
			resp, err := transport.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			if resp.StatusCode != http.StatusOK {
				return resp, nil
			}
			if err = resp.Body.Close(); err != nil {
				return nil, err
			}
		} else if r.Body != nil {
			if err := r.Body.Close(); err != nil {
				return nil, err
			}
		}
		w := httptest.NewRecorder()
		http.Error(w, "interrupted", http.StatusConflict)
		return w.Result(), nil
	})
	if err := sp.syncRouter(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("expected interruption, got %v", err)
	}
	base, err := sp.loadSyncBase("mac")
	routerCommitOK(t, err)
	if _, ok := base[index]; ok {
		t.Fatalf("unpublished index acknowledged: %v", base)
	}
	client.Transport = transport
	node = &Server{node: true}
	for range 2 {
		sp.rsync = routerSync{}
		routerCommitOK(t, sp.syncRouter(t.Context()))
		for _, dir := range []string{h, n} {
			routerCommitWant(t, dir+"/"+index, "legacy tasks")
			routerCommitWant(t, dir+"/removed", "")
			routerCommitWant(t, dir+"/added", "new")
			routerCommitWant(t, dir+"/edit", "hub")
		}
		for sha, body := range map[string]string{removed.SHA: "unique node file", edit.SHA: "node edit"} {
			routerCommitWant(t, filepath.Join(filepath.Dir(h), "router-conflicts", sha+".conflict"), body)
		}
	}
}

// Use the actual prepared node batch and its receipt writer. Cancellation
// at the lock boundaries cuts just before install or just after rename/unlink.
func interruptFirstPublish(t *testing.T, dir string, state *routerTransfer, target string, after bool) (*http.Response, error) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	batch, err := prepareRouterBatch(ctx, dir, state.changes, state.snapshot.Files, state.parts.paths())
	routerCommitOK(t, err)
	i := 0
	lock := func() {
		if !after && batch.ops[i].path == target {
			cancel()
		}
	}
	unlock := func() {
		if after && batch.ops[i].path == target {
			cancel()
		}
		i++
	}
	err = batch.publishWithProgress(ctx, lock, unlock, state.stage, state.snapshot.ID)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("publish %s: %v", target, err)
	}
	w := httptest.NewRecorder()
	http.Error(w, "interrupted", http.StatusConflict)
	return w.Result(), nil
}

func TestRouterV2CorruptBaseStopsSync(t *testing.T) {
	sp, h, n := routerRestartRig(t)
	routerCommitFile(t, h+"/"+routerTaskIndexPath, taskIndexHeader)
	routerCommitFile(t, n+"/"+routerTaskIndexPath, "handwritten")
	for _, raw := range []string{"null", "{", `{"memory/tasks/index.md":"invalid"}`} {
		_, err := sp.db.Exec("INSERT OR REPLACE INTO kv(k,v) VALUES(?,?)", "router_sync:mac", raw)
		routerCommitOK(t, err)
		sp.rsync = routerSync{}
		if err := sp.syncRouter(t.Context()); err == nil || !strings.Contains(err.Error(), "sync base") {
			t.Fatalf("corrupt base %q: %v", raw, err)
		}
		routerCommitWant(t, n+"/"+routerTaskIndexPath, "handwritten")
		routerCommitWant(t, h+"/"+routerTaskIndexPath, taskIndexHeader)
	}
}

// Simulate two spellings resolving to the same inode even on Linux.
func TestRouterV2FirstContactAlias(t *testing.T) {
	sp, h, n := routerRestartRig(t)
	const alias = "/memory/tasks/INDEX.md"
	canonical := h + "/" + routerTaskIndexPath
	routerCommitFile(t, canonical, taskIndexHeader)
	routerCommitFile(t, n+alias, "legacy")
	routerCommitFile(t, h+"/added", "trigger commit")
	afterRouterCommit(t, sp, func() error {
		if _, err := os.Lstat(h + alias); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return os.Link(canonical, h+alias)
	})
	routerCommitOK(t, sp.syncRouter(t.Context()))
	routerCommitWant(t, h+alias, "legacy")
	routerCommitWant(t, n+alias, "legacy")
}
