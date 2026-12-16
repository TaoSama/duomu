package duomu

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	buf     syncBuffer
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.release
	return b.buf.Write(p)
}

func TestExtProcAsyncHubSendDoesNotBlockPing(t *testing.T) {
	bw := &blockingWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	var progBuf syncBuffer
	prog := &lineWriter{w: &progBuf}
	hub := &lineWriter{
		w:    bw,
		send: make(chan extHubSend, 2),
		stop: make(chan struct{}),
	}
	defer close(hub.stop)

	pingCh := make(chan extproto.Frame, 1)
	p := &extProc{
		id:       "larkx",
		hub:      hub,
		prog:     prog,
		inflight: map[string]struct{}{},
		own:      map[string]chan extproto.Frame{"$1": pingCh},
	}
	go p.drainHubSend(hub)

	// First program->hub frame enters the blocked WAN writer.
	done := make(chan struct{})
	go func() {
		p.fromProgram(prog, extproto.Frame{ID: "p1", Method: extproto.MChannelReceive, Params: json.RawMessage(`{}`)})
		// A ping response arriving immediately after must not be blocked behind WAN writes.
		p.fromProgram(prog, extproto.Frame{ID: "$1", Result: json.RawMessage(`{}`)})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(bw.release)
		t.Fatal("fromProgram blocked on slow hub writer")
	}
	select {
	case got := <-pingCh:
		if got.ID != "$1" {
			t.Fatalf("ping reply = %+v, want id=$1", got)
		}
	case <-time.After(time.Second):
		close(bw.release)
		t.Fatal("ping response did not arrive while hub writer was blocked")
	}

	// Wait until p1 is actually stuck inside bw.Write, then fill the bounded queue
	// (cap=2) and verify overflow fails fast with hub_unavailable instead of blocking.
	<-bw.started
	p.fromProgram(prog, extproto.Frame{ID: "p2", Method: extproto.MChannelReceive, Params: json.RawMessage(`{}`)})
	p.fromProgram(prog, extproto.Frame{ID: "p3", Method: extproto.MChannelReceive, Params: json.RawMessage(`{}`)})
	p.fromProgram(prog, extproto.Frame{ID: "p4", Method: extproto.MChannelReceive, Params: json.RawMessage(`{}`)})

	var overflow extproto.Frame
	if err := json.Unmarshal([]byte(strings.TrimSpace(progBuf.String())), &overflow); err != nil {
		close(bw.release)
		t.Fatalf("unmarshal overflow error %q: %v", progBuf.String(), err)
	}
	if overflow.ID != "p4" || overflow.Error == nil || overflow.Error.Code != extproto.ErrHubUnavailable {
		close(bw.release)
		t.Fatalf("overflow reply = %+v, want hub_unavailable for p4", overflow)
	}

	close(bw.release)
	waitFor(t, "blocked frames flushed after release", func() bool {
		return strings.Contains(bw.buf.String(), `"p3"`)
	})
}

func TestExtProcAbortsOnStdoutScannerError(t *testing.T) {
	home := t.TempDir()
	man := &ExtManifest{
		ID:      "oversize-stdout",
		Name:    "Oversize Stdout",
		Version: "0.0.1",
		Local:   true,
	}
	man.Runtime.Command = json.RawMessage(`"bin/run.sh"`)
	pkgDir := extPackageDir(home, man)
	scriptPath := filepath.Join(pkgDir, "bin", "run.sh")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Answer initialize, then emit a line larger than stdoutMaxFrame (1024 bytes)
	// and stay alive until stopped so the test proves once() aborts on sc.Err()
	// instead of hanging until ping_timeout.
	script := `#!/bin/sh
IFS= read -r line
printf '{"id":"$1","result":{"protocol":1,"extension":{"id":"oversize-stdout","version":"0.0.1"}}}\n'
python3 -c 'import sys, time; sys.stdout.write("{\"event\":\"big\",\"data\":\"" + "a"*4096 + "\"}\n"); sys.stdout.flush(); time.sleep(30)'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	p := &extProc{
		home:           home,
		id:             man.ID,
		hdr:            extStartHeader{ID: man.ID, Manifest: man, HostVersion: "test"},
		inflight:       map[string]struct{}{},
		own:            map[string]chan extproto.Frame{},
		quit:           make(chan struct{}),
		done:           make(chan struct{}),
		stdoutMaxFrame: 1024,
	}

	type result struct {
		snap *extCrashSnapshot
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		snap, err := p.once()
		ch <- result{snap: snap, err: err}
	}()

	select {
	case res := <-ch:
		if !errors.Is(res.err, bufio.ErrTooLong) {
			t.Fatalf("once() err = %v, want bufio.ErrTooLong", res.err)
		}
		if res.snap == nil || res.snap.ErrorCategory != "stdout_error" || res.snap.StopReason != "stdout_error" {
			t.Fatalf("crash snapshot = %+v, want ErrorCategory=stdout_error", res.snap)
		}
		if res.snap.SuspectedOOM {
			t.Fatalf("stdout_error must not be misclassified as SuspectedOOM: %+v", res.snap)
		}
	case <-time.After(15 * time.Second):
		p.stopOnce.Do(func() { close(p.quit) })
		t.Fatal("once() did not abort promptly on bufio.ErrTooLong")
	}
}

var _ io.Writer = (*blockingWriter)(nil)
