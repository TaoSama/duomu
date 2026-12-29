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
	xferStageQuota     = int64(2 << 30)
	xferCleanInterval  = 5 * time.Minute
)

// xferUploadMax bounds chunked uploads to /api/uploads/xfer/ and cross-node
// attachment copies. Kept as a var so unit tests can exercise limit checks
// without allocating 512 MiB buffers.
var xferUploadMax int64 = 512 << 20

var (
	xferSessionIDRe    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	errXferUnsupported = errors.New("chunked transfer unsupported by peer")
)

type xferSessionMeta struct {
	ID          string         `json:"id"`
	Scope       string         `json:"scope"`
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
	scope    string
	stageDir func() (string, error)
	limit    func() int64
	publish  func(partPath string, meta xferSessionMeta, finalSHA string) (map[string]any, error)
}

type xferLockEntry struct {
	sem  chan struct{}
	refs int
}

type xferUploadManager struct {
	mu        sync.Mutex
	locks     map[string]*xferLockEntry
	lastClean map[string]time.Time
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

func (m *xferUploadManager) activeSet(stageDir string) map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := stageDir + "\x00"
	active := map[string]bool{}
	for k := range m.locks {
		if id, ok := strings.CutPrefix(k, prefix); ok {
			active[id] = true
		}
	}
	return active
}

func (m *xferUploadManager) maybeClean(stageDir string, force bool) {
	now := time.Now()
	m.mu.Lock()
	if m.lastClean == nil {
		m.lastClean = map[string]time.Time{}
	}
	if !force && now.Sub(m.lastClean[stageDir]) < xferCleanInterval {
		m.mu.Unlock()
		return
	}
	m.lastClean[stageDir] = now
	m.mu.Unlock()
	cleanXferStage(stageDir, now, m.activeSet(stageDir), xferStageQuota)
}

func xferPartHashForSession(meta xferSessionMeta) string {
	if xferHashValid(meta.SHA256) {
		return meta.SHA256
	}
	sum := sha256.Sum256([]byte("session:" + meta.Scope + ":" + meta.ID))
	return hex.EncodeToString(sum[:])
}

func xferSessionPart(stageDir string, meta xferSessionMeta, limit int64) (xferPart, error) {
	return newXferPart(stageDir, meta.Scope, meta.ID, xferPartHashForSession(meta), meta.Size, limit)
}

func xferSessionID(scope, key, name string, size int64, sha string) string {
	if key == "" {
		return randomToken()[:32]
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q:%q:%q:%d:%s", scope, key, name, size, sha)))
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

// cleanXferStage removes expired session metadata and partial files, and evicts
// oldest inactive sessions if staging exceeds quota. Active sessions are never
// touched.
func cleanXferStage(stageDir string, now time.Time, active map[string]bool, quota int64) {
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return
	}
	keepParts := map[string]bool{}
	type liveSess struct {
		id       string
		partBase string
		mod      time.Time
		bytes    int64
	}
	var live []liveSess
	var total int64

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
			total += partSize
			live = append(live, liveSess{id: id, partBase: partBase, mod: mod, bytes: partSize})
		}
	}

	// Remove expired or orphaned .part files and stale atomic temp files.
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".meta-") {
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

	if quota > 0 && total > quota {
		sort.Slice(live, func(i, j int) bool { return live[i].mod.Before(live[j].mod) })
		for _, s := range live {
			if total <= quota {
				break
			}
			_ = os.Remove(xferMetaPath(stageDir, s.id))
			if s.partBase != "" {
				_ = os.Remove(filepath.Join(stageDir, s.partBase))
			}
			total -= s.bytes
		}
	}
}

type xferIncompleteError struct {
	offset int64
	size   int64
}

func (e *xferIncompleteError) Error() string {
	return fmt.Sprintf("incomplete transfer: %d of %d bytes", e.offset, e.size)
}

// verifyAndSyncXferPart validates size, verifies either the full-file SHA-256
// (via B1a's xferPart.verifyFile when known) or every recorded chunk hash (for
// browser uploads resumed after reload), computes the full SHA-256, and fsyncs.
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

	// Verify each chunk against its recorded X-Duomu-Chunk-SHA256 while computing
	// the full-file digest in a single streaming pass.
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
			return "", errors.Join(errors.New("chunk verification failed, restarting transfer"), f.Truncate(0))
		}
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(totalHash.Sum(nil)), nil
}

// writeAtomicFromReader streams r into a temp file inside stageDir (up to
// limit bytes), fsyncs it, and atomically renames it into dstPath. Used by
// legacy single-shot upload routes so crashes never leave half-written files.
func writeAtomicFromReader(w http.ResponseWriter, stageDir, dstPath string, r io.ReadCloser, limit int64) (int64, error) {
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(stageDir, ".tmp-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		cleanup()
		return 0, err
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
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	syncDir(filepath.Dir(dstPath))
	return n, nil
}
