package extproto

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func answerOf(text string) Frame {
	b, _ := json.Marshal(text)
	return Frame{ID: "h1", Result: b}
}

func TestCompressedOnlyWhenItPays(t *testing.T) {
	noise := make([]byte, 60<<10)
	rand.Read(noise)
	random, _ := json.Marshal(noise)
	long := answerOf(strings.Repeat("示例消息", 4000))
	request := long
	request.Method = "m"
	for name, f := range map[string]Frame{
		"short": answerOf("好"), "a picture": {ID: "h1", Result: random}, "request": request, "event": {Event: "e", Result: long.Result},
		"error": {ID: "h1", Error: Errorf(ErrInternal, "x")}, "too long": answerOf(strings.Repeat("a", gzipMost)),
	} {
		if got := f.Compressed(); got.ResultGzip != nil || !bytes.Equal(got.Result, f.Result) {
			t.Errorf("%s was compressed", name)
		}
	}
	z := long.Compressed()
	if z.Result != nil || len(z.ResultGzip) == 0 || len(z.ResultGzip) > len(long.Result)/10 {
		t.Fatalf("%d bytes became %d", len(long.Result), len(z.ResultGzip))
	}
	if back := z.expanded(); !bytes.Equal(back.Result, long.Result) || back.Error != nil || back.ResultGzip != nil {
		t.Fatal("it did not come back the same")
	}
}

// What the far side sends, through a real Peer: the call fails, and the
// connection goes on.
func TestPeerRefusesBadCompressedAnswers(t *testing.T) {
	pack := func(b []byte) []byte {
		var out bytes.Buffer
		z := gzip.NewWriter(&out)
		z.Write(b)
		z.Close()
		return out.Bytes()
	}
	good := pack([]byte(`"好"`))
	hub, node := net.Pipe()
	defer hub.Close()
	defer node.Close()
	bad := [][]byte{[]byte("not gzip"), good[:len(good)-6], pack(make([]byte, 40<<20)), good}
	go func() {
		dec := json.NewDecoder(node)
		for _, z := range bad {
			var f Frame
			if dec.Decode(&f) != nil {
				return
			}
			b, _ := json.Marshal(Frame{ID: f.ID, ResultGzip: z})
			node.Write(append(b, '\n'))
		}
		io.Copy(io.Discard, node)
	}()
	p := NewPeer(hub, hub, "h", nil, nil)
	go p.Serve(t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for i, want := range []string{"compressed answer", "compressed answer", "over 4 MB"} {
		var out string
		if err := p.Call(ctx, "m", nil, &out); err == nil || !strings.Contains(err.Error(), want) || out != "" {
			t.Fatalf("bad answer %d: %q, %v", i, out, err)
		}
	}
	var out string
	if err := p.Call(ctx, "m", nil, &out); err != nil || out != "好" {
		t.Fatalf("after them: %q, %v", out, err)
	}
}
