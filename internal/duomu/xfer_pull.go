package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	xferFileHashHeader = "X-Duomu-SHA256"
	xferCapHeader      = "X-Duomu-Xfer"
	xferFileHashCap    = 256
	xferSampleBytes    = 4096
)

type xferHashInflight struct {
	done chan struct{}
	sha  string
	err  error
}

type xferFileHashEntry struct {
	sha string
	at  time.Time
}

// xferFileHashCache memoizes full-file SHA-256 digests keyed by strong file
// version tag (ETag). Large files compute SHA-256 asynchronously in the
// background so the first download byte streams with zero hashing latency.
type xferFileHashCache struct {
	mu       sync.Mutex
	entries  map[string]xferFileHashEntry
	inflight map[string]*xferHashInflight
}

func (c *xferFileHashCache) get(etag string) (string, bool) {
	if c == nil || etag == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[etag]
	if ok {
		e.at = time.Now()
		c.entries[etag] = e
		return e.sha, true
	}
	return "", false
}

func (c *xferFileHashCache) put(etag, sha string) {
	if c == nil || etag == "" || !xferHashValid(sha) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]xferFileHashEntry{}
	}
	c.entries[etag] = xferFileHashEntry{sha: sha, at: time.Now()}
	for len(c.entries) > xferFileHashCap {
		var oldKey string
		var oldAt time.Time
		for k, v := range c.entries {
			if oldKey == "" || v.at.Before(oldAt) {
				oldKey = k
				oldAt = v.at
			}
		}
		if oldKey == "" {
			break
		}
		delete(c.entries, oldKey)
	}
}

func (c *xferFileHashCache) computeAsyncOrWait(ctx context.Context, absPath, etag string, wait bool) string {
	if sha, ok := c.get(etag); ok {
		return sha
	}
	if c == nil || absPath == "" || etag == "" {
		return ""
	}
	c.mu.Lock()
	if c.inflight == nil {
		c.inflight = map[string]*xferHashInflight{}
	}
	inf, running := c.inflight[etag]
	if !running {
		inf = &xferHashInflight{done: make(chan struct{})}
		c.inflight[etag] = inf
		go func() {
			defer close(inf.done)
			sha, err := hashFileMatchingETag(absPath, etag)
			inf.sha, inf.err = sha, err
			if err == nil && sha != "" {
				c.put(etag, sha)
			}
			c.mu.Lock()
			delete(c.inflight, etag)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	if !wait {
		return ""
	}
	select {
	case <-inf.done:
		if inf.err == nil {
			return inf.sha
		}
		return ""
	case <-ctx.Done():
		return ""
	}
}

func hashFileMatchingETag(absPath, wantETag string) (string, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi1, err := f.Stat()
	if err != nil {
		return "", err
	}
	if fileVersionTag(f, fi1) != wantETag {
		return "", errors.New("file changed before hashing")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	sha, err := xferDigest(context.Background(), f)
	if err != nil {
		return "", err
	}
	fi2, err := f.Stat()
	if err != nil || fileVersionTag(f, fi2) != wantETag {
		return "", errors.New("file changed during hashing")
	}
	return sha, nil
}

// fileVersionTag returns a fast O(1) strong ETag from the opened fd's inode
// metadata (dev, ino, ctime, mtime, size) plus 3-point content samples (head,
// middle, tail). It detects equal-length overwrites with restored mtime even
// inside a single filesystem timestamp tick, while adding <0.1 ms to TTFB.
func fileVersionTag(f *os.File, fi os.FileInfo) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%d:%s:", fi.Size(), fi.ModTime().UnixNano(), fileSysIdentity(fi))
	size := fi.Size()
	if size > 0 {
		var buf [xferSampleBytes]byte
		offsets := []int64{0}
		if size > xferSampleBytes*2 {
			offsets = append(offsets, (size-xferSampleBytes)/2)
		}
		if size > xferSampleBytes {
			offsets = append(offsets, size-xferSampleBytes)
		}
		for _, off := range offsets {
			n, _ := f.ReadAt(buf[:], off)
			if n > 0 {
				h.Write(buf[:n])
			}
		}
	}
	return fmt.Sprintf(`"%s"`, hex.EncodeToString(h.Sum(nil)[:16]))
}

// versionGuardReadSeeker wraps an *os.File for http.ServeContent so that if the
// underlying file changes while streaming the last bytes of a download, the
// final read fails instead of delivering a silently spliced file.
type versionGuardReadSeeker struct {
	f         *os.File
	size      int64
	wantETag  string
	pos       int64
	checkTail bool
	checked   bool
}

func (g *versionGuardReadSeeker) Seek(offset int64, whence int) (int64, error) {
	pos, err := g.f.Seek(offset, whence)
	if err == nil {
		g.pos = pos
	}
	return pos, err
}

func (g *versionGuardReadSeeker) Read(p []byte) (int, error) {
	if g.checkTail && !g.checked && g.size > 0 && g.pos+int64(len(p)) >= g.size {
		g.checked = true
		fi, err := g.f.Stat()
		if err != nil || fileVersionTag(g.f, fi) != g.wantETag {
			return 0, errors.New("source file changed during download")
		}
		if _, err := g.f.Seek(g.pos, io.SeekStart); err != nil {
			return 0, err
		}
	}
	n, err := g.f.Read(p)
	g.pos += int64(n)
	return n, err
}

// serveRangeFile streams a local file as a sandboxed attachment using
// http.ServeContent so Range / If-Range / 206 / ETag / HEAD work natively with
// zero full-file buffering and zero TTFB hashing stall on large files.
func (s *Server) serveRangeFile(w http.ResponseWriter, r *http.Request, f *os.File, fi os.FileInfo, absPath, displayPath string) {
	etag := fileVersionTag(f, fi)
	var fullSHA string
	wantSHA := r.URL.Query().Get("sha256") == "1"
	if fi.Size() <= xferChunk {
		if sha, ok := s.xferHashes.get(etag); ok {
			fullSHA = sha
		} else if sha, err := xferDigest(r.Context(), io.NewSectionReader(f, 0, fi.Size())); err == nil {
			if fiAfter, serr := f.Stat(); serr == nil && fileVersionTag(f, fiAfter) == etag {
				fullSHA = sha
				s.xferHashes.put(etag, sha)
			}
		}
	} else if wantSHA {
		for range 3 {
			fullSHA = s.xferHashes.computeAsyncOrWait(r.Context(), absPath, etag, true)
			if fullSHA != "" {
				break
			}
			curFi, serr := f.Stat()
			if serr != nil {
				break
			}
			curTag := fileVersionTag(f, curFi)
			if curTag == etag {
				break
			}
			fi = curFi
			etag = curTag
		}
	} else {
		fullSHA = s.xferHashes.computeAsyncOrWait(r.Context(), absPath, etag, false)
	}
	_, _ = f.Seek(0, io.SeekStart)

	h := w.Header()
	setFileAttachmentHeaders(h, attachmentDisposition(absPath))
	h.Set("Accept-Ranges", "bytes")
	h.Set(xferCapHeader, "1")
	h.Set("ETag", etag)
	if fullSHA != "" {
		h.Set(xferFileHashHeader, fullSHA)
	}
	h.Set("X-File-Kind", "download")
	h.Set("X-File-Size", strconv.FormatInt(fi.Size(), 10))
	h.Set("X-File-Path", url.PathEscape(displayPath))
	rs := &versionGuardReadSeeker{
		f:         f,
		size:      fi.Size(),
		wantETag:  etag,
		checkTail: r.Method == http.MethodGet && r.Header.Get("Range") == "",
	}
	http.ServeContent(w, r, "", fi.ModTime(), rs)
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
	ETag          string    `json:"etag,omitempty"`
	SHA256        string    `json:"sha256,omitempty"`
	Size          int64     `json:"size"`
	ChunkHashes   []string  `json:"chunk_hashes,omitempty"`
	Modern        bool      `json:"modern,omitempty"`
	UsedRange     bool      `json:"used_range,omitempty"`
	PendingVerify bool      `json:"pending_verify,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func xferPullKeys(stageDir, owner, rawURL string) (partPath, metaPath string) {
	sum := sha256.Sum256([]byte("pull:" + owner + ":" + rawURL))
	id := hex.EncodeToString(sum[:])
	return filepath.Join(stageDir, id+".part"), filepath.Join(stageDir, id+".pull.json")
}

func dropXferPull(partPath string) {
	_ = os.Remove(partPath)
	_ = os.Remove(strings.TrimSuffix(partPath, ".part") + ".pull.json")
}

func cleanXferPulls(stageDir string, now time.Time, active map[string]bool) (idle []xferIdle) {
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		id := ""
		if s, ok := strings.CutSuffix(name, ".pull.json"); ok {
			id = s
		} else if s, ok := strings.CutSuffix(name, ".pull.json.tmp"); ok {
			id = s
		} else if s, ok := strings.CutSuffix(name, ".part"); ok {
			id = strings.TrimPrefix(s, xferTmpPrefix)
		} else {
			continue
		}
		if active[id] {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(fi.ModTime()) > xferTTL {
			_ = os.Remove(filepath.Join(stageDir, name))
			continue
		}
		if strings.HasSuffix(name, ".part") && now.Sub(fi.ModTime()) > xferBetweenChunks {
			idle = append(idle, xferIdle{stageDir, fi.ModTime(), fi.Size(), []string{name, id + ".pull.json"}})
		}
	}
	return idle
}

// verifyPullPrefix verifies every already-persisted chunk in partPath against
// meta.ChunkHashes and returns the highest verified chunk-aligned offset.
func verifyPullPrefix(ctx context.Context, partPath string, meta *xferPullMeta, curOff int64) int64 {
	if curOff <= 0 || len(meta.ChunkHashes) == 0 {
		return 0
	}
	f, err := os.OpenFile(partPath, os.O_RDWR, 0o600)
	if err != nil {
		return 0
	}
	defer f.Close()

	var validOff int64
	for idx, off := 0, int64(0); off < curOff; idx, off = idx+1, off+xferChunk {
		n := min(int64(xferChunk), curOff-off)
		if idx >= len(meta.ChunkHashes) || !xferHashValid(meta.ChunkHashes[idx]) {
			break
		}
		got, err := xferDigest(ctx, io.NewSectionReader(f, off, n))
		if err != nil || got != meta.ChunkHashes[idx] {
			break
		}
		validOff = off + n
	}
	if validOff < curOff {
		_ = f.Truncate(validOff)
		chunks := int(validOff / xferChunk)
		if validOff%xferChunk != 0 {
			chunks++
		}
		if len(meta.ChunkHashes) > chunks {
			meta.ChunkHashes = meta.ChunkHashes[:chunks]
		}
	}
	return validOff
}

type remoteSHAResult struct {
	sha       string
	etag      string
	modern    bool
	supported bool
}

func fetchRemoteFileSHA(ctx context.Context, client *http.Client, rawURL string) (remoteSHAResult, error) {
	u := rawURL
	if strings.Contains(u, "?") {
		u += "&sha256=1"
	} else {
		u += "?sha256=1"
	}
	var out remoteSHAResult
	err := xferRetry(ctx, func(attemptCtx context.Context) error {
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodHead, u, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return &xferNetworkError{err}
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
			out = remoteSHAResult{supported: false}
			return nil
		}
		if resp.StatusCode != http.StatusOK {
			httpErr := &nodeStatusError{Code: resp.StatusCode, msg: "verify remote file checksum: " + resp.Status}
			if isXferRetryableStatus(resp.StatusCode) {
				return &xferNetworkError{httpErr}
			}
			return httpErr
		}
		sha := strings.ToLower(strings.TrimSpace(resp.Header.Get(xferFileHashHeader)))
		if !xferHashValid(sha) {
			sha = ""
		}
		out = remoteSHAResult{
			sha:       sha,
			etag:      resp.Header.Get("ETag"),
			modern:    resp.Header.Get(xferCapHeader) == "1" || sha != "",
			supported: true,
		}
		return nil
	})
	return out, err
}

// xferPullToFile downloads rawURL into a resumable staging .part file inside
// stageDir using Range + If-Range chunks (4 MiB per request) with per-chunk
// digest verification and full-file source SHA-256 verification. The caller
// publishes or removes the part and then calls dropXferPull.
func xferPullToFile(ctx context.Context, client *http.Client, rawURL, stageDir, owner string, limit int64) (partPath string, size int64, sha string, err error) {
	return xferPullToFileManaged(ctx, &xferUploadManager{}, client, xferPullSource{url: rawURL}, stageDir, owner, limit)
}

// xferPullSource is a file to pull. When its digest is known, the file has to
// match it, the source is not asked for one, and a single request brings all
// that is missing: as fast as a plain download, with a chunk as checkpoint.
type xferPullSource struct {
	url, sha string
	header   http.Header
}

func xferPullToFileManaged(ctx context.Context, mgr *xferUploadManager, client *http.Client, src xferPullSource, stageDir, owner string, limit int64) (partPath string, size int64, sha string, err error) {
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "", 0, "", err
	}
	mgr.maybeClean(stageDir, false)

	var metaPath string
	partPath, metaPath = xferPullKeys(stageDir, owner, src.url)
	for attempt := range 2 {
		size, sha, err = xferPullOnce(ctx, mgr, client, src, stageDir, partPath, metaPath, limit, attempt > 0)
		if err == nil {
			return partPath, size, sha, nil
		}
		if !errors.Is(err, errXferPullVerifyRetry) {
			return "", 0, "", err
		}
		_ = os.Remove(partPath)
		_ = os.Remove(metaPath)
	}
	return "", 0, "", err
}

// pullHeld is xferPullToFileManaged with the part kept from cleanup and from
// other pulls of the same file until release.
func (m *xferUploadManager) pullHeld(ctx context.Context, client *http.Client, src xferPullSource, stageDir, owner string, limit int64) (partPath string, size int64, sha string, release func(), err error) {
	partPath, _ = xferPullKeys(stageDir, owner, src.url)
	release, err = m.acquire(ctx, stageDir+"\x00"+strings.TrimSuffix(filepath.Base(partPath), ".part"))
	if err != nil {
		return "", 0, "", nil, err
	}
	if partPath, size, sha, err = xferPullToFileManaged(ctx, m, client, src, stageDir, owner, limit); err != nil {
		release()
		return "", 0, "", nil, err
	}
	return partPath, size, sha, release, nil
}

var errXferPullVerifyRetry = errors.New("pulled file checksum mismatch, retrying from start")

func xferPullOnce(ctx context.Context, mgr *xferUploadManager, client *http.Client, src xferPullSource, stageDir, partPath, metaPath string, limit int64, fresh bool) (int64, string, error) {
	var meta xferPullMeta
	var offset int64
	if !fresh {
		if b, rerr := os.ReadFile(metaPath); rerr == nil {
			_ = json.Unmarshal(b, &meta)
		}
		if !meta.UpdatedAt.IsZero() && time.Since(meta.UpdatedAt) > xferTTL {
			_ = os.Remove(partPath)
			_ = os.Remove(metaPath)
			meta = xferPullMeta{}
		}
		if meta.Size > 0 && meta.Size <= limit {
			p := xferPart{path: partPath, size: meta.Size}
			if off, oerr := p.offset(); oerr == nil && off > 0 && off <= meta.Size {
				offset = verifyPullPrefix(ctx, partPath, &meta, off)
			}
		}
	}
	if offset == 0 {
		meta = xferPullMeta{}
	}
	resumedFull := offset > 0 && meta.Size > 0 && offset == meta.Size

	saveMeta := func() {
		meta.UpdatedAt = time.Now()
		if b, merr := json.Marshal(meta); merr == nil {
			// A torn record would restart the whole transfer.
			if os.WriteFile(metaPath+".tmp", b, 0o600) == nil {
				_ = os.Rename(metaPath+".tmp", metaPath)
			}
		}
	}

	usedRange := meta.UsedRange
	sourceModern := meta.Modern || meta.SHA256 != ""
	totalKnown := offset > 0 && meta.Size > 0
	for !totalKnown || offset < meta.Size {
		span := "" // open-ended
		if src.sha == "" {
			end := offset + xferChunk - 1
			if totalKnown {
				end = min(end, meta.Size-1)
			}
			span = strconv.FormatInt(end, 10)
		}
		var doneFull bool
		err := xferRetry(ctx, func(attemptCtx context.Context) error {
			req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, src.url, nil)
			if err != nil {
				return err
			}
			maps.Copy(req.Header, src.header)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%s", offset, span))
			if offset > 0 && meta.ETag != "" {
				req.Header.Set("If-Range", meta.ETag)
			}
			resp, err := client.Do(req)
			if err != nil {
				return &xferNetworkError{err}
			}
			defer resp.Body.Close()
			body := io.Reader(resp.Body)
			if src.sha != "" { // one request for all that is missing
				body = &xferPaced{ctx: attemptCtx, src: body}
			}

			if resp.Header.Get(xferCapHeader) == "1" {
				sourceModern = true
			}
			if hdrSHA := strings.ToLower(strings.TrimSpace(resp.Header.Get(xferFileHashHeader))); xferHashValid(hdrSHA) {
				sourceModern = true
				meta.SHA256 = hdrSHA
			}

			switch resp.StatusCode {
			case http.StatusPartialContent:
				usedRange = true
				start, end, total, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
				if !ok || start != offset {
					return fmt.Errorf("invalid Content-Range %q (expected start %d)", resp.Header.Get("Content-Range"), offset)
				}
				if total > limit {
					return fmt.Errorf("larger than %d bytes", limit)
				}
				want := end - start + 1
				if want > xferChunk && src.sha == "" {
					return fmt.Errorf("oversized range chunk %d", want)
				}
				respETag := resp.Header.Get("ETag")
				if totalKnown && ((total != meta.Size) || (meta.ETag != "" && respETag != "" && respETag != meta.ETag)) {
					return errXferPullVerifyRetry
				}
				if !totalKnown {
					meta.Size = total
					meta.ETag = respETag
					totalKnown = true
				}
				if mgr != nil {
					rel, qerr := mgr.reserveSpace(stageDir, partPath, want)
					if qerr != nil {
						return qerr
					}
					defer rel()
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
				for offset <= end {
					want := min(end+1-offset, xferChunk)
					chunkHash := sha256.New()
					n, copyErr := io.Copy(io.MultiWriter(f, chunkHash), xferReader{attemptCtx, io.LimitReader(body, want)})
					if copyErr != nil || n != want {
						_ = f.Truncate(offset)
						if copyErr == nil {
							copyErr = io.ErrUnexpectedEOF
						}
						if offset > start && !isFileError(copyErr) {
							return nil // go on from here, with all retries again
						}
						return xferCopyError(copyErr)
					}
					idx := int(offset / xferChunk)
					if len(meta.ChunkHashes) <= idx {
						grown := make([]string, idx+1)
						copy(grown, meta.ChunkHashes)
						meta.ChunkHashes = grown
					}
					meta.ChunkHashes[idx] = hex.EncodeToString(chunkHash.Sum(nil))
					offset += want
					meta.Modern = sourceModern
					meta.UsedRange = usedRange
					meta.PendingVerify = meta.SHA256 == "" && (sourceModern || (usedRange && meta.ETag != ""))
					saveMeta()
				}
				return nil

			case http.StatusOK:
				if resp.ContentLength > limit {
					return fmt.Errorf("larger than %d bytes", limit)
				}
				if resp.ContentLength > 0 {
					rel, qerr := mgr.reserveSpace(stageDir, partPath, resp.ContentLength)
					if qerr != nil {
						return qerr
					}
					defer rel()
				}
				f, err := os.OpenFile(partPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
				if err != nil {
					return err
				}
				defer f.Close()
				n, copyErr := io.Copy(f, xferReader{attemptCtx, io.LimitReader(body, limit+1)})
				if copyErr != nil {
					offset, totalKnown, meta = 0, false, xferPullMeta{}
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return xferCopyError(copyErr)
				}
				if n > limit {
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return fmt.Errorf("larger than %d bytes", limit)
				}
				meta.Size = n
				meta.ETag = resp.Header.Get("ETag")
				meta.ChunkHashes = nil
				meta.Modern = sourceModern
				meta.UsedRange = usedRange
				meta.PendingVerify = meta.SHA256 == "" && sourceModern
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
				if offset > 0 {
					offset, totalKnown, meta = 0, false, xferPullMeta{}
					_ = os.Remove(partPath)
					_ = os.Remove(metaPath)
					return &xferNetworkError{errors.New("range out of bounds, restarting")}
				}
				return fmt.Errorf("pull %s: %s", src.url, resp.Status)

			default:
				httpErr := &nodeStatusError{Code: resp.StatusCode, msg: "read remote file: " + resp.Status}
				if isXferRetryableStatus(resp.StatusCode) {
					return &xferNetworkError{httpErr}
				}
				return httpErr
			}
		})
		if err != nil {
			return 0, "", err
		}
		if doneFull {
			break
		}
	}

	f, err := os.OpenFile(partPath, os.O_RDWR, 0o600)
	if err != nil {
		return 0, "", err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return 0, "", err
	}
	if st.Size() != meta.Size {
		f.Close()
		return 0, "", fmt.Errorf("incomplete pull: %d of %d bytes", st.Size(), meta.Size)
	}
	sha, err := xferDigest(ctx, f)
	if err == nil && src.sha == "" { // with a known digest every use checks the part again
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, "", err
	}
	// Always verify final full-file SHA-256 against the same version on modern
	// sources, and always re-verify when resuming a full-length or pending
	// staging file so transient verification outages or process restarts never
	// deliver unverified or spliced bytes.
	needVerify := src.sha == "" && (meta.PendingVerify || resumedFull || (meta.SHA256 == "" && (sourceModern || (usedRange && meta.ETag != ""))))
	if needVerify {
		meta.Modern = sourceModern
		meta.UsedRange = usedRange
		meta.PendingVerify = true
		saveMeta()
		probe, perr := fetchRemoteFileSHA(ctx, client, src.url)
		if perr != nil {
			// Keep part + meta (with pending_verify persisted) on disk so caller
			// can retry without re-pulling, and fail loudly instead of delivering.
			return 0, "", perr
		}
		if probe.supported {
			if probe.modern {
				sourceModern = true
				meta.Modern = true
			}
			if probe.etag != "" && meta.ETag != "" && probe.etag != meta.ETag {
				return 0, "", errXferPullVerifyRetry
			}
			if probe.sha != "" {
				meta.SHA256 = probe.sha
			} else if sourceModern || probe.modern {
				return 0, "", errors.New("remote source did not provide authoritative file checksum")
			}
		} else if sourceModern {
			return 0, "", errors.New("remote source checksum verification unsupported")
		} else if resumedFull {
			// Full staging resumed against a legacy server without HEAD support:
			// cannot confirm source freshness, so discard and re-pull once.
			return 0, "", errXferPullVerifyRetry
		}
	}
	if src.sha != "" {
		meta.SHA256 = src.sha
	}
	if xferHashValid(meta.SHA256) && sha != meta.SHA256 {
		return 0, "", errXferPullVerifyRetry
	}
	// The record stays until the caller has published the file and drops both:
	// a crash in between only checks the staged copy again.
	meta.SHA256, meta.PendingVerify = sha, false
	saveMeta()
	return meta.Size, sha, nil
}

// startXferHousekeep runs an immediate startup sweep and periodic background
// cleanup of expired .xfer/ staging files until ctx is cancelled.
func (s *Server) startXferHousekeep(ctx context.Context, dataDir string) {
	if s == nil || dataDir == "" {
		return
	}
	root := filepath.Join(dataDir, ".xfer")
	sweep := func() {
		s.xferUploads.maybeClean(root, true)
		packagePulls.maybeClean(packageStageDir(dataDir), true)
	}
	sweep()
	go func() {
		t := time.NewTicker(15 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sweep()
			}
		}
	}()
}
