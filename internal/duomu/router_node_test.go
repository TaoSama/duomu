package duomu

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutRouterFilesLargeBatch(t *testing.T) {
	t.Setenv("DUOMU_HOME", t.TempDir())
	data := bytes.Repeat([]byte("x"), 768<<10)
	changes := routerChanges{Put: map[string]routerFile{
		"memory/a.md": {Data: data},
		"memory/b.md": {Data: data},
	}}
	body, err := json.Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/router/files", bytes.NewReader(body))
	w := httptest.NewRecorder()
	(&Server{node: true}).putRouterFiles(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%d-byte batch: %d %s", len(body), w.Code, w.Body)
	}
	for name := range changes.Put {
		got, err := os.ReadFile(filepath.Join(nodeRouterDir(), name))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%s: got %d bytes, err=%v", name, len(got), err)
		}
	}
}

func TestPutRouterFilesBodyLimit(t *testing.T) {
	t.Setenv("DUOMU_HOME", t.TempDir())
	const limit = 100 << 20
	padding := strings.Repeat(" ", 1<<20)
	for _, tc := range []struct {
		name  string
		size  int64
		known bool
		want  int
	}{
		{"at limit", limit, false, http.StatusOK},
		{"known length", limit + 1, true, http.StatusRequestEntityTooLarge},
		{"unknown length", limit + 1, false, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Stream valid JSON with trailing whitespace without allocating a 100 MiB buffer.
			parts := []io.Reader{strings.NewReader("{}")}
			for n := int64(2); n < tc.size; n += int64(len(padding)) {
				parts = append(parts, strings.NewReader(padding))
			}
			r := httptest.NewRequest(http.MethodPost, "/api/router/files", io.LimitReader(io.MultiReader(parts...), tc.size))
			if tc.known {
				r.ContentLength = tc.size
			}
			w := httptest.NewRecorder()
			(&Server{node: true}).putRouterFiles(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body, tc.want)
			}
			if tc.want == http.StatusRequestEntityTooLarge {
				msg := w.Body.String()
				if !strings.Contains(msg, "exceeds 100 MiB") || strings.Contains(msg, "invalid JSON body") {
					t.Fatalf("unexpected error: %s", msg)
				}
			}
		})
	}
}
