package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// fileETag returns a strong ETag derived from size and mtime so Range/If-Range
// requests detect file replacement in O(1) without hashing the file upfront.
func fileETag(fi os.FileInfo) string {
	return fmt.Sprintf(`"%x-%x"`, fi.Size(), fi.ModTime().UnixNano())
}

// serveRangeFile streams a local file as a sandboxed attachment using
// http.ServeContent so Range / If-Range / 206 / ETag / HEAD work natively with
// zero full-file buffering.
func serveRangeFile(w http.ResponseWriter, r *http.Request, f *os.File, fi os.FileInfo, absPath, displayPath string) {
	h := w.Header()
	setFileAttachmentHeaders(h, attachmentDisposition(absPath))
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", fileETag(fi))
	h.Set("X-File-Kind", "download")
	h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
	h.Set("X-File-Path", url.PathEscape(displayPath))
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// parseContentRange parses "bytes <start>-<end>/<total>" or "bytes */<total>".
func parseContentRange(header string) (start, end, total int64, isUnsatisfied bool, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(header), "bytes ")
	if !found {
		return 0, 0, 0, false, false
	}
	span, totalStr, found := strings.Cut(rest, "/")
	if !found || totalStr == "*" {
		return 0, 0, 0, false, false
	}
	total, err := strconv.ParseInt(totalStr, 10, 64)
	if err != nil || total < 0 {
		return 0, 0, 0, false, false
	}
	if span == "*" {
		return 0, 0, total, true, true
	}
	sStr, eStr, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false, false
	}
	start, err1 := strconv.ParseInt(sStr, 10, 64)
	end, err2 := strconv.ParseInt(eStr, 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start || end >= total {
		return 0, 0, 0, false, false
	}
	return start, end, total, false, true
}

type xferPullMeta struct {
	ETag      string    `json:"etag,omitempty"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
}

func xferPullKeys(stageDir, owner, rawURL string) (partPath, metaPath string) {
	sum := sha256.Sum256([]byte("pull:" + owner + ":" + rawURL))
	id := hex.EncodeToString(sum[:])
	return filepath.Join(stageDir, id+".part"), filepath.Join(stageDir, id+".pull.json")
}

func cleanXferPulls(stageDir string, now time.Time) {
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".pull.json") && !strings.HasSuffix(name, ".part") {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > xferTTL {
			_ = os.Remove(filepath.Join(stageDir, name))
		}
	}
}

// xferPullToFile downloads rawURL into a resumable staging .part file inside
// stageDir using Range + If-Range chunks (4 MiB per request) and falls back
// transparently to streaming 200 OK if the server does not support Range.
// On success the .part file is fsynced; the caller owns renaming or removing it.
func xferPullToFile(ctx context.Context, client *http.Client, rawURL, stageDir, owner string, limit int64) (partPath string, size int64, sha string, err error) {
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "", 0, "", err
	}
	cleanXferPulls(stageDir, time.Now())

	var metaPath string
	partPath, metaPath = xferPullKeys(stageDir, owner, rawURL)
	var meta xferPullMeta
	if b, rerr := os.ReadFile(metaPath); rerr == nil {
		_ = json.Unmarshal(b, &meta)
	}

	var offset int64
	if meta.Size > 0 && meta.Size <= limit {
		p := xferPart{path: partPath, size: meta.Size}
		if off, oerr := p.offset(); oerr == nil && off > 0 && off <= meta.Size {
			offset = off
		}
	}
	if offset == 0 {
		meta = xferPullMeta{}
	}

	saveMeta := func() {
		meta.UpdatedAt = time.Now()
		if b, merr := json.Marshal(meta); merr == nil {
			_ = os.WriteFile(metaPath, b, 0o600)
		}
	}

	totalKnown := offset > 0 && meta.Size > 0
	for !totalKnown || offset < meta.Size {
		var reqEnd int64
		if totalKnown {
			reqEnd = min(offset+xferChunk-1, meta.Size-1)
		} else {
			reqEnd = offset + xferChunk - 1
		}
		var doneFull bool
		err := xferRetry(ctx, func(attemptCtx context.Context) error {
			req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, rawURL, nil)
			if err != nil {
				return err
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, reqEnd))
			if offset > 0 && meta.ETag != "" {
				req.Header.Set("If-Range", meta.ETag)
			}
			resp, err := client.Do(req)
			if err != nil {
				return &xferNetworkError{err}
			}
			defer resp.Body.Close()

			switch resp.StatusCode {
			case http.StatusPartialContent:
				start, end, total, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
				if !ok || start != offset {
					return fmt.Errorf("invalid Content-Range %q (expected start %d)", resp.Header.Get("Content-Range"), offset)
				}
				if total > limit {
					return fmt.Errorf("larger than %d bytes", limit)
				}
				want := end - start + 1
				if want > xferChunk {
					return fmt.Errorf("oversized range chunk %d", want)
				}
				if totalKnown && total != meta.Size {
					// Remote file changed without ETag check: restart from 0.
					offset, totalKnown, meta = 0, false, xferPullMeta{}
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return &xferNetworkError{errors.New("remote file size changed, restarting")}
				}
				if !totalKnown {
					meta.Size = total
					meta.ETag = resp.Header.Get("ETag")
					totalKnown = true
				}
				f, err := (xferPart{path: partPath, size: meta.Size}).openPart(offset == 0)
				if err != nil {
					return err
				}
				defer f.Close()
				cur, err := f.Seek(0, io.SeekEnd)
				if err != nil {
					return err
				}
				if cur != offset {
					if err := f.Truncate(offset); err != nil {
						return err
					}
					if _, err := f.Seek(offset, io.SeekStart); err != nil {
						return err
					}
				}
				n, copyErr := io.Copy(f, xferReader{attemptCtx, io.LimitReader(resp.Body, want+1)})
				if copyErr != nil || n != want {
					_ = f.Truncate(offset)
					if copyErr != nil {
						return &xferNetworkError{copyErr}
					}
					return &xferNetworkError{io.ErrUnexpectedEOF}
				}
				offset += want
				saveMeta()
				return nil

			case http.StatusOK:
				// Either server does not support Range (old node), or If-Range
				// did not match because the source file changed: stream whole file.
				if resp.ContentLength > limit {
					return fmt.Errorf("larger than %d bytes", limit)
				}
				f, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
				if err != nil {
					return err
				}
				defer f.Close()
				n, copyErr := io.Copy(f, xferReader{attemptCtx, io.LimitReader(resp.Body, limit+1)})
				if copyErr != nil {
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return &xferNetworkError{copyErr}
				}
				if n > limit {
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return fmt.Errorf("larger than %d bytes", limit)
				}
				meta.Size = n
				meta.ETag = resp.Header.Get("ETag")
				offset = n
				totalKnown = true
				doneFull = true
				saveMeta()
				return nil

			case http.StatusRequestedRangeNotSatisfiable:
				_, _, total, unsat, ok := parseContentRange(resp.Header.Get("Content-Range"))
				if ok && unsat && total == 0 && offset == 0 {
					f, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
					if err != nil {
						return err
					}
					_ = f.Close()
					meta.Size = 0
					totalKnown = true
					doneFull = true
					return nil
				}
				// Stored offset is past current remote file length: reset and retry.
				if offset > 0 {
					offset, totalKnown, meta = 0, false, xferPullMeta{}
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return &xferNetworkError{errors.New("range out of bounds, restarting")}
				}
				return fmt.Errorf("pull %s: %s", rawURL, resp.Status)

			default:
				httpErr := fmt.Errorf("read remote file: %s", resp.Status)
				if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
					return &xferNetworkError{httpErr}
				}
				return httpErr
			}
		})
		if err != nil {
			return "", 0, "", err
		}
		if doneFull {
			break
		}
	}

	f, err := os.OpenFile(partPath, os.O_RDWR, 0o600)
	if err != nil {
		return "", 0, "", err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return "", 0, "", err
	}
	if st.Size() != meta.Size {
		f.Close()
		return "", 0, "", fmt.Errorf("incomplete pull: %d of %d bytes", st.Size(), meta.Size)
	}
	sha, err = xferDigest(ctx, f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, "", err
	}
	_ = os.Remove(metaPath)
	return partPath, meta.Size, sha, nil
}
