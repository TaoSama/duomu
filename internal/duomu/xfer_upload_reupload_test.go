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
	"strconv"
	"testing"
	"time"
)

func TestXferUpload_LargeFileReuploadResumeAndModifiedContent(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)

	s := &Server{token: "tok", home: home, dataDir: home}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	doJSON := func(t *testing.T, method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, out
	}

	putChunks := func(t *testing.T, id string, data []byte, startOff, endOff int) {
		t.Helper()
		for off := startOff; off < endOff; off += xferChunk {
			end := min(off+xferChunk, endOff)
			chunk := data[off:end]
			csum := sha256.Sum256(chunk)
			req, _ := http.NewRequest(http.MethodPut, ts.URL+uploadXferPath+"sessions/"+id+"?offset="+strconv.Itoa(off), bytes.NewReader(chunk))
			req.Header.Set("Authorization", "Bearer tok")
			req.Header.Set(xferHashHeader, hex.EncodeToString(csum[:]))
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("PUT offset=%d status=%d body=%s", off, resp.StatusCode, raw)
			}
		}
	}

	// 17 MiB + 4 KiB (> 16 MiB direct upload threshold).
	size := int(xferDirectUploadMax) + (1 << 20) + 4096
	fileA := bytes.Repeat([]byte{0x11}, size)
	sumA := sha256.Sum256(fileA)
	shaA := hex.EncodeToString(sumA[:])

	t.Run("ReuploadSameLargeFileSkipsTransfer", func(t *testing.T) {
		resp, raw := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-large-a", "name": "large.bin", "size": size,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create 1 status=%d body=%s", resp.StatusCode, raw)
		}
		var s1 struct {
			ID        string `json:"id"`
			Offset    int64  `json:"offset"`
			Committed bool   `json:"committed"`
		}
		_ = json.Unmarshal(raw, &s1)
		if s1.ID == "" || s1.Offset != 0 || s1.Committed {
			t.Fatalf("unexpected initial session: %s", raw)
		}
		putChunks(t, s1.ID, fileA, 0, size)
		respC, rawC := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+s1.ID+"/commit", map[string]any{"sha256": shaA})
		if respC.StatusCode != http.StatusOK {
			t.Fatalf("commit 1 status=%d body=%s", respC.StatusCode, rawC)
		}
		var res1 struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		}
		_ = json.Unmarshal(rawC, &res1)

		// 2nd upload of the exact same file without upfront sha256 (web path):
		// must return committed=true with authoritative result.sha256 instead of resetting to 0.
		resp2, raw2 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-large-a", "name": "large.bin", "size": size,
		})
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("create 2 status=%d body=%s", resp2.StatusCode, raw2)
		}
		var s2 struct {
			Offset    int64          `json:"offset"`
			Resumed   bool           `json:"resumed"`
			Committed bool           `json:"committed"`
			Result    map[string]any `json:"result"`
		}
		_ = json.Unmarshal(raw2, &s2)
		if !s2.Committed || !s2.Resumed || s2.Offset != int64(size) {
			t.Fatalf("reupload of committed >16MiB file did not fast-path: %s", raw2)
		}
		if s2.Result["path"] != res1.Path || s2.Result["sha256"] != shaA {
			t.Fatalf("reupload result mismatch: got=%v want path=%q sha=%q", s2.Result, res1.Path, shaA)
		}

		// Removing the published target forces a fresh upload from offset 0.
		if err := os.Remove(res1.Path); err != nil {
			t.Fatal(err)
		}
		resp3, raw3 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-large-a", "name": "large.bin", "size": size,
		})
		if resp3.StatusCode != http.StatusOK {
			t.Fatalf("create 3 after delete status=%d body=%s", resp3.StatusCode, raw3)
		}
		var s3 struct {
			Offset    int64 `json:"offset"`
			Committed bool  `json:"committed"`
		}
		_ = json.Unmarshal(raw3, &s3)
		if s3.Committed || s3.Offset != 0 {
			t.Fatalf("expected fresh session after target removed, got: %s", raw3)
		}
	})

	t.Run("ResumeHalfUploadedLargeFile", func(t *testing.T) {
		_, raw := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-half-large", "name": "resume.bin", "size": size,
		})
		var s1 struct{ ID string }
		_ = json.Unmarshal(raw, &s1)

		half := xferChunk * 2
		putChunks(t, s1.ID, fileA, 0, half)

		resp2, raw2 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-half-large", "name": "resume.bin", "size": size,
		})
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("resume create status=%d body=%s", resp2.StatusCode, raw2)
		}
		var s2 struct {
			ID          string   `json:"id"`
			Offset      int64    `json:"offset"`
			Resumed     bool     `json:"resumed"`
			Committed   bool     `json:"committed"`
			ChunkHashes []string `json:"chunk_hashes"`
		}
		_ = json.Unmarshal(raw2, &s2)
		if s2.Committed || !s2.Resumed || s2.Offset != int64(half) || len(s2.ChunkHashes) != 2 {
			t.Fatalf("expected resume at %d with 2 chunk hashes, got: %s", half, raw2)
		}

		putChunks(t, s2.ID, fileA, half, size)
		respC, rawC := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+s2.ID+"/commit", map[string]any{"sha256": shaA})
		if respC.StatusCode != http.StatusOK {
			t.Fatalf("resume commit status=%d body=%s", respC.StatusCode, rawC)
		}
		var res struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		}
		_ = json.Unmarshal(rawC, &res)
		if res.SHA256 != shaA || sha256File(t, res.Path) != shaA {
			t.Fatalf("resumed file sha mismatch: resp=%s file=%s want=%s", res.SHA256, sha256File(t, res.Path), shaA)
		}
	})

	t.Run("ModifiedContentSameNameAndSizeNeverMistakenAsUploaded", func(t *testing.T) {
		fileB := append([]byte(nil), fileA...)
		fileB[100*1024] = 0x22
		fileB[xferChunk+100*1024] = 0x33
		sumB := sha256.Sum256(fileB)
		shaB := hex.EncodeToString(sumB[:])

		_, rawA := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-collide", "name": "same.bin", "size": size,
		})
		var sA struct{ ID string }
		_ = json.Unmarshal(rawA, &sA)
		putChunks(t, sA.ID, fileA, 0, size)
		_, rawCA := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+sA.ID+"/commit", map[string]any{"sha256": shaA})
		var resA struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		}
		_ = json.Unmarshal(rawCA, &resA)

		// Caller with upfront shaB + colliding key/name/size must NOT hit A's committed session.
		_, rawBSha := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-collide", "name": "same.bin", "size": size, "sha256": shaB,
		})
		var sBSha struct {
			Offset    int64 `json:"offset"`
			Committed bool  `json:"committed"`
		}
		_ = json.Unmarshal(rawBSha, &sBSha)
		if sBSha.Committed || sBSha.Offset != 0 {
			t.Fatalf("different sha256 must not hit A's committed session: %s", rawBSha)
		}

		// Browser path without upfront sha256 on fingerprint collision: server returns
		// committed candidate with authoritative sha256=shaA; client verifies locally,
		// detects shaA != shaB, switches to a fresh key with shaB, and uploads B cleanly.
		_, rawBNoSha := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-collide", "name": "same.bin", "size": size,
		})
		var cand struct {
			Committed bool           `json:"committed"`
			Result    map[string]any `json:"result"`
		}
		_ = json.Unmarshal(rawBNoSha, &cand)
		if !cand.Committed || cand.Result["sha256"] != shaA {
			t.Fatalf("expected committed candidate with shaA, got: %s", rawBNoSha)
		}

		_, rawBFresh := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": "fp-collide-fresh001", "name": "same.bin", "size": size, "sha256": shaB,
		})
		var sBFresh struct {
			ID        string `json:"id"`
			Offset    int64  `json:"offset"`
			Committed bool   `json:"committed"`
		}
		_ = json.Unmarshal(rawBFresh, &sBFresh)
		if sBFresh.Committed || sBFresh.Offset != 0 {
			t.Fatalf("fresh key for B should start at offset 0: %s", rawBFresh)
		}
		putChunks(t, sBFresh.ID, fileB, 0, size)
		_, rawCB := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+sBFresh.ID+"/commit", map[string]any{"sha256": shaB})
		var resB struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		}
		_ = json.Unmarshal(rawCB, &resB)
		if resB.Path == resA.Path || resB.SHA256 != shaB || sha256File(t, resB.Path) != shaB {
			t.Fatalf("file B corrupted or aliased to A: resB=%+v fileBSHA=%s want=%s", resB, sha256File(t, resB.Path), shaB)
		}
		if sha256File(t, resA.Path) != shaA {
			t.Fatalf("file A on disk was unexpectedly modified")
		}
	})

	assertDiskTamperForcesReupload := func(t *testing.T, label string, tamper func(t *testing.T, path string)) {
		t.Helper()
		for _, withUpfrontSHA := range []bool{false, true} {
			mode := "no-upfront-sha"
			if withUpfrontSHA {
				mode = "with-upfront-sha"
			}
			t.Run(mode, func(t *testing.T) {
				key := "fp-" + label + "-" + mode
				fname := label + ".bin"
				_, raw1 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
					"key": key, "name": fname, "size": size,
				})
				var s1 struct{ ID string }
				_ = json.Unmarshal(raw1, &s1)
				putChunks(t, s1.ID, fileA, 0, size)
				respC1, rawC1 := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+s1.ID+"/commit", map[string]any{"sha256": shaA})
				if respC1.StatusCode != http.StatusOK {
					t.Fatalf("commit 1 status=%d body=%s", respC1.StatusCode, rawC1)
				}
				var res1 struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(rawC1, &res1)

				tamper(t, res1.Path)

				reqBody := map[string]any{"key": key, "name": fname, "size": size}
				if withUpfrontSHA {
					reqBody["sha256"] = shaA
				}
				resp2, raw2 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", reqBody)
				if resp2.StatusCode != http.StatusOK {
					t.Fatalf("reupload after %s status=%d body=%s, want 200", label, resp2.StatusCode, raw2)
				}
				var s2 struct {
					ID        string `json:"id"`
					Offset    int64  `json:"offset"`
					Committed bool   `json:"committed"`
				}
				_ = json.Unmarshal(raw2, &s2)
				if s2.Committed || s2.Offset != 0 || s2.ID == "" {
					t.Fatalf("%s file must not be reused: %s", label, raw2)
				}

				putChunks(t, s2.ID, fileA, 0, size)
				respC2, rawC2 := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+s2.ID+"/commit", map[string]any{"sha256": shaA})
				if respC2.StatusCode != http.StatusOK {
					t.Fatalf("commit 2 status=%d body=%s", respC2.StatusCode, rawC2)
				}
				var res2 struct {
					Path   string `json:"path"`
					SHA256 string `json:"sha256"`
				}
				_ = json.Unmarshal(rawC2, &res2)
				if res2.Path == res1.Path || res2.SHA256 != shaA || sha256File(t, res2.Path) != shaA {
					t.Fatalf("reupload after %s published bad file: res2=%+v diskSHA=%s want=%s oldPath=%s",
						label, res2, sha256File(t, res2.Path), shaA, res1.Path)
				}
			})
		}
	}

	t.Run("EditedInPlaceOnDiskForcesFreshReupload", func(t *testing.T) {
		assertDiskTamperForcesReupload(t, "edited", func(t *testing.T, p string) {
			f, err := os.OpenFile(p, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt([]byte("EDITED"), 128*1024); err != nil {
				f.Close()
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("TruncatedOnDiskForcesFreshReupload", func(t *testing.T) {
		assertDiskTamperForcesReupload(t, "truncated", func(t *testing.T, p string) {
			if err := os.Truncate(p, 10); err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("VerifyTimeoutDegradesToFreshUploadWithoutError", func(t *testing.T) {
		key := "fp-verify-timeout"
		_, raw1 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": key, "name": "slow.bin", "size": size,
		})
		var s1 struct{ ID string }
		_ = json.Unmarshal(raw1, &s1)
		putChunks(t, s1.ID, fileA, 0, size)
		respC, rawC := doJSON(t, http.MethodPost, uploadXferPath+"sessions/"+s1.ID+"/commit", map[string]any{"sha256": shaA})
		if respC.StatusCode != http.StatusOK {
			t.Fatalf("commit status=%d body=%s", respC.StatusCode, rawC)
		}

		origTimeout := xferVerifyTimeout
		xferVerifyTimeout = time.Nanosecond
		t.Cleanup(func() { xferVerifyTimeout = origTimeout })

		resp2, raw2 := doJSON(t, http.MethodPost, uploadXferPath+"sessions", map[string]any{
			"key": key, "name": "slow.bin", "size": size,
		})
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("verify timeout must not fail request: status=%d body=%s", resp2.StatusCode, raw2)
		}
		var s2 struct {
			Offset    int64 `json:"offset"`
			Committed bool  `json:"committed"`
		}
		_ = json.Unmarshal(raw2, &s2)
		if s2.Committed || s2.Offset != 0 {
			t.Fatalf("verify timeout should fall back to fresh upload: %s", raw2)
		}
	})
}

func TestXferUpload_CommittedVerifyReleasesSessionLock(t *testing.T) {
	home := t.TempDir()
	bindXferTestHome(t, home)
	stageDir, err := uploadStageDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		t.Fatal(err)
	}

	s := &Server{token: "tok", home: home, dataDir: home}
	owner := "master"
	key := "fp-lock-free"
	name := "lockfree.bin"
	size := int64(xferChunk)
	sha := hex.EncodeToString(make([]byte, 32))
	id := xferSessionID("uploads", owner, key, name, size, "")
	if err := writeXferMeta(stageDir, xferSessionMeta{
		ID:        id,
		Scope:     "uploads",
		Owner:     owner,
		Key:       key,
		Name:      name,
		Size:      size,
		SHA256:    sha,
		ChunkSize: xferChunk,
		Committed: true,
		Result:    map[string]any{"path": "/unused", "name": name, "size": size, "sha256": sha},
		UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	proceed := make(chan struct{})
	cfg := xferUploadConfig{
		scope:    "uploads",
		stageDir: func() (string, error) { return stageDir, nil },
		limit:    func() int64 { return xferUploadMax },
		stillValid: func(ctx context.Context, meta xferSessionMeta) bool {
			close(entered)
			select {
			case <-proceed:
				return true
			case <-ctx.Done():
				return false
			}
		},
	}

	done := make(chan int, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{"key": key, "name": name, "size": size})
		req := httptest.NewRequest(http.MethodPost, uploadXferPath+"sessions", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.serveXferUpload(rec, req, uploadXferPath, cfg)
		done <- rec.Code
	}()

	<-entered
	// While stillValid is blocked hashing, acquiring the same session lock must succeed immediately.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	rel, err := s.xferUploads.acquire(ctx, stageDir+"\x00"+id)
	if err != nil {
		close(proceed)
		t.Fatalf("session lock was held during committed file verification: %v", err)
	}
	rel()
	close(proceed)

	if code := <-done; code != http.StatusOK {
		t.Fatalf("create status=%d, want 200", code)
	}
}
