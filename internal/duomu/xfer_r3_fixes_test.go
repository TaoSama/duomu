package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// R3: Equal-length source rewrite after chunk 2 headers + final HEAD 503 must
// fail on round 1, continue failing on round 2 (never returning nil with 0 new
// requests and delivering spliced [1,3]), and after HEAD recovers (even across
// a simulated process restart) discard staging and re-pull the clean [2,3].
func TestR3_PullFullStagingReverifiesAfterHead503(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)

	size := xferChunk * 2
	srcPath := filepath.Join(home, "r3-drift-503.bin")

	v1 := bytes.Repeat([]byte{1}, size)
	v2 := bytes.Repeat([]byte{1}, size)
	v2[100000] = 2           // chunk 0 (unsampled offset)
	v2[xferChunk+100000] = 3 // chunk 1 (unsampled offset)
	sum2 := sha256.Sum256(v2)
	wantSHA2 := hex.EncodeToString(sum2[:])

	spliced := append(append([]byte(nil), v1[:xferChunk]...), v2[xferChunk:]...)
	sumSpliced := sha256.Sum256(spliced)
	splicedSHA := hex.EncodeToString(sumSpliced[:])

	if err := os.WriteFile(srcPath, v1, 0o600); err != nil {
		t.Fatal(err)
	}

	var head503 atomic.Bool
	head503.Store(true)
	var mutated atomic.Bool
	var getCalls atomic.Int32
	var headCalls atomic.Int32

	s := &Server{token: "tok", home: home, dataDir: home}
	var activeMux atomic.Value
	activeMux.Store(s.Routes())

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux := activeMux.Load().(http.Handler)
		if r.Method == http.MethodHead {
			headCalls.Add(1)
			if head503.Load() {
				http.Error(w, "temporary outage", http.StatusServiceUnavailable)
				return
			}
			mux.ServeHTTP(w, r)
			return
		}
		getCalls.Add(1)
		if r.Method == http.MethodGet && strings.HasPrefix(r.Header.Get("Range"), "bytes="+strconv.Itoa(xferChunk)+"-") && mutated.CompareAndSwap(false, true) {
			// Strip X-Duomu-SHA256 (async hash still in progress) and mutate the
			// source file in-place right after 206 headers have been sent.
			mw := &onHeaderWriter{
				ResponseWriter: &stripHeaderWriter{ResponseWriter: w, strip: xferFileHashHeader},
				onWriteHeader: func() {
					f, err := os.OpenFile(srcPath, os.O_WRONLY, 0)
					if err == nil {
						_, _ = f.WriteAt([]byte{2}, 100000)
						_, _ = f.WriteAt([]byte{3}, int64(xferChunk+100000))
						_ = f.Close()
					}
				},
			}
			mux.ServeHTTP(mw, r)
			return
		}
		sw := &stripHeaderWriter{ResponseWriter: w, strip: xferFileHashHeader}
		mux.ServeHTTP(sw, r)
	}))
	defer ts.Close()

	newAuthClient := func() *http.Client {
		return &http.Client{
			Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				req = req.Clone(req.Context())
				req.Header.Set("Authorization", "Bearer tok")
				return ts.Client().Transport.RoundTrip(req)
			}),
		}
	}

	stageDir := filepath.Join(home, ".xfer", "copy")
	pullURL := ts.URL + "/api/file?download=1&path=" + srcPath

	// Round 1: chunk 0 gets [1], chunk 1 header sent then file rewritten to [2,3],
	// chunk 1 reads [3], final HEAD returns 503 -> must fail and preserve staging.
	gotPart, _, _, err := xferPullToFile(context.Background(), newAuthClient(), pullURL, stageDir, "r3-503", xferUploadMax)
	if err == nil {
		_ = os.Remove(gotPart)
		t.Fatalf("round 1 succeeded despite final HEAD 503")
	}
	partPath, metaPath := xferPullKeys(stageDir, "r3-503", pullURL)
	if st, serr := os.Stat(partPath); serr != nil || st.Size() != int64(size) {
		t.Fatalf("round 1 should preserve full-length staging part: stat=%v err=%v", st, serr)
	}
	if _, merr := os.Stat(metaPath); merr != nil {
		t.Fatalf("round 1 should preserve pull metadata: %v", merr)
	}
	if got := sha256File(t, partPath); got != splicedSHA {
		t.Fatalf("expected spliced [1,3] in staging before recovery, got %s want %s", got, splicedSHA)
	}

	// Round 2: HEAD is still 503 -> must still probe source and FAIL, never
	// returning nil with 0 requests and delivering spliced [1,3].
	getsBefore := getCalls.Load()
	headsBefore := headCalls.Load()
	gotPart, _, gotSHA, err := xferPullToFile(context.Background(), newAuthClient(), pullURL, stageDir, "r3-503", xferUploadMax)
	if err == nil {
		_ = os.Remove(gotPart)
		t.Fatalf("round 2 falsely succeeded (spliced=%v, newGET=%d, newHEAD=%d) while HEAD was still 503",
			gotSHA == splicedSHA, getCalls.Load()-getsBefore, headCalls.Load()-headsBefore)
	}
	if headCalls.Load() <= headsBefore {
		t.Fatalf("round 2 did not re-verify source with HEAD (newHEAD=%d)", headCalls.Load()-headsBefore)
	}

	// Round 3: Simulate process restart (fresh Server with empty hash cache +
	// fresh http.Client) and HEAD recovers -> must detect mismatch, discard
	// [1,3], re-pull cleanly, and return exact [2,3].
	restarted := &Server{token: "tok", home: home, dataDir: home}
	activeMux.Store(restarted.Routes())
	head503.Store(false)

	var gotSize int64
	gotPart, gotSize, gotSHA, err = xferPullToFile(context.Background(), newAuthClient(), pullURL, stageDir, "r3-503", xferUploadMax)
	if err != nil {
		t.Fatalf("round 3 after restart+HEAD recovery failed: %v", err)
	}
	defer os.Remove(gotPart)
	if gotSize != int64(size) || gotSHA != wantSHA2 || sha256File(t, gotPart) != wantSHA2 {
		t.Fatalf("round 3 delivered wrong content: size=%d sha=%s fileSHA=%s want=%s",
			gotSize, gotSHA, sha256File(t, gotPart), wantSHA2)
	}
}

// R3: Process-restart recovery of full-length and partial staging files,
// including pre-upgrade metadata without new flags and legacy servers.
func TestR3_PullResumedAfterRestartAndLegacyCompat(t *testing.T) {
	t.Run("RestartVerifiesUnchangedFullStagingWithoutRePullingChunks", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)

		size := xferChunk * 2
		srcPath := filepath.Join(home, "unchanged.bin")
		payload, wantSHA := randomBytes(t, size)
		if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}

		var head503 atomic.Bool
		head503.Store(true)
		var getCalls atomic.Int32
		var headCalls atomic.Int32

		s1 := &Server{token: "tok", home: home, dataDir: home}
		var activeMux atomic.Value
		activeMux.Store(s1.Routes())

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mux := activeMux.Load().(http.Handler)
			if r.Method == http.MethodHead {
				headCalls.Add(1)
				if head503.Load() {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				mux.ServeHTTP(w, r)
				return
			}
			getCalls.Add(1)
			sw := &stripHeaderWriter{ResponseWriter: w, strip: xferFileHashHeader}
			mux.ServeHTTP(sw, r)
		}))
		defer ts.Close()

		newClient := func() *http.Client {
			return &http.Client{
				Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					req = req.Clone(req.Context())
					req.Header.Set("Authorization", "Bearer tok")
					return ts.Client().Transport.RoundTrip(req)
				}),
			}
		}

		stageDir := filepath.Join(home, ".xfer", "copy")
		pullURL := ts.URL + "/api/file?download=1&path=" + srcPath

		// Round 1 pulls both chunks then fails on HEAD 503.
		if p, _, _, err := xferPullToFile(context.Background(), newClient(), pullURL, stageDir, "restart-ok", xferUploadMax); err == nil {
			_ = os.Remove(p)
			t.Fatalf("expected round 1 error on HEAD 503")
		}

		// Process restarts (fresh Server, fresh manager, fresh client), HEAD recovers.
		s2 := &Server{token: "tok", home: home, dataDir: home}
		activeMux.Store(s2.Routes())
		head503.Store(false)

		getsBefore := getCalls.Load()
		headsBefore := headCalls.Load()
		gotPart, gotSize, gotSHA, err := xferPullToFileManaged(context.Background(), &xferUploadManager{}, newClient(), pullURL, stageDir, "restart-ok", xferUploadMax)
		if err != nil {
			t.Fatalf("restart verify failed: %v", err)
		}
		defer os.Remove(gotPart)
		if gotSize != int64(size) || gotSHA != wantSHA || sha256File(t, gotPart) != wantSHA {
			t.Fatalf("wrong content after restart verify: got=%s want=%s", gotSHA, wantSHA)
		}
		if headCalls.Load() <= headsBefore {
			t.Fatalf("expected HEAD verification after restart")
		}
		if getCalls.Load() != getsBefore {
			t.Fatalf("unchanged full staging should verify via HEAD without re-pulling GET chunks (newGET=%d)", getCalls.Load()-getsBefore)
		}
	})

	t.Run("RestartWithPreUpgradeLegacyMetaStillVerifiesFullStaging", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)

		size := xferChunk * 2
		srcPath := filepath.Join(home, "legacy-meta.bin")
		v1 := bytes.Repeat([]byte{4}, size)
		v2 := bytes.Repeat([]byte{4}, size)
		v2[12345] = 5
		v2[xferChunk+12345] = 6
		sum2 := sha256.Sum256(v2)
		wantSHA2 := hex.EncodeToString(sum2[:])
		if err := os.WriteFile(srcPath, v2, 0o600); err != nil {
			t.Fatal(err)
		}

		var head503 atomic.Bool
		head503.Store(true)
		s := &Server{token: "tok", home: home, dataDir: home}
		mux := s.Routes()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead && head503.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			mux.ServeHTTP(w, r)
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
		if err := os.MkdirAll(stageDir, 0o700); err != nil {
			t.Fatal(err)
		}
		pullURL := ts.URL + "/api/file?download=1&path=" + srcPath
		partPath, metaPath := xferPullKeys(stageDir, "legacy-meta", pullURL)

		// Plant a full-length spliced [v1[0], v2[1]] staging file with an OLD
		// .pull.json schema (no modern/used_range/pending_verify fields).
		spliced := append(append([]byte(nil), v1[:xferChunk]...), v2[xferChunk:]...)
		if err := os.WriteFile(partPath, spliced, 0o600); err != nil {
			t.Fatal(err)
		}
		c0 := sha256.Sum256(spliced[:xferChunk])
		c1 := sha256.Sum256(spliced[xferChunk:])
		legacyMeta, _ := json.Marshal(map[string]any{
			"etag":         `"stale-etag"`,
			"size":         size,
			"chunk_hashes": []string{hex.EncodeToString(c0[:]), hex.EncodeToString(c1[:])},
			"updated_at":   time.Now(),
		})
		if err := os.WriteFile(metaPath, legacyMeta, 0o600); err != nil {
			t.Fatal(err)
		}

		// While HEAD is 503, must refuse to deliver unverified full staging.
		if p, _, _, err := xferPullToFile(context.Background(), authClient, pullURL, stageDir, "legacy-meta", xferUploadMax); err == nil {
			_ = os.Remove(p)
			t.Fatalf("legacy-meta full staging was delivered without source verification during HEAD 503")
		}

		// Once HEAD recovers, must detect mismatch and re-pull clean v2.
		head503.Store(false)
		gotPart, gotSize, gotSHA, err := xferPullToFile(context.Background(), authClient, pullURL, stageDir, "legacy-meta", xferUploadMax)
		if err != nil {
			t.Fatalf("recovery from legacy-meta failed: %v", err)
		}
		defer os.Remove(gotPart)
		if gotSize != int64(size) || gotSHA != wantSHA2 || sha256File(t, gotPart) != wantSHA2 {
			t.Fatalf("wrong content after legacy-meta recovery: got=%s want=%s", gotSHA, wantSHA2)
		}
	})

	t.Run("LegacyServerWithoutHeadOrXferHeaderRemainsCompatible", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)

		size := xferChunk + 64*1024
		payload, wantSHA := randomBytes(t, size)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("ETag", `"legacy-v1"`)
			http.ServeContent(w, r, "legacy.bin", time.Unix(1700000000, 0), bytes.NewReader(payload))
		}))
		defer ts.Close()

		stageDir := filepath.Join(home, ".xfer", "copy")
		gotPart, gotSize, gotSHA, err := xferPullToFile(context.Background(), ts.Client(), ts.URL+"/legacy.bin", stageDir, "legacy-srv", xferUploadMax)
		if err != nil {
			t.Fatalf("legacy server without HEAD/X-Duomu-Xfer should remain compatible, got: %v", err)
		}
		defer os.Remove(gotPart)
		if gotSize != int64(size) || gotSHA != wantSHA || sha256File(t, gotPart) != wantSHA {
			t.Fatalf("legacy server payload mismatch: got=%s want=%s", gotSHA, wantSHA)
		}
	})

	t.Run("RestartHalfwayPreservesModernAndPendingVerify", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)

		size := xferChunk * 2
		srcPath := filepath.Join(home, "halfway.bin")
		payload, wantSHA := randomBytes(t, size)
		if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
			t.Fatal(err)
		}

		var dropChunk2 atomic.Bool
		dropChunk2.Store(true)
		var head405 atomic.Bool
		head405.Store(true)

		s := &Server{token: "tok", home: home, dataDir: home}
		mux := s.Routes()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				if head405.Load() {
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				mux.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(r.Header.Get("Range"), "bytes="+strconv.Itoa(xferChunk)+"-") {
				if dropChunk2.Load() {
					http.Error(w, "disconnect", http.StatusBadRequest)
					return
				}
				// Strip both X-Duomu-Xfer and X-Duomu-SHA256 on resumed chunk 2
				// to prove sourceModern persisted from chunk 1 across restart.
				sw := &stripHeaderWriter{
					ResponseWriter: &stripHeaderWriter{ResponseWriter: w, strip: xferCapHeader},
					strip:          xferFileHashHeader,
				}
				mux.ServeHTTP(sw, r)
				return
			}
			sw := &stripHeaderWriter{ResponseWriter: w, strip: xferFileHashHeader}
			mux.ServeHTTP(sw, r)
		}))
		defer ts.Close()

		newClient := func() *http.Client {
			return &http.Client{
				Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					req = req.Clone(req.Context())
					req.Header.Set("Authorization", "Bearer tok")
					return ts.Client().Transport.RoundTrip(req)
				}),
			}
		}

		stageDir := filepath.Join(home, ".xfer", "copy")
		pullURL := ts.URL + "/api/file?download=1&path=" + srcPath

		// Round 1 finishes chunk 0 (persisting modern=true), fails on chunk 1.
		if p, _, _, err := xferPullToFile(context.Background(), newClient(), pullURL, stageDir, "halfway", xferUploadMax); err == nil {
			_ = os.Remove(p)
			t.Fatalf("expected round 1 error on chunk 2 failure")
		}

		// Round 2 resumes chunk 1 after restart; because modern=true persisted,
		// a 405 HEAD must be rejected rather than silently downgraded to legacy.
		dropChunk2.Store(false)
		if p, _, _, err := xferPullToFile(context.Background(), newClient(), pullURL, stageDir, "halfway", xferUploadMax); err == nil {
			_ = os.Remove(p)
			t.Fatalf("resumed modern pull silently succeeded when HEAD returned 405")
		}

		// Round 3: HEAD recovers -> full staging verifies and delivers cleanly.
		head405.Store(false)
		gotPart, gotSize, gotSHA, err := xferPullToFile(context.Background(), newClient(), pullURL, stageDir, "halfway", xferUploadMax)
		if err != nil {
			t.Fatalf("round 3 recovery failed: %v", err)
		}
		defer os.Remove(gotPart)
		if gotSize != int64(size) || gotSHA != wantSHA || sha256File(t, gotPart) != wantSHA {
			t.Fatalf("halfway recovery mismatch: got=%s want=%s", gotSHA, wantSHA)
		}
	})
}

// R3 P1-2 (Go): Everyday attachments up to xferDirectUploadMax (16 MiB) take
// the single-shot direct upload path; truncated direct uploads fail without
// leaving partial destination or staging files, and retries succeed cleanly.
func TestR3_DirectUploadThresholdAndTruncatedBodyNoPartialFile(t *testing.T) {
	if xferDirectUploadMax < 8<<20 || xferDirectUploadMax >= maxUpload {
		t.Fatalf("xferDirectUploadMax = %d, want in [8 MiB, %d)", xferDirectUploadMax, maxUpload)
	}

	t.Run("ReplyFilesUsesDirectFor8MiBAndChunkedAboveThreshold", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home, ext: &extHost{home: home}}
		mux := s.Routes()

		var directCalls, xferCalls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/super/reply-files" {
				directCalls.Add(1)
			} else if strings.HasPrefix(r.URL.Path, replyFilesXferPath) {
				xferCalls.Add(1)
			}
			mux.ServeHTTP(w, r)
		}))
		defer ts.Close()
		if err := os.WriteFile(filepath.Join(home, "addr"), []byte(ts.URL), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}

		// 8 MiB everyday attachment -> single direct POST /api/super/reply-files.
		smallBuf, smallSHA := randomBytes(t, 8<<20)
		smallPath := filepath.Join(t.TempDir(), "photo-8m.bin")
		if err := os.WriteFile(smallPath, smallBuf, 0o600); err != nil {
			t.Fatal(err)
		}
		f1 := []map[string]string{{"name": "photo-8m.bin", "mime": "application/octet-stream", "path": smallPath}}
		if err := uploadReplyFiles(f1); err != nil {
			t.Fatalf("8 MiB uploadReplyFiles: %v", err)
		}
		if directCalls.Load() != 1 || xferCalls.Load() != 0 {
			t.Fatalf("8 MiB expected 1 direct & 0 xfer calls, got direct=%d xfer=%d", directCalls.Load(), xferCalls.Load())
		}
		if sha256File(t, filepath.Join(home, "ext-outbox", "staged", f1[0]["id"])) != smallSHA {
			t.Fatalf("8 MiB staged sha mismatch")
		}

		// > xferDirectUploadMax (16 MiB + 8 KiB) -> chunked /xfer/ path.
		bigBuf, bigSHA := randomBytes(t, int(xferDirectUploadMax)+8192)
		bigPath := filepath.Join(t.TempDir(), "archive-16m.bin")
		if err := os.WriteFile(bigPath, bigBuf, 0o600); err != nil {
			t.Fatal(err)
		}
		f2 := []map[string]string{{"name": "archive-16m.bin", "mime": "application/octet-stream", "path": bigPath}}
		if err := uploadReplyFiles(f2); err != nil {
			t.Fatalf("16 MiB+ uploadReplyFiles: %v", err)
		}
		if xferCalls.Load() == 0 {
			t.Fatalf("expected >16 MiB reply file to use chunked xfer route")
		}
		if sha256File(t, filepath.Join(home, "ext-outbox", "staged", f2[0]["id"])) != bigSHA {
			t.Fatalf("16 MiB+ staged sha mismatch")
		}
	})

	t.Run("DirectUploadTruncatedBodyLeavesNoPartialAndRetrySucceeds", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}

		// Declared Content-Length=1024 but body terminates after 200 bytes.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/uploads?name=cut.bin", bytes.NewReader(bytes.Repeat([]byte("a"), 200)))
		req.ContentLength = 1024
		s.upload(rec, req)
		if rec.Code == http.StatusOK {
			t.Fatalf("truncated direct upload unexpectedly returned 200: %s", rec.Body.String())
		}
		if n := countXferFiles(filepath.Join(home, "uploads")); n != 0 {
			t.Fatalf("truncated direct upload left %d partial files in uploads/", n)
		}
		if n := countXferFiles(filepath.Join(home, ".xfer", "uploads")); n != 0 {
			t.Fatalf("truncated direct upload left %d temp files in .xfer/uploads/", n)
		}

		// Retry with complete body succeeds and publishes exact content.
		full := bytes.Repeat([]byte("b"), 1024)
		wantSum := sha256.Sum256(full)
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/api/uploads?name=cut.bin", bytes.NewReader(full))
		req2.ContentLength = int64(len(full))
		s.upload(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("retry direct upload failed: %d %s", rec2.Code, rec2.Body.String())
		}
		var out struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		}
		if err := json.Unmarshal(rec2.Body.Bytes(), &out); err != nil || out.Size != int64(len(full)) {
			t.Fatalf("unexpected retry output: %s err=%v", rec2.Body.String(), err)
		}
		if sha256File(t, out.Path) != hex.EncodeToString(wantSum[:]) {
			t.Fatalf("retry direct upload hash mismatch")
		}
	})
}
