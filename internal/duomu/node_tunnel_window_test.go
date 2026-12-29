package duomu

import (
	"bytes"
	"io"
	"math/rand"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// yamuxDefaultWindow is what hubs and nodes used before nodeStreamWindow.
const yamuxDefaultWindow = 256 << 10

func windowPair(t *testing.T, hubWindow, nodeWindow uint32) (hub, node *yamux.Session) {
	t.Helper()
	a, b := net.Pipe()
	config := func(window uint32) *yamux.Config {
		cfg := nodeTunnelConfig()
		cfg.MaxStreamWindowSize = window
		return cfg
	}
	hub, err := yamux.Client(a, config(hubWindow))
	if err != nil {
		t.Fatal(err)
	}
	node, err = yamux.Server(b, config(nodeWindow))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(); node.Close() })
	return hub, node
}

// A hub and a node are updated one after the other, so their windows differ for a while.
func TestNodeTunnelWindowsMayDiffer(t *testing.T) {
	if got := nodeTunnelConfig().MaxStreamWindowSize; got != nodeStreamWindow {
		t.Fatalf("stream window = %d, want %d", got, nodeStreamWindow)
	}
	data := make([]byte, 5*nodeStreamWindow+123)
	rand.New(rand.NewSource(1)).Read(data)
	for _, c := range []struct {
		name      string
		hub, node uint32
	}{
		{"both new", nodeStreamWindow, nodeStreamWindow},
		{"new hub, old node", nodeStreamWindow, yamuxDefaultWindow},
		{"old hub, new node", yamuxDefaultWindow, nodeStreamWindow},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub, node := windowPair(t, c.hub, c.node)
			// The node sends back what it gets: both directions exceed both windows.
			go func() {
				st, err := node.Accept()
				if err != nil {
					return
				}
				defer st.Close()
				io.Copy(st, st)
			}()
			st, err := hub.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			st.SetDeadline(time.Now().Add(20 * time.Second))
			sent := make(chan error, 1)
			go func() { _, err := st.Write(data); sent <- err }()
			got := make([]byte, len(data))
			if _, err := io.ReadFull(st, got); err != nil {
				t.Fatal(err)
			}
			if err := <-sent; err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, data) {
				t.Fatal("the data changed on its way")
			}
		})
	}
}

// A reader that stops holds its sender back at one window and nobody else.
func TestStalledNodeStreamStopsAtItsWindow(t *testing.T) {
	hub, node := windowPair(t, nodeStreamWindow, nodeStreamWindow)
	stalled, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	if _, err := stalled.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	peer, err := node.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// The first window is yamux's; the reader's first read announces the rest.
	if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	go func() { peer.Write([]byte("y")) }()
	if _, err := io.ReadFull(stalled, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	peer.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	sent, err := peer.Write(make([]byte, 3*nodeStreamWindow))
	if err == nil || sent > nodeStreamWindow {
		t.Fatalf("sent %d bytes to a reader that stopped (%v), want at most %d", sent, err, nodeStreamWindow)
	}
	other, err := hub.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetDeadline(time.Now().Add(5 * time.Second))
	go func() {
		st, err := node.Accept()
		if err == nil {
			io.Copy(st, st)
		}
	}()
	if _, err := other.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(other, make([]byte, 4)); err != nil {
		t.Fatalf("a stalled stream held back another: %v", err)
	}
}
