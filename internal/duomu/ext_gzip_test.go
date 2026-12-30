package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type countingConn struct {
	net.Conn
	read atomic.Int64
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.read.Add(int64(n))
	return n, err
}

// A long answer crosses the tunnel compressed only when both ends know how;
// with an older one on either side it arrives as it always did.
func TestExtAnswersCompressedBetweenNewEndsOnly(t *testing.T) {
	const text = "示例消息，内容是虚构的。"
	home := t.TempDir()
	man := &ExtManifest{ID: "long-answer", Name: "Long Answer", Version: "0.0.1", Local: true}
	man.Runtime.Command = json.RawMessage(`"bin/run.sh"`)
	script := filepath.Join(extPackageDir(home, man), "bin", "run.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(`#!/bin/sh
exec python3 -c '
import json, sys
for line in sys.stdin:
    f = json.loads(line)
    if not f.get("id"): continue
    r = {"protocol": 1, "extension": {"id": "long-answer", "version": "0.0.1"}}
    if f["method"] in ("long", "connector.inbox.media"): r = "`+text+`" * 2000
    print(json.dumps({"id": f["id"], "result": r}), flush=True)
'
`), 0o755); err != nil {
		t.Fatal(err)
	}
	ps := &extProcs{byID: map[string]*extProc{}}
	t.Cleanup(func() {
		ps.mu.Lock()
		p := ps.byID[man.ID]
		ps.mu.Unlock()
		if p != nil {
			ps.remove(p)
			p.shutdown()
		}
	})
	want := strings.Repeat(text, 2000)
	ask := func(newHub, newNode bool, method string) int64 {
		t.Helper()
		hubConn, nodeConn := net.Pipe()
		defer hubConn.Close()
		hdr, _ := json.Marshal(extStartHeader{ID: man.ID, Manifest: man, HostVersion: "test", Gzip: newHub})
		if !newNode { // it does not know the field
			hdr = bytes.Replace(hdr, []byte(`"gzip":true`), []byte(`"unknown":true`), 1)
		}
		go ps.serve(nodeConn, home)
		counted := &countingConn{Conn: hubConn}
		if _, err := hubConn.Write(append(hdr, '\n')); err != nil {
			t.Fatal(err)
		}
		peer := extproto.NewPeer(bufio.NewReader(counted), hubConn, "h", nil, nil)
		go peer.Serve(t.Context())
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		for {
			before := counted.read.Load()
			var got string
			err := peer.Call(ctx, method, nil, &got)
			if extproto.IsCode(err, extproto.ErrNotRunning) { // still starting
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if err != nil || got != want {
				t.Fatalf("new hub %v, new node %v: %d characters, %v", newHub, newNode, len(got), err)
			}
			return counted.read.Load() - before
		}
	}
	whole := ask(false, true, "long")
	if n := ask(true, false, "long"); n < whole*9/10 {
		t.Errorf("an old node sent %d of %d bytes", n, whole)
	}
	if n := ask(true, true, "long"); n > whole/10 {
		t.Errorf("between new ends %d of %d bytes", n, whole)
	}
	// Pictures and files are compressed already.
	if n := ask(true, true, extproto.MInboxMedia); n < whole*9/10 {
		t.Errorf("a file went through the compressor: %d of %d bytes", n, whole)
	}
	if whole < int64(len(want)) {
		t.Errorf("an old hub got %d bytes for %d", whole, len(want))
	}
}

func TestExtGzipDoesNotRestartTheProgram(t *testing.T) {
	h := extStartHeader{ID: "a", HostVersion: "1"}
	with := h
	with.Gzip = true
	if extKey(h) != extKey(with) {
		t.Fatal("a hub that reads compressed answers would restart the extension")
	}
}
