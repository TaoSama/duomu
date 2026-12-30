package duomu

import (
	"bufio"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const (
	routerProcessRole = "ROUTER_PROCESS_ROLE" // hub | node
	routerProcessDir  = "ROUTER_PROCESS_DIR"
	routerProcessPeer = "ROUTER_PROCESS_PEER" // where the hub finds the node
	// Test binaries of another version, to mix hubs and nodes.
	routerProcessHubBin  = "ROUTER_PROCESS_HUB_BIN"
	routerProcessNodeBin = "ROUTER_PROCESS_NODE_BIN"
)

// TestRouterProcess is one side of the tests below, in a process of its own.
func TestRouterProcess(t *testing.T) {
	dir := os.Getenv(routerProcessDir)
	switch os.Getenv(routerProcessRole) {
	case "node":
		t.Setenv("DUOMU_HOME", dir)
		t.Setenv("COLLIE_HOME", dir)
		ts := httptest.NewServer((&Server{node: true, home: dir}).NodeRoutes())
		fmt.Printf("ready %s\n", ts.Listener.Addr())
		select {}
	case "hub":
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		h := &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
			"mac": {ID: "mac", Name: "mac", Online: true, client: &http.Client{Transport: rewriteHost{os.Getenv(routerProcessPeer)}}},
		}}
		sp := &Super{s: &Server{herdr: h}, db: db, dir: dir, st: &State{Settings: Settings{RouterMachine: "mac"}}}
		sp.setRouterOn("mac", "")
		fmt.Printf("ready -\n")
		for level := 0; level < 2; {
			if err := sp.syncRouter(t.Context()); err != nil {
				fmt.Printf("sync: %v\n", err)
				time.Sleep(20 * time.Millisecond)
				continue
			}
			level++
		}
		fmt.Printf("level -\n")
		stopRouterDeletionWatch(sp.routerDir())
	default:
		t.Skip("started by TestRouterXferKilled")
	}
}

type routerProcess struct {
	cmd   *exec.Cmd
	lines *bufio.Scanner
}

func startRouterProcess(t *testing.T, role, dir, peer string) (*routerProcess, string) {
	t.Helper()
	bin := os.Getenv(map[string]string{"hub": routerProcessHubBin, "node": routerProcessNodeBin}[role])
	if bin == "" {
		var err error
		if bin, err = os.Executable(); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "-test.run=^TestRouterProcess$")
	cmd.Env = append(os.Environ(), routerProcessRole+"="+role, routerProcessDir+"="+dir, routerProcessPeer+"="+peer)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &routerProcess{cmd, bufio.NewScanner(out)}
	t.Cleanup(p.kill)
	return p, p.wait(t, "ready ")
}

func (p *routerProcess) wait(t *testing.T, word string) string {
	t.Helper()
	for p.lines.Scan() {
		if rest, ok := bytes.CutPrefix(p.lines.Bytes(), []byte(word)); ok {
			return string(rest)
		}
		t.Log(p.lines.Text())
	}
	t.Fatalf("process ended before %q", word)
	return ""
}

func (p *routerProcess) kill() {
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

// SIGKILL either process while a large file is on its way, or while it and
// a batch of notes are being published. The killed side is edited before it
// comes back.
func TestRouterXferKilled(t *testing.T) {
	for _, victim := range []string{"hub", "node"} {
		for _, dir := range []string{"push", "pull"} {
			for _, moment := range []string{"notes", "transfer", "commit"} {
				t.Run(victim+"/"+dir+"/"+moment, func(t *testing.T) {
					t.Parallel()
					testRouterXferKilled(t, victim, dir, moment)
				})
			}
		}
	}
}

func testRouterXferKilled(t *testing.T, victim, dir, moment string) {
	const large, chunk, chunks = "memory/large.bin", 4 << 20, 6
	hubDir, nodeDir := t.TempDir(), t.TempDir()
	dirs := map[string]string{"hub": filepath.Join(hubDir, "router"), "node": filepath.Join(nodeDir, "router")}
	mixed := os.Getenv(routerProcessHubBin)+os.Getenv(routerProcessNodeBin) != ""
	from := map[string]string{"push": "hub", "pull": "node"}[dir]
	want := map[string][]byte{large: bytes.Repeat([]byte("0123456789abcde\n"), (chunks*chunk-1000)/16)}
	for i := range 150 {
		want[fmt.Sprintf("memory/notes/%03d.md", i)] = fmt.Appendf(nil, "note %d", i)
	}
	for p, data := range want {
		writeTestFile(t, dirs[from], p, data)
	}

	var mu sync.Mutex
	var nodeAddr string
	procs := map[string]*routerProcess{}
	sent, delivered, armed, killed := 0, 0, true, make(chan struct{})
	kill := func(after time.Duration) {
		armed = false
		go func() {
			time.Sleep(after)
			_ = procs[victim].cmd.Process.Kill()
			close(killed)
		}()
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isChunk := r.Method == http.MethodPut || r.Method == http.MethodGet && r.URL.Query().Get("raw") == "1"
		if isChunk {
			sent++
		}
		files := r.URL.Path == "/api/router/files" && !isChunk
		// Pushes are published by a commit, pulls right after the answer.
		publishing := files && (r.Method == http.MethodPost || dir == "pull")
		now := map[string]bool{
			"notes":    publishing && sent == 0,
			"transfer": sent == 3,
			"commit":   sent == chunks && (publishing || dir == "pull"),
		}[moment]
		if mixed && moment != "notes" { // the whole large file in one request
			now = files && (r.URL.Query().Has("file") || r.ContentLength > chunk)
		}
		if armed && now {
			kill(time.Duration(len(t.Name())%4) * 5 * time.Millisecond)
		}
		addr := nodeAddr
		mu.Unlock()
		rp := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addr})
		rp.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		rp.ModifyResponse = func(resp *http.Response) error {
			if isChunk && resp.StatusCode < 300 {
				mu.Lock()
				delivered++
				mu.Unlock()
			}
			return nil
		}
		rp.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	peer := proxy.Listener.Addr().String()

	mu.Lock()
	procs["node"], nodeAddr = startRouterProcess(t, "node", nodeDir, "")
	procs["hub"], _ = startRouterProcess(t, "hub", hubDir, peer)
	mu.Unlock()
	select {
	case <-killed:
	case <-time.After(20 * time.Second):
		t.Fatal("never reached the moment to kill")
	}
	procs[victim].kill()
	// A file is either absent or complete, and an edit made offline counts.
	for side, d := range dirs {
		if b, err := os.ReadFile(filepath.Join(d, large)); err == nil && !bytes.Equal(b, want[large]) {
			t.Fatalf("partial file on %s: %d bytes", side, len(b))
		}
	}
	offline := "memory/notes/offline-" + victim + ".md"
	want[offline] = []byte("written while down")
	writeTestFile(t, dirs[victim], offline, want[offline])
	mu.Lock()
	if victim == "node" {
		procs["node"], nodeAddr = startRouterProcess(t, "node", nodeDir, "")
	} else {
		procs["hub"], _ = startRouterProcess(t, "hub", hubDir, peer)
	}
	mu.Unlock()
	if victim == "node" { // the running hub may have been level already
		procs["hub"].kill()
		procs["hub"], _ = startRouterProcess(t, "hub", hubDir, peer)
	}
	procs["hub"].wait(t, "level ")
	for _, d := range dirs {
		checkRouterFiles(t, d, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if delivered > chunks+1 {
		t.Fatalf("%d chunks sent for %d: not resumed", delivered, chunks)
	}
	t.Logf("chunks sent: %d of %d", delivered, chunks)
}
