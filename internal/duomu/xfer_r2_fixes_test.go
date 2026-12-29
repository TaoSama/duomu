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
	"sync/atomic"
	"testing"
	"time"
)

// R2 P1-1 (Go): Committed upload session replay must reject requests whose
// full-file SHA-256 differs from the committed artifact.
func TestR2_P1_1_CommittedSessionRejectsMismatchedSHA(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	size := xferChunk * 2
	fileA := bytes.Repeat([]byte{1}, size)
	fileB := bytes.Repeat([]byte{1}, size)
	fileB[100000] = 2
	fileB[5000000] = 3
	sumA := sha256.Sum256(fileA)
	shaA := hex.EncodeToString(sumA[:])
	sumB := sha256.Sum256(fileB)
	shaB := hex.EncodeToString(sumB[:])

	doJSON := func(method, path string, body any) (*http.Response, []byte) {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, out
	}

	// Browser A creates session without upfront SHA (web path), uploads and commits fileA.
	resp, b := doJSON(http.MethodPost, "/api/uploads/xfer/sessions", map[string]any{
		"key":  "shared-fp",
		"name": "same.bin",
		"size": size,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("create A = %d %s", resp.StatusCode, b)
	}
	var sess struct{ ID string }
	_ = json.Unmarshal(b, &sess)

	for off := 0; off < size; off += xferChunk {
		chunk := fileA[off : off+xferChunk]
		csum := sha256.Sum256(chunk)
		req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset="+strconv.Itoa(off), bytes.NewReader(chunk))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(xferHashHeader, hex.EncodeToString(csum[:]))
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("put %d = %d", off, r.StatusCode)
		}
	}
	resp, b = doJSON(http.MethodPost, "/api/uploads/xfer/sessions/"+sess.ID+"/commit", map[string]any{"sha256": shaA})
	if resp.StatusCode != 200 {
		t.Fatalf("commit A = %d %s", resp.StatusCode, b)
	}

	// Browser B attempts to commit the same session with fileB's SHA -> must be rejected (422), NOT return A's result!
	resp, b = doJSON(http.MethodPost, "/api/uploads/xfer/sessions/"+sess.ID+"/commit", map[string]any{"sha256": shaB})
	if resp.StatusCode == 200 {
		t.Fatalf("committed session returned fileA result for mismatched shaB: %s", b)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("commit mismatch status = %d %s, want 422", resp.StatusCode, b)
	}
}

// R2 P1-2 (Go): Mid-download source modification (even at unsampled bytes) or
// failed final HEAD sha256 check must never silently deliver mixed bytes.
func TestR2_P1_2_PullRejectsVersionDriftAndMissingFinalSHA(t *testing.T) {
	t.Run("VersionDriftDuringSecondChunk", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		size := xferChunk * 2
		srcPath := filepath.Join(home, "drift.bin")

		v1 := bytes.Repeat([]byte{1}, size)
		v2 := bytes.Repeat([]byte{1}, size)
		v2[100000] = 2
		v2[5000000] = 3
		sum2 := sha256.Sum256(v2)
		wantSHA2 := hex.EncodeToString(sum2[:])
		if err := os.WriteFile(srcPath, v1, 0o600); err != nil {
			t.Fatal(err)
		}

		s1 := &Server{token: "tok", home: home, dataDir: home}
		s2 := &Server{token: "tok", home: home, dataDir: home} // empty hash cache simulating restart
		mux1 := s1.Routes()
		mux2 := s2.Routes()

		var mutated atomic.Bool
		var chunkCalls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.Header.Get("Range"), "bytes="+strconv.Itoa(xferChunk)+"-") && mutated.CompareAndSwap(false, true) {
				// Intercept WriteHeader on s2 so file is modified in-place after 206 headers are computed.
				mw := &onHeaderWriter{
					ResponseWriter: w,
					onWriteHeader: func() {
						f, err := os.OpenFile(srcPath, os.O_WRONLY, 0)
						if err == nil {
							_, _ = f.WriteAt([]byte{2}, 100000)
							_, _ = f.WriteAt([]byte{3}, 5000000)
							_ = f.Close()
						}
					},
				}
				mux2.ServeHTTP(mw, r)
				return
			}
			if r.Method == http.MethodGet && chunkCalls.Add(1) > 1 {
				mux2.ServeHTTP(w, r)
				return
			}
			mux1.ServeHTTP(w, r)
		}))
		defer ts.Close()

		authClient := &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				req = req.Clone(req.Context())
				req.Header.Set("Authorization", "Bearer tok")
				return ts.Client().Transport.RoundTrip(req)
			}),
		}

		stageDir := filepath.Join(home, ".xfer", "copy")
		pullURL := ts.URL + "/api/file?download=1&path=" + srcPath
		gotPart, gotSize, gotSHA, err := xferPullToFile(context.Background(), authClient, pullURL, stageDir, "r2-drift", xferUploadMax)
		if err != nil {
			t.Fatalf("expected clean retry to v2 after drift, got err: %v", err)
		}
		defer os.Remove(gotPart)
		if gotSize != int64(size) || gotSHA != wantSHA2 || sha256File(t, gotPart) != wantSHA2 {
			t.Fatalf("delivered mixed/stale bytes! gotSHA=%s wantSHA2=%s", gotSHA, wantSHA2)
		}
	})

	t.Run("FinalHeadNetworkErrorFailsInsteadOfDelivering", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		size := xferChunk * 2
		srcPath := filepath.Join(home, "headfail.bin")
		payload := bytes.Repeat([]byte{7}, size)
		if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}

		s := &Server{token: "tok", home: home, dataDir: home}
		mux := s.Routes()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead && r.URL.Query().Get("sha256") == "1" {
				http.Error(w, "temporary outage", http.StatusServiceUnavailable)
				return
			}
			// Strip X-Duomu-SHA256 from GET responses (simulating async hash still in progress).
			sw := &stripHeaderWriter{ResponseWriter: w, strip: xferFileHashHeader}
			mux.ServeHTTP(sw, r)
		}))
		defer ts.Close()

		authClient := &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				req = req.Clone(req.Context())
				req.Header.Set("Authorization", "Bearer tok")
				return ts.Client().Transport.RoundTrip(req)
			}),
		}

		stageDir := filepath.Join(home, ".xfer", "copy")
		pullURL := ts.URL + "/api/file?download=1&path=" + srcPath
		gotPart, _, _, err := xferPullToFile(context.Background(), authClient, pullURL, stageDir, "r2-headfail", xferUploadMax)
		if err == nil {
			_ = os.Remove(gotPart)
			t.Fatalf("xferPullToFile succeeded despite final HEAD ?sha256=1 failing with 503")
		}
		// Staging .part must be preserved on transient verification failure for later resume.
		partPath, _ := xferPullKeys(stageDir, "r2-headfail", pullURL)
		if st, serr := os.Stat(partPath); serr != nil || st.Size() != int64(size) {
			t.Fatalf("expected staging part preserved after transient HEAD failure: stat=%v err=%v", st, serr)
		}
	})
}

type onHeaderWriter struct {
	http.ResponseWriter
	fired         bool
	onWriteHeader func()
}

func (w *onHeaderWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if !w.fired {
		w.fired = true
		w.onWriteHeader()
	}
}

func (w *onHeaderWriter) Write(p []byte) (int, error) {
	if !w.fired {
		w.fired = true
		w.onWriteHeader()
	}
	return w.ResponseWriter.Write(p)
}

type stripHeaderWriter struct {
	http.ResponseWriter
	strip string
}

func (w *stripHeaderWriter) WriteHeader(code int) {
	w.Header().Del(w.strip)
	w.ResponseWriter.WriteHeader(code)
}

func (w *stripHeaderWriter) Write(p []byte) (int, error) {
	w.Header().Del(w.strip)
	return w.ResponseWriter.Write(p)
}

// R2 P1-3 (Go): Cross-device publish must stage a temp file in the destination
// directory and atomically link/rename it so the final destination path is
// never observable as a partial file.
func TestR2_P1_3_CrossDevicePublishNeverExposesPartialDestination(t *testing.T) {
	srcDir := t.TempDir()
	dstDir, err := os.MkdirTemp("/dev/shm", "duomu-r2-xdev-*")
	if err != nil {
		t.Skipf("/dev/shm unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dstDir) })

	const size = 32 << 20 // 32 MiB
	srcPath := filepath.Join(srcDir, "staged.part")
	payload := bytes.Repeat([]byte("X"), size)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	dstPath := filepath.Join(dstDir, "final.bin")

	// Confirm srcDir and dstDir are actually on different filesystems.
	if err := os.Link(srcPath, filepath.Join(dstDir, "probe-link")); err == nil {
		_ = os.Remove(filepath.Join(dstDir, "probe-link"))
		t.Skip("temp dir and /dev/shm share filesystem")
	}

	var partialSeen atomic.Int64
	partialSeen.Store(-1)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if fi, err := os.Stat(dstPath); err == nil && fi.Size() < size {
					partialSeen.Store(fi.Size())
					return
				}
			}
		}
	}()

	err = publishFileExclusive(srcPath, dstPath)
	close(stop)
	<-done
	if err != nil {
		t.Fatalf("publishFileExclusive cross-device failed: %v", err)
	}
	if seen := partialSeen.Load(); seen >= 0 {
		t.Fatalf("observed partial file at final destination %s: %d / %d bytes", dstPath, seen, size)
	}
	fi, err := os.Stat(dstPath)
	if err != nil || fi.Size() != size {
		t.Fatalf("final file invalid: fi=%v err=%v", fi, err)
	}
}

// R2 P1-4 (Go): Download ticket minted by browser A must reject logged-in
// browser B (and anonymous callers) WITHOUT consuming the ticket, so A can
// still redeem it cleanly.
func TestR2_P1_4_DownloadTicketRejectsOtherPrincipalWithoutConsuming(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	fPath := filepath.Join(home, "secret.bin")
	payload, wantSHA := randomBytes(t, xferChunk+4096)
	if err := os.WriteFile(fPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	tokA := "dl-tok-A-" + randomToken()[:16]
	tokB := "dl-tok-B-" + randomToken()[:16]
	devA := &Device{ID: "devA", Kind: "browser", Name: "Browser A", Hash: hashToken(tokA)}
	devB := &Device{ID: "devB", Kind: "browser", Name: "Browser B", Hash: hashToken(tokB)}
	auth := &Auth{
		master:  "master-tok",
		devices: map[string]*Device{devA.Hash: devA, devB.Hash: devB},
		codes:   map[string]pairCode{},
	}
	s := &Server{token: "master-tok", home: home, dataDir: home, auths: auth}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	// Browser A mints a ticket.
	mintBody, _ := json.Marshal(map[string]any{"path": fPath})
	reqMint, _ := http.NewRequest(http.MethodPost, ts.URL+downloadTicketMintPath, bytes.NewReader(mintBody))
	reqMint.Header.Set("Authorization", "Bearer "+tokA)
	reqMint.Header.Set("Content-Type", "application/json")
	respMint, err := ts.Client().Do(reqMint)
	if err != nil {
		t.Fatal(err)
	}
	var minted struct {
		URL    string `json:"url"`
		Ticket string `json:"ticket"`
	}
	_ = json.NewDecoder(respMint.Body).Decode(&minted)
	respMint.Body.Close()
	if respMint.StatusCode != 200 || minted.URL == "" {
		t.Fatalf("mint failed: status=%d url=%q", respMint.StatusCode, minted.URL)
	}

	// Browser B (independently authenticated via Cookie) tries to GET A's ticket -> MUST be rejected (403) without consuming!
	reqB, _ := http.NewRequest(http.MethodGet, ts.URL+minted.URL, nil)
	reqB.AddCookie(&http.Cookie{Name: cookieName, Value: tokB})
	respB, err := ts.Client().Do(reqB)
	if err != nil {
		t.Fatal(err)
	}
	respB.Body.Close()
	if respB.StatusCode == http.StatusOK {
		t.Fatalf("browser B redeemed browser A's download ticket (got 200)")
	}
	if respB.StatusCode != http.StatusForbidden {
		t.Fatalf("browser B status = %d, want 403", respB.StatusCode)
	}

	// Anonymous caller with bare URL (no Cookie, no proof) -> MUST be rejected (403) without consuming!
	respAnon, err := ts.Client().Get(ts.URL + minted.URL)
	if err != nil {
		t.Fatal(err)
	}
	respAnon.Body.Close()
	if respAnon.StatusCode == http.StatusOK {
		t.Fatalf("anonymous caller redeemed browser A's download ticket (got 200)")
	}

	// Browser A now redeems its own ticket via Cookie GET -> MUST still succeed with 200 and full bytes!
	reqA, _ := http.NewRequest(http.MethodGet, ts.URL+minted.URL, nil)
	reqA.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
	respA, err := ts.Client().Do(reqA)
	if err != nil {
		t.Fatal(err)
	}
	gotA, _ := io.ReadAll(respA.Body)
	respA.Body.Close()
	sumA := sha256.Sum256(gotA)
	if respA.StatusCode != http.StatusOK || hex.EncodeToString(sumA[:]) != wantSHA {
		t.Fatalf("browser A failed to redeem unconsumed ticket: status=%d len=%d", respA.StatusCode, len(gotA))
	}

	// Second use by A -> 404 (one-time).
	reqA2, _ := http.NewRequest(http.MethodGet, ts.URL+minted.URL, nil)
	reqA2.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
	respA2, err := ts.Client().Do(reqA2)
	if err != nil {
		t.Fatal(err)
	}
	respA2.Body.Close()
	if respA2.StatusCode != http.StatusNotFound {
		t.Fatalf("reused ticket status = %d, want 404", respA2.StatusCode)
	}
}

// R2 P1-6 (Go): Concurrent upload quota accounting must not double-count bytes
// already written to disk while a streaming PUT is still in-flight.
func TestR2_P1_6_QuotaDoesNotDoubleCountInFlightBytes(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	origQuota := xferStageQuota
	xferStageQuota = 9 << 20 // 9 MiB total -> fits TWO 4 MiB chunks (8 MiB < 9 MiB), fails if double-counted (12 MiB > 9 MiB)
	t.Cleanup(func() { xferStageQuota = origQuota })

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	chunkA := bytes.Repeat([]byte("A"), xferChunk)
	sumA := sha256.Sum256(chunkA)
	chunkB := bytes.Repeat([]byte("B"), xferChunk)
	sumB := sha256.Sum256(chunkB)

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

	idA := create("quota-a")
	idB := create("quota-b")

	// Stream all 4 MiB of chunk A to disk, then hold EOF open until B finishes its PUT.
	pr, pw := io.Pipe()
	aDone := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+idA+"?offset=0", pr)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(xferHashHeader, hex.EncodeToString(sumA[:]))
		resp, err := ts.Client().Do(req)
		if err != nil {
			aDone <- -1
			return
		}
		resp.Body.Close()
		aDone <- resp.StatusCode
	}()

	if _, err := pw.Write(chunkA); err != nil {
		t.Fatal(err)
	}
	// Wait until all 4 MiB of A's chunk have landed on disk while PUT A is still waiting for EOF.
	stageDir := filepath.Join(home, ".xfer", "uploads")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if dirFilesSize(stageDir) >= xferChunk {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Now B requests 4 MiB while 5 MiB of quota remains -> MUST succeed with 200, NOT 507!
	reqB, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+idB+"?offset=0", bytes.NewReader(chunkB))
	reqB.Header.Set("Authorization", "Bearer tok")
	reqB.Header.Set(xferHashHeader, hex.EncodeToString(sumB[:]))
	respB, err := ts.Client().Do(reqB)
	if err != nil {
		_ = pw.Close()
		t.Fatal(err)
	}
	bodyB, _ := io.ReadAll(respB.Body)
	respB.Body.Close()
	_ = pw.Close()
	codeA := <-aDone
	if codeA != 200 {
		t.Fatalf("PUT A status = %d, want 200", codeA)
	}
	if respB.StatusCode != 200 {
		t.Fatalf("PUT B falsely rejected by double-counted quota: status=%d %s", respB.StatusCode, bodyB)
	}
}

// R2 P2-1 (Go): Losing a commit response and hitting a transient 404 before
// recreating the session with full SHA should deduplicate to the same artifact
// instead of publishing duplicate files.
func TestR2_P2_1_LostCommitReceiptThen404DeduplicatesBySHA(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	size := xferChunk + 4096
	payload, wantSHA := randomBytes(t, size)

	doJSON := func(method, path string, body any) (*http.Response, []byte) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, out
	}

	// First upload creates without upfront SHA (like web client), uploads, commits.
	_, b1 := doJSON(http.MethodPost, "/api/uploads/xfer/sessions", map[string]any{"key": "fp-1", "name": "dup.bin", "size": size})
	var s1 struct{ ID string }
	_ = json.Unmarshal(b1, &s1)
	for off := 0; off < size; off += xferChunk {
		end := min(off+xferChunk, size)
		chunk := payload[off:end]
		csum := sha256.Sum256(chunk)
		req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+s1.ID+"?offset="+strconv.Itoa(off), bytes.NewReader(chunk))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(xferHashHeader, hex.EncodeToString(csum[:]))
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
	}
	respC, bC := doJSON(http.MethodPost, "/api/uploads/xfer/sessions/"+s1.ID+"/commit", map[string]any{"sha256": wantSHA})
	if respC.StatusCode != 200 {
		t.Fatalf("first commit = %d %s", respC.StatusCode, bC)
	}
	var res1 struct{ Path string }
	_ = json.Unmarshal(bC, &res1)

	// Client lost receipt, now recreates session with same key + now-known full SHA256.
	// Server must return committed=true with the SAME published path instead of creating a duplicate upload!
	resp2, b2 := doJSON(http.MethodPost, "/api/uploads/xfer/sessions", map[string]any{
		"key":    "fp-1",
		"name":   "dup.bin",
		"size":   size,
		"sha256": wantSHA,
	})
	if resp2.StatusCode != 200 {
		t.Fatalf("recreate = %d %s", resp2.StatusCode, b2)
	}
	var sess2 struct {
		Committed bool           `json:"committed"`
		Result    map[string]any `json:"result"`
	}
	_ = json.Unmarshal(b2, &sess2)
	if !sess2.Committed || sess2.Result["path"] != res1.Path {
		t.Fatalf("expected deduplicated committed result %q, got committed=%v result=%v", res1.Path, sess2.Committed, sess2.Result)
	}
}
