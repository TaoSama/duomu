package duomu

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

func TestDiskScanGzipRelayFlushesProgressAndPreservesReport(t *testing.T) {
	if diskScanLimit != 120*time.Second || diskScanTick != 750*time.Millisecond {
		t.Fatalf("scan limit = %s, sample interval = %s", diskScanLimit, diskScanTick)
	}
	progress := diskReport{Total: 1000, Elapsed: (119 * time.Second).Milliseconds()}
	report := diskReport{Total: progress.Total, Elapsed: diskScanLimit.Milliseconds(), TimedOut: true, Groups: []diskGroup{{Category: "personal"}}}
	for i := range diskMapEntries {
		path := fmt.Sprintf("/home/person/long-directory-name/project-%04d/source.go", i)
		report.Groups[0].Children = append(report.Groups[0].Children, diskEntry{Path: path, Bytes: 10})
	}
	want, err := json.Marshal(diskScanFrame{Report: &report})
	if err != nil {
		t.Fatal(err)
	}
	finish := make(chan struct{})
	node := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send, err := machineReportFrames(w)
		if err != nil {
			t.Error(err)
			return
		}
		if err := send(diskScanFrame{Progress: &progress}); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-finish:
		}
		if err := send(diskScanFrame{Report: &report}); err != nil {
			t.Error(err)
		}
	})))
	defer node.Close()

	machine := &Machine{client: &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if remaining := time.Until(deadline); !ok || remaining <= diskScanLimit || remaining > diskScanLimit+diskNodeGrace {
			t.Errorf("node request deadline leaves %s, want the full scan plus transport time", remaining)
		}
		r.URL.Host = strings.TrimPrefix(node.URL, "http://")
		res, err := node.Client().Transport.RoundTrip(r)
		if err == nil && !res.Uncompressed {
			t.Error("node response did not use negotiated gzip")
		}
		return res, err
	})}}
	saved := make(chan diskReport, 1)
	hub := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(&Server{}).relayDiskScan(w, r, machine, func(value diskReport) error {
			saved <- value
			return nil
		})
	})))
	defer hub.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, hub.URL+diskScanPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	client := hub.Client()
	client.Timeout = 5 * time.Second
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Encoding") != "gzip" || res.Header.Get("Content-Type") != machineReportContentType {
		t.Fatalf("unexpected scan headers: %v", res.Header)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store, no-transform" {
		t.Fatalf("scan Cache-Control = %q", got)
	}
	compressed := &bytes.Buffer{}
	zr, err := gzip.NewReader(io.TeeReader(res.Body, compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	decoder := json.NewDecoder(zr)
	var first diskScanFrame
	if err := decoder.Decode(&first); err != nil || first.Progress == nil || first.Progress.Total != progress.Total || first.Progress.Elapsed != progress.Elapsed {
		t.Fatalf("progress must arrive before the scan completes: %+v, %v", first, err)
	}
	close(finish)
	var final json.RawMessage
	if err := decoder.Decode(&final); err != nil || !bytes.Equal(final, want) {
		t.Fatalf("terminal report differs from the complete node snapshot: %v", err)
	}
	if got := <-saved; len(got.Groups[0].Children) != diskMapEntries {
		t.Fatalf("saved report has %d entries, want %d", len(got.Groups[0].Children), diskMapEntries)
	}
	if _, err := io.Copy(io.Discard, zr); err != nil {
		t.Fatal(err)
	}
	if compressed.Len() >= len(want)/2 {
		t.Fatalf("compressed stream is %d bytes for a %d byte terminal frame", compressed.Len(), len(want))
	}
}

func TestDiskScanCompressionFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name, path, accept string
		status             int
	}{
		{"hub without gzip", diskScanPath, "", http.StatusOK},
		{"node without gzip", nodeDiskScanPath, "", http.StatusOK},
		{"diagnostics with gzip", diagnosticsPath, "gzip", http.StatusOK},
		{"disk scan conflict with gzip", diskScanPath, "gzip", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, nil)
			if tc.accept != "" {
				req.Header.Set("Accept-Encoding", tc.accept)
			}
			rec := httptest.NewRecorder()
			h := compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status != http.StatusOK {
					machineReportError(w, tc.status, "busy", "running")
					return
				}
				send, err := machineReportFrames(w)
				if err != nil {
					t.Fatal(err)
				}
				if err := send(map[string]int{"total": 1000}); err != nil {
					t.Fatal(err)
				}
			}))
			h.ServeHTTP(rec, req)
			if encoding := rec.Header().Get("Content-Encoding"); encoding != "" || rec.Code != tc.status {
				t.Fatalf("status = %d, encoding = %q, want %d and plain JSON", rec.Code, encoding, tc.status)
			}
			want := `{"total":1000}`
			if tc.status != http.StatusOK {
				want = `{"code":"running","error":"busy"}`
			}
			if got := strings.TrimSpace(rec.Body.String()); got != want {
				t.Fatalf("body = %q, want %q", got, want)
			}
		})
	}
}

type failingFlushWriter struct {
	*httptest.ResponseRecorder
	writeErr, flushErr error
}

func (w failingFlushWriter) Write(b []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(b)
}

func (w failingFlushWriter) FlushError() error { return w.flushErr }

func TestGzipStreamPropagatesFlushErrors(t *testing.T) {
	disconnected := errors.New("client disconnected")
	for _, w := range []failingFlushWriter{
		{ResponseRecorder: httptest.NewRecorder(), writeErr: disconnected},
		{ResponseRecorder: httptest.NewRecorder(), flushErr: disconnected},
	} {
		req := httptest.NewRequest(http.MethodPost, diskScanPath, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := machineReportFrames(w); !errors.Is(err, disconnected) {
				t.Fatalf("flush error = %v, want %v", err, disconnected)
			}
		})).ServeHTTP(w, req)
	}
}

func TestStaticGzipAndRevalidate(t *testing.T) {
	h := (&Server{token: "tok", home: t.TempDir(), web: web.FS}).Routes()
	get := func(path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := get("/app.js", map[string]string{"Accept-Encoding": "gzip, br"})
	if rec.Code != 200 || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("app.js = %d, encoding %q; want gzipped 200", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	want, err := fs.ReadFile(web.FS, "app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("gunzipped app.js differs from the embedded file")
	}

	// The browser sends back the weak tag it was given.
	tag := rec.Header().Get("ETag")
	if !strings.HasPrefix(tag, `W/"`) {
		t.Fatalf("ETag = %q, want weak", tag)
	}
	if rec := get("/app.js", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": tag}); rec.Code != http.StatusNotModified {
		t.Fatalf("revalidate = %d, want 304", rec.Code)
	}

	// Without gzip, and for small bodies, the bytes go as they are.
	if rec := get("/app.js", nil); rec.Header().Get("Content-Encoding") != "" || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatal("plain request got a compressed or different app.js")
	}
	if rec := get("/api/session", map[string]string{"Accept-Encoding": "gzip"}); rec.Code != 401 || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("small 401 = %d, encoding %q; want plain", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestServiceWorkerStamp(t *testing.T) {
	h := (&Server{token: "tok", home: t.TempDir(), web: web.FS}).Routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("sw.js = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if strings.Contains(body, "__BUILD__") || strings.Contains(body, "__SHELL__") {
		t.Fatal("sw.js still has its placeholders")
	}
	m := regexp.MustCompile(`const SHELL = (\[.*\]);`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no SHELL list in sw.js")
	}
	var shell []string
	if err := json.Unmarshal([]byte(m[1]), &shell); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(shell, xtermScript) {
		t.Fatal("xterm should load on demand, outside the startup shell")
	}
	if _, err := fs.Stat(web.FS, xtermScript[1:]); err != nil {
		t.Fatalf("on-demand xterm script: %v", err)
	}
	// One missing file fails the whole install, leaving the app uncached.
	for _, p := range shell {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("shell file %s: HTTP %d", p, rec.Code)
		}
	}
	// Every linked asset and each deferred diagram asset must be in the shell.
	index := httptest.NewRecorder()
	h.ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/", nil))
	page := index.Body.Bytes()
	refs := regexp.MustCompile(`(?i)<(?:script|link)\b[^>]*\s(?:src|href)\s*=\s*["'](/[^/"'?#][^"'?#]*)(?:[?#][^"']*)?["']`)
	linked := []string{"/", "/rich-diagram.js", "/vendor/mermaid/mermaid.min.js",
		"/vendor/mermaid/LICENSE", "/vendor/mermaid/THIRD_PARTY_NOTICES",
		"/share-card.css", "/i18n-share-card.js", "/share-card.js"}
	for _, p := range linked {
		if !slices.Contains(shell, p) {
			t.Errorf("offline shell is missing %s", p)
		}
	}
	for _, m := range refs.FindAllSubmatch(page, -1) {
		p := string(m[1])
		linked = append(linked, p)
		if !slices.Contains(shell, p) {
			t.Errorf("index.html links %s, which is missing from the offline shell", p)
		}
	}
	for _, p := range shell {
		if !slices.Contains(linked, p) {
			t.Errorf("shell file %s is not linked from index.html", p)
		}
	}
}
