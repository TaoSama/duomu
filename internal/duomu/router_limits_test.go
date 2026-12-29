package duomu

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestRouterV2Quotas(t *testing.T) {
	sum := hashOf(routerFile{}, true)
	files := map[string]routerFile{}
	for i := 0; i < routerTotalLimit/routerBlobLimit; i++ {
		files[fmt.Sprintf("%d", i)] = routerFile{SHA: sum, Size: routerBlobLimit}
	}
	s := routerSnapshot{ID: "s", Dir: "dir", Files: files}
	routerCommitOK(t, validateRouterSnapshot(s))
	invalid := s
	invalid.Progress = routerXferProgress{ID: "previous", Through: "../secret"}
	if err := validateRouterSnapshot(invalid); err == nil {
		t.Fatal("accepted unsafe progress path")
	}
	one := routerFile{SHA: sum, Size: 1}
	if err := validateRouterResult(files, routerChanges{Put: map[string]routerFile{"extra": one}}); err == nil {
		t.Fatal("accepted merged tree above capacity")
	}
	files["extra"] = one
	if err := validateRouterSnapshot(s); err == nil {
		t.Fatal("accepted oversized manifest")
	}
	for _, plan := range []routerChanges{
		{Put: files},
		{Put: map[string]routerFile{"x": {SHA: sum, Size: routerBlobLimit + 1}}},
		{Put: map[string]routerFile{"x": one}, Del: []string{"x"}},
		{Del: make([]string, routerEntryLimit+1)},
		{Del: []string{"../x"}},
		{DelIfHash: map[string]string{"../x": sum}},
		{DelIfHash: map[string]string{"x": "not a hash"}},
		{Replace: map[string]routerFile{"x": one}},
	} {
		if _, _, err := prepareRouterParts(t.Context(), t.TempDir(), "push", plan); err == nil {
			t.Fatal("accepted invalid prepare")
		}
	}
}

func TestRouterV2MetadataLimit(t *testing.T) {
	var c routerChanges
	for _, text := range []string{"{}{}", "{} trailing", "{\"extra\":true}"} {
		if err := decodeRouterMetadata(strings.NewReader(text), &c); err == nil {
			t.Fatalf("accepted %q", text)
		}
	}
	body := io.MultiReader(strings.NewReader("{}"), bytes.NewReader(bytes.Repeat([]byte{' '}, routerMetadataLimit)))
	if err := decodeRouterMetadata(body, &c); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("accepted oversized suffix: %v", err)
	}
}

type routerCheckedReader struct {
	io.Reader
	check func()
}

func (r routerCheckedReader) Read(b []byte) (int, error) {
	r.check()
	return r.Reader.Read(b)
}

type routerCheckedWriter struct {
	*httptest.ResponseRecorder
	check func()
}

func (w routerCheckedWriter) Write(b []byte) (int, error) {
	w.check()
	return w.ResponseRecorder.Write(b)
}

func TestRouterV2NetworkLocksAndLazyParts(t *testing.T) {
	t.Setenv("DUOMU_HOME", t.TempDir())
	node := &Server{node: true}
	id := ""
	sum := hashOf(routerFile{Data: []byte("x")}, true)
	check := func() {
		t.Helper()
		for name, mu := range map[string]*sync.Mutex{"files": &node.routerFilesMu, "transfer": &node.routerTransfer.mu} {
			if !mu.TryLock() {
				t.Fatalf("%s lock held across network I/O", name)
			}
			mu.Unlock()
		}
	}
	request := func(method, action string, body io.Reader, want int) {
		t.Helper()
		r := httptest.NewRequest(method, routerV2Path+action, body)
		r.Header.Set(routerSessionHeader, id)
		r.Header.Set(xferHashHeader, sum)
		w := routerCheckedWriter{httptest.NewRecorder(), check}
		node.routerTransferRequest(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
		}
	}
	request(http.MethodGet, "manifest", nil, 200)
	id = node.routerTransfer.snapshot.ID
	c := routerChanges{Put: map[string]routerFile{"a": {Size: 1, SHA: sum}, "b": {SHA: hashOf(routerFile{}, true)}}}
	b, err := marshalRouterMetadata(c)
	routerCommitOK(t, err)
	request(http.MethodPost, "prepare", routerCheckedReader{bytes.NewReader(b), check}, 200)
	entries, err := os.ReadDir(node.routerTransfer.stage)
	routerCommitOK(t, err)
	if len(entries) != 0 {
		t.Fatal("prepare created partial files")
	}
	request(http.MethodPut, chunkRoute("a", 0), routerCheckedReader{strings.NewReader("x"), func() {
		check()
		request(http.MethodPost, "commit", nil, 409)
	}}, 200)
	request(http.MethodPost, "commit", nil, 200)
	routerCommitWant(t, nodeRouterDir()+"/a", "x")
	if st, err := os.Stat(nodeRouterDir() + "/b"); err != nil || st.Size() != 0 {
		t.Fatalf("missing empty file: %v", err)
	}
	request(http.MethodGet, "manifest", nil, 200)
	id = node.routerTransfer.snapshot.ID
	request(http.MethodGet, chunkRoute("a", 0), nil, 200)
}
