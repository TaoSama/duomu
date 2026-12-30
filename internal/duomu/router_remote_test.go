package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func rf(s string, mod time.Time) routerFile { return routerFile{Data: []byte(s), Mod: mod} }

func TestPlanRouterSync(t *testing.T) {
	t0 := time.Now().Add(-time.Hour)
	t1 := t0.Add(time.Minute)
	h := func(s string) string { return hashOf(rf(s, t0), true) }

	// First contact retains unique files on both sides and archives conflicts.
	push, pull, base := planRouterSync(
		map[string]routerFile{"ROUTER.md": rf("doc", t0), "memory/a.md": rf("hub", t0)},
		map[string]routerFile{"memory/a.md": rf("stale", t1), "memory/tasks/x.md": rf("x", t0)},
		nil)
	if string(push.Put["ROUTER.md"].Data) != "doc" || string(push.Put["memory/a.md"].Data) != "hub" || len(push.Del) != 0 {
		t.Fatalf("push: %+v", push)
	}
	if len(pull.Put) != 1 || string(pull.Put["memory/tasks/x.md"].Data) != "x" || len(pull.Del) != 0 {
		t.Fatalf("pull: %+v", pull)
	}
	if base["memory/a.md"] != h("hub") || len(base) != 3 {
		t.Fatalf("base: %v", base)
	}

	// Too big to mirror on either side: neither copy is touched or forgotten.
	push, pull, base = planRouterSync(
		map[string]routerFile{"big.log": rf("small", t0)},
		map[string]routerFile{"big.log": {Mod: t1, Big: true}},
		map[string]string{"big.log": h("small")})
	if len(push.Put)+len(push.Del)+len(pull.Put)+len(pull.Del) != 0 || base["big.log"] != h("small") {
		t.Fatalf("big file: push %+v pull %+v base %v", push, pull, base)
	}

	// Collie moved a task to done/ on its computer: the hub follows, and its
	// stale copy must not come back.
	prev := map[string]string{"memory/tasks/x.md": h("x"), "memory/messages.md": h("m1")}
	push, pull, base, _, _ = planRouterSyncDetailed(
		map[string]routerFile{"memory/tasks/x.md": rf("x", t0), "memory/messages.md": rf("m2", t1)},
		map[string]routerFile{"memory/tasks/done/x.md": rf("x", t1), "memory/messages.md": rf("m1", t0)},
		prev, nil, map[string]string{"memory/tasks/x.md": h("x")}, false)
	if len(pull.Del) != 1 || pull.Del[0] != "memory/tasks/x.md" || string(pull.Put["memory/tasks/done/x.md"].Data) != "x" {
		t.Fatalf("pull: %+v", pull)
	}
	if string(push.Put["memory/messages.md"].Data) != "m2" || len(push.Del) != 0 || len(push.Put) != 1 {
		t.Fatalf("the hub's own change should go across: %+v", push)
	}
	if _, ok := base["memory/tasks/x.md"]; ok || base["memory/messages.md"] != h("m2") {
		t.Fatalf("base: %v", base)
	}

	// Changed on both sides since the last sync: clock skew cannot determine which version to keep.
	push, pull, _ = planRouterSync(
		map[string]routerFile{"n.md": rf("hub", t0)},
		map[string]routerFile{"n.md": rf("node", t1)},
		map[string]string{"n.md": h("orig")})
	if string(push.Put["n.md"].Data) != "hub" || len(pull.Put) != 0 {
		t.Fatalf("unexpected choice: push %+v pull %+v", push, pull)
	}
}

func TestRouterPathStaysInside(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"", "../x", "/etc/passwd", "a/../../b", "a//b", "./a"} {
		if _, err := routerPath(dir, bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if p, err := routerPath(dir, "memory/notes/a.md"); err != nil || p != filepath.Join(dir, "memory", "notes", "a.md") {
		t.Fatalf("good path: %q %v", p, err)
	}
}

// remoteRig: a hub Super whose Collie runs on "mac", a node served over HTTP.
func remoteRig(t *testing.T) (sp *Super, hubDir, nodeDir string) {
	t.Helper()
	return remoteRigWith(t, nil)
}

// remoteRigWith wraps the node's router file endpoints (nil: as they are).
func remoteRigWith(t *testing.T, wrap func(http.Handler) http.Handler) (sp *Super, hubDir, nodeDir string) {
	t.Helper()
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", nodeHome)
	node := &Server{node: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/router/files", node.getRouterFiles)
	mux.HandleFunc("POST /api/router/files", node.putRouterFiles)
	mux.HandleFunc(routerXferPath, node.routerXfer)
	var handler http.Handler = mux
	if wrap != nil {
		handler = wrap(mux)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	target, _ := url.Parse(ts.URL)
	client := &http.Client{Transport: rewriteHost{target.Host}}
	h := &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
		"mac": {ID: "mac", Name: "mac", Online: true, Bin: "/Users/me/.local/bin/collie", client: client},
	}}
	hub := t.TempDir()
	db, err := openDB(filepath.Join(hub, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st := &State{Settings: Settings{RouterMachine: "mac"}}
	sp = &Super{s: &Server{herdr: h}, db: db, dir: hub, st: st}
	sp.setRouterOn("mac", "")
	cleanupRouterTestSync(t, sp, ts, filepath.Join(nodeHome, "router"))
	return sp, filepath.Join(hub, "router"), filepath.Join(nodeHome, "router")
}

// Drain the loop before cancelling its timer: a running sync can re-arm
// the timer and create fresh watchers while the temporary home is removed.
func cleanupRouterTestSync(t *testing.T, sp *Super, ts *httptest.Server, nodeDir string) {
	t.Helper()
	t.Cleanup(func() {
		sp.rsync.run.Lock()
		defer sp.rsync.run.Unlock()
		sp.rsync.mu.Lock()
		sp.rsync.again = false
		sp.rsync.stopTimerLocked()
		sp.rsync.mu.Unlock()
		ts.Close()
		stopRouterDeletionWatch(sp.routerDir())
		stopRouterDeletionWatch(nodeDir)
	})
}

type rewriteHost struct{ host string }

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Host = r.host
	return http.DefaultTransport.RoundTrip(req)
}

func TestSyncRouterBothWays(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	ctx := context.Background()
	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}

	if dir, bin := sp.routerTarget("mac"); dir != "" || bin != "/Users/me/.local/bin/collie" {
		t.Fatalf("before the first sync: %q %q", dir, bin)
	}
	write(hubDir, "ROUTER.md", "doc")
	write(hubDir, "memory/tasks/x.md", "task")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if read(nodeDir, "ROUTER.md") != "doc" || read(nodeDir, "memory/tasks/x.md") != "task" {
		t.Fatal("the hub's folder should reach the node")
	}
	if got := sp.routerCwd("mac"); got != nodeDir {
		t.Fatalf("Collie should work in the node's folder: %q", got)
	}

	// Collie, on its computer, finishes the task and writes a note.
	os.MkdirAll(filepath.Join(nodeDir, "memory/tasks/done"), 0o700)
	if err := os.Rename(filepath.Join(nodeDir, "memory/tasks/x.md"), filepath.Join(nodeDir, "memory/tasks/done/x.md")); err != nil {
		t.Fatal(err)
	}
	write(nodeDir, "memory/notes/n.md", "note")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if read(hubDir, "memory/tasks/x.md") != "<missing>" || read(hubDir, "memory/tasks/done/x.md") != "task" || read(hubDir, "memory/notes/n.md") != "note" {
		t.Fatal("the node's changes should come back to the hub")
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if read(nodeDir, "memory/tasks/x.md") != "<missing>" {
		t.Fatal("a moved file must not come back")
	}

	// A hub restart forgets the in-memory state, not the base: a file Collie
	// removes on its computer afterwards is removed here too, not sent back.
	sp.rsync = routerSync{}
	os.Remove(filepath.Join(nodeDir, "memory/notes/n.md"))
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if read(hubDir, "memory/notes/n.md") != "<missing>" || read(nodeDir, "memory/notes/n.md") != "<missing>" {
		t.Fatal("after a restart the removal should still win")
	}
}

func TestWriteRouterFilesUsesThatComputersPaths(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	sp.st.Settings.ReplyChars = 200
	sp.st.Settings.WorkerKind = "claude"
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hubDir, "ROUTER.md")); err == nil {
		t.Fatal("before the folder there is known, ROUTER.md should wait")
	}
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	doc, _ := os.ReadFile(filepath.Join(hubDir, "ROUTER.md"))
	perms, _ := os.ReadFile(filepath.Join(hubDir, ".claude", "settings.json"))
	if !strings.Contains(string(doc), "/Users/me/.local/bin/collie") {
		t.Fatal("ROUTER.md should name the node's collie")
	}
	if !strings.Contains(string(perms), nodeDir) || strings.Contains(string(perms), hubDir) {
		t.Fatalf("permissions should be for the node's folder: %s", perms)
	}
}

func TestDialHubThroughProxy(t *testing.T) {
	// The "hub": answers one line.
	hub, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	go func() {
		c, err := hub.Accept()
		if err == nil {
			io.WriteString(c, "hello\n")
			c.Close()
		}
	}()
	// The proxy: CONNECT only, to that address, the way real ones answer.
	pl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pl.Close()
	asked := make(chan string, 1)
	go func() {
		c, err := pl.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		asked <- req.Method + " " + req.Host
		up, err := net.Dial("tcp", req.Host)
		if err != nil {
			io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		io.Copy(c, up)
	}()
	pu := &url.URL{Scheme: "http", Host: pl.Addr().String()}
	old := hubProxy
	hubProxy = func(*http.Request) (*url.URL, error) { return pu, nil }
	defer func() { hubProxy = old }()

	addr := hub.Addr().String()
	conn, err := dialHub(context.Background(), &net.Dialer{Timeout: 5 * time.Second}, &url.URL{Scheme: "http", Host: addr}, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if got := <-asked; err != nil || line != "hello\n" || got != "CONNECT "+addr {
		t.Fatalf("got %q %v via %q", line, err, got)
	}

	hubProxy = func(*http.Request) (*url.URL, error) { return nil, nil } // NO_PROXY: straight there
	if _, err := dialHub(context.Background(), &net.Dialer{Timeout: 5 * time.Second}, &url.URL{Scheme: "http", Host: "127.0.0.1:1"}, "127.0.0.1:1"); err == nil || strings.Contains(err.Error(), "proxy") {
		t.Fatalf("without a proxy it should dial directly: %v", err)
	}
}

func TestRouterLaunchRecord(t *testing.T) {
	sp, _, _ := remoteRig(t)
	sp.setRouterOn("mac", "ccl5")
	sp.routerLaunched = nil // as after a hub restart
	if got := sp.routerLaunchLocked(); got != (routerLaunch{Machine: "mac", Alias: "ccl5"}) {
		t.Fatalf("round trip: %+v", got)
	}
	// What hubs before the alias stored: the bare machine id.
	if _, err := sp.db.Exec(`UPDATE kv SET v='sample-mini' WHERE k='router_on'`); err != nil {
		t.Fatal(err)
	}
	sp.routerLaunched = nil
	if got := sp.routerLaunchLocked(); got != (routerLaunch{Machine: "sample-mini"}) {
		t.Fatalf("legacy value: %+v", got)
	}
}

func TestTriggerRouterSyncAgainAndConcurrency(t *testing.T) {
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", nodeHome)
	nodeDir := filepath.Join(nodeHome, "router")
	var inFlight, maxConcurrent, calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondDone := make(chan struct{})

	node := &Server{node: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/router/files", func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		call := calls.Add(1)
		if call == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		node.getRouterFiles(w, r)
		if call == 2 {
			select {
			case <-secondDone:
			default:
				close(secondDone)
			}
		}
	})
	mux.HandleFunc("POST /api/router/files", node.putRouterFiles)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	target, _ := url.Parse(ts.URL)
	client := &http.Client{Transport: rewriteHost{target.Host}}
	h := &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
		"mac": {ID: "mac", Name: "mac", Online: true, Bin: "/Users/me/.local/bin/collie", client: client},
	}}
	hub := t.TempDir()
	db, err := openDB(filepath.Join(hub, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := &Server{herdr: h}
	st := &State{Settings: Settings{RouterMachine: "mac"}}
	sp := &Super{s: srv, db: db, dir: hub, st: st, subs: map[chan struct{}]bool{}}
	sp.setRouterOn("mac", "")

	// Seed baseline so remote writes are recognized as new remote changes.
	writeFile := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(hub, "router"), "ROUTER.md", "doc")
	// Establish sync base directly without going through the gated first call.
	sp.rsync.machine = "mac"
	sp.rsync.minGap = 40 * time.Millisecond
	sp.rsync.base = map[string]string{"ROUTER.md": hashOf(rf("doc", time.Now()), true)}
	cleanupRouterTestSync(t, sp, ts, nodeDir)
	writeFile(nodeDir, "ROUTER.md", "doc")
	writeFile(nodeDir, "memory/tasks/a.md", "# task a\n")

	// Start sync #1 and wait until it is actively inside GET /api/router/files.
	sp.triggerRouterSync()
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first triggerRouterSync did not start")
	}

	// Write a second task while sync #1 is still in flight and trigger again multiple times.
	writeFile(nodeDir, "memory/tasks/b.md", "# task b\n")
	sp.triggerRouterSync()
	sp.triggerRouterSync()

	// Release sync #1; rs.again must cause exactly one sequential follow-up sync #2.
	close(releaseFirst)
	select {
	case <-secondDone:
	case <-time.After(3 * time.Second):
		t.Fatal("follow-up sync triggered via rs.again did not run")
	}

	// Wait for hub copy of b.md and tasksVersion bump.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(hub, "router", "memory/tasks/b.md")); err == nil && srv.tasksVersion.Load() > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(hub, "router", "memory/tasks/b.md")); err != nil {
		t.Fatalf("b.md was not pulled on follow-up sync: %v", err)
	}
	if got := srv.tasksVersion.Load(); got == 0 {
		t.Fatalf("tasksVersion was not bumped on pulled memory/tasks/ changes")
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("max concurrent router syncs = %d, want 1", got)
	}
	// Wait for the background loop to release rs.run cleanly before httptest.Server closes.
	sp.rsync.run.Lock()
	sp.rsync.run.Unlock()
}

// On the wall clock a stall before the last trigger leaves room for one more sync,
// which the bound counts as a broken throttle. The bubble's clock ignores stalls.
func TestTriggerRouterSyncThrottlesSustainedBursts(t *testing.T) {
	nodeHome := t.TempDir()
	t.Setenv("COLLIE_HOME", nodeHome)
	hub := t.TempDir()
	hubDir := filepath.Join(hub, "router")
	nodeDir := filepath.Join(nodeHome, "router")
	for _, dir := range []string{hubDir, nodeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ROUTER.md"), []byte("doc"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Start OS deletion watchers outside the synctest bubble so fsnotify's
		// epoll/kqueue goroutines do not prevent the bubble's virtual clock from advancing.
		startRouterDeletionWatch(dir)
	}
	t.Cleanup(func() {
		stopRouterDeletionWatch(hubDir)
		stopRouterDeletionWatch(nodeDir)
	})
	synctest.Test(t, func(t *testing.T) {
		testTriggerRouterSyncThrottlesSustainedBursts(t, hub, hubDir, nodeDir)
	})
}

func testTriggerRouterSyncThrottlesSustainedBursts(t *testing.T, hub, hubDir, nodeDir string) {
	var inFlight, maxConcurrent, calls atomic.Int32

	node := &Server{node: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/router/files", func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		calls.Add(1)
		time.Sleep(25 * time.Millisecond)
		node.getRouterFiles(w, r)
	})
	mux.HandleFunc("POST /api/router/files", node.putRouterFiles)
	// In process: waiting on a socket would stop the bubble's clock.
	client := &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	h := &Herdr{local: &Machine{Local: true}, remote: map[string]*Machine{
		"mac": {ID: "mac", Name: "mac", Online: true, Bin: "/Users/me/.local/bin/collie", client: client},
	}}
	db, err := openDB(filepath.Join(hub, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := &Server{herdr: h}
	st := &State{Settings: Settings{RouterMachine: "mac"}}
	sp := &Super{s: srv, db: db, dir: hub, st: st, subs: map[chan struct{}]bool{}}
	sp.setRouterOn("mac", "")
	const minGap = 150 * time.Millisecond
	sp.rsync.machine = "mac"
	sp.rsync.minGap = minGap
	sp.rsync.base = map[string]string{"ROUTER.md": hashOf(rf("doc", time.Now()), true)}
	t.Cleanup(func() {
		// Let a sync still under way finish: waiting for its lock would stop the clock.
		time.Sleep(time.Second)
		sp.rsync.mu.Lock()
		sp.rsync.again = false
		sp.rsync.stopTimerLocked()
		sp.rsync.mu.Unlock()
		sp.rsync.run.Lock()
		sp.rsync.run.Unlock()
	})

	writeFile := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(hubDir, "ROUTER.md", "doc")
	writeFile(nodeDir, "ROUTER.md", "doc")

	// Hammer triggerRouterSync every 15ms for 450ms (~30 bursts).
	burstEnd := time.Now().Add(450 * time.Millisecond)
	for time.Now().Before(burstEnd) {
		sp.triggerRouterSync()
		time.Sleep(15 * time.Millisecond)
	}
	// Mutate a task on the final burst; coalesced follow-up must still deliver it.
	writeFile(nodeDir, "memory/tasks/tail.md", "# tail\n")
	sp.triggerRouterSync()

	// Wait for the coalesced tail sync to finish.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(hub, "router", "memory/tasks/tail.md")); err == nil && srv.tasksVersion.Load() > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(hub, "router", "memory/tasks/tail.md")); err != nil {
		t.Fatalf("tail.md was not pulled after burst throttling: %v", err)
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("max concurrent router syncs = %d, want 1", got)
	}
	// Over ~450ms + 1 tail follow-up with 150ms minGap, calls must be bounded (<= 5, not ~18+).
	if got := calls.Load(); got > 5 {
		t.Fatalf("throttled sync count = %d, want <= 5 (minGap=%v)", got, minGap)
	}
	// P2-4: periodic syncRouterDue while rs.run is held still advances rs.last.
	sp.rsync.run.Lock()
	sp.rsync.mu.Lock()
	sp.rsync.last = time.Time{}
	sp.rsync.mu.Unlock()
	sp.syncRouterDue()
	sp.rsync.mu.Lock()
	last := sp.rsync.last
	sp.rsync.mu.Unlock()
	sp.rsync.run.Unlock()
	if last.IsZero() {
		t.Fatal("periodic syncRouterDue must update rs.last when rs.run is busy")
	}
}

// Collie on another computer reads that computer's ROUTER.md: a rewrite (a
// switched setting) asks it to re-read only after a sync has sent the file.
func TestRemoteRouterRereadWaitsForSync(t *testing.T) {
	sp, _, nodeDir := remoteRig(t)
	fullState(t, sp)
	ctx := context.Background()
	if err := sp.syncRouter(ctx); err != nil { // learn the node's folder
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh() // Collie started and read it
	rereadAsked := func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.rereadTrig != nil && sp.rereadTrig.Status == "queued"
	}
	nodeAsksPerm := func() bool {
		b, _ := os.ReadFile(filepath.Join(nodeDir, "ROUTER.md"))
		return strings.Contains(string(b), "is `ask-before-tool`.")
	}

	sp.st.Settings.AskPermissions = true
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if rereadAsked() || nodeAsksPerm() {
		t.Fatal("before a sync the node has the old manual: asking now would have Collie re-read it")
	}

	// A failed sync sends nothing and keeps the request.
	sp.s.herdr.remote["mac"].Online = false
	if err := sp.syncRouter(ctx); err == nil {
		t.Fatal("an offline computer should fail the sync")
	}
	if rereadAsked() {
		t.Fatal("a failed sync must not ask for a re-read")
	}
	sp.s.herdr.remote["mac"].Online = true
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if !nodeAsksPerm() || !rereadAsked() {
		t.Fatalf("after the sync: node has it %v, re-read asked %v", nodeAsksPerm(), rereadAsked())
	}
}

// fullState gives a rig a loaded state: a re-read is a queued event.
func fullState(t *testing.T, sp *Super) {
	t.Helper()
	st, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	st.Settings = sp.st.Settings
	sp.st, sp.subs = st, map[chan struct{}]bool{}
}

func rereadQueued(sp *Super) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.rereadTrig != nil && sp.rereadTrig.Status == "queued"
}

// A sync that ran while ROUTER.md was rewritten again and a new session read
// it must not ask about the older text, nor put it back as read.
func TestRemoteRouterRereadSkipsWhatAFreshSessionRead(t *testing.T) {
	var during func()
	sp, hubDir, _ := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && during != nil {
				f := during
				during = nil
				f()
			}
			next.ServeHTTP(w, r)
		})
	})
	fullState(t, sp)
	ctx := context.Background()
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh()

	sp.st.Settings.AskPermissions = true
	if err := sp.writeRouterFiles(); err != nil { // doc1, waiting for a sync
		t.Fatal(err)
	}
	during = func() { // the sync carrying doc1 is under way
		sp.st.Settings.AskPermissions = false
		if err := sp.writeRouterFiles(); err != nil { // doc2
			t.Error(err)
		}
		sp.routerReadsFresh() // a new session read doc2
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	read, _ := os.ReadFile(filepath.Join(hubDir, routerReadFile))
	if strings.Contains(string(read), "is `ask-before-tool`.") {
		t.Fatal("the read copy went back to the older manual")
	}
	if rereadQueued(sp) {
		t.Fatal("asked to re-read what the new session already read")
	}
}

// A re-read waiting for one computer is dropped when Collie moves.
func TestRemoteRouterRereadDroppedOnMove(t *testing.T) {
	sp, _, _ := remoteRig(t)
	fullState(t, sp)
	ctx := context.Background()
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh()
	sp.s.herdr.remote["mac"].Online = false
	sp.st.Settings.AskPermissions = true
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(ctx); err == nil { // fails: kept for mac
		t.Fatal("an offline computer should fail the sync")
	}
	m := *sp.s.herdr.remote["mac"]
	m.ID, m.Name, m.Online = "mac2", "mac2", true
	sp.s.herdr.remote["mac2"] = &m
	sp.st.Settings.RouterMachine = "mac2"
	sp.setRouterOn("mac2", "")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if rereadQueued(sp) {
		t.Fatal("a re-read meant for mac reached Collie on mac2")
	}
	// Back on the hub: written and asked at once, nothing left waiting.
	sp.st.Settings.RouterMachine = ""
	sp.setRouterOn("", "")
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	sp.rsync.rereadMu.Lock()
	left := sp.rsync.reread
	sp.rsync.rereadMu.Unlock()
	if left != nil {
		t.Fatal("a local write left a remote re-read waiting")
	}
}

func TestSyncRouterSkipsSecondFullReadAndGuardsConcurrentEdits(t *testing.T) {
	var onPost func()
	sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && onPost != nil {
				fn := onPost
				onPost = nil
				fn()
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()

	var fullReads atomic.Int32
	origReadAll := routerSyncReadAll
	routerSyncReadAll = func(dir string) (map[string]routerFile, error) {
		fullReads.Add(1)
		return origReadAll(dir)
	}
	t.Cleanup(func() { routerSyncReadAll = origReadAll })

	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir, rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}

	write(hubDir, "ROUTER.md", "doc-v1")
	write(hubDir, "memory/notes/n1.md", "note-1")
	write(hubDir, "memory/notes/n2.md", "note-2")
	write(hubDir, "memory/notes/delme.md", "del-orig")

	// Initial push-only sync: must scan routerDir only once.
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fullReads.Load(); got != 1 {
		t.Fatalf("initial push sync fullReads = %d, want 1", got)
	}

	// Steady-state no-change sync: must scan routerDir only once (zero second read under rs.write).
	fullReads.Store(0)
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fullReads.Load(); got != 1 {
		t.Fatalf("steady-state no-op sync fullReads = %d, want 1", got)
	}

	// Push-only sync with concurrent writeRouterFiles during POST must still
	// detect genChanged and schedule immediate follow-up sync via syncRouterNow.
	fullReads.Store(0)
	write(hubDir, "memory/notes/n1.md", "note-1-hub")
	sp.rsync.mu.Lock()
	sp.rsync.last = time.Now()
	sp.rsync.mu.Unlock()
	onPost = func() {
		sp.rsync.write.Lock()
		sp.rsync.writeGen++
		sp.rsync.write.Unlock()
	}
	sp.rsync.run.Lock()
	err := sp.syncRouterWith(ctx, "mac")
	sp.rsync.run.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := fullReads.Load(); got != 1 {
		t.Fatalf("push-only sync fullReads = %d, want 1", got)
	}
	sp.rsync.mu.Lock()
	lastAfterGen := sp.rsync.last
	sp.rsync.mu.Unlock()
	if !lastAfterGen.IsZero() {
		t.Fatal("expected syncRouterNow() to clear rs.last when writeGen advanced during no-pull sync")
	}

	// Pull sync with concurrent local edits on one pulled Put and one pulled Del:
	// targeted readRouterFilePaths must catch both stale pulls without a second
	// full-directory walk, while applying the non-conflicting remote Put.
	fullReads.Store(0)
	write(hubDir, "memory/notes/n1.md", "note-1-push") // triggers POST so onPost fires between snapshot and apply
	write(nodeDir, "memory/notes/n2.md", "note-2-remote")
	write(nodeDir, "memory/notes/n3.md", "note-3-remote")
	if err := os.Remove(filepath.Join(nodeDir, "memory/notes/delme.md")); err != nil {
		t.Fatal(err)
	}
	sp.rsync.mu.Lock()
	sp.rsync.last = time.Now()
	sp.rsync.mu.Unlock()
	onPost = func() {
		// Mutate n2.md and delme.md locally after snapshot but before apply.
		write(hubDir, "memory/notes/n2.md", "note-2-concurrent-local")
		write(hubDir, "memory/notes/delme.md", "del-concurrent-local")
	}
	sp.rsync.run.Lock()
	err = sp.syncRouterWith(ctx, "mac")
	sp.rsync.run.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := fullReads.Load(); got != 1 {
		t.Fatalf("pull sync fullReads = %d, want 1 (targeted key read instead of full rescan)", got)
	}
	if got := read(hubDir, "memory/notes/n3.md"); got != "note-3-remote" {
		t.Fatalf("non-conflicting pulled file n3.md = %q, want note-3-remote", got)
	}
	if got := read(hubDir, "memory/notes/n2.md"); got != "note-2-concurrent-local" {
		t.Fatalf("concurrently edited n2.md was overwritten by stale pull: %q", got)
	}
	if got := read(hubDir, "memory/notes/delme.md"); got != "del-concurrent-local" {
		t.Fatalf("concurrently edited delme.md was deleted by stale pull: %q", got)
	}
	sp.rsync.mu.Lock()
	lastAfterSkip := sp.rsync.last
	sp.rsync.mu.Unlock()
	if !lastAfterSkip.IsZero() {
		t.Fatal("expected syncRouterNow() to clear rs.last when stale pulls were skipped")
	}

	// Next sync reconciles cleanly: local concurrent edits win/push to node.
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(nodeDir, "memory/notes/n2.md"); got != "note-2-concurrent-local" {
		t.Fatalf("node n2.md after reconcile = %q, want note-2-concurrent-local", got)
	}
	if got := read(nodeDir, "memory/notes/delme.md"); got != "del-concurrent-local" {
		t.Fatalf("node delme.md after reconcile = %q, want del-concurrent-local", got)
	}
}

func TestRemoteSyncRemovesLegacyInlinedHelpAndPreservesCustom(t *testing.T) {
	var onPost func()
	sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && onPost != nil {
				fn := onPost
				onPost = nil
				fn()
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()
	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	inlined := []string{"authorization", "cli", "ledger", "replies", "tasks", "topics", "workers"}
	for _, topic := range inlined {
		write(hubDir, "help/"+topic+".md", legacyBuiltInHelpFixture(t, topic, "/Users/me/.local/bin/collie"))
	}
	write(hubDir, "help/memory.md", "custom memory\n")
	write(hubDir, "help/custom.md", "custom topic\n")

	// Initial sync establishes baseline with the 7 legacy help files on both sides.
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	for _, topic := range inlined {
		if _, err := os.Stat(filepath.Join(nodeDir, "help", topic+".md")); err != nil {
			t.Fatalf("baseline node help/%s.md missing: %v", topic, err)
		}
	}

	// Regenerating router files on the hub removes the 7 obsolete built-in files,
	// and the next sync deletes them from the remote node while keeping custom files.
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	for _, topic := range inlined {
		if _, err := os.Stat(filepath.Join(nodeDir, "help", topic+".md")); !os.IsNotExist(err) {
			t.Fatalf("remote node still has obsolete help/%s.md: err=%v", topic, err)
		}
	}
	for _, custom := range []struct {
		name string
		want string
	}{
		{"memory.md", "custom memory\n"},
		{"custom.md", "custom topic\n"},
	} {
		got, err := os.ReadFile(filepath.Join(nodeDir, "help", custom.name))
		if err != nil || string(got) != custom.want {
			t.Fatalf("remote node custom help/%s = %q, %v", custom.name, got, err)
		}
	}

	// Even when sync base lacks the key or an older node restores a legacy
	// built-in copy of help/cli.md with a fresh mtime, sync must NOT pull it
	// back to the hub and must purge the stale built-in copy on the remote node.
	write(nodeDir, "help/cli.md", legacyBuiltInHelpFixture(t, "cli", "/Users/me/.local/bin/duomu"))
	write(nodeDir, "help/workers.md", legacyBuiltInHelpFixture(t, "workers", "/Users/me/.local/bin/duomu"))
	// Simultaneously, a user-authored custom file sharing the same filename
	// (help/tasks.md) created on the remote node must be preserved and pulled!
	const remoteCustomTasks = "# My team task checklist\ndo not purge\n"
	write(nodeDir, "help/tasks.md", remoteCustomTasks)

	// Drop base entries to simulate a base that never recorded those legacy keys.
	sp.rsync.mu.Lock()
	delete(sp.rsync.base, "help/cli.md")
	delete(sp.rsync.base, "help/workers.md")
	sp.rsync.mu.Unlock()

	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	for _, purged := range []string{"cli.md", "workers.md"} {
		if _, err := os.Stat(filepath.Join(hubDir, "help", purged)); !os.IsNotExist(err) {
			t.Fatalf("obsolete built-in help/%s was pulled back to hub: err=%v", purged, err)
		}
		if _, err := os.Stat(filepath.Join(nodeDir, "help", purged)); !os.IsNotExist(err) {
			t.Fatalf("obsolete built-in help/%s was not purged from remote node: err=%v", purged, err)
		}
	}
	for _, dir := range []string{hubDir, nodeDir} {
		got, err := os.ReadFile(filepath.Join(dir, "help", "tasks.md"))
		if err != nil || string(got) != remoteCustomTasks {
			t.Fatalf("user-authored help/tasks.md in %s = %q, %v; want preserved", dir, got, err)
		}
	}

	// Race guard (R2 P0 #3): node returns obsolete built-in help/cli.md on GET,
	// then replaces it locally with user-authored content BEFORE the purge POST
	// arrives. The conditional delete must skip removing the new custom content,
	// and the next sync must pull that custom content onto the hub cleanly.
	write(nodeDir, "help/cli.md", legacyBuiltInHelpFixture(t, "cli", "/Users/me/.local/bin/duomu"))
	const racedCustomCLI = "## CLI\nUser replaced legacy file between GET and POST\n"
	onPost = func() {
		write(nodeDir, "help/cli.md", racedCustomCLI)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(nodeDir, "help", "cli.md")); err != nil || string(got) != racedCustomCLI {
		t.Fatalf("concurrent user replacement on node was deleted by purge POST: %q, %v", got, err)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{hubDir, nodeDir} {
		got, err := os.ReadFile(filepath.Join(dir, "help", "cli.md"))
		if err != nil || string(got) != racedCustomCLI {
			t.Fatalf("after follow-up sync help/cli.md in %s = %q, %v; want raced custom content", dir, got, err)
		}
	}

	// If hub holds a user-authored help/cli.md and remote holds a newer-mtime
	// legacy built-in help/cli.md, hub's custom file must win and overwrite remote.
	const hubCustomCLI = "## CLI\nMy custom hub CLI notes\n"
	write(hubDir, "help/cli.md", hubCustomCLI)
	oldTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(hubDir, "help", "cli.md"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	write(nodeDir, "help/cli.md", legacyBuiltInHelpFixture(t, "cli", "duomu"))
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{hubDir, nodeDir} {
		got, err := os.ReadFile(filepath.Join(dir, "help", "cli.md"))
		if err != nil || string(got) != hubCustomCLI {
			t.Fatalf("hub custom help/cli.md in %s = %q, %v; want hub custom content", dir, got, err)
		}
	}

	// Same race guard for conditional Put over a remote legacy file: if node
	// replaces its legacy file with custom content between GET and POST, hub's
	// conditional Put must NOT clobber the node's concurrent replacement.
	write(nodeDir, "help/workers.md", legacyBuiltInHelpFixture(t, "workers", "duomu"))
	const hubCustomWorkers = "# Hub custom workers\n"
	const nodeRacedWorkers = "# Node custom workers written between GET and POST\n"
	write(hubDir, "help/workers.md", hubCustomWorkers)
	onPost = func() {
		write(nodeDir, "help/workers.md", nodeRacedWorkers)
	}
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(nodeDir, "help", "workers.md")); err != nil || string(got) != nodeRacedWorkers {
		t.Fatalf("conditional Put clobbered concurrent node custom replacement: %q, %v", got, err)
	}
}

func TestSyncRouterSkipsPullWhenParentReplacedBySymlinkAfterSnapshot(t *testing.T) {
	var onPost func()
	sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && onPost != nil {
				fn := onPost
				onPost = nil
				fn()
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()

	// Also verify symlinked hub home root (linkHome -> realHome) remains valid
	// while intermediate symlinks inside routerDir are strictly refused.
	baseDir := t.TempDir()
	realHub := filepath.Join(baseDir, "real-hub")
	linkHub := filepath.Join(baseDir, "link-hub")
	if err := os.MkdirAll(realHub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHub, linkHub); err != nil {
		t.Fatal(err)
	}
	sp.dir = linkHub
	hubDir = filepath.Join(linkHub, "router")

	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(hubDir, "ROUTER.md", "doc-v1")
	write(hubDir, "memory/notes/moved.md", "precious-content")
	write(hubDir, "memory/notes/stay.md", "stay-v1")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}

	// Normal pull under symlinked hub home works when router subdirectories are real dirs.
	write(nodeDir, "memory/notes/stay.md", "stay-v2")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(hubDir, "memory", "notes", "stay.md")); err != nil || string(got) != "stay-v2" {
		t.Fatalf("pull under symlinked home failed: %q, %v", got, err)
	}

	// Prepare a sync that has:
	// - a push (ROUTER.md) so onPost fires between snapshot and apply,
	// - a remote Del (memory/notes/moved.md),
	// - a remote Put of a new file (memory/notes/remote-new.md).
	write(hubDir, "ROUTER.md", "doc-v2")
	if err := os.Remove(filepath.Join(nodeDir, "memory", "notes", "moved.md")); err != nil {
		t.Fatal(err)
	}
	write(nodeDir, "memory/notes/remote-new.md", "should-not-write-through-symlink")

	movedOutside := filepath.Join(t.TempDir(), "notes-moved-outside")
	onPost = func() {
		origNotes := filepath.Join(hubDir, "memory", "notes")
		if err := os.Rename(origNotes, movedOutside); err != nil {
			t.Errorf("rename notes dir: %v", err)
			return
		}
		if err := os.Symlink(movedOutside, origNotes); err != nil {
			t.Errorf("symlink notes dir: %v", err)
		}
	}

	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}

	// The moved-out file MUST NOT be deleted through the parent symlink.
	if got, err := os.ReadFile(filepath.Join(movedOutside, "moved.md")); err != nil || string(got) != "precious-content" {
		t.Fatalf("moved-out file was deleted or modified through parent symlink: %q, %v", got, err)
	}
	// The remote new file MUST NOT be written through the parent symlink either.
	if _, err := os.Stat(filepath.Join(movedOutside, "remote-new.md")); !os.IsNotExist(err) {
		t.Fatalf("remote Put wrote through parent symlink into moved-out directory: err=%v", err)
	}
}

func TestSyncRouterSkipsPullWhenRouterRootReplacedBySymlinkAfterSnapshot(t *testing.T) {
	var onPost func()
	sp, _, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && onPost != nil {
				fn := onPost
				onPost = nil
				fn()
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := context.Background()

	// Keep hub inside a symlinked home root (linkHome -> realHome) to confirm
	// ancestor symlinks above routerDir remain allowed while replacing routerDir
	// itself with a symlink blocks remote Del/Put.
	baseDir := t.TempDir()
	realHub := filepath.Join(baseDir, "real-hub")
	linkHub := filepath.Join(baseDir, "link-hub")
	if err := os.MkdirAll(realHub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHub, linkHub); err != nil {
		t.Fatal(err)
	}
	sp.dir = linkHub
	hubDir := filepath.Join(linkHub, "router")

	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(hubDir, "ROUTER.md", "doc-v1")
	write(hubDir, "top.md", "top-precious")
	write(hubDir, "memory/notes/nested.md", "nested-precious")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}

	// Trigger POST (ROUTER.md push) alongside remote deletes and a new remote Put.
	write(hubDir, "ROUTER.md", "doc-v2")
	if err := os.Remove(filepath.Join(nodeDir, "top.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(nodeDir, "memory", "notes", "nested.md")); err != nil {
		t.Fatal(err)
	}
	write(nodeDir, "remote-added.md", "must-not-write-into-moved-root")

	movedRoot := filepath.Join(t.TempDir(), "router-moved-outside")
	onPost = func() {
		if err := os.Rename(hubDir, movedRoot); err != nil {
			t.Errorf("rename routerDir: %v", err)
			return
		}
		if err := os.Symlink(movedRoot, hubDir); err != nil {
			t.Errorf("symlink routerDir: %v", err)
		}
	}

	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(filepath.Join(movedRoot, "top.md")); err != nil || string(got) != "top-precious" {
		t.Fatalf("top-level file in moved routerDir was deleted through root symlink: %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(movedRoot, "memory", "notes", "nested.md")); err != nil || string(got) != "nested-precious" {
		t.Fatalf("nested file in moved routerDir was deleted through root symlink: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(movedRoot, "remote-added.md")); !os.IsNotExist(err) {
		t.Fatalf("remote Put wrote through moved routerDir root symlink: err=%v", err)
	}
}

func TestRemoteSyncLegacyHelpRollingUpgradeAndConditionalFields(t *testing.T) {
	// 1. Verify wire compatibility with an older node decoder that only knows
	// Put and Del: conditional legacy purge/replace MUST NOT populate Put or Del.
	t0 := time.Now().Add(-time.Minute)
	legacyCLI := legacyBuiltInHelpFixture(t, "cli", "collie")
	legacyWorkers := legacyBuiltInHelpFixture(t, "workers", "collie")
	const hubCustomWorkers = "# Hub custom workers guide\n"

	push, pull, _ := planRouterSync(
		map[string]routerFile{
			"help/workers.md": rf(hubCustomWorkers, t0),
		},
		map[string]routerFile{
			"help/cli.md":     rf(legacyCLI, t0),
			"help/workers.md": rf(legacyWorkers, t0),
		},
		nil,
	)
	if len(push.Put) != 0 || len(push.Del) != 0 {
		t.Fatalf("conditional legacy push leaked into Put/Del: Put=%v Del=%v", push.Put, push.Del)
	}
	if !pull.empty() {
		t.Fatalf("expected empty pull for legacy remote files, got %+v", pull)
	}
	if push.DelIfHash["help/cli.md"] != hashOf(rf(legacyCLI, t0), true) {
		t.Fatalf("DelIfHash[help/cli.md] = %q, want legacy hash", push.DelIfHash["help/cli.md"])
	}
	if push.Replace["help/workers.md"].Replace != hashOf(rf(legacyWorkers, t0), true) {
		t.Fatalf("Replace[help/workers.md].Replace = %q, want legacy hash", push.Replace["help/workers.md"].Replace)
	}

	rawWire, err := json.Marshal(push)
	if err != nil {
		t.Fatal(err)
	}
	var oldNodeDecoded struct {
		Put map[string]routerFile `json:"put,omitempty"`
		Del []string              `json:"del,omitempty"`
	}
	if err := json.Unmarshal(rawWire, &oldNodeDecoded); err != nil {
		t.Fatal(err)
	}
	if len(oldNodeDecoded.Put) != 0 || len(oldNodeDecoded.Del) != 0 {
		t.Fatalf("old node decoder saw unconditional Put/Del in conditional legacy push: %s", rawWire)
	}

	// 2. End-to-end rolling upgrade: Hub is upgraded while Node is still old
	// (ignores del_if_hash and replace), then Node upgrades and next sync sends
	// a POST with ONLY DelIfHash / ONLY Replace and safely applies them.
	var (
		oldNodeMode atomic.Bool
		postCount   atomic.Int32
		lastBody    []byte
		onPost      func()
	)

	var nodeDir string
	sp, hubDir, gotNodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/router/files" {
				postCount.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read POST body: %v", err)
					return
				}
				lastBody = body
				if fn := onPost; fn != nil {
					onPost = nil
					fn()
				}
				if oldNodeMode.Load() {
					// Simulate an older node that only decodes Put and Del.
					var oldReq struct {
						Put map[string]routerFile `json:"put,omitempty"`
						Del []string              `json:"del,omitempty"`
					}
					if err := json.Unmarshal(body, &oldReq); err != nil {
						writeJSON(w, 400, map[string]any{"error": err.Error()})
						return
					}
					if err := applyRouterChanges(nodeDir, routerChanges{Put: oldReq.Put, Del: oldReq.Del}); err != nil {
						writeJSON(w, 400, map[string]any{"error": err.Error()})
						return
					}
					writeJSON(w, 200, map[string]any{"ok": true})
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			next.ServeHTTP(w, r)
		})
	})
	nodeDir = gotNodeDir
	ctx := context.Background()

	write := func(dir, rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Converge baseline first with ROUTER.md only.
	write(hubDir, "ROUTER.md", "doc-v1")
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}

	oldNodeMode.Store(true)
	// Place legacy help/cli.md on old node and replace it between GET and POST:
	// old node must NOT delete it because Del is empty (only DelIfHash is sent).
	write(nodeDir, "help/cli.md", legacyCLI)
	const racedOnOldNode = "# User wrote custom CLI on old node between GET and POST\n"
	onPost = func() {
		write(nodeDir, "help/cli.md", racedOnOldNode)
	}
	postCount.Store(0)
	if err := sp.syncRouter(ctx); err != errRouterPeerUpgrade {
		t.Fatalf("old node acknowledgement accepted: %v", err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("expected POST for DelIfHash-only push, got postCount=%d", postCount.Load())
	}
	if got, err := os.ReadFile(filepath.Join(nodeDir, "help", "cli.md")); err != nil || string(got) != racedOnOldNode {
		t.Fatalf("old node unconditionally deleted raced custom help/cli.md: %q, %v", got, err)
	}

	// Now upgrade node to new decoder/handler. First remove the raced custom file
	// on both sides so we can test a pure DelIfHash-only sync on the new node.
	_ = os.Remove(filepath.Join(nodeDir, "help", "cli.md"))
	_ = os.Remove(filepath.Join(hubDir, "help", "cli.md"))
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	oldNodeMode.Store(false)

	// Pure DelIfHash-only sync (len(Put)==0, len(Del)==0, len(Replace)==0, len(DelIfHash)==1):
	// must still fire POST and delete the unchanged legacy file on the upgraded node.
	write(nodeDir, "help/cli.md", legacyCLI)
	postCount.Store(0)
	lastBody = nil
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("DelIfHash-only sync skipped POST: postCount=%d", postCount.Load())
	}
	var sentDelOnlyEnvelope routerCommit
	if err := json.Unmarshal(lastBody, &sentDelOnlyEnvelope); err != nil {
		t.Fatalf("unmarshal DelIfHash-only POST: %v", err)
	}
	sentDelOnly := sentDelOnlyEnvelope.Commit
	if len(sentDelOnly.Put) != 0 || len(sentDelOnly.Del) != 0 || len(sentDelOnly.Replace) != 0 || len(sentDelOnly.DelIfHash) != 1 {
		t.Fatalf("unexpected DelIfHash-only payload: %s", lastBody)
	}
	if _, err := os.Stat(filepath.Join(nodeDir, "help", "cli.md")); !os.IsNotExist(err) {
		t.Fatalf("upgraded node did not delete unchanged legacy help/cli.md via DelIfHash: err=%v", err)
	}

	// Pure Replace-only sync (len(Put)==0, len(Del)==0, len(Replace)==1, len(DelIfHash)==0):
	// First verify old node skips without clobbering, then upgraded node replaces cleanly.
	write(hubDir, "help/workers.md", hubCustomWorkers)
	write(nodeDir, "help/workers.md", legacyWorkers)
	oldNodeMode.Store(true)
	postCount.Store(0)
	if err := sp.syncRouter(ctx); err != errRouterPeerUpgrade {
		t.Fatalf("old node acknowledgement accepted: %v", err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("Replace-only sync against old node skipped POST: postCount=%d", postCount.Load())
	}
	if got, err := os.ReadFile(filepath.Join(nodeDir, "help", "workers.md")); err != nil || string(got) != legacyWorkers {
		t.Fatalf("old node unexpectedly modified help/workers.md on Replace-only push: err=%v", err)
	}

	oldNodeMode.Store(false)
	postCount.Store(0)
	lastBody = nil
	if err := sp.syncRouter(ctx); err != nil {
		t.Fatal(err)
	}
	if postCount.Load() != 1 {
		t.Fatalf("Replace-only sync against upgraded node skipped POST: postCount=%d", postCount.Load())
	}
	var sentReplaceOnlyEnvelope routerCommit
	if err := json.Unmarshal(lastBody, &sentReplaceOnlyEnvelope); err != nil {
		t.Fatalf("unmarshal Replace-only POST: %v", err)
	}
	sentReplaceOnly := sentReplaceOnlyEnvelope.Commit
	if len(sentReplaceOnly.Put) != 0 || len(sentReplaceOnly.Del) != 0 || len(sentReplaceOnly.DelIfHash) != 0 || len(sentReplaceOnly.Replace) != 1 {
		t.Fatalf("unexpected Replace-only payload: %s", lastBody)
	}
	if got, err := os.ReadFile(filepath.Join(nodeDir, "help", "workers.md")); err != nil || string(got) != hubCustomWorkers {
		t.Fatalf("upgraded node did not replace legacy help/workers.md via Replace: %q, %v", got, err)
	}
}
