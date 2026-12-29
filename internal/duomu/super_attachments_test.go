package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type testRemoteNode struct {
	dir    string
	gets   atomic.Int32
	posts  atomic.Int32
	server *httptest.Server
}

func (n *testRemoteNode) writeUpload(t *testing.T, name, body string) string {
	t.Helper()
	dir := filepath.Join(n.dir, "uploads", time.Now().Format("20060102"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, randomToken()[:6]+"-"+uploadName(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

// attachRemoteNode gives sp a remote computer with its own uploads directory
// isolated from the hub's DUOMU_HOME / COLLIE_HOME.
func attachRemoteNode(t *testing.T, sp *Super, id string, fh *fakeHerdr) *testRemoteNode {
	t.Helper()
	n := &testRemoteNode{dir: t.TempDir()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/file", func(w http.ResponseWriter, r *http.Request) {
		n.gets.Add(1)
		p := filepath.Clean(r.URL.Query().Get("path"))
		uploadsBase, err := filepath.EvalSymlinks(filepath.Join(n.dir, "uploads"))
		if err != nil {
			uploadsBase = filepath.Clean(filepath.Join(n.dir, "uploads"))
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "找不到这个文件"})
			return
		}
		rel, err := filepath.Rel(uploadsBase, resolved)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			writeJSON(w, 404, map[string]any{"error": "找不到这个文件"})
			return
		}
		f, err := os.Open(resolved)
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "找不到这个文件"})
			return
		}
		defer f.Close()
		_, _ = io.Copy(w, f)
	})
	mux.HandleFunc("POST /api/uploads", func(w http.ResponseWriter, r *http.Request) {
		n.posts.Add(1)
		name := uploadName(r.URL.Query().Get("name"))
		dir := filepath.Join(n.dir, "uploads", time.Now().Format("20060102"))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			fail(w, err)
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, randomToken()[:6]+"-"+name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			fail(w, err)
			return
		}
		path := f.Name()
		sz, err := io.Copy(f, http.MaxBytesReader(w, r.Body, maxUpload))
		f.Close()
		if err != nil {
			os.Remove(path)
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeJSON(w, 413, map[string]any{"error": "文件太大了"})
				return
			}
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"path": path, "name": name, "size": sz})
	})
	n.server = httptest.NewServer(mux)
	t.Cleanup(n.server.Close)
	m := &Machine{ID: id, Name: id, Online: true, client: rewriteHTTPClient(n.server.URL, nil)}
	if fh != nil {
		m.conn = &herdrConn{dial: fh.dial}
	}
	sp.s.herdr.attach(m)
	return n
}

func attachTestNode(t *testing.T, sp *Super) *testRemoteNode {
	t.Helper()
	return attachRemoteNode(t, sp, "node-1", nil)
}

func writeTestUpload(t *testing.T, name, body string) string {
	t.Helper()
	f, err := newUpload(name)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(body)
	f.Close()
	return f.Name()
}

func setTestRouterOn(sp *Super, machine string) {
	sp.mu.Lock()
	sp.setRouterOn(machine, "")
	sp.mu.Unlock()
}

func TestLocalizeUploadsCopiesBetweenRouterAndWorkerComputers(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node1 := attachTestNode(t, sp)
	hubOrig := writeTestUpload(t, "shot.png", "hub image bytes")
	nodeOrig := node1.writeUpload(t, "shot.png", "node image bytes")
	ctx := context.Background()

	check := func(name, routerOn, worker, orig, wantBody string) {
		t.Helper()
		text := "看这张图 " + orig + "。\n附件：\n" + orig
		setTestRouterOn(sp, routerOn)
		got := sp.s.localizeUploads(ctx, worker, text)
		paths := uploadPathRe.FindAllString(got, -1)
		if len(paths) != 2 || paths[0] != paths[1] || paths[0] == orig || !strings.HasSuffix(paths[0], "-"+filepath.Base(orig)) {
			t.Fatalf("%s: %q", name, got)
		}
		if b, err := os.ReadFile(paths[0]); err != nil || string(b) != wantBody {
			t.Fatalf("%s: copy %q: %v", name, b, err)
		}
		if !strings.HasPrefix(got, "看这张图 "+paths[0]+"。\n") {
			t.Fatalf("%s: surrounding text changed: %q", name, got)
		}
	}
	check("router on hub, worker on node", "", "node-1", hubOrig, "hub image bytes")
	check("router on node, worker on hub", "node-1", "", nodeOrig, "node image bytes")

	// Router-local upload staying on the same computer must not be rewritten.
	setTestRouterOn(sp, "node-1")
	sameText := "看这张图 " + nodeOrig + "。\n附件：\n" + nodeOrig
	if got := sp.s.localizeUploads(ctx, "node-1", sameText); got != sameText {
		t.Fatalf("same computer rewrote: %q", got)
	}
}

func TestLocalizeUploadsKeepsPathsItCannotCopyWhole(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	prevMax := xferUploadMax
	xferUploadMax = maxUpload
	t.Cleanup(func() { xferUploadMax = prevMax })
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node1 := attachTestNode(t, sp)
	hubDay := filepath.Dir(writeTestUpload(t, "a.png", "x"))
	hubBig := writeTestUpload(t, "big.bin", strings.Repeat("x", maxUpload+1))
	nodeDay := filepath.Dir(node1.writeUpload(t, "a.png", "x"))
	nodeBig := node1.writeUpload(t, "big.bin", strings.Repeat("x", maxUpload+1))
	outside := filepath.Join(t.TempDir(), "uploads", "20261215", "abcdef-secret.txt")
	os.MkdirAll(filepath.Dir(outside), 0o700)
	os.WriteFile(outside, []byte("secret"), 0o600)

	for _, tc := range []struct {
		routerOn string
		worker   string
		day      string
		big      string
	}{
		{"", "node-1", hubDay, hubBig},
		{"node-1", "", nodeDay, nodeBig},
	} {
		setTestRouterOn(sp, tc.routerOn)
		dotted := filepath.Join(filepath.Dir(filepath.Dir(tc.day)), "x", "..", "uploads", filepath.Base(tc.day), filepath.Base(tc.big))
		for name, p := range map[string]string{
			"missing": filepath.Join(tc.day, "abcdef-gone.png"),
			"too big": tc.big,
			"outside": outside,
			"dot-dot": dotted,
		} {
			if got := sp.s.localizeUploads(context.Background(), tc.worker, "see "+p); got != "see "+p {
				t.Fatalf("router on %q, %s: rewrote to %q", tc.routerOn, name, got)
			}
		}
	}
	entries, _ := os.ReadDir(hubDay)
	for _, e := range entries {
		if strings.Contains(e.Name(), "big.bin") && filepath.Join(hubDay, e.Name()) != hubBig {
			t.Fatalf("a cut copy was left behind: %s", e.Name())
		}
	}
}

func TestSuperSendGivesWorkerItsOwnCopyOfAnUpload(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	_, sp, _ := simAgent(t)
	node1 := attachTestNode(t, sp)
	setTestRouterOn(sp, "node-1")
	orig := node1.writeUpload(t, "shot.png", "image bytes")
	sp.st.Workers["worker-1"] = &Worker{Name: "worker-1", Thread: mainThread, PaneID: "wA:p1"}
	w := httptest.NewRecorder()
	sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"看图 `+orig+`"}`)))
	if w.Code != 202 || len(sp.st.Entries) != 1 {
		t.Fatalf("send: %d %s", w.Code, w.Body)
	}
	got := sp.st.trigger(sp.st.Entries[0].TriggerID).Text
	paths := uploadPathRe.FindAllString(got, -1)
	if len(paths) != 1 || paths[0] == orig || !strings.HasPrefix(got, "看图 ") {
		t.Fatalf("worker prompt: %q", got)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "image bytes" {
		t.Fatalf("copy %q: %v", b, err)
	}
}

func TestSuperSpawnGivesWorkerItsOwnCopyOfAnUpload(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	_, sp, _ := simAgent(t)
	node1 := attachTestNode(t, sp)
	setTestRouterOn(sp, "node-1")
	orig := node1.writeUpload(t, "shot.png", "image bytes")
	w := httptest.NewRecorder()
	sp.s.superSpawn(w, httptest.NewRequest("POST", "/api/super/spawn", strings.NewReader(`{"name":"look","kind":"claude","machine":"hub","task":"看图 `+orig+`"}`)))
	if w.Code != 202 {
		t.Fatalf("spawn: %d %s", w.Code, w.Body)
	}
	sp.mu.Lock()
	got := sp.st.Workers["look"].Task
	sp.mu.Unlock()
	paths := uploadPathRe.FindAllString(got, -1)
	if len(paths) != 1 || paths[0] == orig {
		t.Fatalf("worker task: %q", got)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "image bytes" {
		t.Fatalf("copy %q: %v", b, err)
	}
}

func TestSuperSendRejectsReplacedWorkerDuringUploadCopy(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	_, sp, _ := simAgent(t)
	orig := writeTestUpload(t, "shot.png", "image bytes")
	t0 := time.Now().Add(-time.Minute)

	replaced := make(chan struct{})
	node1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// While copying upload to node-1, replace worker-1 with a new generation on node-2.
		sp.mu.Lock()
		sp.st.Workers["worker-1"] = &Worker{
			Name:      "worker-1",
			Thread:    mainThread,
			PaneID:    "wB:p1@node-2",
			Machine:   "node-2",
			CreatedAt: t0.Add(30 * time.Second),
		}
		sp.mu.Unlock()
		close(replaced)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"path":"/tmp/node1/uploads/20261216/abcdef-shot.png"}`))
	}))
	t.Cleanup(node1.Close)
	sp.s.herdr.attach(&Machine{ID: "node-1", Name: "node-1", Online: true, client: rewriteHTTPClient(node1.URL, nil)})
	setTestRouterOn(sp, "")

	sp.mu.Lock()
	sp.st.Workers["worker-1"] = &Worker{
		Name:      "worker-1",
		Thread:    mainThread,
		PaneID:    "wA:p1@node-1",
		Machine:   "node-1",
		CreatedAt: t0,
	}
	sp.mu.Unlock()

	w := httptest.NewRecorder()
	sp.s.superSend(w, httptest.NewRequest("POST", "/api/super/send", strings.NewReader(`{"to":"worker-1","text":"看图 `+orig+`"}`)))
	<-replaced
	if w.Code != http.StatusConflict {
		t.Fatalf("send status = %d, want 409: %s", w.Code, w.Body.String())
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Entries) != 0 || len(sp.st.Triggers) != 0 {
		t.Fatalf("stale send enqueued task on replaced worker: entries=%d triggers=%d", len(sp.st.Entries), len(sp.st.Triggers))
	}
}

func TestLocalizeUploadsHubAttachmentToSameAndRemoteWorkersAndRouterUpload(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node1 := attachRemoteNode(t, sp, "node-1", nil)
	node2 := attachRemoteNode(t, sp, "node-2", nil)
	setTestRouterOn(sp, "node-1")

	hubImg := writeTestUpload(t, "wechat.jpg", "hub wechat bytes")
	routerImg := node1.writeUpload(t, "router.png", "router local bytes")
	ctx := context.Background()

	// 1. Hub attachment -> worker on the same computer as Router (node-1):
	//    must still copy from Hub ("") to node-1 even though defaultSrc == dst.
	gotSame := sp.s.localizeUploads(ctx, "node-1", "附件："+hubImg)
	samePaths := uploadPathRe.FindAllString(gotSame, -1)
	if len(samePaths) != 1 || samePaths[0] == hubImg || !strings.HasPrefix(samePaths[0], node1.dir) {
		t.Fatalf("hub -> same-machine worker: got %q", gotSame)
	}
	if b, err := os.ReadFile(samePaths[0]); err != nil || string(b) != "hub wechat bytes" {
		t.Fatalf("hub -> same-machine worker bytes = %q, err = %v", b, err)
	}
	if node1.gets.Load() != 0 {
		t.Fatalf("hub -> same-machine worker unexpectedly read from node-1 (%d gets)", node1.gets.Load())
	}

	// 2. Hub attachment -> worker on another computer (node-2):
	//    must read from Hub ("") and upload to node-2 without asking node-1.
	gotOther := sp.s.localizeUploads(ctx, "node-2", "附件："+hubImg)
	otherPaths := uploadPathRe.FindAllString(gotOther, -1)
	if len(otherPaths) != 1 || otherPaths[0] == hubImg || !strings.HasPrefix(otherPaths[0], node2.dir) {
		t.Fatalf("hub -> other-machine worker: got %q", gotOther)
	}
	if b, err := os.ReadFile(otherPaths[0]); err != nil || string(b) != "hub wechat bytes" {
		t.Fatalf("hub -> other-machine worker bytes = %q, err = %v", b, err)
	}
	if node1.gets.Load() != 0 {
		t.Fatalf("hub -> other-machine worker unexpectedly read from node-1 (%d gets)", node1.gets.Load())
	}

	// 3. Hub attachment -> worker on Hub (""): already local on Hub, no copy needed.
	if gotHub := sp.s.localizeUploads(ctx, "", "附件："+hubImg); gotHub != "附件："+hubImg {
		t.Fatalf("hub -> hub worker rewrote path: %q", gotHub)
	}

	// 4. Router-uploaded file on node-1 -> remote worker on node-2:
	//    not in Hub uploads, so copy from defaultSrc (node-1) to node-2.
	gotRouter := sp.s.localizeUploads(ctx, "node-2", "截图："+routerImg)
	routerPaths := uploadPathRe.FindAllString(gotRouter, -1)
	if len(routerPaths) != 1 || routerPaths[0] == routerImg || !strings.HasPrefix(routerPaths[0], node2.dir) {
		t.Fatalf("router upload -> remote worker: got %q", gotRouter)
	}
	if b, err := os.ReadFile(routerPaths[0]); err != nil || string(b) != "router local bytes" {
		t.Fatalf("router upload -> remote worker bytes = %q, err = %v", b, err)
	}
	if node1.gets.Load() != 1 {
		t.Fatalf("router upload -> remote worker node-1 gets = %d, want 1", node1.gets.Load())
	}
}

func TestLocalizeUploadsSymlinkedHubHome(t *testing.T) {
	realBase := t.TempDir()
	realHome := filepath.Join(realBase, "data-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	linkBase := t.TempDir()
	linkHome := filepath.Join(linkBase, "home-link")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLLIE_HOME", linkHome)

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	node1 := attachRemoteNode(t, sp, "node-1", nil)
	setTestRouterOn(sp, "node-1")

	origViaLink := writeTestUpload(t, "sym.png", "symlink bytes")
	origViaReal, err := filepath.EvalSymlinks(origViaLink)
	if err != nil {
		t.Fatal(err)
	}

	for name, p := range map[string]string{"symlink-path": origViaLink, "canonical-path": origViaReal} {
		got := sp.s.localizeUploads(context.Background(), "node-1", "图 "+p)
		paths := uploadPathRe.FindAllString(got, -1)
		if len(paths) != 1 || paths[0] == p || !strings.HasPrefix(paths[0], node1.dir) {
			t.Fatalf("%s: got %q", name, got)
		}
		if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "symlink bytes" {
			t.Fatalf("%s: bytes = %q, err = %v", name, b, err)
		}
	}
}

func TestLocalizeUploadsLogsFailureAndKeepsOriginalPath(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	hubImg := writeTestUpload(t, "fail.jpg", "bytes")

	failNode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "disk full", http.StatusInternalServerError)
	}))
	t.Cleanup(failNode.Close)
	sp.s.herdr.attach(&Machine{ID: "node-fail", Name: "node-fail", Online: true, client: rewriteHTTPClient(failNode.URL, nil)})

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	in := "附件：" + hubImg
	got := sp.s.localizeUploadsFrom(context.Background(), "", "node-fail", in)
	if got != in {
		t.Fatalf("failed copy rewrote text: got %q, want %q", got, in)
	}
	logged := buf.String()
	if !strings.Contains(logged, "copy upload "+hubImg) || !strings.Contains(logged, `"node-fail"`) || !strings.Contains(logged, "500") {
		t.Fatalf("expected failure log with path, dst, and status; got %q", logged)
	}
}

func TestDeliverNonLarkExtTriggerLocalizesHubAttachmentToRemoteRouter(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	localHerdr := newFakeHerdr(t)
	sp := newRouterTestSuper(t, localHerdr)
	remoteHerdr := newFakeHerdr(t)
	node1 := attachRemoteNode(t, sp, "node-1", remoteHerdr)

	const remoteRouterDir = "/remote/router"
	sp.rsync.mu.Lock()
	sp.rsync.machine = "node-1"
	sp.rsync.dir = remoteRouterDir
	sp.rsync.mu.Unlock()

	remotePaneLocal := remoteHerdr.add("wR", "router", routerName, "claude", remoteRouterDir)
	remoteHerdr.panes[remotePaneLocal].sim = true
	remoteHerdr.panes[remotePaneLocal].status = "idle"
	remotePaneID := remotePaneLocal + "@node-1"
	sp.mu.Lock()
	sp.setRouterOn("node-1", remotePaneID)
	sp.routerFresh = false
	sp.mu.Unlock()
	if _, err := sp.s.herdr.Agents(context.Background()); err != nil {
		t.Fatal(err)
	}

	hubImg := writeTestUpload(t, "wechat-shot.jpg", "wechat screenshot bytes")
	trig := sp.Ingest("ext:wechat", "ext:wechat:peer-1", "friend", "[微信 · friend · 12:24] 帮我看下这张图\n附件："+hubImg, "", routerName, "")

	sp.deliver(context.Background(), routerName, []*Trigger{trig})

	remoteHerdr.mu.Lock()
	said := append([]string(nil), remoteHerdr.panes[remotePaneLocal].said...)
	remoteHerdr.mu.Unlock()
	if len(said) != 1 {
		t.Fatalf("remote router received %d prompts, want 1", len(said))
	}
	if strings.Contains(said[0], hubImg) {
		t.Fatalf("remote router prompt still contains hub path %q: %q", hubImg, said[0])
	}
	paths := uploadPathRe.FindAllString(said[0], -1)
	if len(paths) != 1 || !strings.HasPrefix(paths[0], node1.dir) {
		t.Fatalf("remote router prompt missing localized node-1 path: %q", said[0])
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "wechat screenshot bytes" {
		t.Fatalf("localized attachment bytes = %q, err = %v", b, err)
	}
}
