package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestXferStorageErrorsReturn507Or500Not422(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod read-only tests require non-root user")
	}

	t.Run("PutChunkIOErrorReturns500WithoutPathLeak", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		defer ts.Close()

		payload := []byte("hello chunk io error")
		sum := sha256.Sum256(payload)
		sha := hex.EncodeToString(sum[:])

		createBody, _ := json.Marshal(map[string]any{"key": "put-io", "name": "a.bin", "size": len(payload), "sha256": sha})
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
		if resp.StatusCode != http.StatusOK || sess.ID == "" {
			t.Fatalf("create = %d id=%q", resp.StatusCode, sess.ID)
		}

		stageDir, err := uploadStageDir()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stageDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(stageDir, 0o700) })

		putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload))
		putReq.Header.Set("Authorization", "Bearer tok")
		putReq.Header.Set(xferHashHeader, sha)
		putResp, err := ts.Client().Do(putReq)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(putResp.Body)
		putResp.Body.Close()

		if putResp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("PUT I/O error status = %d body=%s, want 500", putResp.StatusCode, body)
		}
		if strings.Contains(string(body), home) {
			t.Fatalf("PUT I/O error leaked local path: %s", body)
		}
	})

	t.Run("CommitVerifyIOErrorReturns500WithoutPathLeak", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		defer ts.Close()

		payload := []byte("hello commit io error")
		sum := sha256.Sum256(payload)
		sha := hex.EncodeToString(sum[:])

		createBody, _ := json.Marshal(map[string]any{"key": "commit-io", "name": "b.bin", "size": len(payload), "sha256": sha})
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

		putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload))
		putReq.Header.Set("Authorization", "Bearer tok")
		putReq.Header.Set(xferHashHeader, sha)
		putResp, err := ts.Client().Do(putReq)
		if err != nil {
			t.Fatal(err)
		}
		putResp.Body.Close()
		if putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT = %d", putResp.StatusCode)
		}

		stageDir, err := uploadStageDir()
		if err != nil {
			t.Fatal(err)
		}
		parts, _ := filepath.Glob(filepath.Join(stageDir, "*.part"))
		if len(parts) != 1 {
			t.Fatalf("expected 1 part file, got %v", parts)
		}
		if err := os.Chmod(parts[0], 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parts[0], 0o600) })

		commitBody, _ := json.Marshal(map[string]any{"sha256": sha})
		cReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"/commit", bytes.NewReader(commitBody))
		cReq.Header.Set("Authorization", "Bearer tok")
		cReq.Header.Set("Content-Type", "application/json")
		cResp, err := ts.Client().Do(cReq)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(cResp.Body)
		cResp.Body.Close()

		if cResp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("commit I/O error status = %d body=%s, want 500", cResp.StatusCode, body)
		}
		if strings.Contains(string(body), home) {
			t.Fatalf("commit I/O error leaked local path: %s", body)
		}
	})

	t.Run("CommitPublishENOSPCReturns507WithoutPathLeak", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		stageDir := filepath.Join(home, ".xfer", "uploads")
		cfg := xferUploadConfig{
			scope:    "uploads",
			stageDir: func() (string, error) { return stageDir, nil },
			limit:    func() int64 { return xferUploadMax },
			publish: func(partPath string, meta xferSessionMeta, finalSHA string) (map[string]any, error) {
				return nil, &os.PathError{Op: "write", Path: filepath.Join(home, "secret-target.bin"), Err: syscall.ENOSPC}
			},
		}
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.serveXferUpload(w, r, uploadXferPath, cfg)
		}))
		defer ts.Close()

		payload := []byte("hello enospc")
		sum := sha256.Sum256(payload)
		sha := hex.EncodeToString(sum[:])

		createBody, _ := json.Marshal(map[string]any{"key": "enospc-pub", "name": "c.bin", "size": len(payload), "sha256": sha})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+uploadXferPath+"sessions", bytes.NewReader(createBody))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var sess struct{ ID string }
		_ = json.NewDecoder(resp.Body).Decode(&sess)
		resp.Body.Close()

		putReq, _ := http.NewRequest(http.MethodPut, ts.URL+uploadXferPath+"sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload))
		putReq.Header.Set("Authorization", "Bearer tok")
		putReq.Header.Set(xferHashHeader, sha)
		putResp, err := ts.Client().Do(putReq)
		if err != nil {
			t.Fatal(err)
		}
		putResp.Body.Close()
		if putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT = %d", putResp.StatusCode)
		}

		commitBody, _ := json.Marshal(map[string]any{"sha256": sha})
		cReq, _ := http.NewRequest(http.MethodPost, ts.URL+uploadXferPath+"sessions/"+sess.ID+"/commit", bytes.NewReader(commitBody))
		cReq.Header.Set("Authorization", "Bearer tok")
		cReq.Header.Set("Content-Type", "application/json")
		cResp, err := ts.Client().Do(cReq)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(cResp.Body)
		cResp.Body.Close()

		if cResp.StatusCode != http.StatusInsufficientStorage {
			t.Fatalf("commit ENOSPC status = %d body=%s, want 507", cResp.StatusCode, body)
		}
		if strings.Contains(string(body), home) {
			t.Fatalf("commit ENOSPC leaked local path: %s", body)
		}
	})

	t.Run("ChecksumMismatchStillReturns422", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		defer ts.Close()

		payload := []byte("hello checksum")
		sum := sha256.Sum256(payload)
		sha := hex.EncodeToString(sum[:])
		badSHA := strings.Repeat("0", 64)

		createBody, _ := json.Marshal(map[string]any{"key": "cksum", "name": "d.bin", "size": len(payload)})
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

		// Wrong chunk checksum -> 422
		putBad, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload))
		putBad.Header.Set("Authorization", "Bearer tok")
		putBad.Header.Set(xferHashHeader, badSHA)
		rBad, err := ts.Client().Do(putBad)
		if err != nil {
			t.Fatal(err)
		}
		rBad.Body.Close()
		if rBad.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("PUT bad checksum status = %d, want 422", rBad.StatusCode)
		}

		// Valid chunk then wrong file checksum on commit -> 422
		putOK, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(payload))
		putOK.Header.Set("Authorization", "Bearer tok")
		putOK.Header.Set(xferHashHeader, sha)
		rOK, err := ts.Client().Do(putOK)
		if err != nil {
			t.Fatal(err)
		}
		rOK.Body.Close()
		if rOK.StatusCode != http.StatusOK {
			t.Fatalf("PUT valid = %d", rOK.StatusCode)
		}

		commitBody, _ := json.Marshal(map[string]any{"sha256": badSHA})
		cReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"/commit", bytes.NewReader(commitBody))
		cReq.Header.Set("Authorization", "Bearer tok")
		cReq.Header.Set("Content-Type", "application/json")
		cResp, err := ts.Client().Do(cReq)
		if err != nil {
			t.Fatal(err)
		}
		cResp.Body.Close()
		if cResp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("commit bad checksum status = %d, want 422", cResp.StatusCode)
		}
	})
}

func TestXferPushClientStopsImmediatelyOn507And500(t *testing.T) {
	for _, status := range []int{http.StatusInsufficientStorage, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			tmp := filepath.Join(t.TempDir(), "file.bin")
			if err := os.WriteFile(tmp, []byte("test payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			var putCalls atomic.Int32
			client := xferPushClient{
				prefix: uploadXferPath,
				do: func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
					if method == http.MethodPost && strings.HasSuffix(path, "sessions") {
						b, _ := json.Marshal(map[string]any{"id": "0123456789abcdef0123456789abcdef", "offset": 0, "chunk_size": xferChunk})
						return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
					}
					if method == http.MethodPut {
						putCalls.Add(1)
						b, _ := json.Marshal(map[string]any{"error": "storage error"})
						return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
					}
					t.Fatalf("unexpected %s %s", method, path)
					return nil, nil
				},
			}
			_, err := client.pushFile(context.Background(), tmp, "k", "file.bin", "")
			if err == nil {
				t.Fatalf("expected error for status %d", status)
			}
			if got := putCalls.Load(); got != 1 {
				t.Fatalf("PUT calls for status %d = %d, want 1 (no retry storm)", status, got)
			}
		})
	}
}

func TestWriteXferUploadErrorClassification(t *testing.T) {
	off := int64(4096)
	cases := []struct {
		name           string
		err            error
		expectedOffset *int64
		wantCode       int
		wantSubstr     string
	}{
		{
			name:           "ENOSPC_direct",
			err:            &os.PathError{Op: "write", Path: "/secret/dir/a.part", Err: syscall.ENOSPC},
			expectedOffset: &off,
			wantCode:       http.StatusInsufficientStorage,
			wantSubstr:     "no space left",
		},
		{
			name:           "EDQUOT_direct",
			err:            &os.PathError{Op: "write", Path: "/secret/dir/a.part", Err: syscall.EDQUOT},
			expectedOffset: &off,
			wantCode:       http.StatusInsufficientStorage,
			wantSubstr:     "no space left",
		},
		{
			name:       "ENOSPC_joined_with_close",
			err:        errors.Join(&os.PathError{Op: "write", Path: "/secret/dir/a.part", Err: syscall.ENOSPC}, errors.New("close failed")),
			wantCode:   http.StatusInsufficientStorage,
			wantSubstr: "no space left",
		},
		{
			name:           "EROFS_IO",
			err:            &os.PathError{Op: "open", Path: "/secret/dir/a.part", Err: syscall.EROFS},
			expectedOffset: &off,
			wantCode:       http.StatusInternalServerError,
			wantSubstr:     "storage I/O error",
		},
		{
			name:       "EIO_sync",
			err:        &os.PathError{Op: "sync", Path: "/secret/dir/a.part", Err: syscall.EIO},
			wantCode:   http.StatusInternalServerError,
			wantSubstr: "storage I/O error",
		},
		{
			name:           "checksum_mismatch",
			err:            xferChecksumError{"chunk size or checksum mismatch at 4096"},
			expectedOffset: &off,
			wantCode:       http.StatusUnprocessableEntity,
			wantSubstr:     "chunk size or checksum mismatch",
		},
		{
			name:           "max_bytes_exceeded",
			err:            &http.MaxBytesError{Limit: 4097},
			expectedOffset: &off,
			wantCode:       http.StatusUnprocessableEntity,
			wantSubstr:     "request body too large",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeXferUploadError(rec, tc.err, tc.expectedOffset)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d body=%s, want %d", rec.Code, rec.Body.String(), tc.wantCode)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantSubstr) {
				t.Fatalf("body = %s, want substring %q", body, tc.wantSubstr)
			}
			if strings.Contains(body, "/secret/dir") {
				t.Fatalf("body leaked local path: %s", body)
			}
		})
	}
}

func TestXferMidUploadDiskBecomesReadOnlyReturns500WithoutPathLeak(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod read-only tests require non-root user")
	}
	home := t.TempDir()
	bindXferTestHome(t, home)
	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	chunk0 := bytes.Repeat([]byte("A"), xferChunk)
	chunk1 := []byte("tail-chunk-after-readonly")
	full := append(append([]byte{}, chunk0...), chunk1...)
	fullSum := sha256.Sum256(full)
	fullSHA := hex.EncodeToString(fullSum[:])
	sum0 := sha256.Sum256(chunk0)
	sha0 := hex.EncodeToString(sum0[:])
	sum1 := sha256.Sum256(chunk1)
	sha1 := hex.EncodeToString(sum1[:])

	createBody, _ := json.Marshal(map[string]any{"key": "mid-ro", "name": "big.bin", "size": len(full), "sha256": fullSHA})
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
	if resp.StatusCode != http.StatusOK || sess.ID == "" {
		t.Fatalf("create = %d id=%q", resp.StatusCode, sess.ID)
	}

	// Upload chunk 0 cleanly so .part exists on disk.
	put0, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset=0", bytes.NewReader(chunk0))
	put0.Header.Set("Authorization", "Bearer tok")
	put0.Header.Set(xferHashHeader, sha0)
	r0, err := ts.Client().Do(put0)
	if err != nil {
		t.Fatal(err)
	}
	r0.Body.Close()
	if r0.StatusCode != http.StatusOK {
		t.Fatalf("chunk 0 PUT = %d, want 200", r0.StatusCode)
	}

	// Simulate disk remounting read-only mid-upload: existing .part & stage dir lose write permission.
	stageDir, err := uploadStageDir()
	if err != nil {
		t.Fatal(err)
	}
	parts, _ := filepath.Glob(filepath.Join(stageDir, "*.part"))
	if len(parts) != 1 {
		t.Fatalf("expected 1 part file, got %v", parts)
	}
	if err := os.Chmod(parts[0], 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stageDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(stageDir, 0o700)
		_ = os.Chmod(parts[0], 0o600)
	})

	// Chunk 1 hits part.offset() -> openPart(O_RDWR) on read-only .part: must return 500, NOT 502, and leak no path.
	put1, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID+"?offset="+strconv.Itoa(xferChunk), bytes.NewReader(chunk1))
	put1.Header.Set("Authorization", "Bearer tok")
	put1.Header.Set(xferHashHeader, sha1)
	r1, err := ts.Client().Do(put1)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(r1.Body)
	r1.Body.Close()
	if r1.StatusCode != http.StatusInternalServerError {
		t.Fatalf("mid-upload read-only PUT status = %d body=%s, want 500", r1.StatusCode, b1)
	}
	if strings.Contains(string(b1), home) {
		t.Fatalf("mid-upload read-only PUT leaked local path: %s", b1)
	}

	// GET session status also hits part.offset(): must return 500 without path leak.
	getReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/uploads/xfer/sessions/"+sess.ID, nil)
	getReq.Header.Set("Authorization", "Bearer tok")
	gResp, err := ts.Client().Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	gb, _ := io.ReadAll(gResp.Body)
	gResp.Body.Close()
	if gResp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("mid-upload read-only GET status = %d body=%s, want 500", gResp.StatusCode, gb)
	}
	if strings.Contains(string(gb), home) {
		t.Fatalf("mid-upload read-only GET leaked local path: %s", gb)
	}
}

func TestXferDirectUploadStorageErrorReturns500WithoutPathLeak(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod read-only tests require non-root user")
	}

	t.Run("ReadOnlyStageDir", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		defer ts.Close()

		stageDir, err := uploadStageDir()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(stageDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stageDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(stageDir, 0o700) })

		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads?name=small.txt", strings.NewReader("small file body"))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("direct upload read-only stage status = %d body=%s, want 500", resp.StatusCode, body)
		}
		if strings.Contains(string(body), home) {
			t.Fatalf("direct upload leaked local path: %s", body)
		}
	})

	t.Run("ReadOnlyDestDir", func(t *testing.T) {
		home := t.TempDir()
		bindXferTestHome(t, home)
		s := &Server{token: "tok", home: home, dataDir: home}
		ts := httptest.NewServer(s.Routes())
		defer ts.Close()

		destDir := filepath.Join(collieDir(), "uploads", time.Now().Format("20060102"))
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(destDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(destDir, 0o700) })

		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/uploads?name=small.txt", strings.NewReader("small file body"))
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("direct upload read-only dest status = %d body=%s, want 500", resp.StatusCode, body)
		}
		if strings.Contains(string(body), home) {
			t.Fatalf("direct upload leaked local path: %s", body)
		}
	})
}

func TestXferPushClientRetriesProxy520To530(t *testing.T) {
	for _, status := range []int{520, 522, 524, 530} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			tmp := filepath.Join(t.TempDir(), "file.bin")
			payload := []byte("proxy retry payload")
			if err := os.WriteFile(tmp, payload, 0o600); err != nil {
				t.Fatal(err)
			}
			var putCalls atomic.Int32
			client := xferPushClient{
				prefix: uploadXferPath,
				do: func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
					if method == http.MethodPost && strings.HasSuffix(path, "sessions") {
						b, _ := json.Marshal(map[string]any{"id": "0123456789abcdef0123456789abcdef", "offset": 0, "chunk_size": xferChunk})
						return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
					}
					if method == http.MethodPut {
						if putCalls.Add(1) == 1 {
							return &http.Response{StatusCode: status, Status: strconv.Itoa(status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader("proxy glitch"))}, nil
						}
						b, _ := json.Marshal(map[string]any{"offset": len(payload), "size": len(payload)})
						return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
					}
					if method == http.MethodPost && strings.HasSuffix(path, "/commit") {
						b, _ := json.Marshal(map[string]any{"path": "/uploads/ok.bin", "size": len(payload)})
						return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
					}
					t.Fatalf("unexpected %s %s", method, path)
					return nil, nil
				},
			}
			if _, err := client.pushFile(context.Background(), tmp, "k", "file.bin", ""); err != nil {
				t.Fatalf("expected retry success after HTTP %d, got: %v", status, err)
			}
			if got := putCalls.Load(); got != 2 {
				t.Fatalf("PUT calls for status %d = %d, want 2", status, got)
			}
		})
	}
}
