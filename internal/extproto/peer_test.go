package extproto

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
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
	// deadline while another Call is blocked in Write.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel1()
	done1 := make(chan error, 1)
	go func() {
		done1 <- p.Call(ctx1, "slow1", nil, nil)
	}()
	time.Sleep(30 * time.Millisecond)

	start2 := time.Now()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel2()
	err2 := p.Call(ctx2, "waiter2", nil, nil)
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
