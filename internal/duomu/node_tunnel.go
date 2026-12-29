package duomu

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// The hub and node use these values on the wire.
const (
	nodeConnectPath      = "/api/node/connect"
	nodeUpgradeProtocol  = "collie-node"
	nodeWebSocketUpgrade = "websocket"
	nodeUpgradeRequired  = "upgrade required"
	nodeStreamHerdr      = "herdr"
	nodeStreamHTTP       = "http"
	nodeStreamExt        = "ext"
	// nodeRealHomeHeader carries filepath.EvalSymlinks(HOME) so the hub can
	// compare persisted logical cwds with kernel-reported physical cwds.
	nodeRealHomeHeader = "X-Duomu-Real-Home"
)

func nodeWebSocketAccept(key string) string {
	const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	sum := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func hasConnectionUpgrade(header http.Header) bool {
	for _, value := range header.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// nodeStreamWindow is how much one tunnel stream may have on its way or
// unread. A stream gets at most one window per round trip: yamux's 256 KB
// is 0.8 MB/s at 300 ms. Each end announces its own, so they may differ.
// A larger one takes more memory per stalled stream and delays small requests
// on slow links (docs/pitfall/node-tunnel.md).
const nodeStreamWindow = 512 << 10

func nodeTunnelConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.MaxStreamWindowSize = nodeStreamWindow
	return cfg
}

const maxNodeStreamOpens = 4

// abortStreamWrite interrupts an in-flight stream header write on cancellation.
// yamux v0.1.2 cannot cancel one stream's write once sendLoop blocks on the
// underlying tunnel conn, so closing the stalled session aborts the write
// immediately and lets the node reconnect.
func abortStreamWrite(c net.Conn) {
	if c == nil {
		return
	}
	_ = c.SetWriteDeadline(time.Unix(1, 0))
	if ys, ok := c.(*yamux.Stream); ok {
		if sess := ys.Session(); sess != nil {
			_ = sess.Close()
			return
		}
	}
	_ = c.Close()
}

// streamDialer opens a fresh multiplexed stream for one purpose on a node.
// When ctx can be cancelled, opening and writing the stream-kind header share
// ctx's budget, unexited opens are bounded, and cancelled streams are aborted
// so late headers are never delivered after cancellation.
func streamDialer(open func() (net.Conn, error), kind string) func(ctx context.Context) (net.Conn, error) {
	header := []byte(kind + "\n")
	sem := make(chan struct{}, maxNodeStreamOpens)
	return func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if ctx.Done() == nil {
			defer func() { <-sem }()
			c, err := open()
			if err != nil {
				return nil, err
			}
			if _, err := c.Write(header); err != nil {
				abortStreamWrite(c)
				return nil, err
			}
			return c, nil
		}
		type result struct {
			c   net.Conn
			err error
		}
		var (
			activeMu   sync.Mutex
			activeConn net.Conn
			cancelled  bool
			semOnce    sync.Once
		)
		releaseSem := func() {
			semOnce.Do(func() { <-sem })
		}
		ch := make(chan result)
		go func() {
			defer releaseSem()
			c, err := open()
			if err != nil {
				releaseSem()
				select {
				case ch <- result{err: err}:
				case <-ctx.Done():
				}
				return
			}
			activeMu.Lock()
			if cancelled || ctx.Err() != nil {
				activeMu.Unlock()
				_ = c.Close()
				return
			}
			activeConn = c
			activeMu.Unlock()

			if dl, ok := ctx.Deadline(); ok {
				_ = c.SetWriteDeadline(dl)
			}
			_, werr := c.Write(header)

			if werr != nil || ctx.Err() != nil {
				abortStreamWrite(c)
				activeMu.Lock()
				activeConn = nil
				activeMu.Unlock()
				releaseSem()
				if werr == nil {
					werr = ctx.Err()
				}
				select {
				case ch <- result{err: werr}:
				case <-ctx.Done():
				}
				return
			}

			activeMu.Lock()
			stillOwned := !cancelled && activeConn == c
			activeConn = nil
			activeMu.Unlock()

			if !stillOwned {
				releaseSem()
				select {
				case ch <- result{err: ctx.Err()}:
				case <-ctx.Done():
				}
				return
			}
			if _, ok := ctx.Deadline(); ok {
				_ = c.SetWriteDeadline(time.Time{})
			}
			releaseSem()
			select {
			case ch <- result{c: c}:
			case <-ctx.Done():
				_ = c.Close()
			}
		}()
		select {
		case r := <-ch:
			return r.c, r.err
		case <-ctx.Done():
			activeMu.Lock()
			cancelled = true
			c := activeConn
			activeConn = nil
			activeMu.Unlock()
			if c != nil {
				abortStreamWrite(c)
			}
			return nil, ctx.Err()
		}
	}
}
