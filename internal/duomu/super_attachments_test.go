package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// attachTestNode gives sp a remote computer "node-1" served by a separate
// node Server (hub and node share COLLIE_HOME in tests).
func attachTestNode(t *testing.T, sp *Super) {
	t.Helper()
	node := httptest.NewServer((&Server{home: t.TempDir(), node: true}).NodeRoutes())
	t.Cleanup(node.Close)
	sp.s.herdr.attach(&Machine{ID: "node-1", Name: "node-1", Online: true, client: rewriteHTTPClient(node.URL, nil)})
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
	attachTestNode(t, sp)
	orig := writeTestUpload(t, "shot.png", "image bytes")
	text := "看这张图 " + orig + "。\n附件：\n" + orig
	ctx := context.Background()

	check := func(name, routerOn, worker string) {
		t.Helper()
		setTestRouterOn(sp, routerOn)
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

	setTestRouterOn(sp, "node-1")
	if got := sp.s.localizeUploads(ctx, "node-1", text); got != text {
		t.Fatalf("same computer rewrote: %q", got)
	}
}

func TestLocalizeUploadsKeepsPathsItCannotCopyWhole(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	attachTestNode(t, sp)
	day := filepath.Dir(writeTestUpload(t, "a.png", "x"))
	big := writeTestUpload(t, "big.bin", strings.Repeat("x", maxUpload+1))
	outside := filepath.Join(t.TempDir(), "uploads", "20261215", "abcdef-secret.txt")
	os.MkdirAll(filepath.Dir(outside), 0o700)
	os.WriteFile(outside, []byte("secret"), 0o600)
	dotted := filepath.Join(filepath.Dir(filepath.Dir(day)), "x", "..", "uploads", filepath.Base(day), filepath.Base(big))
	for _, routerOn := range []string{"", "node-1"} {
		setTestRouterOn(sp, routerOn)
		worker := map[string]string{"": "node-1", "node-1": ""}[routerOn]
		for name, p := range map[string]string{
			"missing": filepath.Join(day, "abcdef-gone.png"),
			"too big": big,
			"outside": outside,
			"dot-dot": dotted,
		} {
			if got := sp.s.localizeUploads(context.Background(), worker, "see "+p); got != "see "+p {
				t.Fatalf("router on %q, %s: rewrote to %q", routerOn, name, got)
			}
		}
	}
	entries, _ := os.ReadDir(day)
	for _, e := range entries {
		if strings.Contains(e.Name(), "big.bin") && filepath.Join(day, e.Name()) != big {
			t.Fatalf("a cut copy was left behind: %s", e.Name())
		}
	}
}

func TestSuperSendGivesWorkerItsOwnCopyOfAnUpload(t *testing.T) {
	t.Setenv("COLLIE_HOME", t.TempDir())
	_, sp, _ := simAgent(t)
	attachTestNode(t, sp)
	setTestRouterOn(sp, "node-1")
	orig := writeTestUpload(t, "shot.png", "image bytes")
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
	attachTestNode(t, sp)
	setTestRouterOn(sp, "node-1")
	orig := writeTestUpload(t, "shot.png", "image bytes")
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
