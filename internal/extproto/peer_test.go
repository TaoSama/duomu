package extproto

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

func pair(t *testing.T, hostH, progH Handler, onEv EventHandler) (*Peer, *Peer) {
	t.Helper()
	ar, aw := io.Pipe()
	br, bw := io.Pipe()
	host := NewPeer(br, aw, "h", hostH, nil)
	prog := NewPeer(ar, bw, "p", progH, onEv)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); aw.Close(); bw.Close() })
	go host.Serve(ctx)
	go prog.Serve(ctx)
	return host, prog
}

func TestCallBothWays(t *testing.T) {
	host, prog := pair(t,
		func(ctx context.Context, m string, p json.RawMessage) (any, error) {
			return map[string]string{"from": "host"}, nil
		},
		func(ctx context.Context, m string, p json.RawMessage) (any, error) {
			if m == "fail" {
				return nil, Errorf(ErrCannotSend, "no")
			}
			return map[string]string{"m": m}, nil
		}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var out map[string]string
	if err := host.Call(ctx, "ping", nil, &out); err != nil || out["m"] != "ping" {
		t.Fatalf("host→prog: %v %v", out, err)
	}
	if err := prog.Call(ctx, "x", nil, &out); err != nil || out["from"] != "host" {
		t.Fatalf("prog→host: %v %v", out, err)
	}
	if err := host.Call(ctx, "fail", nil, nil); !IsCode(err, ErrCannotSend) {
		t.Fatalf("want cannot_send, got %v", err)
	}
}

func TestEventsAndClose(t *testing.T) {
	got := make(chan string, 1)
	host, prog := pair(t, nil, nil, nil)
	_ = prog
	host2 := host
	// Events go to the handler of the side that receives them.
	ar, aw := io.Pipe()
	p := NewPeer(ar, io.Discard, "p", nil, func(e string, _ json.RawMessage) { got <- e })
	go p.Serve(context.Background())
	aw.Write([]byte("not json\n{\"event\":\"connector.changed\",\"params\":{}}\n"))
	select {
	case e := <-got:
		if e != EChanged {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("no event")
	}
	aw.Close()
	<-p.Done()
	if err := p.Call(context.Background(), "x", nil, nil); !IsCode(err, ErrClosed) {
		t.Fatalf("want closed, got %v", err)
	}
	_ = host2
}

func TestPeerCallWriteDeadlineOnStoppedPipe(t *testing.T) {
	// net.Pipe is unbuffered: when the remote end never reads, Write blocks
	// indefinitely unless Peer enforces ctx's write deadline.
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	p := NewPeer(hubConn, hubConn, "h", nil, nil)
	serveCtx, cancelServe := context.WithCancel(context.Background())
	t.Cleanup(cancelServe)
	go p.Serve(serveCtx)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	err := p.Call(ctx, "inbox.recent", map[string]string{"chat_id": "c1"}, nil)
	elapsed := time.Since(start)
	if !IsCode(err, ErrTimeout) {
		t.Fatalf("stalled net.Pipe Call err = %v, want ErrTimeout", err)
	}
	if elapsed > time.Second {
		t.Fatalf("stalled net.Pipe Call took %v, expected prompt ~120ms deadline abort", elapsed)
	}

	// Verify a concurrent Call waiting on the write lock also respects its ctx
	// deadline while another Call is blocked in Write on a fresh stalled pipe.
	hubConn2, extConn2 := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn2.Close()
		_ = extConn2.Close()
	})
	p2 := NewPeer(hubConn2, hubConn2, "h", nil, nil)
	go p2.Serve(serveCtx)

	ctx1, cancel1 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel1()
	done1 := make(chan error, 1)
	go func() {
		done1 <- p2.Call(ctx1, "slow1", nil, nil)
	}()
	time.Sleep(30 * time.Millisecond)

	start2 := time.Now()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel2()
	err2 := p2.Call(ctx2, "waiter2", nil, nil)
	elapsed2 := time.Since(start2)
	if !IsCode(err2, ErrTimeout) {
		t.Fatalf("concurrent waiter Call err = %v, want ErrTimeout", err2)
	}
	if elapsed2 > 300*time.Millisecond {
		t.Fatalf("concurrent waiter Call took %v, expected ~80ms abort", elapsed2)
	}
	if err1 := <-done1; !IsCode(err1, ErrTimeout) {
		t.Fatalf("first stalled Call err = %v, want ErrTimeout", err1)
	}
}

func TestPeerCallWriteDeadlineOnStalledYamux(t *testing.T) {
	// Reproduce yamux v0.1.2 ignoring stream-level SetWriteDeadline when the
	// underlying conn stops reading after accepting the 12-byte SYN header.
	clientPipe, serverPipe := net.Pipe()
	t.Cleanup(func() {
		_ = clientPipe.Close()
		_ = serverPipe.Close()
	})

	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	sess, err := yamux.Client(clientPipe, cfg)
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	// Read only the 12-byte yamux SYN header for the opened stream, then stop
	// reading completely so yamux's sendLoop stalls on the underlying net.Pipe.
	headerRead := make(chan error, 1)
	go func() {
		var hdr [12]byte
		_, rerr := io.ReadFull(serverPipe, hdr[:])
		headerRead <- rerr
	}()

	stream, err := sess.Open()
	if err != nil {
		t.Fatalf("sess.Open: %v", err)
	}
	if rerr := <-headerRead; rerr != nil {
		t.Fatalf("read yamux header: %v", rerr)
	}

	p := NewPeer(stream, stream, "h", nil, nil)
	serveCtx, cancelServe := context.WithCancel(context.Background())
	t.Cleanup(cancelServe)
	go p.Serve(serveCtx)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	err = p.Call(ctx, "connector.inbox.recent", map[string]string{"chat_id": "c1"}, nil)
	elapsed := time.Since(start)
	if !IsCode(err, ErrTimeout) {
		t.Fatalf("stalled yamux Call err = %v, want ErrTimeout", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("stalled yamux Call took %v, expected prompt ~250ms abort (must not wait 10s yamux timeout)", elapsed)
	}

	// Aborting the stalled write must close the yamux session and terminate
	// Peer.Serve promptly so neither writer nor reader goroutines leak.
	select {
	case <-sess.CloseChan():
	case <-time.After(1 * time.Second):
		t.Fatal("yamux session was not closed after write timeout abort")
	}
	select {
	case <-p.Done():
	case <-time.After(1 * time.Second):
		t.Fatal("Peer.Serve did not exit after yamux write timeout abort")
	}
}

func TestPeerCallAbortsOnYamuxConnectionWriteTimeout(t *testing.T) {
	client, remote := net.Pipe()
	t.Cleanup(func() { client.Close(); remote.Close() })
	if err := remote.SetReadDeadline(time.Now().Add(35 * time.Second)); err != nil {
		t.Fatal(err)
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	sess, err := yamux.Client(client, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sess.Close() })

	// Let Open send the SYN and the RPC send its data header and five body
	// bytes. Then stop reading while the underlying body write is blocked.
	read := make(chan error, 1)
	go func() {
		var syn [12]byte
		_, err := io.ReadFull(remote, syn[:])
		read <- err
	}()
	stream, err := sess.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	go func() {
		var prefix [12 + 5]byte
		_, err := io.ReadFull(remote, prefix[:])
		read <- err
	}()

	peer := NewPeer(stream, stream, "h", nil, nil)
	go peer.Serve(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err = peer.Call(ctx, "connector.inbox.recent", map[string]string{"chat_id": "test-chat"}, nil)
	if prefixErr := <-read; prefixErr != nil {
		t.Fatalf("reading the frame prefix: %v", prefixErr)
	}
	if !IsCode(err, ErrClosed) || !strings.Contains(err.Error(), yamux.ErrConnectionWriteTimeout.Error()) || ctx.Err() != nil {
		t.Fatalf("Call = %v, context = %v, want transport timeout before RPC deadline", err, ctx.Err())
	}
	var late [1]byte
	if n, err := remote.Read(late[:]); n != 0 || err != io.EOF {
		t.Fatalf("resumed read = %d bytes, %v, want EOF without late frame bytes", n, err)
	}
	if !sess.IsClosed() {
		t.Fatal("session stayed open after transport timeout")
	}
	select {
	case <-peer.Done():
	case <-time.After(time.Second):
		t.Fatal("Peer.Serve did not exit after closing the session")
	}
}

func TestPeerCallClassifiesYamuxStreamTimeout(t *testing.T) {
	for _, cancelable := range []bool{false, true} {
		ctx := context.Background()
		if cancelable {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
		}
		p := NewPeer(strings.NewReader(""), yamuxTimeoutWriter{}, "h", nil, nil)
		err := p.Call(ctx, "connector.inbox.recent", nil, nil)
		if !IsCode(err, ErrTimeout) || ctx.Err() != nil {
			t.Fatalf("cancelable=%v: Call = %v, context = %v, want ErrTimeout from yamux", cancelable, err, ctx.Err())
		}
	}
}

type yamuxTimeoutWriter struct{}

func (yamuxTimeoutWriter) Write([]byte) (int, error) { return 0, yamux.ErrTimeout }
