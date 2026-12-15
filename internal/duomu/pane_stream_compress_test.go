package duomu

import (
	"bufio"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPaneChatGzipFlushesBeforeStreamCloses(t *testing.T) {
	assertGzipSSEFlush(t, "/api/panes/w1:p1/chat")
}

func TestStateGzipFlushesBeforeStreamCloses(t *testing.T) {
	assertGzipSSEFlush(t, "/api/events")
}

func assertGzipSSEFlush(t *testing.T, path string) {
	t.Helper()
	payload := []byte(strings.Repeat("first message ", 10000))
	release := make(chan struct{})
	server := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream, ok := newSSE(w)
		if !ok {
			t.Error("SSE response unsupported")
			return
		}
		if err := stream.send("patch", payload); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})))
	defer server.Close()
	defer close(release)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("SSE response did not negotiate gzip: %s", response.Header.Get("Content-Encoding"))
	}
	if got := response.Header.Get("Cache-Control"); !strings.Contains(got, "no-transform") {
		t.Fatalf("SSE response permits proxy transformation: %s", got)
	}
	compressed, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	expect := "event: patch\ndata: " + string(payload) + "\n\n"
	got := make([]byte, len(expect))
	if _, err := io.ReadFull(bufio.NewReader(compressed), got); err != nil || string(got) != expect {
		t.Fatalf("live compressed frame was incomplete: %v", err)
	}
}
