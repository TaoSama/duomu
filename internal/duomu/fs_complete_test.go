package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fsCompleteTestTree struct {
	base   string // temp home holding router/
	anchor string // base/router
}

func newFsCompleteTree(t *testing.T) fsCompleteTestTree {
	t.Helper()
	base := t.TempDir()
	anchor := filepath.Join(base, "router")
	if err := os.MkdirAll(anchor, 0o755); err != nil {
		t.Fatal(err)
	}
	return fsCompleteTestTree{base: base, anchor: anchor}
}

func (tr fsCompleteTestTree) write(t *testing.T, rel, content string) {
	t.Helper()
	full := filepath.Join(tr.anchor, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (tr fsCompleteTestTree) mkdir(t *testing.T, rel string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(tr.anchor, filepath.FromSlash(rel)), 0o755); err != nil {
		t.Fatal(err)
	}
}

func fsTestServer(tr fsCompleteTestTree) *Server {
	return withTestSuper(&Server{home: tr.base}, &Super{dir: tr.base})
}

func fsGet(t *testing.T, s *Server, rawQuery string) (int, fsCompleteResponse, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.fsComplete(rec, httptest.NewRequest(http.MethodGet, fsCompletePath+"?"+rawQuery, nil))
	var out fsCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec.Code, out, rec.Header()
}

func fsPaths(items []fsCompleteItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Path)
	}
	return out
}

func TestFsCompleteBrowseOrderSizeAndHidden(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, "alpha.txt", "alpha-bytes")
	tr.write(t, "beta.md", "beta")
	tr.write(t, ".hidden", "secret")
	tr.mkdir(t, "docs")
	tr.write(t, "docs/readme.md", "readme")
	tr.mkdir(t, "zebra-dir")
	tr.write(t, "zebra-dir/note.txt", "note")
	tr.mkdir(t, ".secret-dir")
	tr.write(t, ".secret-dir/inside", "x")

	s := fsTestServer(tr)
	code, out, headers := fsGet(t, s, "")
	if code != http.StatusOK {
		t.Fatalf("status=%d body=%v", code, out)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	if out.Mode != fsModeBrowse {
		t.Fatalf("mode=%q want browse", out.Mode)
	}
	if out.Root != tr.anchor {
		t.Fatalf("root=%q want %q", out.Root, tr.anchor)
	}
	if out.Display != "~/router" {
		t.Fatalf("display=%q want ~/router", out.Display)
	}
	wantPaths := []string{"docs/", "zebra-dir/", "alpha.txt", "beta.md"}
	if got := fsPaths(out.Items); strings.Join(got, ",") != strings.Join(wantPaths, ",") {
		t.Fatalf("paths=%v want %v", got, wantPaths)
	}
	for _, it := range out.Items {
		switch it.Name {
		case "alpha.txt":
			if it.Kind != fsKindFile || it.Size != int64(len("alpha-bytes")) {
				t.Fatalf("alpha.txt item=%+v", it)
			}
		case "docs", "zebra-dir":
			if it.Kind != fsKindDir || it.Size != 0 || !strings.HasSuffix(it.Path, "/") {
				t.Fatalf("dir item=%+v", it)
			}
		}
	}

	// Browsing a subdirectory reports root-relative paths with the prefix.
	code, out, _ = fsGet(t, s, "path="+url.QueryEscape("docs"))
	if code != 200 || len(out.Items) != 1 || out.Items[0].Path != "docs/readme.md" {
		t.Fatalf("docs browse code=%d items=%+v", code, out.Items)
	}
}

func TestFsCompleteBrowseLimit(t *testing.T) {
	tr := newFsCompleteTree(t)
	for i := 0; i < 40; i++ {
		tr.write(t, "file-"+itoa(i)+".txt", "x")
	}
	s := fsTestServer(tr)
	if _, out, _ := fsGet(t, s, "limit=5"); len(out.Items) != 5 {
		t.Fatalf("limit=5 gave %d items", len(out.Items))
	}
	if _, out, _ := fsGet(t, s, "limit=9999"); len(out.Items) != 40 {
		t.Fatalf("limit over max gave %d items, want 40", len(out.Items))
	}
	if _, out, _ := fsGet(t, s, "limit=bad"); len(out.Items) != fsCompleteDefaultLimit {
		t.Fatalf("bad limit gave %d items, want default", len(out.Items))
	}
}

func TestFsCompleteFuzzySubstringBeforeSubsequenceAndLimit(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.mkdir(t, "src")
	tr.write(t, "src/main.go", "package main")
	tr.write(t, "src/main_test.go", "package main")
	tr.write(t, "src/helper.go", "package main")
	tr.write(t, "report.txt", "report")
	tr.write(t, "rxt.txt", "rxt")
	tr.write(t, "notes.txt", "notes")

	s := fsTestServer(tr)
	_, out, _ := fsGet(t, s, "q=main")
	paths := fsPaths(out.Items)
	if len(paths) != 2 || paths[0] != "src/main.go" || paths[1] != "src/main_test.go" {
		t.Fatalf("main matches=%v", paths)
	}

	_, out, _ = fsGet(t, s, "q=rt")
	if len(out.Items) == 0 || out.Items[0].Name != "report.txt" {
		t.Fatalf("substring should rank first: %+v", out.Items)
	}
	foundSubseq := false
	for _, it := range out.Items {
		if it.Name == "rxt.txt" {
			foundSubseq = true
		}
	}
	if !foundSubseq {
		t.Fatalf("subsequence match rxt.txt missing: %+v", out.Items)
	}

	// limit clamps to 100 and default is 30.
	for i := 0; i < 105; i++ {
		tr.write(t, "match-"+itoa(i)+".txt", "x")
	}
	if _, out, _ = fsGet(t, s, "q=match"); len(out.Items) != fsCompleteDefaultLimit {
		t.Fatalf("default limit gave %d", len(out.Items))
	}
	if _, out, _ = fsGet(t, s, "q=match&limit=5"); len(out.Items) != 5 {
		t.Fatalf("limit=5 gave %d", len(out.Items))
	}
	if _, out, _ = fsGet(t, s, "q=match&limit=999"); len(out.Items) != fsCompleteMaxLimit {
		t.Fatalf("limit clamp gave %d, want %d", len(out.Items), fsCompleteMaxLimit)
	}
}

func TestFsCompleteHiddenAndAlwaysSkipped(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, ".env", "SECRET=1")
	tr.mkdir(t, ".git")
	tr.write(t, ".git/config", "git")
	tr.mkdir(t, "node_modules")
	tr.write(t, "node_modules/pkg.js", "module")
	tr.mkdir(t, "vendor")
	tr.write(t, "vendor/lib.go", "lib")
	tr.write(t, "visible.txt", "v")

	s := fsTestServer(tr)
	_, out, _ := fsGet(t, s, "q=env")
	for _, it := range out.Items {
		if strings.HasPrefix(it.Name, ".") {
			t.Fatalf("hidden entry leaked without dot query: %+v", it)
		}
	}
	if len(out.Items) != 0 {
		t.Fatalf("q=env should only match hidden .env: %+v", out.Items)
	}

	_, out, _ = fsGet(t, s, "q=.e")
	if len(out.Items) != 1 || out.Items[0].Name != ".env" {
		t.Fatalf("dot query should include .env: %+v", out.Items)
	}

	for _, q := range []string{".git", "node", "ven"} {
		_, out, _ = fsGet(t, s, "q="+url.QueryEscape(q))
		for _, it := range out.Items {
			if strings.Contains(it.Path, ".git/") || strings.Contains(it.Path, "node_modules/") ||
				strings.Contains(it.Path, "vendor/") || it.Name == ".git" || it.Name == "node_modules" || it.Name == "vendor" {
				t.Fatalf("always-skipped tree leaked for q=%s: %+v", q, it)
			}
		}
	}
}

func TestFsCompleteRejectsTraversalAndAbsolute(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, "ok.txt", "ok")
	s := fsTestServer(tr)
	for _, p := range []string{"../etc", "/etc", "foo/../../bar", "/etc/passwd", "a/../../../b"} {
		code, _, _ := fsGet(t, s, "path="+url.QueryEscape(p))
		if code != http.StatusBadRequest {
			t.Errorf("path=%q status=%d want 400", p, code)
		}
	}
	// Encoded parent components are decoded by the query parser and rejected too.
	req := httptest.NewRequest(http.MethodGet, fsCompletePath+"?path=%2e%2e%2fetc", nil)
	rec := httptest.NewRecorder()
	s.fsComplete(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("encoded .. status=%d want 400", rec.Code)
	}
}

func TestFsCompleteIgnoresClientRoot(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, "mine.txt", "mine")
	s := fsTestServer(tr)
	code, out, _ := fsGet(t, s, "root="+url.QueryEscape("/etc")+"&path=/&q=")
	if code != 400 {
		// An absolute path is rejected independently; root itself must not anchor.
		t.Fatalf("absolute path status=%d", code)
	}
	code, out, _ = fsGet(t, s, "root="+url.QueryEscape("/etc")+"&q=mine")
	if code != 200 || out.Root != tr.anchor {
		t.Fatalf("client root influenced anchor: code=%d root=%q", code, out.Root)
	}
	if len(out.Items) != 1 || out.Items[0].Name != "mine.txt" {
		t.Fatalf("items=%+v", out.Items)
	}
}

func TestFsCompleteRootBehindSymlink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real-router")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "inside.txt"), []byte("inside"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(base, "link-home")
	if err := os.MkdirAll(linkHome, 0o755); err != nil {
		t.Fatal(err)
	}
	linkAnchor := filepath.Join(linkHome, "router")
	if err := os.Symlink(real, linkAnchor); err != nil {
		t.Fatal(err)
	}
	s := withTestSuper(&Server{home: linkHome}, &Super{dir: linkHome})

	code, out, _ := fsGet(t, s, "")
	if code != 200 {
		t.Fatalf("status=%d", code)
	}
	if out.Root != linkAnchor {
		t.Fatalf("root=%q want lexical %q", out.Root, linkAnchor)
	}
	if len(out.Items) != 1 || out.Items[0].Name != "inside.txt" {
		t.Fatalf("items=%+v", out.Items)
	}
}

func TestFsCompleteInternalAndExternalSymlinks(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.mkdir(t, "realdir")
	tr.write(t, "realdir/inside.txt", "inside")
	tr.write(t, "note.txt", "note-body")
	if err := os.Symlink("realdir", filepath.Join(tr.anchor, "linkdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("note.txt", filepath.Join(tr.anchor, "linknote.txt")); err != nil {
		t.Fatal(err)
	}

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tr.anchor, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(tr.anchor, "escape-file.txt")); err != nil {
		t.Fatal(err)
	}

	s := fsTestServer(tr)
	_, out, _ := fsGet(t, s, "")
	var names []string
	for _, it := range out.Items {
		names = append(names, it.Name)
	}
	if !slices.Contains(names, "linkdir") || !slices.Contains(names, "linknote.txt") {
		t.Fatalf("internal symlinks missing: %v", names)
	}
	if slices.Contains(names, "escape") || slices.Contains(names, "escape-file.txt") {
		t.Fatalf("external symlinks leaked into browse: %v", names)
	}
	for _, it := range out.Items {
		if it.Name == "linknote.txt" && it.Size != int64(len("note-body")) {
			t.Fatalf("symlink file size=%d", it.Size)
		}
	}

	// Browsing through an in-anchor directory link works and keeps the prefix.
	_, out, _ = fsGet(t, s, "path=linkdir")
	if len(out.Items) != 1 || out.Items[0].Path != "linkdir/inside.txt" {
		t.Fatalf("linkdir browse=%+v", out.Items)
	}

	// The external link itself cannot be used as a scope.
	code, _, _ := fsGet(t, s, "path=escape")
	if code != http.StatusBadRequest {
		t.Fatalf("escape scope status=%d want 400", code)
	}

	// Fuzzy never follows or emits symlinks.
	_, out, _ = fsGet(t, s, "q=secret")
	for _, it := range out.Items {
		if strings.Contains(it.Path, "escape") {
			t.Fatalf("external symlink reached via fuzzy: %+v", it)
		}
	}
	if len(out.Items) != 0 {
		t.Fatalf("secret fuzzy items=%+v", out.Items)
	}
}

func TestFsCompleteMissingScope(t *testing.T) {
	tr := newFsCompleteTree(t)
	s := fsTestServer(tr)
	code, _, _ := fsGet(t, s, "path=missing")
	if code != http.StatusBadRequest {
		t.Fatalf("missing scope status=%d want 400", code)
	}
}

func TestFsCompleteMissingAnchorIsEmpty(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	s := &Server{home: collieDir(), node: true}
	code, out, _ := fsGet(t, s, "")
	if code != 200 || len(out.Items) != 0 || out.Root != nodeRouterDir() {
		t.Fatalf("code=%d root=%q items=%+v", code, out.Root, out.Items)
	}
}

func TestFsCompleteNodeAnchorsAtRouterDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COLLIE_HOME", home)
	anchor := filepath.Join(home, "router")
	if err := os.MkdirAll(anchor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(anchor, "node-file.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{home: home, node: true}
	code, out, _ := fsGet(t, s, "")
	if code != 200 || out.Root != anchor || len(out.Items) != 1 || out.Items[0].Name != "node-file.txt" {
		t.Fatalf("node anchor code=%d root=%q items=%+v", code, out.Root, out.Items)
	}
}

func TestFsCompleteBoundsViaCore(t *testing.T) {
	tr := newFsCompleteTree(t)
	for i := 0; i < 6; i++ {
		tr.write(t, "dir"+itoa(i)+"/deep/file"+itoa(i)+".txt", "x")
	}
	sc, err := resolveFsScope(tr.anchor, "")
	if err != nil {
		t.Fatal(err)
	}

	// Depth bound (maxDepth 2), entry bound and cancellation all truncate.
	opts := fsDefaultCompleteOptions(50)
	opts.maxDepth = 2
	items, truncated, err := fsFuzzy(context.Background(), sc, "file", opts)
	if err != nil || !truncated {
		t.Fatalf("depth bound err=%v truncated=%v", err, truncated)
	}
	for _, it := range items {
		if strings.Count(it.Path, "/") > 2 {
			t.Fatalf("item deeper than bound: %s", it.Path)
		}
	}
	opts = fsDefaultCompleteOptions(50)
	opts.maxEntries = 3
	if _, truncated, err = fsFuzzy(context.Background(), sc, "file", opts); err != nil || !truncated {
		t.Fatalf("entry bound err=%v truncated=%v", err, truncated)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, truncated, err = fsFuzzy(ctx, sc, "file", fsDefaultCompleteOptions(50)); err != nil || !truncated {
		t.Fatalf("canceled scan err=%v truncated=%v", err, truncated)
	}
}

func TestFsCompleteRouteRegistrationAndAuth(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, "r.txt", "r")

	// Registration on the machine mux without auth (node tunnel style).
	s := fsTestServer(tr)
	mux := http.NewServeMux()
	s.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return h })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fsCompletePath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("machineRoutes status=%d body=%s", rec.Code, rec.Body.String())
	}

	// The production hub wrapper authenticates first.
	authMux := http.NewServeMux()
	s.token = "unit-token"
	s.machineRoutes(authMux, func(h http.HandlerFunc) http.Handler { return s.auth(h) })
	rec = httptest.NewRecorder()
	authMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fsCompletePath, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, fsCompletePath, nil)
	req.Header.Set("Authorization", "Bearer unit-token")
	rec = httptest.NewRecorder()
	authMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestFsCompleteRoutedToMachine(t *testing.T) {
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", nodeHome)
	nodeAnchor := filepath.Join(nodeHome, "router")
	if err := os.MkdirAll(nodeAnchor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeAnchor, "remote.txt"), []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}
	node := &Server{home: nodeHome, node: true}
	hubHerdr, _ := remoteNode(t, newFakeHerdr(t), node.NodeRoutes(), false)
	hub := &Server{herdr: hubHerdr}

	mux := http.NewServeMux()
	hub.machineRoutes(mux, func(h http.HandlerFunc) http.Handler { return hub.routed(h) })
	req := httptest.NewRequest(http.MethodGet, fsCompletePath+"?machine=mac", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("routed status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out fsCompleteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Root != nodeAnchor || len(out.Items) != 1 || out.Items[0].Name != "remote.txt" {
		t.Fatalf("routed root=%q items=%+v", out.Root, out.Items)
	}
}
