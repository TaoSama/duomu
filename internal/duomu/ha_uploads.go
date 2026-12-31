package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	haUploadStateName = "uploads.json"
	haUploadsPath     = "/api/ha/sync/uploads"
	haUploadLimit     = 64 << 20
	haInventoryLimit  = 16 << 20
	haUploadsInterval = 30 * time.Second
	haTransferTimeout = 15 * time.Minute
)

type uploadInventory map[string]string // uploads-relative path -> SHA-256

type HAUploadStatus struct {
	Running     bool      `json:"running"`
	LastOK      time.Time `json:"last_ok,omitempty"`
	Error       string    `json:"error,omitempty"`
	Files       int       `json:"files"`
	Transferred int       `json:"transferred"`
	Bytes       int64     `json:"bytes"`
}

func validUploadRel(rel string) bool {
	return fs.ValidPath(rel) && !strings.ContainsAny(rel, "\\:\x00") && !strings.HasPrefix(rel, ".") && !strings.Contains(rel, "/.")
}

func uploadDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func openHAUpload(root, rel string) (*os.File, error) {
	if !validUploadRel(rel) {
		return nil, errors.New("invalid upload path")
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	if real != p {
		return nil, errors.New("symlink in upload path")
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > haUploadLimit {
		return nil, fmt.Errorf("invalid upload or size exceeds limit: %q", rel)
	}
	return os.OpenInRoot(root, filepath.FromSlash(rel))
}

func hashHAUpload(root, rel string) (string, error) {
	f, err := openHAUpload(root, rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, haUploadLimit+1))
	if err != nil {
		return "", err
	}
	if n > haUploadLimit {
		return "", errors.New("upload exceeds limit")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readHAUpload(root, rel string) ([]byte, error) {
	f, err := openHAUpload(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBoundedHA(f, haUploadLimit)
}

func readBoundedHA(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("HA payload exceeds limit")
	}
	return b, err
}

func (m *haManager) indexHAUploads(ctx context.Context) (string, uploadInventory, error) {
	return m.uploadCache.index(ctx, m.dataDir, time.Now(), hashHAUpload)
}

func (m *haManager) peerUploadInventory(ctx context.Context, final bool) (uploadInventory, error) {
	// Before acknowledging reverse sync, track files written while this standby
	// held the lease. The old primary may GC them before the first routine pull.
	handoff := final && m.Role() == "standby"
	if handoff {
		m.uploadMu.Lock()
		defer m.uploadMu.Unlock()
	}
	_, inv, err := m.indexHAUploads(ctx)
	if err != nil {
		return nil, err
	}
	if handoff {
		m.mu.RLock()
		transition := m.cfg.LastTransition
		demoted := m.role == "standby" && transition != nil && transition.Action == "failback" && transition.Epoch == m.cfg.Lease.Epoch
		m.mu.RUnlock()
		if demoted {
			dir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
			if err != nil {
				return nil, err
			}
			if err := saveUploadInventory(dir, inv, nil); err != nil {
				return nil, err
			}
		}
	}
	return inv, nil
}

func (s *Server) haPeerUploads(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	if !r.URL.Query().Has("final") && !m.AcceptsBusinessWrites() {
		http.Error(w, "source inactive", http.StatusConflict)
		return
	}
	if !r.URL.Query().Has("file") {
		inv, err := m.peerUploadInventory(r.Context(), r.URL.Query().Has("final"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, inv)
		return
	}
	root, err := ensureNoSymlinkSubdir(m.dataDir, "uploads")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	b, err := readHAUpload(root, r.URL.Query().Get("file"))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := w.Write(b); err != nil {
		return
	}
}

func fetchHAData(ctx context.Context, client *http.Client, endpoint, token string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set(haPeerTokenHeader, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, err := readBoundedHA(resp.Body, 4096)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("uploads HTTP %d: %s", resp.StatusCode, b)
	}
	return readBoundedHA(resp.Body, limit)
}

func fetchHAInventory(ctx context.Context, client *http.Client, endpoint, token string) (uploadInventory, error) {
	b, err := fetchHAData(ctx, client, endpoint, token, haInventoryLimit)
	if err != nil {
		return nil, err
	}
	var inv uploadInventory
	if err := json.Unmarshal(b, &inv); err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, errors.New("missing upload inventory")
	}
	for rel, digest := range inv {
		if _, err := hex.DecodeString(digest); err != nil || !validUploadRel(rel) || len(digest) != sha256.Size*2 {
			return nil, fmt.Errorf("invalid upload inventory entry %q", rel)
		}
	}
	return inv, nil
}

func (m *haManager) runUploadLoop(ctx context.Context, primary string) {
	for {
		if m.Role() == "standby" {
			// Errors are visible in HA status, independent of DB health and lease decisions.
			if err := m.pullUploads(ctx, primary, m.PeerToken(), ""); err != nil && ctx.Err() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(haUploadsInterval):
		}
	}
}

// A final pass runs after writes drain. Reverse replication uses the demoted
// peer's DB as its reference fence, never the old primary's stale live DB.
func (m *haManager) pullUploads(ctx context.Context, peer, token, finalDB string) (err error) {
	return m.receiveUploads(ctx, peer, token, finalDB, false)
}

// pullUploadsEarly leaves less to do for the time without writes of a switch. It
// deletes nothing.
func (m *haManager) pullUploadsEarly(ctx context.Context, peer, token string) error {
	return m.receiveUploads(ctx, peer, token, "", true)
}

func (m *haManager) receiveUploads(ctx context.Context, peer, token, finalDB string, early bool) (err error) {
	m.uploadMu.Lock()
	defer m.uploadMu.Unlock()
	m.mu.Lock()
	role, epoch := m.role, m.cfg.Lease.Epoch
	if role != "standby" && !(role == "fenced" && (early || finalDB != "")) {
		m.mu.Unlock()
		return errors.New("upload receiver is not passive")
	}
	status := HAUploadStatus{LastOK: m.uploadStatus.LastOK, Running: true}
	m.uploadStatus = status
	m.mu.Unlock()
	defer func() {
		status.Running = false
		if err != nil {
			status.Error = err.Error()
		} else {
			status.LastOK = m.now()
		}
		m.mu.Lock()
		m.uploadStatus = status
		m.mu.Unlock()
	}()
	endpoint := peer + haUploadsPath + "?"
	if finalDB != "" {
		endpoint += "final=1"
	}
	client := *m.httpClient
	client.Timeout = 2 * time.Minute
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	remote, err := fetchHAInventory(ctx, &client, endpoint, token)
	if err != nil {
		return err
	}
	root, local, err := m.indexHAUploads(ctx)
	if err != nil {
		return err
	}
	status.Files = len(remote)
	var changed []string
	for rel, digest := range remote {
		if local[rel] != digest {
			changed = append(changed, rel)
		}
	}
	slices.Sort(changed)
	stillPassive := func() bool { return m.role == role && m.cfg.Lease.Epoch == epoch }
	for _, rel := range changed {
		start := time.Now()
		b, err := fetchHAData(ctx, &client, endpoint+"&file="+url.QueryEscape(rel), token, haUploadLimit)
		if err != nil {
			return fmt.Errorf("fetch %q: %w", rel, err)
		}
		if uploadDigest(b) != remote[rel] {
			return fmt.Errorf("upload checksum mismatch: %q", rel)
		}
		dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
		if err := ensureRealDirChain(root, dir); err != nil {
			return err
		}
		// Only the final rename competes with promotion, never network or fsync.
		err = writeAtomicWithCommit(dir, filepath.Base(rel), b, 0600, nil, func(src, dst string) error {
			m.mu.RLock()
			defer m.mu.RUnlock()
			if !stillPassive() {
				return errors.New("upload receiver role changed")
			}
			return os.Rename(src, dst)
		})
		if err != nil {
			return err
		}
		status.Transferred++
		status.Bytes += int64(len(b))
		const bytesPerSecond = 16 << 20
		if delay := time.Duration(len(b))*time.Second/bytesPerSecond - time.Since(start); delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	if early {
		return nil
	}
	m.mu.RLock()
	snap, snapEpoch := m.standbySnapPath, m.standbySnapEpoch
	m.mu.RUnlock()
	if finalDB != "" {
		snap = finalDB
	}
	// Only propagate deletions of unchanged files from a previous replication.
	// Unrelated files in a reused standby home belong to its local owner.
	stateDir, err := ensureNoSymlinkSubdir(m.dataDir, haStandbySubdir)
	if err != nil {
		return err
	}

	prior := uploadInventory{}
	old, err := os.ReadFile(filepath.Join(stateDir, haUploadStateName))
	if err == nil {
		if err := json.Unmarshal(old, &prior); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	var extras []uploadFileEntry
	for rel, digest := range local {
		if remote[rel] == "" && (prior[rel] == digest || role == "fenced") {
			// Immediately after failback, the installed snapshot may still
			// predate the entire term we just served. Retain ownership until
			// a snapshot from the new term can confirm deletion.
			if finalDB == "" && snapEpoch < epoch {
				remote[rel] = digest
				continue
			}
			extras = append(extras, uploadFileEntry{relPath: rel})
		}
	}
	if len(extras) > 0 {
		if snap == "" {
			return errHANoVerifiedSnap
		}
		if err := m.pruneReplicatedUploads(ctx, root, snap, stillPassive, extras, remote, local); err != nil {
			return err
		}
	}
	return saveUploadInventory(stateDir, remote, old)
}

func saveUploadInventory(stateDir string, remote uploadInventory, old []byte) error {
	data, err := json.Marshal(remote)
	if err != nil {
		return err
	}
	if string(data) == string(old) {
		return nil
	}
	return writeAtomicVerifiedFile(stateDir, haUploadStateName, data, 0600, nil)
}

func (m *haManager) pruneReplicatedUploads(ctx context.Context, root, snap string, stillPassive func() bool, extras []uploadFileEntry, remote, local uploadInventory) error {
	dsn, err := sqliteFileDSN(snap, "mode=ro&immutable=1")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	// One immutable connection pins the scanned inode across snapshot renames.
	// The source inventory already excludes every candidate. A newer DB tick
	// must not invalidate a long scan of the same passive lease.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return m.pruneUploadCandidates(ctx, conn, root, stillPassive, extras, remote, local)
}

func (m *haManager) pruneUploadCandidates(ctx context.Context, conn uploadsGCQuerier, root string, stillPassive func() bool, extras []uploadFileEntry, remote, local uploadInventory) error {
	refs, _, err := scanReferencedUploadsOnDB(ctx, conn, newUploadDiskIndex(extras))
	if err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, f := range extras {
		if _, keep := refs[f.relPath]; keep {
			remote[f.relPath] = local[f.relPath]
			continue
		}
		m.mu.RLock()
		if !stillPassive() {
			m.mu.RUnlock()
			return errors.New("upload receiver role changed during cleanup")
		}
		err = dir.Remove(filepath.FromSlash(f.relPath))
		m.mu.RUnlock()
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// Resolve the trusted home first. Never follow links below it, even when the
// original path in a transcript came from a different host.
func relocatedUpload(dataDir, rel string) (string, bool) {
	if !validUploadRel(rel) {
		return "", false
	}
	base, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", false
	}
	p := filepath.Join(base, "uploads", rel)
	resolved, err := filepath.EvalSymlinks(p)
	return p, err == nil && resolved == p
}
