package duomu

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestColdIndexSuperStateDoesNotRouteSameNamedPromptToLocal(t *testing.T) {
	const (
		sharedName = "shared-name"
		localProj  = "/local/proj"
		remoteProj = "/remote/proj"
		marker     = "cold-index-route-marker-7341"
	)

	local := newFakeHerdr(t)
	local.ws["local"] = "local-space"
	local.panes["local:p1"] = &fakePane{
		ws:     "local",
		name:   sharedName,
		kind:   "claude",
		cwd:    localProj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	remote := newFakeHerdr(t)
	remote.ws["remote"] = "remote-space"
	remote.panes["remote:p1"] = &fakePane{
		ws:     "remote",
		name:   sharedName,
		kind:   "claude",
		cwd:    remoteProj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	h.local.conn.dial = local.dial

	// Cold index: hub has not run a full live Agents list or tick yet.
	seedRemoteWatchCache(t, m)
	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	_ = s.superState(t.Context())

	if got := h.listedPaneOfName(sharedName); got != "" {
		t.Fatalf("cold mixed superState created global h.names route = %q, want empty", got)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, "", localProj}); got != "local:p1" {
		t.Fatalf("local h.located route = %q, want local:p1", got)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, m.ID, remoteProj}); got != "" {
		t.Fatalf("cached remote watch frame populated h.located = %q, want empty", got)
	}
	if !h.hasName(sharedName) {
		t.Fatal("hasName should still see live local agent after mixed superState")
	}

	wantRemotePane := join("remote:p1", m.ID)
	if err := h.Prompt(t.Context(), sharedName, marker); err != nil {
		t.Fatalf("Prompt(%q) failed: %v", sharedName, err)
	}
	if got := h.listedPaneOfName(sharedName); got != wantRemotePane {
		t.Fatalf("route after live Prompt resolution = %q, want %q", got, wantRemotePane)
	}
	if got := remote.count("agent.prompt"); got != 1 {
		t.Fatalf("remote agent.prompt count = %d, want 1", got)
	}
	if got := local.count("agent.prompt"); got != 0 {
		t.Fatalf("local agent.prompt count = %d, want 0", got)
	}
}

type closeTrackConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeTrackConn) Close() error {
	c.closed.Store(true)
	if c.Conn != nil {
		return c.Conn.Close()
	}
	return nil
}

func TestStreamDialerRespectsContextAndClosesLateStream(t *testing.T) {
	entered := make(chan struct{}, maxNodeStreamOpens+2)
	release := make(chan struct{})
	var openCalls atomic.Int32
	var lateMu sync.Mutex
	var lateConns []*closeTrackConn

	dial := streamDialer(func() (net.Conn, error) {
		openCalls.Add(1)
		entered <- struct{}{}
		<-release
		c1, c2 := net.Pipe()
		t.Cleanup(func() {
			_ = c1.Close()
			_ = c2.Close()
		})
		late := &closeTrackConn{Conn: c1}
		lateMu.Lock()
		lateConns = append(lateConns, late)
		lateMu.Unlock()
		return late, nil
	}, nodeStreamHerdr)

	// Fill all maxNodeStreamOpens slots with timed-out opens, then confirm one
	// extra timed-out dial does not spawn another open call.
	for i := 0; i < maxNodeStreamOpens+1; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		start := time.Now()
		conn, err := dial(ctx)
		elapsed := time.Since(start)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || conn != nil {
			t.Fatalf("dial #%d = (%v, %v), want (nil, context.DeadlineExceeded)", i+1, conn, err)
		}
		if elapsed > 300*time.Millisecond {
			t.Fatalf("dial #%d did not return at ctx deadline: elapsed=%v", i+1, elapsed)
		}
	}
	for i := 0; i < maxNodeStreamOpens; i++ {
		<-entered
	}
	if got := openCalls.Load(); got != maxNodeStreamOpens {
		t.Fatalf("open calls = %d, want capped at %d", got, maxNodeStreamOpens)
	}
	close(release)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		lateMu.Lock()
		allClosed := len(lateConns) == maxNodeStreamOpens
		for _, c := range lateConns {
			if !c.closed.Load() {
				allClosed = false
				break
			}
		}
		lateMu.Unlock()
		if allClosed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("late streams opened after ctx cancellation were not all closed")
}

func TestRemoteSpawnStalledYamuxTunnelRespectsBudgetAndCapsProbes(t *testing.T) {
	const proj = "/remote/proj"
	clientConn, peerConn := net.Pipe()
	sess, err := yamux.Client(clientConn, nodeTunnelConfig())
	if err != nil {
		t.Fatal(err)
	}
	var closeOnce sync.Once
	closeTunnel := func() {
		closeOnce.Do(func() {
			_ = peerConn.Close()
			_ = sess.Close()
		})
	}
	t.Cleanup(closeTunnel)

	apiSrv := httptest.NewServer(remoteEnsureDirAPI(proj))
	t.Cleanup(apiSrv.Close)
	u, _ := url.Parse(apiSrv.URL)

	h := newHerdr("", "hub", t.TempDir())
	h.local.conn.dial = (&fakeHerdr{ws: map[string]string{}, panes: map[string]*fakePane{}}).dial
	m := &Machine{
		ID:     "mac",
		Name:   "mac",
		Online: true,
		snap:   &listSnap{},
		conn:   &herdrConn{dial: streamDialer(func() (net.Conn, error) { return sess.Open() }, nodeStreamHerdr)},
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host, r.RequestURI = u.Scheme, u.Host, ""
			return http.DefaultTransport.RoundTrip(r)
		})},
	}
	h.attach(m)
	t.Cleanup(func() { h.detach("mac", nil) })

	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.sup = sp

	type spawnOut struct {
		started <-chan error
		err     error
		elapsed time.Duration
	}
	runSpawn := func(name string) <-chan spawnOut {
		ch := make(chan spawnOut, 1)
		go func() {
			start := time.Now()
			_, started, err := sp.Spawn(SpawnSpec{
				Name:    name,
				Kind:    "claude",
				Machine: m.ID,
				Cwd:     proj,
				Task:    "verify stalled yamux tunnel budget",
			})
			var resultCh chan error
			if started != nil {
				resultCh = make(chan error, 1)
				go func() {
					resultCh <- <-started
				}()
			}
			ch <- spawnOut{started: resultCh, err: err, elapsed: time.Since(start)}
		}()
		return ch
	}

	// Fill both per-machine probe slots concurrently against the stalled yamux tunnel.
	ch1 := runSpawn("stalled-1")
	ch2 := runSpawn("stalled-2")

	// Wait until both probe slots are occupied by the in-flight yamux pre-checks.
	slotsFull := time.Now().Add(2 * time.Second)
	for time.Now().Before(slotsFull) {
		sp.mu.Lock()
		inFlight := len(sp.liveNameProbes[m.ID])
		sp.mu.Unlock()
		if inFlight == maxLiveTakenNameProbes {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// sp.mu must remain free while the remote pre-checks are waiting on yamux.
	lockOK := make(chan struct{})
	go func() {
		sp.mu.Lock()
		sp.mu.Unlock()
		close(lockOK)
	}()
	select {
	case <-lockOK:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("sp.mu was held while remote yamux pre-checks were stalled")
	}

	// While both slots are held by in-flight probes, a third concurrent spawn
	// must skip creating another stuck probe and degrade immediately.
	out3 := <-runSpawn("stalled-3")
	if out3.err != nil {
		t.Fatalf("spawn #3 setup error = %v, want nil", out3.err)
	}
	if out3.elapsed > 350*time.Millisecond {
		t.Fatalf("spawn #3 did not hit probe cap fast-path: elapsed=%v", out3.elapsed)
	}

	out1 := <-ch1
	out2 := <-ch2
	for idx, out := range []spawnOut{out1, out2} {
		if out.err != nil {
			t.Fatalf("spawn #%d setup error = %v, want nil", idx+1, out.err)
		}
		if out.elapsed > tickListWait+350*time.Millisecond {
			t.Fatalf("spawn #%d exceeded 3s budget: elapsed=%v", idx+1, out.elapsed)
		}
	}

	// Closing the stalled tunnel must unblock background probes and surface startup errors.
	closeTunnel()
	for idx, started := range []<-chan error{out1.started, out2.started, out3.started} {
		select {
		case err := <-started:
			if err == nil {
				t.Fatalf("spawn #%d unexpectedly succeeded on closed tunnel", idx+1)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("spawn #%d did not report failure after tunnel close", idx+1)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sp.mu.Lock()
		inFlight := len(sp.liveNameProbes[m.ID])
		sp.mu.Unlock()
		if inFlight == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("probe slots did not drain after closing stalled yamux tunnel")
}
