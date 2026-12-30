package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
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
}
