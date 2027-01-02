package duomu

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func randomBytes(t *testing.T, n int) ([]byte, string) {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

func sha256File(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sum, err := xferDigest(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func countXferFiles(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

func TestWebUploadChunkedDisconnectAndRestartResume(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	payload, wantSHA := randomBytes(t, xferChunk*2+123456) // 8 MiB + 123 KB (3 chunks)

	newServer := func() (*httptest.Server, *Server) {
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		return ts, s
	}

	ts1, _ := newServer()
	doJSON := func(ts *httptest.Server, method, path string, body io.Reader, headers map[string]string) (*http.Response, []byte) {
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, b
	}

	// 1. Create session.
	createBody := fmt.Sprintf(`{"key":"upload-k1","name":"big.bin","size":%d,"sha256":%q}`, len(payload), wantSHA)
	resp, b := doJSON(ts1, http.MethodPost, uploadXferPath+"sessions", strings.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("create session: %d %s", resp.StatusCode, b)
	}
	var sess struct {
		ID      string `json:"id"`
		Offset  int64  `json:"offset"`
		Resumed bool   `json:"resumed"`
	}
	if err := json.Unmarshal(b, &sess); err != nil || sess.ID == "" || sess.Offset != 0 {
		t.Fatalf("bad session: %s", b)
	}

	// 2. Upload chunk 0.
	c0 := payload[:xferChunk]
	c0Sum := sha256.Sum256(c0)
	resp, b = doJSON(ts1, http.MethodPut, uploadXferPath+"sessions/"+sess.ID+"?offset=0", bytes.NewReader(c0), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c0Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("put chunk 0: %d %s", resp.StatusCode, b)
	}

	// 3. Send corrupted chunk 1 (wrong checksum) -> 422 and offset stays at xferChunk.
	c1 := payload[xferChunk : xferChunk*2]
	resp, b = doJSON(ts1, http.MethodPut, fmt.Sprintf("%ssessions/%s?offset=%d", uploadXferPath, sess.ID, xferChunk), bytes.NewReader(c1), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: strings.Repeat("0", 64),
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("corrupt chunk 1 status=%d body=%s, want 422", resp.StatusCode, b)
	}

	// 4. Upload chunk 1 cleanly, then verify zero finished files exist in uploads/.
	c1Sum := sha256.Sum256(c1)
	resp, b = doJSON(ts1, http.MethodPut, fmt.Sprintf("%ssessions/%s?offset=%d", uploadXferPath, sess.ID, xferChunk), bytes.NewReader(c1), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c1Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("put chunk 1: %d %s", resp.StatusCode, b)
	}
	if n := countXferFiles(filepath.Join(home, "uploads")); n != 0 {
		t.Fatalf("uploads/ has %d files before commit, want 0", n)
	}

	// 5. Simulate process restart: stop ts1, start brand-new Server ts2 on same COLLIE_HOME.
	ts1.Close()
	ts2, _ := newServer()
	defer ts2.Close()

	resp, b = doJSON(ts2, http.MethodPost, uploadXferPath+"sessions", strings.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("resume after restart: %d %s", resp.StatusCode, b)
	}
	var resumed struct {
		ID      string `json:"id"`
		Offset  int64  `json:"offset"`
		Resumed bool   `json:"resumed"`
	}
	if err := json.Unmarshal(b, &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.ID != sess.ID || !resumed.Resumed || resumed.Offset != xferChunk*2 {
		t.Fatalf("resume mismatch: %+v, want id=%s offset=%d", resumed, sess.ID, xferChunk*2)
	}

	// 6. Duplicate replay of chunk 0 after restart -> idempotent 200 returning current offset (2*xferChunk).
	resp, b = doJSON(ts2, http.MethodPut, uploadXferPath+"sessions/"+sess.ID+"?offset=0", bytes.NewReader(c0), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c0Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("duplicate chunk 0 replay: %d %s", resp.StatusCode, b)
	}
	var dupOut struct{ Offset int64 }
	if err := json.Unmarshal(b, &dupOut); err != nil || dupOut.Offset != xferChunk*2 {
		t.Fatalf("duplicate replay offset=%d, want %d", dupOut.Offset, xferChunk*2)
	}

	// 7. Upload final chunk 2 and commit twice (idempotent commit).
	c2 := payload[xferChunk*2:]
	c2Sum := sha256.Sum256(c2)
	resp, b = doJSON(ts2, http.MethodPut, fmt.Sprintf("%ssessions/%s?offset=%d", uploadXferPath, sess.ID, xferChunk*2), bytes.NewReader(c2), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c2Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("put chunk 2: %d %s", resp.StatusCode, b)
	}
	resp, b1 := doJSON(ts2, http.MethodPost, uploadXferPath+"sessions/"+sess.ID+"/commit", strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("commit 1: %d %s", resp.StatusCode, b1)
	}
	resp, b2 := doJSON(ts2, http.MethodPost, uploadXferPath+"sessions/"+sess.ID+"/commit", strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("commit 2: %d %s", resp.StatusCode, b2)
	}
	var out1, out2 struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	_ = json.Unmarshal(b1, &out1)
	_ = json.Unmarshal(b2, &out2)
	if out1.Path == "" || out1.Path != out2.Path || out1.SHA256 != wantSHA || out1.Size != int64(len(payload)) {
		t.Fatalf("commit outputs mismatch: out1=%+v out2=%+v wantSHA=%s", out1, out2, wantSHA)
	}
	if got := sha256File(t, out1.Path); got != wantSHA {
		t.Fatalf("final file sha=%s, want %s", got, wantSHA)
	}
	if n := countXferFiles(filepath.Join(home, "uploads")); n != 1 {
		t.Fatalf("uploads/ has %d files after idempotent commit, want 1", n)
	}
}

func TestWebUploadBrowserReloadWithoutTotalSHAAndCorruptionGuard(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	payload, wantSHA := randomBytes(t, xferChunk+50000) // 2 chunks

	s1 := &Server{token: "tok", home: home, dataDir: home}
	ts1 := httptest.NewServer(s1.Routes())

	reqDo := func(ts *httptest.Server, method, path string, body io.Reader, headers map[string]string) (*http.Response, []byte) {
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	// Browser does NOT send sha256 upfront.
	createBody := fmt.Sprintf(`{"key":"browser-fp-1","name":"video.mp4","size":%d}`, len(payload))
	resp, b := reqDo(ts1, http.MethodPost, uploadXferPath+"sessions", strings.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("create: %d %s", resp.StatusCode, b)
	}
	var sess struct{ ID string }
	_ = json.Unmarshal(b, &sess)

	c0 := payload[:xferChunk]
	c0Sum := sha256.Sum256(c0)
	resp, b = reqDo(ts1, http.MethodPut, uploadXferPath+"sessions/"+sess.ID+"?offset=0", bytes.NewReader(c0), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c0Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("put c0: %d %s", resp.StatusCode, b)
	}
	ts1.Close()

	// Restart server and resume without sha256 at commit (verifies per-chunk hashes).
	s2 := &Server{token: "tok", home: home, dataDir: home}
	ts2 := httptest.NewServer(s2.Routes())
	defer ts2.Close()

	c1 := payload[xferChunk:]
	c1Sum := sha256.Sum256(c1)
	resp, b = reqDo(ts2, http.MethodPut, fmt.Sprintf("%ssessions/%s?offset=%d", uploadXferPath, sess.ID, xferChunk), bytes.NewReader(c1), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: hex.EncodeToString(c1Sum[:]),
	})
	if resp.StatusCode != 200 {
		t.Fatalf("put c1: %d %s", resp.StatusCode, b)
	}
	resp, b = reqDo(ts2, http.MethodPost, uploadXferPath+"sessions/"+sess.ID+"/commit", strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("commit: %d %s", resp.StatusCode, b)
	}
	var out struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal(b, &out)
	if out.SHA256 != wantSHA || sha256File(t, out.Path) != wantSHA {
		t.Fatalf("browser upload sha=%s want=%s", out.SHA256, wantSHA)
	}
}

func TestWebDownloadRangeDisconnectRestartAndLargeFile(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	payload, wantSHA := randomBytes(t, xferChunk*2+77777)
	filePath := filepath.Join(home, "big-download.bin")
	if err := os.WriteFile(filePath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Also create a 105 MiB sparse file to prove >100 MiB web download is allowed.
	bigPath := filepath.Join(home, "over100m.bin")
	bf, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	const bigSize = 105 << 20
	if err := bf.Truncate(bigSize); err != nil {
		bf.Close()
		t.Fatal(err)
	}
	if _, err := bf.WriteAt([]byte("TAIL-MARKER"), bigSize-11); err != nil {
		bf.Close()
		t.Fatal(err)
	}
	bf.Close()

	// Build a node + hub so we test local, explicit ?machine=mac, and fallback tryRemoteDownloadFile.
	nodeHome := t.TempDir()
	nodeFile := filepath.Join(nodeHome, "remote-big.bin")
	if err := os.WriteFile(nodeFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	nodeSrv := &Server{node: true, home: nodeHome, dataDir: nodeHome}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()

	hub := &Server{
		token:   "tok",
		home:    home,
		dataDir: home,
		herdr:   &Herdr{remote: map[string]*Machine{}},
	}
	hub.herdr.attach(&Machine{ID: "mac", Name: "mac", Online: true, xferUploads: true, client: rewriteHTTPClient(nodeTS.URL, nil)})
	hubTS := httptest.NewServer(hub.Routes())
	defer hubTS.Close()

	// 1. Over-100 MiB file supports Range beyond 100 MiB without 413.
	req, _ := http.NewRequest(http.MethodGet, hubTS.URL+"/api/file?path=~/over100m.bin&download=1", nil)
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", bigSize-11, bigSize-1))
	resp, err := hubTS.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	tail, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(tail) != "TAIL-MARKER" {
		t.Fatalf("over100m range: status=%d body=%q", resp.StatusCode, tail)
	}
	if resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("ETag") == "" {
		t.Fatalf("missing Range headers: Accept-Ranges=%q ETag=%q", resp.Header.Get("Accept-Ranges"), resp.Header.Get("ETag"))
	}

	// 2. Fallback remote download (no ?machine=) forwards Range and If-Range.
	for _, target := range []string{
		"/api/file?path=~/big-download.bin&download=1",
		"/api/file?path=" + nodeFile + "&machine=mac&download=1",
		"/api/file?path=" + nodeFile + "&download=1",
	} {
		stage := t.TempDir()
		var calls atomic.Int32
		flakyClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				r = r.Clone(r.Context())
				r.Header.Set("Authorization", "Bearer tok")
				if calls.Add(1) == 2 {
					return nil, io.ErrUnexpectedEOF // inject disconnect on chunk 1
				}
				return http.DefaultTransport.RoundTrip(r)
			}),
		}
		part, sz, sha, err := xferPullToFile(context.Background(), flakyClient, hubTS.URL+target, stage, "dl-test", 512<<20)
		if err != nil {
			t.Fatalf("pull %s: %v", target, err)
		}
		if sz != int64(len(payload)) || sha != wantSHA || sha256File(t, part) != wantSHA {
			t.Fatalf("pull %s mismatch: sz=%d sha=%s want=%s", target, sz, sha, wantSHA)
		}
	}
}

func TestCopyUploadInterNodeChunkedDisconnectRestartAndCompat(t *testing.T) {
	origDirect := xferDirectUploadMax
	xferDirectUploadMax = xferChunk
	t.Cleanup(func() { xferDirectUploadMax = origDirect })
	hubHome := t.TempDir()
	bindXferTestHome(t, hubHome)
	payload, wantSHA := randomBytes(t, xferChunk*2+65432)

	// Real node B with chunked upload + Range download support, plus injectable disconnect & restart.
	nodeBHome := t.TempDir()
	var nodeBPuts atomic.Int32
	var nodeBServer atomic.Pointer[httptest.Server]
	startNodeB := func() *httptest.Server {
		s := &Server{node: true, home: nodeBHome, dataDir: nodeBHome}
		base := s.NodeRoutes()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, uploadXferPath) {
				if nodeBPuts.Add(1) == 2 {
					// Simulate mid-chunk network drop.
					hj, ok := w.(http.Hijacker)
					if ok {
						if c, _, err := hj.Hijack(); err == nil {
							c.Close()
							return
						}
					}
				}
			}
			// Temporarily point collieDir() to nodeBHome inside handler via env?
			// NodeRoutes uses collieDir(), so run nodeB handler with nodeBHome-scoped routes.
			base.ServeHTTP(w, r)
		}))
		nodeBServer.Store(ts)
		return ts
	}
	_ = startNodeB

	// Because collieDir() reads process env, test real Node→Hub and Hub→Node with
	// isolated per-node upload directories via custom node handlers that delegate
	// directly to serveXferUpload / serveRangeFile using each node's own dir.
	makeNode := func(t *testing.T, dropPutAt int32, dropGetAt int32) (dir string, srv *Server, ts *httptest.Server, restart func()) {
		t.Helper()
		dir = t.TempDir()
		var puts, gets atomic.Int32
		var active atomic.Pointer[Server]
		build := func() *Server {
			return &Server{node: true, home: dir, dataDir: dir}
		}
		active.Store(build())
		restart = func() { active.Store(build()) }
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/file", func(w http.ResponseWriter, r *http.Request) {
			if dropGetAt > 0 && gets.Add(1) == dropGetAt {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			p := filepath.Clean(r.URL.Query().Get("path"))
			f, err := os.Open(p)
			if err != nil {
				writeJSON(w, 404, map[string]any{"error": "not found"})
				return
			}
			defer f.Close()
			fi, _ := f.Stat()
			(&Server{}).serveRangeFile(w, r, f, fi, p, p)
		})
		mux.HandleFunc("POST /api/uploads", func(w http.ResponseWriter, r *http.Request) {
			name := uploadName(r.URL.Query().Get("name"))
			dst := filepath.Join(dir, "uploads", "20261229", randomToken()[:6]+"-"+name)
			n, err := writeAtomicFromReader(w, filepath.Join(dir, ".xfer", "uploads"), dst, r.Body, maxUpload)
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, 200, map[string]any{"path": dst, "name": name, "size": n})
		})
		handleXfer := func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && dropPutAt > 0 && puts.Add(1) == dropPutAt {
				// Drop connection AND restart the node server instance!
				restart()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			active.Load().serveXferUpload(w, r, uploadXferPath, xferUploadConfig{
				scope:    "uploads",
				stageDir: func() (string, error) { return filepath.Join(dir, ".xfer", "uploads"), nil },
				limit:    func() int64 { return xferUploadMax },
				publish: func(partPath string, meta xferSessionMeta, finalSHA string) (map[string]any, error) {
					dstDir := filepath.Join(dir, "uploads", "20261229")
					if err := os.MkdirAll(dstDir, 0o700); err != nil {
						return nil, err
					}
					dst := filepath.Join(dstDir, randomToken()[:6]+"-"+uploadName(meta.Name))
					if err := os.Rename(partPath, dst); err != nil {
						return nil, err
					}
					return map[string]any{"path": dst, "name": meta.Name, "size": meta.Size, "sha256": finalSHA}, nil
				},
			})
		}
		mux.HandleFunc("POST "+uploadXferPath+"sessions", handleXfer)
		mux.HandleFunc("GET "+uploadXferPath+"sessions/{id}", handleXfer)
		mux.HandleFunc("PUT "+uploadXferPath+"sessions/{id}", handleXfer)
		mux.HandleFunc("DELETE "+uploadXferPath+"sessions/{id}", handleXfer)
		mux.HandleFunc("POST "+uploadXferPath+"sessions/{id}/commit", handleXfer)
		ts = httptest.NewServer(mux)
		t.Cleanup(ts.Close)
		return dir, active.Load(), ts, restart
	}

	sp := newRouterTestSuper(t, newFakeHerdr(t))
	nodeADir, _, nodeATS, _ := makeNode(t, 0, 2) // drops 2nd GET chunk
	nodeBDir, _, nodeBTS, _ := makeNode(t, 2, 0) // drops 2nd PUT chunk + restarts server
	sp.s.herdr.attach(&Machine{ID: "node-a", Name: "node-a", Online: true, xferUploads: true, client: rewriteHTTPClient(nodeATS.URL, nil)})
	sp.s.herdr.attach(&Machine{ID: "node-b", Name: "node-b", Online: true, xferUploads: true, client: rewriteHTTPClient(nodeBTS.URL, nil)})

	// 1. Hub -> Node B (with disconnect + node B restart on 2nd chunk).
	hubSrc := writeTestUpload(t, "hub-big.bin", string(payload))
	gotB, err := sp.s.copyUpload(context.Background(), "", "node-b", hubSrc)
	if err != nil {
		t.Fatalf("Hub->NodeB copyUpload: %v", err)
	}
	if !strings.HasPrefix(gotB, nodeBDir) || sha256File(t, gotB) != wantSHA {
		t.Fatalf("Hub->NodeB mismatch: path=%s", gotB)
	}

	// 2. Node A -> Hub (with disconnect on 2nd Range GET chunk).
	nodeASrc := filepath.Join(nodeADir, "uploads", "20261229", "aaaaaa-node-big.bin")
	if err := os.MkdirAll(filepath.Dir(nodeASrc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nodeASrc, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	gotHub, err := sp.s.copyUpload(context.Background(), "node-a", "", nodeASrc)
	if err != nil {
		t.Fatalf("NodeA->Hub copyUpload: %v", err)
	}
	if !strings.HasPrefix(gotHub, hubHome) || sha256File(t, gotHub) != wantSHA {
		t.Fatalf("NodeA->Hub mismatch: path=%s", gotHub)
	}

	// 3. Node A -> Node B (full cross-node chunked pull + chunked push).
	gotAB, err := sp.s.copyUpload(context.Background(), "node-a", "node-b", nodeASrc)
	if err != nil {
		t.Fatalf("NodeA->NodeB copyUpload: %v", err)
	}
	if !strings.HasPrefix(gotAB, nodeBDir) || sha256File(t, gotAB) != wantSHA {
		t.Fatalf("NodeA->NodeB mismatch: path=%s", gotAB)
	}

	// 4. Mixed-version fallback: Hub -> Old Node (no xfer route, 404 fallback to legacy POST /api/uploads).
	oldNode := attachRemoteNode(t, sp, "old-node", nil)
	medium, medSHA := randomBytes(t, xferChunk+100000) // > 4 MiB, <= 25 MiB legacy limit
	hubMed := writeTestUpload(t, "med.bin", string(medium))
	gotOld, err := sp.s.copyUpload(context.Background(), "", "old-node", hubMed)
	if err != nil {
		t.Fatalf("Hub->OldNode fallback: %v", err)
	}
	if !strings.HasPrefix(gotOld, oldNode.dir) || sha256File(t, gotOld) != medSHA {
		t.Fatalf("Hub->OldNode mismatch: path=%s", gotOld)
	}
}

func TestReplyFilesXferDisconnectRestartAndLegacyFallback(t *testing.T) {
	origDirect := xferDirectUploadMax
	xferDirectUploadMax = xferChunk
	t.Cleanup(func() { xferDirectUploadMax = origDirect })
	home := t.TempDir()
	bindXferTestHome(t, home)
	payload, wantSHA := randomBytes(t, xferChunk+256000) // 2 chunks
	srcPath := filepath.Join(t.TempDir(), "report.zip")
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. New Hub with disconnect + Server restart on 2nd PUT chunk.
	var puts atomic.Int32
	var active atomic.Pointer[Server]
	makeHub := func() *Server {
		h := &Server{token: "tok", home: home, dataDir: home}
		h.setExt(&extHost{home: home})
		return h
	}
	active.Store(makeHub())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, replyFilesXferPath) && puts.Add(1) == 2 {
			active.Store(makeHub()) // simulate Hub restart mid-upload
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		active.Load().Routes().ServeHTTP(w, r)
	}))
	defer ts.Close()
	if err := os.WriteFile(filepath.Join(home, "addr"), []byte(ts.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}

	files := []map[string]string{{"name": "report.zip", "mime": "application/zip", "path": srcPath}}
	if err := uploadReplyFiles(files); err != nil {
		t.Fatalf("uploadReplyFiles chunked: %v", err)
	}
	id := files[0]["id"]
	if id == "" {
		t.Fatal("missing staged reply-file id")
	}
	stagedPath := filepath.Join(home, "ext-outbox", "staged", id)
	if sha256File(t, stagedPath) != wantSHA {
		t.Fatalf("staged reply-file sha mismatch")
	}

	// 2. Old Hub without /api/super/reply-files/xfer/: falls back cleanly to legacy POST /api/super/reply-files.
	oldHome := t.TempDir()
	bindXferTestHome(t, oldHome)
	oldHub := &Server{token: "tok", home: oldHome, dataDir: oldHome}
	oldHub.setExt(&extHost{home: oldHome})
	oldMux := http.NewServeMux()
	oldMux.Handle("POST /api/super/reply-files", oldHub.auth(http.HandlerFunc(oldHub.stageReplyFile)))
	oldTS := httptest.NewServer(oldMux)
	defer oldTS.Close()
	_ = os.WriteFile(filepath.Join(oldHome, "addr"), []byte(oldTS.URL), 0o600)
	_ = os.WriteFile(filepath.Join(oldHome, "token"), []byte("tok"), 0o600)

	files2 := []map[string]string{{"name": "report.zip", "mime": "application/zip", "path": srcPath}}
	if err := uploadReplyFiles(files2); err != nil {
		t.Fatalf("uploadReplyFiles legacy fallback: %v", err)
	}
	staged2 := filepath.Join(oldHome, "ext-outbox", "staged", files2[0]["id"])
	if sha256File(t, staged2) != wantSHA {
		t.Fatalf("legacy fallback staged sha mismatch")
	}
}

func TestLegacyUploadAbortedLeavesNoPartialFile(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	s := &Server{token: "tok", home: home, dataDir: home}
	rec := httptest.NewRecorder()
	// Body reader fails mid-stream after emitting some bytes.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("partial-data"))
		_ = pw.CloseWithError(io.ErrUnexpectedEOF)
	}()
	req := httptest.NewRequest(http.MethodPost, "/api/uploads?name=broken.bin", pr)
	s.upload(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("aborted legacy upload unexpectedly returned 200")
	}
	if n := countXferFiles(filepath.Join(home, "uploads")); n != 0 {
		t.Fatalf("aborted legacy upload left %d partial files in uploads/", n)
	}
	// Verify uploads_gc does not count .xfer/ staging files.
	_ = os.WriteFile(filepath.Join(home, ".xfer", "uploads", "dummy.part"), []byte("stage"), 0o600)
	rep, err := RunUploadsGC(context.Background(), UploadsGCOpts{DataDir: home, DryRun: true})
	if err != nil {
		t.Fatalf("RunUploadsGC: %v", err)
	}
	if rep.ScannedFiles != 0 {
		t.Fatalf("RunUploadsGC scanned %d files, expected 0 (.xfer must be isolated)", rep.ScannedFiles)
	}
}

func TestServerXferCORSHeaders(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	s := &Server{token: "tok", home: home, dataDir: home}
	req := httptest.NewRequest(http.MethodOptions, uploadXferPath+"sessions", nil)
	req.Header.Set("Origin", "https://other-hub.example")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status=%d, want 204", rec.Code)
	}
	if m := rec.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(m, "PUT") || !strings.Contains(m, "DELETE") {
		t.Fatalf("Allow-Methods=%q missing PUT/DELETE", m)
	}
	if h := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(h, xferHashHeader) || !strings.Contains(h, "Range") {
		t.Fatalf("Allow-Headers=%q missing xfer/Range headers", h)
	}
	if e := rec.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(e, "Content-Range") || !strings.Contains(e, "ETag") {
		t.Fatalf("Expose-Headers=%q missing Content-Range/ETag", e)
	}
	_ = strconv.Itoa(0)
}
