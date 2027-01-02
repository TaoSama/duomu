package duomu

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func TestSuperStateEvictsRenamedLocalRouteSoPromptResolvesRemote(t *testing.T) {
	const (
		sharedName = "shared-task"
		localProj  = "/local/proj"
		remoteProj = "/remote/proj"
		marker     = "renamed-local-evict-marker-4821"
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
		name:   "other-task",
		kind:   "claude",
		cwd:    remoteProj,
		status: "idle",
		screen: workerIdleScreen("claude"),
		sim:    true,
	}

	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)
	h.local.conn.dial = local.dial

	// Full live list binds shared-task to local:p1 initially.
	if _, err := h.Agents(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := h.listedPaneOfName(sharedName); got != "local:p1" {
		t.Fatalf("initial route = %q, want local:p1", got)
	}

	// Rename local pane away and move shared-task onto remote pane, then populate
	// the remote watch snapshot so superState executes a mixed partialLive pass.
	local.mu.Lock()
	local.panes["local:p1"].name = "renamed-local"
	local.mu.Unlock()
	remote.mu.Lock()
	remote.panes["remote:p1"].name = sharedName
	remote.mu.Unlock()
	seedRemoteWatchCache(t, m)

	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.setSuper(sp)

	_ = s.superState(t.Context())

	if got := h.listedPaneOfName(sharedName); got != "" {
		t.Fatalf("stale local h.names route survived mixed superState: %q", got)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, "", localProj}); got != "" {
		t.Fatalf("stale local h.located route = %q, want empty", got)
	}
	if got := h.listedPaneAt(agentLocation{sharedName, m.ID, remoteProj}); got != "" {
		t.Fatalf("cached remote watch frame populated h.located = %q, want empty", got)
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

func TestStreamDialerAbortsStalledHeaderWriteWithoutDeliveringHeader(t *testing.T) {
	t.Run("real yamux peer reads only SYN then stops; timeout aborts without delivering header", func(t *testing.T) {
		clientConn, peerConn := net.Pipe()
		t.Cleanup(func() {
			_ = peerConn.Close()
			_ = clientConn.Close()
		})
		sess, err := yamux.Client(clientConn, nodeTunnelConfig())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sess.Close() })

		synRead := make(chan struct{})
		resumeRead := make(chan struct{})
		restCh := make(chan []byte, 1)
		go func() {
			syn := make([]byte, 12)
			_, _ = io.ReadFull(peerConn, syn)
			close(synRead)
			<-resumeRead
			rest, _ := io.ReadAll(peerConn)
			restCh <- rest
		}()

		dial := streamDialer(func() (net.Conn, error) { return sess.Open() }, nodeStreamHerdr)
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()

		start := time.Now()
		conn, err := dial(ctx)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) || conn != nil {
			t.Fatalf("dial = (%v, %v), want (nil, context.DeadlineExceeded)", conn, err)
		}
		if elapsed > 600*time.Millisecond {
			t.Fatalf("dial exceeded timeout budget: elapsed=%v", elapsed)
		}
		<-synRead
		close(resumeRead)

		select {
		case rest := <-restCh:
			if bytes.Contains(rest, []byte(nodeStreamHerdr+"\n")) {
				t.Fatalf("peer received stream header after cancellation: %q", rest)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("peer read did not observe aborted session EOF")
		}
		if !sess.IsClosed() {
			t.Fatal("stalled yamux session was not closed on cancelled header write")
		}
	})

	t.Run("WithCancel without deadline aborts blocked header write without waiting for peer", func(t *testing.T) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() {
			_ = c1.Close()
			_ = c2.Close()
		})
		tracked := &closeTrackConn{Conn: c1}
		opened := make(chan struct{})
		dial := streamDialer(func() (net.Conn, error) {
			close(opened)
			return tracked, nil
		}, nodeStreamHerdr)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := dial(ctx)
			done <- err
		}()
		<-opened
		time.Sleep(20 * time.Millisecond)
		cancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("dial err = %v, want context.Canceled", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("dial did not return promptly after cancel")
		}

		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && !tracked.closed.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		if !tracked.closed.Load() {
			t.Fatal("blocked header write stream was not closed after cancel")
		}
		got, _ := io.ReadAll(c2)
		if len(got) != 0 {
			t.Fatalf("peer read %q after cancelled header write, want empty", got)
		}
	})

	t.Run("WithCancel during blocked open closes late stream without writing header", func(t *testing.T) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() {
			_ = c1.Close()
			_ = c2.Close()
		})
		tracked := &closeTrackConn{Conn: c1}
		entered := make(chan struct{})
		release := make(chan struct{})
		dial := streamDialer(func() (net.Conn, error) {
			close(entered)
			<-release
			return tracked, nil
		}, nodeStreamHerdr)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := dial(ctx)
			done <- err
		}()
		<-entered
		cancel()

		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("dial err = %v, want context.Canceled", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("dial did not return promptly after cancel")
		}
		close(release)

		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) && !tracked.closed.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		if !tracked.closed.Load() {
			t.Fatal("late stream opened after cancel was not closed")
		}
		got, _ := io.ReadAll(c2)
		if len(got) != 0 {
			t.Fatalf("peer read %q from late stream, want empty", got)
		}
	})
}

func TestStreamDialerHeaderWriteTimeoutAbortsAndReleasesSlots(t *testing.T) {
	t.Run("single stream write timeout before cancel aborts yamux without delivering header", func(t *testing.T) {
		clientConn, peerConn := net.Pipe()
		t.Cleanup(func() {
			_ = peerConn.Close()
			_ = clientConn.Close()
		})
		cfg := nodeTunnelConfig()
		cfg.ConnectionWriteTimeout = 150 * time.Millisecond
		sess, err := yamux.Client(clientConn, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sess.Close() })

		synRead := make(chan struct{})
		resumeRead := make(chan struct{})
		restCh := make(chan []byte, 1)
		go func() {
			syn := make([]byte, 12)
			_, _ = io.ReadFull(peerConn, syn)
			close(synRead)
			<-resumeRead
			rest, _ := io.ReadAll(peerConn)
			restCh <- rest
		}()

		dial := streamDialer(func() (net.Conn, error) { return sess.Open() }, nodeStreamHerdr)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := dial(ctx)
			done <- err
		}()
		<-synRead
		time.Sleep(250 * time.Millisecond)
		cancel()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("dial unexpectedly succeeded on stalled tunnel")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("dial did not return after write timeout and cancel")
		}
		if !sess.IsClosed() {
			t.Fatal("yamux session stayed open after header write timeout")
		}
		close(resumeRead)
		select {
		case rest := <-restCh:
			if bytes.Contains(rest, []byte(nodeStreamHerdr+"\n")) {
				t.Fatalf("peer received late header after write timeout: %q", rest)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("peer read did not finish after session abort")
		}
	})

	t.Run("four streams past the write timeout abort and free slots for 5th dial", func(t *testing.T) {
		clientConn, peerConn := net.Pipe()
		t.Cleanup(func() {
			_ = peerConn.Close()
			_ = clientConn.Close()
		})
		cfg := nodeTunnelConfig()
		if cfg.ConnectionWriteTimeout != 10*time.Second {
			t.Errorf("a write to a node may take %v, want 10s", cfg.ConnectionWriteTimeout)
		}
		cfg.ConnectionWriteTimeout = time.Second
		sess, err := yamux.Client(clientConn, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sess.Close() })

		allSynRead := make(chan struct{})
		resumeRead := make(chan struct{})
		restCh := make(chan []byte, 1)
		go func() {
			syns := make([]byte, maxNodeStreamOpens*12)
			_, _ = io.ReadFull(peerConn, syns)
			close(allSynRead)
			<-resumeRead
			rest, _ := io.ReadAll(peerConn)
			restCh <- rest
		}()

		var openCalls atomic.Int32
		allOpened := make(chan struct{})
		var openWG sync.WaitGroup
		openWG.Add(maxNodeStreamOpens)
		go func() {
			openWG.Wait()
			close(allOpened)
		}()

		dial := streamDialer(func() (net.Conn, error) {
			n := openCalls.Add(1)
			c, err := sess.Open()
			if n <= maxNodeStreamOpens {
				openWG.Done()
				// Hold until all 4 streams have finished opening so all 4 enter header write together.
				<-allOpened
			}
			return c, err
		}, nodeStreamHerdr)

		cancels := make([]context.CancelFunc, maxNodeStreamOpens)
		errs := make(chan error, maxNodeStreamOpens)
		for i := 0; i < maxNodeStreamOpens; i++ {
			ctx, cancel := context.WithCancel(t.Context())
			cancels[i] = cancel
			go func() {
				_, derr := dial(ctx)
				errs <- derr
			}()
		}
		<-allSynRead

		// Wait past the write timeout, then cancel all 4.
		cancelTimer := time.AfterFunc(1500*time.Millisecond, func() {
			for _, cancel := range cancels {
				cancel()
			}
		})
		defer cancelTimer.Stop()

		for i := 0; i < maxNodeStreamOpens; i++ {
			select {
			case err := <-errs:
				if err == nil {
					t.Fatalf("dial #%d unexpectedly succeeded on stalled tunnel", i+1)
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("dial #%d did not return after yamux write timeout", i+1)
			}
		}
		for _, cancel := range cancels {
			cancel()
		}

		// A 5th dial must acquire a freed slot and enter open() immediately.
		ctx5, cancel5 := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel5()
		_, err5 := dial(ctx5)
		if err5 == nil {
			t.Fatal("5th dial unexpectedly succeeded on aborted session")
		}
		if got := openCalls.Load(); got != maxNodeStreamOpens+1 {
			t.Fatalf("open calls after 5th dial = %d, want %d (slots leaked; err5=%v)", got, maxNodeStreamOpens+1, err5)
		}
		if !sess.IsClosed() {
			t.Fatal("yamux session stayed open after four-stream write timeout")
		}
		close(resumeRead)
		select {
		case rest := <-restCh:
			if bytes.Contains(rest, []byte(nodeStreamHerdr+"\n")) {
				t.Fatalf("peer received late header(s) after four-stream write timeout: %q", rest)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("peer read did not finish after session abort")
		}
	})
}

func TestLiveTakenNamesNeverDropsSuccessfulReplyUnderLoad(t *testing.T) {
	remote := newFakeHerdr(t)
	remote.add("wH", "mine", "occupied", "claude", "/remote/proj")
	h, m := remoteNode(t, remote, http.NotFoundHandler(), true)

	s := &Server{herdr: h, home: t.TempDir()}
	sp, err := openTestSuper(t, s, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.setSuper(sp)

	const iterations = 1500
	for i := 0; i < iterations; i++ {
		taken := sp.liveTakenNames(m.ID)
		if !taken["occupied"] {
			t.Fatalf("iteration %d/%d dropped successful occupied reply: got %v", i+1, iterations, taken)
		}
		// Wait for the probe goroutine's deferred slot release before next call.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			sp.mu.Lock()
			inFlight := len(sp.liveNameProbes[m.ID])
			sp.mu.Unlock()
			if inFlight == 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
}
