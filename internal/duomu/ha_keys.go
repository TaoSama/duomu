package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Some API keys are in files, not in the database. No snapshot has them:
// snapshots are kept and copied. A hub that may take over asks for them after
// each snapshot, puts them aside and uses them only once it takes over. A hub
// of an older version does not ask, or answers 404.
const (
	haKeysPath    = "/api/ha/sync/keys"
	haKeysDir     = "ha-keys" // where they are put aside
	haKeysLimit   = 1 << 20
	haKeysTimeout = 10 * time.Second
)

// haKeyFiles are the files to hand over, by the name both hubs know them by.
// A hub leaves out names that it does not know. Cold backups have a list of
// their own, coldSecretFiles.
var haKeyFiles = map[string]func(dataDir string) string{
	featureSmallModel: smallModelKeysFile,
}

// haKeys has the content of each file that there is.
type haKeys struct {
	Files map[string][]byte `json:"files"`
}

func smallModelKeysFile(dataDir string) string {
	return filepath.Join(extDir(dataDir, featureSmallModel), smallModelSecretsFilename)
}

func (m *haManager) standbyKeysFile(name string) string {
	return filepath.Join(m.dataDir, haKeysDir, name+".json")
}

// haPeerKeys answers with the keys this hub uses.
func (s *Server) haPeerKeys(w http.ResponseWriter, _ *http.Request) {
	m := s.ensureHA()
	w.Header().Set("Cache-Control", "no-store")
	out := haKeys{Files: map[string][]byte{}}
	for name, file := range haKeyFiles {
		b, err := os.ReadFile(file(m.dataDir))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		out.Files[name] = b
	}
	writeJSON(w, http.StatusOK, out)
}

// fetchKeys returns nil from a peer that is too old. Its errors never have a
// part of the answer.
func (m *haManager) fetchKeys(ctx context.Context, peer, token string) (map[string][]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, haKeysTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, peer+haKeysPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(haPeerTokenHeader, token)
	client := *m.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := readBoundedHA(resp.Body, haKeysLimit)
	if err != nil {
		return nil, err
	}
	var in haKeys
	if json.Unmarshal(b, &in) != nil || in.Files == nil {
		return nil, errors.New("unreadable answer")
	}
	return in.Files, nil
}

// pullFinalFiles gets what a planned switch needs besides the database snap.
func (m *haManager) pullFinalFiles(ctx context.Context, peer, token, snap string) error {
	if err := m.pullUploads(ctx, peer, token, snap); err != nil {
		return fmt.Errorf("sync uploads: %w", err)
	}
	return m.pullKeys(ctx, peer, token)
}

// pullKeys puts the keys of the peer aside. A standby has no others afterwards,
// so what is deleted on the primary is gone here too. A fenced primary getting
// them back keeps its own until useKeys.
func (m *haManager) pullKeys(ctx context.Context, peer, token string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("sync API keys: %w", err)
		}
	}()
	m.keysMu.Lock()
	defer m.keysMu.Unlock()
	m.mu.RLock()
	role, epoch := m.role, m.cfg.Lease.Epoch
	m.mu.RUnlock()
	files, err := m.fetchKeys(ctx, peer, token)
	if err != nil {
		return err
	}
	if files == nil && role == "standby" {
		return nil // what it has may still be right
	}
	dir, err := ensureNoSymlinkSubdir(m.dataDir, haKeysDir)
	if err != nil {
		return err
	}
	// Nobody else writes here: these are from a hub that was killed.
	left, err := filepath.Glob(filepath.Join(dir, ".tmp-ha-*"))
	if err != nil {
		return err
	}
	for _, f := range left {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	// A switch may have ended the time to wait for this.
	stillPassive := func(do func() error) error {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if m.role == "primary" || m.role != role || m.cfg.Lease.Epoch != epoch {
			return errors.New("the role of this hub changed")
		}
		return do()
	}
	for name, file := range haKeyFiles {
		aside := m.standbyKeysFile(name)
		if b, ok := files[name]; ok {
			err = writeAtomicWithCommit(dir, filepath.Base(aside), b, 0o600, nil, func(src, dst string) error {
				return stillPassive(func() error { return os.Rename(src, dst) })
			})
		} else {
			err = stillPassive(func() error { return removeIfThere(aside) })
		}
		if err == nil && role == "standby" {
			err = stillPassive(func() error { return removeIfThere(file(m.dataDir)) })
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func removeIfThere(file string) error {
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// useKeys starts to use the keys put aside, if any. The switch goes on without
// them: they can be entered again.
func (m *haManager) useKeys() {
	if m.dataDir == "" {
		return
	}
	for name, file := range haKeyFiles {
		from, to := m.standbyKeysFile(name), file(m.dataDir)
		if _, err := os.Lstat(from); os.IsNotExist(err) {
			continue
		}
		err := os.MkdirAll(filepath.Dir(to), 0o700)
		if err == nil {
			err = os.Rename(from, to)
		}
		if err != nil {
			log.Printf("ha: %s has no API keys here, enter them again: %v", name, err)
		}
	}
}
