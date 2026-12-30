package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	uploadXferPath     = "/api/uploads/xfer/"
	replyFilesXferPath = "/api/super/reply-files/xfer/"
	xferUploadsHeader  = "X-Duomu-Xfer-Uploads"
	xferOwnerHeader    = "X-Duomu-Xfer-Owner"
	xferHubOwner       = "internal:hub-copy"
	xferCleanInterval  = 5 * time.Minute
	xferBetweenChunks  = 10 * time.Minute // longer than a chunk with all its retries
	xferTmpPrefix      = ".tmp-"
)

// xferUploadMax, xferDirectUploadMax and xferStageQuota are vars so tests can
// exercise bounds without writing gigabytes to disk. Files up to
// xferDirectUploadMax (16 MiB, well under the 25 MiB legacy single-shot limit)
// take the single-request fast path instead of chunked session handshakes.
var (
	xferUploadMax       int64 = 512 << 20
	xferDirectUploadMax int64 = 16 << 20
	xferStageQuota      int64 = 2 << 30
	// xferVerifyTimeout caps on-disk SHA-256 verification of a committed file
	// before reuse so slow storage never stalls or times out an upload request;
	// on timeout the caller falls back to a fresh upload.
	xferVerifyTimeout = 3 * time.Second
)

var (
	xferSessionIDRe      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	errXferUnsupported   = errors.New("chunked transfer unsupported by peer")
	errXferQuotaExceeded = errors.New("transfer staging quota exceeded")
)

type xferSessionMeta struct {
	ID          string         `json:"id"`
	Scope       string         `json:"scope"`
	Owner       string         `json:"owner"`
	Key         string         `json:"key,omitempty"`
	Name        string         `json:"name"`
	Size        int64          `json:"size"`
	SHA256      string         `json:"sha256,omitempty"`
	ChunkSize   int64          `json:"chunk_size"`
	ChunkHashes []string       `json:"chunk_hashes,omitempty"`
	Committed   bool           `json:"committed,omitempty"`
	Result      map[string]any `json:"result,omitempty"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

type xferUploadConfig struct {
	scope      string
	stageDir   func() (string, error)
	limit      func() int64
	stillValid func(ctx context.Context, meta xferSessionMeta) bool
	publish    func(partPath string, meta xferSessionMeta, finalSHA string) (map[string]any, error)
}

// xferPublishedFileValid verifies that a previously published file still exists
// on disk as a regular file with the exact committed size and SHA-256 content.
// Size mismatch fails in O(1); hashing runs under xferVerifyTimeout so slow I/O
// degrades cleanly to a fresh upload without failing the request.
func xferPublishedFileValid(ctx context.Context, path string, meta xferSessionMeta) bool {
	if path == "" || meta.Size < 0 {
		return false
	}
	wantSHA := xferCommittedSHA(meta)
	if wantSHA == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != meta.Size {
		return false
	}
	verifyCtx, cancel := context.WithTimeout(ctx, xferVerifyTimeout)
	defer cancel()
	gotSHA, err := xferDigest(verifyCtx, f)
	return err == nil && gotSHA == wantSHA
}

type xferLockEntry struct {
	sem  chan struct{}
	refs int
}

type xferInFlight struct {
	root     string
	path     string
	baseSize int64
	need     int64
}

type xferUploadManager struct {
	mu        sync.Mutex
	locks     map[string]*xferLockEntry
	lastClean map[string]time.Time
	inFlight  map[uint64]*xferInFlight
	nextResID uint64
}

func (s *Server) xferPrincipal(r *http.Request) string {
	if s.node {
		if v := strings.TrimSpace(r.Header.Get(xferOwnerHeader)); v != "" {
			return v
		}
		return "node-local"
	}
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid {
			return ""
		}
		return "caller:" + bc.Kind + ":" + bc.WorkerName + ":" + bc.InstanceID
	}
	if master, d := s.identity(r); master {
		return "master"
	} else if d != nil {
		return d.Kind + ":" + d.Hash
	}
	return ""
}

// xferPrincipalTag returns a stable opaque 16-hex identifier derived from
// principal so the browser can partition OPFS staging without seeing credentials.
func xferPrincipalTag(principal string) string {
	if principal == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("duomu-principal:" + principal))
	return hex.EncodeToString(sum[:8])
}

func (m *xferUploadManager) acquire(ctx context.Context, key string) (func(), error) {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*xferLockEntry{}
	}
	e := m.locks[key]
	if e == nil {
		e = &xferLockEntry{sem: make(chan struct{}, 1)}
		m.locks[key] = e
	}
	e.refs++
	m.mu.Unlock()

	releaseRef := func() {
		m.mu.Lock()
		e.refs--
		if e.refs == 0 && m.locks[key] == e {
			delete(m.locks, key)
		}
		m.mu.Unlock()
	}

	select {
	case e.sem <- struct{}{}:
		return func() {
			<-e.sem
			releaseRef()
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

func (m *xferUploadManager) activeSetLocked(stageDir string) map[string]bool {
	prefix := stageDir + "\x00"
	active := map[string]bool{}
	for k := range m.locks {
		if id, ok := strings.CutPrefix(k, prefix); ok {
			active[id] = true
		}
	}
	return active
}

func xferRootDir(stageDir string) string {
	parent := filepath.Dir(filepath.Clean(stageDir))
	if filepath.Base(parent) == ".xfer" {
		return parent
	}
	return filepath.Clean(stageDir)
}

func dirFilesSize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, ierr := d.Info(); ierr == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

// inFlightRemainingLocked returns only the not-yet-written portion of active
// reservations under root so bytes already written to disk are never counted
// twice against xferStageQuota.
func (m *xferUploadManager) inFlightRemainingLocked(root string) int64 {
	var rem int64
	for _, r := range m.inFlight {
		if r.root != root {
			continue
		}
		written := max(fileSizeOrZero(r.path)-r.baseSize, 0)
		if left := r.need - written; left > 0 {
			rem += left
		}
	}
	return rem
}

// xferIdle is staged content that no request is using.
type xferIdle struct {
	dir   string
	mod   time.Time
	bytes int64
	files []string
}

// cleanRoot removes what expired and then, over all staging directories
// together, the oldest idle content until everything fits quota.
func (m *xferUploadManager) cleanRoot(root string, now time.Time, quota int64) {
	// Clean all known staging subdirectories under .xfer/ (or stageDir itself).
	subDirs := []string{root}
	if filepath.Base(root) == ".xfer" {
		subDirs = []string{
			filepath.Join(root, "uploads"),
			filepath.Join(root, "reply-files"),
			filepath.Join(root, "copy"),
			filepath.Join(root, routerXferScope),
			filepath.Join(root, routerPullScope),
			filepath.Join(root, packagePullScope),
		}
	}
	m.mu.Lock() // no transfer can start on what is being removed
	defer m.mu.Unlock()
	var idle []xferIdle
	for _, sub := range subDirs {
		if base := filepath.Base(sub); base == "copy" || base == routerPullScope || base == packagePullScope {
			idle = append(idle, cleanXferPulls(sub, now, m.activeSetLocked(sub))...)
		} else {
			idle = append(idle, cleanXferStage(sub, now, m.activeSetLocked(sub))...)
		}
	}
	evictXferIdle(idle, dirFilesSize(root)+m.inFlightRemainingLocked(root)-quota)
}

func evictXferIdle(idle []xferIdle, excess int64) {
	sort.Slice(idle, func(i, j int) bool { return idle[i].mod.Before(idle[j].mod) })
	for _, it := range idle {
		if excess <= 0 {
			return
		}
		if it.bytes == 0 {
			continue
		}
		for _, name := range it.files {
			if err := os.Remove(filepath.Join(it.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("xfer: evict staged %s: %v", name, err)
			}
		}
		excess -= it.bytes
	}
}

// reserveSpace ensures total bytes across .xfer/ (on-disk + not-yet-written
// in-flight reservations) stay within xferStageQuota before writing a chunk.
func (m *xferUploadManager) reserveSpace(stageDir, targetPath string, need int64) (func(), error) {
	if need <= 0 || xferStageQuota <= 0 {
		return func() {}, nil
	}
	root := xferRootDir(stageDir)
	m.mu.Lock()
	if m.inFlight == nil {
		m.inFlight = map[uint64]*xferInFlight{}
	}
	used := dirFilesSize(root) + m.inFlightRemainingLocked(root)
	if used+need > xferStageQuota {
		m.mu.Unlock()
		m.cleanRoot(root, time.Now(), max(xferStageQuota-need, 0))
		m.mu.Lock()
		used = dirFilesSize(root) + m.inFlightRemainingLocked(root)
		if used+need > xferStageQuota {
			m.mu.Unlock()
			return nil, errXferQuotaExceeded
		}
	}
	m.nextResID++
	resID := m.nextResID
	m.inFlight[resID] = &xferInFlight{
		root:     root,
		path:     targetPath,
		baseSize: fileSizeOrZero(targetPath),
		need:     need,
	}
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.inFlight, resID)
		m.mu.Unlock()
	}, nil
}

func (m *xferUploadManager) maybeClean(stageDir string, force bool) {
	now := time.Now()
	root := xferRootDir(stageDir)
	m.mu.Lock()
	if m.lastClean == nil {
		m.lastClean = map[string]time.Time{}
	}
	if !force && now.Sub(m.lastClean[root]) < xferCleanInterval {
		m.mu.Unlock()
		return
	}
	m.lastClean[root] = now
	m.mu.Unlock()
	m.cleanRoot(root, now, xferStageQuota)
}

func xferPartHashForSession(meta xferSessionMeta) string {
	if xferHashValid(meta.SHA256) {
		sum := sha256.Sum256([]byte("part:" + meta.Owner + ":" + meta.Scope + ":" + meta.ID + ":" + meta.SHA256))
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256([]byte("session:" + meta.Owner + ":" + meta.Scope + ":" + meta.ID))
	return hex.EncodeToString(sum[:])
}

func xferSessionPart(stageDir string, meta xferSessionMeta, limit int64) (xferPart, error) {
	return newXferPart(stageDir, meta.Scope, meta.ID, xferPartHashForSession(meta), meta.Size, limit)
}

func xferSessionID(scope, owner, key, name string, size int64, sha string) string {
	if key == "" {
		return randomToken()[:32]
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%q:%q:%d:%s", scope, owner, key, name, size, sha)))
	return hex.EncodeToString(sum[:16])
}

func xferMetaPath(stageDir, id string) string {
	return filepath.Join(stageDir, id+".json")
}

func readXferMeta(stageDir, id string) (xferSessionMeta, error) {
	var meta xferSessionMeta
	b, err := os.ReadFile(xferMetaPath(stageDir, id))
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return meta, err
	}
	if meta.ID != id || !xferSessionIDRe.MatchString(meta.ID) {
		return xferSessionMeta{}, errors.New("corrupt transfer session metadata")
	}
	return meta, nil
}

func writeXferMeta(stageDir string, meta xferSessionMeta) error {
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stageDir, ".meta-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, xferMetaPath(stageDir, meta.ID)); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

func xferSessionExpired(meta xferSessionMeta, now time.Time) bool {
	return !meta.UpdatedAt.IsZero() && now.Sub(meta.UpdatedAt) > xferTTL
}

// cleanXferStage removes expired session metadata and partial files and
// returns the sessions that may be evicted. A session is locked only during a
// request, so one that got a chunk just now still counts as in use.
func cleanXferStage(stageDir string, now time.Time, active map[string]bool) (idle []xferIdle) {
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return nil
	}
	keepParts := map[string]bool{}

	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if id, ok := strings.CutSuffix(name, ".json"); ok && xferSessionIDRe.MatchString(id) {
			if active[id] {
				if meta, err := readXferMeta(stageDir, id); err == nil {
					if p, err := xferSessionPart(stageDir, meta, max(meta.Size, 1)); err == nil {
						keepParts[filepath.Base(p.path)] = true
					}
				}
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			meta, mErr := readXferMeta(stageDir, id)
			mod := fi.ModTime()
			if mErr == nil && !meta.UpdatedAt.IsZero() {
				mod = meta.UpdatedAt
			}
			var partBase string
			var partSize int64
			if mErr == nil {
				if p, err := xferSessionPart(stageDir, meta, max(meta.Size, 1)); err == nil {
					partBase = filepath.Base(p.path)
					if pst, err := os.Stat(p.path); err == nil {
						partSize = pst.Size()
					}
				}
			}
			if mErr != nil || now.Sub(mod) > xferTTL {
				_ = os.Remove(filepath.Join(stageDir, name))
				if partBase != "" {
					_ = os.Remove(filepath.Join(stageDir, partBase))
				}
				continue
			}
			if partBase != "" {
				keepParts[partBase] = true
			}
			if now.Sub(mod) > xferBetweenChunks {
				idle = append(idle, xferIdle{stageDir, mod, partSize, []string{name, partBase}})
			}
		}
	}

	// Remove expired or orphaned .part files and stale atomic temp files.
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, xferTmpPrefix) || strings.HasPrefix(name, ".meta-") {
			if keepParts[strings.TrimPrefix(name, xferTmpPrefix)] {
				continue // being published, with the time of its source
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > xferTTL {
				_ = os.Remove(filepath.Join(stageDir, name))
			}
			continue
		}
		if id, ok := strings.CutSuffix(name, ".part"); ok && xferHashValid(id) {
			if keepParts[name] {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > xferTTL {
				_ = os.Remove(filepath.Join(stageDir, name))
			}
		}
	}
	return idle
}

type xferIncompleteError struct {
	offset int64
	size   int64
}

func (e *xferIncompleteError) Error() string {
	return fmt.Sprintf("incomplete transfer: %d of %d bytes", e.offset, e.size)
}

// verifyAndSyncXferPart validates size, verifies either the full-file SHA-256
// (via B1a's xferPart.verifyFile when known) or every recorded chunk hash,
// computes the full SHA-256, and fsyncs.
func verifyAndSyncXferPart(ctx context.Context, part xferPart, expectedSHA string, chunkHashes []string) (finalSHA string, err error) {
	f, err := part.open()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &xferIncompleteError{offset: 0, size: part.size}
		}
		return "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if st.Size() != part.size {
		return "", &xferIncompleteError{offset: st.Size(), size: part.size}
	}
	if expectedSHA != "" {
		part.sha = expectedSHA
		if err := part.verifyFile(ctx, f); err != nil {
			return "", err
		}
		return expectedSHA, nil
	}

	totalHash := sha256.New()
	chunkHash := sha256.New()
	for idx, off := 0, int64(0); off < part.size; idx, off = idx+1, off+xferChunk {
		n := min(int64(xferChunk), part.size-off)
		if idx >= len(chunkHashes) || !xferHashValid(chunkHashes[idx]) {
			_ = f.Truncate(off)
			return "", &xferIncompleteError{offset: off, size: part.size}
		}
		chunkHash.Reset()
		copied, err := io.Copy(io.MultiWriter(totalHash, chunkHash), xferReader{ctx, io.NewSectionReader(f, off, n)})
		if err != nil {
			return "", err
		}
		if copied != n || hex.EncodeToString(chunkHash.Sum(nil)) != chunkHashes[idx] {
			return "", errors.Join(xferChecksumError{"chunk verification failed, restarting transfer"}, f.Truncate(0))
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(totalHash.Sum(nil)), nil
}

func stageReaderToTemp(w http.ResponseWriter, stageDir string, r io.ReadCloser, expectedSize, limit int64) (string, int64, error) {
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(stageDir, xferTmpPrefix+"*")
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmp.Name()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", 0, err
	}
	var src io.Reader
	if w != nil {
		src = http.MaxBytesReader(w, r, limit)
	} else {
		src = io.LimitReader(r, limit+1)
	}
	n, err := io.Copy(tmp, src)
	if err == nil && w == nil && n > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	if err == nil && expectedSize >= 0 && n != expectedSize {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", 0, err
	}
	return tmpPath, n, nil
}

// writeAtomicFromReader streams r into a temp file inside stageDir (up to
// limit bytes), fsyncs it, and exclusively publishes it to dstPath without
// overwriting an existing file.
func writeAtomicFromReader(w http.ResponseWriter, stageDir, dstPath string, r io.ReadCloser, limit int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, err
	}
	tmpPath, n, err := stageReaderToTemp(w, stageDir, r, -1, limit)
	if err != nil {
		return 0, err
	}
	if err := publishFileExclusive(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return n, nil
}

// writeAtomicToUniqueDest stages r once (verifying expectedSize when >= 0) and
// exclusively publishes to a unique destination generated by nextDest, retrying
// with a fresh name on collision.
func writeAtomicToUniqueDest(w http.ResponseWriter, stageDir string, nextDest func() (string, error), r io.ReadCloser, expectedSize, limit int64) (string, int64, error) {
	tmpPath, n, err := stageReaderToTemp(w, stageDir, r, expectedSize, limit)
	if err != nil {
		return "", 0, err
	}
	var lastErr error
	for range 16 {
		dst, err := nextDest()
		if err != nil {
			_ = os.Remove(tmpPath)
			return "", 0, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			_ = os.Remove(tmpPath)
			return "", 0, err
		}
		err = publishFileExclusive(tmpPath, dst)
		if err == nil {
			return dst, n, nil
		}
		if !errors.Is(err, os.ErrExist) {
			_ = os.Remove(tmpPath)
			return "", 0, err
		}
		lastErr = err
	}
	_ = os.Remove(tmpPath)
	return "", 0, lastErr
}
