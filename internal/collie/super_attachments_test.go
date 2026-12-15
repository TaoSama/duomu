package collie

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalizeUploadsCopiesBetweenRouterAndWorkerComputers(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node := httptest.NewServer(sp.s.NodeRoutes())
	t.Cleanup(node.Close)
	sp.s.herdr.attach(&Machine{ID: "node-1", Name: "node-1", Online: true, client: rewriteHTTPClient(node.URL, nil)})

	f, err := newUpload("shot.png")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("image bytes")
	f.Close()
	orig := f.Name()
	text := "看这张图 " + orig + "。\n附件：\n" + orig
	missing := filepath.Join(filepath.Dir(orig), "abcdef-gone.png")
	ctx := context.Background()

	check := func(name, routerOn, worker string) {
		t.Helper()
		sp.mu.Lock()
		sp.setRouterOn(routerOn, "")
		sp.mu.Unlock()
		got := sp.s.localizeUploads(ctx, worker, text)
		paths := uploadPathRe.FindAllString(got, -1)
		if len(paths) != 2 || paths[0] != paths[1] || paths[0] == orig || !strings.HasSuffix(paths[0], "-"+filepath.Base(orig)) {
			t.Fatalf("%s: %q", name, got)
		}
		if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "image bytes" {
			t.Fatalf("%s: copy %q: %v", name, b, err)
		}
		if !strings.HasPrefix(got, "看这张图 "+paths[0]+"。\n") {
			t.Fatalf("%s: surrounding text changed: %q", name, got)
		}
	}
	check("router on hub, worker on node", "", "node-1")
	check("router on node, worker on hub", "node-1", "")

	sp.mu.Lock()
	sp.setRouterOn("node-1", "")
	sp.mu.Unlock()
	if got := sp.s.localizeUploads(ctx, "node-1", text); got != text {
		t.Fatalf("same computer rewrote: %q", got)
	}
	if got := sp.s.localizeUploads(ctx, "", "see "+missing); got != "see "+missing {
		t.Fatalf("missing upload rewrote: %q", got)
	}
}
