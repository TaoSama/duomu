package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func bindXferTestHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("DUOMU_HOME", dir)
	t.Setenv("COLLIE_HOME", dir)
}

// P0-1: Atomic publish must never overwrite an existing attachment file.
func TestR1_P0_1_AtomicPublishNeverOverwritesExisting(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	stageDir := filepath.Join(home, ".xfer", "uploads")
	existingDir := filepath.Join(home, "uploads", "20261229")
	if err := os.MkdirAll(existingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existingPath := filepath.Join(existingDir, "aaaaaa-image.png")
	if err := os.WriteFile(existingPath, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Attempting to atomically write onto an already-existing destination must
	// refuse to overwrite it and preserve "one".
	_, err := writeAtomicFromReader(nil, stageDir, existingPath, io.NopCloser(strings.NewReader("two")), maxUpload)
	if err == nil {
		t.Fatalf("writeAtomicFromReader silently overwrote existing file %s", existingPath)
	}
	got, rerr := os.ReadFile(existingPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(got) != "one" {
		t.Fatalf("existing attachment corrupted: got %q, want %q", string(got), "one")
	}

	// Also test full HTTP collision retry on BOTH single-shot POST /api/uploads
	// and chunked commit when uploadPrefix collides on the first try.
	origPrefix := uploadPrefix
	t.Cleanup(func() { uploadPrefix = origPrefix })
	var seq atomic.Int32
	uploadPrefix = func() string {
		switch seq.Add(1) {
		case 1, 2:
			return "111111"
		case 3:
			return "222222"
		case 4:
			return "222222" // collide on chunked commit
		default:
			return "333333"
		}
	}
	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	postOne := func(body string) string {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads?name=image.png", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST /api/uploads = %d %s", resp.StatusCode, b)
		}
		var out struct{ Path string }
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.Path
	}
	p1 := postOne("one")
	p2 := postOne("two")
	if p1 == p2 {
		t.Fatalf("colliding single-shot uploads reused same path %s", p1)
	}
	if b1, _ := os.ReadFile(p1); string(b1) != "one" {
		t.Fatalf("first upload overwritten: got %q, want %q", string(b1), "one")
	}
	if b2, _ := os.ReadFile(p2); string(b2) != "two" {
		t.Fatalf("second upload wrong content: got %q, want %q", string(b2), "two")
	}

	// Chunked commit collision against p2 ("222222-image.png") must retry to "333333-image.png".
	chunkData := []byte("three-chunked")
	chunkSum := sha256.Sum256(chunkData)
	chunkHex := hex.EncodeToString(chunkSum[:])
	cb, _ := json.Marshal(map[string]any{"key": "col-chunk", "name": "image.png", "size": len(chunkData), "sha256": chunkHex})
	reqC, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions", bytes.NewReader(cb))
	reqC.Header.Set("Authorization", "Bearer tok")
	reqC.Header.Set("Content-Type", "application/json")
	respC, err := ts.Client().Do(reqC)
	if err != nil {
		t.Fatal(err)
	}
	var sessC struct{ ID string }
	_ = json.NewDecoder(respC.Body).Decode(&sessC)
	respC.Body.Close()

	reqP, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sessC.ID+"?offset=0", bytes.NewReader(chunkData))
	reqP.Header.Set("Authorization", "Bearer tok")
	reqP.Header.Set(xferHashHeader, chunkHex)
	respP, err := ts.Client().Do(reqP)
	if err != nil {
		t.Fatal(err)
	}
	respP.Body.Close()

	reqM, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions/"+sessC.ID+"/commit", strings.NewReader(`{}`))
	reqM.Header.Set("Authorization", "Bearer tok")
	respM, err := ts.Client().Do(reqM)
	if err != nil {
		t.Fatal(err)
	}
	var resM struct{ Path string }
	_ = json.NewDecoder(respM.Body).Decode(&resM)
	respM.Body.Close()
	if respM.StatusCode != 200 || resM.Path == p2 {
		t.Fatalf("chunked commit collision failed: status=%d path=%s p2=%s", respM.StatusCode, resM.Path, p2)
	}
	if b2, _ := os.ReadFile(p2); string(b2) != "two" {
		t.Fatalf("p2 overwritten by chunked commit: got %q", string(b2))
	}
	if b3, _ := os.ReadFile(resM.Path); string(b3) != "three-chunked" {
		t.Fatalf("p3 wrong content: got %q", string(b3))
	}
}

// P1-2: Upload sessions must be isolated by authenticated principal across Hub restarts.
func TestR1_P1_2_UploadSessionBoundToAuthenticatedPrincipal(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)

	tokA := "browser-token-A-" + randomToken()[:16]
	tokB := "browser-token-B-" + randomToken()[:16]
	devA := &Device{ID: "devA", Kind: "browser", Name: "Chrome A", Hash: hashToken(tokA)}
	devB := &Device{ID: "devB", Kind: "browser", Name: "Chrome B", Hash: hashToken(tokB)}

	newServer := func() *httptest.Server {
		auth := &Auth{
			master: "master-tok",
			devices: map[string]*Device{
				devA.Hash: devA,
				devB.Hash: devB,
			},
			codes: map[string]pairCode{},
		}
		s := &Server{token: "master-tok", home: home, dataDir: home, auths: auth}
		return httptest.NewServer(s.Routes())
	}

	payload, wantSHA := randomBytes(t, xferChunk+65536)
	c0Sum := sha256.Sum256(payload[:xferChunk])
	c0Hex := hex.EncodeToString(c0Sum[:])

	doAs := func(ts *httptest.Server, tok, method, path string, body io.Reader, hdrs map[string]string) (*http.Response, []byte) {
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range hdrs {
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

	ts1 := newServer()
	createBody, _ := json.Marshal(map[string]any{
		"key":    "shared-key-1",
		"name":   "report.bin",
		"size":   len(payload),
		"sha256": wantSHA,
	})
	resp, b := doAs(ts1, tokA, http.MethodPost, "/api/uploads/xfer/sessions", bytes.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("browser A create: %d %s", resp.StatusCode, b)
	}
	var sessA struct {
		ID     string `json:"id"`
		Offset int64  `json:"offset"`
	}
	_ = json.Unmarshal(b, &sessA)

	resp, b = doAs(ts1, tokA, http.MethodPut, "/api/uploads/xfer/sessions/"+sessA.ID+"?offset=0", bytes.NewReader(payload[:xferChunk]), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: c0Hex,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("browser A chunk 0: %d %s", resp.StatusCode, b)
	}
	ts1.Close()

	// Restart Hub: browser B creates with identical key/name/size/sha256 -> must NOT resume A's session!
	ts2 := newServer()
	defer ts2.Close()

	resp, b = doAs(ts2, tokB, http.MethodPost, "/api/uploads/xfer/sessions", bytes.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("browser B create: %d %s", resp.StatusCode, b)
	}
	var sessB struct {
		ID      string `json:"id"`
		Offset  int64  `json:"offset"`
		Resumed bool   `json:"resumed"`
	}
	_ = json.Unmarshal(b, &sessB)
	if sessB.ID == sessA.ID || sessB.Offset != 0 || sessB.Resumed {
		t.Fatalf("principal leak: browser B reused browser A session: idA=%s idB=%s offset=%d resumed=%v", sessA.ID, sessB.ID, sessB.Offset, sessB.Resumed)
	}

	// Browser B also must NOT be able to GET, PUT, or commit browser A's session ID directly.
	resp, _ = doAs(ts2, tokB, http.MethodGet, "/api/uploads/xfer/sessions/"+sessA.ID, nil, nil)
	if resp.StatusCode == 200 {
		t.Fatalf("browser B was able to GET browser A's upload session")
	}
	c1Sum := sha256.Sum256(payload[xferChunk:])
	resp, _ = doAs(ts2, tokB, http.MethodPut, "/api/uploads/xfer/sessions/"+sessA.ID+"?offset="+strconv.Itoa(xferChunk),
		bytes.NewReader(payload[xferChunk:]), map[string]string{
			"Content-Type": "application/octet-stream",
			xferHashHeader: hex.EncodeToString(c1Sum[:]),
		})
	if resp.StatusCode == 200 {
		t.Fatalf("browser B was able to PUT into browser A's upload session")
	}
	resp, _ = doAs(ts2, tokB, http.MethodPost, "/api/uploads/xfer/sessions/"+sessA.ID+"/commit", strings.NewReader(`{}`), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode == 200 {
		t.Fatalf("browser B was able to commit browser A's upload session")
	}
}

// P1-3: Equal-size overwrite preserving exact nanosecond mtime must invalidate old ETag / If-Range.
func TestR1_P1_3_SameSizeSameMtimeReplacementInvalidatesETag(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	filePath := filepath.Join(home, "swap.bin")
	v1 := bytes.Repeat([]byte("A"), xferChunk*2)
	v2 := bytes.Repeat([]byte("B"), xferChunk*2)
	if err := os.WriteFile(filePath, v1, 0o600); err != nil {
		t.Fatal(err)
	}
	origStat, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	origMtime := origStat.ModTime()

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	// Pull first 4 MiB of v1.
	req1, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/file?download=1&path="+filePath, nil)
	req1.Header.Set("Authorization", "Bearer tok")
	req1.Header.Set("Range", "bytes=0-"+strconv.Itoa(xferChunk-1))
	resp1, err := ts.Client().Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusPartialContent {
		t.Fatalf("first range status = %d, want 206", resp1.StatusCode)
	}
	oldETag := resp1.Header.Get("ETag")
	if oldETag == "" {
		t.Fatal("missing ETag on first range")
	}

	// Overwrite with equal-length v2 and restore exact nanosecond mtime!
	if err := os.WriteFile(filePath, v2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filePath, origMtime, origMtime); err != nil {
		t.Fatal(err)
	}

	// Request second 4 MiB with If-Range: oldETag -> MUST NOT return 206 with stale ETag!
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/file?download=1&path="+filePath, nil)
	req2.Header.Set("Authorization", "Bearer tok")
	req2.Header.Set("Range", "bytes="+strconv.Itoa(xferChunk)+"-"+strconv.Itoa(len(v2)-1))
	req2.Header.Set("If-Range", oldETag)
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode == http.StatusPartialContent {
		t.Fatalf("stale ETag accepted after equal-size same-mtime replacement: status=206 etag=%s (old=%s)", resp2.Header.Get("ETag"), oldETag)
	}
	if resp2.StatusCode != http.StatusOK || !bytes.Equal(body2, v2) {
		t.Fatalf("expected full 200 OK of v2, got status=%d len=%d", resp2.StatusCode, len(body2))
	}
}

// P1-4 (Go): xferPullToFile must detect corrupted resumed prefix and re-pull cleanly.
func TestR1_P1_4_GoPullDetectsCorruptedResumePart(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	srcPath := filepath.Join(home, "src8m.bin")
	payload, wantSHA := randomBytes(t, xferChunk*2)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	// Learn current ETag via HEAD/Range.
	probeReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/file?download=1&path="+srcPath, nil)
	probeReq.Header.Set("Authorization", "Bearer tok")
	probeReq.Header.Set("Range", "bytes=0-0")
	probeResp, err := ts.Client().Do(probeReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(probeResp.Body)
	probeResp.Body.Close()
	etag := probeResp.Header.Get("ETag")

	stageDir := filepath.Join(home, ".xfer", "copy")
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pullURL := ts.URL + "/api/file?download=1&path=" + srcPath
	partPath, metaPath := xferPullKeys(stageDir, "copy:node-1", pullURL)

	// Pre-populate a corrupted 4 MiB prefix with valid-looking metadata.
	corruptPrefix := append([]byte(nil), payload[:xferChunk]...)
	corruptPrefix[0] ^= 0xff
	corruptPrefix[12345] ^= 0xaa
	if err := os.WriteFile(partPath, corruptPrefix, 0o600); err != nil {
		t.Fatal(err)
	}
	metaBytes, _ := json.Marshal(xferPullMeta{
		ETag:      etag,
		Size:      int64(len(payload)),
		UpdatedAt: time.Now(),
	})
	if err := os.WriteFile(metaPath, metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	authClient := &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer tok")
			return ts.Client().Transport.RoundTrip(req)
		}),
	}

	gotPart, gotSize, gotSHA, err := xferPullToFile(context.Background(), authClient, pullURL, stageDir, "copy:node-1", xferUploadMax)
	if err != nil {
		t.Fatalf("xferPullToFile failed: %v", err)
	}
	defer os.Remove(gotPart)
	if gotSize != int64(len(payload)) || gotSHA != wantSHA || sha256File(t, gotPart) != wantSHA {
		t.Fatalf("corrupted resume prefix leaked into final file: gotSHA=%s wantSHA=%s", gotSHA, wantSHA)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// P1-5: Concurrent copyUpload from the same source path must not race on the same staging file.
func TestR1_P1_5_ConcurrentSameSourceCopyIsolated(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	nodeHome := t.TempDir()

	// Create a valid upload file under collieDir()/uploads so nodeSrv's uploads=1 check matches.
	nodeUploadDir := filepath.Join(home, "uploads", "20261229")
	if err := os.MkdirAll(nodeUploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(nodeUploadDir, "abc123-shared.bin")
	payload, wantSHA := randomBytes(t, xferChunk+65536)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Barrier on the first Range request so both goroutines overlap if not serialized.
	var concurrent atomic.Int32
	var maxConcurrent atomic.Int32
	nodeSrv := &Server{node: true, home: nodeHome, dataDir: nodeHome}
	nodeMux := nodeSrv.NodeRoutes()
	nodeTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/file" && strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			c := concurrent.Add(1)
			for {
				prev := maxConcurrent.Load()
				if c <= prev || maxConcurrent.CompareAndSwap(prev, c) {
					break
				}
			}
			time.Sleep(40 * time.Millisecond)
			concurrent.Add(-1)
		}
		nodeMux.ServeHTTP(w, r)
	}))
	defer nodeTS.Close()

	nodeClient := &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			u := *req.URL
			parsed, _ := http.NewRequest(req.Method, nodeTS.URL+u.RequestURI(), req.Body)
			parsed = parsed.WithContext(req.Context())
			parsed.Header = req.Header.Clone()
			parsed.ContentLength = req.ContentLength
			return nodeTS.Client().Do(parsed)
		}),
	}
	herdr := &Herdr{remote: map[string]*Machine{}}
	herdr.attach(&Machine{ID: "node-1", Name: "node-1", Online: true, xferUploads: true, client: nodeClient})
	hubSrv := &Server{token: "tok", home: home, dataDir: home, herdr: herdr}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	outs := make([]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			outs[idx], errs[idx] = hubSrv.copyUpload(context.Background(), "node-1", "", srcPath)
		}(i)
	}
	wg.Wait()

	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent copyUpload[%d] failed: %v", i, errs[i])
		}
		if sha256File(t, outs[i]) != wantSHA {
			t.Fatalf("concurrent copyUpload[%d] hash mismatch", i)
		}
	}
}

// P1-6: Repeated reply-files upload of the same large file must not reuse a consumed staged ID.
func TestR1_P1_6_ReplyFilesDoesNotReuseConsumedID(t *testing.T) {
	origDirect := xferDirectUploadMax
	xferDirectUploadMax = xferChunk
	t.Cleanup(func() { xferDirectUploadMax = origDirect })
	home := t.TempDir()
	bindXferTestHome(t, home)

	s := &Server{token: "tok", home: home, dataDir: home}
	s.setExt(&extHost{s: s, home: home})
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	if err := os.WriteFile(filepath.Join(home, "addr"), []byte(ts.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}

	bigPath := filepath.Join(home, "same-big.bin")
	payload, wantSHA := randomBytes(t, xferChunk+8192)
	if err := os.WriteFile(bigPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// First send + keepFile consumption.
	f1 := []map[string]string{{"name": "same-big.bin", "mime": "application/octet-stream", "path": bigPath}}
	if err := uploadReplyFiles(f1); err != nil {
		t.Fatalf("first uploadReplyFiles: %v", err)
	}
	id1 := f1[0]["id"]
	of1, err := s.currentExt().keepFile(&OutboxItem{Ref: "o0000000000000001", At: time.Now()}, 0, sendFile{ID: id1, Name: "same-big.bin", Mime: "application/octet-stream"})
	if err != nil {
		t.Fatalf("first keepFile: %v", err)
	}
	if sha256File(t, of1.Path) != wantSHA {
		t.Fatal("first keepFile hash mismatch")
	}

	// Second send of the exact same file -> must get a fresh valid ID and keepFile must succeed!
	f2 := []map[string]string{{"name": "same-big.bin", "mime": "application/octet-stream", "path": bigPath}}
	if err := uploadReplyFiles(f2); err != nil {
		t.Fatalf("second uploadReplyFiles: %v", err)
	}
	id2 := f2[0]["id"]
	if id2 == id1 {
		t.Fatalf("second uploadReplyFiles reused consumed id %s", id1)
	}
	of2, err := s.currentExt().keepFile(&OutboxItem{Ref: "o0000000000000002", At: time.Now()}, 0, sendFile{ID: id2, Name: "same-big.bin", Mime: "application/octet-stream"})
	if err != nil {
		t.Fatalf("second keepFile failed (reused consumed upload?): %v", err)
	}
	if sha256File(t, of2.Path) != wantSHA {
		t.Fatal("second keepFile hash mismatch")
	}
}

// P1-9 (Go): Expired sessions must be rejected on GET (not served stale offset),
// and staging writes must enforce total quota.
func TestR1_P1_9_ExpiredSessionRejectedOnGet(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	payload, wantSHA := randomBytes(t, xferChunk+4096)
	c0Sum := sha256.Sum256(payload[:xferChunk])

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	createBody, _ := json.Marshal(map[string]any{"key": "exp-key", "name": "exp.bin", "size": len(payload), "sha256": wantSHA})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions", bytes.NewReader(createBody))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var sess struct{ ID string }
	_ = json.NewDecoder(resp.Body).Decode(&sess)
	resp.Body.Close()

	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload[:xferChunk]))
	putReq.Header.Set("Authorization", "Bearer tok")
	putReq.Header.Set(xferHashHeader, hex.EncodeToString(c0Sum[:]))
	putResp, err := ts.Client().Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != 200 {
		t.Fatalf("put chunk 0 status = %d", putResp.StatusCode)
	}

	// Roll UpdatedAt back to 2020 on disk.
	stageDir := filepath.Join(home, ".xfer", "uploads")
	meta, err := readXferMeta(stageDir, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	meta.UpdatedAt = old
	if err := writeXferMeta(stageDir, meta); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(xferMetaPath(stageDir, sess.ID), old, old)

	// GET on expired session must reject with 404 (not return 200 + 4 MiB).
	getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID, nil)
	getReq.Header.Set("Authorization", "Bearer tok")
	getResp, err := ts.Client().Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getBody, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET expired session = %d %s, want 404", getResp.StatusCode, getBody)
	}
}

// P2-1: xfer_attachments_test.go must not leak into an outer DUOMU_HOME.
func TestR1_P2_1_OuterDuomuHomeDoesNotBreakXferTests(t *testing.T) {
	outer := t.TempDir()
	t.Setenv("DUOMU_HOME", outer)
	t.Run("WebUpload", TestWebUploadChunkedDisconnectAndRestartResume)
	if n := countXferFiles(outer); n != 0 {
		t.Fatalf("xfer test leaked %d file(s) into outer DUOMU_HOME %s", n, outer)
	}
}

// P1-7 (Go): Short-lived one-time principal-bound download ticket streams cleanly
// without Authorization header, rejects second use, and rejects revoked devices.
func TestR1_P1_7_DownloadTicketOneTimeAndRevocation(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	fPath := filepath.Join(home, "big.bin")
	payload, wantSHA := randomBytes(t, xferChunk+12345)
	if err := os.WriteFile(fPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	tok := "browser-dl-tok-" + randomToken()[:16]
	dev := &Device{ID: "d1", Kind: "browser", Name: "Safari", Hash: hashToken(tok)}
	auth := &Auth{master: "master-tok", devices: map[string]*Device{dev.Hash: dev}, codes: map[string]pairCode{}}
	s := &Server{token: "master-tok", home: home, dataDir: home, auths: auth}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	mint := func() (string, string) {
		body, _ := json.Marshal(map[string]any{"path": fPath})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+downloadTicketMintPath, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("mint ticket = %d %s", resp.StatusCode, b)
		}
		var out struct {
			URL    string `json:"url"`
			Ticket string `json:"ticket"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.URL, out.Ticket
	}

	redeemPost := func(u, ticket string) *http.Response {
		proof := downloadTicketProof(ticket, tok)
		form := "proof=" + hex.EncodeToString(proof[:])
		req, _ := http.NewRequest(http.MethodPost, ts.URL+u, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	u1, t1 := mint()
	// First cross-hub POST with one-time ticket proof succeeds without Authorization header and streams exact bytes.
	resp1 := redeemPost(u1, t1)
	b1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	sum1 := sha256.Sum256(b1)
	if resp1.StatusCode != 200 || hex.EncodeToString(sum1[:]) != wantSHA {
		t.Fatalf("ticket download 1 failed: status=%d len=%d", resp1.StatusCode, len(b1))
	}
	// Second use on same one-time ticket must fail with 404.
	resp2 := redeemPost(u1, t1)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("reused download ticket returned %d, want 404", resp2.StatusCode)
	}

	// Revoke device after minting -> ticket must be rejected with 404!
	u2, t2 := mint()
	auth.mu.Lock()
	delete(auth.devices, dev.Hash)
	auth.mu.Unlock()
	resp3 := redeemPost(u2, t2)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked device ticket returned %d, want 404", resp3.StatusCode)
	}
}

// P1-9 (Go): Total staging quota is enforced BEFORE writing chunks (507 Insufficient Storage).
func TestR1_P1_9_StageQuotaEnforcedBeforePutWrite(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	origQuota := xferStageQuota
	xferStageQuota = xferChunk + 1024 // allow 1 chunk, reject 2nd concurrent active chunk
	t.Cleanup(func() { xferStageQuota = origQuota })

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	chunk := bytes.Repeat([]byte("Q"), xferChunk)
	sum := sha256.Sum256(chunk)
	sumHex := hex.EncodeToString(sum[:])

	create := func(key string) string {
		b, _ := json.Marshal(map[string]any{"key": key, "name": key + ".bin", "size": xferChunk * 2})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ ID string }
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return out.ID
	}

	id1 := create("q1")
	req1, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+id1+"?offset=0", bytes.NewReader(chunk))
	req1.Header.Set("Authorization", "Bearer tok")
	req1.Header.Set(xferHashHeader, sumHex)
	resp1, err := ts.Client().Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if resp1.StatusCode != 200 {
		t.Fatalf("first chunk within quota = %d, want 200", resp1.StatusCode)
	}

	// Putting chunk 1 into same session (now 8 MiB > 4 MiB+1KB quota while active) must fail with 507!
	req2, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+id1+"?offset="+strconv.Itoa(xferChunk), bytes.NewReader(chunk))
	req2.Header.Set("Authorization", "Bearer tok")
	req2.Header.Set(xferHashHeader, sumHex)
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("chunk exceeding quota = %d, want 507", resp2.StatusCode)
	}
}

// Failover resilience: when server loses upload session mid-transfer (simulating
// HA primary/standby switch), xferPushClient restarts from byte 0 automatically.
func TestR1_FailoverSessionGoneAutoRestartsUpload(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	srcPath := filepath.Join(home, "failover.bin")
	payload, wantSHA := randomBytes(t, xferChunk*2+4096)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	var wiped atomic.Bool
	client := xferPushClient{
		prefix: uploadXferPath,
		do: func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
			if method == http.MethodPut && strings.Contains(path, "offset="+strconv.Itoa(xferChunk)) && wiped.CompareAndSwap(false, true) {
				// Simulate HA failover: new primary has no .xfer/ staging state!
				_ = os.RemoveAll(filepath.Join(home, ".xfer"))
			}
			req, err := http.NewRequestWithContext(ctx, method, ts.URL+path, body)
			if err != nil {
				return nil, err
			}
			if size >= 0 {
				req.ContentLength = size
			}
			req.Header.Set("Authorization", "Bearer tok")
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			return ts.Client().Do(req)
		},
	}

	res, err := client.pushFile(context.Background(), srcPath, "fo-key", "failover.bin", wantSHA)
	if err != nil {
		t.Fatalf("pushFile failed after simulated failover session loss: %v", err)
	}
	outPath, _ := res["path"].(string)
	if outPath == "" || sha256File(t, outPath) != wantSHA {
		t.Fatalf("restarted upload hash mismatch: path=%q", outPath)
	}
}

// P1-2 (forwarded Hub -> Node): Hub strips spoofed X-Duomu-Xfer-Owner header
// and injects authenticated principal so browser A and B cannot collide or
// hijack each other's upload sessions on a remote Node.
func TestR1_P1_2_ForwardedHubToNodePrincipalIsolation(t *testing.T) {
	home := t.TempDir()
	nodeHome := t.TempDir()
	bindXferTestHome(t, home)

	nodeSrv := &Server{node: true, home: nodeHome, dataDir: nodeHome}
	nodeTS := httptest.NewServer(nodeSrv.NodeRoutes())
	defer nodeTS.Close()

	nodeClient := &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			u := *req.URL
			parsed, _ := http.NewRequest(req.Method, nodeTS.URL+u.RequestURI(), req.Body)
			parsed = parsed.WithContext(req.Context())
			parsed.Header = req.Header.Clone()
			parsed.ContentLength = req.ContentLength
			return nodeTS.Client().Do(parsed)
		}),
	}
	herdr := &Herdr{remote: map[string]*Machine{}}
	herdr.attach(&Machine{ID: "node-1", Name: "node-1", Online: true, xferUploads: true, client: nodeClient})

	tokA := "fwd-tok-A-" + randomToken()[:16]
	tokB := "fwd-tok-B-" + randomToken()[:16]
	devA := &Device{ID: "fwdA", Kind: "browser", Name: "A", Hash: hashToken(tokA)}
	devB := &Device{ID: "fwdB", Kind: "browser", Name: "B", Hash: hashToken(tokB)}
	auth := &Auth{master: "master-tok", devices: map[string]*Device{devA.Hash: devA, devB.Hash: devB}, codes: map[string]pairCode{}}
	hubSrv := &Server{token: "master-tok", home: home, dataDir: home, auths: auth, herdr: herdr}
	hubTS := httptest.NewServer(hubSrv.Routes())
	defer hubTS.Close()

	payload, wantSHA := randomBytes(t, xferChunk+4096)
	c0Sum := sha256.Sum256(payload[:xferChunk])
	c0Hex := hex.EncodeToString(c0Sum[:])
	createBody, _ := json.Marshal(map[string]any{"key": "fwd-shared", "name": "fwd.bin", "size": len(payload), "sha256": wantSHA})

	doAs := func(tok, method, path string, body io.Reader, hdrs map[string]string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, hubTS.URL+path, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := hubTS.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	resp, b := doAs(tokA, http.MethodPost, "/api/uploads/xfer/sessions?machine=node-1", bytes.NewReader(createBody), map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("fwd A create: %d %s", resp.StatusCode, b)
	}
	var sessA struct{ ID string }
	_ = json.Unmarshal(b, &sessA)

	resp, b = doAs(tokA, http.MethodPut, "/api/uploads/xfer/sessions/"+sessA.ID+"?machine=node-1&offset=0", bytes.NewReader(payload[:xferChunk]), map[string]string{
		"Content-Type": "application/octet-stream",
		xferHashHeader: c0Hex,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("fwd A put: %d %s", resp.StatusCode, b)
	}

	// Browser B tries to spoof X-Duomu-Xfer-Owner to hijack A's forwarded session.
	resp, b = doAs(tokB, http.MethodGet, "/api/uploads/xfer/sessions/"+sessA.ID+"?machine=node-1", nil, map[string]string{
		xferOwnerHeader: "device:fwdA",
	})
	if resp.StatusCode == 200 {
		t.Fatalf("browser B spoofed owner header and accessed A's node session: %s", b)
	}
}
